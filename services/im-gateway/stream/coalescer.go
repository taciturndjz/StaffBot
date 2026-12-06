// Package stream 实现 im-gateway 的流式卡片聚合器（400ms / 480 字符）、
// 单卡 2 QPS 令牌桶限流与三级降级（patch → replace → new_message，架构 §7.3）。
package stream

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	kitredis "staffbot/kit/redis"
	"staffbot/services/im-gateway/adapter"
)

const (
	DefaultFlushInterval = 400 * time.Millisecond
	DefaultFlushChars    = 480
)

// Options 控制流式聚合与限流参数。
type Options struct {
	FlushInterval time.Duration
	FlushChars    int
	Limiter       kitredis.Limiter
	Log           *slog.Logger
}

// Target 描述一次流式投递的渠道上下文与观测钩子。
type Target struct {
	RunID      string
	ChannelID  string
	Provider   string
	ChatID     string
	ThreadID   string
	ReplyTo    string
	Adapter    adapter.Adapter
	Config     adapter.ChannelConfig
	OnSent     func(ref adapter.MessageRef, kind string)
	OnDegraded func(runID, from, to, reason string)
}

// Coalescer 按 run_id 串行聚合 run.node.delta，跨 run 并行。
// ponytail: 活跃卡片 messageID 驻留单副本内存（事件按 run_id 顺序消费，同副本）；
// 若后续需要跨副本瞬时 rebalance 续 patch，再把 messageID 持久化进 im.run_route。
type Coalescer struct {
	opts Options
	mu   sync.Mutex
	runs map[string]*runBuf
}

type runBuf struct {
	mu           sync.Mutex
	target       Target
	lastSeq      int64
	text         strings.Builder
	pendingRunes int
	messageID    string
	degradedNote string
	timer        *time.Timer
	closed       bool
}

func NewCoalescer(opts Options) *Coalescer {
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = DefaultFlushInterval
	}
	if opts.FlushChars <= 0 {
		opts.FlushChars = DefaultFlushChars
	}
	if opts.Limiter == nil {
		opts.Limiter = kitredis.NewMemoryLimiter(kitredis.TokenBucketConfig{Rate: 2, Burst: 2})
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Coalescer{opts: opts, runs: map[string]*runBuf{}}
}

func (c *Coalescer) getOrCreate(target Target) *runBuf {
	c.mu.Lock()
	defer c.mu.Unlock()
	rb, ok := c.runs[target.RunID]
	if !ok {
		rb = &runBuf{target: target}
		c.runs[target.RunID] = rb
	}
	return rb
}

// PushDelta 接收一条文本增量：严格校验 seq 单调，满足 480 字符立刻刷出，否则 400ms 定时刷出。
func (c *Coalescer) PushDelta(ctx context.Context, target Target, seq int64, delta string) {
	if target.RunID == "" || delta == "" {
		return
	}
	rb := c.getOrCreate(target)
	rb.mu.Lock()
	defer rb.mu.Unlock()
	if rb.closed || seq <= rb.lastSeq {
		return
	}
	rb.target = target
	rb.lastSeq = seq
	rb.text.WriteString(delta)
	rb.pendingRunes += utf8.RuneCountInString(delta)

	if rb.pendingRunes >= c.opts.FlushChars {
		stopTimer(rb)
		c.flushLocked(ctx, rb, false, nil)
		return
	}
	if rb.timer == nil {
		runID := target.RunID
		rb.timer = time.AfterFunc(c.opts.FlushInterval, func() { c.flushByTimer(runID) })
	}
}

// ResetText 清空未定稿缓冲（OnStop 打回重做时用）：保留卡片 messageID，下一段增量会覆盖同一张卡，
// 避免把被否决的第一遍文本与重试答案拼成两段。
func (c *Coalescer) ResetText(runID string) {
	c.mu.Lock()
	rb, ok := c.runs[runID]
	c.mu.Unlock()
	if !ok {
		return
	}
	rb.mu.Lock()
	defer rb.mu.Unlock()
	stopTimer(rb)
	rb.text.Reset()
	rb.pendingRunes = 0
}

// Finalize 在非增量/终态事件到达时刷出缓冲并收口。
// 返回 handled=true 表示该终态文本已合并更新到流式卡片中，调用方无需再重发一条重复消息。
func (c *Coalescer) Finalize(ctx context.Context, target Target, seq int64, finalMsg adapter.OutboundMsg) bool {
	c.mu.Lock()
	rb, ok := c.runs[target.RunID]
	if ok {
		delete(c.runs, target.RunID)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}

	rb.mu.Lock()
	defer rb.mu.Unlock()
	stopTimer(rb)
	rb.closed = true
	rb.target = target
	if seq > rb.lastSeq {
		rb.lastSeq = seq
	}

	// 若未收到任何 delta，交回调用方走普通单次投递。
	if rb.messageID == "" && rb.text.Len() == 0 {
		return false
	}
	// 审批卡等带交互按钮的事件：先刷完已有正文增量，再由调用方发送审批卡。
	if finalMsg.Card != nil && len(finalMsg.Card.Buttons) > 0 {
		if rb.pendingRunes > 0 {
			c.flushLocked(ctx, rb, true, nil)
		}
		return false
	}
	// 终态（succeeded / failed / cancelled / 无按钮的已超时卡）：原地覆盖同一张流式卡片，
	// 防止半截话停在“生成中”。
	c.flushLocked(ctx, rb, true, &finalMsg)
	return true
}

func (c *Coalescer) flushByTimer(runID string) {
	c.mu.Lock()
	rb, ok := c.runs[runID]
	c.mu.Unlock()
	if !ok {
		return
	}
	rb.mu.Lock()
	defer rb.mu.Unlock()
	rb.timer = nil
	if rb.closed || rb.pendingRunes == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c.flushLocked(ctx, rb, false, nil)
}

func (c *Coalescer) flushLocked(ctx context.Context, rb *runBuf, final bool, override *adapter.OutboundMsg) {
	t := rb.target
	caps := t.Adapter.Capabilities()

	msg := adapter.OutboundMsg{
		ChatID:   t.ChatID,
		ThreadID: t.ThreadID,
		Text:     rb.text.String(),
		Degraded: rb.degradedNote,
	}
	if override != nil {
		if override.Text != "" {
			msg.Text = override.Text
		}
		if override.Card != nil {
			msg.Card = override.Card
		}
		if override.Degraded != "" {
			msg.Degraded = mergeDegraded(msg.Degraded, override.Degraded)
		}
	}
	if msg.ThreadID != "" && !caps.Thread {
		msg.ReplyTo = t.ReplyTo
		msg.Degraded = mergeDegraded(msg.Degraded, "（该渠道不支持话题，已改为引用回复）")
	}

	// 1. 不支持原地卡片更新的渠道（如钉钉）：中间增量持续缓冲，终态一次发新消息并显式标注降级。
	updater, canPatch := t.Adapter.(adapter.CardUpdater)
	if !caps.CardPatch || !canPatch {
		if !final {
			return
		}
		note := "（该渠道不支持流式卡片更新，已降级为整卡投递）"
		msg.Degraded = mergeDegraded(msg.Degraded, note)
		c.recordDegrade(t, "patch", "new_message", "unsupported_card_patch")
		if ref, err := t.Adapter.RenderAndSend(ctx, t.Config, msg); err == nil {
			rb.pendingRunes = 0
			rb.messageID = ref.ProviderMessageID
			notifySent(t, ref, msgKind(msg))
		} else {
			c.opts.Log.Error("stream fallback send failed", "run", t.RunID, "channel", t.ChannelID, "err", err)
		}
		return
	}

	// 2. 首次刷出：发出初始流式卡片并记录 messageID。
	if rb.messageID == "" {
		ref, err := t.Adapter.RenderAndSend(ctx, t.Config, msg)
		if err != nil {
			c.opts.Log.Error("stream initial send failed", "run", t.RunID, "channel", t.ChannelID, "err", err)
			return
		}
		rb.messageID = ref.ProviderMessageID
		if rb.messageID == "" {
			rb.messageID = "stream:" + t.RunID
		}
		rb.pendingRunes = 0
		notifySent(t, ref, msgKind(msg))
		return
	}

	// 3. 已有卡片：先过 Redis/内存 2 QPS 单卡令牌桶。
	key := "sb:rl:card:" + t.ChannelID + ":" + rb.messageID
	allowed, retryAfter, _ := c.opts.Limiter.Allow(ctx, key)
	if !allowed {
		if !final {
			// 中间增量遇到本地 2 QPS 限流：继续合并并在补桶后定时刷出，防止放大刷卡次数。
			wait := max(retryAfter, 50*time.Millisecond)
			runID := t.RunID
			stopTimer(rb)
			rb.timer = time.AfterFunc(wait, func() { c.flushByTimer(runID) })
			return
		}
		// 终态遇到限流：直接进入二级/三级降级（每级最多 1 次）。
		c.degradeReplaceOrNew(ctx, rb, updater, msg, "local_rate_limit_2qps")
		return
	}

	// Level 1: PatchCard
	if err := updater.PatchCard(ctx, t.Config, rb.messageID, msg); err == nil {
		rb.pendingRunes = 0
		return
	} else {
		reason := classifyReason(err)
		c.degradeReplaceOrNew(ctx, rb, updater, msg, reason)
	}
}

// degradeReplaceOrNew 执行三级降级的后两级：replace（最多 1 次）→ new_message（最多 1 次），绝不静默。
func (c *Coalescer) degradeReplaceOrNew(ctx context.Context, rb *runBuf, updater adapter.CardUpdater, base adapter.OutboundMsg, reason string) {
	t := rb.target

	// Level 2: ReplaceCard（最多 1 次）
	c.recordDegrade(t, "patch", "replace", reason)
	replaceNote := "（卡片流式更新触发限流/异常，已降级为替换卡片）"
	replaceMsg := base
	replaceMsg.Degraded = mergeDegraded(base.Degraded, replaceNote)
	if ref, err := updater.ReplaceCard(ctx, t.Config, rb.messageID, replaceMsg); err == nil {
		if ref.ProviderMessageID != "" {
			rb.messageID = ref.ProviderMessageID
		}
		rb.degradedNote = mergeDegraded(rb.degradedNote, replaceNote)
		rb.pendingRunes = 0
		notifySent(t, ref, "card_replace")
		return
	} else {
		reason = classifyReason(err)
	}

	// Level 3: New Message（最多 1 次）
	c.recordDegrade(t, "replace", "new_message", reason)
	newNote := "（卡片更新受限流/429影响，已降级为新消息投递）"
	newMsg := base
	newMsg.Degraded = mergeDegraded(base.Degraded, newNote)
	if ref, err := t.Adapter.RenderAndSend(ctx, t.Config, newMsg); err == nil {
		if ref.ProviderMessageID != "" {
			rb.messageID = ref.ProviderMessageID
		}
		rb.degradedNote = mergeDegraded(rb.degradedNote, newNote)
		rb.pendingRunes = 0
		notifySent(t, ref, msgKind(newMsg))
	} else {
		c.opts.Log.Error("stream level-3 new_message failed", "run", t.RunID, "channel", t.ChannelID, "err", err)
	}
}

func (c *Coalescer) recordDegrade(t Target, from, to, reason string) {
	c.opts.Log.Warn("stream card degraded",
		"run", t.RunID, "channel", t.ChannelID, "provider", t.Provider,
		"from", from, "to", to, "reason", reason)
	if t.OnDegraded != nil {
		t.OnDegraded(t.RunID, from, to, reason)
	}
}

func classifyReason(err error) string {
	var rl *adapter.RateLimitError
	if errors.As(err, &rl) {
		return "http_429"
	}
	return "patch_error"
}

func stopTimer(rb *runBuf) {
	if rb.timer != nil {
		rb.timer.Stop()
		rb.timer = nil
	}
}

func notifySent(t Target, ref adapter.MessageRef, kind string) {
	if t.OnSent != nil {
		t.OnSent(ref, kind)
	}
}

func msgKind(m adapter.OutboundMsg) string {
	if m.Card != nil {
		return "card"
	}
	return "text"
}

func mergeDegraded(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || strings.Contains(a, b) {
		return a
	}
	return a + b
}

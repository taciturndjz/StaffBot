package stream

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	kitredis "staffbot/kit/redis"
	"staffbot/services/im-gateway/adapter"
)

type stubAdapter struct {
	mu         sync.Mutex
	caps       adapter.Capabilities
	sends      []adapter.OutboundMsg
	patches    []adapter.OutboundMsg
	replaces   []adapter.OutboundMsg
	patchErr   error
	replaceErr error
	nextMsgSeq int
}

func (s *stubAdapter) Provider() string                   { return "feishu" }
func (s *stubAdapter) Capabilities() adapter.Capabilities { return s.caps }
func (s *stubAdapter) VerifyAndParse(*http.Request, []byte, adapter.ChannelConfig) (*adapter.InboundEvent, error) {
	return nil, nil
}
func (s *stubAdapter) RenderAndSend(_ context.Context, _ adapter.ChannelConfig, msg adapter.OutboundMsg) (adapter.MessageRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextMsgSeq++
	s.sends = append(s.sends, msg)
	return adapter.MessageRef{ProviderMessageID: "msg-1"}, nil
}
func (s *stubAdapter) PatchCard(_ context.Context, _ adapter.ChannelConfig, _ string, msg adapter.OutboundMsg) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.patchErr != nil {
		return s.patchErr
	}
	s.patches = append(s.patches, msg)
	return nil
}
func (s *stubAdapter) ReplaceCard(_ context.Context, _ adapter.ChannelConfig, _ string, msg adapter.OutboundMsg) (adapter.MessageRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaceErr != nil {
		return adapter.MessageRef{}, s.replaceErr
	}
	s.replaces = append(s.replaces, msg)
	return adapter.MessageRef{ProviderMessageID: "msg-2"}, nil
}

// 验收项 1：1000 次 delta 经 400ms / 480 字符 coalescer + 2 QPS 令牌桶合并后，实际 patch 次数远低于阈值，且最终文本零丢失、乱序 seq 丢弃。
func TestCoalescer1000Deltas(t *testing.T) {
	ad := &stubAdapter{caps: adapter.Capabilities{Thread: true, Cards: true, CardPatch: true}}
	lim := kitredis.NewMemoryLimiter(kitredis.TokenBucketConfig{Rate: 2, Burst: 2})
	c := NewCoalescer(Options{FlushInterval: 400 * time.Millisecond, FlushChars: 480, Limiter: lim})

	target := Target{RunID: "run-1000", ChannelID: "ch-1", Provider: "feishu", ChatID: "c1", Adapter: ad}
	ctx := context.Background()

	var want strings.Builder
	for i := 1; i <= 1000; i++ {
		chunk := "0123456789" // 10 runes × 1000 = 10,000 runes
		want.WriteString(chunk)
		c.PushDelta(ctx, target, int64(i), chunk)
	}
	// 注入乱序/重复 seq，应被直接丢弃
	c.PushDelta(ctx, target, 500, "DUPLICATE_SHOULD_DROP")

	handled := c.Finalize(ctx, target, 1001, adapter.OutboundMsg{Text: want.String()})
	if !handled {
		t.Fatal("expected Finalize to handle final message on active stream")
	}

	ad.mu.Lock()
	defer ad.mu.Unlock()
	totalOps := len(ad.sends) + len(ad.patches) + len(ad.replaces)
	// 1000 次 delta 在 2 QPS 限流与 480 字符聚合下，总写操作应远小于 1000（预期 ≤ 5）
	if totalOps > 5 {
		t.Fatalf("too many outbound calls for 1000 deltas: sends=%d patches=%d replaces=%d",
			len(ad.sends), len(ad.patches), len(ad.replaces))
	}
	// 校验最终输出完整且不含重复丢弃片段
	var lastText string
	switch {
	case len(ad.replaces) > 0:
		lastText = ad.replaces[len(ad.replaces)-1].Text
	case len(ad.patches) > 0:
		lastText = ad.patches[len(ad.patches)-1].Text
	default:
		lastText = ad.sends[len(ad.sends)-1].Text
	}
	if lastText != want.String() {
		t.Fatalf("final text mismatch: got len=%d want len=%d", len(lastText), want.Len())
	}
}

// 验收项 2：触发 HTTP 429 时按三级降级（patch → replace → new_message）一次成功并在卡片与审计钩子显式标注。
func TestThreeLevelDegradation429(t *testing.T) {
	err429 := &adapter.RateLimitError{RetryAfter: 500 * time.Millisecond}

	t.Run("patch_429_degrades_to_replace", func(t *testing.T) {
		ad := &stubAdapter{caps: adapter.Capabilities{Cards: true, CardPatch: true}, patchErr: err429}
		c := NewCoalescer(Options{FlushChars: 4, Limiter: kitredis.NewMemoryLimiter(kitredis.TokenBucketConfig{Rate: 100, Burst: 100})})
		var steps []string
		target := Target{
			RunID: "run-429-l2", ChannelID: "ch-1", Provider: "feishu", ChatID: "c1", Adapter: ad,
			OnDegraded: func(_, from, to, reason string) { steps = append(steps, from+"->"+to+":"+reason) },
		}
		ctx := context.Background()
		c.PushDelta(ctx, target, 1, "abcd") // 首次发出初始卡
		c.PushDelta(ctx, target, 2, "efgh") // 第二次 patch 遇 429 → 降级 replace 一次成功

		if len(ad.replaces) != 1 || len(ad.sends) != 1 {
			t.Fatalf("want 1 initial send + 1 replace, got sends=%d replaces=%d", len(ad.sends), len(ad.replaces))
		}
		if ad.replaces[0].Degraded == "" {
			t.Fatal("replace message must contain visible Degraded annotation")
		}
		if len(steps) != 1 || steps[0] != "patch->replace:http_429" {
			t.Fatalf("unexpected degrade audit trail: %#v", steps)
		}
	})

	t.Run("patch_and_replace_429_degrades_to_new_message", func(t *testing.T) {
		ad := &stubAdapter{caps: adapter.Capabilities{Cards: true, CardPatch: true}, patchErr: err429, replaceErr: err429}
		c := NewCoalescer(Options{FlushChars: 4, Limiter: kitredis.NewMemoryLimiter(kitredis.TokenBucketConfig{Rate: 100, Burst: 100})})
		var steps []string
		target := Target{
			RunID: "run-429-l3", ChannelID: "ch-1", Provider: "feishu", ChatID: "c1", Adapter: ad,
			OnDegraded: func(_, from, to, reason string) { steps = append(steps, from+"->"+to+":"+reason) },
		}
		ctx := context.Background()
		c.PushDelta(ctx, target, 1, "abcd") // 初始发送
		c.PushDelta(ctx, target, 2, "efgh") // patch 429 → replace 429 → new_message 一次成功

		if len(ad.sends) != 2 {
			t.Fatalf("want 2 sends (initial + 1 level-3 fallback), got %d", len(ad.sends))
		}
		if ad.sends[1].Degraded == "" {
			t.Fatal("level-3 new_message must contain visible Degraded annotation")
		}
		if len(steps) != 2 || steps[0] != "patch->replace:http_429" || steps[1] != "replace->new_message:http_429" {
			t.Fatalf("unexpected degrade audit trail: %#v", steps)
		}
	})

	t.Run("channel_without_card_patch_degrades_visibly", func(t *testing.T) {
		ad := &stubAdapter{caps: adapter.Capabilities{Cards: true, CardPatch: false}}
		c := NewCoalescer(Options{FlushChars: 4})
		var steps []string
		target := Target{
			RunID: "run-ding", ChannelID: "ch-2", Provider: "dingtalk", ChatID: "c1", Adapter: ad,
			OnDegraded: func(_, from, to, reason string) { steps = append(steps, from+"->"+to+":"+reason) },
		}
		ctx := context.Background()
		c.PushDelta(ctx, target, 1, "abcd")
		c.PushDelta(ctx, target, 2, "efgh")
		if len(ad.sends) != 0 {
			t.Fatalf("non-patchable channel should buffer until Finalize, got %d sends", len(ad.sends))
		}
		c.Finalize(ctx, target, 3, adapter.OutboundMsg{Text: "abcdefgh"})
		if len(ad.sends) != 1 || ad.sends[0].Degraded == "" {
			t.Fatalf("expected 1 visibly degraded final message, got sends=%d degraded=%q", len(ad.sends), ad.sends[0].Degraded)
		}
		if len(steps) != 1 || steps[0] != "patch->new_message:unsupported_card_patch" {
			t.Fatalf("unexpected degrade audit: %#v", steps)
		}
	})
}

// OnStop 打回重做：ResetText 必须清掉未定稿缓冲（保留卡片 messageID），
// 否则被否决的第一遍文本会和重试答案拼成两段。
func TestResetTextDropsRejectedDraft(t *testing.T) {
	ad := &stubAdapter{caps: adapter.Capabilities{Thread: true, Cards: true, CardPatch: true}}
	lim := kitredis.NewMemoryLimiter(kitredis.TokenBucketConfig{Rate: 100, Burst: 100})
	c := NewCoalescer(Options{FlushInterval: time.Hour, FlushChars: 6, Limiter: lim})
	target := Target{RunID: "run-reset", ChannelID: "ch-1", Provider: "feishu", ChatID: "c1", Adapter: ad}
	ctx := context.Background()

	c.PushDelta(ctx, target, 1, "第一遍被否决的草稿")
	ad.mu.Lock()
	sendsBefore := len(ad.sends)
	ad.mu.Unlock()
	if sendsBefore == 0 {
		t.Fatal("首段应已刷出初始卡片")
	}

	c.ResetText("run-reset")
	c.PushDelta(ctx, target, 2, "重试后的答案")
	if handled := c.Finalize(ctx, target, 3, adapter.OutboundMsg{Text: "重试后的答案"}); !handled {
		t.Fatal("应合并更新到同一张卡片")
	}

	ad.mu.Lock()
	defer ad.mu.Unlock()
	last := ad.patches[len(ad.patches)-1].Text
	if strings.Contains(last, "第一遍") {
		t.Fatalf("被否决的草稿必须被清掉: %q", last)
	}
	if !strings.Contains(last, "重试后的答案") {
		t.Fatalf("重试答案缺失: %q", last)
	}
}

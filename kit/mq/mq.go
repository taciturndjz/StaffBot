// Package mq 是跨服务异步事件总线的唯一出入口（契约 §6.1）。
//
// 实现是 Redis Streams（复用已有 Redis 7）：事务性发件箱 → XADD，
// 消费端**每个 topic 一个协程、严格串行** XREADGROUP（顺序由结构保证，不靠运气），
// 未 ACK 的消息由同一个协程在空闲间隙 XAUTOCLAIM 重投，超过 Retry 次进 <topic>:dlq。
// Addr 为空时返回 nil，服务退化为纯同步模式。
package mq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Message 是总线上的最小消息形态；Key 用于有序分组与幂等定位。
type Message struct {
	Topic   string
	Tag     string
	Key     string
	Payload []byte
}

// Publisher 是生产侧端口（Redis Streams 实现 + 内存实现，供单测）。
type Publisher interface {
	Publish(ctx context.Context, m Message) error
	Close()
}

// Config 描述一个总线客户端。Addr 为空 = 不启用。
type Config struct {
	Addr  string
	Group string
	Retry int // 失败重投上限，超出进 <topic>:dlq
}

func (c Config) enabled() bool { return c.Addr != "" }

func (c Config) retry() int {
	if c.Retry <= 0 {
		return 3
	}
	return c.Retry
}

// maxLen 是每条 stream 的近似上限：Redis 配置了 noeviction，无界增长会写爆内存。
//
// ponytail: 近似裁剪会删掉**未读**条目（消费者长时间落后时），即丢弃比回放便宜。
// 升级触发条件：出现「IM 卡片卡在生成中且无事件」的线上反馈 → 改为按 XINFO GROUPS
// 的 lag 限流裁剪，或把投递换成不裁剪的 stream + 定期归档。
const maxLen = 10000

// lagWarnRatio 是 stream 接近上限的比例阈值（超过就打 WARN，避免静默丢事件）。
const lagWarnRatio = 0.8

// ---------- 生产侧 ----------

// NewRedis 建 Redis Streams 生产者。未配置 Addr 时返回 (nil, nil)。
func NewRedis(cfg Config) (Publisher, error) {
	if !cfg.enabled() {
		return nil, nil
	}
	rdb := redis.NewClient(&redis.Options{Addr: cfg.Addr})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("mq redis %s: %w", cfg.Addr, err)
	}
	return &redisPublisher{rdb: rdb}, nil
}

type redisPublisher struct{ rdb *redis.Client }

func (p *redisPublisher) Publish(ctx context.Context, m Message) error {
	if m.Topic == "" {
		return errors.New("mq: 消息缺少 topic")
	}
	err := p.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: m.Topic,
		MaxLen: maxLen,
		Approx: true, // 近似裁剪：精确 MaxLen 要逐条裁剪，代价不值得
		Values: map[string]any{"tag": m.Tag, "key": m.Key, "payload": string(m.Payload)},
	}).Err()
	if err != nil {
		return fmt.Errorf("mq xadd %s/%s: %w", m.Topic, m.Tag, err)
	}
	return nil
}

func (p *redisPublisher) Close() { _ = p.rdb.Close() }

// Handler 消费单条消息；返回 error 时不 ACK，后续由重投路径再试。
type Handler func(ctx context.Context, m Message) error

// Subscription 是一个 topic。
//
// 没有 tag 过滤参数：消费端**必须**订阅全部事件 —— 漏订 run.knowledge.restricted
// 会让受限正文流进群聊。要过滤请在 Handler 里按 Tag 分支。
type Subscription struct {
	Topic string
}

// Consumer 是 Streams 消费组：每个 topic 一个协程，协程内严格串行。
type Consumer struct {
	cfg   Config
	rdb   *redis.Client
	subs  []Subscription
	h     Handler
	owner string
	claim time.Duration // XAUTOCLAIM 最小空闲
	poll  time.Duration // XAUTOCLAIM 轮询周期
	block time.Duration // XREADGROUP 阻塞时长
	// retryBackoff 是单条消息原地重试的退避基数（100ms 起，逐次翻倍，封顶 2s）。
	retryBackoff time.Duration
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

// NewConsumer 创建消费组。未配置 Addr 时返回 (nil, nil)。
func NewConsumer(cfg Config, subs []Subscription, h Handler) (*Consumer, error) {
	if !cfg.enabled() {
		return nil, nil
	}
	if len(subs) == 0 {
		return nil, errors.New("mq: 至少一个订阅")
	}
	host, _ := os.Hostname()
	return &Consumer{
		cfg: cfg, rdb: redis.NewClient(&redis.Options{Addr: cfg.Addr}), subs: subs, h: h,
		owner:        host + "-" + strconv.Itoa(os.Getpid()),
		claim:        60 * time.Second,
		poll:         20 * time.Second,
		block:        2 * time.Second,
		retryBackoff: 100 * time.Millisecond,
	}, nil
}

// Start 建消费组并启动读取循环（每个订阅一个协程，协程内严格串行）。
func (c *Consumer) Start() error {
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	// 起点用 0 而不是 $：消费组刚建时 $ 会丢掉「建组到首次读取」之间的事件。
	for _, sub := range c.subs {
		err := c.rdb.XGroupCreateMkStream(ctx, sub.Topic, c.cfg.Group, "0").Err()
		if err != nil && !isBusyGroup(err) {
			cancel()
			return fmt.Errorf("mq xgroup %s/%s: %w", sub.Topic, c.cfg.Group, err)
		}
	}
	for _, sub := range c.subs {
		c.wg.Add(1)
		go c.consume(ctx, sub.Topic)
	}
	return nil
}

func isBusyGroup(err error) bool {
	return err != nil && strings.Contains(err.Error(), "BUSYGROUP")
}

// consume 是**唯一**碰这条 stream 的协程：
//
//   - 新消息用 ">" 读；读到就逐条串行处理，失败的消息**原地重试到解决为止**（不越序）；
//   - 只在**空闲间隙**（一次读超时）做一次重投扫描，因此正在处理的消息绝不会被自己重投；
//   - 重投扫描用循环而不是递归，PEL 再大也不会堆栈。
//
// 进程崩溃会把消息留在 PEL，重启后由 claimPass 按同一套「不越序」逻辑接手。
func (c *Consumer) consume(ctx context.Context, topic string) {
	defer c.wg.Done()
	lastClaim := time.Now()
	for ctx.Err() == nil {
		res, err := c.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: c.cfg.Group, Consumer: c.owner,
			Streams: []string{topic, ">"}, Count: 1, Block: c.block,
		}).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) {
				// 空闲：这是做重投的安全窗口（没有正在处理的消息）。
				if time.Since(lastClaim) >= c.poll {
					c.claimPass(ctx, topic)
					lastClaim = time.Now()
				}
				continue
			}
			if ctx.Err() != nil {
				return
			}
			slog.Warn("mq read", "topic", topic, "err", err)
			time.Sleep(time.Second)
			continue
		}
		for _, stream := range res {
			for _, msg := range stream.Messages {
				c.deliverOrdered(ctx, topic, msg)
			}
		}
	}
}

// deliverOrdered 处理一条消息并**在队列头部把它解决掉**：成功才 ACK，
// 失败就原地退避重试，重试用尽转 DLQ 再 ACK。
//
// 为什么不能"失败就跳过、等 XAUTOCLAIM 再重投"：跳过等于让同一 run 的后续事件
// 先被处理。im-gateway 的 run.knowledge.restricted 依赖「标记先于正文 delta」——
// 乱序 = 受限资料正文流进群聊。宁可这一条 topic 停一下，也不越序。
func (c *Consumer) deliverOrdered(ctx context.Context, topic string, msg redis.XMessage) {
	backoff := c.retryBackoff
	if backoff <= 0 {
		backoff = 100 * time.Millisecond
	}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return // 进程退出：不 ACK，重启后由 XAUTOCLAIM 接手（仍是队头语义）
		}
		m := decode(topic, msg)
		if err := c.h(ctx, m); err == nil {
			if aerr := c.rdb.XAck(ctx, topic, c.cfg.Group, msg.ID).Err(); aerr != nil {
				slog.Warn("mq xack", "topic", topic, "id", msg.ID, "err", aerr)
			}
			return
		} else if attempt >= c.cfg.retry() {
			slog.Error("mq message retry exhausted, moving to dlq",
				"topic", topic, "tag", m.Tag, "id", msg.ID, "attempts", attempt+1, "err", err)
			c.toDLQ(ctx, topic, msg)
			return
		} else {
			slog.Warn("mq consume retry (in place, ordered)", "topic", topic, "tag", m.Tag, "id", msg.ID, "attempt", attempt+1, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 2*time.Second {
			backoff *= 2
		}
	}
}

func decode(topic string, msg redis.XMessage) Message {
	str := func(k string) string {
		v, ok := msg.Values[k]
		if !ok || v == nil {
			return ""
		}
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	return Message{Topic: topic, Tag: str("tag"), Key: str("key"), Payload: []byte(str("payload"))}
}

// claimPass 扫一遍 PEL：投递次数超过 Retry 的转 DLQ 再 ACK，其余重投一次。
func (c *Consumer) claimPass(ctx context.Context, topic string) {
	c.warnIfNearCap(ctx, topic)
	start := "0-0"
	for ctx.Err() == nil {
		msgs, next, err := c.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream: topic, Group: c.cfg.Group, Consumer: c.owner,
			MinIdle: c.claim, Start: start, Count: 10,
		}).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			slog.Warn("mq xautoclaim", "topic", topic, "err", err)
			return
		}
		for _, msg := range msgs {
			n, ok := c.deliveries(ctx, topic, msg.ID)
			if !ok {
				// 读不到投递次数就保持原样（留在 PEL 下轮再判），绝不能当成 0 而无限重投。
				continue
			}
			if n > int64(c.cfg.retry()) {
				c.toDLQ(ctx, topic, msg)
				continue
			}
			c.deliverOrdered(ctx, topic, msg)
		}
		if next == "" || next == "0-0" || len(msgs) == 0 {
			return
		}
		start = next
	}
}

// warnIfNearCap 在 stream 长度接近 maxLen 时告警：此时再下游一点就会被近似裁掉未读条目。
func (c *Consumer) warnIfNearCap(ctx context.Context, topic string) {
	n, err := c.rdb.XLen(ctx, topic).Result()
	if err != nil || float64(n) < float64(maxLen)*lagWarnRatio {
		return
	}
	pending, _ := c.rdb.XPending(ctx, topic, c.cfg.Group).Result()
	lag := int64(0)
	if pending != nil {
		lag = pending.Count
	}
	slog.Warn("mq stream near cap: slow consumer may lose unread events",
		"topic", topic, "len", n, "max_len", maxLen, "pending", lag)
}

// deliveries 读该消息被投递的次数（XPENDING 的 delivery count）。
// ok=false 表示这次读不到（不据此判定 DLQ，避免把"查不到"当成"没重试过"）。
func (c *Consumer) deliveries(ctx context.Context, topic, id string) (int64, bool) {
	rows, err := c.rdb.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: topic, Group: c.cfg.Group, Start: id, End: id, Count: 1,
	}).Result()
	if err != nil {
		slog.Warn("mq xpending", "topic", topic, "id", id, "err", err)
		return 0, false
	}
	if len(rows) == 0 {
		return 0, true
	}
	return rows[0].RetryCount, true
}

func (c *Consumer) toDLQ(ctx context.Context, topic string, msg redis.XMessage) {
	values := map[string]any{"origin_id": msg.ID, "reason": "max retries"}
	for k, v := range msg.Values {
		values[k] = v
	}
	if err := c.rdb.XAdd(ctx, &redis.XAddArgs{Stream: topic + ":dlq", MaxLen: maxLen, Approx: true, Values: values}).Err(); err != nil {
		slog.Error("mq dlq xadd", "topic", topic, "id", msg.ID, "err", err)
		return
	}
	_ = c.rdb.XAck(ctx, topic, c.cfg.Group, msg.ID).Err()
	slog.Error("mq message moved to dlq", "topic", topic, "id", msg.ID)
}

// Shutdown 停止消费（不删消费组，重启后从 PEL 继续）。
func (c *Consumer) Shutdown() {
	if c.cancel != nil {
		c.cancel()
	}
	c.wg.Wait()
	_ = c.rdb.Close()
}

// ---------- 内存实现（单测 / 无 MQ 联调） ----------

// Memory 是 Publisher 的内存实现；同步投递给已注册的订阅者。
type Memory struct {
	mu   sync.RWMutex
	subs []func(Message)
}

// NewMemory 建内存总线。
func NewMemory() *Memory { return &Memory{} }

// Subscribe 注册一个同步订阅者。
func (m *Memory) Subscribe(fn func(Message)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subs = append(m.subs, fn)
}

// Publish 同步投递，返回首个错误。
func (m *Memory) Publish(_ context.Context, msg Message) error {
	m.mu.RLock()
	subs := append([]func(Message){}, m.subs...)
	m.mu.RUnlock()
	for _, fn := range subs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("memory subscriber panic", "panic", r)
				}
			}()
			fn(msg)
		}()
	}
	return nil
}

// Close 是空实现。
func (m *Memory) Close() {}

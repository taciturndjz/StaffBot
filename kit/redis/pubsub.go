package redis

import (
	"context"
	"log/slog"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// CancelChannel 是取消广播的 Redis Pub/Sub 频道（全局唯一，消息体是 run_id）。
const CancelChannel = "sb:run:cancel"

// CancelBus 把「取消某个 run」的意图广播出去，让持有该 run goroutine 的副本收到。
//
// 语义边界（重要）：Pub/Sub 是**至多一次**投递，订阅断开期间的消息会丢。
// 所以库里 `run.status` 仍是权威（Cancel 先落 cancelled 再广播），
// 广播只负责「尽快停下」，不负责「最终一致」——最坏情况是 goroutine 多跑一会儿，
// 然后被终态 CAS / 取消检查拦住。
type CancelBus interface {
	Publish(ctx context.Context, runID string) error
	// Subscribe 阻塞运行直到 ctx 结束；onCancel 在每次收到广播时调用。
	Subscribe(ctx context.Context, onCancel func(runID string))
}

// NewCancelBus 建广播器：addr 为空退化为进程内实现（单机/离线单测）。
func NewCancelBus(addr string, log *slog.Logger) (CancelBus, func() error) {
	if addr == "" {
		return NewMemoryCancelBus(), func() error { return nil }
	}
	if log == nil {
		log = slog.Default()
	}
	cli := goredis.NewClient(&goredis.Options{
		Addr:         addr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
	})
	return &RedisCancelBus{client: cli, log: log}, cli.Close
}

// RedisCancelBus 是跨副本实现。
type RedisCancelBus struct {
	client *goredis.Client
	log    *slog.Logger
}

func (b *RedisCancelBus) Publish(ctx context.Context, runID string) error {
	if runID == "" {
		return nil
	}
	return b.client.Publish(ctx, CancelChannel, runID).Err()
}

func (b *RedisCancelBus) Subscribe(ctx context.Context, onCancel func(runID string)) {
	sub := b.client.Subscribe(ctx, CancelChannel)
	defer func() { _ = sub.Close() }()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if msg.Payload != "" {
				onCancel(msg.Payload)
			}
		}
	}
}

// MemoryCancelBus 是同进程实现：订阅者收到本进程内的广播。
//
// 它让「单副本部署」与「多副本部署」走**同一套调用路径**（不需要 if addr=="" 分支），
// 也让跨副本场景可以在单测里用两个 Service 共享一个 bus 复现。
type MemoryCancelBus struct {
	mu   sync.RWMutex
	subs map[int]func(string)
	next int
}

func NewMemoryCancelBus() *MemoryCancelBus {
	return &MemoryCancelBus{subs: map[int]func(string){}}
}

func (b *MemoryCancelBus) Publish(_ context.Context, runID string) error {
	if runID == "" {
		return nil
	}
	b.mu.RLock()
	handlers := make([]func(string), 0, len(b.subs))
	for _, h := range b.subs {
		handlers = append(handlers, h)
	}
	b.mu.RUnlock()
	for _, h := range handlers {
		h(runID)
	}
	return nil
}

func (b *MemoryCancelBus) Subscribe(ctx context.Context, onCancel func(runID string)) {
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = onCancel
	b.mu.Unlock()
	<-ctx.Done()
	// 退出必须注销：否则 ctx 结束后闭包仍被 bus 持有（goroutine/内存泄漏），
	// 且往已结束的 Service 投递取消是隐性 bug。
	b.mu.Lock()
	delete(b.subs, id)
	b.mu.Unlock()
}

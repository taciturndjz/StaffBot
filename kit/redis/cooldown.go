package redis

import (
	"context"
	"errors"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Cooldown 是「某键在 TTL 内不能再次触发」的防刷窗口。
//
// 为什么不用进程内 map：多副本时催办冷却会变成「每副本各刷一次」——
// 3 副本 = 用户能连催 3 次，产品承诺的 10 分钟形同虚设。
type Cooldown interface {
	// Remaining 返回剩余冷却时间；<=0 表示可以触发。
	Remaining(ctx context.Context, key string) (time.Duration, error)
	// Mark 开始一段冷却。
	Mark(ctx context.Context, key string, ttl time.Duration) error
}

// RedisCooldown 把冷却存 Redis（跨副本共享）。
type RedisCooldown struct {
	client *goredis.Client
}

// NewCooldown 建冷却窗口：addr 为空退化为内存实现（离线单测零依赖）。
// Redis 命令失败时**不静默降级**：返回错误由调用方决定（催办是软约束，调用方按放行处理）。
func NewCooldown(addr string) (Cooldown, func() error) {
	if addr == "" {
		return NewMemoryCooldown(), func() error { return nil }
	}
	cli := goredis.NewClient(&goredis.Options{
		Addr:         addr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
	})
	return &RedisCooldown{client: cli}, cli.Close
}

func (c *RedisCooldown) Remaining(ctx context.Context, key string) (time.Duration, error) {
	ttl, err := c.client.TTL(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	// TTL 返回 -1（无过期）/ -2（键不存在）都表示「没有冷却」。
	if ttl <= 0 {
		return 0, nil
	}
	return ttl, nil
}

func (c *RedisCooldown) Mark(ctx context.Context, key string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("cooldown: ttl 必须为正")
	}
	// SET ... PX 是单命令原子：不存在「查到没有 → 再写」的竞态窗口。
	return c.client.Set(ctx, key, 1, ttl).Err()
}

// MemoryCooldown 与 RedisCooldown 同语义的单机实现（测试与无 Redis 本地开发）。
type MemoryCooldown struct {
	mu    sync.Mutex
	until map[string]time.Time
	Now   func() time.Time
}

func NewMemoryCooldown() *MemoryCooldown {
	return &MemoryCooldown{until: map[string]time.Time{}, Now: time.Now}
}

func (c *MemoryCooldown) Remaining(_ context.Context, key string) (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if until, ok := c.until[key]; ok && until.After(now) {
		return until.Sub(now), nil
	}
	// 顺手清理过期项，避免长期运行的进程里 map 无限增长。
	delete(c.until, key)
	return 0, nil
}

func (c *MemoryCooldown) Mark(_ context.Context, key string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("cooldown: ttl 必须为正")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until[key] = c.Now().Add(ttl)
	return nil
}

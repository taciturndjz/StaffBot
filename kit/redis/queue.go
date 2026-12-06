package redis

import (
	"context"
	"errors"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// ErrQueueFull 表示队列达到深度上限（调用方据此返回 429，而不是静默丢弃）。
var ErrQueueFull = errors.New("queue full")

// QueueConfig 控制有界 FIFO 队列的深度与 TTL。
type QueueConfig struct {
	MaxDepth int           // 默认 20
	TTL      time.Duration // 默认 30m：空闲队列自动过期，不靠调用方记得清理
}

func (c QueueConfig) withDefaults() QueueConfig {
	if c.MaxDepth <= 0 {
		c.MaxDepth = 20
	}
	if c.TTL <= 0 {
		c.TTL = 30 * time.Minute
	}
	return c
}

// Queue 是一个「有界 + 带 TTL + 精确一次消费」的 FIFO，键由调用方给（业务前缀在调用方）。
type Queue interface {
	Push(ctx context.Context, key, text string) (depth int, err error)
	Drain(ctx context.Context, key string) ([]string, error)
	Clear(ctx context.Context, key string) error
}

// pushScript 原子地「查深度 → 入队 → 续 TTL」：分两步做时并发 push 会突破上限。
// KEYS[1]=queue; ARGV[1]=text, ARGV[2]=max_depth, ARGV[3]=ttl_seconds.
var pushScript = goredis.NewScript(`
local n = redis.call('LLEN', KEYS[1])
if n >= tonumber(ARGV[2]) then return -1 end
redis.call('RPUSH', KEYS[1], ARGV[1])
redis.call('EXPIRE', KEYS[1], ARGV[3])
return n + 1
`)

// drainScript 原子地「整批读出 → 删除」。
//
// 为什么不是 LPOP 循环：进程在循环中途崩溃会丢掉剩下的消息（用户说了话，模型没收到）。
// 为什么不是先 LRANGE 再单独 DEL：两步之间崩溃会**重复注入**（模型重复执行副作用工具）。
// 取舍：整批读出后立刻删 —— 宁可极端崩溃时丢一批，也不重复执行副作用。
var drainScript = goredis.NewScript(`
local items = redis.call('LRANGE', KEYS[1], 0, -1)
if #items > 0 then redis.call('DEL', KEYS[1]) end
return items
`)

// RedisQueue 是多副本共享的有界队列（生产/集成）。
type RedisQueue struct {
	client *goredis.Client
	cfg    QueueConfig
	own    bool
}

// NewQueue 建一个队列：addr 为空退化为单机内存实现（离线单测/本地开发零依赖）。
func NewQueue(addr string, cfg QueueConfig) (Queue, func() error) {
	cfg = cfg.withDefaults()
	if addr == "" {
		return NewMemoryQueue(cfg), func() error { return nil }
	}
	cli := goredis.NewClient(&goredis.Options{
		Addr:         addr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
	})
	return &RedisQueue{client: cli, cfg: cfg, own: true}, cli.Close
}

func (q *RedisQueue) Push(ctx context.Context, key, text string) (int, error) {
	n, err := pushScript.Run(ctx, q.client, []string{key},
		text, q.cfg.MaxDepth, int(q.cfg.TTL.Seconds())).Int()
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, ErrQueueFull
	}
	return n, nil
}

func (q *RedisQueue) Drain(ctx context.Context, key string) ([]string, error) {
	items, err := drainScript.Run(ctx, q.client, []string{key}).StringSlice()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	return items, err
}

func (q *RedisQueue) Clear(ctx context.Context, key string) error {
	return q.client.Del(ctx, key).Err()
}

// MemoryQueue 与 RedisQueue 同语义的单机实现（`make test` 全程离线）。
type MemoryQueue struct {
	mu    sync.Mutex
	cfg   QueueConfig
	items map[string][]string
}

func NewMemoryQueue(cfg QueueConfig) *MemoryQueue {
	return &MemoryQueue{cfg: cfg.withDefaults(), items: map[string][]string{}}
}

func (q *MemoryQueue) Push(_ context.Context, key, text string) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items[key]) >= q.cfg.MaxDepth {
		return 0, ErrQueueFull
	}
	q.items[key] = append(q.items[key], text)
	return len(q.items[key]), nil
}

func (q *MemoryQueue) Drain(_ context.Context, key string) ([]string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items[key]
	delete(q.items, key)
	return items, nil
}

func (q *MemoryQueue) Clear(_ context.Context, key string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.items, key)
	return nil
}

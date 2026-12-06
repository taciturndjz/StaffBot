package redis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Locker 是会话串行租约（LeaseManager）：同一 key 的 Acquire 严格串行，
// 返回的 release 停止续期并释放锁（幂等，重复调用安全）。
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (release func(), err error)
}

// releaseLua 只在 key 仍持有本 token 时删除，避免租约过期后被他人拿到时误删。
const releaseLua = `
if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end
return 0
`

// renewLua 只在 key 仍属本 token 时续期；返回 0 表示锁已丢（调用方停止续期）。
const renewLua = `
if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) end
return 0
`

var (
	releaseScript = goredis.NewScript(releaseLua)
	renewScript   = goredis.NewScript(renewLua)
)

// NewLocker 配置了 addr 时返回 Redis 租约（SET NX PX + CAS 释放 + 自动续期），
// 未配置或 Redis 瞬断时退回进程内键级锁（单副本仍严格串行，绝不并发交叉）。
func NewLocker(addr string, log *slog.Logger) (Locker, func() error) {
	mem := NewMemoryLocker()
	if addr == "" {
		return mem, func() error { return nil }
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
	return &RedisLocker{client: cli, fallback: mem, log: log}, cli.Close
}

// RedisLocker 是多副本共享的会话租约（10s TTL，每 TTL/2 续期一次）。
type RedisLocker struct {
	client   *goredis.Client
	fallback Locker
	log      *slog.Logger
}

func (r *RedisLocker) Acquire(ctx context.Context, key string, ttl time.Duration) (func(), error) {
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	token := randToken()
	for {
		ok, err := r.client.SetNX(ctx, key, token, ttl).Result()
		if err != nil {
			// 锁存储不可用时退回进程内键级锁：宁可单副本串行，也不让同会话并发交叉。
			r.log.Warn("redis lease fallback to memory", "key", key, "err", err)
			return r.fallback.Acquire(ctx, key, ttl)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}

	stop := make(chan struct{})
	go r.keepAlive(key, token, ttl, stop)

	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stop)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := releaseScript.Run(ctx, r.client, []string{key}, token).Err(); err != nil {
				r.log.Warn("redis lease release failed", "key", key, "err", err)
			}
		})
	}
	return release, nil
}

// keepAlive 在持有期内按 TTL/2 续期；锁已被他处接管则静默退出（不再延长别人的锁）。
func (r *RedisLocker) keepAlive(key, token string, ttl time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(ttl / 2)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			n, err := renewScript.Run(ctx, r.client, []string{key}, token, ttl.Milliseconds()).Int64()
			cancel()
			if err != nil {
				r.log.Warn("redis lease renew failed", "key", key, "err", err)
				continue
			}
			if n == 0 {
				return
			}
		}
	}
}

// MemoryLocker 是进程内键级互斥（无 Redis 的本地开发/单测）。
// ponytail: locks 不回收，条数 = 历史会话数；单副本日活过百万会话时再加 TTL 清理。
type MemoryLocker struct {
	mu    sync.Mutex
	locks map[string]chan struct{}
}

func NewMemoryLocker() *MemoryLocker {
	return &MemoryLocker{locks: map[string]chan struct{}{}}
}

func (m *MemoryLocker) Acquire(ctx context.Context, key string, _ time.Duration) (func(), error) {
	m.mu.Lock()
	ch, ok := m.locks[key]
	if !ok {
		ch = make(chan struct{}, 1)
		m.locks[key] = ch
	}
	m.mu.Unlock()

	select {
	case ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-ch }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func randToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().Format("150405.000000000")
	}
	return hex.EncodeToString(b)
}

// Package redis 提供纯基础设施级 Redis 客户端与分布式令牌桶限流（禁含业务类型）。
package redis

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Limiter 是按 key 限流的最小接口（默认用于单卡 2 QPS 令牌桶）。
type Limiter interface {
	Allow(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error)
}

// TokenBucketConfig 控制令牌桶速率与突发容量。
type TokenBucketConfig struct {
	Rate  float64       // 每秒补充令牌数，默认 2.0
	Burst float64       // 桶容量（最大突发），默认 2.0
	TTL   time.Duration // 空闲桶过期时间，默认 2m
}

func (c TokenBucketConfig) withDefaults() TokenBucketConfig {
	if c.Rate <= 0 {
		c.Rate = 2.0
	}
	if c.Burst <= 0 {
		c.Burst = c.Rate
	}
	if c.TTL <= 0 {
		c.TTL = 2 * time.Minute
	}
	return c
}

// tokenBucketLua 以单条原子脚本实现分布式令牌桶，避免多副本竞争超发。
// KEYS[1]=bucket key; ARGV[1]=rate(tokens/s), ARGV[2]=burst, ARGV[3]=now_ms, ARGV[4]=ttl_ms.
// 返回 {allowed(0|1), retry_after_ms}.
const tokenBucketLua = `
local key = KEYS[1]
local rate = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local now_ms = tonumber(ARGV[3])
local ttl_ms = tonumber(ARGV[4])

local data = redis.call("HMGET", key, "tokens", "ts")
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil or ts == nil then
  tokens = burst
  ts = now_ms
else
  local elapsed = math.max(0, now_ms - ts) / 1000.0
  tokens = math.min(burst, tokens + elapsed * rate)
end

if tokens >= 1.0 then
  tokens = tokens - 1.0
  redis.call("HSET", key, "tokens", tokens, "ts", now_ms)
  redis.call("PEXPIRE", key, ttl_ms)
  return {1, 0}
end

local wait_ms = math.ceil((1.0 - tokens) / rate * 1000.0)
redis.call("HSET", key, "tokens", tokens, "ts", now_ms)
redis.call("PEXPIRE", key, ttl_ms)
return {0, wait_ms}
`

var tokenBucketScript = goredis.NewScript(tokenBucketLua)

// NewLimiter 在配置了 addr 时返回 Redis 原子令牌桶（断网自动降级内存桶），否则直接返回内存桶。
func NewLimiter(addr string, cfg TokenBucketConfig, log *slog.Logger) (Limiter, func() error) {
	cfg = cfg.withDefaults()
	mem := NewMemoryLimiter(cfg)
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
	return &RedisLimiter{client: cli, cfg: cfg, fallback: mem, log: log, Now: time.Now}, cli.Close
}

// RedisLimiter 基于 Redis Lua 脚本的分布式令牌桶。
type RedisLimiter struct {
	client   *goredis.Client
	cfg      TokenBucketConfig
	fallback *MemoryLimiter
	log      *slog.Logger
	Now      func() time.Time
}

func (r *RedisLimiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	res, err := tokenBucketScript.Run(ctx, r.client, []string{key},
		r.cfg.Rate, r.cfg.Burst, now.UnixMilli(), r.cfg.TTL.Milliseconds(),
	).Int64Slice()
	if err != nil || len(res) < 2 {
		// 限流存储瞬断时 fail-open 退回本地内存 2 QPS 保护，避免阻断用户回复。
		if r.log != nil {
			r.log.Warn("redis limiter fallback to memory", "key", key, "err", err)
		}
		return r.fallback.Allow(ctx, key)
	}
	return res[0] == 1, time.Duration(res[1]) * time.Millisecond, nil
}

type bucket struct {
	tokens float64
	ts     time.Time
}

// MemoryLimiter 与 RedisLimiter 同算法的单机内存令牌桶（单测与无 Redis 本地开发用）。
type MemoryLimiter struct {
	mu      sync.Mutex
	cfg     TokenBucketConfig
	buckets map[string]*bucket
	Now     func() time.Time
}

func NewMemoryLimiter(cfg TokenBucketConfig) *MemoryLimiter {
	return &MemoryLimiter{
		cfg:     cfg.withDefaults(),
		buckets: map[string]*bucket{},
		Now:     time.Now,
	}
}

func (m *MemoryLimiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	b, ok := m.buckets[key]
	if !ok {
		b = &bucket{tokens: m.cfg.Burst, ts: now}
		m.buckets[key] = b
	} else {
		if elapsed := now.Sub(b.ts).Seconds(); elapsed > 0 {
			b.tokens = math.Min(m.cfg.Burst, b.tokens+elapsed*m.cfg.Rate)
			b.ts = now
		}
	}
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true, 0, nil
	}
	waitMS := math.Ceil((1.0 - b.tokens) / m.cfg.Rate * 1000.0)
	return false, time.Duration(waitMS) * time.Millisecond, nil
}

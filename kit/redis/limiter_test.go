package redis

import (
	"context"
	"testing"
	"time"
)

func TestMemoryLimiter2QPS(t *testing.T) {
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	lim := NewMemoryLimiter(TokenBucketConfig{Rate: 2, Burst: 2})
	lim.Now = func() time.Time { return now }

	ctx := context.Background()
	// 初始突发 2 次放行
	for i := 0; i < 2; i++ {
		ok, wait, err := lim.Allow(ctx, "card:1")
		if err != nil || !ok || wait != 0 {
			t.Fatalf("burst %d: ok=%v wait=%v err=%v", i, ok, wait, err)
		}
	}
	// 第 3 次立刻命中限流，要求等待 ~500ms
	ok, wait, err := lim.Allow(ctx, "card:1")
	if err != nil || ok || wait < 450*time.Millisecond {
		t.Fatalf("3rd immediate: ok=%v wait=%v err=%v", ok, wait, err)
	}
	// 推进 500ms 后补足 1 个令牌，放行
	now = now.Add(500 * time.Millisecond)
	ok, wait, err = lim.Allow(ctx, "card:1")
	if err != nil || !ok || wait != 0 {
		t.Fatalf("after 500ms: ok=%v wait=%v err=%v", ok, wait, err)
	}
	// 不同 key 独立计数
	ok, _, err = lim.Allow(ctx, "card:2")
	if err != nil || !ok {
		t.Fatalf("independent key denied: ok=%v err=%v", ok, err)
	}
}

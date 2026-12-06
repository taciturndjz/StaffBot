package redis

import (
	"context"
	"testing"
	"time"
)

// 冷却语义：TTL 内不可再触发、过期后可触发、键之间隔离。
func TestCooldownMemorySemantics(t *testing.T) {
	c := NewMemoryCooldown()
	now := time.UnixMilli(1_700_000_000_000)
	c.Now = func() time.Time { return now }
	ctx := context.Background()

	if d, _ := c.Remaining(ctx, "sb:remind:a:m1"); d != 0 {
		t.Fatalf("未标记时不该有冷却: %v", d)
	}
	if err := c.Mark(ctx, "sb:remind:a:m1", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if d, _ := c.Remaining(ctx, "sb:remind:a:m1"); d != 10*time.Minute {
		t.Fatalf("刚标记应为满窗口: %v", d)
	}
	// 另一个审批/另一个人互不影响（key 隔离）。
	if d, _ := c.Remaining(ctx, "sb:remind:a:m2"); d != 0 {
		t.Fatalf("不同 approver 不该被连带: %v", d)
	}
	if d, _ := c.Remaining(ctx, "sb:remind:b:m1"); d != 0 {
		t.Fatalf("不同 approval 不该被连带: %v", d)
	}
	// 时间推进到期。
	now = now.Add(10*time.Minute + time.Second)
	if d, _ := c.Remaining(ctx, "sb:remind:a:m1"); d != 0 {
		t.Fatalf("过期后应可再触发: %v", d)
	}
}

func TestCooldownMarkRejectsNonPositiveTTL(t *testing.T) {
	c := NewMemoryCooldown()
	if err := c.Mark(context.Background(), "k", 0); err == nil {
		t.Fatal("ttl<=0 必须报错（否则等于没有冷却）")
	}
}

// 跨副本取消：B 副本广播 → A 副本（持有 goroutine）收到。
// 这条是「多副本不再半残」的最小可验证形式。
func TestCancelBusMemoryCrossReplica(t *testing.T) {
	bus := NewMemoryCancelBus()
	ctxA, stopA := context.WithCancel(context.Background())
	got := make(chan string, 2)
	go bus.Subscribe(ctxA, func(runID string) { got <- runID })

	// 等订阅真的注册上（内存实现是同步注册，但 goroutine 调度不确定）。
	deadline := time.Now().Add(time.Second)
	for {
		bus.mu.RLock()
		n := len(bus.subs)
		bus.mu.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("订阅未注册")
		}
		time.Sleep(time.Millisecond)
	}

	if err := bus.Publish(context.Background(), "run-42"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-got:
		if id != "run-42" {
			t.Fatalf("run_id 不对: %s", id)
		}
	case <-time.After(time.Second):
		t.Fatal("订阅者没收到广播")
	}

	// 空 run_id 不该广播（防误触发的全量取消）。
	if err := bus.Publish(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-got:
		t.Fatalf("空 run_id 不该投递: %q", id)
	case <-time.After(50 * time.Millisecond):
	}

	// ctx 结束后订阅必须注销（否则闭包泄漏 + 往死掉的 Service 投递）。
	stopA()
	deadline = time.Now().Add(time.Second)
	for {
		bus.mu.RLock()
		n := len(bus.subs)
		bus.mu.RUnlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("订阅退出后未注销（剩余 %d）", n)
		}
		time.Sleep(time.Millisecond)
	}
}

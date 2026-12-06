package redis

import (
	"context"
	"errors"
	"testing"
)

// 队列语义（离线跑内存实现）：FIFO、有界、Drain 后清空（不重复注入）。
func TestMemoryQueueFIFOAndBounded(t *testing.T) {
	q := NewMemoryQueue(QueueConfig{MaxDepth: 3})
	ctx := context.Background()
	for _, s := range []string{"a", "b", "c"} {
		if _, err := q.Push(ctx, "k", s); err != nil {
			t.Fatalf("push %s: %v", s, err)
		}
	}
	if _, err := q.Push(ctx, "k", "d"); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("超过深度必须报满，得到 %v", err)
	}
	got, err := q.Drain(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Fatalf("必须 FIFO: %v", got)
	}
	// 第二次 Drain 必须为空（精确一次，不重复注入）。
	again, _ := q.Drain(ctx, "k")
	if len(again) != 0 {
		t.Fatalf("Drain 之后不得重复返回: %v", again)
	}
	// 清空后可再入队（深度计数随之归零）。
	if _, err := q.Push(ctx, "k", "e"); err != nil {
		t.Fatalf("清空后应可继续入队: %v", err)
	}
}

// 键隔离：不同 run 的纠偏不能串台。
func TestMemoryQueueKeyIsolation(t *testing.T) {
	q := NewMemoryQueue(QueueConfig{})
	ctx := context.Background()
	_, _ = q.Push(ctx, "run-1", "给 run1 的话")
	_, _ = q.Push(ctx, "run-2", "给 run2 的话")
	if got, _ := q.Drain(ctx, "run-1"); len(got) != 1 || got[0] != "给 run1 的话" {
		t.Fatalf("run-1 串台: %v", got)
	}
	if got, _ := q.Drain(ctx, "run-2"); len(got) != 1 || got[0] != "给 run2 的话" {
		t.Fatalf("run-2 串台: %v", got)
	}
	// Clear 之后为空。
	_, _ = q.Push(ctx, "run-3", "x")
	_ = q.Clear(ctx, "run-3")
	if got, _ := q.Drain(ctx, "run-3"); len(got) != 0 {
		t.Fatalf("Clear 之后必须为空: %v", got)
	}
}

// 默认深度是 20：第 21 条才报满（别偷偷改小，前端文案依赖这个数）。
func TestQueueDefaultDepthIs20(t *testing.T) {
	q := NewMemoryQueue(QueueConfig{})
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, err := q.Push(ctx, "k", "x"); err != nil {
			t.Fatalf("第 %d 条不该满: %v", i+1, err)
		}
	}
	if _, err := q.Push(ctx, "k", "x"); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("第 21 条必须报满，得到 %v", err)
	}
}

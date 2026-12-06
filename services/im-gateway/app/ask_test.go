package app

import (
	"testing"
	"time"
)

// IM 里「直接回文字 = 作答」靠这张会话表：取用一次即失效，超时失效，终态清理。
func TestPendingAskLifecycle(t *testing.T) {
	s := &Service{Now: func() time.Time { return time.Unix(1000, 0) }}
	s.setPendingAsk("k1", "run1", "ask-1")

	p, ok := s.takePendingAsk("k1")
	if !ok || p.RunID != "run1" || p.TaskID != "ask-1" {
		t.Fatalf("未取到追问: %+v ok=%v", p, ok)
	}
	if _, ok := s.takePendingAsk("k1"); ok {
		t.Fatal("同一个追问不能被作答两次")
	}

	// 终态清理：残留会把用户下一句话误吞成答案。
	s.setPendingAsk("k2", "run2", "ask-2")
	s.dropPendingRun("run2")
	if _, ok := s.takePendingAsk("k2"); ok {
		t.Fatal("终态后必须清理")
	}

	// 超过 24h 视为失效（run 的 pending 也已过期）。
	s.setPendingAsk("k3", "run3", "ask-3")
	s.Now = func() time.Time { return time.Unix(1000, 0).Add(25 * time.Hour) }
	if _, ok := s.takePendingAsk("k3"); ok {
		t.Fatal("过期追问不该再生效")
	}
}

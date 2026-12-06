package redis

import (
	"context"
	"testing"
	"time"
)

type span struct{ start, end time.Time }

// W2.5：同一 conversation_key 的两个并发 turn 严格串行（临界区不重叠）。
func TestConversationLeaseSerializesConcurrentTurns(t *testing.T) {
	l := NewMemoryLocker()
	run := func(key string, work time.Duration) (span, error) {
		// 故意让第一个 goroutine 先去抢锁，保证"第二个必须等待"的场景真实发生。
		time.Sleep(time.Millisecond)
		release, err := l.Acquire(context.Background(), key, 10*time.Second)
		if err != nil {
			return span{}, err
		}
		s := span{start: time.Now()}
		time.Sleep(work)
		s.end = time.Now()
		release()
		return s, nil
	}

	type result struct {
		s   span
		err error
	}
	a, b := make(chan result, 1), make(chan result, 1)
	go func() { s, err := run("conv-1", 80*time.Millisecond); a <- result{s, err} }()
	go func() { s, err := run("conv-1", 40*time.Millisecond); b <- result{s, err} }()
	ra, rb := <-a, <-b
	if ra.err != nil || rb.err != nil {
		t.Fatalf("acquire err: %v %v", ra.err, rb.err)
	}
	overlap := ra.s.start.Before(rb.s.end) && rb.s.start.Before(ra.s.end)
	if overlap {
		t.Fatalf("同会话临界区重叠: %.3f-%.3f vs %.3f-%.3f", ms(ra.s.start), ms(ra.s.end), ms(rb.s.start), ms(rb.s.end))
	}

	// 不同会话互不阻塞（并行耗时约等于单次耗时）。
	t0 := time.Now()
	done := make(chan struct{}, 2)
	for _, k := range []string{"conv-2", "conv-3"} {
		go func(k string) {
			release, err := l.Acquire(context.Background(), k, 10*time.Second)
			if err == nil {
				time.Sleep(50 * time.Millisecond)
				release()
			}
			done <- struct{}{}
		}(k)
	}
	for i := 0; i < 2; i++ {
		<-done
	}
	if elapsed := time.Since(t0); elapsed > 100*time.Millisecond {
		t.Fatalf("不同会话不应串行，耗时 %s", elapsed)
	}
}

// 同一个 release 重复调用不得把别人的锁放掉（幂等 + 不重复释放）。
func TestMemoryLockerReleaseIdempotent(t *testing.T) {
	l := NewMemoryLocker()
	release, err := l.Acquire(context.Background(), "conv-x", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.Acquire(ctx, "conv-x", time.Second); err != nil {
		t.Fatalf("重复 release 后应能重新加锁: %v", err)
	}
}

func ms(t time.Time) float64 { return float64(t.UnixMilli()) }

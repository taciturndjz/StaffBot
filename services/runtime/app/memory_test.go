package app

import (
	"context"
	"testing"
	"time"

	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

// waitTerminal 轮询到 run 终态（异步执行用例共用）。
func waitTerminal(t *testing.T, st ports.Store, runID string) *domain.Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := st.GetRun(context.Background(), runID)
		if err == nil && domain.Terminal(r.Status) {
			return r
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("run %s did not finish", runID)
	return nil
}

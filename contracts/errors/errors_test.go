package errors

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorChainAndCode(t *testing.T) {
	root := errors.New("pg: conn refused")
	e := Wrap("SB-RUN-4001", Conflict, "run 状态冲突", root)
	e.Retryable = false

	if got := e.Error(); got != "SB-RUN-4001: run 状态冲突: pg: conn refused" {
		t.Fatalf("unexpected message: %q", got)
	}
	if !errors.Is(e, root) {
		t.Fatal("wrapped root cause lost")
	}
	got, ok := As(fmt.Errorf("submit: %w", e))
	if !ok || got.Code != "SB-RUN-4001" || got.Category != Conflict {
		t.Fatalf("As failed: %+v %v", got, ok)
	}
	if _, ok := As(errors.New("plain")); ok {
		t.Fatal("plain error must not match")
	}
}

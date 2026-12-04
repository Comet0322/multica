package omaruntime

import (
	"context"
	"testing"
	"time"
)

// settling makes sess_1 read running until settle has passed since the last
// accepted interrupt, as OMA does while it finalizes the interrupted turn.
func (h *harness) settling(settle time.Duration) {
	h.oma.mu.Lock()
	defer h.oma.mu.Unlock()
	h.oma.sessions["sess_1"].settleAfter = settle
}

func (h *harness) interrupts() int {
	h.oma.mu.Lock()
	defer h.oma.mu.Unlock()
	return h.oma.interrupts
}

// TestCancelInterruptsOnceWhileTheSessionSettles is the kind e2e failure: the
// session turns idle a second after the 3 s confirmation wait ended, and each
// further interrupt would restart that clock forever.
func TestCancelInterruptsOnceWhileTheSessionSettles(t *testing.T) {
	fastCancelPolling(t, 30*time.Millisecond) // 3 s of the real wait
	h, r := startOnLog(t, 100)
	h.settling(40 * time.Millisecond) // 4 s after the interrupt
	if err := h.s.Cancel(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if cleanup, _ := h.s.Pending(); cleanup == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session never stopped: %d interrupts", h.interrupts())
		}
		time.Sleep(5 * time.Millisecond)
		// The bridge logs a cleanup error and ticks again.
		_ = h.s.Cleanup(context.Background())
	}
	if got := h.interrupts(); got != 1 {
		t.Fatalf("interrupts = %d, want 1", got)
	}
}

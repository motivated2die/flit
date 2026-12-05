package ui

import (
	"testing"
	"time"
)

// TestSplitActionPending: while the right action can't run yet, the left
// one (and its confirmation) takes clicks and the right one doesn't; once
// it can, it does.
func TestSplitActionPending(t *testing.T) {
	sp := SplitAction{ID: "s", State: SplitLive, IdleID: "start", LeftID: "trash", RightID: "stop",
		OnIdle: func() {}, OnLeft: func() {}, OnConfirm: func() {}, OnRight: func() {},
		RightLabel: "Transcribe", PendingLabel: "Starting…", RightPending: true}
	hits := func(sp SplitAction) map[string]bool {
		c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
		Root(c, sp, 400, 100)
		out := map[string]bool{}
		for _, h := range c.Hits() {
			out[h.ID] = true
		}
		return out
	}
	if h := hits(sp); !h["trash"] || h["stop"] {
		t.Fatalf("pending: hits %v, want the trash and not Transcribe", h)
	}
	sp.State = SplitConfirm
	if h := hits(sp); !h["trash"] {
		t.Fatalf("confirming while pending: hits %v", h)
	}
	sp.State, sp.RightPending = SplitLive, false
	if h := hits(sp); !h["trash"] || !h["stop"] {
		t.Fatalf("ready: hits %v, want both", h)
	}
}

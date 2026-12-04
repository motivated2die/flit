package ui

import (
	"testing"
	"time"
)

// TestFrameStats: the summary's percentiles and late intervals, and the
// display's refresh period as DWM reports it.
func TestFrameStats(t *testing.T) {
	var h host
	for i := 1; i <= 100; i++ {
		h.stats.addCPU(time.Duration(i) * time.Millisecond)
	}
	p := refreshPeriod()
	t.Logf("refresh period %v", p)
	if p != 0 && (p < 2*time.Millisecond || p > 50*time.Millisecond) {
		t.Fatalf("implausible refresh period %v", p)
	}
	s := h.FrameStats()
	if s.Frames != 100 || s.CPU50 != 51*time.Millisecond || s.CPU99 != 100*time.Millisecond || s.CPUMax != 100*time.Millisecond {
		t.Fatalf("%+v", s)
	}
	if p == 0 {
		return
	}
	for i := 0; i < 10; i++ {
		h.stats.gap[i] = p
	}
	h.stats.gap[3], h.stats.gap[7] = 2*p, 3*p
	h.stats.gapN = 10
	if s := h.FrameStats(); s.Paced != 10 || s.Late != 2 {
		t.Fatalf("paced %d late %d, want 10 and 2", s.Paced, s.Late)
	}
}

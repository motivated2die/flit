package ui

import (
	"testing"
	"time"
)

// TestPeakMeter: a peak shows at once and falls by the time passed, the
// same however often the meter is asked (live bars are drawn at the
// display's rate, 60 to 240 times a second).
func TestPeakMeter(t *testing.T) {
	t0 := time.Unix(0, 0)
	fall := func(steps int) float32 {
		var m PeakMeter
		m.Step(1, t0)
		var v float32
		for i := 1; i <= steps; i++ {
			v = m.Step(0, t0.Add(time.Duration(i)*200*time.Millisecond/time.Duration(steps)))
		}
		return v
	}
	var m PeakMeter
	if v := m.Step(1, t0); v != 1 {
		t.Fatalf("a full peak shows %v at once", v)
	}
	a, b := fall(12), fall(48) // 200 ms at 60 Hz and at 240 Hz
	if a <= 0 || a >= 0.8 || abs32(a-b) > 0.001 {
		t.Fatalf("after 200 ms: %v at 60 Hz, %v at 240 Hz; want the same, well down", a, b)
	}
	if v := m.Step(0.001, t0.Add(10*time.Millisecond)); v < 0.9 {
		t.Fatalf("a quiet moment right after a peak drops it to %v at once", v)
	}
}

// TestChoiceRowLiveMeter: a row with a live meter repaints its bar on its
// own (a live region) and doesn't ask for the page to be rebuilt.
func TestChoiceRowLiveMeter(t *testing.T) {
	c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	asked := 0
	Root(c, ChoiceRow{ID: "r", Title: "Mic", Meter: func(time.Time) float32 { asked++; return 0.5 }}, 600, 100)
	if c.Animating || len(c.live) != 1 {
		t.Fatalf("animating %v, live regions %d; want a live region and no rebuilds", c.Animating, len(c.live))
	}
	c.Paint(&galleryRectRecorder{})
	if asked == 0 {
		t.Fatal("the bar wasn't drawn from the meter")
	}
	c = NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	Root(c, ChoiceRow{ID: "r", Title: "Mic", Level: 0.5}, 600, 100)
	if !c.Animating {
		t.Fatal("a row with a static level still repaints at 20 fps")
	}
}

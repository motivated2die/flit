package app

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/capture"
	"github.com/motivated2die/flit/internal/coreaudio"
	"github.com/motivated2die/flit/internal/ui"
)

// fakeMeter is a device meter that counts its closing, which can be made
// to take a while (a device's stream stopping).
type fakeMeter struct {
	closed    atomic.Bool
	closeWait time.Duration
}

func (m *fakeMeter) TakePeak() float32 { return 0.5 }
func (m *fakeMeter) Close()            { time.Sleep(m.closeWait); m.closed.Store(true) }

// meterHarness fakes opening meters: each opening blocks until released,
// and what is posted back runs when pumped, as the window's loop runs it.
type meterHarness struct {
	a        *App
	posted   chan func()
	release  chan struct{}
	opening  atomic.Int32 // openings under way at once
	maxAtOne atomic.Int32
	mu       sync.Mutex
	made     []*fakeMeter
}

func newMeterHarness(t *testing.T, a *App, closeWait time.Duration) *meterHarness {
	h := &meterHarness{a: a, posted: make(chan func(), 64), release: make(chan struct{})}
	a.poster = func(fn func()) { h.posted <- fn }
	old := openMeter
	openMeter = func(capture.Source) (audioMeter, error) {
		n := h.opening.Add(1)
		for {
			m := h.maxAtOne.Load()
			if n <= m || h.maxAtOne.CompareAndSwap(m, n) {
				break
			}
		}
		<-h.release
		h.opening.Add(-1)
		m := &fakeMeter{closeWait: closeWait}
		h.mu.Lock()
		h.made = append(h.made, m)
		h.mu.Unlock()
		return m, nil
	}
	t.Cleanup(func() { openMeter = old })
	a.devs = devices{
		mics:    []coreaudio.Endpoint{{ID: "m1", Name: "Mic 1"}, {ID: "m2", Name: "Mic 2"}, {ID: "m3", Name: "Mic 3"}},
		outputs: []coreaudio.Endpoint{{ID: "o1", Name: "Out 1"}, {ID: "o2", Name: "Out 2"}},
		names:   map[string]string{"m1": "Mic 1", "m2": "Mic 2", "m3": "Mic 3", "o1": "Out 1", "o2": "Out 2"},
	}
	return h
}

// openAll lets every opening under way finish and runs what they post.
func (h *meterHarness) openAll(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case h.release <- struct{}{}: // one opening let through
		case <-time.After(30 * time.Millisecond):
			if h.opening.Load() == 0 { // nothing waits any more
				h.pump()
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("openings never finished")
		}
	}
}

func (h *meterHarness) pump() {
	for {
		select {
		case fn := <-h.posted:
			fn()
		case <-time.After(200 * time.Millisecond):
			return
		}
	}
}

// TestAudioMetersOpenAtOnce: the page's meters open off the UI thread, a
// few at a time (meterSlots, not one device after the other), and their
// rows show them once open; the page shows every bar at rest meanwhile.
func TestAudioMetersOpenAtOnce(t *testing.T) {
	a := testApp(t)
	h := newMeterHarness(t, a, 0)
	t0 := time.Now()
	a.openMeters()
	if d := time.Since(t0); d > 50*time.Millisecond {
		t.Fatalf("opening the meters took %v on the UI thread", d)
	}
	want := int32(min(5, cap(meterSlots))) // a few at a time, not one after the other
	deadline := time.Now().Add(2 * time.Second)
	for h.opening.Load() < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.maxAtOne.Load(); got != want {
		t.Fatalf("%d meters opening at once, want %d", got, want)
	}
	if lv := a.meterLevel("in:m1")(time.Now()); lv != 0 {
		t.Fatalf("a meter still opening shows %v, want at rest", lv)
	}
	a.openMeters() // asked again while they open: no second opening
	h.openAll(t)
	if len(a.audioMeters) != 5 || len(h.made) != 5 {
		t.Fatalf("%d meters in place, %d opened; want 5 and 5", len(a.audioMeters), len(h.made))
	}
	if lv := a.meterLevel("in:m1")(time.Now()); lv <= 0 {
		t.Fatal("an open meter doesn't show its level")
	}
}

// TestAudioMetersLeftWhileOpening: leaving the page before the meters
// opened closes each as it arrives; none is shown or left running.
func TestAudioMetersLeftWhileOpening(t *testing.T) {
	a := testApp(t)
	h := newMeterHarness(t, a, 0)
	a.openMeters()
	a.closeMeters() // the page left at once
	h.openAll(t)
	if len(a.audioMeters) != 0 {
		t.Fatalf("%d meters shown after leaving the page", len(a.audioMeters))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		open := 0
		h.mu.Lock()
		for _, m := range h.made {
			if !m.closed.Load() {
				open++
			}
		}
		h.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d meters left running after leaving the page", open)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAudioMetersCloseOffThread: leaving the page doesn't wait for the
// devices' streams to stop.
func TestAudioMetersCloseOffThread(t *testing.T) {
	a := testApp(t)
	h := newMeterHarness(t, a, 100*time.Millisecond)
	a.openMeters()
	h.openAll(t)
	t0 := time.Now()
	a.closeMeters()
	if d := time.Since(t0); d > 50*time.Millisecond {
		t.Fatalf("leaving the page waited %v for the meters to stop", d)
	}
	if len(a.audioMeters) != 0 {
		t.Fatal("meters still in place after leaving")
	}
}

// TestAudioMetersFollowDevices: a device no longer listed loses its meter,
// a new one gets one.
func TestAudioMetersFollowDevices(t *testing.T) {
	a := testApp(t)
	h := newMeterHarness(t, a, 0)
	a.openMeters()
	h.openAll(t)
	gone := a.audioMeters["in:m3"].(*fakeMeter)
	a.devs.mics = a.devs.mics[:2]
	a.devs.outputs = append(a.devs.outputs, coreaudio.Endpoint{ID: "o3", Name: "Out 3"})
	a.openMeters()
	h.openAll(t)
	if _, ok := a.audioMeters["in:m3"]; ok {
		t.Fatal("a device no longer listed keeps its meter")
	}
	if _, ok := a.audioMeters["out:o3"]; !ok {
		t.Fatal("a new device got no meter")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !gone.closed.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the removed device's meter was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAudioPageNoRebuilds: with meters, the page doesn't ask for 20 fps
// rebuilds: the bars repaint on their own.
func TestAudioPageNoRebuilds(t *testing.T) {
	a := testApp(t)
	newMeterHarness(t, a, 0)
	a.page = pageAudio
	m, err := ui.D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	c := ui.NewCtx(1, m, time.Now(), "", "", nil)
	frameOf(a).Layout(c, 960, 2000)
	if c.Animating {
		t.Fatal("the Audio page asks to be rebuilt 20 times a second")
	}
}

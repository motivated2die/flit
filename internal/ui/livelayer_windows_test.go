package ui

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestLiveLayer: on the hardware target, a frame with live regions is
// painted through the layer, live ticks repaint over it without replaying
// the frame, and the layer goes once nothing live is on screen.
func TestLiveLayer(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	w, err := NewWindow("flit live layer test")
	if err != nil {
		t.Skip(err)
	}
	defer func() {
		w.stopTimers()
		w.hw.Free()
		delete(windowByHwnd, w.hwnd)
		procDestroyWindow.Call(w.hwnd)
	}()
	live, ticks := true, 0
	para := strings.Repeat("Gerne. Ich habe gestern noch die Zahlen aktualisiert, und es sieht gut aus für Freitag. ", 4)
	w.layout = func(c *Ctx, cw, ch float32) {
		var items []Node
		for i := 0; i < 30; i++ {
			items = append(items, Para{Text: para})
		}
		f := Frame{PageID: "p", Page: VStack{Gap: 8, Items: items}}
		f.Layout(c, cw, ch)
		if live {
			c.DrawLive(RectF{300, 300, 380, 330}, func(cv Canvas, now time.Time) {
				ticks++
				cv.RoundRect(RectF{300, 300, 380, 330}, 4, col(ColCard))
			})
		}
	}
	// Shown (live regions only repaint on a visible window), off screen
	// and without taking the focus.
	procSetWindowPos.Call(w.hwnd, 0, uintptr(int32ToUintptr(-6000)), uintptr(int32ToUintptr(-6000)), 900, 700, swpNoZOrder|swpNoActivate)
	procShowWindow.Call(w.hwnd, 4) // SW_SHOWNOACTIVATE
	defer procShowWindow.Call(w.hwnd, swHide)
	w.paint()
	if !w.hw.ready() {
		t.Skip("no hardware target")
	}
	if w.hw.layer == nil {
		t.Fatal("a frame with a live region wasn't painted through the layer")
	}
	ticks = 0
	t0 := qpcNow()
	for i := 0; i < 60; i++ {
		w.paintLive()
	}
	withLayer := qpcSince(t0) / 60
	if ticks != 60 {
		t.Fatalf("live region drawn %d times in 60 ticks", ticks)
	}
	// What a tick cost before: the whole frame replayed.
	layer := w.hw.layer
	w.hw.layer = nil
	t0 = qpcNow()
	for i := 0; i < 60; i++ {
		w.paintLive()
	}
	replay := qpcSince(t0) / 60
	w.hw.layer = layer
	t.Logf("live tick: %v through the layer, %v replaying the frame", withLayer, replay)

	live = false
	w.paint()
	if w.hw.layer != nil {
		t.Fatal("the layer stayed without live regions")
	}
}

func int32ToUintptr(v int32) uintptr { return uintptr(uint32(v)) }

package ui

import (
	"strings"
	"testing"
	"time"
)

// TestAutoscrollSpeed: still in the dead zone, then faster the further
// out, either way, the same for the eye at every scale.
func TestAutoscrollSpeed(t *testing.T) {
	if autoscrollSpeed(10, 1) != 0 || autoscrollSpeed(-12, 1) != 0 || autoscrollSpeed(17, 1.5) != 0 {
		t.Fatal("scrolls inside the dead zone")
	}
	if v := autoscrollSpeed(-60, 1); v >= 0 {
		t.Fatalf("above the origin scrolls up: %v", v)
	}
	prev := float32(0)
	for d := float32(20); d <= 400; d += 20 {
		v := autoscrollSpeed(d, 1)
		if v <= prev {
			t.Fatalf("not faster further out: %v at %v after %v", v, d, prev)
		}
		prev = v
	}
	if a, b := autoscrollSpeed(100, 1), autoscrollSpeed(150, 1.5); abs32(b-1.5*a) > 0.01 {
		t.Fatalf("at 150%% it should be 1.5× the device pixels: %v vs %v", a, b)
	}
}

// autoWindow is a window showing a long page of paragraphs.
func autoWindow(t *testing.T, long *bool) *Window {
	w := offscreenWindow(t)
	para := strings.Repeat("Dann gehen wir die offenen Punkte durch, einen nach dem anderen. ", 5)
	w.layout = func(c *Ctx, cw, ch float32) {
		var items []Node
		n := 3
		if *long {
			n = 80
		}
		for i := 0; i < n; i++ {
			items = append(items, Para{Text: para})
		}
		Frame{PageID: "p", Page: VStack{Gap: 8, Items: items}}.Layout(c, cw, ch)
	}
	w.paint()
	return w
}

func lparam(x, y int) uintptr { return uintptr(uint16(int16(x))) | uintptr(uint16(int16(y)))<<16 }

// step runs autoscrolling as if a refresh had passed after d.
func step(w *Window, d time.Duration) bool {
	w.auto.tick -= int64(float64(d) / float64(time.Second) * float64(qpcFreq))
	moved := w.stepAutoscroll()
	w.paint()
	return moved
}

// TestAutoscrollClick: a middle click starts scrolling that follows the
// pointer, the next click stops it (and does nothing else); the page
// rests on a whole pixel.
func TestAutoscrollClick(t *testing.T) {
	long := true
	w := autoWindow(t, &long)
	id := FrameScrollID("p")
	w.handle(wmMButtonDown, 0, lparam(500, 300))
	if w.auto.id != id || w.vsyncMask&vsyncAuto == 0 {
		t.Fatalf("not scrolling: %+v", w.auto)
	}
	w.handle(wmMButtonUp, 0, lparam(500, 300))
	if w.auto.id == "" {
		t.Fatal("a click (no move) should keep scrolling until the next click")
	}
	if step(w, 16*time.Millisecond) || w.scroll[id] != 0 {
		t.Fatal("scrolled with the pointer on the origin")
	}
	w.handle(wmMouseMove, 0, lparam(500, 420))
	if !step(w, 50*time.Millisecond) || w.scroll[id] <= 0 {
		t.Fatalf("pointer below the origin didn't scroll down: %v", w.scroll[id])
	}
	down := w.scroll[id]
	w.handle(wmMouseMove, 0, lparam(500, 150))
	step(w, 50*time.Millisecond)
	if w.scroll[id] >= down {
		t.Fatalf("pointer above the origin didn't scroll up: %v after %v", w.scroll[id], down)
	}
	w.handle(wmMouseMove, 0, lparam(500, 2000)) // far below, outside the window
	for i := 0; i < 400; i++ {
		step(w, 100*time.Millisecond)
	}
	if a, _ := w.last.ScrollArea(id); w.scroll[id] != a.Max {
		t.Fatalf("didn't stop at the end: %v of %v", w.scroll[id], a.Max)
	}
	w.handle(wmMouseMove, 0, lparam(500, 400))
	step(w, 33*time.Millisecond)
	w.handle(wmLButtonDown, 0, lparam(100, 100))
	if w.auto.id != "" || w.vsyncMask&vsyncAuto != 0 {
		t.Fatal("a click didn't stop it")
	}
	if w.pressed != "" {
		t.Fatal("the click that stopped it also pressed something")
	}
	if s := w.scroll[id]; s != float32(int(s)) {
		t.Fatalf("resting on a fraction of a pixel: %v", s)
	}
}

// TestAutoscrollHold: pressing, moving and releasing scrolls only while
// held; Esc and the wheel stop a clicked one; nothing to scroll, nothing
// starts.
func TestAutoscrollHold(t *testing.T) {
	long := true
	w := autoWindow(t, &long)
	id := FrameScrollID("p")
	w.handle(wmMButtonDown, 0, lparam(500, 300))
	w.handle(wmMouseMove, 0, lparam(500, 380))
	if !step(w, 50*time.Millisecond) {
		t.Fatal("holding didn't scroll")
	}
	w.handle(wmMButtonUp, 0, lparam(500, 380))
	if w.auto.id != "" {
		t.Fatal("releasing after moving should stop")
	}

	w.handle(wmMButtonDown, 0, lparam(500, 300))
	w.handle(wmMButtonUp, 0, lparam(500, 300))
	w.handle(wmKeyDown, vkEscape, 0)
	if w.auto.id != "" {
		t.Fatal("Esc didn't stop it")
	}
	w.handle(wmMButtonDown, 0, lparam(500, 300))
	w.handle(wmMButtonUp, 0, lparam(500, 300))
	notch := int16(-120)
	w.handle(wmMouseWheel, uintptr(uint16(notch))<<16, lparam(500, 300))
	if w.auto.id != "" {
		t.Fatal("the wheel didn't stop it")
	}

	long = false
	w.scroll[id] = 0
	w.paint()
	w.handle(wmMButtonDown, 0, lparam(500, 300))
	if w.auto.id != "" {
		t.Fatal("started on a page with nothing to scroll")
	}
}

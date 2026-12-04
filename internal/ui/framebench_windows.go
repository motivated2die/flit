package ui

import (
	"time"
)

// FrameBench lays out and paints frames offscreen the way a window's paint
// does (a fresh Ctx per frame, DirectWrite metrics, Direct2D drawing), and
// times each phase. It keeps its surface and scroll offsets between frames,
// so a benchmark can scroll a page frame by frame. Benchmarks and flitdev
// use it; the window doesn't.
//
// Painting goes to the software DC render target, or with UseWindow to a
// hidden window's hardware target, as the window paints: the CPU's part of
// a GPU frame (text shaping, geometry, submitting the drawing).
type FrameBench struct {
	W, H   int32
	Scale  float32
	Scroll map[string]float32
	Hover  string

	m    Metrics
	surf *Surface
	win  *Window // UseWindow: paint on its hardware target
}

// FrameTimes is one frame's cost by phase: Paint replays the drawing
// (DirectWrite shaping, geometry, Direct2D's command recording); End is
// EndDraw (the software target rasterises there; the hardware target
// flushes to the GPU and presents, which may wait for the display).
type FrameTimes struct {
	Layout, Paint, End time.Duration
}

// NewFrameBench makes a w×h device-pixel bench at scale.
func NewFrameBench(w, h int32, scale float32) (*FrameBench, error) {
	m, err := D2DMetrics()
	if err != nil {
		return nil, err
	}
	s, err := NewSurface(w, h)
	if err != nil {
		return nil, err
	}
	return &FrameBench{W: w, H: h, Scale: scale, Scroll: map[string]float32{}, m: m, surf: s}, nil
}

// UseWindow paints on a hidden window's hardware render target from now
// on (the calling goroutine should stay on its OS thread).
func (b *FrameBench) UseWindow() error {
	w, err := NewWindow("flit frame bench")
	if err != nil {
		return err
	}
	b.win = w
	p, err := w.hw.Begin(w.hwnd, b.W, b.H, col(ColBase))
	if err != nil {
		b.Free()
		return err
	}
	return p.End()
}

// Free releases the surface and the window.
func (b *FrameBench) Free() {
	b.surf.Free()
	b.surf = nil
	if w := b.win; w != nil {
		w.hw.Free()
		delete(windowByHwnd, w.hwnd)
		procDestroyWindow.Call(w.hwnd)
		b.win = nil
	}
}

// Layout lays f out as a window's paint would, at time now.
func (b *FrameBench) Layout(f Frame, now time.Time) *Ctx {
	c := NewCtx(b.Scale, b.m, now, b.Hover, "", b.Scroll)
	c.StartEdit = func(string, string, int) {}
	c.PlaceEdit = func(string, string, int, int) {}
	c.ClearEdit = func() {}
	c.ScrollTo = func(id string, to float32) { b.Scroll[id] = to }
	c.SetScroll = func(id string, to float32) { b.Scroll[id] = to }
	f.Layout(c, float32(b.W), float32(b.H))
	return c
}

// Paint draws a laid-out pass.
func (b *FrameBench) Paint(c *Ctx) error {
	_, _, err := b.paint(c)
	return err
}

func (b *FrameBench) paint(c *Ctx) (draw, end time.Duration, err error) {
	var p *Painter
	if w := b.win; w != nil {
		p, err = w.hw.Begin(w.hwnd, b.W, b.H, col(ColBase))
	} else {
		p, err = BeginWith(b.surf, col(ColBase))
	}
	if err != nil {
		return 0, 0, err
	}
	t0 := time.Now()
	c.Paint(p)
	t1 := time.Now()
	err = p.End()
	return t1.Sub(t0), time.Since(t1), err
}

// Frame lays out and paints f, timing each phase.
func (b *FrameBench) Frame(f Frame, now time.Time) (FrameTimes, *Ctx, error) {
	t0 := time.Now()
	c := b.Layout(f, now)
	lt := time.Since(t0)
	draw, end, err := b.paint(c)
	return FrameTimes{Layout: lt, Paint: draw, End: end}, c, err
}

// MaxScroll is how far scroll area id can scroll in pass c (0: not there).
func MaxScroll(c *Ctx, id string) float32 {
	if a, ok := c.ScrollArea(id); ok {
		return a.Max
	}
	return 0
}

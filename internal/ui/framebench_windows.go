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
// Painting goes to the software DC render target: text shaping and
// geometry building cost the same on the CPU as on the window's hardware
// target, rasterising costs more here than on the GPU.
type FrameBench struct {
	W, H   int32
	Scale  float32
	Scroll map[string]float32
	Hover  string

	m    Metrics
	surf *Surface
}

// FrameTimes is one frame's cost by phase.
type FrameTimes struct {
	Layout, Paint time.Duration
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

// Free releases the surface.
func (b *FrameBench) Free() {
	b.surf.Free()
	b.surf = nil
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
	p, err := BeginWith(b.surf, col(ColBase))
	if err != nil {
		return err
	}
	c.Paint(p)
	return p.End()
}

// Frame lays out and paints f, timing both.
func (b *FrameBench) Frame(f Frame, now time.Time) (FrameTimes, *Ctx, error) {
	t0 := time.Now()
	c := b.Layout(f, now)
	t1 := time.Now()
	err := b.Paint(c)
	return FrameTimes{Layout: t1.Sub(t0), Paint: time.Since(t1)}, c, err
}

// MaxScroll is how far scroll area id can scroll in pass c (0: not there).
func MaxScroll(c *Ctx, id string) float32 {
	if a, ok := c.ScrollArea(id); ok {
		return a.Max
	}
	return 0
}

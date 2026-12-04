package ui

import (
	"math"
	"time"
)

// Autoscroll: the middle button scrolls a page as browsers do.
//
// Pressing it over a scrollable area marks the spot (the origin, drawn as
// a small round mark with arrows) and takes the pointer: the further the
// pointer is above or below the origin, past a small dead zone, the faster
// the area scrolls that way, at the display's refresh rate (vsyncAuto).
//
//   - Click (press and release without leaving the dead zone): it keeps
//     scrolling until the next click of any button, Esc, a wheel turn, or
//     the window losing the pointer.
//   - Hold (press, move past the dead zone, release): it scrolls while the
//     button is down and stops when it is released.
//
// It lives in the host, so every page of every drawn window (the main
// window, the floating notes, the tray panel) gets it from its scroll
// areas, with nothing to do in the pages.

const (
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	idcSizeNS     = 32645 // the up-and-down arrow cursor
	autoDead      = 12    // logical px around the origin that don't scroll
	autoMarkR     = 15    // the origin mark's radius, logical px
)

// autoscroll is the middle button's scrolling, while it runs.
type autoscroll struct {
	id     string  // the scroll area ("" when not scrolling)
	ox, oy float32 // the origin, client pixels
	x, y   float32 // the pointer now (may be outside the window)
	held   bool    // the press that started it is still down
	moved  bool    // the pointer left the dead zone while held: releasing stops
	tick   int64   // qpc of the last step
}

// autoscrollSpeed is how fast (device px a second, positive down) the
// page scrolls with the pointer d device pixels below the origin (above
// when negative) at scale: nothing in the dead zone, then slow enough to
// read near it and quickly faster further out, as browsers do.
func autoscrollSpeed(d, scale float32) float32 {
	if scale <= 0 {
		scale = 1
	}
	e := (abs32(d) - autoDead*scale) / scale // logical px past the dead zone
	if e <= 0 {
		return 0
	}
	v := (4*e + 0.04*e*e) * scale
	if d < 0 {
		return -v
	}
	return v
}

// scrollableAt is the innermost vertical scroll area at (x, y) that has
// something to scroll.
func (c *Ctx) scrollableAt(x, y float32) (ScrollArea, bool) {
	for i := len(c.scrolls) - 1; i >= 0; i-- {
		if a := c.scrolls[i]; !a.Horizontal && a.Max > 0 && a.R.Contains(x, y) {
			return a, true
		}
	}
	return ScrollArea{}, false
}

// startAutoscroll begins middle-button scrolling at (x, y), if there is
// something to scroll there and nothing else holds the pointer.
func (h *host) startAutoscroll(x, y float32) {
	if h.last == nil || h.selecting || h.edDrag || h.drag != "" || h.pressed != "" {
		return
	}
	a, ok := h.last.scrollableAt(x, y)
	if !ok {
		return
	}
	delete(h.scrollTo, a.ID) // it takes over from a smooth scroll under way
	delete(h.scrollVel, a.ID)
	h.auto = autoscroll{id: a.ID, ox: x, oy: y, x: x, y: y, held: true, tick: qpcNow()}
	procSetCapture.Call(h.hwnd) // follows the pointer outside the window, sees the release
	h.applyCursor()
	h.setVsync(vsyncAuto, true)
	h.Invalidate() // the origin mark
}

// endAutoscroll stops middle-button scrolling: the page rests on a whole
// pixel (crisp text), the mark goes, the pointer is let go.
func (h *host) endAutoscroll() {
	a := h.auto
	if a.id == "" {
		return
	}
	h.auto = autoscroll{}
	h.setVsync(vsyncAuto, false)
	h.scroll[a.id] = float32(math.Round(float64(h.scroll[a.id])))
	procReleaseCapture.Call()
	if h.last != nil { // what is under the pointer now
		if hit, ok := h.last.HitAt(a.x, a.y); ok {
			h.hover, h.hand, h.ibeam = hit.ID, hit.showsHand(), hit.text || hit.editor || hit.ibeam
		} else {
			h.hover, h.hand, h.ibeam = "", false, false
		}
	}
	h.applyCursor()
	h.Invalidate()
}

// autoscrollMessage handles the messages that steer or end middle-button
// scrolling; ok is false for the rest (and for all of them while it isn't
// running, but a middle press, which may start it).
func (h *host) autoscrollMessage(m uint32, wp, lp uintptr) (uintptr, bool) {
	x, y := float32(int16(lp&0xFFFF)), float32(int16(lp>>16&0xFFFF))
	if h.auto.id == "" {
		if m == wmMButtonDown {
			h.startAutoscroll(x, y)
			return 0, true
		}
		return 0, false
	}
	a := &h.auto
	switch m {
	case wmMouseMove:
		a.x, a.y = x, y
		if a.held && (abs32(x-a.ox) > autoDead*h.scale || abs32(y-a.oy) > autoDead*h.scale) {
			a.moved = true // a hold: releasing the button stops
		}
		return 0, true
	case wmMButtonUp:
		if a.held {
			a.held = false
			if a.moved {
				h.endAutoscroll()
			}
		}
		return 0, true
	case wmLButtonDown, wmRButtonDown, wmMButtonDown:
		h.endAutoscroll() // the click that ends it does nothing else
		return 0, true
	case wmLButtonUp, wmRButtonUp:
		return 0, true
	case wmKeyDown:
		if wp == vkEscape {
			h.endAutoscroll()
			return 0, true
		}
	case wmMouseWheel, wmMouseHWheel:
		h.endAutoscroll() // the wheel takes over, as in browsers
	case wmCaptureChange:
		h.endAutoscroll() // another window took the pointer
	case wmSetCursor:
		h.applyCursor()
		return 1, true
	}
	return 0, false
}

// stepAutoscroll moves the area by the pointer's distance from the origin
// for the time since the last step; it reports whether the page moved.
func (h *host) stepAutoscroll() bool {
	a := &h.auto
	if a.id == "" || h.last == nil {
		h.setVsync(vsyncAuto, false)
		return false
	}
	area, ok := h.last.ScrollArea(a.id)
	if !ok {
		h.endAutoscroll() // the page changed under it
		return false
	}
	now := qpcNow()
	dt := qpcDur(now - a.tick)
	a.tick = now
	if dt <= 0 {
		return false
	}
	dt = min(dt, 100*time.Millisecond) // after a stall, no jump
	v := autoscrollSpeed(a.y-a.oy, h.scale)
	if v == 0 {
		return false
	}
	cur := h.scroll[a.id]
	to := max(0, min(area.Max, cur+v*float32(dt.Seconds())))
	if to == cur {
		return false
	}
	h.scroll[a.id] = to
	delete(h.scrollTo, a.id)
	delete(h.scrollVel, a.id)
	h.Invalidate()
	return true
}

// drawAutoscrollMark adds the origin mark on top of pass c: a round mark
// with arrows up and down, each lit while the page can go that way.
func (h *host) drawAutoscrollMark(c *Ctx) {
	a := h.auto
	area, ok := c.ScrollArea(a.id)
	if !ok {
		return
	}
	up, down := h.scroll[a.id] > 0.5, h.scroll[a.id] < area.Max-0.5
	r := c.Px(autoMarkR)
	ox, oy := float32(math.Round(float64(a.ox))), float32(math.Round(float64(a.oy)))
	arrow := c.Px(12)
	c.Draw(func(cv Canvas) {
		cv.Circle(ox, oy, r+max(1, c.Px(1)), col(ColEdge))
		cv.Circle(ox, oy, r, RGBA(ColCard, 0.94))
		cv.Circle(ox, oy, c.Px(2), col(ColMuted))
		for _, g := range []struct {
			glyph string
			dy    float32
			on    bool
		}{{GlyphUp, -r / 2, up}, {GlyphDown, r / 2, down}} {
			k := col(ColText)
			if !g.on {
				k = col(ColFaint)
			}
			DrawIcon(cv, g.glyph, RectF{ox - arrow/2, oy + g.dy - arrow/2, ox + arrow/2, oy + g.dy + arrow/2}, arrow, k)
		}
	})
}

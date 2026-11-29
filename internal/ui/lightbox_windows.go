package ui

import (
	"errors"
	"time"
	"unsafe"
)

// LightboxImage is the image and metadata shown inside the fullscreen Lightbox.
type LightboxImage struct {
	Key     string
	W, H    int
	Pixels  func() []byte // premultiplied BGRA (thumbnail immediately, full-res once loaded)
	Caption string        // e.g. "2 / 5 · 14:22"
}

// Lightbox is a reusable fullscreen, topmost layered popup window that displays
// screenshots over a dimmed scrim with chevron buttons, keyboard navigation,
// and two-click delete confirmation.
type Lightbox struct {
	hwnd      uintptr
	ownerHwnd uintptr
	surf      *Surface
	metrics   Metrics
	dpi       float32
	scale     float32
	mon       struct{ L, T, R, B int32 }

	hover, pressed string
	last           *Ctx
	confirmDel     bool
	confirmAt      time.Time

	Build    func() (img LightboxImage, index, total int, ok bool)
	OnStep   func(delta int)
	OnDelete func()
	OnClose  func()
}

const lightboxClass = "flit.Lightbox"

var (
	lightboxByHwnd    = map[uintptr]*Lightbox{}
	lightboxClassDone bool
	procMonitorFromHw = user32.NewProc("MonitorFromWindow")
)

const (
	lightboxDeleteConfirmAge = 4 * time.Second
	swShowActivated          = 5
)

// NewLightbox creates a hidden fullscreen lightbox popup window.
func NewLightbox() (*Lightbox, error) {
	m, err := D2DMetrics()
	if err != nil {
		return nil, err
	}
	if !lightboxClassDone {
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassEx{WndProc: windowsNewCallback(lightboxProc), Instance: moduleHandle(), ClassName: u16(lightboxClass), Cursor: cursor}
		wc.Size = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			return nil, errors.New("registering the lightbox class: " + err.Error())
		}
		lightboxClassDone = true
	}
	h, _, err := procCreateWindowExW.Call(wsExLayered|wsExToolWindow|wsExTopmost,
		uintptr(unsafe.Pointer(u16(lightboxClass))), uintptr(unsafe.Pointer(u16("flit preview"))),
		wsPopup, 0, 0, 100, 100, 0, 0, moduleHandle(), 0)
	if h == 0 {
		return nil, errors.New("creating the lightbox window: " + err.Error())
	}
	lb := &Lightbox{hwnd: h, metrics: m, dpi: 1, scale: 1}
	lightboxByHwnd[h] = lb
	return lb, nil
}

// Visible reports whether the fullscreen lightbox is currently open.
func (lb *Lightbox) Visible() bool {
	if lb == nil || lb.hwnd == 0 {
		return false
	}
	v, _, _ := procIsWindowVisible.Call(lb.hwnd)
	return v != 0
}

// Open sizes the lightbox to the monitor containing ownerHwnd, renders the active
// image over a dimmed fullscreen backdrop, and activates it for keyboard input.
func (lb *Lightbox) Open(ownerHwnd uintptr) {
	if lb == nil || lb.hwnd == 0 {
		return
	}
	lb.ownerHwnd = ownerHwnd
	lb.hover, lb.pressed = "", ""
	lb.confirmDel = false
	lb.syncMonitor(ownerHwnd)
	lb.Refresh()
	procSetWindowPos.Call(lb.hwnd, hwndTopmost, uintptr(lb.mon.L), uintptr(lb.mon.T),
		uintptr(lb.mon.R-lb.mon.L), uintptr(lb.mon.B-lb.mon.T), swpShowWindow)
	procSetForegroundWindow.Call(lb.hwnd)
}

// Close hides the lightbox and restores focus to the owning window if any.
func (lb *Lightbox) Close() {
	if lb == nil || lb.hwnd == 0 {
		return
	}
	lb.confirmDel = false
	lb.hover, lb.pressed = "", ""
	if lb.Visible() {
		procShowWindow.Call(lb.hwnd, swHide)
		if lb.ownerHwnd != 0 {
			procSetForegroundWindow.Call(lb.ownerHwnd)
		}
	}
}

// Destroy releases GPU/DIB surfaces and destroys the Win32 window.
func (lb *Lightbox) Destroy() {
	if lb == nil {
		return
	}
	lb.Close()
	if lb.surf != nil {
		lb.surf.Free()
		lb.surf = nil
	}
	if lb.hwnd != 0 {
		delete(lightboxByHwnd, lb.hwnd)
		procDestroyWindow.Call(lb.hwnd)
		lb.hwnd = 0
	}
}

// Refresh re-renders the lightbox and updates the layered window immediately.
func (lb *Lightbox) Refresh() {
	if lb == nil || lb.surf == nil {
		return
	}
	if lb.Build == nil {
		lb.Close()
		return
	}
	img, idx, total, ok := lb.Build()
	if !ok {
		lb.Close()
		return
	}
	if lb.confirmDel && time.Since(lb.confirmAt) > lightboxDeleteConfirmAge {
		lb.confirmDel = false
	}

	c := NewCtx(lb.scale, lb.metrics, time.Now(), lb.hover, lb.pressed, nil)
	layoutLightbox(c, float32(lb.surf.W), float32(lb.surf.H), img, idx, total, lb.confirmDel,
		func(d int) {
			lb.confirmDel = false
			if lb.OnStep != nil {
				lb.OnStep(d)
			}
		},
		func() {
			if !lb.confirmDel {
				lb.confirmDel = true
				lb.confirmAt = time.Now()
				lb.Refresh()
				return
			}
			lb.confirmDel = false
			if lb.OnDelete != nil {
				lb.OnDelete()
			}
		},
		func() {
			lb.Close()
			if lb.OnClose != nil {
				lb.OnClose()
			}
		},
	)
	lb.last = c

	p, err := BeginWith(lb.surf, ColorF{0, 0, 0, 0})
	if err != nil {
		return
	}
	c.Paint(p)
	if err := p.End(); err != nil {
		return
	}
	lb.present()
}

func (lb *Lightbox) syncMonitor(ownerHwnd uintptr) {
	var mon uintptr
	if ownerHwnd != 0 && procMonitorFromHw.Find() == nil {
		mon, _, _ = procMonitorFromHw.Call(ownerHwnd, monitorNearest)
	}
	if mon == 0 {
		mon, _, _ = procMonitorFromPoint.Call(0, monitorPrimary)
	}
	mi := monitorInfo{}
	mi.Size = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r != 0 {
		lb.mon = mi.Monitor
	} else {
		lb.mon = struct{ L, T, R, B int32 }{0, 0, 1280, 720}
	}
	dpi := float32(1)
	if procGetDpiForMonitor.Find() == nil && mon != 0 {
		var dx, dy uint32
		if r, _, _ := procGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r == 0 && dx > 0 {
			dpi = float32(dx) / 96
		}
	}
	lb.dpi = dpi
	lb.scale = dpi
	w, h := lb.mon.R-lb.mon.L, lb.mon.B-lb.mon.T
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
	}
	if lb.surf == nil || lb.surf.W != w || lb.surf.H != h {
		lb.surf.Free()
		if s, err := NewSurface(w, h); err == nil {
			lb.surf = s
		} else {
			lb.surf = nil
		}
	}
}

func (lb *Lightbox) present() {
	if lb.surf == nil {
		return
	}
	dst := point{lb.mon.L, lb.mon.T}
	size := struct{ CX, CY int32 }{lb.surf.W, lb.surf.H}
	src := point{}
	blend := uint32(0 | 0<<8 | 255<<16 | 1<<24)
	screen, _, _ := procGetDC.Call(0)
	procUpdateLayeredWindow.Call(lb.hwnd, screen, uintptr(unsafe.Pointer(&dst)), uintptr(unsafe.Pointer(&size)),
		lb.surf.dc, uintptr(unsafe.Pointer(&src)), 0, uintptr(unsafe.Pointer(&blend)), ulwAlpha)
	procReleaseDC.Call(0, screen)
}

// layoutLightbox populates c with the fullscreen backdrop, centered image, chevrons,
// top-right delete/close actions, and bottom caption pill. Extracted so layout and hit
// geometry can be verified headlessly in unit tests.
func layoutLightbox(c *Ctx, w, h float32, img LightboxImage, index, total int, confirmDel bool,
	onStep func(int), onDelete func(), onClose func()) {
	full := RectF{0, 0, w, h}
	c.Draw(func(cv Canvas) {
		cv.RoundRect(full, 0, ColorF{0.03, 0.03, 0.04, 0.84})
	})
	if onClose != nil {
		c.Click("lb:backdrop", full, onClose)
	}

	padX := c.Px(88)
	padY := c.Px(74)
	bounds := RectF{padX, padY, max(padX+1, w-padX), max(padY+1, h-padY)}
	var imgRect RectF
	if img.W > 0 && img.H > 0 {
		imgRect = fitAspectRect(bounds, img.W, img.H, 2.0*c.Scale)
	} else {
		imgRect = fitAspectRect(bounds, 16, 9, 0)
	}
	imgRad := c.Px(8)
	edge := max(1, c.Px(1))
	c.Draw(func(cv Canvas) {
		cv.RoundRect(imgRect.Inset(-edge), imgRad+edge, RGBA(ColInkOnDark, 0.16))
		cv.RoundRect(imgRect, imgRad, ColorF{0.08, 0.08, 0.1, 1})
		if img.Pixels != nil && img.W > 0 && img.H > 0 {
			if pix := img.Pixels(); len(pix) >= 4*img.W*img.H {
				cv.PushClip(imgRect)
				cv.ScaledBitmap(img.Key, imgRect, img.W, img.H, 1, func() []byte { return pix })
				cv.PopClip()
			}
		}
	})
	// Absorb clicks directly on the image so clicking it doesn't dismiss the lightbox.
	c.Click("lb:image", imgRect, func() {})

	btnSize := c.Px(44)
	btnMargin := c.Px(22)
	if total > 1 {
		drawCircleNav := func(id, glyph string, r RectF, enabled bool, step int) {
			hover := enabled && c.Hover == id
			press := enabled && c.Pressed == id
			bg := ColorF{0.15, 0.15, 0.17, 0.82}
			ic := RGBA(ColInkOnDark, 0.92)
			if !enabled {
				bg = ColorF{0.10, 0.10, 0.12, 0.45}
				ic = RGBA(ColInkOnDark, 0.28)
			} else if press {
				bg = ColorF{0.28, 0.28, 0.32, 0.94}
			} else if hover {
				bg = ColorF{0.23, 0.23, 0.26, 0.92}
			}
			c.Draw(func(cv Canvas) {
				cv.Circle((r.L+r.R)/2, (r.T+r.B)/2, r.W()/2, RGBA(ColInkOnDark, 0.14))
				cv.Circle((r.L+r.R)/2, (r.T+r.B)/2, r.W()/2-edge, bg)
				DrawIcon(cv, glyph, r, c.Px(22), ic)
			})
			if enabled && onStep != nil {
				c.Click(id, r, func() { onStep(step) })
			}
		}
		cy := h / 2
		prevR := RectF{btnMargin, cy - btnSize/2, btnMargin + btnSize, cy + btnSize/2}
		nextR := RectF{w - btnMargin - btnSize, cy - btnSize/2, w - btnMargin, cy + btnSize/2}
		drawCircleNav("lb:prev", GlyphChevronLeft, prevR, index > 0, -1)
		drawCircleNav("lb:next", GlyphChevron, nextR, index < total-1, +1)
	}

	// Top-right close and 2-click delete controls.
	topBtnH := c.Px(38)
	topY := c.Px(20)
	rightX := w - c.Px(22)

	closeR := RectF{rightX - topBtnH, topY, rightX, topY + topBtnH}
	rightX = closeR.L - c.Px(10)
	closeBg := ColorF{0.15, 0.15, 0.17, 0.82}
	if c.Pressed == "lb:close" {
		closeBg = ColorF{0.28, 0.28, 0.32, 0.94}
	} else if c.Hover == "lb:close" {
		closeBg = ColorF{0.23, 0.23, 0.26, 0.92}
	}
	c.Draw(func(cv Canvas) {
		cv.Circle((closeR.L+closeR.R)/2, (closeR.T+closeR.B)/2, topBtnH/2, RGBA(ColInkOnDark, 0.14))
		cv.Circle((closeR.L+closeR.R)/2, (closeR.T+closeR.B)/2, topBtnH/2-edge, closeBg)
		DrawIcon(cv, glyphClose, closeR, c.Px(18), RGBA(ColInkOnDark, 0.92))
	})
	if onClose != nil {
		c.Click("lb:close", closeR, onClose)
	}

	if onDelete != nil {
		delW := topBtnH
		delFont := c.F(fontBodySemi)
		delText := "Delete?"
		if confirmDel {
			delW = c.M.TextWidth(delText, delFont) + c.Px(46)
		}
		delR := RectF{rightX - delW, topY, rightX, topY + topBtnH}
		delBg := ColorF{0.15, 0.15, 0.17, 0.82}
		delBorder := RGBA(ColInkOnDark, 0.14)
		delFg := RGBA(ColInkOnDark, 0.9)
		if confirmDel {
			delBg = col(ColLive)
			delBorder = col(ColLive)
			delFg = col(ColInkOnDark)
		} else if c.Hover == "lb:delete" {
			delBg = ColorF{0.45, 0.14, 0.14, 0.9}
			delBorder = RGBA(ColLive, 0.65)
		}
		c.Draw(func(cv Canvas) {
			cv.RoundRect(delR, topBtnH/2, delBorder)
			cv.RoundRect(delR.Inset(edge), (topBtnH-2*edge)/2, delBg)
			iconBox := RectF{delR.L, delR.T, delR.L + topBtnH, delR.B}
			DrawIcon(cv, GlyphDelete, iconBox, c.Px(17), delFg)
			if confirmDel {
				cv.Text(delText, RectF{delR.L + topBtnH - c.Px(4), delR.T, delR.R - c.Px(12), delR.B}, delFont, delFg)
			}
		})
		c.Click("lb:delete", delR, onDelete)
	}

	// Bottom caption pill.
	if img.Caption != "" {
		capFont := c.F(fontSmall)
		capFont.Center = true
		capW := c.M.TextWidth(img.Caption, capFont) + c.Px(26)
		capH := c.Px(28)
		capY := h - c.Px(20) - capH
		capR := RectF{w/2 - capW/2, capY, w/2 + capW/2, capY + capH}
		c.Draw(func(cv Canvas) {
			cv.RoundRect(capR, capH/2, ColorF{0.10, 0.10, 0.12, 0.86})
			cv.Text(img.Caption, capR, capFont, RGBA(ColInkOnDark, 0.92))
		})
	}
}

func lightboxProc(hwnd uintptr, m uint32, wp, lp uintptr) uintptr {
	lb := lightboxByHwnd[hwnd]
	if lb == nil {
		return defWindowProc(hwnd, m, wp, lp)
	}
	switch m {
	case wmMouseMove:
		id := ""
		if lb.last != nil {
			if hit, ok := lb.last.HitAt(float32(int16(lp&0xFFFF)), float32(int16(lp>>16&0xFFFF))); ok && hit.OnClick != nil {
				id = hit.ID
			}
		}
		if id != lb.hover {
			lb.hover = id
			tme := struct {
				Size, Flags uint32
				Track       uintptr
				Hover       uint32
			}{Flags: tmeLeave, Track: lb.hwnd}
			tme.Size = uint32(unsafe.Sizeof(tme))
			procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			lb.Refresh()
		}
		return 0
	case wmMouseLeave:
		if lb.hover != "" {
			lb.hover = ""
			lb.Refresh()
		}
		return 0
	case wmSetCursor:
		if lp&0xFFFF == 1 && lb.hover != "" && lb.hover != "lb:backdrop" && lb.hover != "lb:image" {
			c, _, _ := procLoadCursorW.Call(0, idcHand)
			procSetCursor.Call(c)
			return 1
		}
	case wmLButtonDown:
		if lb.last != nil {
			if hit, ok := lb.last.HitAt(float32(int16(lp&0xFFFF)), float32(int16(lp>>16&0xFFFF))); ok && hit.OnClick != nil {
				lb.pressed = hit.ID
				procSetCapture.Call(lb.hwnd)
				lb.Refresh()
			}
		}
		return 0
	case wmLButtonUp:
		pressed := lb.pressed
		lb.pressed = ""
		procReleaseCapture.Call()
		if lb.last != nil {
			if hit, ok := lb.last.HitAt(float32(int16(lp&0xFFFF)), float32(int16(lp>>16&0xFFFF))); ok && hit.ID == pressed && hit.OnClick != nil {
				hit.OnClick()
				return 0
			}
		}
		lb.Refresh()
		return 0
	case wmCaptureChange:
		lb.pressed = ""
		return 0
	case wmKeyDown:
		switch wp {
		case vkEscape:
			lb.Close()
			if lb.OnClose != nil {
				lb.OnClose()
			}
			return 0
		case vkLeft:
			lb.confirmDel = false
			if lb.OnStep != nil {
				lb.OnStep(-1)
			}
			return 0
		case vkRight:
			lb.confirmDel = false
			if lb.OnStep != nil {
				lb.OnStep(+1)
			}
			return 0
		}
	}
	return defWindowProc(hwnd, m, wp, lp)
}

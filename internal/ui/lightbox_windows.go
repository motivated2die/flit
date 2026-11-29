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
// screenshots over a dimmed scrim with standard morphing chevron, delete, and
// close buttons plus keyboard navigation.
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
	buttons        ButtonAnims
	animating      bool
	openedAt       time.Time
	copiedAt       time.Time
	confirmDel     bool
	confirmAt      time.Time

	Build    func() (img LightboxImage, index, total int, ok bool)
	OnStep   func(delta int)
	OnCopy   func()
	OnDelete func()
	OnClose  func()
}

const (
	lightboxClass            = "flit.Lightbox"
	lightboxDeleteConfirmAge = 5 * time.Second
	lightboxCopiedFor        = 2 * time.Second
	lightboxOpenDur          = 150 * time.Millisecond
	timerLightboxAnim        = 10
	timerLightboxConfirm     = 11
	timerLightboxCopied      = 12
)

var (
	lightboxByHwnd    = map[uintptr]*Lightbox{}
	lightboxClassDone bool
	procMonitorFromHw = user32.NewProc("MonitorFromWindow")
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
	lb.buttons = ButtonAnims{}
	lb.copiedAt = time.Time{}
	lb.openedAt = time.Now()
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
	lb.stopTimers()
	lb.openedAt = time.Time{}
	lb.copiedAt = time.Time{}
	lb.confirmDel = false
	lb.hover, lb.pressed = "", ""
	lb.buttons = ButtonAnims{}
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

func (lb *Lightbox) stopTimers() {
	if lb.hwnd == 0 {
		return
	}
	if lb.animating {
		lb.animating = false
		procKillTimer.Call(lb.hwnd, timerLightboxAnim)
	}
	procKillTimer.Call(lb.hwnd, timerLightboxConfirm)
	procKillTimer.Call(lb.hwnd, timerLightboxCopied)
}

func (lb *Lightbox) triggerCopy() {
	if lb == nil || lb.OnCopy == nil {
		return
	}
	lb.OnCopy()
	lb.copiedAt = time.Now()
	if lb.hwnd != 0 {
		procSetTimer.Call(lb.hwnd, timerLightboxCopied, uintptr(lightboxCopiedFor/time.Millisecond), 0)
	}
	lb.Refresh()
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
	if lb.confirmDel && time.Since(lb.confirmAt) >= lightboxDeleteConfirmAge {
		lb.confirmDel = false
	}
	if !lb.copiedAt.IsZero() && time.Since(lb.copiedAt) >= lightboxCopiedFor {
		lb.copiedAt = time.Time{}
	}

	openEase := float32(1)
	if !lb.openedAt.IsZero() {
		if p := float64(time.Since(lb.openedAt)) / float64(lightboxOpenDur); p < 1 {
			if p < 0 {
				p = 0
			}
			openEase = float32(EaseOut(p))
		}
	}

	var onCopy func()
	if lb.OnCopy != nil {
		onCopy = lb.triggerCopy
	}
	copied := !lb.copiedAt.IsZero()

	c := NewCtx(lb.scale, lb.metrics, time.Now(), lb.hover, lb.pressed, nil)
	c.Buttons = &lb.buttons
	c.Shift = keyDown(vkShift)
	layoutLightbox(c, float32(lb.surf.W), float32(lb.surf.H), img, idx, total, lb.confirmDel, copied, openEase,
		func(d int) {
			lb.confirmDel = false
			lb.copiedAt = time.Time{}
			if lb.OnStep != nil {
				lb.OnStep(d)
			}
		},
		onCopy,
		func() {
			if lb.ShiftDeleteActive() || lb.confirmDel {
				lb.confirmDel = false
				if lb.OnDelete != nil {
					lb.OnDelete()
				}
				return
			}
			lb.confirmDel = true
			lb.confirmAt = time.Now()
			if lb.hwnd != 0 {
				procSetTimer.Call(lb.hwnd, timerLightboxConfirm, uintptr(lightboxDeleteConfirmAge/time.Millisecond), 0)
			}
			lb.Refresh()
		},
		func() {
			lb.Close()
			if lb.OnClose != nil {
				lb.OnClose()
			}
		},
	)
	lb.buttons.prune()
	lb.last = c

	wantAnim := c.Animating || c.AnimatingFast
	if wantAnim && !lb.animating {
		lb.animating = true
		procSetTimer.Call(lb.hwnd, timerLightboxAnim, 16, 0)
	} else if !wantAnim && lb.animating {
		lb.animating = false
		procKillTimer.Call(lb.hwnd, timerLightboxAnim)
	}
	if !lb.confirmDel && lb.hwnd != 0 {
		procKillTimer.Call(lb.hwnd, timerLightboxConfirm)
	}
	if lb.copiedAt.IsZero() && lb.hwnd != 0 {
		procKillTimer.Call(lb.hwnd, timerLightboxCopied)
	}

	p, err := BeginWith(lb.surf, ColorF{0, 0, 0, 0})
	if err != nil {
		return
	}
	c.Paint(p)
	if err := p.End(); err != nil {
		return
	}
	lb.present(openEase)
}

// ShiftDeleteActive reports whether Shift is held (bypassing 2-click confirm).
func (lb *Lightbox) ShiftDeleteActive() bool { return keyDown(vkShift) }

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

func (lb *Lightbox) present(openEase float32) {
	if lb.surf == nil {
		return
	}
	dst := point{lb.mon.L, lb.mon.T}
	size := struct{ CX, CY int32 }{lb.surf.W, lb.surf.H}
	src := point{}
	alpha := uint32(max(1, min(255, int(openEase*255+0.5))))
	blend := uint32(0 | 0<<8 | alpha<<16 | 1<<24)
	screen, _, _ := procGetDC.Call(0)
	procUpdateLayeredWindow.Call(lb.hwnd, screen, uintptr(unsafe.Pointer(&dst)), uintptr(unsafe.Pointer(&size)),
		lb.surf.dc, uintptr(unsafe.Pointer(&src)), 0, uintptr(unsafe.Pointer(&blend)), ulwAlpha)
	procReleaseDC.Call(0, screen)
}

// layoutLightbox populates c with the fullscreen backdrop, centered image, standard
// morphing Button controls (prev/next chevrons, delete with "Click again", copy,
// close), and bottom caption pill. Extracted so layout and animations can be tested headlessly.
func layoutLightbox(c *Ctx, w, h float32, img LightboxImage, index, total int, confirmDel, copied bool, openEase float32,
	onStep func(int), onCopy, onDelete, onClose func()) {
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
	if openEase < 1 {
		c.Animating = true
		c.AnimatingFast = true
		if openEase < 0 {
			openEase = 0
		}
		zoom := 0.95 + 0.05*openEase
		cx := (imgRect.L + imgRect.R) / 2
		cy := (imgRect.T + imgRect.B) / 2
		hw := imgRect.W() * zoom / 2
		hh := imgRect.H() * zoom / 2
		imgRect = RectF{cx - hw, cy - hh, cx + hw, cy + hh}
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

	btnMargin := c.Px(22)
	if total > 1 {
		prevBtn := Button{
			ID:       "lb:prev",
			MorphKey: "lb:prev",
			Glyph:    GlyphChevronLeft,
			Large:    true,
			Disabled: index <= 0 || onStep == nil,
			OnClick:  func() { onStep(-1) },
		}
		pw := prevBtn.Width(c)
		prevBtn.Layout(c, btnMargin, h/2-pw/2, pw)

		nextBtn := Button{
			ID:       "lb:next",
			MorphKey: "lb:next",
			Glyph:    GlyphChevron,
			Large:    true,
			Disabled: index >= total-1 || onStep == nil,
			OnClick:  func() { onStep(+1) },
		}
		nw := nextBtn.Width(c)
		nextBtn.Layout(c, w-btnMargin-nw, h/2-nw/2, nw)
	}

	// Top-right standard close, copy image, and 2-click morphing delete buttons.
	topY := c.Px(20)
	rightX := w - c.Px(22)

	closeBtn := Button{
		ID:       "lb:close",
		MorphKey: "lb:close",
		Glyph:    glyphClose,
		OnClick:  onClose,
	}
	cw := closeBtn.Width(c)
	closeBtn.Layout(c, rightX-cw, topY, cw)
	rightX -= cw + c.Px(10)

	if onCopy != nil {
		copyGlyph := GlyphCopy
		if copied {
			copyGlyph = GlyphCheck
		}
		copyBtn := Button{
			ID:       "lb:copy",
			MorphKey: "lb:copy",
			Glyph:    copyGlyph,
			OnClick:  onCopy,
		}
		cpw := copyBtn.Width(c)
		copyBtn.Layout(c, rightX-cpw, topY, cpw)
		rightX -= cpw + c.Px(10)
	}

	if onDelete != nil {
		delBtn := Button{
			ID:          "lb:delete",
			MorphKey:    "lb:delete",
			Glyph:       GlyphDelete,
			HoverDanger: !c.Shift,
			Danger:      c.Shift || confirmDel,
			OnClick:     onDelete,
		}
		if confirmDel && !c.Shift {
			delBtn.Label = "Click again"
			delBtn.HoverDanger = false
			delBtn.Danger = true
		}
		dw := delBtn.Width(c)
		delBtn.Layout(c, rightX-dw, topY, dw)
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
	case wmTimer:
		switch wp {
		case timerLightboxAnim:
			if lb.Visible() {
				lb.Refresh()
			} else {
				lb.stopTimers()
			}
		case timerLightboxConfirm:
			procKillTimer.Call(hwnd, timerLightboxConfirm)
			if lb.confirmDel {
				lb.confirmDel = false
				if lb.Visible() {
					lb.Refresh()
				}
			}
		case timerLightboxCopied:
			procKillTimer.Call(hwnd, timerLightboxCopied)
			if !lb.copiedAt.IsZero() {
				lb.copiedAt = time.Time{}
				if lb.Visible() {
					lb.Refresh()
				}
			}
		}
		return 0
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
	case wmKeyUp:
		if wp == vkShift && lb.hover != "" {
			lb.Refresh()
			return 0
		}
	case wmKeyDown:
		switch wp {
		case vkShift:
			if lb.hover != "" {
				lb.Refresh()
			}
			return 0
		case vkEscape:
			lb.Close()
			if lb.OnClose != nil {
				lb.OnClose()
			}
			return 0
		case vkLeft:
			lb.confirmDel = false
			lb.copiedAt = time.Time{}
			if lb.OnStep != nil {
				lb.OnStep(-1)
			}
			return 0
		case vkRight:
			lb.confirmDel = false
			lb.copiedAt = time.Time{}
			if lb.OnStep != nil {
				lb.OnStep(+1)
			}
			return 0
		case 'C':
			if keyDown(vkControl) && !keyDown(vkMenu) {
				lb.triggerCopy()
				return 0
			}
		}
	}
	return defWindowProc(hwnd, m, wp, lp)
}

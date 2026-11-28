package ui

import (
	"fmt"
	"math"
	"strings"
)

// PopoverLink is a clickable row inside a hover popover (for example, a
// previous recorded meeting in a recurring series).
type PopoverLink struct {
	ID      string
	Title   string
	Detail  string // right-aligned date/time, muted
	OnClick func()
}

// CalendarBadge is a calendar icon placed to the left of a page title.
// Hovering over it opens a popover directly below the icon, left-aligned with
// the icon's left edge and extending downward and to the right.
type CalendarBadge struct {
	ID        string
	Glyph     string  // GlyphMeeting or GlyphCalendarRepeat
	H         float32 // logical row height (0 = 42, matching Title TextField)
	Header    string  // small caption at top of popover (e.g. "From your calendar")
	Title     string  // original calendar event title
	When      string  // scheduled time window
	Place     string  // optional location / provider
	Action    string  // optional footer link (e.g. "Not this meeting")
	OnAction  func()
	PrevTitle string        // caption above Prev (e.g. "Previous meetings")
	Prev      []PopoverLink // up to 3 earlier recordings in the same recurring series
}

const (
	calBadgeIcon = 22
	calBadgeH    = 42
	calPopMaxW   = 320
	calPopMinW   = 220
	calPopPadX   = 14
	calPopPadY   = 12
	calPopGap    = 2
	calPopRowH   = 28
)

// Width is the visual width of the calendar icon so it lines up with page text.
func (b CalendarBadge) Width(c *Ctx) float32 { return c.Px(calBadgeIcon) }

func (b CalendarBadge) Layout(c *Ctx, x, y, w float32) float32 {
	h := c.Px(calBadgeH)
	if b.H > 0 {
		h = c.Px(b.H)
	}
	iconSize := c.Px(calBadgeIcon)
	iconRect := RectF{x, y, x + iconSize, y + h}
	hitPad := c.Px(5)
	hitRect := RectF{x - hitPad, y + hitPad, x + iconSize + hitPad, y + h - hitPad}

	prefix := b.ID + ":"
	open := b.ID != "" && (c.Hover == b.ID || strings.HasPrefix(c.Hover, prefix) ||
		c.Pressed == b.ID || strings.HasPrefix(c.Pressed, prefix))

	glyph := b.Glyph
	if glyph == "" {
		glyph = GlyphMeeting
	}

	c.Draw(func(cv Canvas) {
		fg := col(ColMuted)
		if open {
			cv.RoundRect(hitRect, c.Px(7), RGBA(ColCardHover, 0.85))
			fg = col(ColText)
		}
		DrawIcon(cv, glyph, iconRect, iconSize, fg)
	})
	if b.ID != "" {
		c.HoverArea(b.ID, hitRect)
	}

	if open {
		clip := c.ClipRect()
		c.Overlay(func(oc *Ctx) {
			b.layoutPopover(oc, x, hitRect, y+h, clip)
		})
	}
	return h
}

func (b CalendarBadge) layoutPopover(c *Ctx, iconLeft float32, hitRect RectF, rowBottom float32, clip RectF) {
	padX := c.Px(calPopPadX)
	padY := c.Px(calPopPadY)
	popL := iconLeft
	popT := rowBottom + c.Px(calPopGap)

	popW := c.Px(calPopMaxW)
	if avail := clip.R - popL - c.Px(16); avail > 0 && avail < popW {
		popW = max(c.Px(calPopMinW), avail)
	}
	inW := popW - 2*padX

	fCap := c.F(fontCaption)
	fTitle := c.F(fontBodySemi)
	fSmall := c.F(fontSmall)

	// Measure popover height before painting the card background.
	curY := popT + padY
	var headerRect, titleRect, whenRect, placeRect, divRect, prevCapRect, actionRect RectF
	if b.Header != "" {
		headerRect = RectF{popL + padX, curY, popL + popW - padX, curY + c.Px(16)}
		curY = headerRect.B + c.Px(4)
	}
	if b.Title != "" {
		th := c.M.ParagraphHeight(b.Title, fTitle, inW)
		titleRect = RectF{popL + padX, curY, popL + popW - padX, curY + th}
		curY = titleRect.B + c.Px(3)
	}
	if b.When != "" {
		wh := c.M.ParagraphHeight(b.When, fSmall, inW)
		whenRect = RectF{popL + padX, curY, popL + popW - padX, curY + wh}
		curY = whenRect.B + c.Px(2)
	}
	if b.Place != "" {
		ph := c.M.ParagraphHeight(b.Place, fSmall, inW)
		placeRect = RectF{popL + padX, curY, popL + popW - padX, curY + ph}
		curY = placeRect.B + c.Px(2)
	}

	type linkLayout struct {
		id   string
		link PopoverLink
		r    RectF
	}
	var links []linkLayout
	if len(b.Prev) > 0 {
		curY += c.Px(8)
		lineH := max(1, c.Px(1))
		divRect = RectF{popL + padX, curY, popL + popW - padX, curY + lineH}
		curY = divRect.B + c.Px(8)
		if b.PrevTitle != "" {
			prevCapRect = RectF{popL + padX, curY, popL + popW - padX, curY + c.Px(16)}
			curY = prevCapRect.B + c.Px(4)
		}
		rowH := c.Px(calPopRowH)
		rowPad := c.Px(6)
		for _, p := range b.Prev {
			rr := RectF{popL + padX - rowPad, curY, popL + popW - padX + rowPad, curY + rowH}
			links = append(links, linkLayout{id: b.ID + ":prev:" + p.ID, link: p, r: rr})
			curY += rowH + c.Px(2)
		}
	}

	if b.Action != "" && b.OnAction != nil {
		curY += c.Px(6)
		aw := c.M.TextWidth(b.Action, fSmall)
		actionRect = RectF{popL + padX, curY, popL + padX + aw + c.Px(4), curY + c.Px(20)}
		curY = actionRect.B
	}

	popRect := RectF{popL, popT, popL + popW, curY + padY}
	rad := c.Px(10)

	// Bridge the small gap between the icon hit box and the popover top so
	// moving the pointer straight down keeps the popover open.
	bridge := RectF{hitRect.L, hitRect.B, max(hitRect.R, popL+c.Px(36)), popT}
	c.HoverArea(b.ID+":bridge", bridge)
	c.HoverArea(b.ID+":pop", popRect)

	actionID := b.ID + ":action"
	c.Draw(func(cv Canvas) {
		// Soft drop shadow, hairline border, card surface.
		DrawPopoverSurface(cv, popRect, rad, c.Scale)

		if b.Header != "" {
			cv.Text(b.Header, headerRect, fCap, col(ColFaint))
		}
		if b.Title != "" {
			cv.Paragraph(b.Title, titleRect, fTitle, col(ColText))
		}
		if b.When != "" {
			cv.Paragraph(b.When, whenRect, fSmall, col(ColMuted))
		}
		if b.Place != "" {
			cv.Paragraph(b.Place, placeRect, fSmall, col(ColMuted))
		}
		if divRect.W() > 0 {
			cv.RoundRect(divRect, 0, col(ColDivider))
		}
		if b.PrevTitle != "" && prevCapRect.W() > 0 {
			cv.Text(b.PrevTitle, prevCapRect, fCap, col(ColFaint))
		}
		for _, it := range links {
			hover := c.Hover == it.id
			pressed := c.Pressed == it.id
			if pressed {
				cv.RoundRect(it.r, c.Px(6), col(ColControl))
			} else if hover {
				cv.RoundRect(it.r, c.Px(6), col(ColCardHover))
			}
			inL := it.r.L + c.Px(6)
			inR := it.r.R - c.Px(6)
			icoR := RectF{inL, it.r.T, inL + c.Px(14), it.r.B}
			icoCol := col(ColMuted)
			if hover {
				icoCol = col(ColText)
			}
			DrawIcon(cv, GlyphArticle, icoR, c.Px(13), icoCol)
			textL := icoR.R + c.Px(6)
			textR := inR
			if it.link.Detail != "" {
				dw := float32(math.Ceil(float64(c.M.TextWidth(it.link.Detail, fSmall))))
				detL := inR - dw
				cv.Text(it.link.Detail, RectF{detL, it.r.T, inR, it.r.B}, fSmall, col(ColMuted))
				textR = detL - c.Px(8)
			}
			if textR > textL {
				cv.Text(it.link.Title, RectF{textL, it.r.T, textR, it.r.B}, fSmall, col(ColText))
			}
		}
		if b.Action != "" && b.OnAction != nil {
			ac := col(ColMuted)
			if c.Hover == actionID || c.Pressed == actionID {
				ac = col(ColText)
			}
			cv.Text(b.Action, actionRect, fSmall, ac)
		}
	})

	for _, it := range links {
		if it.link.OnClick != nil {
			c.Click(it.id, it.r, it.link.OnClick)
		}
	}
	if b.Action != "" && b.OnAction != nil {
		c.Click(actionID, actionRect, b.OnAction)
	}
}

// DrawPopoverSurface paints the rounded popover background, hairline edge,
// and soft multi-layer gradient shadow used across dropdowns and hover cards.
func DrawPopoverSurface(cv Canvas, r RectF, radius, scale float32) {
	px := func(v float32) float32 { return float32(math.Round(float64(v * scale))) }
	edge := max(1, px(1))
	alphas := []float32{0.16, 0.11, 0.065, 0.03}
	if IsLight() {
		alphas = []float32{0.08, 0.055, 0.035, 0.015}
	}
	for i, a := range alphas {
		d := px(float32(3 + 3*i))
		cv.RoundRect(RectF{r.L - d/2, r.T + px(1), r.R + d/2, r.B + d}, radius+d/2, ColorF{0, 0, 0, a})
	}
	cv.RoundRect(r, radius, col(ColEdge))
	cv.RoundRect(r.Inset(edge), max(0, radius-edge), col(ColCard))
}

// MenuOption is one entry, section header, or divider in a MenuButton popover.
type MenuOption struct {
	ID      string
	Label   string
	Detail  string
	Glyph   string
	Heading bool // draws as an upper-case non-clickable section caption
	Divider bool // draws a hairline separator
	OnClick func()
}

// MenuButton is a pill button that opens a dropdown menu popover anchored below it.
type MenuButton struct {
	ID       string
	Label    string
	Glyph    string
	Primary  bool
	Disabled bool
	Small    bool
	Large    bool
	Chevron  bool
	Open     bool
	OnToggle func()
	OnClose  func()
	Items    []MenuOption
}

func (m MenuButton) asButton() Button {
	return Button{
		ID:       m.ID,
		Label:    m.Label,
		Glyph:    m.Glyph,
		Primary:  m.Primary,
		Disabled: m.Disabled,
		Small:    m.Small,
		Large:    m.Large,
	}
}

func (m MenuButton) Width(c *Ctx) float32 {
	w := m.asButton().Width(c)
	if m.Chevron {
		w += c.Px(16)
	}
	return w
}

func (m MenuButton) Layout(c *Ctx, x, y, w float32) float32 {
	b := m.asButton()
	bw := b.Width(c)
	if m.Chevron {
		bw += c.Px(16)
	}
	bh := b.height(c)
	r := RectF{x, y, x + bw, y + bh}

	bg := col(ColControl)
	text := col(ColText)
	if m.Primary {
		bg, text = col(ColText), col(ColInk)
	}
	if !m.Disabled && (c.Hover == m.ID || m.Open) {
		if m.Primary {
			bg = RGBA(ColText, 0.90)
		} else {
			bg = col(ColControlHi)
		}
	}
	if m.Disabled {
		text.A *= 0.35
	}
	f := c.F(b.font())
	f.Center = true
	glyphSz := c.Px(16)
	if m.Small {
		glyphSz = c.Px(14)
	}
	c.Draw(func(cv Canvas) {
		cv.RoundRect(r, bh/2, bg)
		pad := c.Px(16)
		if m.Small {
			pad = c.Px(11)
		} else if m.Large {
			pad = c.Px(22)
		}
		lx := r.L + pad
		rx := r.R - pad
		if m.Chevron {
			cr := RectF{rx - c.Px(12), r.T, rx, r.B}
			DrawIcon(cv, GlyphDown, cr, c.Px(12), text)
			rx = cr.L - c.Px(4)
		}
		if m.Glyph != "" {
			gr := RectF{lx, r.T, lx + glyphSz, r.B}
			DrawIcon(cv, m.Glyph, gr, glyphSz, text)
			lx = gr.R + c.Px(6)
		}
		if m.Label != "" {
			cv.Text(m.Label, RectF{lx, r.T, rx, r.B}, f, text)
		}
	})
	if !m.Disabled && m.OnToggle != nil {
		c.Click(m.ID, r, m.OnToggle)
	}

	if m.Open && !m.Disabled && len(m.Items) > 0 {
		clip := c.ClipRect()
		c.Overlay(func(oc *Ctx) {
			m.layoutMenu(oc, r, clip)
		})
	}
	return bh
}

func (m MenuButton) layoutMenu(c *Ctx, anchor, clip RectF) {
	c.Click(m.ID+":backdrop", RectF{0, 0, 1e6, 1e6}, func() {
		if m.OnClose != nil {
			m.OnClose()
		}
	})

	pad := c.Px(6)
	rowH := c.Px(28)
	headH := c.Px(20)
	divH := c.Px(9)
	popW := max(c.Px(230), anchor.W())

	fRow := c.F(fontBody)
	fDetail := c.F(fontSmall)
	fHead := c.F(fontCaption)
	for _, it := range m.Items {
		if it.Divider || it.Heading {
			continue
		}
		rw := c.M.TextWidth(it.Label, fRow) + c.Px(44)
		if it.Detail != "" {
			rw += c.M.TextWidth(it.Detail, fDetail) + c.Px(16)
		}
		popW = max(popW, min(c.Px(340), rw))
	}

	popH := 2 * pad
	for _, it := range m.Items {
		switch {
		case it.Divider:
			popH += divH
		case it.Heading:
			popH += headH
		default:
			popH += rowH
		}
	}

	popL := anchor.L
	if clip.R > 0 && clip.R < 1e5 && popL+popW > clip.R-c.Px(16) {
		popL = max(c.Px(16), clip.R-c.Px(16)-popW)
	}
	popT := anchor.B + c.Px(4)
	menuR := RectF{popL, popT, popL + popW, popT + popH}
	rad := c.Px(10)

	c.HoverArea(m.ID+":pop", menuR)

	type rowLayout struct {
		id  string
		opt MenuOption
		r   RectF
	}
	var clickRows []rowLayout
	type drawStep struct {
		opt MenuOption
		r   RectF
		id  string
	}
	var steps []drawStep
	cy := popT + pad
	for idx, it := range m.Items {
		switch {
		case it.Divider:
			steps = append(steps, drawStep{opt: it, r: RectF{popL + pad + c.Px(4), cy + divH/2, popL + popW - pad - c.Px(4), cy + divH/2 + max(1, c.Px(1))}})
			cy += divH
		case it.Heading:
			steps = append(steps, drawStep{opt: it, r: RectF{popL + pad + c.Px(8), cy + c.Px(2), popL + popW - pad - c.Px(8), cy + headH}})
			cy += headH
		default:
			id := fmt.Sprintf("%s:item:%d", m.ID, idx)
			if it.ID != "" {
				id = m.ID + ":" + it.ID
			}
			rr := RectF{popL + pad, cy, popL + popW - pad, cy + rowH}
			steps = append(steps, drawStep{opt: it, r: rr, id: id})
			clickRows = append(clickRows, rowLayout{id: id, opt: it, r: rr})
			cy += rowH
		}
	}

	c.Draw(func(cv Canvas) {
		DrawPopoverSurface(cv, menuR, rad, c.Scale)
		inPad := c.Px(8)
		for _, st := range steps {
			switch {
			case st.opt.Divider:
				cv.RoundRect(st.r, 0, col(ColDivider))
			case st.opt.Heading:
				cv.Text(strings.ToUpper(st.opt.Label), st.r, fHead, col(ColFaint))
			default:
				hi := c.Hover == st.id || c.Pressed == st.id
				if hi {
					cv.RoundRect(st.r, c.Px(6), col(ColControlHi))
				}
				lx := st.r.L + inPad
				if st.opt.Glyph != "" {
					gc := col(ColMuted)
					if hi {
						gc = col(ColText)
					}
					DrawIcon(cv, st.opt.Glyph, RectF{lx, st.r.T, lx + c.Px(15), st.r.B}, c.Px(14), gc)
					lx += c.Px(21)
				}
				rx := st.r.R - inPad
				if st.opt.Detail != "" {
					dw := c.M.TextWidth(st.opt.Detail, fDetail) + c.Px(8)
					cv.Text(st.opt.Detail, RectF{rx - dw, st.r.T, rx, st.r.B}, fDetail, col(ColMuted))
					rx -= dw
				}
				cv.Text(st.opt.Label, RectF{lx, st.r.T, rx, st.r.B}, fRow, col(ColText))
			}
		}
	})

	for _, cr := range clickRows {
		cr := cr
		if cr.opt.OnClick != nil {
			c.Click(cr.id, cr.r, func() {
				if m.OnClose != nil {
					m.OnClose()
				}
				cr.opt.OnClick()
			})
		}
	}
}

package ui

import (
	"fmt"
	"image/color"
	"math"
	"slices"
	"time"
)

// PeekStack lays out Top and Bottom stacked vertically with zero gap while
// painting Bottom's draw ops underneath Top's so Top's rounded bottom corners
// frame cleanly over a peeking footer card (used by the Notes card + gallery).
type PeekStack struct {
	Top, Bottom Node
}

func (p PeekStack) Layout(c *Ctx, x, y, w float32) float32 {
	if p.Top == nil && p.Bottom == nil {
		return 0
	}
	if p.Bottom == nil {
		return p.Top.Layout(c, x, y, w)
	}
	if p.Top == nil {
		return p.Bottom.Layout(c, x, y, w)
	}

	topStart := len(c.ops)
	topH := p.Top.Layout(c, x, y, w)
	botStart := len(c.ops)
	botH := p.Bottom.Layout(c, x, y+topH, w)
	botEnd := len(c.ops)

	if botH <= 0 || botEnd == botStart || botStart == topStart {
		return topH + botH
	}

	// Paint Bottom behind Top while keeping hit registration order intact
	// (Bottom sits strictly below Top in Y, with Peek overlap purely visual).
	topLen := botStart - topStart
	botOps := slices.Clone(c.ops[botStart:botEnd])
	copy(c.ops[topStart+len(botOps):botEnd], c.ops[topStart:topStart+topLen])
	copy(c.ops[topStart:topStart+len(botOps)], botOps)
	return topH + botH
}

// GalleryItem is one thumbnail shown chronologically inside ImageGallery.
type GalleryItem struct {
	ID        string
	Key       string        // bitmap cache key (should include timestamp and pixel dims)
	ThumbW    int           // decoded thumbnail pixel width (or stored ThumbW)
	ThumbH    int           // decoded thumbnail pixel height (or stored ThumbH)
	Pixels    func() []byte // premultiplied BGRA bytes (nil while loading)
	Timestamp string        // optional elapsed recording badge (e.g. "14:22")
}

// GalleryState persists horizontal scroll, drag tracking, and smooth scroll-to-end
// state across repaints for one session gallery.
type GalleryState struct {
	ScrollX      float32
	TargetX      float32
	Animating    bool
	ScrollToEnd  bool
	Dragging     bool
	DragStartX   float32
	DragStartSc  float32
	DragMoved    bool
	HoverShownID string // latches hover actions open while pointer stays on the same thumbnail or its buttons
}

// ImageGallery is a compact horizontal thumbnail strip with click-and-drag
// scrolling (no scrollbar), edge scroll gradients, hover quick-delete buttons,
// and click-to-open fullscreen preview.
type ImageGallery struct {
	ID        string
	Items     []GalleryItem
	State     *GalleryState
	Peek      bool   // true: two-layer peeking card under Notes card; false: docked FloatWindow footer
	ConfirmID string // item ID currently showing compact dual-icon confirmation
	CopiedID  string // item ID briefly showing checkmark after quick-copy
	OnOpen    func(index int)
	OnCopy    func(index int)
	OnDelete  func(index int, immediate bool)
}

const (
	galleryThumbH      = 54 // ~20% shorter than 68px for compact horizontal strip
	galleryThumbMinW   = 40
	galleryThumbMaxW   = 120
	galleryGap         = 8
	galleryPadY        = 8
	galleryPadX        = 10
	galleryPeekOverlap = 28 // extends well above Notes card's 10px bottom radius so gallery's top corners stay hidden
	galleryFadeW       = 34
	galleryHoverDel    = 500 * time.Millisecond
)

func (g ImageGallery) Layout(c *Ctx, x, y, w float32) float32 {
	if len(g.Items) == 0 {
		return 0
	}
	st := g.State
	if st == nil {
		st = &GalleryState{}
	}

	thumbH := c.Px(galleryThumbH)
	minW := c.Px(galleryThumbMinW)
	maxW := c.Px(galleryThumbMaxW)
	gap := c.Px(galleryGap)
	padY := c.Px(galleryPadY)
	padX := c.Px(galleryPadX)
	h := thumbH + 2*padY

	cardL, cardR := x, max(x, x+w)
	cardRect := RectF{cardL, y, cardR, y + h}
	if !c.Visible(cardRect) {
		return h
	}

	tileWidths := make([]float32, len(g.Items))
	var contentW float32
	for i, it := range g.Items {
		tw := thumbH * 4 / 3
		if it.ThumbW > 0 && it.ThumbH > 0 {
			tw = thumbH * float32(it.ThumbW) / float32(it.ThumbH)
		}
		tw = float32(math.Round(float64(max(minW, min(maxW, tw)))))
		tileWidths[i] = tw
		if i > 0 {
			contentW += gap
		}
		contentW += tw
	}

	trackL := cardL + padX
	trackR := max(trackL, cardR-padX)
	availW := max(0, trackR-trackL)
	maxScroll := max(0, contentW-availW)

	scrollID := g.ID + ":scroll"
	if !st.Dragging && !st.Animating && c.Scroll != nil {
		if v, ok := c.Scroll[scrollID]; ok {
			st.ScrollX = v
		}
	}
	if st.ScrollToEnd {
		st.ScrollToEnd = false
		st.TargetX = maxScroll
		if maxScroll > st.ScrollX+0.5 {
			if c.ScrollTo != nil {
				c.ScrollTo(scrollID, maxScroll)
			} else {
				st.Animating = true
			}
		} else {
			st.ScrollX = maxScroll
			st.Animating = false
		}
	}
	if st.Dragging {
		st.Animating = false
	} else if st.Animating {
		diff := st.TargetX - st.ScrollX
		if abs32(diff) < 0.75 {
			st.ScrollX = st.TargetX
			st.Animating = false
		} else {
			st.ScrollX += diff * 0.28
			c.Animating = true
			c.AnimatingFast = true
		}
	}
	st.ScrollX = max(0, min(maxScroll, st.ScrollX))
	if c.Scroll != nil && c.Scroll[scrollID] != st.ScrollX {
		c.Scroll[scrollID] = st.ScrollX
	}

	// Draw peeking card background (extending upward behind the Notes card) or docked strip.
	cardRad := c.Px(10)
	edge := max(1, c.Px(1))
	peekTop := y
	if g.Peek {
		peekTop = y - c.Px(galleryPeekOverlap)
	}
	bgClip := RectF{cardL, peekTop, cardR, y + h}
	c.Draw(func(cv Canvas) {
		cv.PushClip(bgClip)
		if g.Peek {
			outer := RectF{cardL, peekTop, cardR, y + h}
			cv.RoundRect(outer, cardRad, col(ColEdge))
			cv.RoundRect(outer.Inset(edge), max(1, cardRad-edge), col(ColSidebar))
		} else {
			cv.RoundRect(cardRect, 0, col(ColSidebar))
		}
		cv.PopClip()
	})

	tileTop := y + padY
	tileRects := make([]RectF, len(g.Items))
	visRects := make([]RectF, len(g.Items))
	trackClip := RectF{trackL, tileTop, trackR, tileTop + thumbH}

	cx := trackL - st.ScrollX
	for i := range g.Items {
		tw := tileWidths[i]
		tr := RectF{cx, tileTop, cx + tw, tileTop + thumbH}
		tileRects[i] = tr
		vr := tr.Intersect(trackClip)
		if vr.W() > 0 && vr.H() > 0 {
			visRects[i] = vr
		}
		cx += tw + gap
	}

	c.Draw(func(cv Canvas) {
		cv.PushClip(trackClip)
		for i, it := range g.Items {
			tr := tileRects[i]
			if tr.R < trackL || tr.L > trackR {
				continue
			}

			cv.RoundRect(tr, 0, col(ColEdge))
			inner := tr.Inset(edge)
			cv.RoundRect(inner, 0, col(ColControl))

			if it.Pixels != nil && it.ThumbW > 0 && it.ThumbH > 0 {
				if pix := it.Pixels(); len(pix) >= 4*it.ThumbW*it.ThumbH {
					dst := coverFitRect(inner, it.ThumbW, it.ThumbH)
					cv.PushClip(inner)
					cv.ScaledBitmap(it.Key, dst, it.ThumbW, it.ThumbH, 1, func() []byte { return pix })
					cv.PopClip()
				}
			}

			if it.Timestamp != "" {
				tsFont := c.F(Font{Family: uiFont, Size: 9, Weight: 600, Center: true})
				tsW := c.M.TextWidth(it.Timestamp, tsFont) + c.Px(8)
				tsH := c.Px(14)
				padB := c.Px(3)
				if tsW+2*padB <= inner.W() {
					pill := RectF{inner.L + padB, inner.B - padB - tsH, inner.L + padB + tsW, inner.B - padB}
					cv.RoundRect(pill, c.Px(3.5), RGBA(ColInkOnLight, 0.76))
					cv.Text(it.Timestamp, pill, tsFont, col(ColInkOnDark))
				}
			}
		}

		// Edge fades hint at additional thumbnails beyond the left/right scroll boundaries.
		fw := int(min(c.Px(galleryFadeW), availW/3))
		fh := int(trackClip.H())
		if fw > 2 && fh > 0 {
			solid := ColSidebar
			if st.ScrollX > 1 {
				keyL := fmt.Sprintf("galfade:L:%d:%d:%v", fw, fh, solid)
				cv.Bitmap(keyL, trackL, trackClip.T, fw, fh, 1, func() []byte {
					return horizFadePixels(fw, fh, solid, true, 0.96)
				})
			}
			if maxScroll-st.ScrollX > 1 {
				keyR := fmt.Sprintf("galfade:R:%d:%d:%v", fw, fh, solid)
				cv.Bitmap(keyR, trackR-float32(fw), trackClip.T, fw, fh, 1, func() []byte {
					return horizFadePixels(fw, fh, solid, false, 0.96)
				})
			}
		}
		cv.PopClip()
	})

	clipRect := cardRect
	if len(c.clips) > 0 {
		clipRect = cardRect.Intersect(c.clips[len(c.clips)-1])
	}

	makeDragHandler := func() func(px, py float32, done bool) {
		scrollID := g.ID + ":scroll"
		onOpen := g.OnOpen
		thresh := 4 * c.Scale
		return func(px, py float32, done bool) {
			if done {
				wasDrag := st.DragMoved
				st.Dragging = false
				st.DragMoved = false
				if !wasDrag && onOpen != nil {
					for i, tr := range visRects {
						if tr.W() > 0 && tr.Contains(px, py) {
							onOpen(i)
							return
						}
					}
				}
				return
			}
			if !st.Dragging {
				st.Dragging = true
				st.Animating = false
				st.HoverShownID = ""
				st.DragMoved = false
				st.DragStartX = px
				st.DragStartSc = st.ScrollX
				return
			}
			dx := px - st.DragStartX
			if !st.DragMoved && abs32(dx) > thresh {
				st.DragMoved = true
			}
			if st.DragMoved {
				next := max(0, min(maxScroll, st.DragStartSc-dx))
				st.ScrollX = next
				if c.SetScroll != nil {
					c.SetScroll(scrollID, next)
				}
			}
		}
	}
	dragHandler := makeDragHandler()

	// Register horizontal Shift+wheel ScrollArea plus drag-to-pan targets:
	// strip background keeps the normal arrow until grabbed; tiles show hand on hover
	// and switch to grab once dragged past threshold.
	stripRect := cardRect.Intersect(clipRect)
	if stripRect.W() > 0 && stripRect.H() > 0 {
		c.AddScroll(ScrollArea{ID: scrollID, R: stripRect, Max: maxScroll, Step: 96, Horizontal: true})
		c.PanDrag(g.ID+":strip", stripRect, false, dragHandler)
	}
	for i, it := range g.Items {
		vr := visRects[i]
		if vr.W() <= 0 || vr.H() <= 0 {
			continue
		}
		vr = vr.Intersect(clipRect)
		if vr.W() > 0 && vr.H() > 0 {
			c.PanDrag(g.ID+":tile:"+it.ID, vr, true, dragHandler)
		}
	}

	hoveredItem := ""
	for _, it := range g.Items {
		if c.Hover == g.ID+":tile:"+it.ID || c.Hover == g.ID+":del:"+it.ID || c.Hover == g.ID+":copy:"+it.ID {
			hoveredItem = it.ID
			break
		}
	}
	if st.Dragging || hoveredItem == "" || hoveredItem != st.HoverShownID {
		st.HoverShownID = ""
	}

	// Render top-right quick-delete and bottom-right quick-copy Buttons
	// (500ms hover delay, kept visible while pointer stays on the same image
	// or its buttons; instant when Shift held).
	if !st.Dragging && (g.OnDelete != nil || g.OnCopy != nil) {
		c.PushClip(cardRect)
		for i, it := range g.Items {
			vr := visRects[i]
			if vr.W() <= 0 || vr.H() <= 0 {
				continue
			}
			tileID := g.ID + ":tile:" + it.ID
			delID := g.ID + ":del:" + it.ID
			copyID := g.ID + ":copy:" + it.ID
			confirming := g.ConfirmID == it.ID
			copied := g.CopiedID == it.ID
			onBtn := c.Hover == delID || c.Hover == copyID
			if onBtn {
				st.HoverShownID = it.ID
			}
			latched := st.HoverShownID == it.ID && hoveredItem == it.ID

			showActions := confirming || copied || latched || onBtn || (c.Hover == tileID && c.Shift)
			if !showActions && c.Hover == tileID {
				var elapsed time.Duration
				if !c.HoverSince.IsZero() {
					elapsed = c.Now.Sub(c.HoverSince)
				}
				if elapsed >= galleryHoverDel {
					showActions = true
					st.HoverShownID = it.ID
				} else {
					c.RepaintAfter(galleryHoverDel - elapsed)
				}
			}
			if !showActions {
				continue
			}

			idx := i
			immediate := c.Shift
			rightX := vr.R - c.Px(4)
			if g.OnDelete != nil {
				onDel := g.OnDelete
				btn := Button{
					ID:          delID,
					MorphKey:    delID,
					Glyph:       GlyphDelete,
					Small:       true,
					HoverDanger: !immediate,
					Danger:      immediate || confirming,
					OnClick: func() {
						onDel(idx, immediate)
					},
				}
				if confirming && !immediate {
					btn.Glyph = GlyphDeleteFilled
					btn.TrailGlyph = GlyphCheck
					btn.HoverDanger = false
					btn.Danger = true
				}
				bw := btn.Width(c)
				bx := max(trackL, min(trackR-bw, rightX-bw))
				by := vr.T + c.Px(4)
				btn.Layout(c, bx, by, bw)
			}
			if g.OnCopy != nil {
				onCopy := g.OnCopy
				copyGlyph := GlyphCopy
				if copied {
					copyGlyph = GlyphCheck
				}
				copyBtn := Button{
					ID:       copyID,
					MorphKey: copyID,
					Glyph:    copyGlyph,
					Small:    true,
					OnClick: func() {
						onCopy(idx)
					},
				}
				cw := copyBtn.Width(c)
				ch := copyBtn.height(c)
				cx := max(trackL, min(trackR-cw, rightX-cw))
				cy := vr.B - c.Px(4) - ch
				copyBtn.Layout(c, cx, cy, cw)
			}
		}
		c.PopClip()
	}

	return h
}

// horizFadePixels renders an edge gradient fading from solid edge (left when fromLeft,
// right when !fromLeft) smoothly to transparent, dithered like glowPixels/fadePixels.
func horizFadePixels(w, h int, k color.RGBA, fromLeft bool, opacity float64) []byte {
	pix := make([]byte, 4*w*h)
	for x := range w {
		u := (float64(x) + 0.5) / float64(w) // 0 at left edge, 1 at right edge
		var t float64
		if fromLeft {
			t = 1 - u
		} else {
			t = u
		}
		a := opacity * t * t * (3 - 2*t)
		for y := range h {
			alpha := math.Round(a*255 + dither(x, y) - 0.5)
			if alpha <= 0 {
				continue
			}
			alpha = min(255, alpha)
			i := 4 * (y*w + x)
			pix[i] = uint8(math.Round(float64(k.B) * alpha / 255))
			pix[i+1] = uint8(math.Round(float64(k.G) * alpha / 255))
			pix[i+2] = uint8(math.Round(float64(k.R) * alpha / 255))
			pix[i+3] = uint8(alpha)
		}
	}
	return pix
}

func coverFitRect(dst RectF, srcW, srcH int) RectF {
	if srcW <= 0 || srcH <= 0 || dst.W() <= 0 || dst.H() <= 0 {
		return dst
	}
	scale := max(dst.W()/float32(srcW), dst.H()/float32(srcH))
	w := float32(srcW) * scale
	h := float32(srcH) * scale
	cx := (dst.L + dst.R) / 2
	cy := (dst.T + dst.B) / 2
	return RectF{cx - w/2, cy - h/2, cx + w/2, cy + h/2}
}

func fitAspectRect(bounds RectF, srcW, srcH int, maxScale float32) RectF {
	if srcW <= 0 || srcH <= 0 || bounds.W() <= 0 || bounds.H() <= 0 {
		return bounds
	}
	scale := min(bounds.W()/float32(srcW), bounds.H()/float32(srcH))
	if maxScale > 0 {
		scale = min(scale, maxScale)
	}
	w := float32(srcW) * scale
	h := float32(srcH) * scale
	cx := (bounds.L + bounds.R) / 2
	cy := (bounds.T + bounds.B) / 2
	return RectF{cx - w/2, cy - h/2, cx + w/2, cy + h/2}
}

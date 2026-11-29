package ui

import (
	"math"
)

// GalleryItem is one thumbnail shown chronologically inside ImageGallery.
type GalleryItem struct {
	ID        string
	Key       string        // bitmap cache key (should include ID)
	ThumbW    int           // decoded thumbnail pixel width (or stored ThumbW)
	ThumbH    int           // decoded thumbnail pixel height (or stored ThumbH)
	Pixels    func() []byte // premultiplied BGRA bytes (nil while loading)
	Timestamp string        // optional elapsed recording badge (e.g. "14:22")
}

// GalleryState persists horizontal scroll, drag tracking, and smooth scroll-to-end
// state across repaints for one session gallery.
type GalleryState struct {
	ScrollX     float32
	TargetX     float32
	Animating   bool
	ScrollToEnd bool
	Dragging    bool
	DragStartX  float32
	DragStartSc float32
	DragMoved   bool
}

// ImageGallery is a compact horizontal thumbnail strip with click-and-drag
// scrolling (no scrollbar) and click-to-open fullscreen preview.
type ImageGallery struct {
	ID     string
	Items  []GalleryItem
	State  *GalleryState
	Peek   bool // true: inset peeking card under Notes card; false: full-width recessed strip
	OnOpen func(index int)
}

const (
	galleryThumbH    = 68
	galleryThumbMinW = 48
	galleryThumbMaxW = 148
	galleryGap       = 8
	galleryPadY      = 10
	galleryPadX      = 12
	galleryPeekInset = 10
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

	cardL, cardR := x, x+w
	if g.Peek {
		inset := c.Px(galleryPeekInset)
		if cardR-cardL > 2*(inset+padX) {
			cardL += inset
			cardR -= inset
		}
	}
	cardR = max(cardL, cardR)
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
	trackR := cardR - padX
	availW := max(0, trackR-trackL)
	maxScroll := max(0, contentW-availW)

	if st.ScrollToEnd {
		st.ScrollToEnd = false
		st.TargetX = maxScroll
		if maxScroll > st.ScrollX+0.5 {
			st.Animating = true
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

	// Paint peek card or docked bottom strip background.
	peekTop := y
	if g.Peek {
		peekTop = y - c.Px(12)
	}
	cardRad := c.Px(10)
	edge := max(1, c.Px(1))
	clipRect := cardRect
	if len(c.clips) > 0 {
		clipRect = cardRect.Intersect(c.clips[len(c.clips)-1])
	}

	c.Draw(func(cv Canvas) {
		cv.PushClip(cardRect)
		if g.Peek {
			outer := RectF{cardL, peekTop, cardR, y + h}
			cv.RoundRect(outer, cardRad, col(ColEdge))
			cv.RoundRect(outer.Inset(edge), max(1, cardRad-edge), col(ColSidebar))
			cv.RoundRect(RectF{cardL + edge, y, cardR - edge, y + edge}, 0, RGBA(ColDivider, 0.7))
		} else {
			cv.RoundRect(cardRect, 0, col(ColSidebar))
			cv.RoundRect(RectF{cardL, y, cardR, y + edge}, 0, col(ColDivider))
		}
		cv.PopClip()
	})

	hovered := c.Hover == g.ID+":strip" && !st.Dragging
	tileRects := make([]RectF, len(g.Items))
	tileTop := y + padY
	tileRad := c.Px(6)
	tileInnerRad := max(1, tileRad-edge)
	cx := trackL - st.ScrollX
	var hoverX, hoverY float32
	hasHover := hovered && hoverPosAvailable(c)
	_ = hasHover
	_ = hoverX
	_ = hoverY

	c.Draw(func(cv Canvas) {
		cv.PushClip(RectF{trackL, tileTop - edge, trackR, tileTop + thumbH + edge})
		px := trackL - st.ScrollX
		for i, it := range g.Items {
			tw := tileWidths[i]
			tr := RectF{px, tileTop, px + tw, tileTop + thumbH}
			tileRects[i] = tr
			px += tw + gap
			if tr.R < trackL || tr.L > trackR {
				continue
			}

			cv.RoundRect(tr, tileRad, col(ColEdge))
			inner := tr.Inset(edge)
			cv.RoundRect(inner, tileRad-edge, col(ColControl))

			if it.Pixels != nil && it.ThumbW > 0 && it.ThumbH > 0 {
				if pix := it.Pixels(); len(pix) >= 4*it.ThumbW*it.ThumbH {
					dst := coverFitRect(inner, it.ThumbW, it.ThumbH)
					cv.PushClip(inner)
					cv.ScaledBitmap(it.Key, dst, it.ThumbW, it.ThumbH, 1, func() []byte { return pix })
					cv.PopClip()
				}
			}

			if hovered {
				// Subtle top rim hint when pointer rests on the strip.
				cv.RoundRect(RectF{inner.L, inner.T, inner.R, inner.T + edge}, tileInnerRad, RGBA(ColText, 0.14))
			}

			if it.Timestamp != "" {
				tsFont := c.F(Font{Family: uiFont, Size: 9.5, Weight: 600, Center: true})
				tsW := c.M.TextWidth(it.Timestamp, tsFont) + c.Px(10)
				tsH := c.Px(16)
				padB := c.Px(4)
				if tsW+2*padB <= inner.W() {
					pill := RectF{inner.L + padB, inner.B - padB - tsH, inner.L + padB + tsW, inner.B - padB}
					cv.RoundRect(pill, c.Px(4), RGBA(ColInkOnLight, 0.76))
					cv.Text(it.Timestamp, pill, tsFont, col(ColInkOnDark))
				}
			}
		}
		cv.PopClip()
	})

	// Precompute tile rects for hit resolution even when offscreen-scrolled or before Draw runs.
	cx = trackL - st.ScrollX
	for i := range g.Items {
		tw := tileWidths[i]
		tileRects[i] = RectF{cx, tileTop, cx + tw, tileTop + thumbH}
		cx += tw + gap
	}

	dragRect := RectF{cardL, y, cardR, y + h}
	if clipRect.W() > 0 && clipRect.H() > 0 {
		dragRect = dragRect.Intersect(clipRect)
	}
	if dragRect.W() > 0 && dragRect.H() > 0 {
		scrollID := g.ID + ":scroll"
		onOpen := g.OnOpen
		thresh := 4 * c.Scale
		c.Drag(g.ID+":strip", dragRect, func(px, py float32, done bool) {
			if done {
				wasDrag := st.DragMoved
				st.Dragging = false
				st.DragMoved = false
				if !wasDrag && onOpen != nil {
					for i, tr := range tileRects {
						if tr.Contains(px, py) {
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
		})
	}
	return h
}

func hoverPosAvailable(c *Ctx) bool { return false }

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

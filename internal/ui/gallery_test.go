package ui

import (
	"image"
	"image/color"
	"strings"
	"testing"
	"time"
)

type galleryRectRecorder struct {
	recorder
	roundRects []struct {
		r   RectF
		rad float32
	}
	polys int
}

func (g *galleryRectRecorder) RoundRect(r RectF, rad float32, _ ColorF) {
	g.roundRects = append(g.roundRects, struct {
		r   RectF
		rad float32
	}{r, rad})
}

func (g *galleryRectRecorder) Polygons(p [][]PointF, _ ColorF) {
	if len(p) > 0 {
		g.polys++
	}
}

func testGalleryPixels(w, h int, col color.NRGBA) []byte {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			im.SetNRGBA(x, y, col)
		}
	}
	pix, _, _ := ImageToBGRA(im)
	return pix
}

func TestImageGalleryEmptyAndPeekVsDocked(t *testing.T) {
	c := ctx("", nil)
	if h := (ImageGallery{ID: "gal", State: &GalleryState{}, Peek: true}).Layout(c, 0, 0, 600); h != 0 {
		t.Fatalf("empty gallery height = %v, want 0", h)
	}

	items := []GalleryItem{
		{ID: "img-001", Key: "k1", ThumbW: 240, ThumbH: 180, Pixels: func() []byte { return testGalleryPixels(240, 180, color.NRGBA{R: 200, A: 255}) }, Timestamp: "02:14"},
		{ID: "img-002", Key: "k2", ThumbW: 360, ThumbH: 180, Pixels: func() []byte { return testGalleryPixels(360, 180, color.NRGBA{G: 200, A: 255}) }},
	}

	// Compact height (~20% shorter), sharp thumbnail corners, deep Peek overlap (>20px above y),
	// and matching full width in both Peek and Docked modes.
	cPeek := ctx("", nil)
	hPeek := (ImageGallery{ID: "gal", Items: items, State: &GalleryState{}, Peek: true}).Layout(cPeek, 0, 200, 600)
	if want := float32(galleryThumbH + 2*galleryPadY); hPeek != want {
		t.Fatalf("peek height = %v, want %v", hPeek, want)
	}
	recPeek := &galleryRectRecorder{}
	cPeek.Paint(recPeek)
	if len(recPeek.roundRects) == 0 || recPeek.roundRects[0].r.T > 200-24 {
		t.Fatalf("peek card top = %+v, want <= %v to hide top rounded corners behind Notes card", recPeek.roundRects, 200-24)
	}
	// Thumbnail rects inside track should be sharp (rad == 0) with a 1px sharp border around inner fill.
	var sharpBorders, sharpInner int
	for _, rr := range recPeek.roundRects {
		if rr.r.T >= 200 && rr.r.H() == galleryThumbH {
			if rr.rad != 0 {
				t.Fatalf("thumbnail border rect has radius %v, want 0 (sharp corners)", rr.rad)
			}
			sharpBorders++
		}
		if rr.r.T >= 200 && rr.r.H() == galleryThumbH-2 {
			if rr.rad != 0 {
				t.Fatalf("thumbnail inner rect has radius %v, want 0 (sharp corners)", rr.rad)
			}
			sharpInner++
		}
	}
	if sharpBorders != len(items) || sharpInner != len(items) {
		t.Fatalf("sharp borders=%d inner=%d, want %d each", sharpBorders, sharpInner, len(items))
	}
	hit, ok := cPeek.HitByID("gal:strip")
	if !ok {
		t.Fatal("missing strip hit in peek mode")
	}
	if hit.R.L != 0 || hit.R.R != 600 {
		t.Fatalf("peek rect horizontal bounds = [%v, %v], want [0, 600] matching notes card", hit.R.L, hit.R.R)
	}
	if hit.showsHand() || !hit.grabOnDrag {
		t.Fatalf("strip cursor flags: showsHand=%v grabOnDrag=%v, want false/true", hit.showsHand(), hit.grabOnDrag)
	}
	tileHit, ok := cPeek.HitByID("gal:tile:img-001")
	if !ok || !tileHit.showsHand() || !tileHit.grabOnDrag {
		t.Fatalf("tile cursor flags: ok=%v showsHand=%v grabOnDrag=%v, want true/true/true", ok, tileHit.showsHand(), tileHit.grabOnDrag)
	}

	cDock := ctx("", nil)
	(ImageGallery{ID: "gal", Items: items, State: &GalleryState{}, Peek: false}).Layout(cDock, 0, 200, 600)
	hitDock, ok := cDock.HitByID("gal:strip")
	if !ok || hitDock.R.L != 0 || hitDock.R.R != 600 {
		t.Fatalf("docked rect = %+v ok=%v", hitDock.R, ok)
	}
}

type orderTagNode struct {
	text string
	h    float32
}

func (o orderTagNode) Layout(c *Ctx, x, y, w float32) float32 {
	c.Draw(func(cv Canvas) { cv.Text(o.text, RectF{x, y, x + w, y + o.h}, c.F(fontBody), col(ColText)) })
	return o.h
}

func TestPeekStackPaintsBottomBehindTop(t *testing.T) {
	c := ctx("", nil)
	h := PeekStack{
		Top:    orderTagNode{text: "TOP", h: 100},
		Bottom: orderTagNode{text: "BOTTOM", h: 70},
	}.Layout(c, 0, 0, 400)
	if h != 170 {
		t.Fatalf("PeekStack height = %v, want 170", h)
	}
	rec := &recorder{}
	c.Paint(rec)
	if strings.Join(rec.texts, "|") != "BOTTOM|TOP" {
		t.Fatalf("draw order = %v, want [BOTTOM TOP]", rec.texts)
	}
}

func TestImageGalleryEdgeFadesHoverDeleteAndShift(t *testing.T) {
	var items []GalleryItem
	for i := range 8 {
		id := string(rune('a' + i))
		pix := testGalleryPixels(240, 180, color.NRGBA{B: 180, A: 255})
		items = append(items, GalleryItem{ID: id, Key: id, ThumbW: 240, ThumbH: 180, Pixels: func() []byte { return pix }})
	}
	st := &GalleryState{}
	var deleted []bool
	var copied []int
	g := ImageGallery{
		ID:       "gal",
		Items:    items,
		State:    st,
		Peek:     true,
		OnCopy:   func(idx int) { copied = append(copied, idx) },
		OnDelete: func(_ int, immediate bool) { deleted = append(deleted, immediate) },
	}

	// At ScrollX == 0, only right fade appears (no left fade).
	c0 := ctx("", nil)
	g.Layout(c0, 0, 0, 300)
	rec0 := &recorder{}
	c0.Paint(rec0)
	b0 := strings.Join(rec0.bitmaps, "|")
	if strings.Contains(b0, "galfade:L:") || !strings.Contains(b0, "galfade:R:") {
		t.Fatalf("at ScrollX=0 fades = %q, want right fade only", b0)
	}

	// Mid-scroll shows both left and right fades.
	st.ScrollX = 40
	cMid := ctx("", nil)
	g.Layout(cMid, 0, 0, 300)
	recMid := &recorder{}
	cMid.Paint(recMid)
	bMid := strings.Join(recMid.bitmaps, "|")
	if !strings.Contains(bMid, "galfade:L:") || !strings.Contains(bMid, "galfade:R:") {
		t.Fatalf("mid-scroll fades = %q, want both L and R", bMid)
	}

	// Before 500ms hover: no delete or copy button yet, schedules RepaintAfter.
	st.ScrollX = 0
	cEarly := NewCtx(1, fakeMetrics{}, time.Now(), "gal:tile:a", "", nil)
	cEarly.HoverSince = cEarly.Now.Add(-200 * time.Millisecond)
	g.Layout(cEarly, 0, 0, 300)
	if _, ok := cEarly.HitByID("gal:del:a"); ok {
		t.Fatal("delete button shown before 500ms hover threshold")
	}
	if _, ok := cEarly.HitByID("gal:copy:a"); ok {
		t.Fatal("copy button shown before 500ms hover threshold")
	}
	if cEarly.nextRepaint <= 0 || cEarly.nextRepaint > 400*time.Millisecond {
		t.Fatalf("expected ~300ms RepaintAfter, got %v", cEarly.nextRepaint)
	}

	// At >= 500ms hover: quick-delete (top-right) and quick-copy (bottom-right) both appear.
	cReady := NewCtx(1, fakeMetrics{}, time.Now(), "gal:tile:a", "", nil)
	cReady.HoverSince = cReady.Now.Add(-550 * time.Millisecond)
	g.Layout(cReady, 0, 0, 300)
	dh, ok := cReady.HitByID("gal:del:a")
	if !ok {
		t.Fatal("delete button missing after 500ms hover")
	}
	ch, ok := cReady.HitByID("gal:copy:a")
	if !ok {
		t.Fatal("copy button missing after 500ms hover")
	}
	if ch.R.T < dh.R.B || ch.R.R != dh.R.R {
		t.Fatalf("copy button (%v) should sit bottom-right below delete button (%v)", ch.R, dh.R)
	}
	ch.OnClick()
	if len(copied) != 1 || copied[0] != 0 {
		t.Fatalf("copied indices = %v, want [0]", copied)
	}
	dh.OnClick()
	if len(deleted) != 1 || deleted[0] {
		t.Fatalf("normal delete immediate flags = %v, want [false]", deleted)
	}

	// Moving onto a button and back onto the same tile (with reset HoverSince)
	// keeps both buttons visible until the pointer leaves that image.
	cOnBtn := NewCtx(1, fakeMetrics{}, cReady.Now.Add(10*time.Millisecond), "gal:del:a", "", nil)
	cOnBtn.HoverSince = cOnBtn.Now
	g.Layout(cOnBtn, 0, 0, 300)
	cBackOnTile := NewCtx(1, fakeMetrics{}, cOnBtn.Now.Add(10*time.Millisecond), "gal:tile:a", "", nil)
	cBackOnTile.HoverSince = cBackOnTile.Now
	g.Layout(cBackOnTile, 0, 0, 300)
	if _, ok := cBackOnTile.HitByID("gal:del:a"); !ok {
		t.Fatal("delete button disappeared when pointer moved back onto same image")
	}
	if _, ok := cBackOnTile.HitByID("gal:copy:a"); !ok {
		t.Fatal("copy button disappeared when pointer moved back onto same image")
	}

	// Leaving the image (moving to strip background or another tile) clears the latch.
	cLeave := NewCtx(1, fakeMetrics{}, cBackOnTile.Now.Add(10*time.Millisecond), "gal:tile:b", "", nil)
	cLeave.HoverSince = cLeave.Now
	g.Layout(cLeave, 0, 0, 300)
	if st.HoverShownID != "" {
		t.Fatalf("HoverShownID = %q after leaving image a, want empty", st.HoverShownID)
	}
	if _, ok := cLeave.HitByID("gal:del:a"); ok {
		t.Fatal("tile a delete button should hide after moving to tile b")
	}

	// CopiedID keeps quick-copy visible as checkmark even without tile hover.
	g.CopiedID = "a"
	cCopied := ctx("", nil)
	g.Layout(cCopied, 0, 0, 300)
	if _, ok := cCopied.HitByID("gal:copy:a"); !ok {
		t.Fatal("copy button missing while CopiedID matches")
	}
	g.CopiedID = ""

	// Holding Shift shows delete + copy buttons immediately (0ms) and passes immediate=true.
	cShift := NewCtx(1, fakeMetrics{}, time.Now(), "gal:tile:a", "", nil)
	cShift.HoverSince = cShift.Now
	cShift.Shift = true
	g.Layout(cShift, 0, 0, 300)
	dhShift, ok := cShift.HitByID("gal:del:a")
	if !ok {
		t.Fatal("Shift+hover should show delete button immediately at 0ms")
	}
	if _, ok := cShift.HitByID("gal:copy:a"); !ok {
		t.Fatal("Shift+hover should show copy button immediately at 0ms")
	}
	dhShift.OnClick()
	if len(deleted) != 2 || !deleted[1] {
		t.Fatalf("Shift delete immediate flags = %v, want [false true]", deleted)
	}

	// ConfirmID renders compact dual-icon pill ([filled trash + check]) at top-right
	// while keeping bottom-right quick-copy stationary with zero layout shift.
	g.ConfirmID = "a"
	anims := &ButtonAnims{}
	cConf := NewCtx(1, fakeMetrics{}, cReady.Now, "", "", nil)
	cConf.Buttons = anims
	g.Layout(cConf, 0, 0, 300)
	dhConf, ok := cConf.HitByID("gal:del:a")
	if !ok {
		t.Fatal("confirm button missing")
	}
	chConf, ok := cConf.HitByID("gal:copy:a")
	if !ok {
		t.Fatal("copy button missing at bottom-right while confirming delete")
	}
	if chConf.R != ch.R {
		t.Fatalf("copy button shifted during delete confirmation: got %v, want %v", chConf.R, ch.R)
	}
	if dhConf.R.W() <= 24 || dhConf.R.W() > 48 {
		t.Fatalf("dual-icon confirm button width = %v, want compact (24, 48]", dhConf.R.W())
	}
	recConf := &galleryRectRecorder{}
	cConf.Paint(recConf)
	if strings.Contains(strings.Join(recConf.texts, "|"), "Click again") {
		t.Fatalf("confirm texts = %v, should use dual icons instead of 'Click again'", recConf.texts)
	}
	if recConf.polys < 2 {
		t.Fatalf("dual-icon polygon count = %d, want >= 2 (filled trash + check)", recConf.polys)
	}

	// Transitioning back from dual-icon -> single trash morphs smoothly via ButtonAnims.
	g.ConfirmID = ""
	cBack := NewCtx(1, fakeMetrics{}, cConf.Now.Add(20*time.Millisecond), "gal:tile:a", "", nil)
	cBack.HoverSince = cBack.Now.Add(-600 * time.Millisecond)
	cBack.Buttons = anims
	g.Layout(cBack, 0, 0, 300)
	if !cBack.AnimatingFast {
		t.Fatal("expected ButtonAnims morph animation when toggling dual-icon confirm")
	}
}

func TestImageGalleryDragVsClickAndScrollToEnd(t *testing.T) {
	var items []GalleryItem
	for i := range 8 {
		id := string(rune('a' + i))
		pix := testGalleryPixels(240, 180, color.NRGBA{B: 180, A: 255})
		items = append(items, GalleryItem{ID: id, Key: id, ThumbW: 240, ThumbH: 180, Pixels: func() []byte { return pix }})
	}
	st := &GalleryState{ScrollToEnd: true}
	opened := -1
	g := ImageGallery{ID: "gal", Items: items, State: st, Peek: false, OnOpen: func(i int) { opened = i }}

	// ScrollToEnd arms smooth animation to maxScroll on narrow 320px strip.
	c := ctx("", nil)
	c.SetScroll = func(string, float32) {}
	g.Layout(c, 0, 0, 320)
	if st.TargetX <= 0 || !st.Animating || !c.AnimatingFast {
		t.Fatalf("ScrollToEnd state = %+v AnimatingFast=%v", st, c.AnimatingFast)
	}

	// Reset to 0, simulate click on first tile (no movement -> OnOpen(0)).
	st = &GalleryState{}
	g.State = st
	c = ctx("", nil)
	c.SetScroll = func(string, float32) {}
	g.Layout(c, 0, 0, 320)
	hit, _ := c.HitByID("gal:strip")
	hit.OnDrag(30, 30, false) // press
	hit.OnDrag(30, 30, true)  // release without drag
	if opened != 0 {
		t.Fatalf("click opened = %d, want 0", opened)
	}

	// Simulate horizontal left-drag (panning right) -> scrolls ScrollX without opening.
	opened = -1
	hit.OnDrag(200, 30, false) // press
	hit.OnDrag(80, 30, false)  // drag 120px left -> ScrollX becomes 120
	hit.OnDrag(80, 30, true)   // release
	if st.ScrollX < 100 || opened != -1 {
		t.Fatalf("drag ScrollX=%v opened=%d, want ScrollX>=100 opened=-1", st.ScrollX, opened)
	}
}

func TestImageGalleryShiftWheelAndGrabCursor(t *testing.T) {
	if grabCursor() == 0 {
		t.Fatal("grabCursor() returned 0")
	}

	var items []GalleryItem
	for i := range 8 {
		id := string(rune('a' + i))
		pix := testGalleryPixels(240, 180, color.NRGBA{G: 160, A: 255})
		items = append(items, GalleryItem{ID: id, Key: id, ThumbW: 240, ThumbH: 180, Pixels: func() []byte { return pix }})
	}
	st := &GalleryState{}
	h := &host{
		scale:  1,
		scroll: map[string]float32{"page:notes": 0},
		vsync: vsyncPacer{
			wait: func() { time.Sleep(time.Hour) },
			post: func(uintptr) {},
		},
	}
	defer h.stopTimers()

	c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", h.scroll)
	c.AddScroll(ScrollArea{ID: "page:notes", R: RectF{0, 0, 320, 400}, Max: 500})
	ImageGallery{ID: "gal", Items: items, State: st, Peek: true}.Layout(c, 0, 20, 320)
	h.last = c

	// Point inside gallery strip: unmodified wheel scrolls the outer vertical page, not gallery.
	wheelNeg := int16(-60)
	lp := uintptr(uint16(60)) | uintptr(uint16(40))<<16
	h.handle(wmMouseWheel, uintptr(uint16(wheelNeg))<<16, lp)
	if h.scroll["page:notes"] <= 0 {
		t.Fatalf("unmodified wheel over gallery should scroll page vertically, got %v", h.scroll["page:notes"])
	}
	if h.scroll["gal:scroll"] != 0 {
		t.Fatalf("unmodified wheel unexpectedly scrolled gallery horizontally: %v", h.scroll["gal:scroll"])
	}

	// Shift + wheel over gallery strip scrolls gallery horizontally without moving vertical page.
	prevPage := h.scroll["page:notes"]
	h.handle(wmMouseWheel, uintptr(uint16(wheelNeg))<<16|mkShift, lp)
	if h.scroll["gal:scroll"] <= 0 {
		t.Fatalf("Shift+wheel over gallery should scroll horizontally, got %v", h.scroll["gal:scroll"])
	}
	if h.scroll["page:notes"] != prevPage {
		t.Fatalf("Shift+wheel changed vertical page scroll from %v to %v", prevPage, h.scroll["page:notes"])
	}

	// Re-layout syncs st.ScrollX from host scroll.
	c2 := NewCtx(1, fakeMetrics{}, time.Now(), "", "", h.scroll)
	ImageGallery{ID: "gal", Items: items, State: st, Peek: true}.Layout(c2, 0, 20, 320)
	if st.ScrollX != h.scroll["gal:scroll"] {
		t.Fatalf("gallery State.ScrollX = %v, want synced %v", st.ScrollX, h.scroll["gal:scroll"])
	}
}

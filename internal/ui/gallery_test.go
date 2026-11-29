package ui

import (
	"image"
	"image/color"
	"testing"
)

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

	cPeek := ctx("", nil)
	hPeek := (ImageGallery{ID: "gal", Items: items, State: &GalleryState{}, Peek: true}).Layout(cPeek, 0, 200, 600)
	if hPeek <= 60 {
		t.Fatalf("peek height = %v", hPeek)
	}
	hit, ok := cPeek.HitByID("gal:strip")
	if !ok {
		t.Fatal("missing strip hit in peek mode")
	}
	if hit.R.L != galleryPeekInset || hit.R.R != 600-galleryPeekInset {
		t.Fatalf("peek rect horizontal bounds = [%v, %v], want [%d, %d]", hit.R.L, hit.R.R, galleryPeekInset, 600-galleryPeekInset)
	}

	cDock := ctx("", nil)
	(ImageGallery{ID: "gal", Items: items, State: &GalleryState{}, Peek: false}).Layout(cDock, 0, 200, 600)
	hitDock, ok := cDock.HitByID("gal:strip")
	if !ok || hitDock.R.L != 0 || hitDock.R.R != 600 {
		t.Fatalf("docked rect = %+v ok=%v", hitDock.R, ok)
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

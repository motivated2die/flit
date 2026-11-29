package ui

import (
	"image/color"
	"strings"
	"testing"
	"time"
)

func TestLightboxLayoutNavigationMorphAndBitmapCacheMismatch(t *testing.T) {
	pix := testGalleryPixels(800, 450, color.NRGBA{R: 60, G: 130, B: 220, A: 255})
	img := LightboxImage{Key: "full:img-002", W: 800, H: 450, Pixels: func() []byte { return pix }, Caption: "2 / 3 · 04:10"}

	c := ctx("", nil)
	anims := &ButtonAnims{}
	c.Buttons = anims
	var stepped, deleted, closed int
	layoutLightbox(c, 1280, 720, img, 1, 3, false,
		func(d int) { stepped += d },
		func() { deleted++ },
		func() { closed++ },
	)

	for _, id := range []string{"lb:backdrop", "lb:image", "lb:prev", "lb:next", "lb:close", "lb:delete"} {
		if _, ok := c.HitByID(id); !ok {
			t.Fatalf("missing hitbox %q", id)
		}
	}

	hPrev, _ := c.HitByID("lb:prev")
	hNext, _ := c.HitByID("lb:next")
	hClose, _ := c.HitByID("lb:close")
	hDel, _ := c.HitByID("lb:delete")
	hImg, _ := c.HitByID("lb:image")

	hPrev.OnClick()
	hNext.OnClick()
	hImg.OnClick() // absorbed: must not increment closed
	if stepped != 0 || closed != 0 {
		t.Fatalf("stepped=%d closed=%d", stepped, closed)
	}
	hClose.OnClick()
	hDel.OnClick()
	if closed != 1 || deleted != 1 {
		t.Fatalf("closed=%d deleted=%d", closed, deleted)
	}

	gotRatio := hImg.R.W() / hImg.R.H()
	wantRatio := float32(800) / float32(450)
	if gotRatio < wantRatio-0.02 || gotRatio > wantRatio+0.02 {
		t.Fatalf("lightbox image aspect ratio = %v, want %v", gotRatio, wantRatio)
	}

	// Morphing delete button -> "Click again" triggers width spring & icon slide animation.
	cMorph := NewCtx(1, fakeMetrics{}, time.Now().Add(20*time.Millisecond), "", "", nil)
	cMorph.Buttons = anims
	layoutLightbox(cMorph, 1280, 720, img, 0, 1, true, nil, func() {}, func() {})
	if _, ok := cMorph.HitByID("lb:prev"); ok {
		t.Fatal("prev chevron should not exist for single image")
	}
	if _, ok := cMorph.HitByID("lb:next"); ok {
		t.Fatal("next chevron should not exist for single image")
	}
	if !cMorph.AnimatingFast {
		t.Fatal("expected ButtonAnims morph animation on delete confirm state change")
	}
	cSettled := NewCtx(1, fakeMetrics{}, cMorph.Now.Add(200*time.Millisecond), "", "", nil)
	cSettled.Buttons = anims
	layoutLightbox(cSettled, 1280, 720, img, 0, 1, true, nil, func() {}, func() {})
	rec := &recorder{}
	cSettled.Paint(rec)
	joined := strings.Join(rec.texts, "|")
	if !strings.Contains(joined, "Click again") || !strings.Contains(joined, "2 / 3 · 04:10") {
		t.Fatalf("rendered texts = %q", joined)
	}

	// Direct2D bitmap cache dimension-mismatch regression test:
	// render a small 8x8 red bitmap under shared key, then render a larger 32x32 green
	// bitmap under the exact SAME key; bottom-right corner must be green (not smeared red).
	surf, err := NewSurface(64, 64)
	if err != nil {
		t.Fatalf("NewSurface: %v", err)
	}
	defer surf.Free()

	drawOne := func(w, h int, col color.NRGBA) {
		p, err := BeginWith(surf, ColorF{0, 0, 0, 1})
		if err != nil {
			t.Fatalf("BeginWith: %v", err)
		}
		px := testGalleryPixels(w, h, col)
		p.ScaledBitmap("test:reuse:same-key", RectF{0, 0, 64, 64}, w, h, 1, func() []byte { return px })
		if err := p.End(); err != nil {
			t.Fatalf("End: %v", err)
		}
	}

	drawOne(8, 8, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	drawOne(32, 32, color.NRGBA{R: 0, G: 255, B: 0, A: 255})
	rgba := SurfaceImage(surf)
	botRight := rgba.RGBAAt(50, 50)
	if botRight.G < 220 || botRight.R > 30 {
		t.Fatalf("bitmap cache reused stale smaller bitmap! bottom-right pixel = %+v, want pure green", botRight)
	}
}

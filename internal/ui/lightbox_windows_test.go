package ui

import (
	"image/color"
	"strings"
	"testing"
)

func TestLightboxLayoutNavigationAndDeleteConfirm(t *testing.T) {
	pix := testGalleryPixels(800, 450, color.NRGBA{R: 60, G: 130, B: 220, A: 255})
	img := LightboxImage{Key: "full:img-002", W: 800, H: 450, Pixels: func() []byte { return pix }, Caption: "2 / 3 · 04:10"}

	c := ctx("", nil)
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

	// Navigating step -1 / +1 and closing.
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

	// Image preserves 16:9 aspect ratio centered inside screen.
	gotRatio := hImg.R.W() / hImg.R.H()
	wantRatio := float32(800) / float32(450)
	if gotRatio < wantRatio-0.02 || gotRatio > wantRatio+0.02 {
		t.Fatalf("lightbox image aspect ratio = %v, want %v", gotRatio, wantRatio)
	}

	// Single image hides prev/next chevrons.
	cSingle := ctx("", nil)
	layoutLightbox(cSingle, 1280, 720, img, 0, 1, true, nil, func() {}, func() {})
	if _, ok := cSingle.HitByID("lb:prev"); ok {
		t.Fatal("prev chevron should not exist for single image")
	}
	if _, ok := cSingle.HitByID("lb:next"); ok {
		t.Fatal("next chevron should not exist for single image")
	}

	// Confirm state renders "Delete?" text.
	rec := &recorder{}
	cSingle.Paint(rec)
	joined := strings.Join(rec.texts, "|")
	if !strings.Contains(joined, "Delete?") || !strings.Contains(joined, "2 / 3 · 04:10") {
		t.Fatalf("rendered texts = %q", joined)
	}
}

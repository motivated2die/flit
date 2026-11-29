package app

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

func makeAppTestImage(w, h int, c color.NRGBA) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			im.SetNRGBA(x, y, c)
		}
	}
	return im
}

func TestNotesGalleryRenderLightboxStepAndDelete(t *testing.T) {
	a := testApp(t)
	s := a.sessions[0]

	// Add two images: first while recording (with timestamp), second after recording (no meeting timestamp).
	a.rec = &recording{sess: s, started: time.Now().Add(-3*time.Minute - 12*time.Second)}
	t1, ok1 := a.currentMeetingTime(s)
	if !ok1 || t1 < 3*time.Minute {
		t.Fatalf("currentMeetingTime while recording = %v %v", t1, ok1)
	}
	m1, err := s.AddImage(makeAppTestImage(640, 360, color.NRGBA{R: 220, G: 40, B: 40, A: 255}), t1, true)
	if err != nil {
		t.Fatal(err)
	}
	a.rec = nil
	t2, ok2 := a.currentMeetingTime(s)
	if ok2 {
		t.Fatalf("currentMeetingTime after recording = %v %v", t2, ok2)
	}
	m2, err := s.AddImage(makeAppTestImage(480, 360, color.NRGBA{R: 40, G: 180, B: 80, A: 255}), 0, false)
	if err != nil {
		t.Fatal(err)
	}

	// Populate thumbnail cache synchronously as tray.Post would.
	gc := a.galleryFor(s)
	for _, m := range []session.NoteImage{m1, m2} {
		th, err := s.ReadImageThumb(m)
		if err != nil {
			t.Fatal(err)
		}
		pix, w, h := ui.ImageToBGRA(th)
		gc.thumbs[m.ID] = &cachedThumb{w: w, h: h, pix: pix}
	}

	// Integrated session page shows peeking gallery and renders cleanly in both themes.
	a.page = pageSession + s.Meta.ID
	cSess, err := ui.LayoutFrame(a.frame(), 960, 1200, 1, "")
	if err != nil {
		t.Fatalf("LayoutFrame session: %v", err)
	}
	if _, ok := cSess.HitByID("gallery:" + s.Meta.ID + ":strip"); !ok {
		t.Fatal("missing peeking gallery strip hitbox on session page")
	}
	defer ui.SetTheme(false)
	for _, light := range []bool{false, true} {
		ui.SetTheme(light)
		if _, err := ui.RenderFrame(a.frame(), 960, 720, 1, "", nil); err != nil {
			t.Fatalf("RenderFrame(light=%v): %v", light, err)
		}
	}
	ui.SetTheme(false)

	// Floating pinned notes keep pinnedNotesNode() as ui.NotesEditor and expose pinnedNotesFooter().
	a.pinnedNotes = s.Meta.ID
	if _, ok := a.pinnedNotesNode().(ui.NotesEditor); !ok {
		t.Fatalf("pinnedNotesNode = %T, want ui.NotesEditor", a.pinnedNotesNode())
	}
	footer := a.pinnedNotesFooter()
	gal, ok := footer.(ui.ImageGallery)
	if !ok || gal.Peek || len(gal.Items) != 2 {
		t.Fatalf("pinnedNotesFooter = %#v", footer)
	}
	a.pinnedNotes = ""

	// Lightbox opens at index 0, steps to index 1, deletes image, and closes when empty.
	a.openLightbox(s.Meta.ID, 0, 0)
	lbImg, idx, total, ok := a.lightboxView()
	if !ok || idx != 0 || total != 2 || !strings.Contains(lbImg.Caption, "1 / 2") {
		t.Fatalf("initial lightboxView: idx=%d total=%d ok=%v cap=%q", idx, total, ok, lbImg.Caption)
	}

	a.stepLightbox(+1)
	lbImg, idx, total, ok = a.lightboxView()
	if !ok || idx != 1 || total != 2 || !strings.Contains(lbImg.Caption, "2 / 2") {
		t.Fatalf("after step +1: idx=%d total=%d cap=%q", idx, total, lbImg.Caption)
	}

	a.stepLightbox(+1) // clamped at end
	if a.lbIndex != 1 {
		t.Fatalf("clamped lbIndex = %d", a.lbIndex)
	}

	a.deleteLightboxCurrent()
	if remaining, err := s.Images(); err != nil || len(remaining) != 1 || remaining[0].ID != m1.ID {
		t.Fatalf("after first delete: %+v err=%v", remaining, err)
	}
	a.deleteLightboxCurrent()
	if remaining, err := s.Images(); err != nil || len(remaining) != 0 {
		t.Fatalf("after second delete: %+v err=%v", remaining, err)
	}
	if a.lbSessID != "" {
		t.Fatalf("expected lightbox closed after last image deleted, lbSessID=%q", a.lbSessID)
	}

	// Dropping notes clears gallery cache too.
	a.dropNotes(s.Meta.ID)
	if _, exists := a.galleries[s.Meta.ID]; exists {
		t.Fatal("gallery cache leaked after dropNotes")
	}
}

func TestDecodeSupportedImageFilePNG(t *testing.T) {
	p := filepath.Join(t.TempDir(), "shot.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	_ = png.Encode(f, makeAppTestImage(32, 24, color.NRGBA{R: 12, G: 34, B: 56, A: 255}))
	_ = f.Close()

	im, err := decodeSupportedImageFile(p)
	if err != nil || im.Bounds().Dx() != 32 || im.Bounds().Dy() != 24 {
		t.Fatalf("decodeSupportedImageFile = %v err=%v", im, err)
	}
}

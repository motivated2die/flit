package app

import (
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/notes"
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

	// Integrated session page shows peeking gallery via PeekStack and renders cleanly in both themes.
	a.page = pageSession + s.Meta.ID
	cSess, err := ui.LayoutFrame(a.frame(), 960, 1200, 1, "")
	if err != nil {
		t.Fatalf("LayoutFrame session: %v", err)
	}
	if _, ok := cSess.HitByID("gallery:" + s.Meta.ID + ":strip"); !ok {
		t.Fatal("missing peeking gallery strip hitbox on session page")
	}
	tileID1 := "gallery:" + s.Meta.ID + ":tile:" + m1.ID
	if _, ok := cSess.HitByID(tileID1); !ok {
		t.Fatalf("missing per-tile hitbox %q", tileID1)
	}

	// Quick delete via thumbnail hover + 2-click confirm -> "Click again" -> delete.
	galNode := a.notesGalleryNode(s, true).(ui.ImageGallery)
	if len(galNode.Items) != 2 || galNode.ConfirmID != "" {
		t.Fatalf("initial gallery node = %+v", galNode)
	}
	galNode.OnDelete(1, false) // first click on m2: arms confirm
	galArmed := a.notesGalleryNode(s, true).(ui.ImageGallery)
	if galArmed.ConfirmID != m2.ID {
		t.Fatalf("expected ConfirmID=%q after first click, got %q", m2.ID, galArmed.ConfirmID)
	}
	galArmed.OnDelete(1, false) // second click confirms
	if rem, err := s.Images(); err != nil || len(rem) != 1 || rem[0].ID != m1.ID {
		t.Fatalf("after 2-click quick delete: %+v err=%v", rem, err)
	}

	// Shift+click deletes immediately in one click.
	m2b, err := s.AddImage(makeAppTestImage(700, 500, color.NRGBA{R: 120, G: 60, B: 200, A: 255}), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	gc.images = append(gc.images, m2b)
	galNode2 := a.notesGalleryNode(s, true).(ui.ImageGallery)
	galNode2.OnDelete(1, true)
	if rem, err := s.Images(); err != nil || len(rem) != 1 || rem[0].ID != m1.ID {
		t.Fatalf("after Shift+click delete: %+v err=%v", rem, err)
	}

	// Deleting last image and adding a new one with different dimensions yields a distinct key.
	oldKey := galNode.Items[0].Key
	a.deleteGalleryImage(s.Meta.ID, m1.ID)
	m3, err := s.AddImage(makeAppTestImage(1024, 768, color.NRGBA{R: 90, G: 190, B: 240, A: 255}), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	gc.images = append(gc.images, m3)
	if th, err := s.ReadImageThumb(m3); err == nil {
		pix, w, h := ui.ImageToBGRA(th)
		gc.thumbs[m3.ID] = &cachedThumb{w: w, h: h, pix: pix}
	}
	newNode := a.notesGalleryNode(s, true).(ui.ImageGallery)
	if newNode.Items[0].Key == oldKey {
		t.Fatalf("bitmap cache key collided across deleted+repasted image: %q", oldKey)
	}

	// Re-add m2 for lightbox stepping/delete coverage.
	m2, err = s.AddImage(makeAppTestImage(480, 360, color.NRGBA{R: 40, G: 180, B: 80, A: 255}), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	gc.images = append(gc.images, m2)
	if th, err := s.ReadImageThumb(m2); err == nil {
		pix, w, h := ui.ImageToBGRA(th)
		gc.thumbs[m2.ID] = &cachedThumb{w: w, h: h, pix: pix}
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
	if remaining, err := s.Images(); err != nil || len(remaining) != 1 || remaining[0].ID != m3.ID {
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

func TestNotesCopyPopoverAndPortableImageFormats(t *testing.T) {
	a := testApp(t)
	s := a.sessions[0]
	_ = s.SaveNotes(notes.Parse("## Follow-ups\n- Send deck\n"))
	m1, err := s.AddImage(makeAppTestImage(160, 120, color.NRGBA{R: 200, G: 80, B: 40, A: 255}), 95*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	jpg, err := s.ReadImageFullJPEG(m1)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(jpg)

	// Verify buildNotesWithImages for both rich HTML and inline Markdown modes.
	doc := notes.Parse("## Follow-ups\n- Send deck\n")
	plainRich, htmlRich := buildNotesWithImages(doc, []portableNoteImage{{Meta: m1, JPEG: jpg}}, false)
	if !strings.Contains(plainRich, "Send deck") || strings.Contains(plainRich, "data:image/jpeg") {
		t.Fatalf("rich plain text unexpected: %q", plainRich)
	}
	if !strings.Contains(htmlRich, "<h2>Follow-ups</h2>") ||
		!strings.Contains(htmlRich, "data:image/jpeg;base64,"+b64) ||
		!strings.Contains(htmlRich, "1:35") {
		t.Fatalf("htmlRich missing expected markup/data URI/timestamp: %q", htmlRich[:min(240, len(htmlRich))])
	}
	mdInline, htmlInline := buildNotesWithImages(doc, []portableNoteImage{{Meta: m1, JPEG: jpg}}, true)
	if !strings.Contains(mdInline, "## Follow-ups") || !strings.Contains(mdInline, "![Note image 1 (1:35)](data:image/jpeg;base64,"+b64+")") {
		t.Fatalf("mdInline missing markdown/image: %q", mdInline[:min(240, len(mdInline))])
	}
	if htmlInline != htmlRich {
		t.Fatal("expected HTML fragment to match across rich and markdown modes")
	}

	// Verify Notes caption dropdown opens with all copy options and closes cleanly via closePopover.
	m, err := ui.D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	_ = a.notesFor(s)
	_ = a.galleryFor(s)

	secClosed := a.notesSection(s, true)
	cClosed := ui.NewCtx(1, m, time.Now(), "", "", nil)
	ui.Root(cClosed, ui.VStack{Items: secClosed}, 720, 600)
	btnID := "notes:copy:" + s.Meta.ID
	copyBtn, ok := cClosed.HitByID(btnID)
	if !ok {
		t.Fatalf("missing notes copy dropdown button %q", btnID)
	}
	copyBtn.OnClick()
	if !a.notesCopyMenuOpen {
		t.Fatal("clicking notes copy button should open notesCopyMenuOpen")
	}

	cOpen := ui.NewCtx(1, m, time.Now(), "", "", nil)
	ui.Root(cOpen, ui.VStack{Items: a.notesSection(s, true)}, 720, 600)
	for _, opt := range []string{"md", "text", "rich-images", "md-images", "image"} {
		if _, ok := cOpen.HitByID(btnID + ":" + opt); !ok {
			t.Fatalf("missing notes copy menu option %q", btnID+":"+opt)
		}
	}
	a.closePopover()
	if a.notesCopyMenuOpen {
		t.Fatal("closePopover should close notesCopyMenuOpen")
	}
}

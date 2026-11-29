package session

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

func makeTestRGBA(w, h int, c color.NRGBA) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			p := c
			// Vary corners slightly so crop/aspect tests have distinct pixels.
			if x > w/2 && y > h/2 {
				p.G = 220
			}
			im.SetNRGBA(x, y, p)
		}
	}
	return im
}

func TestEncodeDecodeNoteImageAndScaling(t *testing.T) {
	// Normal screenshot with transparency gets composited onto white and downscaled for thumb.
	src := makeTestRGBA(800, 400, color.NRGBA{R: 30, G: 90, B: 200, A: 128})
	payload, fw, fh, tw, th, err := EncodeNoteImage(src)
	if err != nil {
		t.Fatalf("EncodeNoteImage: %v", err)
	}
	if fw != 800 || fh != 400 {
		t.Fatalf("full dims = %dx%d, want 800x400", fw, fh)
	}
	if tw != 360 || th != 180 {
		t.Fatalf("thumb dims = %dx%d, want 360x180", tw, th)
	}

	thumb, err := DecodeNoteImageThumb(payload)
	if err != nil {
		t.Fatalf("DecodeNoteImageThumb: %v", err)
	}
	if thumb.Bounds().Dx() != tw || thumb.Bounds().Dy() != th {
		t.Fatalf("decoded thumb bounds = %v", thumb.Bounds())
	}
	// Composited half-transparent blue on white should look bright, not dark-fringed.
	r, _, b, _ := thumb.At(10, 10).RGBA()
	if r>>8 < 100 || b>>8 < 200 {
		t.Fatalf("alpha compositing onto white unexpected: r=%d b=%d", r>>8, b>>8)
	}

	full, err := DecodeNoteImageFull(payload)
	if err != nil {
		t.Fatalf("DecodeNoteImageFull: %v", err)
	}
	if full.Bounds().Dx() != fw || full.Bounds().Dy() != fh {
		t.Fatalf("decoded full bounds = %v", full.Bounds())
	}

	// Oversized 4K screenshot clamps longest dimension to 2560 px.
	big := makeTestRGBA(3840, 2160, color.NRGBA{R: 20, G: 40, B: 60, A: 255})
	bigPayload, bfw, bfh, btw, bth, err := EncodeNoteImage(big)
	if err != nil {
		t.Fatalf("EncodeNoteImage 4K: %v", err)
	}
	if bfw != 2560 || bfh != 1440 {
		t.Fatalf("4K clamped dims = %dx%d, want 2560x1440", bfw, bfh)
	}
	if btw != 320 || bth != 180 {
		t.Fatalf("4K thumb dims = %dx%d, want 320x180", btw, bth)
	}
	if _, err := DecodeNoteImageThumb(bigPayload); err != nil {
		t.Fatal(err)
	}

	// Ultrawide screenshot respects thumbMaxW cap.
	wide := makeTestRGBA(1600, 200, color.NRGBA{R: 200, G: 50, B: 50, A: 255})
	_, _, _, wtw, wth, err := EncodeNoteImage(wide)
	if err != nil {
		t.Fatalf("EncodeNoteImage wide: %v", err)
	}
	if wtw > thumbMaxW || wth > thumbMaxH || wth < 1 {
		t.Fatalf("wide thumb = %dx%d exceeded caps", wtw, wth)
	}

	// Corrupt/truncated headers fail cleanly.
	if _, err := DecodeNoteImageThumb([]byte("NOT_FLIM")); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("bad magic err = %v", err)
	}
	if _, err := DecodeNoteImageFull(payload[:len(payload)-5]); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("truncated err = %v", err)
	}
}

func TestSessionImagesCRUDSequentialNamingAndEncryption(t *testing.T) {
	dir := t.TempDir()
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	code := p.Code()
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	unreg := vault.RegisterDir(dir, v)
	defer func() {
		unreg()
		v.Close()
	}()

	s, err := Create(dir, Meta{Title: "Design Sync", Language: "en", State: Ready})
	if err != nil {
		t.Fatal(err)
	}

	// Initially empty.
	list, err := s.Images()
	if err != nil || len(list) != 0 {
		t.Fatalf("initial Images = %v err=%v", list, err)
	}

	img1, err := s.AddImage(makeTestRGBA(320, 240, color.NRGBA{R: 210, G: 30, B: 30, A: 255}), 2*time.Minute+5*time.Second, true)
	if err != nil {
		t.Fatalf("AddImage 1: %v", err)
	}
	if img1.ID != "img-001" || img1.File != "img-001.flimg" || !img1.HasTime || img1.MeetingAt != 125*time.Second {
		t.Fatalf("img1 = %+v", img1)
	}

	img2, err := s.AddImage(makeTestRGBA(400, 300, color.NRGBA{R: 30, G: 210, B: 30, A: 255}), 5*time.Minute, false)
	if err != nil {
		t.Fatalf("AddImage 2: %v", err)
	}
	if img2.ID != "img-002" || img2.File != "img-002.flimg" || img2.HasTime || img2.MeetingAt != 0 {
		t.Fatalf("img2 = %+v", img2)
	}

	// Verify encryption at rest on disk: no FLIM or JPEG signatures visible in raw bytes.
	for _, fn := range []string{ImagesFile, img1.File, img2.File} {
		raw, err := os.ReadFile(s.Path(fn))
		if err != nil {
			t.Fatal(err)
		}
		if !vault.IsEncryptedHeader(raw) {
			t.Fatalf("%s is not encrypted", fn)
		}
		if bytes.Contains(raw, []byte("FLIM")) || bytes.Contains(raw, []byte{0xff, 0xd8, 0xff}) || bytes.Contains(raw, []byte("img-001")) {
			t.Fatalf("%s leaked plaintext headers/metadata", fn)
		}
	}

	// Delete first image and add a third: universal name never collides with img-002.
	if err := s.DeleteImage(img1.ID); err != nil {
		t.Fatalf("DeleteImage: %v", err)
	}
	if s.Has(img1.File) {
		t.Fatal("img-001.flimg still on disk after DeleteImage")
	}
	img3, err := s.AddImage(makeTestRGBA(200, 150, color.NRGBA{R: 30, G: 30, B: 210, A: 255}), 7*time.Minute, true)
	if err != nil {
		t.Fatalf("AddImage 3: %v", err)
	}
	if img3.ID != "img-003" || img3.File != "img-003.flimg" {
		t.Fatalf("expected img-003 after deleting img-001, got %+v", img3)
	}

	got, err := s.Images()
	if err != nil || len(got) != 2 || got[0].ID != "img-002" || got[1].ID != "img-003" {
		t.Fatalf("Images() = %+v err=%v", got, err)
	}
	if _, err := s.ReadImageThumb(got[1]); err != nil {
		t.Fatalf("ReadImageThumb: %v", err)
	}
	if full, err := s.ReadImageFull(got[1]); err != nil || full.Bounds().Dx() != 200 {
		t.Fatalf("ReadImageFull = %v err=%v", full, err)
	}
	jpgBytes, err := s.ReadImageFullJPEG(got[1])
	if err != nil || len(jpgBytes) < 4 || jpgBytes[0] != 0xff || jpgBytes[1] != 0xd8 {
		t.Fatalf("ReadImageFullJPEG len=%d err=%v", len(jpgBytes), err)
	}
	if dec, err := jpeg.Decode(bytes.NewReader(jpgBytes)); err != nil || dec.Bounds().Dx() != 200 {
		t.Fatalf("jpeg.Decode(ReadImageFullJPEG) = %v err=%v", dec, err)
	}

	// ExportArchive -> ImportArchive round-trip preserves encrypted images cleanly.
	zipPath := filepath.Join(t.TempDir(), "backup.zip")
	if err := vault.ExportArchive(dir, zipPath, "0.4.0-test", v); err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	var zipNames []string
	for _, f := range zr.File {
		zipNames = append(zipNames, f.Name)
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		if bytes.Contains(b, []byte("FLIM")) {
			zr.Close()
			t.Fatalf("zip entry %s leaked FLIM", f.Name)
		}
	}
	zr.Close()

	dirB := t.TempDir()
	vB, err := vault.ImportArchive(zipPath, code, dirB)
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	unregB := vault.RegisterDir(dirB, vB)
	defer func() {
		unregB()
		vB.Close()
	}()
	sB, err := Load(filepath.Join(Root(dirB), s.Meta.ID))
	if err != nil {
		t.Fatal(err)
	}
	restored, err := sB.Images()
	if err != nil || len(restored) != 2 || restored[1].ID != "img-003" {
		t.Fatalf("restored Images = %+v err=%v", restored, err)
	}
	if im, err := sB.ReadImageFull(restored[1]); err != nil || im.Bounds().Dx() != 200 {
		t.Fatalf("restored ReadImageFull = %v err=%v", im, err)
	}

	// Deleting all remaining images removes images.json.
	_ = s.DeleteImage("img-002")
	_ = s.DeleteImage("img-003")
	if s.Has(ImagesFile) {
		t.Fatal("images.json remained after deleting all images")
	}
}

func TestMigrateDirEncryptsPlaintextNoteImages(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir, Meta{Title: "Legacy Call", Language: "en", State: Ready})
	if err != nil {
		t.Fatal(err)
	}
	// Write plaintext image + images.json without a vault registered.
	meta, err := s.AddImage(makeTestRGBA(120, 90, color.NRGBA{R: 10, G: 20, B: 30, A: 255}), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if vault.IsEncryptedFile(s.Path(ImagesFile)) || vault.IsEncryptedFile(s.Path(meta.File)) {
		t.Fatal("expected plaintext before migration")
	}

	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	unreg := vault.RegisterDir(dir, v)
	defer func() {
		unreg()
		v.Close()
	}()

	n, err := vault.MigrateDir(dir, v, nil)
	if err != nil || n < 3 {
		t.Fatalf("MigrateDir n=%d err=%v", n, err)
	}
	if !vault.IsEncryptedFile(s.Path(ImagesFile)) || !vault.IsEncryptedFile(s.Path(meta.File)) {
		t.Fatal("images.json or .flimg was not encrypted by MigrateDir")
	}
	if _, err := s.ReadImageThumb(meta); err != nil {
		t.Fatalf("ReadImageThumb after MigrateDir: %v", err)
	}
}

func TestDecodeImageBytesAndExtensions(t *testing.T) {
	for _, p := range []string{"shot.PNG", "photo.jpeg", "a.jpg", "b.gif", "c.bmp"} {
		if !IsSupportedImageFile(p) {
			t.Errorf("IsSupportedImageFile(%q) = false", p)
		}
	}
	for _, p := range []string{"notes.md", "clip.mp4", "doc.pdf"} {
		if IsSupportedImageFile(p) {
			t.Errorf("IsSupportedImageFile(%q) = true", p)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, makeTestRGBA(16, 12, color.NRGBA{R: 5, G: 6, B: 7, A: 255})); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "test.png")
	_ = os.WriteFile(tmp, buf.Bytes(), 0o600)
	im, err := DecodeImageFile(tmp)
	if err != nil || im.Bounds().Dx() != 16 {
		t.Fatalf("DecodeImageFile = %v err=%v", im, err)
	}
	_ = json.Marshal
}

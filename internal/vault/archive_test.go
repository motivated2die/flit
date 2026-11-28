package vault

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExportInspectAndImportArchiveRoundTrip(t *testing.T) {
	srcDir := t.TempDir()
	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	code := p.Code()
	v, err := p.Commit(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	unregSrc := RegisterDir(srcDir, v)

	// Populate config with sensitive and non-sensitive fields, secrets, people, calendar, and session data.
	_ = os.WriteFile(filepath.Join(srcDir, "config.json"), []byte(`{
  "language": "en",
  "lightTheme": true,
  "calendarUrl": "https://secret.example.com/private.ics",
  "firstName": "Alice",
  "lastName": "Example"
}`), 0o600)
	_ = WriteFileAtomic(filepath.Join(srcDir, "secrets.json"), []byte(`{"calendarUrl":"https://secret.example.com/private.ics","firstName":"Alice"}`))
	_ = WriteFileAtomic(filepath.Join(srcDir, "people.json"), []byte(`{"people":[{"name":"Bob Secret"}]}`))
	_ = WriteFileAtomic(filepath.Join(srcDir, "calendar.json"), []byte(`{"name":"Board Sync"}`))

	sessDir := filepath.Join(srcDir, "sessions", "2026-11-28_1400_teams")
	_ = os.MkdirAll(sessDir, 0o755)
	_ = WriteFileAtomic(filepath.Join(sessDir, "meta.json"), []byte(`{"id":"2026-11-28_1400_teams","title":"Confidential Roadmap"}`))
	_ = WriteFileAtomic(filepath.Join(sessDir, "transcript.txt"), []byte("Secret discussion about Project Apollo"))
	_ = WriteFileAtomic(filepath.Join(sessDir, "notes.md"), []byte("Private action item for Alice"))
	_ = WriteFileAtomic(filepath.Join(sessDir, "summary.md"), []byte("Summary of Project Apollo"))

	audioPlain := bytes.Repeat([]byte("AUDIODATA"), 9000)
	cw, err := CreateChunkedFile(filepath.Join(sessDir, "me.m4a"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = cw.Write(audioPlain)
	_ = cw.Close()

	// Also ensure .aac and .tmp files are excluded from export.
	_ = os.WriteFile(filepath.Join(sessDir, "me.m4a.aac"), []byte("scratch"), 0o600)
	_ = os.WriteFile(filepath.Join(sessDir, "meta.json.tmp"), []byte("tmp"), 0o600)

	zipPath := filepath.Join(t.TempDir(), "flit-backup.zip")
	if err := ExportArchive(srcDir, zipPath, "0.4.0-test", v); err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	unregSrc()
	v.Close()

	// Inspect archive.
	info, err := InspectArchive(zipPath)
	if err != nil {
		t.Fatalf("InspectArchive: %v", err)
	}
	if info.Manifest.Sessions != 1 || info.Manifest.AppVersion != "0.4.0-test" {
		t.Fatalf("unexpected manifest: %+v", info.Manifest)
	}

	// Verify raw zip entries never contain DPAPI blob or plaintext user secrets.
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		raw, _ := io.ReadAll(rc)
		rc.Close()
		s := string(raw)
		if f.Name == VaultFile && strings.Contains(s, `"dpapi"`) {
			zr.Close()
			t.Fatal("exported vault.json must not contain DPAPI blob")
		}
		for _, forbidden := range []string{"private.ics", "Alice", "Bob Secret", "Confidential Roadmap", "Project Apollo", "AUDIODATA"} {
			if strings.Contains(s, forbidden) {
				zr.Close()
				t.Fatalf("zip entry %s leaked plaintext %q", f.Name, forbidden)
			}
		}
		if strings.HasSuffix(f.Name, ".aac") || strings.HasSuffix(f.Name, ".tmp") {
			zr.Close()
			t.Fatalf("zip unexpectedly included %s", f.Name)
		}
	}
	zr.Close()

	// Import into a brand-new directory.
	dstDir := t.TempDir()

	// Wrong code must fail and leave dstDir empty.
	wrongCode, _, _ := GenerateRecoveryCode()
	if _, err := ImportArchive(zipPath, wrongCode, dstDir); !errors.Is(err, ErrWrongRecoveryKey) {
		t.Fatalf("wrong code import: got %v, want ErrWrongRecoveryKey", err)
	}
	if entries, _ := os.ReadDir(dstDir); len(entries) != 0 {
		t.Fatalf("dstDir modified on failed import: %v", entries)
	}

	// Correct code (lowercase with spaces) succeeds.
	vDst, err := ImportArchive(zipPath, strings.ToLower(strings.ReplaceAll(code, "-", " ")), dstDir)
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	vDst.Close()

	// Verify cold restart on dstDir opens automatically via newly sealed DPAPI slot.
	vOpen, err := Open(dstDir)
	if err != nil {
		t.Fatalf("Open after import: %v", err)
	}
	defer vOpen.Close()
	unregDst := RegisterDir(dstDir, vOpen)
	defer unregDst()

	if b, err := ReadFile(filepath.Join(dstDir, "sessions", "2026-11-28_1400_teams", "transcript.txt")); err != nil || string(b) != "Secret discussion about Project Apollo" {
		t.Fatalf("imported transcript: %q err=%v", b, err)
	}
	if b, err := ReadFile(filepath.Join(dstDir, "secrets.json")); err != nil || !strings.Contains(string(b), "private.ics") {
		t.Fatalf("imported secrets: %q err=%v", b, err)
	}
	ar, err := OpenAudioReader(filepath.Join(dstDir, "sessions", "2026-11-28_1400_teams", "me.m4a"))
	if err != nil {
		t.Fatal(err)
	}
	gotAudio, err := CopyAllReaderAt(ar)
	ar.Close()
	if err != nil || !bytes.Equal(gotAudio, audioPlain) {
		t.Fatalf("imported audio mismatch: err=%v len=%d", err, len(gotAudio))
	}
}

func TestImportArchiveRejectsZipSlip(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	_ = writeZipBytes(zw, "../evil.txt", []byte("pwn"), zip.Deflate)
	_ = writeZipBytes(zw, ArchiveManifestFile, []byte(`{"version":1,"created":"2026-11-28T00:00:00Z"}`), zip.Deflate)
	_ = zw.Close()
	_ = f.Close()

	code, _, _ := GenerateRecoveryCode()
	dst := t.TempDir()
	if _, err := ImportArchive(zipPath, code, dst); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("ZipSlip: got %v, want ErrInvalidArchive", err)
	}
	_ = time.Now()
}

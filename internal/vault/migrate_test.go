package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateDirIdempotentAndSkipsActive(t *testing.T) {
	dir := t.TempDir()
	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	// Create plaintext files across top-level and two sessions.
	_ = os.WriteFile(filepath.Join(dir, "people.json"), []byte(`{"people":[{"name":"Alice"}]}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "calendar.json"), []byte(`{"name":"Work"}`), 0o600)

	s1 := filepath.Join(dir, "sessions", "2026-11-28_1000_teams")
	s2 := filepath.Join(dir, "sessions", "2026-11-28_1100_zoom")
	_ = os.MkdirAll(s1, 0o755)
	_ = os.MkdirAll(s2, 0o755)

	audioBytes := bytes.Repeat([]byte{0x12, 0x34, 0x56, 0x78}, 25000)
	_ = os.WriteFile(filepath.Join(s1, "meta.json"), []byte(`{"id":"2026-11-28_1000_teams"}`), 0o600)
	_ = os.WriteFile(filepath.Join(s1, "transcript.txt"), []byte("Secret meeting words"), 0o600)
	_ = os.WriteFile(filepath.Join(s1, "me.m4a"), audioBytes, 0o600)
	_ = os.WriteFile(filepath.Join(s1, "stale.tmp"), []byte("leftover"), 0o600)

	_ = os.WriteFile(filepath.Join(s2, "meta.json"), []byte(`{"id":"2026-11-28_1100_zoom"}`), 0o600)

	skip := map[string]bool{"2026-11-28_1100_zoom": true}
	n, err := MigrateDir(dir, v, skip)
	if err != nil {
		t.Fatalf("MigrateDir: %v", err)
	}
	if n != 5 {
		t.Fatalf("migrated %d files, want 5", n)
	}

	// Verify stale tmp removed.
	if _, err := os.Stat(filepath.Join(s1, "stale.tmp")); !os.IsNotExist(err) {
		t.Fatal("stale.tmp was not cleaned up")
	}

	// Verify s2 skipped.
	if IsEncryptedFile(filepath.Join(s2, "meta.json")) {
		t.Fatal("active session s2 should have been skipped")
	}

	// Verify encrypted files decrypt back cleanly.
	if b, err := v.ReadFile(filepath.Join(s1, "transcript.txt")); err != nil || string(b) != "Secret meeting words" {
		t.Fatalf("migrated transcript: %q err=%v", b, err)
	}
	ar, err := openAudioWithVault(filepath.Join(s1, "me.m4a"), v)
	if err != nil {
		t.Fatal(err)
	}
	gotAudio, err := CopyAllReaderAt(ar)
	ar.Close()
	if err != nil || !bytes.Equal(gotAudio, audioBytes) {
		t.Fatalf("migrated audio mismatch: err=%v len=%d", err, len(gotAudio))
	}

	// Second run must be idempotent (0 files encrypted when skip still applies).
	n2, err := MigrateDir(dir, v, skip)
	if err != nil || n2 != 0 {
		t.Fatalf("second MigrateDir: n=%d err=%v", n2, err)
	}
}

package m4a

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/motivated2die/flit/internal/vault"
)

func setupTestVault(t *testing.T, dir string) (*vault.Vault, func()) {
	t.Helper()
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	unreg := vault.RegisterDir(dir, v)
	return v, func() {
		unreg()
		v.Close()
	}
}

func TestEncryptedM4AGrowingStreamSeekAndRecover(t *testing.T) {
	if !Available() {
		t.Skip("Media Foundation AAC unavailable on this system")
	}
	dir := t.TempDir()
	_, cleanup := setupTestVault(t, dir)
	defer cleanup()

	path := filepath.Join(dir, "sessions", "s1", "me.m4a")
	w, err := Create(path, Format{SampleRate: 48000, Channels: 1, Bitrate: 64000})
	if err != nil {
		t.Fatal(err)
	}

	tone := make([]float32, 48000)
	for i := range tone {
		tone[i] = float32(0.45 * math.Sin(2*math.Pi*440*float64(i)/48000))
	}
	if err := w.Write(tone); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}

	aacPath := path + ScratchSuffix
	rawAAC, err := os.ReadFile(aacPath)
	if err != nil {
		t.Fatal(err)
	}
	if !vault.IsEncryptedHeader(rawAAC) || rawAAC[5] != vault.KindStream {
		t.Fatalf("expected encrypted KindStream header on .aac, got %x", rawAAC[:min(8, len(rawAAC))])
	}

	// Open growing encrypted .aac concurrently and verify Refresh sees new frames.
	gf, err := Open(aacPath)
	if err != nil {
		t.Fatal(err)
	}
	n1 := gf.Frames()
	if n1 < 40000 {
		gf.Close()
		t.Fatalf("growing encrypted .aac frames = %d", n1)
	}
	if err := w.Write(tone); err != nil {
		gf.Close()
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		gf.Close()
		t.Fatal(err)
	}
	n2 := gf.Frames()
	if n2 <= n1+40000 {
		gf.Close()
		t.Fatalf("growing encrypted .aac did not advance: %d -> %d", n1, n2)
	}
	gf.Close()

	// Copy encrypted .aac aside and simulate crash bytes before closing w.
	crashedAAC := filepath.Join(dir, "sessions", "s1", "crashed.m4a.aac")
	crashedM4A := filepath.Join(dir, "sessions", "s1", "crashed.m4a")
	b, _ := os.ReadFile(aacPath)
	_ = os.WriteFile(crashedAAC, append(b, 0x00, 0x01, 0x02, 0x03), 0o600)

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify finalized .m4a is KindChunked encrypted (never plaintext "ftyp").
	rawM4A, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !vault.IsEncryptedHeader(rawM4A) || rawM4A[5] != vault.KindChunked {
		t.Fatalf("expected encrypted KindChunked header on .m4a, got %x", rawM4A[:min(8, len(rawM4A))])
	}

	// Verify random-access seek and audio fidelity.
	rf, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 24000)
	gotN, err := rf.ReadFrames(buf, 48000)
	rf.Close()
	if err != nil || gotN != len(buf) {
		t.Fatalf("seek ReadFrames: got=%d err=%v", gotN, err)
	}
	if a := amplitude(buf, 48000, 440); math.Abs(a-0.45) > 0.03 {
		t.Fatalf("seeked encrypted M4A amplitude %.4f, want ~0.45", a)
	}

	// Verify crash Recover on encrypted .aac produces valid encrypted .m4a.
	if err := Recover(crashedAAC, crashedM4A); err != nil {
		t.Fatalf("Recover encrypted .aac: %v", err)
	}
	if !vault.IsEncryptedFile(crashedM4A) {
		t.Fatal("recovered .m4a is not encrypted")
	}
	_, samples, err := ReadFile(crashedM4A)
	if err != nil {
		t.Fatal(err)
	}
	if a := amplitude(samples, 48000, 440); math.Abs(a-0.45) > 0.03 {
		t.Fatalf("recovered encrypted M4A amplitude %.4f, want ~0.45", a)
	}

	// Opening encrypted .m4a when directory vault is unregistered must fail closed.
	cleanup()
	if _, err := Open(path); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Open: got %v, want ErrVaultLocked", err)
	}
}

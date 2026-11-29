package wav

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/motivated2die/flit/internal/vault"
)

func TestEncryptedWAVStreamSyncCloseSeekAndLocked(t *testing.T) {
	dir := t.TempDir()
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

	path := filepath.Join(dir, "sessions", "s1", "me.wav")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	w, err := Create(path, Format{SampleRate: 16000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}

	pcm1 := make([]float32, 16000)
	for i := range pcm1 {
		pcm1[i] = float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	if err := w.Write(pcm1); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}

	// While open, disk file must be KindStream encrypted and have no plaintext RIFF header.
	rawLive, _ := os.ReadFile(path)
	if !vault.IsEncryptedHeader(rawLive) || rawLive[5] != vault.KindStream || bytes.Contains(rawLive, []byte("RIFF")) {
		t.Fatal("in-progress WAV must be KindStream encrypted with no plaintext RIFF")
	}

	// Readable via Open and ReadFile before Close.
	aLive, err := ReadFile(path)
	if err != nil || aLive.Frames() != 16000 {
		t.Fatalf("live ReadFile: frames=%d err=%v", aLive.Frames(), err)
	}

	if err := w.Write(pcm1); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Finalized WAV must be KindChunked encrypted.
	rawFinal, _ := os.ReadFile(path)
	if !vault.IsEncryptedHeader(rawFinal) || rawFinal[5] != vault.KindChunked || bytes.Contains(rawFinal, []byte("RIFF")) {
		t.Fatal("finalized WAV must be KindChunked encrypted with no plaintext RIFF")
	}

	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Frames() != 32000 {
		f.Close()
		t.Fatalf("finalized Frames=%d want 32000", f.Frames())
	}
	dst := make([]float32, 500)
	n, err := f.ReadFrames(dst, 20000)
	f.Close()
	if err != nil || n != 500 {
		t.Fatalf("seek ReadFrames: n=%d err=%v", n, err)
	}
	if math.Abs(float64(dst[100]-pcm1[4100])) > 1e-3 {
		t.Fatalf("sample mismatch: got %v want %v", dst[100], pcm1[4100])
	}

	unreg()
	if _, err := Open(path); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Open: got %v, want ErrVaultLocked", err)
	}
}

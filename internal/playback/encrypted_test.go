package playback

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/motivated2die/flit/internal/audio/m4a"
	"github.com/motivated2die/flit/internal/vault"
)

func TestOpenAndReadStereoEncryptedTracks(t *testing.T) {
	if !m4a.Available() {
		t.Skip("Media Foundation AAC unavailable on this system")
	}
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

	sessDir := filepath.Join(dir, "sessions", "s1")
	_ = os.MkdirAll(sessDir, 0o755)
	mePath := filepath.Join(sessDir, "me.m4a")
	themPath := filepath.Join(sessDir, "them.m4a")

	writeTone := func(path string, ch int, freq float64) {
		w, err := m4a.Create(path, m4a.Format{SampleRate: 48000, Channels: ch})
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]float32, 48000*ch)
		for i := range 48000 {
			s := float32(0.4 * math.Sin(2*math.Pi*freq*float64(i)/48000))
			for c := range ch {
				buf[i*ch+c] = s
			}
		}
		if err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeTone(mePath, 1, 440)
	writeTone(themPath, 2, 880)

	pl, err := Open(mePath, themPath)
	if err != nil {
		t.Fatalf("playback.Open encrypted: %v", err)
	}
	defer pl.Close()

	if pl.Tracks() != 2 || pl.Length() < 40000 {
		t.Fatalf("tracks=%d length=%d", pl.Tracks(), pl.Length())
	}

	dst := make([]float32, bufSamples)
	for i, f := range pl.tracks {
		got := readStereoAt(f, dst, 12000)
		if got == 0 {
			t.Fatalf("track %d readStereoAt returned 0", i)
		}
	}
}

package vault

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func newTestVault(t *testing.T) *Vault {
	t.Helper()
	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	return v
}

func TestWholeFileEncryptDecryptAndTamper(t *testing.T) {
	v := newTestVault(t)
	vOther := newTestVault(t)
	dir := t.TempDir()

	for _, tc := range [][]byte{
		{},
		[]byte("short"),
		bytes.Repeat([]byte("Meeting transcript line\n"), 5000),
	} {
		path := filepath.Join(dir, "test.json")
		if err := v.WriteFileAtomic(path, tc); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !IsEncryptedHeader(raw) {
			t.Fatal("missing FLIT header")
		}
		if len(tc) > 0 && bytes.Contains(raw, tc[:min(len(tc), 16)]) {
			t.Fatal("plaintext leaked into encrypted file")
		}

		got, err := v.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, tc) {
			t.Fatalf("round-trip mismatch: len %d vs %d", len(got), len(tc))
		}

		// Wrong vault must fail.
		if _, err := vOther.ReadFile(path); !errors.Is(err, ErrCorruptFile) {
			t.Fatalf("wrong key: got %v, want ErrCorruptFile", err)
		}

		// Bit-flip in header, nonce, and ciphertext/tag must all fail.
		for _, flipPos := range []int{6, 22, len(raw) - 1} {
			tampered := append([]byte(nil), raw...)
			tampered[flipPos] ^= 0x01
			if _, err := v.DecryptBytes(tampered); !errors.Is(err, ErrCorruptFile) {
				t.Fatalf("tamper at %d: got %v, want ErrCorruptFile", flipPos, err)
			}
		}
	}

	// Plaintext legacy file passes through ReadFile seamlessly.
	legacy := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacy, []byte(`{"legacy":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := v.ReadFile(legacy)
	if err != nil || string(got) != `{"legacy":true}` {
		t.Fatalf("legacy passthrough: %q err=%v", got, err)
	}
}

func TestChunkedFormatBoundariesSeekAndTamper(t *testing.T) {
	v := newTestVault(t)
	dir := t.TempDir()

	sizes := []int{
		0,
		1,
		defaultChunkSize - 1,
		defaultChunkSize,     // exact boundary: must be final chunk!
		defaultChunkSize + 1, // 2 chunks
		defaultChunkSize*3 + 12345,
	}

	for _, sz := range sizes {
		plain := make([]byte, sz)
		if _, err := rand.Read(plain); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "audio.m4a")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		cw, err := v.NewChunkedWriter(f)
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		// Write in irregular pieces to test buffering across chunk boundaries.
		for off := 0; off < len(plain); {
			step := min(7919, len(plain)-off)
			if _, err := cw.Write(plain[off : off+step]); err != nil {
				t.Fatal(err)
			}
			off += step
		}
		if err := cw.Close(); err != nil {
			t.Fatal(err)
		}

		r, err := openAudioWithVault(path, v)
		if err != nil {
			t.Fatalf("size %d open: %v", sz, err)
		}
		if r.Size() != int64(sz) {
			r.Close()
			t.Fatalf("size %d: got Size()=%d", sz, r.Size())
		}

		got, err := CopyAllReaderAt(r)
		if err != nil {
			r.Close()
			t.Fatalf("size %d CopyAllReaderAt: %v", sz, err)
		}
		if !bytes.Equal(got, plain) {
			r.Close()
			t.Fatalf("size %d round-trip mismatch", sz)
		}

		// Random-access seeks across chunk boundaries.
		if sz > 100 {
			for _, off := range []int64{0, int64(sz / 3), int64(sz - 50)} {
				if off+50 > int64(sz) {
					continue
				}
				buf := make([]byte, 50)
				n, err := r.ReadAt(buf, off)
				if err != nil || n != 50 || !bytes.Equal(buf, plain[off:off+50]) {
					r.Close()
					t.Fatalf("size %d ReadAt(%d): n=%d err=%v", sz, off, n, err)
				}
			}
		}
		r.Close()
	}

	// Verify truncation and chunk-swap attacks are detected via isFinal & chunkIdx AAD.
	multi := make([]byte, defaultChunkSize*2+500)
	_, _ = rand.Read(multi)
	path := filepath.Join(dir, "attack.m4a")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	cw, err := v.NewChunkedWriter(f)
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	_, _ = cw.Write(multi)
	_ = cw.Close()

	raw, _ := os.ReadFile(path)

	// 1. Truncate trailing final chunk cleanly at chunk 1 boundary -> isFinal=0 fails isFinal=1 check!
	truncPath := filepath.Join(dir, "trunc.m4a")
	encChunk := defaultChunkSize + gcmTagSize
	_ = os.WriteFile(truncPath, raw[:chunkedHeaderSize+encChunk], 0o600)
	tr, err := openAudioWithVault(truncPath, v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CopyAllReaderAt(tr); !errors.Is(err, ErrCorruptFile) {
		tr.Close()
		t.Fatalf("truncated chunk boundary attack: got %v, want ErrCorruptFile", err)
	}
	tr.Close()

	// 2. Partial tag truncation -> rejected immediately on Open.
	partialPath := filepath.Join(dir, "partial.m4a")
	_ = os.WriteFile(partialPath, raw[:chunkedHeaderSize+10], 0o600)
	if _, err := openAudioWithVault(partialPath, v); !errors.Is(err, ErrCorruptFile) {
		t.Fatalf("partial chunk truncation: got %v, want ErrCorruptFile", err)
	}

	// 3. Swap chunk 0 and chunk 1.
	swapPath := filepath.Join(dir, "swap.m4a")
	swapped := append([]byte(nil), raw...)
	c0 := raw[chunkedHeaderSize : chunkedHeaderSize+encChunk]
	c1 := raw[chunkedHeaderSize+encChunk : chunkedHeaderSize+2*encChunk]
	copy(swapped[chunkedHeaderSize:], c1)
	copy(swapped[chunkedHeaderSize+encChunk:], c0)
	_ = os.WriteFile(swapPath, swapped, 0o600)
	sr, err := openAudioWithVault(swapPath, v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(io.NewSectionReader(sr, 0, sr.Size())); !errors.Is(err, ErrCorruptFile) {
		sr.Close()
		t.Fatalf("chunk swap attack: got %v, want ErrCorruptFile", err)
	}
	sr.Close()
}

func TestStreamFormatGrowthRefreshAndCrashRecovery(t *testing.T) {
	v := newTestVault(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "me.m4a.aac")

	wf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	sw, err := v.NewStreamWriter(wf)
	if err != nil {
		wf.Close()
		t.Fatal(err)
	}

	part1 := bytes.Repeat([]byte("A"), 12000)
	part2 := bytes.Repeat([]byte("B"), defaultChunkSize+4000)
	part3 := bytes.Repeat([]byte("C"), 7777)

	if _, err := sw.Write(part1); err != nil {
		t.Fatal(err)
	}
	if err := sw.Sync(); err != nil {
		t.Fatal(err)
	}

	// Open concurrently while writer is still open.
	r, err := openAudioWithVault(path, v)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.Size() != int64(len(part1)) {
		t.Fatalf("after part1 sync: Size=%d want %d", r.Size(), len(part1))
	}

	if _, err := sw.Write(part2); err != nil {
		t.Fatal(err)
	}
	if err := sw.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(); err != nil {
		t.Fatal(err)
	}
	want12 := append(append([]byte(nil), part1...), part2...)
	if r.Size() != int64(len(want12)) {
		t.Fatalf("after part2 sync: Size=%d want %d", r.Size(), len(want12))
	}
	got12, err := CopyAllReaderAt(r)
	if err != nil || !bytes.Equal(got12, want12) {
		t.Fatalf("concurrent read mismatch: err=%v len=%d/%d", err, len(got12), len(want12))
	}

	if _, err := sw.Write(part3); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(); err != nil {
		t.Fatal(err)
	}
	wantAll := append(want12, part3...)
	gotAll, err := CopyAllReaderAt(r)
	if err != nil || !bytes.Equal(gotAll, wantAll) {
		t.Fatalf("final read mismatch: err=%v len=%d/%d", err, len(gotAll), len(wantAll))
	}
	r.Close()

	// Simulate crash mid-record by appending truncated record bytes after last Sync.
	fAppend, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fAppend.Write([]byte{0x00, 0x00, 0x10, 0x00, 1, 2, 3, 4, 5})
	_ = fAppend.Close()

	rCrash, err := openAudioWithVault(path, v)
	if err != nil {
		t.Fatal(err)
	}
	defer rCrash.Close()
	if rCrash.Size() != int64(len(wantAll)) {
		t.Fatalf("crash recovery Size=%d want %d", rCrash.Size(), len(wantAll))
	}
	gotCrash, err := CopyAllReaderAt(rCrash)
	if err != nil || !bytes.Equal(gotCrash, wantAll) {
		t.Fatalf("crash recovery content mismatch: err=%v", err)
	}
}

package speakerid

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/motivated2die/flit/internal/download"
)

// Pinned sherpa-onnx Windows x64 runtime used for local speaker embedding
// extraction (CPU-only, no cgo, MIT/Apache-2.0). Downloaded only when the
// user opts in to voice recognition.
const (
	RuntimeVersion      = "v2.0.3"
	RuntimeBundleName   = "sherpa-onnx-v2.0.3-win-x64-shared-MT-Release-no-tts-lib.tar.bz2"
	RuntimeBundleURL    = "https://github.com/k2-fsa/sherpa-onnx/releases/download/" + RuntimeVersion + "/" + RuntimeBundleName
	RuntimeBundleSize   = int64(8307815)
	RuntimeBundleSHA256 = "06bfa330d96cba1963fc7f43df1049db785e0662724a15ff8eb8467d3086db16"
)

var runtimeDLLs = []string{
	"sherpa-onnx-c-api.dll",
	"onnxruntime.dll",
	"onnxruntime_providers_shared.dll",
}

// RuntimeRoot is the folder holding downloaded speaker-embedding runtime files.
func RuntimeRoot(dataDir string) string {
	return filepath.Join(dataDir, "speaker-engine")
}

// RuntimeDir is where the pinned sherpa-onnx DLLs live under dataDir.
func RuntimeDir(dataDir string) string {
	return filepath.Join(RuntimeRoot(dataDir), RuntimeVersion)
}

// HasRuntime reports whether all required sherpa-onnx DLLs are present on disk.
func HasRuntime(dataDir string) bool {
	dir := RuntimeDir(dataDir)
	for _, name := range runtimeDLLs {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || st.Size() == 0 {
			return false
		}
	}
	return true
}

var runtimeFetch sync.Mutex

// EnsureRuntime downloads the pinned sherpa-onnx runtime archive when any
// required DLL is missing, verifies its SHA-256, and extracts the DLLs into
// RuntimeDir(dataDir). Safe for concurrent callers.
func EnsureRuntime(ctx context.Context, dataDir string, progress func(done, total int64)) error {
	runtimeFetch.Lock()
	defer runtimeFetch.Unlock()
	if HasRuntime(dataDir) {
		return nil
	}
	dir := RuntimeDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	bundle := filepath.Join(RuntimeRoot(dataDir), RuntimeBundleName)
	f := download.File{
		URL:    RuntimeBundleURL,
		Dest:   bundle,
		SHA256: RuntimeBundleSHA256,
		Size:   RuntimeBundleSize,
	}
	if err := (download.Client{UserAgent: "flit"}).Get(ctx, f, progress); err != nil {
		return fmt.Errorf("downloading the voice recognition runtime: %w", err)
	}
	err := ExtractRuntime(bundle, dir)
	_ = os.Remove(bundle)
	return err
}

// ExtractRuntime extracts sherpa-onnx-c-api.dll and its ONNX Runtime
// dependencies from a sherpa-onnx release archive atomically into dir.
func ExtractRuntime(bundlePath, dir string) error {
	want := make(map[string]bool, len(runtimeDLLs))
	for _, name := range runtimeDLLs {
		want[name] = true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Open(bundlePath)
	if err != nil {
		return err
	}
	defer f.Close()

	tr := tar.NewReader(bzip2.NewReader(f))
	found := make(map[string]bool, len(runtimeDLLs))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		base := strings.ToLower(path.Base(h.Name))
		if !want[base] {
			continue
		}
		dest := filepath.Join(dir, base)
		tmp := dest + ".tmp"
		w, err := os.Create(tmp)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, io.LimitReader(tr, 200<<20))
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		found[base] = true
	}
	for _, name := range runtimeDLLs {
		if !found[name] {
			return fmt.Errorf("voice recognition runtime archive is missing %s", name)
		}
	}
	return nil
}

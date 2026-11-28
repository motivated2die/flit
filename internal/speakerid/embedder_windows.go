package speakerid

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type sherpaProc uintptr

//go:uintptrescapes
func (p sherpaProc) call(args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(uintptr(p), args...)
	return r
}

// sherpaExtractorConfig mirrors SherpaOnnxSpeakerEmbeddingExtractorConfig
// (sherpa-onnx/c-api/c-api.h v2.0.3).
type sherpaExtractorConfig struct {
	model      *byte
	numThreads int32
	debug      int32
	provider   *byte
}

type sherpaLib struct {
	h                windows.Handle
	createExtractor  sherpaProc
	destroyExtractor sherpaProc
	extractorDim     sherpaProc
	createStream     sherpaProc
	destroyStream    sherpaProc
	acceptWaveform   sherpaProc
	inputFinished    sherpaProc
	isReady          sherpaProc
	computeEmbedding sherpaProc
	destroyEmbedding sherpaProc
}

var (
	sherpaMu     sync.Mutex
	loadedSherpa *sherpaLib
)

func loadSherpaLib(dllDir string) (*sherpaLib, error) {
	sherpaMu.Lock()
	defer sherpaMu.Unlock()
	if loadedSherpa != nil {
		return loadedSherpa, nil
	}
	absDir, err := filepath.Abs(dllDir)
	if err != nil {
		return nil, err
	}
	dllPath := filepath.Join(absDir, "sherpa-onnx-c-api.dll")
	h, err := windows.LoadLibraryEx(dllPath, 0, windows.LOAD_WITH_ALTERED_SEARCH_PATH)
	if err != nil {
		return nil, fmt.Errorf("loading sherpa-onnx-c-api.dll from %s: %w", absDir, err)
	}
	l := &sherpaLib{h: h}
	var missing []string
	get := func(name string) sherpaProc {
		a, err := windows.GetProcAddress(h, name)
		if err != nil {
			missing = append(missing, name)
		}
		return sherpaProc(a)
	}
	l.createExtractor = get("SherpaOnnxCreateSpeakerEmbeddingExtractor")
	l.destroyExtractor = get("SherpaOnnxDestroySpeakerEmbeddingExtractor")
	l.extractorDim = get("SherpaOnnxSpeakerEmbeddingExtractorDim")
	l.createStream = get("SherpaOnnxSpeakerEmbeddingExtractorCreateStream")
	l.destroyStream = get("SherpaOnnxDestroyOnlineStream")
	l.acceptWaveform = get("SherpaOnnxOnlineStreamAcceptWaveform")
	l.inputFinished = get("SherpaOnnxOnlineStreamInputFinished")
	l.isReady = get("SherpaOnnxSpeakerEmbeddingExtractorIsReady")
	l.computeEmbedding = get("SherpaOnnxSpeakerEmbeddingExtractorComputeEmbedding")
	l.destroyEmbedding = get("SherpaOnnxSpeakerEmbeddingExtractorDestroyEmbedding")
	if len(missing) > 0 {
		_ = windows.FreeLibrary(h)
		return nil, fmt.Errorf("sherpa-onnx-c-api.dll missing symbols: %v", missing)
	}
	loadedSherpa = l
	return l, nil
}

// Embedder extracts fixed-length L2-normalized speaker voiceprint vectors from
// mono PCM audio using sherpa-onnx without cgo.
type Embedder struct {
	lib *sherpaLib
	mu  sync.Mutex
	ptr uintptr
	dim int
}

// OpenEmbedder loads sherpa-onnx-c-api.dll from dllDir (if not already loaded)
// and creates a speaker embedding extractor for the ONNX model at modelPath.
func OpenEmbedder(dllDir, modelPath string, threads int) (*Embedder, error) {
	if threads <= 0 {
		threads = 2
	}
	lib, err := loadSherpaLib(dllDir)
	if err != nil {
		return nil, err
	}
	absModel, err := filepath.Abs(modelPath)
	if err != nil {
		return nil, err
	}
	cModel := cString(absModel)
	cProv := cString("cpu")
	cfg := sherpaExtractorConfig{
		model:      &cModel[0],
		numThreads: int32(threads),
		debug:      0,
		provider:   &cProv[0],
	}
	ptr := lib.createExtractor.call(uintptr(unsafe.Pointer(&cfg)))
	runtime.KeepAlive(cModel)
	runtime.KeepAlive(cProv)
	runtime.KeepAlive(&cfg)
	if ptr == 0 {
		return nil, fmt.Errorf("SherpaOnnxCreateSpeakerEmbeddingExtractor failed for %s", filepath.Base(absModel))
	}
	dim := int(int32(lib.extractorDim.call(ptr)))
	if dim <= 0 {
		lib.destroyExtractor.call(ptr)
		return nil, fmt.Errorf("invalid speaker embedding dimension %d", dim)
	}
	return &Embedder{lib: lib, ptr: ptr, dim: dim}, nil
}

// Dim returns the embedding vector dimension produced by the loaded model.
func (e *Embedder) Dim() int {
	return e.dim
}

// Close releases the native speaker embedding extractor. Safe to call twice.
func (e *Embedder) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr != 0 {
		e.lib.destroyExtractor.call(e.ptr)
		e.ptr = 0
	}
}

// Embed computes an L2-normalized speaker embedding for mono PCM at sampleRate
// (typically 16000 Hz).
func (e *Embedder) Embed(pcm []float32, sampleRate int) ([]float32, error) {
	if e == nil {
		return nil, errors.New("embedder is nil")
	}
	if len(pcm) == 0 {
		return nil, errors.New("empty audio clip")
	}
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr == 0 {
		return nil, errors.New("embedder is closed")
	}
	stream := e.lib.createStream.call(e.ptr)
	if stream == 0 {
		return nil, errors.New("failed to create sherpa-onnx stream")
	}
	defer e.lib.destroyStream.call(stream)

	e.lib.acceptWaveform.call(stream, uintptr(int32(sampleRate)), uintptr(unsafe.Pointer(&pcm[0])), uintptr(int32(len(pcm))))
	runtime.KeepAlive(pcm)
	e.lib.inputFinished.call(stream)

	if int32(e.lib.isReady.call(e.ptr, stream)) == 0 {
		return nil, fmt.Errorf("audio clip too short (%d samples at %d Hz)", len(pcm), sampleRate)
	}

	raw := e.lib.computeEmbedding.call(e.ptr, stream)
	if raw == 0 {
		return nil, errors.New("SherpaOnnxSpeakerEmbeddingExtractorComputeEmbedding returned NULL")
	}
	defer e.lib.destroyEmbedding.call(raw)

	src := unsafe.Slice((*float32)(cptr(raw)), e.dim)
	out := make([]float32, e.dim)
	copy(out, src)
	norm := Normalize(out)
	if norm == nil {
		return nil, errors.New("computed embedding has zero norm")
	}
	return norm, nil
}

// cptr converts a C-allocated address returned by sherpa-onnx into an
// unsafe.Pointer without triggering go vet's Go-heap uintptr check.
func cptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func cString(s string) []byte {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return b
}

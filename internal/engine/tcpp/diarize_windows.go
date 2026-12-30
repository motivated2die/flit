package tcpp

import (
	"errors"
	"runtime"
	"sort"
	"unsafe"
)

// Diarizer is a diarization session (who spoke when) on a loaded DIARIZE
// model (Sortformer: up to 4 speakers, Nemotron 3: up to 8), numbered by
// first appearance.
type Diarizer struct {
	m           *Model
	ptr         uintptr
	SampleRate  int
	MaxSpeakers int
	// extInit fills the family's run extension, which picks the operating
	// point; 0 for a model that takes none.
	extInit proc
}

// SpeakerTurn is a stretch of one speaker's speech, in milliseconds.
// Turns of different speakers may overlap.
type SpeakerTurn struct {
	T0, T1  int64
	Speaker int // 1-based, in order of first appearance
}

// Run extensions (include/transcribe/sortformer.h, nemotron3_diar.h). Both
// families number their offline-file operating point 1.
const (
	diarVeryHighLatency      = 1 // 30.4 s chunk + lookahead
	extSlotDiarizeRun        = 2
	extKindSortformerDiarize = 0x52444653 // 'SFDR'
	extKindNemotronDiarize   = 0x4444334E // 'N3DD'
)

// NewDiarizer opens a diarization session on m.
func (m *Model) NewDiarizer(threads int) (*Diarizer, error) {
	l := m.lib
	var info diarizeInfo
	l.p.diarInfoInit.call(uintptr(unsafe.Pointer(&info)))
	if err := l.status(l.p.diarGetInfo.call(m.ptr, uintptr(unsafe.Pointer(&info))), "diarize info"); err != nil {
		return nil, err
	}
	var p diarizeSessionParams
	l.p.diarSessionParamsInit.call(uintptr(unsafe.Pointer(&p)))
	if threads > 0 {
		p.NThreads = int32(threads)
	}
	var ptr uintptr
	if err := l.status(l.p.diarSessionInit.call(m.ptr, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&ptr))), "diarize session"); err != nil {
		return nil, err
	}
	d := &Diarizer{m: m, ptr: ptr, SampleRate: int(info.SampleRate), MaxSpeakers: int(info.MaxSpeakers)}
	for _, f := range []struct {
		kind uintptr
		init proc
	}{{extKindSortformerDiarize, l.p.sortformerExtInit}, {extKindNemotronDiarize, l.p.nemotronExtInit}} {
		if cbool(l.p.acceptsExtKind.call(m.ptr, extSlotDiarizeRun, f.kind)) {
			d.extInit = f.init
		}
	}
	return d, nil
}

// Close frees the session.
func (d *Diarizer) Close() {
	if d.ptr != 0 {
		d.m.lib.p.diarSessionFree.call(d.ptr)
		d.ptr = 0
	}
}

// Run diarizes one whole recording of 16 kHz mono PCM in a single pass, so
// speaker numbers hold across all of it. The model runs at its offline
// operating point (30.4 s), the one its published accuracy is measured at. Turns come back in time order.
func (d *Diarizer) Run(pcm []float32) ([]SpeakerTurn, error) {
	if len(pcm) == 0 {
		return nil, nil
	}
	l := d.m.lib
	var p diarizeParams
	l.p.diarParamsInit.call(uintptr(unsafe.Pointer(&p)))
	var x diarExt
	if d.extInit != 0 {
		d.extInit.call(uintptr(unsafe.Pointer(&x)))
		if x.Ext.Size != uint64(unsafe.Sizeof(x)) {
			return nil, errors.New("transcribe.dll: diarization extension size differs from the binding's")
		}
		x.Preset = diarVeryHighLatency
		p.Family = uintptr(unsafe.Pointer(&x))
	}
	d.m.runs.Lock()
	defer d.m.runs.Unlock()
	err := l.status(l.p.diarRun.call(d.ptr, uintptr(unsafe.Pointer(&pcm[0])), uintptr(len(pcm)), uintptr(unsafe.Pointer(&p))), "diarize run")
	runtime.KeepAlive(pcm)
	runtime.KeepAlive(&x)
	if err != nil {
		return nil, err
	}
	n := int(int32(l.p.diarNSegments.call(d.ptr)))
	turns := make([]SpeakerTurn, 0, n)
	for i := 0; i < n; i++ {
		var s speakerSegment
		l.p.speakerSegmentInit.call(uintptr(unsafe.Pointer(&s)))
		if l.p.diarGetSegment.call(d.ptr, uintptr(i), uintptr(unsafe.Pointer(&s))) != StatusOK || s.SpeakerID <= 0 {
			continue
		}
		turns = append(turns, SpeakerTurn{T0: s.T0, T1: s.T1, Speaker: int(s.SpeakerID)})
	}
	// The engine groups turns by speaker; callers want them in time.
	sort.SliceStable(turns, func(i, j int) bool { return turns[i].T0 < turns[j].T0 })
	return turns, nil
}

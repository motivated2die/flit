package ui

import (
	"sort"
	"time"
	"unsafe"
)

// Frame statistics the window keeps about itself (the Debug page shows
// them): how long the UI thread spent on each of the last frames (Build
// and layout, replaying the drawing, EndDraw), and during motion paced by
// VSync (wheel scrolling, transitions) how often a frame came later than
// one refresh after the one before. Timed with the performance counter:
// Go's clock on Windows moves in steps of about half a millisecond.

var (
	procQPC              = kernel32.NewProc("QueryPerformanceCounter")
	procQPF              = kernel32.NewProc("QueryPerformanceFrequency")
	procDwmGetTimingInfo = dwmapi.NewProc("DwmGetCompositionTimingInfo")
	qpcFreq              int64
)

// qpcNow is the performance counter in ticks of qpcFreq a second.
func qpcNow() int64 {
	if qpcFreq == 0 {
		procQPF.Call(uintptr(unsafe.Pointer(&qpcFreq)))
		if qpcFreq == 0 {
			qpcFreq = 1
		}
	}
	var t int64
	procQPC.Call(uintptr(unsafe.Pointer(&t)))
	return t
}

// qpcSince is the time from tick t0 to now.
func qpcSince(t0 int64) time.Duration { return qpcDur(qpcNow() - t0) }

func qpcDur(ticks int64) time.Duration {
	return time.Duration(float64(ticks) / float64(qpcFreq) * float64(time.Second))
}

// frameRingN is how many frames the statistics cover.
const frameRingN = 240

// frameStats records frames (UI thread only).
type frameStats struct {
	cpu   [frameRingN]time.Duration
	cpuN  int // recorded so far (capped at frameRingN for the ring)
	cpuAt int
	// Paced frames: the interval since the previous paced frame, while
	// motion lasted.
	gap      [frameRingN]time.Duration
	gapN     int
	gapAt    int
	lastPace int64 // qpc of the last paced frame (0: motion not running)
}

func (s *frameStats) addCPU(d time.Duration) {
	s.cpu[s.cpuAt] = d
	s.cpuAt = (s.cpuAt + 1) % frameRingN
	s.cpuN++
}

// paced records a frame painted for VSync-paced motion.
func (s *frameStats) paced() {
	now := qpcNow()
	if s.lastPace != 0 {
		if gap := qpcDur(now - s.lastPace); gap < 250*time.Millisecond { // still the same motion
			s.gap[s.gapAt] = gap
			s.gapAt = (s.gapAt + 1) % frameRingN
			s.gapN++
		}
	}
	s.lastPace = now
}

// FrameStats is a summary of the window's recent frames.
type FrameStats struct {
	Frames               int           // frames painted since the window was made
	CPU50, CPU99, CPUMax time.Duration // UI-thread time per frame, over the last 240
	Paced                int           // intervals between paced frames measured (last 240)
	Late                 int           // of those, longer than 1.5 refresh periods
	Period               time.Duration // the display's refresh period (0: unknown)
}

// FrameStats summarises the window's recent frames.
func (h *host) FrameStats() FrameStats {
	s := &h.stats
	out := FrameStats{Frames: s.cpuN, Period: refreshPeriod()}
	if n := min(s.cpuN, frameRingN); n > 0 {
		d := append([]time.Duration(nil), s.cpu[:n]...)
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		out.CPU50, out.CPU99, out.CPUMax = d[n/2], d[n*99/100], d[n-1]
	}
	out.Paced = min(s.gapN, frameRingN)
	if out.Period > 0 {
		for _, g := range s.gap[:out.Paced] {
			if g > out.Period*3/2 {
				out.Late++
			}
		}
	}
	return out
}

// refreshPeriod is the display's refresh period, from DWM's composition
// timing (0 if DWM doesn't say).
func refreshPeriod() time.Duration {
	if procDwmGetTimingInfo.Find() != nil {
		return 0
	}
	// DWM_TIMING_INFO (dwmapi.h, packed to 1, 292 bytes): cbSize, then
	// rateRefresh (an UNSIGNED_RATIO: numerator, denominator); the rest
	// isn't read. The window must be 0 on Windows 8.1 and later.
	var info [292]byte
	*(*uint32)(unsafe.Pointer(&info[0])) = uint32(len(info))
	if r, _, _ := procDwmGetTimingInfo.Call(0, uintptr(unsafe.Pointer(&info[0]))); int32(r) < 0 {
		return 0
	}
	num := *(*uint32)(unsafe.Pointer(&info[4]))
	den := *(*uint32)(unsafe.Pointer(&info[8]))
	if num == 0 || den == 0 {
		return 0
	}
	return time.Duration(float64(time.Second) * float64(den) / float64(num))
}

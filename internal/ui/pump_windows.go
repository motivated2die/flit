package ui

import (
	"time"
	"unsafe"
)

var (
	procPeekMessageW   = user32.NewProc("PeekMessageW")
	procClientToScreen = user32.NewProc("ClientToScreen")
)

// PumpMessages runs this thread's message loop for d, calling step with
// the time elapsed about every millisecond in between: live tests and
// measurements drive a real window with it (the tray runs the app's loop).
// Call it on the thread that made the windows.
func PumpMessages(d time.Duration, step func(elapsed time.Duration)) {
	start := time.Now()
	var m struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		Pt      struct{ X, Y int32 }
		Private uint32
	}
	for time.Since(start) < d {
		for {
			r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1 /* PM_REMOVE */)
			if r == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if step != nil {
			step(time.Since(start))
		}
		time.Sleep(time.Millisecond)
	}
}

// ResetFrameStats starts the window's frame statistics afresh.
func (h *host) ResetFrameStats() { h.stats = frameStats{} }

// WheelAt sends the window a wheel turn of delta (120 a notch, negative
// down) with the pointer at its client point (x, y), as Windows does.
func (w *Window) WheelAt(x, y int32, delta int) {
	pt := point{x, y}
	procClientToScreen.Call(w.hwnd, uintptr(unsafe.Pointer(&pt)))
	wp := uintptr(uint16(int16(delta))) << 16
	lp := uintptr(uint16(int16(pt.X))) | uintptr(uint16(int16(pt.Y)))<<16
	procPostMessageW.Call(w.hwnd, wmMouseWheel, wp, lp)
}

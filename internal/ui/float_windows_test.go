package ui

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/motivated2die/flit/internal/notes"
)

func TestFloatWindowHitTestAndSizeLimits(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	f, err := NewFloatWindow("flit notes test")
	if err != nil {
		t.Skip("no window: ", err)
	}
	defer func() {
		delete(floatByHwnd, f.hwnd)
		procDestroyWindow.Call(f.hwnd)
	}()

	ed := notes.NewEditor(notes.Parse("Hello floating notes\n"))
	unpinned := false
	f.Build = func() Node {
		return NotesEditor{
			ID:      "float:1",
			Ed:      ed,
			Focus:   true,
			Toolbar: true,
			Pinned:  true,
			OnPin:   func() { unpinned = true },
			MinH:    140,
		}
	}
	f.paint()

	cw, ch := f.clientSize()
	if cw <= 0 || ch <= 0 {
		t.Fatalf("invalid client size %dx%d", cw, ch)
	}

	// Corners and edges report native Windows resize hit-test codes.
	cases := []struct {
		name string
		x, y int32
		want uintptr
	}{
		{"top-left", 2, 2, htTopLeft},
		{"top-right", cw - 2, 2, htTopRight},
		{"bottom-left", 2, ch - 2, htBottomLeft},
		{"bottom-right", cw - 2, ch - 2, htBottomRight},
		{"left", 2, ch / 2, htLeft},
		{"right", cw - 2, ch / 2, htRight},
		{"top", cw / 2, 2, htTop},
		{"bottom", cw / 2, ch - 2, htBottom},
	}
	for _, tc := range cases {
		if got := f.hitTestClient(tc.x, tc.y, cw, ch); got != tc.want {
			t.Errorf("%s (%d,%d): got %d, want %d", tc.name, tc.x, tc.y, got, tc.want)
		}
	}

	// 6-dot drag handle and empty toolbar lane both map to HTCAPTION.
	drag, ok := f.last.HitByID("float:1:drag")
	if !ok {
		t.Fatal("missing :drag handle in FloatWindow layout")
	}
	dx, dy := int32((drag.R.L+drag.R.R)/2), int32((drag.R.T+drag.R.B)/2)
	if got := f.hitTestClient(dx, dy, cw, ch); got != htCaption {
		t.Errorf("drag handle (%d,%d): got %d, want htCaption (%d)", dx, dy, got, htCaption)
	}
	bar, ok := f.last.HitByID("float:1:bar")
	if !ok {
		t.Fatal("missing :bar swim lane in FloatWindow layout")
	}
	bx, by := int32(drag.R.L-10), int32((bar.R.T+bar.R.B)/2)
	if got := f.hitTestClient(bx, by, cw, ch); got != htCaption {
		t.Errorf("empty toolbar lane (%d,%d): got %d, want htCaption (%d)", bx, by, got, htCaption)
	}

	// Pin button stays clickable (HTCLIENT): click-release activates OnPin,
	// whereas press-and-drag hands off to native window dragging without firing OnPin.
	pin, ok := f.last.HitByID("float:1:tool:pin")
	if !ok {
		t.Fatal("missing :tool:pin button in FloatWindow layout")
	}
	px, py := int32((pin.R.L+pin.R.R)/2), int32((pin.R.T+pin.R.B)/2)
	if got := f.hitTestClient(px, py, cw, ch); got != htClient {
		t.Errorf("pin button (%d,%d): got %d, want htClient (%d)", px, py, got, htClient)
	}
	at := func(x, y int32) uintptr { return uintptr(uint16(int16(x))) | uintptr(uint16(int16(y)))<<16 }
	moved := 0
	f.startMove = func() { moved++ }

	// Press and drag on the pin button -> drags window, does NOT unpin.
	floatProc(f.hwnd, wmLButtonDown, 0, at(px, py))
	floatProc(f.hwnd, wmMouseMove, 0, at(px+12, py))
	floatProc(f.hwnd, wmLButtonUp, 0, at(px+12, py))
	if moved != 1 || unpinned {
		t.Errorf("drag on toolbar button: moved=%d unpinned=%v, want 1, false", moved, unpinned)
	}

	// Press and release on the pin button -> activates OnPin, does NOT drag.
	floatProc(f.hwnd, wmLButtonDown, 0, at(px, py))
	floatProc(f.hwnd, wmLButtonUp, 0, at(px, py))
	if moved != 1 || !unpinned {
		t.Errorf("click on toolbar button: moved=%d unpinned=%v, want 1, true", moved, unpinned)
	}

	// WM_NCACTIVATE and WM_NCPAINT suppress classic white border painting.
	if got := floatProc(f.hwnd, wmNcActivate, 0, 0); got != 1 {
		t.Errorf("WM_NCACTIVATE(inactive) = %d, want 1", got)
	}
	if got := floatProc(f.hwnd, wmNcPaint, 0, 0); got != 0 {
		t.Errorf("WM_NCPAINT = %d, want 0", got)
	}

	// Size limits respect [MinW..MaxW] × [MinH..MaxH].
	var minPt, maxPt point
	f.limitSize(&minPt, &maxPt)
	if minPt.X != int32(floatMinW*f.scale) || minPt.Y != int32(floatMinH*f.scale) {
		t.Errorf("minTrack = %+v, want %dx%d", minPt, int32(floatMinW*f.scale), int32(floatMinH*f.scale))
	}
	if maxPt.X < minPt.X || maxPt.X > int32(floatMaxW*f.scale) || maxPt.Y < minPt.Y || maxPt.Y > int32(floatMaxH*f.scale) {
		t.Errorf("maxTrack = %+v out of bounds", maxPt)
	}

	// Painting when Build returns nil must not panic.
	f.Build = func() Node { return nil }
	f.paint()
}

func TestFloatWindowSlashPopoverFlipsAboveAndStaysInside(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	f, err := NewFloatWindow("flit notes slash test")
	if err != nil {
		t.Skip("no window: ", err)
	}
	defer func() {
		delete(floatByHwnd, f.hwnd)
		procDestroyWindow.Call(f.hwnd)
	}()

	var lines string
	for i := 1; i <= 25; i++ {
		lines += "line\n"
	}
	ed := notes.NewEditor(notes.Parse(lines))
	last := len(ed.Doc.Blocks) - 1
	ed.MoveTo(notes.Pos{B: last, O: len(ed.Doc.Blocks[last].Text)}, false)
	ed.Enter()
	ed.Type("/")

	changed := 0
	f.Build = func() Node {
		return NotesEditor{
			ID:       "float:1",
			Ed:       ed,
			Focus:    true,
			Toolbar:  true,
			Pinned:   true,
			OnPin:    func() {},
			MinH:     140,
			OnChange: func() { changed++ },
		}
	}
	f.focus = "float:1"
	f.scroll[floatScrollID] = 9999
	f.paint()
	f.paint()

	cw, ch := f.clientSize()
	pop, ok := f.last.HitByID("float:1:slash:pop")
	if !ok {
		t.Fatal("missing float:1:slash:pop hit in FloatWindow overlay")
	}
	if pop.R.L < 0 || pop.R.T < 0 || pop.R.R > float32(cw) || pop.R.B > float32(ch) {
		t.Fatalf("slash popover %+v spills outside FloatWindow %dx%d", pop.R, cw, ch)
	}
	// Popover sits on top of content / toolbar and reports htClient rather than htCaption.
	hx, hy := int32((pop.R.L+pop.R.R)/2), int32((pop.R.T+pop.R.B)/2)
	if got := f.hitTestClient(hx, hy, cw, ch); got != htClient {
		t.Errorf("hitTestClient inside slash popover (%d,%d) = %d, want htClient (%d)", hx, hy, got, htClient)
	}

	// Caret near the bottom of the scrolled window flips the popover upward
	// rather than pinning flush to the bottom margin.
	if pop.R.B >= float32(ch)-f.last.Px(30) {
		t.Errorf("expected slash popover flipped above bottom caret (B=%.1f, ch=%d)", pop.R.B, ch)
	}

	// Clicking a visible command inside the popover applies it cleanly.
	var picked string
	for _, cmd := range notes.SlashCommands {
		if h, ok := f.last.HitByID("float:1:slash:" + cmd.ID); ok {
			top, ok2 := f.last.HitAt((h.R.L+h.R.R)/2, (h.R.T+h.R.B)/2)
			if !ok2 || top.ID != h.ID {
				t.Fatalf("top hit at slash item = %+v, want %q", top, h.ID)
			}
			picked = cmd.ID
			top.OnClick()
			break
		}
	}
	if picked == "" || changed == 0 || len(ed.SlashMatches()) != 0 {
		t.Fatalf("slash click failed: picked=%q changed=%d remainingMatches=%d", picked, changed, len(ed.SlashMatches()))
	}
}

func TestFloatWindowSlashPopoverScrollPriority(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	f, err := NewFloatWindow("flit notes scroll priority test")
	if err != nil {
		t.Skip("no window: ", err)
	}
	defer func() {
		f.stopTimers()
		delete(floatByHwnd, f.hwnd)
		procDestroyWindow.Call(f.hwnd)
	}()

	// Compact floating window height so both the float notes container AND the
	// slash command popover become scrollable.
	procSetWindowPos.Call(f.hwnd, 0, 100, 100, uintptr(int32(400*f.scale)), uintptr(int32(230*f.scale)), swpNoActivate)

	var lines string
	for i := 1; i <= 25; i++ {
		lines += "line\n"
	}
	ed := notes.NewEditor(notes.Parse(lines))
	last := len(ed.Doc.Blocks) - 1
	ed.MoveTo(notes.Pos{B: last, O: len(ed.Doc.Blocks[last].Text)}, false)
	ed.Enter()
	ed.Type("/")

	f.Build = func() Node {
		return NotesEditor{
			ID:      "float:1",
			Ed:      ed,
			Focus:   true,
			Toolbar: true,
			Pinned:  true,
			OnPin:   func() {},
			MinH:    140,
		}
	}
	f.focus = "float:1"
	f.scroll[floatScrollID] = 9999
	f.paint()
	f.paint()

	pop, ok := f.last.HitByID("float:1:slash:pop")
	if !ok {
		t.Fatal("missing slash popover in compact FloatWindow")
	}
	saPop, ok := f.last.ScrollAt((pop.R.L+pop.R.R)/2, (pop.R.T+pop.R.B)/2)
	if !ok || saPop.ID != "float:1:slash:scroll" || saPop.Max <= 0 {
		t.Fatalf("ScrollAt inside popover = %+v (ok=%v), want scrollable float:1:slash:scroll", saPop, ok)
	}

	cw, ch := f.clientSize()
	// Find client-to-screen origin offset so wmMouseWheel hits exact client coords.
	var origin point
	procScreenToClient.Call(f.hwnd, uintptr(unsafe.Pointer(&origin)))
	wheelAt := func(cx, cy int32, delta int16) {
		sx, sy := cx-origin.X, cy-origin.Y
		lp := uintptr(uint16(int16(sx))) | uintptr(uint16(int16(sy)))<<16
		f.handle(wmMouseWheel, uintptr(uint16(delta))<<16, lp)
	}

	beforeFloat := f.scroll[floatScrollID]
	cx, cy := int32((pop.R.L+pop.R.R)/2), int32((pop.R.T+pop.R.B)/2)
	// Fractional wheel delta inside popover scrolls only the slash popover.
	wheelAt(cx, cy, -45)
	if f.scroll["float:1:slash:scroll"] <= 0 {
		t.Fatalf("expected slash popover to scroll on wheel, got %v", f.scroll["float:1:slash:scroll"])
	}
	if f.scroll[floatScrollID] != beforeFloat {
		t.Fatalf("float background scrolled from %v to %v while pointer was in popover", beforeFloat, f.scroll[floatScrollID])
	}

	// Wheel outside popover scrolls the underlying floating notes panel.
	outX := cw - 8
	if outX <= int32(pop.R.R) {
		outX = 4
	}
	wheelAt(outX, ch-20, 45)
	if f.scroll[floatScrollID] >= beforeFloat {
		t.Fatalf("expected float panel to scroll up outside popover (before=%v, after=%v)", beforeFloat, f.scroll[floatScrollID])
	}
}

package ui

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Direct2D and DirectWrite draw flit's layered surfaces (the notch and its
// popovers): anti-aliased shapes and text on a transparent background. They
// are COM interfaces, called through their vtables without cgo.
//
// The x64 calling convention passes the first four arguments in registers,
// floats in XMM registers, which syscall.SyscallN can't fill. So only calls
// whose floats come by pointer or after the fourth argument (on the stack,
// where float bits passed as integers land correctly) are used: strokes are
// drawn as filled paths, opacity is the colour's alpha.
//
// Drawing goes to a surface: a top-down 32-bit DIB with premultiplied
// alpha, as UpdateLayeredWindow takes it, through a software DC render
// target at 96 DPI (one DIP is one pixel; callers scale).

var (
	d2d1DLL               = windows.NewLazySystemDLL("d2d1.dll")
	dwriteDLL             = windows.NewLazySystemDLL("dwrite.dll")
	procD2D1CreateFactory = d2d1DLL.NewProc("D2D1CreateFactory")
	procDWriteCreate      = dwriteDLL.NewProc("DWriteCreateFactory")
	procCreateCompatDC    = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC          = gdi32.NewProc("DeleteDC")
	procSelectObject      = gdi32.NewProc("SelectObject")
	procGdiFlush          = gdi32.NewProc("GdiFlush")

	iidD2D1Factory   = windows.GUID{Data1: 0x06152247, Data2: 0x6f50, Data3: 0x465a, Data4: [8]byte{0x92, 0x45, 0x11, 0x8b, 0xfd, 0x3b, 0x60, 0x07}}
	iidDWriteFactory = windows.GUID{Data1: 0xb859ee5a, Data2: 0xd838, Data3: 0x4b5b, Data4: [8]byte{0xa2, 0xe8, 0x1a, 0xdc, 0x7d, 0x93, 0xdb, 0x48}}
)

// Vtable indices (IUnknown takes 0–2), from d2d1.h and dwrite.h.
const (
	factoryCreatePathGeometry  = 10
	factoryCreateHwndRenderTgt = 14
	factoryCreateDCRenderTgt   = 16
	rtCreateBitmap             = 4
	rtCreateBitmapBrush        = 7
	rtCreateSolidColorBrush    = 8
	rtCreateCompatRenderTarget = 12
	rtFillRectangle            = 17
	rtFillRoundedRectangle     = 19
	rtFillEllipse              = 21
	rtFillGeometry             = 23
	rtFillOpacityMask          = 25
	rtDrawText                 = 27
	rtDrawTextLayout           = 28
	tlSetUnderline             = 36
	tlSetDrawingEffect         = 38
	rtSetAntialiasMode         = 32
	rtPushAxisAlignedClip      = 45
	rtPopAxisAlignedClip       = 46
	sinkAddLines               = 6
	rtSetTextAntialiasMode     = 34
	rtClear                    = 47
	rtBeginDraw                = 48
	rtEndDraw                  = 49
	dcrtBindDC                 = 57
	bmprtGetBitmap             = 57
	hwndrtResize               = 58
	brushSetColor              = 8
	pathOpen                   = 17
	sinkSetFillMode            = 3
	sinkBeginFigure            = 5
	sinkEndFigure              = 8
	sinkClose                  = 9
	sinkAddLine                = 10
	sinkAddArc                 = 14
	dwCreateTextFormat         = 15
	dwCreateTextLayout         = 18
	tfSetTextAlignment         = 3
	tfSetParagraphAlignment    = 4
	tfSetWordWrapping          = 5
	tlGetLineMetrics           = 59
	tlGetMetrics               = 60
	tlGetClusterMetrics        = 62
	d2dTextAntialiasGrayscale  = 2
	d2dRenderTargetDefault     = 0
	d2dRenderTargetSoftware    = 1
	dxgiFormatB8G8R8A8UNorm    = 87
	d2dAlphaModePremultiplied  = 1
	d2dAlphaModeIgnore         = 3
	d2dPresentImmediately      = 2
	d2dErrRecreateTarget       = 0x8899000C
	dwriteFontStyleNormal      = 0
	dwriteFontStretchNormal    = 5
	dwriteParagraphAlignCenter = 2
	dwriteNoWrap               = 1
)

// ErrRecreateTarget is returned by Painter.End when Direct2D signals device
// loss (D2DERR_RECREATE_TARGET) and the render target must be rebuilt.
var ErrRecreateTarget = errors.New("Direct2D target lost")

type comObj struct{ vtbl *[96]uintptr }

// call invokes vtable method i. uintptrescapes keeps addresses of Go
// values passed as arguments alive and in place during the call.
//
//go:uintptrescapes
func (o *comObj) call(i int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(o.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return r
}

func (o *comObj) release() {
	if o != nil {
		o.call(2)
	}
}

func hr(r uintptr, what string) error {
	if int32(r) < 0 {
		return fmt.Errorf("%s: HRESULT %#x", what, uint32(r))
	}
	return nil
}

type cachedBitmap struct {
	bmp  *comObj
	w, h int
}

type d2d struct {
	factory, dwrite, rt, brush *comObj
	formats                    map[fmtKey]*comObj
	paraHeights                map[paraKey]float32     // ParagraphHeight results (UI thread only)
	bitmaps                    map[string]cachedBitmap // Canvas.Bitmap's pictures (UI thread only)
	paraLines                  map[paraKey]*TextLines
	styledLines                map[string]*TextLines  // StyledLines results
	masks                      map[shapeKey]shapeMask // FillShape's coverage, on the software target
	layouts                    layoutCache            // text layouts for drawing and measuring
	widths                     map[fmtKey2]float32    // Measure results
}

var (
	d2dOnce sync.Once
	theD2D  *d2d
	d2dErr  error
)

// getD2D creates the factories and the render target once (UI thread).
func getD2D() (*d2d, error) {
	d2dOnce.Do(func() { theD2D, d2dErr = newD2D() })
	return theD2D, d2dErr
}

func newD2D() (*d2d, error) {
	if procD2D1CreateFactory.Find() != nil || procDWriteCreate.Find() != nil {
		return nil, errors.New("Direct2D isn't available")
	}
	g := &d2d{formats: map[fmtKey]*comObj{}}
	r, _, _ := procD2D1CreateFactory.Call(0, uintptr(unsafe.Pointer(&iidD2D1Factory)), 0, uintptr(unsafe.Pointer(&g.factory)))
	if err := hr(r, "D2D1CreateFactory"); err != nil {
		return nil, err
	}
	r, _, _ = procDWriteCreate.Call(0, uintptr(unsafe.Pointer(&iidDWriteFactory)), uintptr(unsafe.Pointer(&g.dwrite)))
	if err := hr(r, "DWriteCreateFactory"); err != nil {
		return nil, err
	}
	props := struct {
		Type        uint32
		Format      uint32
		AlphaMode   uint32
		DpiX, DpiY  float32
		Usage, MinL uint32
	}{Type: d2dRenderTargetSoftware, Format: dxgiFormatB8G8R8A8UNorm, AlphaMode: d2dAlphaModePremultiplied, DpiX: 96, DpiY: 96}
	if err := hr(g.factory.call(factoryCreateDCRenderTgt, uintptr(unsafe.Pointer(&props)), uintptr(unsafe.Pointer(&g.rt))), "CreateDCRenderTarget"); err != nil {
		return nil, err
	}
	g.rt.call(rtSetTextAntialiasMode, d2dTextAntialiasGrayscale) // ClearType needs an opaque background
	black := ColorF{0, 0, 0, 1}
	if err := hr(g.rt.call(rtCreateSolidColorBrush, uintptr(unsafe.Pointer(&black)), 0, uintptr(unsafe.Pointer(&g.brush))), "CreateSolidColorBrush"); err != nil {
		return nil, err
	}
	return g, nil
}

func f32(v float32) uintptr { return uintptr(math.Float32bits(v)) }

// pt packs a D2D1_POINT_2F, which (8 bytes) travels in one integer register.
func pt(x, y float32) uintptr { return uintptr(math.Float32bits(x)) | uintptr(math.Float32bits(y))<<32 }

// fmtKey selects a cached text format: a font, and whether it wraps (a
// paragraph, top-aligned) or not (a label, centred vertically).
type fmtKey struct {
	Font
	wrap bool
}

func (g *d2d) format(f Font) (*comObj, error) { return g.formatFor(fmtKey{Font: f}) }

func (g *d2d) formatFor(k fmtKey) (*comObj, error) {
	f := k.Font
	if tf := g.formats[k]; tf != nil {
		return tf, nil
	}
	family, _ := windows.UTF16PtrFromString(f.Family)
	locale, _ := windows.UTF16PtrFromString("en-us")
	var tf *comObj
	// fontSize is the 6th argument (with this): on the stack, so its bits
	// may be passed as an integer.
	if err := hr(g.dwrite.call(dwCreateTextFormat, uintptr(unsafe.Pointer(family)), 0, uintptr(f.Weight),
		dwriteFontStyleNormal, dwriteFontStretchNormal, f32(f.Size), uintptr(unsafe.Pointer(locale)), uintptr(unsafe.Pointer(&tf))), "CreateTextFormat"); err != nil {
		return nil, err
	}
	switch {
	case f.Center:
		tf.call(tfSetTextAlignment, 2)
	case f.Right:
		tf.call(tfSetTextAlignment, 1)
	}
	if k.wrap {
		tf.call(tfSetParagraphAlignment, 0) // near: top
	} else {
		tf.call(tfSetParagraphAlignment, dwriteParagraphAlignCenter)
		tf.call(tfSetWordWrapping, dwriteNoWrap)
	}
	g.formats[k] = tf
	return tf, nil
}

// ParagraphHeight returns the height of s wrapped to width in f.
func (g *d2d) ParagraphHeight(s string, f Font, width float32) float32 {
	k := paraKey{s, f, width}
	if h, ok := g.paraHeights[k]; ok {
		return h
	}
	h := g.paragraphHeight(s, f, width)
	if g.paraHeights == nil || len(g.paraHeights) > 8192 {
		g.paraHeights = map[paraKey]float32{}
	}
	g.paraHeights[k] = h
	return h
}

type paraKey struct {
	s     string
	f     Font
	width float32
}

func (g *d2d) paragraphHeight(s string, f Font, width float32) float32 {
	if s == "" {
		return 0
	}
	tl := g.textLayout(s, fmtKey{Font: f, wrap: true}, width, 0)
	if tl == nil {
		return 0
	}
	var m struct {
		Left, Top, Width, WidthTrailing, Height, LayoutW, LayoutH float32
		MaxBidi, Lines                                            uint32
	}
	tl.call(tlGetMetrics, uintptr(unsafe.Pointer(&m)))
	return m.Height
}

// ParagraphLines lays s out wrapped to width in f, as Paragraph draws it,
// and returns its lines and caret stops (for selecting text): from
// DirectWrite's line and cluster metrics, which take only pointers and
// integers (its hit-testing calls take floats in registers, which these
// cgo-free calls can't pass).
func (g *d2d) ParagraphLines(s string, f Font, width float32) *TextLines {
	k := paraKey{s, f, width}
	if t, ok := g.paraLines[k]; ok {
		return t
	}
	t := g.paragraphLines(s, f, width)
	if g.paraLines == nil || len(g.paraLines) > 4096 {
		g.paraLines = map[paraKey]*TextLines{}
	}
	g.paraLines[k] = t
	return t
}

func (g *d2d) paragraphLines(s string, f Font, width float32) *TextLines {
	if s == "" {
		return &TextLines{}
	}
	tl := g.textLayout(s, fmtKey{Font: f, wrap: true}, width, 0)
	if tl == nil {
		return &TextLines{}
	}
	return layoutLines(tl, s, utf16Index(s, len(s)))
}

// layoutKey is a text layout's text, format and box: h 0 for a wrapped
// paragraph, whose box height doesn't change it (top-aligned, no clipping,
// no trimming), so measuring and drawing share it.
type layoutKey struct {
	s    string
	k    fmtKey
	w, h float32
}

// layoutCache keeps DirectWrite text layouts between frames: shaping the
// text again for every draw (what DrawText does) was most of a frame's
// text cost. Two generations: layouts used since the last turnover stay,
// the rest are released at the next one, so what is on screen is kept
// and the cache stays bounded: layoutsMax entries or layoutUnitsMax bytes of
// text per generation. A layout holds about 22 bytes of private memory a
// character (5.5 KB for a 250-character paragraph, measured), so at most
// about 6 MB.
type layoutCache struct {
	cur, old map[layoutKey]*comObj
	units    int
}

const (
	layoutsMax     = 512
	layoutUnitsMax = 1 << 17
)

// textLayout returns the kept layout of s in format k in a w×h box (h 0:
// a wrapped paragraph), making it if needed; nil if it can't be made. The
// layout belongs to the cache: callers don't release it, nor keep it past
// the next textLayout call.
func (g *d2d) textLayout(s string, k fmtKey, w, h float32) *comObj {
	key := layoutKey{s, k, w, h}
	c := &g.layouts
	if tl := c.cur[key]; tl != nil {
		return tl
	}
	if tl := c.old[key]; tl != nil {
		delete(c.old, key)
		c.add(key, tl)
		return tl
	}
	tf, err := g.formatFor(k)
	if err != nil || s == "" || w < 0 || h < 0 {
		return nil
	}
	boxH := h
	if h == 0 {
		boxH = 1e6
	}
	u := utf16Units(s)
	var tl *comObj
	if hr(g.dwrite.call(dwCreateTextLayout, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)),
		f32(w), f32(boxH), uintptr(unsafe.Pointer(&tl))), "CreateTextLayout") != nil {
		return nil
	}
	c.add(key, tl)
	return tl
}

// add keeps tl in the current generation, turning generations over first
// if it is full.
func (c *layoutCache) add(key layoutKey, tl *comObj) {
	if c.cur == nil || len(c.cur) >= layoutsMax || c.units >= layoutUnitsMax {
		for _, old := range c.old {
			old.release()
		}
		c.old, c.cur, c.units = c.cur, map[layoutKey]*comObj{}, 0
	}
	c.cur[key] = tl
	c.units += len(key.s)
}

// free releases every kept layout.
func (c *layoutCache) free() {
	for _, m := range []map[layoutKey]*comObj{c.cur, c.old} {
		for _, tl := range m {
			tl.release()
		}
	}
	c.cur, c.old, c.units = nil, nil, 0
}

// layoutLines reads a text layout's lines and caret stops (s is its text,
// n its length in UTF-16 units).
func layoutLines(tl *comObj, s string, units int) *TextLines {
	type lineMetrics struct {
		Length, TrailingWS, NewlineLen uint32
		Height, Baseline               float32
		IsTrimmed                      int32
	}
	type clusterMetrics struct {
		Width  float32
		Length uint16
		Flags  uint16
	}
	lines := make([]lineMetrics, 64)
	var n uint32
	if r := tl.call(tlGetLineMetrics, uintptr(unsafe.Pointer(&lines[0])), uintptr(len(lines)), uintptr(unsafe.Pointer(&n))); int32(r) < 0 && int(n) > len(lines) {
		lines = make([]lineMetrics, n) // E_NOT_SUFFICIENT_BUFFER: n says how many
		tl.call(tlGetLineMetrics, uintptr(unsafe.Pointer(&lines[0])), uintptr(len(lines)), uintptr(unsafe.Pointer(&n)))
	}
	lines = lines[:min(int(n), len(lines))]
	clusters := make([]clusterMetrics, max(1, units))
	var m uint32
	tl.call(tlGetClusterMetrics, uintptr(unsafe.Pointer(&clusters[0])), uintptr(len(clusters)), uintptr(unsafe.Pointer(&m)))
	clusters = clusters[:min(int(m), len(clusters))]
	var ll, cl []int
	var lh, cw []float32
	for _, l := range lines {
		ll, lh = append(ll, int(l.Length)), append(lh, l.Height)
	}
	for _, c := range clusters {
		cl, cw = append(cl, int(c.Length)), append(cw, c.Width)
	}
	return linesFromMetrics(s, ll, lh, cl, cw)
}

// TextWidth and ParagraphHeight make the Direct2D context a Metrics.
func (g *d2d) TextWidth(s string, f Font) float32 { return g.Measure(s, f) }

// D2DMetrics returns text measurements by DirectWrite.
func D2DMetrics() (Metrics, error) {
	g, err := getD2D()
	if err != nil {
		return nil, err
	}
	return g, nil
}

// fmtKey2 is a string in a font (Measure's cache).
type fmtKey2 struct {
	s string
	f Font
}

// Measure returns the width of s in f, in pixels (kept: buttons, labels and
// fields measure their text on every frame).
func (g *d2d) Measure(s string, f Font) float32 {
	k := fmtKey2{s, f}
	if w, ok := g.widths[k]; ok {
		return w
	}
	w := g.measure(s, f)
	if g.widths == nil || len(g.widths) > 8192 {
		g.widths = map[fmtKey2]float32{}
	}
	g.widths[k] = w
	return w
}

func (g *d2d) measure(s string, f Font) float32 {
	tf, err := g.format(f)
	if err != nil || s == "" {
		return 0
	}
	u := utf16Units(s)
	var tl *comObj
	if hr(g.dwrite.call(dwCreateTextLayout, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)),
		f32(10000), f32(1000), uintptr(unsafe.Pointer(&tl))), "CreateTextLayout") != nil {
		return 0
	}
	defer tl.release()
	var m struct {
		Left, Top, Width, WidthTrailing, Height, LayoutW, LayoutH float32
		MaxBidi, Lines                                            uint32
	}
	tl.call(tlGetMetrics, uintptr(unsafe.Pointer(&m)))
	return m.WidthTrailing
}

// Surface is a premultiplied BGRA bitmap with a memory DC.
type Surface struct {
	W, H int32
	dc   uintptr
	bmp  uintptr
	old  uintptr
	Bits []byte
}

// NewSurface allocates a w×h surface.
func NewSurface(w, h int32) (*Surface, error) {
	bi := bitmapInfoHeader{Width: w, Height: -h, Planes: 1, BitCount: 32}
	bi.Size = uint32(unsafe.Sizeof(bi))
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return nil, errors.New("CreateDIBSection failed")
	}
	dc, _, _ := procCreateCompatDC.Call(0)
	old, _, _ := procSelectObject.Call(dc, bmp)
	return &Surface{W: w, H: h, dc: dc, bmp: bmp, old: old, Bits: unsafe.Slice((*byte)(bits), int(w*h*4))}, nil
}

// Free releases it.
func (s *Surface) Free() {
	if s == nil || s.dc == 0 {
		return
	}
	procSelectObject.Call(s.dc, s.old)
	procDeleteObject.Call(s.bmp)
	procDeleteDC.Call(s.dc)
	s.dc = 0
}

// HwndTarget owns a hardware-accelerated ID2D1HwndRenderTarget (with automatic
// WARP fallback) and its device-dependent resources (brush, cached bitmaps)
// for one opaque Win32 window. UI thread only.
type HwndTarget struct {
	hwnd    uintptr
	w, h    uint32
	rt      *comObj
	brush   *comObj
	bitmaps map[string]cachedBitmap
	masks   map[shapeKey]shapeMask
	// layer holds the last full frame while live regions are on screen
	// (BeginLayer): a compatible render target, sharing rt's resources,
	// and a brush that fills with its bitmap.
	layer, layerBrush *comObj
	layerW, layerH    uint32
}

// ready reports whether the render target has been created.
func (t *HwndTarget) ready() bool { return t != nil && t.rt != nil }

// Free releases the render target and all device-dependent resources.
func (t *HwndTarget) Free() {
	if t == nil {
		return
	}
	for k, b := range t.bitmaps {
		if b.bmp != nil {
			b.bmp.release()
		}
		delete(t.bitmaps, k)
	}
	freeMasks(t.masks)
	t.FreeLayer()
	t.brush.release()
	t.brush = nil
	t.rt.release()
	t.rt = nil
	t.w, t.h = 0, 0
}

// Begin creates or resizes the hardware render target for (w, h) device pixels,
// starts drawing, and clears to bg.
func (t *HwndTarget) Begin(hwnd uintptr, w, h int32, bg ColorF) (*Painter, error) {
	if hwnd == 0 || w <= 0 || h <= 0 {
		return nil, errors.New("invalid window target size")
	}
	g, err := getD2D()
	if err != nil {
		return nil, err
	}
	uw, uh := uint32(w), uint32(h)
	if t.rt != nil && t.hwnd != hwnd {
		t.Free()
	}
	if t.rt == nil {
		props := struct {
			Type        uint32
			Format      uint32
			AlphaMode   uint32
			DpiX, DpiY  float32
			Usage, MinL uint32
		}{
			Type:      d2dRenderTargetDefault,
			Format:    dxgiFormatB8G8R8A8UNorm,
			AlphaMode: d2dAlphaModeIgnore,
			DpiX:      96,
			DpiY:      96,
		}
		hwndProps := struct {
			Hwnd           uintptr
			Width, Height  uint32
			PresentOptions uint32
		}{
			Hwnd:           hwnd,
			Width:          uw,
			Height:         uh,
			PresentOptions: d2dPresentImmediately,
		}
		var rt *comObj
		if err := hr(g.factory.call(factoryCreateHwndRenderTgt,
			uintptr(unsafe.Pointer(&props)),
			uintptr(unsafe.Pointer(&hwndProps)),
			uintptr(unsafe.Pointer(&rt))), "CreateHwndRenderTarget"); err != nil {
			return nil, err
		}
		rt.call(rtSetTextAntialiasMode, d2dTextAntialiasGrayscale)
		black := ColorF{0, 0, 0, 1}
		var brush *comObj
		if err := hr(rt.call(rtCreateSolidColorBrush, uintptr(unsafe.Pointer(&black)), 0, uintptr(unsafe.Pointer(&brush))), "CreateSolidColorBrush"); err != nil {
			rt.release()
			return nil, err
		}
		t.hwnd, t.rt, t.brush, t.w, t.h = hwnd, rt, brush, uw, uh
	} else if t.w != uw || t.h != uh {
		sz := struct{ W, H uint32 }{uw, uh}
		r := t.rt.call(hwndrtResize, uintptr(unsafe.Pointer(&sz)))
		if uint32(r) == d2dErrRecreateTarget {
			t.Free()
			return nil, ErrRecreateTarget
		}
		if err := hr(r, "Resize"); err != nil {
			return nil, err
		}
		t.w, t.h = uw, uh
	}
	t.rt.call(rtBeginDraw)
	t.rt.call(rtClear, uintptr(unsafe.Pointer(&bg)))
	return &Painter{g: g, rt: t.rt, brushObj: t.brush, bitmaps: &t.bitmaps, masks: &t.masks}, nil
}

// FreeLayer releases the layer (no live regions on screen any more).
func (t *HwndTarget) FreeLayer() {
	t.layerBrush.release()
	t.layer.release()
	t.layer, t.layerBrush, t.layerW, t.layerH = nil, nil, 0, 0
}

// BeginLayer starts drawing a full frame into the layer, made or remade at
// the target's size, cleared to bg. After its End, DrawLayer puts it on the
// window. The target must have been begun at this size before (Begin).
func (t *HwndTarget) BeginLayer(bg ColorF) (*Painter, error) {
	if !t.ready() {
		return nil, errors.New("hardware render target not ready")
	}
	g, err := getD2D()
	if err != nil {
		return nil, err
	}
	if t.layer != nil && (t.layerW != t.w || t.layerH != t.h) {
		t.FreeLayer()
	}
	if t.layer == nil {
		size := struct{ W, H float32 }{float32(t.w), float32(t.h)}
		px := struct{ W, H uint32 }{t.w, t.h}
		var layer *comObj
		if err := hr(t.rt.call(rtCreateCompatRenderTarget, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&px)), 0, 0, uintptr(unsafe.Pointer(&layer))), "CreateCompatibleRenderTarget"); err != nil {
			return nil, err
		}
		layer.call(rtSetTextAntialiasMode, d2dTextAntialiasGrayscale)
		var bmp *comObj
		if err := hr(layer.call(bmprtGetBitmap, uintptr(unsafe.Pointer(&bmp))), "GetBitmap"); err != nil {
			layer.release()
			return nil, err
		}
		bbp := struct{ ExtendX, ExtendY, Interp uint32 }{0, 0, 0} // clamp, nearest: copied 1:1
		bp := struct {
			Opacity float32
			M       [6]float32
		}{1, [6]float32{1, 0, 0, 1, 0, 0}}
		var brush *comObj
		err := hr(t.rt.call(rtCreateBitmapBrush, uintptr(unsafe.Pointer(bmp)), uintptr(unsafe.Pointer(&bbp)), uintptr(unsafe.Pointer(&bp)), uintptr(unsafe.Pointer(&brush))), "CreateBitmapBrush")
		bmp.release() // the brush holds it
		if err != nil {
			layer.release()
			return nil, err
		}
		t.layer, t.layerBrush, t.layerW, t.layerH = layer, brush, t.w, t.h
	}
	t.layer.call(rtBeginDraw)
	t.layer.call(rtClear, uintptr(unsafe.Pointer(&bg)))
	// Resources made by a compatible target's parent work on it, and the
	// other way round: brush, bitmaps and masks are shared with the window's.
	return &Painter{g: g, rt: t.layer, brushObj: t.brush, bitmaps: &t.bitmaps, masks: &t.masks}, nil
}

// DrawLayer fills the window's target (between Begin and End) with the
// layer's last frame.
func (p *Painter) DrawLayer(t *HwndTarget) {
	if t.layerBrush != nil {
		r := RectF{0, 0, float32(t.layerW), float32(t.layerH)}
		p.rt.call(rtFillRectangle, uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(t.layerBrush)))
	}
}

// CaptureBrush renders draw onto a GPU-backed offscreen ID2D1BitmapRenderTarget
// matching t's current size and returns an ID2D1BitmapBrush for compositing
// (used for the circular theme ripple transition). Caller must release the
// returned brush.
func (t *HwndTarget) CaptureBrush(draw func(*Painter), bg ColorF) (*comObj, error) {
	if !t.ready() {
		return nil, errors.New("hardware render target not ready")
	}
	g, err := getD2D()
	if err != nil {
		return nil, err
	}
	var compat *comObj
	if err := hr(t.rt.call(rtCreateCompatRenderTarget, 0, 0, 0, 0, uintptr(unsafe.Pointer(&compat))), "CreateCompatibleRenderTarget"); err != nil {
		return nil, err
	}
	defer compat.release()

	compat.call(rtSetTextAntialiasMode, d2dTextAntialiasGrayscale)
	black := ColorF{0, 0, 0, 1}
	var solid *comObj
	if err := hr(compat.call(rtCreateSolidColorBrush, uintptr(unsafe.Pointer(&black)), 0, uintptr(unsafe.Pointer(&solid))), "CreateSolidColorBrush"); err != nil {
		return nil, err
	}
	defer solid.release()

	var bmps map[string]cachedBitmap
	defer func() {
		for _, b := range bmps {
			if b.bmp != nil {
				b.bmp.release()
			}
		}
	}()

	compat.call(rtBeginDraw)
	compat.call(rtClear, uintptr(unsafe.Pointer(&bg)))
	p := &Painter{g: g, rt: compat, brushObj: solid, bitmaps: &bmps}
	draw(p)
	if err := p.End(); err != nil {
		return nil, err
	}

	var bmp *comObj
	if err := hr(compat.call(bmprtGetBitmap, uintptr(unsafe.Pointer(&bmp))), "GetBitmap"); err != nil {
		return nil, err
	}
	defer bmp.release()

	bbp := struct{ ExtendX, ExtendY, Interp uint32 }{0, 0, 0} // clamp, nearest 1:1
	bp := struct {
		Opacity float32
		M       [6]float32
	}{1, [6]float32{1, 0, 0, 1, 0, 0}}
	var brush *comObj
	if err := hr(t.rt.call(rtCreateBitmapBrush, uintptr(unsafe.Pointer(bmp)), uintptr(unsafe.Pointer(&bbp)), uintptr(unsafe.Pointer(&bp)), uintptr(unsafe.Pointer(&brush))), "CreateBitmapBrush"); err != nil {
		return nil, err
	}
	return brush, nil
}

// FillBrush fills r with a pre-created Direct2D brush (e.g. a snapshot bitmap brush).
func (p *Painter) FillBrush(r RectF, brush *comObj) {
	if brush != nil {
		p.rt.call(rtFillRectangle, uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(brush)))
	}
}

// FillEllipseBrush fills a circle/ellipse with a pre-created Direct2D brush.
func (p *Painter) FillEllipseBrush(cx, cy, rx, ry float32, brush *comObj) {
	if brush != nil && rx > 0 && ry > 0 {
		e := struct{ X, Y, RX, RY float32 }{cx, cy, rx, ry}
		p.rt.call(rtFillEllipse, uintptr(unsafe.Pointer(&e)), uintptr(unsafe.Pointer(brush)))
	}
}

// Painter draws on a render target (either a software Surface or a hardware
// HwndTarget) between Begin and End.
type Painter struct {
	g        *d2d
	rt       *comObj
	brushObj *comObj
	bitmaps  *map[string]cachedBitmap
	masks    *map[shapeKey]shapeMask // nil: FillShape draws polygons each time
}

// Begin binds the software render target to s and clears it to transparent.
func Begin(s *Surface) (*Painter, error) { return BeginWith(s, ColorF{}) }

// BeginWith binds the software render target to s and clears it to bg.
func BeginWith(s *Surface, bg ColorF) (*Painter, error) {
	g, err := getD2D()
	if err != nil {
		return nil, err
	}
	r := struct{ L, T, R, B int32 }{0, 0, s.W, s.H}
	if err := hr(g.rt.call(dcrtBindDC, s.dc, uintptr(unsafe.Pointer(&r))), "BindDC"); err != nil {
		return nil, err
	}
	g.rt.call(rtBeginDraw)
	g.rt.call(rtClear, uintptr(unsafe.Pointer(&bg)))
	return &Painter{g: g, rt: g.rt, brushObj: g.brush, bitmaps: &g.bitmaps, masks: &g.masks}, nil
}

// End finishes drawing. Returns ErrRecreateTarget on device loss.
func (p *Painter) End() error {
	r := p.rt.call(rtEndDraw, 0, 0)
	if uint32(r) == d2dErrRecreateTarget {
		return ErrRecreateTarget
	}
	return hr(r, "EndDraw")
}

func (p *Painter) brush(c ColorF) uintptr {
	p.brushObj.call(brushSetColor, uintptr(unsafe.Pointer(&c)))
	return uintptr(unsafe.Pointer(p.brushObj))
}

// RoundRect fills a rounded rectangle.
func (p *Painter) RoundRect(r RectF, radius float32, c ColorF) {
	rr := struct {
		RectF
		RX, RY float32
	}{r, radius, radius}
	p.rt.call(rtFillRoundedRectangle, uintptr(unsafe.Pointer(&rr)), p.brush(c))
}

// Circle fills a circle.
func (p *Painter) Circle(cx, cy, r float32, c ColorF) {
	e := struct{ X, Y, RX, RY float32 }{cx, cy, r, r}
	p.rt.call(rtFillEllipse, uintptr(unsafe.Pointer(&e)), p.brush(c))
}

// Text draws s in r: one line, centred vertically, clipped to r. It draws
// a kept layout for r's size (what DrawText makes and throws away).
func (p *Painter) Text(s string, r RectF, f Font, c ColorF) {
	if s == "" {
		return
	}
	if r.H() > 0 { // (h 0 would mean a paragraph's box)
		if tl := p.g.textLayout(s, fmtKey{Font: f}, r.W(), r.H()); tl != nil {
			p.rt.call(rtDrawTextLayout, pt(r.L, r.T), uintptr(unsafe.Pointer(tl)), p.brush(c), 2 /* clip */)
			return
		}
	}
	tf, err := p.g.format(f)
	if err != nil {
		return
	}
	u := utf16Units(s)
	p.rt.call(rtDrawText, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)),
		uintptr(unsafe.Pointer(&r)), p.brush(c), 2 /* clip */, 0)
}

// Paragraph draws s wrapped to r's width, from r's top (a kept layout,
// shared with ParagraphHeight and ParagraphLines).
func (p *Painter) Paragraph(s string, r RectF, f Font, c ColorF) {
	if s == "" {
		return
	}
	if tl := p.g.textLayout(s, fmtKey{Font: f, wrap: true}, r.W(), 0); tl != nil {
		p.rt.call(rtDrawTextLayout, pt(r.L, r.T), uintptr(unsafe.Pointer(tl)), p.brush(c), 0)
		return
	}
	tf, err := p.g.formatFor(fmtKey{Font: f, wrap: true})
	if err != nil {
		return
	}
	u := utf16Units(s)
	p.rt.call(rtDrawText, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)),
		uintptr(unsafe.Pointer(&r)), p.brush(c), 0, 0)
}

// MarkedParagraph draws s wrapped like Paragraph, with marked parts in
// their own colours: a DirectWrite text layout with a brush (and an
// underline) per range, drawn with DrawTextLayout.
func (p *Painter) MarkedParagraph(s string, r RectF, f Font, c ColorF, marks []TextMark) {
	if len(marks) == 0 {
		p.Paragraph(s, r, f, c)
		return
	}
	tf, err := p.g.formatFor(fmtKey{Font: f, wrap: true})
	if err != nil || s == "" {
		return
	}
	u := utf16Units(s)
	var tl *comObj
	if hr(p.g.dwrite.call(dwCreateTextLayout, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)),
		f32(r.W()), f32(max(r.H(), 1)), uintptr(unsafe.Pointer(&tl))), "CreateTextLayout") != nil {
		return
	}
	defer tl.release()
	for _, m := range marks {
		from, to := utf16Index(s, m.From), utf16Index(s, m.To)
		if to <= from {
			continue
		}
		rng := uintptr(uint32(from)) | uintptr(uint32(to-from))<<32 // DWRITE_TEXT_RANGE, by value
		var b *comObj
		col := m.Color
		if hr(p.rt.call(rtCreateSolidColorBrush, uintptr(unsafe.Pointer(&col)), 0, uintptr(unsafe.Pointer(&b))), "CreateSolidColorBrush") != nil {
			continue
		}
		tl.call(tlSetDrawingEffect, uintptr(unsafe.Pointer(b)), rng) // the layout keeps its own reference
		b.release()
		if m.Underline {
			tl.call(tlSetUnderline, 1, rng)
		}
	}
	p.rt.call(rtDrawTextLayout, pt(r.L, r.T), uintptr(unsafe.Pointer(tl)), p.brush(c), 0)
}

// utf16Units encodes s as UTF-16 code units with a trailing NUL (like
// windows.UTF16FromString, but never failing on embedded NUL bytes).
func utf16Units(s string) []uint16 {
	u := utf16.Encode([]rune(s))
	return append(u, 0)
}

// utf16Index is byte offset i of s in UTF-16 code units (DirectWrite's).
func utf16Index(s string, i int) int {
	n := 0
	for _, r := range s[:max(0, min(i, len(s)))] {
		n++
		if r >= 0x10000 {
			n++
		}
	}
	return n
}

// PushClip limits drawing to r until PopClip.
func (p *Painter) PushClip(r RectF) {
	p.rt.call(rtPushAxisAlignedClip, uintptr(unsafe.Pointer(&r)), 0)
}

// PopClip ends the last PushClip.
func (p *Painter) PopClip() { p.rt.call(rtPopAxisAlignedClip) }

// Polygons fills closed polygons (non-zero winding).
func (p *Painter) Polygons(polys [][]PointF, c ColorF) {
	fillPolygons(p.g, p.rt, polys, p.brush(c))
}

// fillPolygons fills polys on rt with brush (a new path geometry, which
// Direct2D tessellates on the CPU each time it is drawn).
func fillPolygons(g *d2d, rt *comObj, polys [][]PointF, brush uintptr) {
	var path *comObj
	if hr(g.factory.call(factoryCreatePathGeometry, uintptr(unsafe.Pointer(&path))), "CreatePathGeometry") != nil {
		return
	}
	defer path.release()
	var sink *comObj
	if hr(path.call(pathOpen, uintptr(unsafe.Pointer(&sink))), "Open") != nil {
		return
	}
	sink.call(sinkSetFillMode, 1) // winding
	for _, poly := range polys {
		if len(poly) < 3 {
			continue
		}
		sink.call(sinkBeginFigure, pt(poly[0].X, poly[0].Y), 0)
		rest := poly[1:]
		sink.call(sinkAddLines, uintptr(unsafe.Pointer(&rest[0])), uintptr(len(rest)))
		sink.call(sinkEndFigure, 1)
	}
	sink.call(sinkClose)
	sink.release()
	rt.call(rtFillGeometry, uintptr(unsafe.Pointer(path)), brush, 0)
}

// shapeKey names a filled shape at a size (an icon), and where it sits
// within a pixel (its coverage differs with the fraction).
type shapeKey struct {
	name   string
	size   float32
	fx, fy float32
}

// shapeMask is a shape's coverage: a premultiplied white bitmap whose top
// left goes ox, oy pixels from the shape's origin.
type shapeMask struct {
	bmp          *comObj
	ox, oy, w, h int32
}

func freeMasks(m map[shapeKey]shapeMask) {
	for k, v := range m {
		v.bmp.release()
		delete(m, k)
	}
}

// FillShape fills polys (given relative to (0, 0)) placed at (x, y) in c,
// as Polygons would. Their coverage is drawn once into a bitmap kept on the
// render target under name and size, then tinted into place with
// FillOpacityMask: Direct2D's hardware target tessellates a path geometry
// on the CPU every time it is drawn, about 0.4 ms an icon
// (docs/research/window-rendering.md), a cached mask costs a bitmap draw.
// The mask is rendered by the same target's compatible target, so its
// anti-aliasing is the same as drawing the polygons directly.
func (p *Painter) FillShape(name string, size float32, polys func() [][]PointF, x, y float32, c ColorF) {
	ix, iy := float32(math.Floor(float64(x))), float32(math.Floor(float64(y)))
	k := shapeKey{name, size, x - ix, y - iy}
	m, ok := p.shapeMask(k, polys)
	if !ok {
		p.Polygons(translatePolygons(polys(), x, y), c)
		return
	}
	if m.bmp == nil {
		return // nothing to fill
	}
	dst := RectF{ix + float32(m.ox), iy + float32(m.oy), ix + float32(m.ox+m.w), iy + float32(m.oy+m.h)}
	src := RectF{0, 0, float32(m.w), float32(m.h)}
	p.rt.call(rtSetAntialiasMode, 1) // aliased, as FillOpacityMask requires
	p.rt.call(rtFillOpacityMask, uintptr(unsafe.Pointer(m.bmp)), p.brush(c), 0, uintptr(unsafe.Pointer(&dst)), uintptr(unsafe.Pointer(&src)))
	p.rt.call(rtSetAntialiasMode, 0) // per primitive, the default
}

// shapeMask returns k's cached coverage, making it on first use (ok false:
// no cache on this painter, or it couldn't be made).
func (p *Painter) shapeMask(k shapeKey, polys func() [][]PointF) (shapeMask, bool) {
	if p.masks == nil {
		return shapeMask{}, false
	}
	if m, ok := (*p.masks)[k]; ok {
		return m, true
	}
	pp := polys()
	minX, minY, maxX, maxY := float32(math.MaxFloat32), float32(math.MaxFloat32), float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for _, poly := range pp {
		for _, v := range poly {
			minX, minY, maxX, maxY = min(minX, v.X), min(minY, v.Y), max(maxX, v.X), max(maxY, v.Y)
		}
	}
	if *p.masks == nil || len(*p.masks) >= 512 { // sizes come and go with DPI and zoom
		if *p.masks != nil {
			freeMasks(*p.masks)
		}
		*p.masks = map[shapeKey]shapeMask{}
	}
	if minX > maxX {
		(*p.masks)[k] = shapeMask{}
		return shapeMask{}, true
	}
	// A pixel of room on every side for the anti-aliased edge.
	ox := int32(math.Floor(float64(minX+k.fx))) - 1
	oy := int32(math.Floor(float64(minY+k.fy))) - 1
	w := int32(math.Ceil(float64(maxX+k.fx))) + 1 - ox
	h := int32(math.Ceil(float64(maxY+k.fy))) + 1 - oy
	bmp, err := p.renderMask(translatePolygons(pp, k.fx-float32(ox), k.fy-float32(oy)), w, h)
	if err != nil {
		return shapeMask{}, false
	}
	m := shapeMask{bmp: bmp, ox: ox, oy: oy, w: w, h: h}
	(*p.masks)[k] = m
	return m, true
}

// renderMask fills polys in opaque white on a w×h premultiplied bitmap
// compatible with p's target.
func (p *Painter) renderMask(polys [][]PointF, w, h int32) (*comObj, error) {
	size := struct{ W, H float32 }{float32(w), float32(h)}
	px := struct{ W, H uint32 }{uint32(w), uint32(h)}
	format := struct{ Format, Alpha uint32 }{dxgiFormatB8G8R8A8UNorm, d2dAlphaModePremultiplied}
	var compat *comObj
	if err := hr(p.rt.call(rtCreateCompatRenderTarget, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&px)), uintptr(unsafe.Pointer(&format)), 0, uintptr(unsafe.Pointer(&compat))), "CreateCompatibleRenderTarget"); err != nil {
		return nil, err
	}
	defer compat.release()
	white := ColorF{1, 1, 1, 1}
	var brush *comObj
	if err := hr(compat.call(rtCreateSolidColorBrush, uintptr(unsafe.Pointer(&white)), 0, uintptr(unsafe.Pointer(&brush))), "CreateSolidColorBrush"); err != nil {
		return nil, err
	}
	defer brush.release()
	compat.call(rtBeginDraw)
	clearTo := ColorF{}
	compat.call(rtClear, uintptr(unsafe.Pointer(&clearTo)))
	fillPolygons(p.g, compat, polys, uintptr(unsafe.Pointer(brush)))
	if err := hr(compat.call(rtEndDraw, 0, 0), "EndDraw"); err != nil {
		return nil, err
	}
	var bmp *comObj
	if err := hr(compat.call(bmprtGetBitmap, uintptr(unsafe.Pointer(&bmp))), "GetBitmap"); err != nil {
		return nil, err
	}
	return bmp, nil
}

// NotchShape fills a top-attached notch blob spanning [l, r] × [t, b] with
// rounded bottom corners of radius bottomR and concave top flares of radius
// flareR curving smoothly outward along the top edge y = t.
func (p *Painter) NotchShape(l, t, r, b, bottomR, flareR float32, c ColorF) {
	w, h := r-l, b-t
	if w <= 0 || h <= 0 {
		return
	}
	br := max(0, min(bottomR, min(w/2, h)))
	fr := max(0, min(flareR, h-br))
	var path *comObj
	if hr(p.g.factory.call(factoryCreatePathGeometry, uintptr(unsafe.Pointer(&path))), "CreatePathGeometry") != nil {
		return
	}
	defer path.release()
	var sink *comObj
	if hr(path.call(pathOpen, uintptr(unsafe.Pointer(&sink))), "Open") != nil {
		return
	}
	addArc := func(x, y, rad float32, clockwise bool) {
		dir := uint32(0) // D2D1_SWEEP_DIRECTION_COUNTER_CLOCKWISE
		if clockwise {
			dir = 1
		}
		seg := struct {
			X, Y, W, H, Rot float32
			Dir, Size       uint32
		}{x, y, rad, rad, 0, dir, 0}
		sink.call(sinkAddArc, uintptr(unsafe.Pointer(&seg)))
	}
	sink.call(sinkSetFillMode, 1) // winding
	sink.call(sinkBeginFigure, pt(l-fr, t), 0)
	if fr > 0 {
		addArc(l, t+fr, fr, true) // top-left concave flare
	}
	if b-br > t+fr {
		sink.call(sinkAddLine, pt(l, b-br))
	}
	if br > 0 {
		addArc(l+br, b, br, false) // bottom-left convex corner
	}
	if r-br > l+br {
		sink.call(sinkAddLine, pt(r-br, b))
	}
	if br > 0 {
		addArc(r, b-br, br, false) // bottom-right convex corner
	}
	if b-br > t+fr {
		sink.call(sinkAddLine, pt(r, t+fr))
	}
	if fr > 0 {
		addArc(r+fr, t, fr, true) // top-right concave flare
	}
	sink.call(sinkEndFigure, 1) // closes along top edge y = t
	sink.call(sinkClose)
	sink.release()
	p.rt.call(rtFillGeometry, uintptr(unsafe.Pointer(path)), p.brush(c), 0)
}

// Arc fills a ring segment around (cx, cy) between radii inner and outer,
// clockwise from angle a0 to a1 (radians from twelve o'clock). A full turn
// draws a whole ring.
func (p *Painter) Arc(cx, cy, inner, outer, a0, a1 float32, c ColorF) {
	if a1-a0 >= 2*math.Pi-1e-3 {
		// Two half rings: one arc can't close on itself.
		p.Arc(cx, cy, inner, outer, a0, a0+math.Pi, c)
		p.Arc(cx, cy, inner, outer, a0+math.Pi, a0+2*math.Pi, c)
		return
	}
	if a1 <= a0 {
		return
	}
	var path *comObj
	if hr(p.g.factory.call(factoryCreatePathGeometry, uintptr(unsafe.Pointer(&path))), "CreatePathGeometry") != nil {
		return
	}
	defer path.release()
	var sink *comObj
	if hr(path.call(pathOpen, uintptr(unsafe.Pointer(&sink))), "Open") != nil {
		return
	}
	at := func(r, a float32) (float32, float32) {
		return cx + r*float32(math.Sin(float64(a))), cy - r*float32(math.Cos(float64(a)))
	}
	large := uint32(0)
	if a1-a0 > math.Pi {
		large = 1
	}
	arc := func(r, a float32, clockwise bool) {
		x, y := at(r, a)
		dir := uint32(0) // D2D1_SWEEP_DIRECTION_COUNTER_CLOCKWISE
		if clockwise {
			dir = 1
		}
		seg := struct {
			X, Y, W, H, Rot float32
			Dir, Size       uint32
		}{x, y, r, r, 0, dir, large}
		sink.call(sinkAddArc, uintptr(unsafe.Pointer(&seg)))
	}
	sink.call(sinkSetFillMode, 1) // winding
	sx, sy := at(outer, a0)
	sink.call(sinkBeginFigure, pt(sx, sy), 0) // filled
	arc(outer, a1, true)
	ix, iy := at(inner, a1)
	sink.call(sinkAddLine, pt(ix, iy))
	arc(inner, a0, false)
	sink.call(sinkEndFigure, 1) // closed
	sink.call(sinkClose)
	sink.release()
	p.rt.call(rtFillGeometry, uintptr(unsafe.Pointer(path)), p.brush(c), 0)
}

// Bitmap draws a cached premultiplied BGRA picture (see Canvas.Bitmap): a
// Direct2D bitmap made once per key, filled into its rectangle through a
// bitmap brush that carries the position and opacity.
func (p *Painter) Bitmap(key string, x, y float32, w, h int, opacity float32, pixels func() []byte) {
	p.drawBitmap(key, RectF{x, y, x + float32(w), y + float32(h)}, w, h, opacity, 0, pixels)
}

// ScaledBitmap draws a cached srcW×srcH premultiplied BGRA picture scaled into
// dst with hardware bilinear interpolation (D2D1_BITMAP_INTERPOLATION_MODE_LINEAR).
func (p *Painter) ScaledBitmap(key string, dst RectF, srcW, srcH int, opacity float32, pixels func() []byte) {
	p.drawBitmap(key, dst, srcW, srcH, opacity, 1, pixels)
}

func (p *Painter) drawBitmap(key string, dst RectF, srcW, srcH int, opacity float32, interp uint32, pixels func() []byte) {
	if srcW <= 0 || srcH <= 0 || dst.W() <= 0 || dst.H() <= 0 || opacity <= 0 {
		return
	}
	bmps := *p.bitmaps
	entry, ok := bmps[key]
	if ok && (entry.bmp == nil || entry.w != srcW || entry.h != srcH) {
		if entry.bmp != nil {
			entry.bmp.release()
		}
		delete(bmps, key)
		ok = false
	}
	bmp := entry.bmp
	if !ok {
		pix := pixels()
		if len(pix) < 4*srcW*srcH {
			return
		}
		if len(bmps) >= 128 { // keep gallery thumbnails and UI bitmaps warm across repaints
			for k, b := range bmps {
				if b.bmp != nil {
					b.bmp.release()
				}
				delete(bmps, k)
			}
		}
		props := struct {
			Format, Alpha uint32
			DpiX, DpiY    float32
		}{dxgiFormatB8G8R8A8UNorm, d2dAlphaModePremultiplied, 96, 96}
		size := uintptr(uint32(srcW)) | uintptr(uint32(srcH))<<32 // D2D1_SIZE_U, by value in one register
		if hr(p.rt.call(rtCreateBitmap, size, uintptr(unsafe.Pointer(&pix[0])), uintptr(4*srcW), uintptr(unsafe.Pointer(&props)), uintptr(unsafe.Pointer(&bmp))), "CreateBitmap") != nil {
			return
		}
		if bmps == nil {
			bmps = map[string]cachedBitmap{}
			*p.bitmaps = bmps
		}
		bmps[key] = cachedBitmap{bmp: bmp, w: srcW, h: srcH}
	}
	bbp := struct{ ExtendX, ExtendY, Interp uint32 }{0, 0, interp} // clamp
	bp := struct {
		Opacity float32
		M       [6]float32
	}{opacity, [6]float32{dst.W() / float32(srcW), 0, 0, dst.H() / float32(srcH), dst.L, dst.T}}
	var brush *comObj
	if hr(p.rt.call(rtCreateBitmapBrush, uintptr(unsafe.Pointer(bmp)), uintptr(unsafe.Pointer(&bbp)), uintptr(unsafe.Pointer(&bp)), uintptr(unsafe.Pointer(&brush))), "CreateBitmapBrush") != nil {
		return
	}
	p.rt.call(rtFillRectangle, uintptr(unsafe.Pointer(&dst)), uintptr(unsafe.Pointer(brush)))
	brush.release()
}

// Measure returns the width of s in f (render thread only).
func Measure(s string, f Font) float32 {
	g, err := getD2D()
	if err != nil {
		return 0
	}
	return g.Measure(s, f)
}

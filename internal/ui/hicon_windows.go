package ui

import (
	"image"
	"image/color"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

// newIcon turns an RGBA image into an HICON with per-pixel alpha: a 32-bit
// top-down DIB in BGRA (straight alpha, as icons take it) and an empty mask.
// The caller destroys it with procDestroyIcon.
func newIcon(img *image.RGBA) uintptr {
	return newCursorOrIcon(img, true, 0, 0)
}

func newCursorOrIcon(img *image.RGBA, isIcon bool, hotX, hotY uint32) uintptr {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	bi := bitmapInfoHeader{Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	bi.Size = uint32(unsafe.Sizeof(bi))
	var bits unsafe.Pointer
	clr, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if clr == 0 || bits == nil {
		return 0
	}
	dst := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < w*h; i++ {
		p := img.Pix[i*4 : i*4+4]
		dst[i*4+0], dst[i*4+1], dst[i*4+2], dst[i*4+3] = p[2], p[1], p[0], p[3]
	}
	mask, _, _ := procCreateBitmap.Call(uintptr(w), uintptr(h), 1, 1, 0)
	var fIcon int32
	if isIcon {
		fIcon = 1
	}
	ii := iconInfo{FIcon: fIcon, XHotspot: hotX, YHotspot: hotY, HbmMask: mask, HbmColor: clr}
	handle, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	procDeleteObject.Call(clr)
	procDeleteObject.Call(mask)
	return handle
}

var (
	grabCursorOnce   sync.Once
	grabCursorHandle uintptr
)

// grabCursor returns a cached closed-hand grabbing cursor for click-and-drag panning.
func grabCursor() uintptr {
	grabCursorOnce.Do(func() {
		const size = 32
		art := []string{
			"...##.##.##....",
			"..#WW#WW#WW#...",
			".##WW#WW#WW##..",
			"#WW#WW#WW#WW#..",
			"#WW#WWWWWWWW#..",
			"#WWWWWWWWWWW#..",
			".#WWWWWWWWWW#..",
			".#WWWWWWWWWW#..",
			"..#WWWWWWWW#...",
			"..#WWWWWWWW#...",
			"...#WWWWWW#....",
			"...#WWWWWW#....",
			"....######.....",
		}
		img := image.NewRGBA(image.Rect(0, 0, size, size))
		ox, oy := 9, 9
		for y, row := range art {
			for x := 0; x < len(row); x++ {
				switch row[x] {
				case '#':
					img.SetRGBA(ox+x, oy+y, color.RGBA{0, 0, 0, 255})
				case 'W':
					img.SetRGBA(ox+x, oy+y, color.RGBA{255, 255, 255, 255})
				}
			}
		}
		grabCursorHandle = newCursorOrIcon(img, false, 16, 16)
		if grabCursorHandle == 0 {
			grabCursorHandle, _, _ = procLoadCursorW.Call(0, idcSizeAll)
		}
	})
	return grabCursorHandle
}

// trayIconSize is the small-icon size for the current DPI.
func trayIconSize() int {
	n, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	if n == 0 {
		return 16
	}
	return int(n)
}

// lightTaskbar reports whether the taskbar uses the light theme.
func lightTaskbar() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("SystemUsesLightTheme")
	return err == nil && v == 1
}

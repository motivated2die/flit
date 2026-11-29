package ui

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")
	procGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	procGlobalLock       = kernel32.NewProc("GlobalLock")
	procGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	procGlobalFree       = kernel32.NewProc("GlobalFree")
	procGlobalSize       = kernel32.NewProc("GlobalSize")
	procDragAcceptFiles  = shell32.NewProc("DragAcceptFiles")
	procDragQueryFileW   = shell32.NewProc("DragQueryFileW")
	procDragFinish       = shell32.NewProc("DragFinish")
)

// SetClipboard puts text on the clipboard (CF_UNICODETEXT). Another app
// holding the clipboard is waited for briefly.
func SetClipboard(owner uintptr, text string) error {
	const cfUnicodeText, gmemMoveable = 13, 0x0002
	u, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	opened := false
	for i := 0; i < 10; i++ {
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			opened = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !opened {
		return errors.New("the clipboard is busy")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return errors.New("GlobalAlloc failed")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return errors.New("GlobalLock failed")
	}
	copy(unsafe.Slice((*uint16)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), len(u)), u) // memory Windows allocated
	procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return errors.New("SetClipboardData failed")
	}
	return nil // the clipboard owns h now
}

var procGetClipboardData = user32.NewProc("GetClipboardData")

// ClipboardText reads text from the clipboard ("" if there is none).
func ClipboardText(owner uintptr) string {
	const cfUnicodeText = 13
	if r, _, _ := procOpenClipboard.Call(owner); r == 0 {
		return ""
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)
	return windows.UTF16PtrToString((*uint16)(*(*unsafe.Pointer)(unsafe.Pointer(&p)))) // memory Windows owns
}

var procRegisterClipboardFormatW = user32.NewProc("RegisterClipboardFormatW")

// SetClipboardRich puts text on the clipboard as Unicode text and, when
// fragment isn't empty, also as HTML ("HTML Format"), so apps that take
// formatting (Outlook, OneNote, Word) paste headings and lists.
func SetClipboardRich(owner uintptr, text, fragment string) error {
	if fragment == "" {
		return SetClipboard(owner, text)
	}
	if err := SetClipboard(owner, text); err != nil {
		return err
	}
	name, _ := windows.UTF16PtrFromString("HTML Format")
	cf, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(name)))
	if cf == 0 {
		return nil // the text is there
	}
	if r, _, _ := procOpenClipboard.Call(owner); r == 0 {
		return nil
	}
	defer procCloseClipboard.Call()
	b := []byte(cfHTML(fragment))
	h, _, _ := procGlobalAlloc.Call(0x0002, uintptr(len(b)+1))
	if h == 0 {
		return nil
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return nil
	}
	copy(unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), len(b)+1), append(b, 0))
	procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(cf, h); r == 0 {
		procGlobalFree.Call(h)
	}
	return nil
}

// SetClipboardImage writes img to the Windows clipboard in standard portable
// formats ("PNG" and CF_DIB) without leaving temporary files on disk.
func SetClipboardImage(owner uintptr, img image.Image) error {
	if img == nil {
		return errUnsupportedDIB
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return err
	}
	dib, err := EncodeDIB(img)
	if err != nil {
		return err
	}
	pngName, _ := windows.UTF16PtrFromString("PNG")
	cfPNG, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(pngName)))
	const (
		cfDIB        = 8
		gmemMoveable = 0x0002
	)

	opened := false
	for i := 0; i < 10; i++ {
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			opened = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !opened {
		return errors.New("the clipboard is busy")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()

	putFormat := func(cf uintptr, data []byte) bool {
		if cf == 0 || len(data) == 0 {
			return false
		}
		h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
		if h == 0 {
			return false
		}
		p, _, _ := procGlobalLock.Call(h)
		if p == 0 {
			procGlobalFree.Call(h)
			return false
		}
		copy(unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), len(data)), data)
		procGlobalUnlock.Call(h)
		if r, _, _ := procSetClipboardData.Call(cf, h); r == 0 {
			procGlobalFree.Call(h)
			return false
		}
		return true
	}

	okPNG := putFormat(cfPNG, pngBuf.Bytes())
	okDIB := putFormat(cfDIB, dib)
	if !okPNG && !okDIB {
		return errors.New("SetClipboardData failed")
	}
	return nil
}

// ClipboardImage reads an image or dropped image file list from the clipboard.
// Checks registered "PNG", CF_DIBV5, CF_DIB, and finally CF_HDROP.
func ClipboardImage(owner uintptr) (image.Image, []string) {
	const (
		cfDIB   = 8
		cfHDrop = 15
		cfDIBV5 = 17
	)
	pngName, _ := windows.UTF16PtrFromString("PNG")
	cfPNG, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(pngName)))

	opened := false
	for i := 0; i < 6; i++ {
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			opened = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !opened {
		return nil, nil
	}
	defer procCloseClipboard.Call()

	readHGlobal := func(cf uintptr) []byte {
		if cf == 0 {
			return nil
		}
		h, _, _ := procGetClipboardData.Call(cf)
		if h == 0 {
			return nil
		}
		sz, _, _ := procGlobalSize.Call(h)
		if sz == 0 || sz > 64<<20 {
			return nil
		}
		p, _, _ := procGlobalLock.Call(h)
		if p == 0 {
			return nil
		}
		defer procGlobalUnlock.Call(h)
		out := make([]byte, int(sz))
		copy(out, unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&p))), int(sz)))
		return out
	}

	if b := readHGlobal(cfPNG); len(b) > 0 {
		if im, err := png.Decode(bytes.NewReader(b)); err == nil {
			return im, nil
		}
	}
	if b := readHGlobal(cfDIBV5); len(b) > 0 {
		if im, err := DecodeDIB(b); err == nil {
			return im, nil
		}
	}
	if b := readHGlobal(cfDIB); len(b) > 0 {
		if im, err := DecodeDIB(b); err == nil {
			return im, nil
		}
	}
	if hDrop, _, _ := procGetClipboardData.Call(cfHDrop); hDrop != 0 {
		if files := queryDropFiles(hDrop); len(files) > 0 {
			return nil, files
		}
	}
	return nil, nil
}

func acceptDrops(hwnd uintptr) {
	if hwnd != 0 && procDragAcceptFiles.Find() == nil {
		procDragAcceptFiles.Call(hwnd, 1)
	}
}

func queryDropFiles(hDrop uintptr) []string {
	if hDrop == 0 || procDragQueryFileW.Find() != nil {
		return nil
	}
	cnt, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	if cnt == 0 || cnt > 256 {
		return nil
	}
	out := make([]string, 0, int(cnt))
	for i := uintptr(0); i < cnt; i++ {
		n, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
		if n == 0 || n > 32768 {
			continue
		}
		buf := make([]uint16, int(n)+1)
		procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		out = append(out, windows.UTF16ToString(buf))
	}
	return out
}

func readDropFiles(hDrop uintptr) []string {
	files := queryDropFiles(hDrop)
	if hDrop != 0 && procDragFinish.Find() == nil {
		procDragFinish.Call(hDrop)
	}
	return files
}

//go:build windows

package ui

import (
	"fmt"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	comdlg32                 = windows.NewLazySystemDLL("comdlg32.dll")
	procGetOpenFileNameW     = comdlg32.NewProc("GetOpenFileNameW")
	procGetSaveFileNameW     = comdlg32.NewProc("GetSaveFileNameW")
	procCommDlgExtendedError = comdlg32.NewProc("CommDlgExtendedError")
)

const (
	ofnOverwritePrompt = 0x00000002
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000
)

type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// OpenFileDialog displays Windows' native file-open dialog and returns the
// selected path (ok=false when cancelled).
func OpenFileDialog(owner uintptr, title, filterDesc, filterSpec string) (string, bool, error) {
	buf := make([]uint16, 4096)
	filter := encodeFileFilter(filterDesc, filterSpec)
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return "", false, err
	}
	var ofn openFileNameW
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))
	ofn.hwndOwner = owner
	ofn.lpstrFilter = &filter[0]
	ofn.nFilterIndex = 1
	ofn.lpstrFile = &buf[0]
	ofn.nMaxFile = uint32(len(buf))
	ofn.lpstrTitle = titlePtr
	ofn.flags = ofnExplorer | ofnNoChangeDir | ofnPathMustExist | ofnFileMustExist

	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		code, _, _ := procCommDlgExtendedError.Call()
		if code == 0 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("GetOpenFileNameW failed (0x%x)", code)
	}
	return windows.UTF16ToString(buf), true, nil
}

// SaveFileDialog displays Windows' native file-save dialog and returns the
// chosen path (ok=false when cancelled).
func SaveFileDialog(owner uintptr, title, defaultName, defaultExt, filterDesc, filterSpec string) (string, bool, error) {
	buf := make([]uint16, 4096)
	if defaultName != "" {
		nameU16 := utf16.Encode([]rune(defaultName))
		copy(buf, nameU16[:min(len(nameU16), len(buf)-1)])
	}
	filter := encodeFileFilter(filterDesc, filterSpec)
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return "", false, err
	}
	var defExtPtr *uint16
	if defaultExt != "" {
		defExtPtr, err = windows.UTF16PtrFromString(strings.TrimPrefix(defaultExt, "."))
		if err != nil {
			return "", false, err
		}
	}
	var ofn openFileNameW
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))
	ofn.hwndOwner = owner
	ofn.lpstrFilter = &filter[0]
	ofn.nFilterIndex = 1
	ofn.lpstrFile = &buf[0]
	ofn.nMaxFile = uint32(len(buf))
	ofn.lpstrTitle = titlePtr
	ofn.lpstrDefExt = defExtPtr
	ofn.flags = ofnExplorer | ofnNoChangeDir | ofnPathMustExist | ofnOverwritePrompt

	r, _, _ := procGetSaveFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		code, _, _ := procCommDlgExtendedError.Call()
		if code == 0 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("GetSaveFileNameW failed (0x%x)", code)
	}
	return windows.UTF16ToString(buf), true, nil
}

func encodeFileFilter(desc, spec string) []uint16 {
	if desc == "" {
		desc = "All files"
	}
	if spec == "" {
		spec = "*.*"
	}
	raw := desc + "\x00" + spec + "\x00\x00"
	return utf16.Encode([]rune(raw))
}

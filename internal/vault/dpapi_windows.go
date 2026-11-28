//go:build windows

package vault

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var dpapiEntropy = []byte("flit-vault-dpapi-v1")

// Test hooks for simulating DPAPI unavailability or failure in unit tests.
var (
	dpapiProtectFn   = protectDPAPISystem
	dpapiUnprotectFn = unprotectDPAPISystem
)

func protectDPAPI(vmk []byte) ([]byte, error) {
	if len(vmk) != keySize {
		return nil, fmt.Errorf("vault: invalid master key length %d", len(vmk))
	}
	blob, err := dpapiProtectFn(vmk)
	if err != nil {
		return nil, err
	}
	// Verify round-trip before returning so a broken DPAPI state never writes an
	// unrecoverable blob.
	recovered, err := dpapiUnprotectFn(blob)
	if err != nil {
		return nil, fmt.Errorf("vault: DPAPI verification failed: %w", err)
	}
	defer clear(recovered)
	if len(recovered) != keySize || subtle.ConstantTimeCompare(recovered, vmk) != 1 {
		return nil, errors.New("vault: DPAPI verification mismatch")
	}
	return blob, nil
}

func unprotectDPAPI(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("vault: empty DPAPI blob")
	}
	plain, err := dpapiUnprotectFn(blob)
	if err != nil {
		return nil, err
	}
	if len(plain) != keySize {
		clear(plain)
		return nil, fmt.Errorf("vault: unexpected unprotected key size %d", len(plain))
	}
	return plain, nil
}

func protectDPAPISystem(plain []byte) ([]byte, error) {
	in := makeDataBlob(plain)
	ent := makeDataBlob(dpapiEntropy)
	desc, err := windows.UTF16PtrFromString("flit vault key")
	if err != nil {
		return nil, err
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, desc, &ent, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer freeDataBlob(&out)
	return copyDataBlob(&out), nil
}

func unprotectDPAPISystem(blob []byte) ([]byte, error) {
	in := makeDataBlob(blob)
	ent := makeDataBlob(dpapiEntropy)
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &ent, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	defer freeDataBlob(&out)
	return copyDataBlob(&out), nil
}

func makeDataBlob(b []byte) windows.DataBlob {
	if len(b) == 0 {
		return windows.DataBlob{}
	}
	return windows.DataBlob{
		Size: uint32(len(b)),
		Data: &b[0],
	}
}

func copyDataBlob(b *windows.DataBlob) []byte {
	if b.Size == 0 || b.Data == nil {
		return nil
	}
	out := make([]byte, b.Size)
	copy(out, unsafe.Slice(b.Data, b.Size))
	return out
}

func freeDataBlob(b *windows.DataBlob) {
	if b.Data == nil {
		return
	}
	if b.Size > 0 {
		clear(unsafe.Slice(b.Data, b.Size))
	}
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	b.Data = nil
	b.Size = 0
}

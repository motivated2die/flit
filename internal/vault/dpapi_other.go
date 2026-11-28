//go:build !windows

package vault

import "errors"

var (
	dpapiProtectFn   = func([]byte) ([]byte, error) { return nil, errors.New("DPAPI is only supported on Windows") }
	dpapiUnprotectFn = func([]byte) ([]byte, error) { return nil, errors.New("DPAPI is only supported on Windows") }
)

func protectDPAPI(vmk []byte) ([]byte, error) {
	return dpapiProtectFn(vmk)
}

func unprotectDPAPI(blob []byte) ([]byte, error) {
	return dpapiUnprotectFn(blob)
}

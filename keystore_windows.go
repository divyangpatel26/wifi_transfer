//go:build windows

package main

import (
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows the device key is encrypted with DPAPI for the current user, so
// only this Windows account on this PC can read it.
func defaultKeyStore() keyStore {
	return fileKeyStore{
		path:   filepath.Join(filepath.Dir(configPath()), "device-key.dpapi"),
		seal:   dpapiProtect,
		unseal: dpapiUnprotect,
	}
}

var dpapiEntropy = []byte("WiFi Transfer device key v1")

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func blobBytes(d *windows.DataBlob) []byte {
	out := make([]byte, d.Size)
	copy(out, unsafe.Slice(d.Data, d.Size))
	windows.LocalFree(windows.Handle(unsafe.Pointer(d.Data)))
	return out
}

const cryptprotectUIForbidden = 0x1

func dpapiProtect(b []byte) ([]byte, error) {
	var out windows.DataBlob
	name, _ := windows.UTF16PtrFromString("WiFi Transfer device key")
	if err := windows.CryptProtectData(blob(b), name, blob(dpapiEntropy), 0, nil, cryptprotectUIForbidden, &out); err != nil {
		return nil, err
	}
	return blobBytes(&out), nil
}

func dpapiUnprotect(b []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(b), nil, blob(dpapiEntropy), 0, nil, cryptprotectUIForbidden, &out); err != nil {
		return nil, err
	}
	return blobBytes(&out), nil
}

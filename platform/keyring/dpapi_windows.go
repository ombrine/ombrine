//go:build windows

package keyring

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// DPAPI (crypt32.dll CryptProtectData / CryptUnprotectData) for the
// current user, without UI. The vault keeps the encrypted blob; the
// vault id is passed as optional entropy, so a blob cannot be replayed
// into another vault.

var (
	crypt32                = syscall.NewLazyDLL("crypt32.dll")
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procCryptProtectData   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32.NewProc("CryptUnprotectData")
	procLocalFree          = kernel32.NewProc("LocalFree")
)

const cryptprotectUIForbidden = 0x1

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func newBlob(b []byte) dataBlob {
	if len(b) == 0 {
		return dataBlob{}
	}
	return dataBlob{cbData: uint32(len(b)), pbData: &b[0]}
}

// copyOut copies and frees a blob returned by crypt32.
func (b *dataBlob) copyOut(limit int) ([]byte, error) {
	if b.pbData == nil {
		return nil, nil
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(b.pbData)))
	if int(b.cbData) > limit {
		return nil, errors.New("keyring: DPAPI blob too large")
	}
	src := unsafe.Slice(b.pbData, int(b.cbData))
	out := make([]byte, len(src))
	copy(out, src)
	for i := range src {
		src[i] = 0
	}
	return out, nil
}

func disabled() bool { return os.Getenv("BROWSER_KEYRING") == "none" }

type dpapi struct{}

func open() (Protector, error) {
	if err := procCryptProtectData.Find(); err != nil {
		return nil, ErrUnavailable
	}
	return dpapi{}, nil
}

func (dpapi) Name() string { return "dpapi" }

func (dpapi) Protect(id string, key []byte) ([]byte, error) {
	if !validID(id) || len(key) == 0 || len(key) > maxKeyBytes {
		return nil, errors.New("keyring: bad arguments")
	}
	in := newBlob(key)
	ent := []byte(id)
	entropy := newBlob(ent)
	desc, _ := syscall.UTF16PtrFromString(itemLabel)
	var out dataBlob
	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Pointer(desc)), uintptr(unsafe.Pointer(&entropy)),
		0, 0, cryptprotectUIForbidden, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(key)
	runtime.KeepAlive(ent)
	if r == 0 {
		return nil, errors.New("keyring: CryptProtectData: " + err.Error())
	}
	return out.copyOut(64 << 10)
}

func (dpapi) Unprotect(id string, blob []byte) ([]byte, error) {
	if !validID(id) || len(blob) == 0 || len(blob) > 64<<10 {
		return nil, errors.New("keyring: bad arguments")
	}
	in := newBlob(blob)
	ent := []byte(id)
	entropy := newBlob(ent)
	var out dataBlob
	r, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)), 0, uintptr(unsafe.Pointer(&entropy)),
		0, 0, cryptprotectUIForbidden, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(blob)
	runtime.KeepAlive(ent)
	if r == 0 {
		return nil, errors.New("keyring: CryptUnprotectData: " + err.Error())
	}
	return out.copyOut(maxKeyBytes)
}

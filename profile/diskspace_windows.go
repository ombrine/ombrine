//go:build windows

package profile

import (
	"syscall"
	"unsafe"
)

// kernel32 is a KnownDLL: always loaded from the system directory.
var procGetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// diskSpace reports the size of the volume holding path and the bytes
// available to the current user on it.
func diskSpace(path string) (total, free int64, ok bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil || procGetDiskFreeSpaceExW.Find() != nil {
		return 0, 0, false
	}
	var avail, tot, totFree uint64
	r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&tot)), uintptr(unsafe.Pointer(&totFree)))
	if r == 0 || tot == 0 || tot > 1<<62 || avail > tot {
		return 0, 0, false
	}
	return int64(tot), int64(avail), true
}

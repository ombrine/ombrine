//go:build linux

package android

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

// memfdCreate returns an anonymous shared-memory fd of size bytes
// (memfd_create, allowed by Android's app seccomp filter on API 29+;
// Java's SharedMemory exposes no fd, so Go allocates and sends it).
func memfdCreate(name string, size int) (int, error) {
	var nr uintptr
	switch runtime.GOARCH {
	case "amd64":
		nr = 319
	case "arm64", "riscv64":
		nr = 279
	default:
		return -1, errors.New("android: memfd_create: unsupported architecture")
	}
	b, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	const (
		mfdCloexec      = 1
		mfdAllowSealing = 2
		fAddSeals       = 1033
		fSealSeal       = 1
		fSealShrink     = 2
		fSealGrow       = 4
	)
	sealed := true
	fd, _, e := syscall.Syscall(nr, uintptr(unsafe.Pointer(b)), mfdCloexec|mfdAllowSealing, 0)
	if e == syscall.EINVAL {
		sealed = false
		fd, _, e = syscall.Syscall(nr, uintptr(unsafe.Pointer(b)), mfdCloexec, 0)
	}
	if e != 0 {
		return -1, e
	}
	if err := syscall.Ftruncate(int(fd), int64(size)); err != nil {
		syscall.Close(int(fd))
		return -1, err
	}
	if sealed {
		// Prevent shrinking or growing the mapping so the shell's read-only
		// mmap cannot fault with SIGBUS.
		_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, fd, fAddSeals, fSealShrink|fSealGrow|fSealSeal)
	}
	return int(fd), nil
}

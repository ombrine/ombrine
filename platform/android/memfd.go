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
	const mfdCloexec = 1
	fd, _, e := syscall.Syscall(nr, uintptr(unsafe.Pointer(b)), mfdCloexec, 0)
	if e != 0 {
		return -1, e
	}
	if err := syscall.Ftruncate(int(fd), int64(size)); err != nil {
		syscall.Close(int(fd))
		return -1, err
	}
	return int(fd), nil
}

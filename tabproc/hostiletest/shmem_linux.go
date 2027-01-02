//go:build linux

package hostiletest

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

// memfdNr is memfd_create's syscall number; package syscall's tables
// were frozen before it was added on most architectures (as
// platform/internal/shmfile also notes).
func memfdNr() uintptr {
	switch runtime.GOARCH {
	case "amd64":
		return 319
	case "386":
		return 356
	case "arm":
		return 385
	case "arm64", "riscv64", "loong64":
		return 279
	case "ppc64", "ppc64le":
		return 360
	case "s390x":
		return 350
	case "mips", "mipsle":
		return 4354
	case "mips64", "mips64le":
		return 5314
	}
	return 0
}

// mapOwnShmem maps size bytes of shared memory the tab process created
// itself, as a compromised tab could (memfd_create and mmap are allowed
// in the sandbox). The pages are not touched: the caller makes them
// resident so the browser's /proc accounting sees them.
func mapOwnShmem(size int) ([]byte, error) {
	nr := memfdNr()
	if nr == 0 {
		return nil, errors.New("no memfd_create number for this architecture")
	}
	name, err := syscall.BytePtrFromString("hostile")
	if err != nil {
		return nil, err
	}
	fd, _, errno := syscall.Syscall(nr, uintptr(unsafe.Pointer(name)), 0, 0)
	if errno != 0 {
		return nil, errno
	}
	if errno := syscall.Ftruncate(int(fd), int64(size)); errno != nil {
		return nil, errno
	}
	return syscall.Mmap(int(fd), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
}

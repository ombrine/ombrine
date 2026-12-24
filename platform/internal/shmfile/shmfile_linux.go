// Package shmfile creates anonymous shared-memory files to pass to a
// display server (wl_shm pools, MIT-SHM ShmAttachFd).
package shmfile

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"browser/internal/brand"
)

// memfd_create flags and fcntl sealing constants (not in package syscall).
const (
	mfdCloexec      = 0x1
	mfdAllowSealing = 0x2
	fAddSeals       = 1033
	fGetSeals       = 1034
	sealSeal        = 0x1
	sealShrink      = 0x2
	oTmpfile        = 0x410000
)

// memfdSyscall returns the memfd_create syscall number (package syscall's
// tables are frozen before it was added on most architectures).
func memfdSyscall() uintptr {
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
	case "mips64", "mips64le":
		return 5314
	case "mips", "mipsle":
		return 4354
	}
	return 0
}

// ErrNotSealed is returned by Create when requireSeal is set and the file
// could not be sealed against shrinking.
var ErrNotSealed = errors.New("shmfile: cannot seal shared memory file")

// Create returns an anonymous, close-on-exec file of the given size: a
// memfd sealed against shrinking (the peer cannot truncate it under our
// mapping, which would make our writes fault), or, on kernels without
// memfd_create, an O_TMPFILE in $XDG_RUNTIME_DIR (unsealed). With
// requireSeal, an unsealed file is refused (ErrNotSealed).
func Create(size int, requireSeal bool) (int, error) {
	if size <= 0 {
		return -1, errors.New("shmfile: bad size")
	}
	fd := -1
	if nr := memfdSyscall(); nr != 0 {
		name := []byte(brand.ID + "-shm\x00")
		r, _, e := syscall.Syscall(nr, uintptr(unsafe.Pointer(&name[0])), mfdCloexec|mfdAllowSealing, 0)
		runtime.KeepAlive(name)
		if e == 0 {
			fd = int(r)
		}
	}
	if fd < 0 {
		if requireSeal {
			return -1, ErrNotSealed
		}
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			dir = os.TempDir()
		}
		var err error
		fd, err = syscall.Open(dir, syscall.O_RDWR|oTmpfile|syscall.O_CLOEXEC, 0600)
		if err != nil {
			return -1, fmt.Errorf("cannot create shared memory: %w", err)
		}
	}
	for {
		err := syscall.Ftruncate(fd, int64(size))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			syscall.Close(fd)
			return -1, fmt.Errorf("ftruncate: %w", err)
		}
		break
	}
	// The peer may not shrink the file under us.
	syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), fAddSeals, sealShrink|sealSeal)
	if requireSeal {
		seals, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), fGetSeals, 0)
		if e != 0 || seals&sealShrink == 0 {
			syscall.Close(fd)
			return -1, ErrNotSealed
		}
	}
	return fd, nil
}

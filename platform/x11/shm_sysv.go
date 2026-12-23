//go:build linux && (amd64 || arm64 || arm || loong64 || mips64 || mips64le || riscv64)

package x11

import (
	"syscall"
	"unsafe"
)

// SysV shared memory for MIT-SHM servers without ShmAttachFd, on the
// architectures where package syscall has the shm* system calls (others
// multiplex them through ipc(2); they use PutImage there).

const haveSysV = true

const (
	ipcPrivate = 0
	ipcCreat   = 0o1000
	ipcRmid    = 0
)

// sysvCreate creates a private segment (mode 0600) and attaches it.
func sysvCreate(size int) (int, []byte, error) {
	id, _, e := syscall.Syscall(syscall.SYS_SHMGET, ipcPrivate, uintptr(size), ipcCreat|0o600)
	if e != 0 {
		return -1, nil, e
	}
	addr, _, e := syscall.Syscall(syscall.SYS_SHMAT, id, 0, 0)
	if e != 0 {
		sysvRemove(int(id))
		return -1, nil, e
	}
	// The mapping is outside the Go heap (the GC ignores it) and lives
	// until sysvDetach. Reinterpreting the word avoids a uintptr to
	// unsafe.Pointer conversion.
	p := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return int(id), unsafe.Slice((*byte)(p), size), nil
}

// sysvRemove marks a segment for destruction after the last detach.
func sysvRemove(id int) {
	syscall.Syscall(syscall.SYS_SHMCTL, uintptr(id), ipcRmid, 0)
}

func sysvDetach(data []byte) {
	if len(data) > 0 {
		syscall.Syscall(syscall.SYS_SHMDT, uintptr(unsafe.Pointer(&data[0])), 0, 0)
	}
}

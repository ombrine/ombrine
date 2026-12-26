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

// memfdPool is the Android frameBufferPool backed by a Linux memfd
// passed to the shell over SCM_RIGHTS.
type memfdPool struct {
	shm    []byte
	bh     int
	stride int
}

func newMemfdPool() *memfdPool { return &memfdPool{} }

func (p *memfdPool) alloc(c *conn, bw, bh, stride int, gen uint32) error {
	size := numBuffers * bh * stride
	fd, err := memfdCreate("ombrine-frames", size)
	if err != nil {
		return err
	}
	mem, err := syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		syscall.Close(fd)
		return err
	}
	if p.shm != nil {
		_ = syscall.Munmap(p.shm)
	}
	p.shm, p.bh, p.stride = mem, bh, stride
	ok := c.send(gBuffers, new(enc).i32(bw).i32(bh).i32(stride).u32(gen).u32(numBuffers).i32(size).b, fd)
	syscall.Close(fd) // the shell has its own copy now
	if !ok {
		return errClosed
	}
	return nil
}

func (p *memfdPool) pixelBuf(bi int) []byte {
	if p.shm == nil || bi < 0 || bi >= numBuffers {
		return nil
	}
	bufSize := p.bh * p.stride
	off := bi * bufSize
	if off+bufSize > len(p.shm) {
		return nil
	}
	return p.shm[off : off+bufSize]
}

func (p *memfdPool) onAck(uint32) {}

func (p *memfdPool) close() {
	if p.shm != nil {
		_ = syscall.Munmap(p.shm)
		p.shm = nil
	}
}

//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// sysBackend talks to the kernel.
var sysBackend = backend{open: openSys, list: listVideoNodes}

const v4l2Major = 81

// sysDev is an open V4L2 node. Every ioctl runs on a helper goroutine
// under a watchdog: if the driver does not return within the timeout the
// handle is marked dead and the caller gets ErrTimeout. A dead handle's
// fd is never closed (the stuck call still uses it, and closing would let
// the number be reused under it).
type sysDev struct {
	fd      int
	timeout time.Duration
	dead    atomic.Bool
	closed  atomic.Bool
	// rawIoctl is the system call (tests replace it to simulate a stuck
	// driver).
	rawIoctl func(fd int, req, arg uintptr) syscall.Errno
}

func sysIoctl(fd int, req, arg uintptr) syscall.Errno {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, arg)
	return e
}

var errStuck = fmt.Errorf("%w: ioctl did not return", ErrTimeout)

func openSys(path string, timeout time.Duration) (device, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	type res struct {
		fd  int
		err error
	}
	ch := make(chan res, 1)
	go func() {
		// open(2) can load firmware; keep it under the watchdog too.
		fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		ch <- res{fd, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	var r res
	select {
	case r = <-ch:
	case <-t.C:
		go func() { // close the fd if open ever returns
			if r := <-ch; r.err == nil {
				_ = syscall.Close(r.fd)
			}
		}()
		return nil, errStuck
	}
	if r.err != nil {
		return nil, r.err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(r.fd, &st); err != nil {
		_ = syscall.Close(r.fd)
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFCHR || major(uint64(st.Rdev)) != v4l2Major {
		_ = syscall.Close(r.fd)
		return nil, fmt.Errorf("%s is not a V4L2 character device", path)
	}
	return &sysDev{fd: r.fd, timeout: timeout, rawIoctl: sysIoctl}, nil
}

func major(dev uint64) uint32 {
	return uint32((dev>>8)&0xfff) | uint32((dev>>32)&^0xfff)
}

func (d *sysDev) ioctl(req uintptr, arg unsafe.Pointer) error {
	if d.dead.Load() {
		return errDead
	}
	if d.closed.Load() {
		return syscall.EBADF
	}
	done := make(chan syscall.Errno, 1)
	fd, raw := d.fd, d.rawIoctl
	go func() {
		e := raw(fd, req, uintptr(arg))
		// arg (and anything it points to inside the same allocation)
		// stays reachable while the call runs, even if the caller gave
		// up waiting.
		runtime.KeepAlive(arg)
		done <- e
	}()
	t := time.NewTimer(d.timeout)
	defer t.Stop()
	select {
	case e := <-done:
		if e != 0 {
			return e
		}
		return nil
	case <-t.C:
		d.dead.Store(true)
		return errStuck
	}
}

func (d *sysDev) mmap(offset uint32, length int) ([]byte, error) {
	if d.dead.Load() {
		return nil, errDead
	}
	return syscall.Mmap(d.fd, int64(offset), length, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
}

func (d *sysDev) munmap(b []byte) error { return syscall.Munmap(b) }

type pollFd struct {
	fd      int32
	events  int16
	revents int16
}

func (d *sysDev) poll(events int16, timeout time.Duration) (int16, error) {
	if d.dead.Load() {
		return 0, errDead
	}
	deadline := time.Now().Add(timeout)
	for {
		pfd := pollFd{fd: int32(d.fd), events: events}
		left := max(0, time.Until(deadline))
		ts := syscall.NsecToTimespec(int64(left))
		n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&pfd)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
		if e == syscall.EINTR {
			if time.Now().After(deadline) {
				return 0, nil
			}
			continue
		}
		if e != 0 {
			return 0, e
		}
		if n == 0 {
			return 0, nil
		}
		return pfd.revents, nil
	}
}

func (d *sysDev) close() error {
	if d.closed.Swap(true) || d.dead.Load() {
		return nil
	}
	return syscall.Close(d.fd)
}

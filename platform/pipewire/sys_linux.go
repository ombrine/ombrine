//go:build linux

package pipewire

import (
	"errors"
	"syscall"
	"time"
	"unsafe"
)

// Linux side of the transport: a non-blocking unix socket read with
// recvmsg (fds via SCM_RIGHTS), written with sendmsg; shared memory with
// mmap; eventfds for the graph scheduling.

const (
	efdCloexec  = 0x80000
	efdNonblock = 0x800
	fGetSeals   = 1034
	fSealShrink = 0x0002
	sendTimeout = 2 * time.Second
)

type linuxSys struct {
	sock   int
	wpoll  int // epoll instance waiting for the socket to be writable
	closed bool
}

func newLinuxSys(sock int) (*linuxSys, error) {
	if err := syscall.SetNonblock(sock, true); err != nil {
		return nil, err
	}
	syscall.CloseOnExec(sock)
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	ev := syscall.EpollEvent{Events: syscall.EPOLLOUT, Fd: int32(sock)}
	if err := syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, sock, &ev); err != nil {
		syscall.Close(ep)
		return nil, err
	}
	return &linuxSys{sock: sock, wpoll: ep}, nil
}

func (s *linuxSys) close() {
	if !s.closed {
		s.closed = true
		syscall.Close(s.wpoll)
		syscall.Close(s.sock)
	}
}

// send writes one message; fds go with its first byte. A peer that does
// not read for sendTimeout is treated as gone.
func (s *linuxSys) send(id, opcode uint32, payload []byte, fds []int) error {
	if s.closed {
		return errors.New("pipewire: connection closed")
	}
	b := append(header(id, opcode, len(payload), 0, len(fds)), payload...)
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	deadline := time.Now().Add(sendTimeout)
	for len(b) > 0 {
		n, err := syscall.SendmsgN(s.sock, b, oob, nil, syscall.MSG_NOSIGNAL)
		if err == syscall.EINTR {
			continue
		}
		if err == syscall.EAGAIN {
			left := time.Until(deadline)
			if left <= 0 {
				return errors.New("pipewire: send timed out")
			}
			var evs [1]syscall.EpollEvent
			if _, err := syscall.EpollWait(s.wpoll, evs[:], int(left/time.Millisecond)+1); err != nil && err != syscall.EINTR {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		b, oob = b[n:], nil
	}
	return nil
}

// recv reads what is available into f. eof is true when the peer closed.
func (s *linuxSys) recv(f *framer, buf, oob []byte) (eof bool, err error) {
	for {
		n, oobn, flags, _, err := syscall.Recvmsg(s.sock, buf, oob, syscall.MSG_CMSG_CLOEXEC)
		if err == syscall.EINTR {
			continue
		}
		if err == syscall.EAGAIN {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if oobn > 0 {
			fds, perr := parseRights(oob[:oobn])
			if aerr := f.addFds(fds); aerr != nil || perr != nil {
				for _, fd := range f.pending() {
					syscall.Close(fd)
				}
				return false, errors.Join(perr, aerr)
			}
		}
		if flags&syscall.MSG_CTRUNC != 0 {
			return false, protoErr("file descriptors truncated")
		}
		if n == 0 {
			return true, nil
		}
		if len(f.buf)+n > headerSize+maxMessage+len(buf) {
			return false, protoErr("receive buffer overflow")
		}
		f.buf = append(f.buf, buf[:n]...)
		if n < len(buf) {
			return false, nil
		}
	}
}

// parseRights extracts SCM_RIGHTS fds (all of them, so that none leak
// on error).
func parseRights(oob []byte) ([]int, error) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var fds []int
	var ferr error
	for i := range msgs {
		if msgs[i].Header.Level != syscall.SOL_SOCKET || msgs[i].Header.Type != syscall.SCM_RIGHTS {
			continue
		}
		r, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			ferr = err
			continue
		}
		fds = append(fds, r...)
	}
	return fds, ferr
}

var pageSize = int64(syscall.Getpagesize())

func (s *linuxSys) mmap(fd int, offset int64, size int, write bool) (*mapping, error) {
	if size <= 0 || offset < 0 {
		return nil, protoErr("bad mapping %d+%d", offset, size)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, protoErr("memory fd is not a regular file (mode %#o)", st.Mode)
	}
	if st.Size < offset+int64(size) {
		return nil, protoErr("mapping %d+%d beyond the file's %d bytes", offset, size, st.Size)
	}
	seals, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), fGetSeals, 0)
	sealed := e == 0 && seals&fSealShrink != 0
	base := offset &^ (pageSize - 1)
	delta := int(offset - base)
	prot := syscall.PROT_READ
	if write {
		prot |= syscall.PROT_WRITE
	}
	mem, err := syscall.Mmap(fd, base, delta+size, prot, syscall.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	return &mapping{mem: shm(mem[delta : delta+size]), sealed: sealed, release: func() { syscall.Munmap(mem) }}, nil
}

func (s *linuxSys) closeFd(fd int) {
	if fd >= 0 {
		syscall.Close(fd)
	}
}

func (s *linuxSys) signal(fd int) {
	var one [8]byte
	le.PutUint64(one[:], 1)
	syscall.Write(fd, one[:])
}

func (s *linuxSys) now() uint64 { return monotonicNow() }

func monotonicNow() uint64 {
	var ts syscall.Timespec
	syscall.Syscall(syscall.SYS_CLOCK_GETTIME, 1 /* CLOCK_MONOTONIC */, uintptr(unsafe.Pointer(&ts)), 0)
	return uint64(ts.Sec)*1e9 + uint64(ts.Nsec)
}

func eventfd() (int, error) {
	fd, _, e := syscall.Syscall(syscall.SYS_EVENTFD2, 0, efdCloexec|efdNonblock, 0)
	if e != 0 {
		return -1, e
	}
	return int(fd), nil
}

// drainEventfd reads an eventfd's counter (0 when it was not signalled).
func drainEventfd(fd int) uint64 {
	var b [8]byte
	n, err := syscall.Read(fd, b[:])
	if err != nil || n != 8 {
		return 0
	}
	return le.Uint64(b[:])
}

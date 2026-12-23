//go:build linux

package pipewire

import (
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/shmfile"
)

// fakeServer is the server end of a socketpair speaking the native
// protocol, driven by the test.
type fakeServer struct {
	t    *testing.T
	fd   int
	msgs chan *message
	mu   sync.Mutex
	seq  uint32
	done chan struct{}
}

// newFakeServer returns the server and the client's fd.
func newFakeServer(t *testing.T) (*fakeServer, int) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{t: t, fd: fds[0], msgs: make(chan *message, 256), done: make(chan struct{})}
	go s.read()
	t.Cleanup(func() { syscall.Shutdown(s.fd, syscall.SHUT_RDWR); <-s.done; syscall.Close(s.fd) })
	return s, fds[1]
}

func (s *fakeServer) read() {
	defer close(s.done)
	defer close(s.msgs)
	var f framer
	buf := make([]byte, 65536)
	oob := make([]byte, syscall.CmsgSpace(4*64))
	for {
		n, oobn, _, _, err := syscall.Recvmsg(s.fd, buf, oob, syscall.MSG_CMSG_CLOEXEC)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return
		}
		if oobn > 0 {
			fds, _ := parseRights(oob[:oobn])
			f.addFds(fds)
		}
		f.buf = append(f.buf, buf[:n]...)
		for {
			m, err := f.next()
			if err != nil || m == nil {
				break
			}
			s.msgs <- m
		}
	}
}

// send sends a message whose payload is the Struct of fields.
func (s *fakeServer) send(id, op uint32, fds []int, fields ...any) {
	s.t.Helper()
	s.sendRaw(id, op, payload(fields...), fds)
}

func (s *fakeServer) sendRaw(id, op uint32, p []byte, fds []int) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	b := append(header(id, op, len(p), s.seq, len(fds)), p...)
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if err := syscall.Sendmsg(s.fd, b, oob, nil, syscall.MSG_NOSIGNAL); err != nil {
		s.t.Errorf("fake server send: %v", err)
	}
}

// expect waits for the client's next message with id/opcode, skipping
// others; it returns the message.
func (s *fakeServer) expect(id, op uint32) *message {
	s.t.Helper()
	tm := time.NewTimer(5 * time.Second)
	defer tm.Stop()
	for {
		select {
		case m, ok := <-s.msgs:
			if !ok {
				s.t.Fatalf("connection closed waiting for %d.%d", id, op)
			}
			if m.ID == id && m.Opcode == op {
				return m
			}
		case <-tm.C:
			s.t.Fatalf("timeout waiting for %d.%d", id, op)
		}
	}
}

// memfd creates a shared memory file of size bytes: a memfd sealed
// against shrinking, or an unsealed O_TMPFILE.
func memfd(t *testing.T, size int, seal bool) int {
	t.Helper()
	var fd int
	var err error
	if seal {
		fd, err = shmfile.Create(size, true)
	} else {
		fd, err = syscall.Open(os.TempDir(), syscall.O_RDWR|0x410000|syscall.O_CLOEXEC, 0600)
		if err == nil {
			err = syscall.Ftruncate(fd, int64(size))
		}
	}
	if err != nil {
		t.Skipf("shared memory: %v", err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	return fd
}

func testEventfd(t *testing.T) int {
	t.Helper()
	fd, err := eventfd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	return fd
}

func mapTest(t *testing.T, fd, size int) []byte {
	t.Helper()
	b, err := syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Munmap(b) })
	return b
}

// waitEventfd waits (polling with a deadline) for fd to be signalled.
func waitEventfd(t *testing.T, fd int, timeout time.Duration) bool {
	t.Helper()
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(ep)
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
	syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &ev)
	var evs [1]syscall.EpollEvent
	n, _ := syscall.EpollWait(ep, evs[:], int(timeout/time.Millisecond))
	if n == 1 {
		drainEventfd(fd)
		return true
	}
	return false
}

func syscallShutdown(fd int) { syscall.Shutdown(fd, syscall.SHUT_RDWR) }

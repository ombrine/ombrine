package remote

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"sync"
	"time"
)

// Conn carries whole messages (a SOCK_SEQPACKET socket, or a pipe in
// tests). Send and Recv may be called concurrently with each other; each
// is called from one goroutine at a time.
type Conn interface {
	// Send writes one message of at most MaxMessage bytes.
	Send(msg []byte) error
	// Recv reads one message into buf (len MaxMessage) and returns its
	// length; it fails once the peer is gone.
	Recv(buf []byte) (int, error)
	Close() error
}

// Process is one running helper as the browser sees it.
type Process interface {
	Conn() Conn
	// Shm is the browser's mapping of the shared memory region. It stays
	// mapped while any frame copied from it may still be read (the client
	// copies frames out before returning them, so until Kill returns).
	Shm() []byte
	// Kill terminates the helper (idempotent).
	Kill()
	// Done is closed when the helper has exited.
	Done() <-chan struct{}
}

// Launcher starts a helper whose shared memory region is shmSize bytes.
type Launcher func(shmSize int) (Process, error)

// ErrClosed: the connection is closed.
var ErrClosed = errors.New("remote: connection closed")

// Pipe returns two connected in-memory Conns (tests, and the in-process
// mode used by tests of the client).
func Pipe() (Conn, Conn) {
	a := make(chan []byte, 64)
	b := make(chan []byte, 64)
	done := make(chan struct{})
	var once sync.Once
	closeFn := func() { once.Do(func() { close(done) }) }
	return &pipeEnd{in: a, out: b, done: done, close: closeFn}, &pipeEnd{in: b, out: a, done: done, close: closeFn}
}

type pipeEnd struct {
	in, out chan []byte
	done    chan struct{}
	close   func()
	dlMu    sync.Mutex
	writeDL time.Time
}

func (p *pipeEnd) SetWriteDeadline(t time.Time) error {
	p.dlMu.Lock()
	p.writeDL = t
	p.dlMu.Unlock()
	return nil
}

func (p *pipeEnd) Send(msg []byte) error {
	if len(msg) > MaxMessage {
		return ErrProtocol
	}
	m := append([]byte(nil), msg...)
	select {
	case <-p.done:
		return ErrClosed
	default:
	}
	p.dlMu.Lock()
	dl := p.writeDL
	p.dlMu.Unlock()
	timeout := 10 * time.Second
	if !dl.IsZero() {
		timeout = time.Until(dl)
		if timeout <= 0 {
			return os.ErrDeadlineExceeded
		}
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case p.out <- m:
		return nil
	case <-p.done:
		return ErrClosed
	case <-t.C:
		if !dl.IsZero() {
			return os.ErrDeadlineExceeded
		}
		return ErrClosed
	}
}

func (p *pipeEnd) Recv(buf []byte) (int, error) {
	select {
	case m := <-p.in:
		return copy(buf, m), nil
	case <-p.done:
		return 0, ErrClosed
	}
}

func (p *pipeEnd) Close() error { p.close(); return nil }

// LocalProcess runs a Server in this process over a Pipe and a heap
// "shared memory" region (tests; also a debugging aid). Kill closes the
// pipe; the server goroutine then returns.
func LocalProcess(shmSize int, o ServeOptions) Process {
	a, b := Pipe()
	shm := make([]byte, shmSize)
	p := &localProc{conn: a, shm: shm, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		Serve(b, shm, o)
		b.Close()
	}()
	return p
}

type localProc struct {
	conn Conn
	shm  []byte
	done chan struct{}
}

func (p *localProc) Conn() Conn            { return p.conn }
func (p *localProc) Shm() []byte           { return p.shm }
func (p *localProc) Kill()                 { p.conn.Close() }
func (p *localProc) Done() <-chan struct{} { return p.done }

// StreamConn frames messages over a byte stream (Windows pipes, macOS
// stream sockets: platforms without SOCK_SEQPACKET) with a 4-byte little
// endian length before each message. A length above MaxMessage is a
// protocol error and closes the connection.
func StreamConn(rw io.ReadWriteCloser) Conn { return &streamConn{rw: rw} }

type streamConn struct {
	rw  io.ReadWriteCloser
	wmu sync.Mutex
	hdr [4]byte
	wb  []byte
}

func (s *streamConn) Send(msg []byte) error {
	if len(msg) > MaxMessage {
		return ErrProtocol
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.wb = binary.LittleEndian.AppendUint32(s.wb[:0], uint32(len(msg)))
	s.wb = append(s.wb, msg...)
	_, err := s.rw.Write(s.wb)
	return err
}

func (s *streamConn) Recv(buf []byte) (int, error) {
	if _, err := io.ReadFull(s.rw, s.hdr[:]); err != nil {
		return 0, err
	}
	n := binary.LittleEndian.Uint32(s.hdr[:])
	if n > MaxMessage || int(n) > len(buf) {
		s.rw.Close()
		return 0, ErrProtocol
	}
	if _, err := io.ReadFull(s.rw, buf[:n]); err != nil {
		return 0, err
	}
	return int(n), nil
}

func (s *streamConn) Close() error { return s.rw.Close() }

// SetWriteDeadline delegates to the underlying stream when it supports one.
func (s *streamConn) SetWriteDeadline(t time.Time) error {
	if wd, ok := s.rw.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return wd.SetWriteDeadline(t)
	}
	return nil
}

//go:build linux || ios

package android

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// conn is the Unix stream socket to the native shell (Android Java shell
// or iOS Swift shell).
type conn struct {
	c   *net.UnixConn
	wmu sync.Mutex

	mu      sync.Mutex
	nextReq uint32
	pending map[uint32]chan replyFDs
	closed  bool
	done    chan struct{} // closed when the connection is gone

	pre framer // bytes read with HELLO, for readLoop
}

type replyFDs struct {
	r   reply
	fds []int
	err error
}

// Timeouts.
var (
	acceptTimeout = 20 * time.Second
	helloTimeout  = 10 * time.Second
	writeTimeout  = 10 * time.Second
)

var errClosed = errors.New("android: shell connection closed")

// dialFD wraps an already-connected Unix stream socketpair fd (used by
// the in-process iOS shell and tests). On success conn takes ownership
// of fd (closing it on shutdown); on error fd is not closed by dialFD.
func dialFD(fd int) (*conn, error) {
	if fd < 0 {
		return nil, errors.New("android: invalid shell socket fd")
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("android: fstat shell socket: %w", err)
	}
	if uint32(st.Mode)&syscall.S_IFMT != syscall.S_IFSOCK {
		return nil, errors.New("android: shell fd is not a socket")
	}
	typ, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || typ != syscall.SOCK_STREAM {
		return nil, errors.New("android: shell fd is not a stream socket")
	}
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "shell-sock")
	fc, err := net.FileConn(f)
	f.Close() // net.FileConn dups fd; close our wrapper
	if err != nil {
		return nil, fmt.Errorf("android: wrapping shell socket: %w", err)
	}
	uc, ok := fc.(*net.UnixConn)
	if !ok {
		fc.Close()
		return nil, errors.New("android: shell socket is not AF_UNIX")
	}
	return &conn{
		c:       uc,
		pending: map[uint32]chan replyFDs{},
		done:    make(chan struct{}),
	}, nil
}

// send writes one message with optional fds. It reports false when the
// connection is gone.
func (c *conn) send(typ uint32, p []byte, fds ...int) bool {
	if len(p) > MaxPayload {
		return false // callers clip strings; a bug otherwise
	}
	b := encode(typ, len(fds), p)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	var err error
	if len(fds) > 0 {
		var n int
		n, _, err = c.c.WriteMsgUnix(b, syscall.UnixRights(fds...), nil)
		if err == nil && n < len(b) {
			_, err = c.c.Write(b[n:])
		}
	} else {
		_, err = c.c.Write(b)
	}
	if err != nil {
		c.c.Close() // the read loop sees it and shuts down
		return false
	}
	return true
}

// readLoop reads messages until the connection fails and passes them to
// handle on this goroutine. Received fds that a message does not claim,
// or that arrive with a malformed stream, are closed.
func (c *conn) readLoop(handle func(msg)) error {
	f := c.pre
	c.pre = framer{}
	defer func() {
		for _, fd := range f.fds {
			syscall.Close(fd)
		}
		c.shutdown()
	}()
	rb := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(4*MaxFDs*2))
	if err := c.drain(&f, handle); err != nil {
		return err
	}
	for {
		n, oobn, flags, _, err := c.c.ReadMsgUnix(rb, oob)
		var fds []int
		if oobn > 0 {
			if cms, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
				for i := range cms {
					if got, err := syscall.ParseUnixRights(&cms[i]); err == nil {
						fds = append(fds, got...)
					}
				}
			}
		}
		if flags&syscall.MSG_CTRUNC != 0 {
			closeFDs(fds)
			return errProto // fds were lost: the stream is out of step
		}
		if n < 0 {
			n = 0 // an error return
		}
		if err == nil && n == 0 && oobn == 0 {
			err = io.EOF
		}
		if ferr := f.feed(rb[:n], fds); ferr != nil {
			return ferr
		}
		if perr := c.drain(&f, handle); perr != nil {
			return perr
		}
		if err != nil {
			return err
		}
	}
}

// drain handles every complete message in f.
func (c *conn) drain(f *framer, handle func(msg)) error {
	for {
		m, ok, err := f.next()
		if err != nil || !ok {
			return err
		}
		if m.typ == sReply {
			c.deliverReply(m)
			continue
		}
		handle(m)
	}
}

func closeFDs(fds []int) {
	for _, fd := range fds {
		syscall.Close(fd)
	}
}

// shutdown marks the connection closed and fails pending requests.
func (c *conn) shutdown() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pend := c.pending
	c.pending = nil
	c.mu.Unlock()
	close(c.done)
	c.c.Close()
	for _, ch := range pend {
		ch <- replyFDs{err: errClosed}
	}
}

func (c *conn) deliverReply(m msg) {
	r, ok := parseReply(m.p)
	c.mu.Lock()
	ch := c.pending[r.req]
	if ok && ch != nil {
		delete(c.pending, r.req)
		// Send while holding c.mu (ch is buffered 1) so a concurrent
		// request timeout calling forget() cannot miss the reply and
		// leak m.fds.
		ch <- replyFDs{r: r, fds: m.fds}
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	closeFDs(m.fds) // late (timed out) or unknown reply
}

// request sends a REQUEST and waits for its REPLY (timeout 0: as long as
// the connection lives; user-facing pickers). fds go with the request
// (the caller keeps owning them); the caller owns the fds of the reply.
func (c *conn) request(kind, flags uint32, items []string, timeout time.Duration, fds ...int) (reply, []int, error) {
	ch := make(chan replyFDs, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return reply{}, nil, errClosed
	}
	if len(c.pending) >= 64 {
		c.mu.Unlock()
		return reply{}, nil, errors.New("android: too many requests in flight")
	}
	c.nextReq++
	if c.nextReq == 0 {
		c.nextReq = 1
	}
	id := c.nextReq
	c.pending[id] = ch
	c.mu.Unlock()
	e := new(enc).u32(id).u32(kind).u32(flags).u32(uint32(len(items)))
	for _, s := range items {
		e.str(s)
	}
	if !c.send(gRequest, e.b, fds...) {
		c.forget(id)
		return reply{}, nil, errClosed
	}
	var tc <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		tc = t.C
	}
	select {
	case rf := <-ch:
		if rf.err != nil {
			return reply{}, nil, rf.err
		}
		return rf.r, rf.fds, nil
	case <-tc:
		c.forget(id)
		select { // the reply raced the timeout
		case rf := <-ch:
			closeFDs(rf.fds)
		default:
		}
		return reply{}, nil, errors.New("android: shell request timed out")
	}
}

func (c *conn) forget(id uint32) {
	c.mu.Lock()
	if c.pending != nil {
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

// replyErr turns a non-OK reply status into an error.
func replyErr(r reply) error {
	switch r.status {
	case replyOK:
		return nil
	case replyCancelled:
		return errCancelled
	case replyNotFound:
		return errNotFound
	}
	if len(r.items) > 0 && r.items[0] != "" {
		return fmt.Errorf("android: %s", clipUTF8(r.items[0], 200))
	}
	return errors.New("android: shell request failed")
}

var (
	errCancelled = errors.New("android: cancelled by the user")
	errNotFound  = errors.New("android: not found")
)

// fileFD validates an fd received from the shell for file access (SAF
// documents, MediaStore entries): a regular file or a pipe, nothing
// else (no directories, devices or sockets). It returns an *os.File
// owning fd, or closes fd and fails.
func fileFD(fd int, name string) (*os.File, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	switch uint32(st.Mode) & syscall.S_IFMT {
	case syscall.S_IFREG, syscall.S_IFIFO:
	default:
		syscall.Close(fd)
		return nil, errors.New("android: the shell sent an fd that is not a file")
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), name), nil
}

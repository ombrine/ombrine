//go:build linux

package wayland

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrClosed is returned for requests on a closed connection.
var ErrClosed = errors.New("wayland: connection closed")

// Timeouts (variables so that tests can shorten them).
var (
	roundtripTimeout = 5 * time.Second
	writeTimeout     = 10 * time.Second
)

const (
	serverIDBase = 0xff000000
	maxClientID  = serverIDBase - 1
	maxObjects   = 1 << 16 // live objects (client + server) before we give up
)

// handler receives decoded events of one object. It runs on the reader
// goroutine and must not block; it may send requests. To keep an fd
// argument it sets args[i].fd = -1, otherwise the fd is closed after the
// handler returns.
type handler func(opcode uint16, args []arg)

type object struct {
	id      uint32
	iface   *iface
	version uint32
	handle  handler
	zombie  bool // destroyed by us, waiting for delete_id
}

// ProtocolError is a fatal error reported by the compositor.
type ProtocolError struct {
	Object  uint32
	Code    uint32
	Message string
}

func (e *ProtocolError) Error() string {
	return fmt.Sprintf("wayland: protocol error on object %d, code %d: %s", e.Object, e.Code, e.Message)
}

type conn struct {
	uc *net.UnixConn

	wmu sync.Mutex // serializes writes

	mu       sync.Mutex
	objs     map[uint32]*object
	free     []uint32
	nextID   uint32
	closed   bool
	closeErr error
	done     chan struct{}

	fds fdQueue // reader goroutine only

	logf func(format string, args ...any)
}

// socketPath resolves a WAYLAND_DISPLAY value.
func socketPath(name string) (string, error) {
	if name == "" {
		name = os.Getenv("WAYLAND_DISPLAY")
	}
	if name == "" {
		name = "wayland-0"
	}
	if filepath.IsAbs(name) {
		return name, nil
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return "", errors.New("wayland: XDG_RUNTIME_DIR is not set")
	}
	return filepath.Join(dir, name), nil
}

// dial connects to the compositor socket named by display (a
// WAYLAND_DISPLAY value: a name relative to $XDG_RUNTIME_DIR or an
// absolute path; "" means $WAYLAND_DISPLAY).
func dial(display string) (*conn, error) {
	path, err := socketPath(display)
	if err != nil {
		return nil, err
	}
	nc, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("wayland: connect %s: %w", path, err)
	}
	return newConn(nc.(*net.UnixConn)), nil
}

func newConn(uc *net.UnixConn) *conn {
	c := &conn{uc: uc, objs: map[uint32]*object{}, nextID: 2, done: make(chan struct{})}
	c.logf = log.Printf
	if os.Getenv("BROWSER_WAYLAND_QUIET") != "" {
		c.logf = func(string, ...any) {}
	}
	c.objs[1] = &object{id: 1, iface: ifDisplay, version: 1, handle: c.handleDisplay}
	return c
}

// start launches the reader goroutine.
func (c *conn) start() { go c.readLoop() }

func (c *conn) handleDisplay(op uint16, args []arg) {
	switch op {
	case 0: // error
		e := &ProtocolError{Object: args[0].u, Code: args[1].u, Message: sanitize(args[2].s, 512)}
		c.logf("%v", e)
		c.shutdown(e)
	case 1: // delete_id
		id := args[0].u
		c.mu.Lock()
		if o, ok := c.objs[id]; ok && id != 1 {
			delete(c.objs, id)
			if id < serverIDBase && o != nil {
				c.free = append(c.free, id)
			}
		}
		c.mu.Unlock()
	}
}

// newObject allocates a client object id and registers its handler.
func (c *conn) newObject(ifc *iface, version uint32, h handler) (*object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	if len(c.objs) >= maxObjects {
		return nil, errors.New("wayland: too many objects")
	}
	var id uint32
	if n := len(c.free); n > 0 {
		id = c.free[n-1]
		c.free = c.free[:n-1]
	} else {
		if c.nextID > maxClientID {
			return nil, errors.New("wayland: out of object ids")
		}
		id = c.nextID
		c.nextID++
	}
	o := &object{id: id, iface: ifc, version: version, handle: h}
	c.objs[id] = o
	return o, nil
}

// destroyed marks an object destroyed by a destructor request: its later
// events are decoded (to consume fds) and dropped until delete_id.
func (c *conn) destroyed(o *object) {
	if o == nil {
		return
	}
	c.mu.Lock()
	o.zombie = true
	o.handle = nil
	if o.id >= serverIDBase {
		// Server-created ids are never confirmed with delete_id.
		delete(c.objs, o.id)
	}
	c.mu.Unlock()
}

// setHandler sets the handler of a (server-created) object.
func (c *conn) setHandler(o *object, h handler) {
	c.mu.Lock()
	if !o.zombie {
		o.handle = h
	}
	c.mu.Unlock()
}

// send writes one message, passing its fds with SCM_RIGHTS. The caller
// keeps ownership of the fds (they may be closed after send returns).
func (c *conn) send(m *msg) error {
	b, err := m.finish()
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return c.closeError()
	}
	c.uc.SetWriteDeadline(time.Now().Add(writeTimeout))
	var oob []byte
	if len(m.fds) > 0 {
		oob = syscall.UnixRights(m.fds...)
	}
	n, _, err := c.uc.WriteMsgUnix(b, oob, nil)
	if err == nil && n < len(b) {
		// A stream socket may accept part of the message; the fds went
		// with the first part.
		_, err = c.uc.Write(b[n:])
	}
	if err != nil {
		c.shutdown(fmt.Errorf("wayland: write: %w", err))
		return c.closeError()
	}
	return nil
}

// request builds and sends a request on o.
func (c *conn) request(o *object, op uint16, build func(m *msg)) error {
	if o == nil {
		return errors.New("wayland: request on nil object")
	}
	m := newMsg(o.id, op)
	if build != nil {
		build(m)
	}
	return c.send(m)
}

// sync sends wl_display.sync and returns a channel closed when the
// compositor has processed every earlier request.
func (c *conn) sync() (<-chan struct{}, error) {
	ch := make(chan struct{})
	var once sync.Once
	cb, err := c.newObject(ifCallback, 1, func(op uint16, args []arg) {
		once.Do(func() { close(ch) })
	})
	if err != nil {
		return nil, err
	}
	if err := c.send(newMsg(1, opDisplaySync).u32(cb.id)); err != nil {
		return nil, err
	}
	return ch, nil
}

// roundtrip waits until the compositor has processed all requests sent
// so far (and we have dispatched every event it sent before replying).
// It must not be called from the reader goroutine.
func (c *conn) roundtrip() error {
	ch, err := c.sync()
	if err != nil {
		return err
	}
	t := time.NewTimer(roundtripTimeout)
	defer t.Stop()
	select {
	case <-ch:
		return nil
	case <-c.done:
		return c.closeError()
	case <-t.C:
		return errors.New("wayland: timeout waiting for the compositor")
	}
}

func (c *conn) closeError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeErr != nil {
		return c.closeErr
	}
	return ErrClosed
}

func (c *conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *conn) shutdown(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	c.mu.Unlock()
	if err != ErrClosed {
		c.logf("%v", err)
	}
	close(c.done)
	c.uc.Close()
}

func (c *conn) close() { c.shutdown(ErrClosed) }

// readLoop reads messages and dispatches them until the connection ends.
func (c *conn) readLoop() {
	defer c.fds.closeAll()
	buf := make([]byte, 0, 4*maxMessageSize)
	oob := make([]byte, syscall.CmsgSpace(28*4))
	for {
		// Dispatch every complete message in buf.
		for {
			if len(buf) < headerSize {
				break
			}
			h, err := parseHeader(buf)
			if err != nil {
				c.shutdown(err)
				return
			}
			if len(buf) < h.size {
				break
			}
			if err := c.dispatch(h, buf[headerSize:h.size]); err != nil {
				c.shutdown(err)
				return
			}
			buf = buf[:copy(buf, buf[h.size:])]
		}
		if c.isClosed() {
			return
		}
		n, oobn, flags, _, err := c.uc.ReadMsgUnix(buf[len(buf):cap(buf)], oob)
		if oobn > 0 {
			if ferr := c.takeFDs(oob[:oobn]); ferr != nil {
				c.shutdown(ferr)
				return
			}
		}
		if flags&syscall.MSG_CTRUNC != 0 {
			c.shutdown(errors.New("wayland: file descriptors truncated (too many fds in one message)"))
			return
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			c.shutdown(fmt.Errorf("wayland: read: %w", err))
			return
		}
		if n == 0 {
			c.shutdown(fmt.Errorf("wayland: read: %w", io.ErrUnexpectedEOF))
			return
		}
		buf = buf[:len(buf)+n]
	}
}

// takeFDs parses SCM_RIGHTS control messages into the fd queue.
func (c *conn) takeFDs(oob []byte) error {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return fmt.Errorf("wayland: bad control message: %w", err)
	}
	var firstErr error
	for i := range msgs {
		if msgs[i].Header.Level != syscall.SOL_SOCKET || msgs[i].Header.Type != syscall.SCM_RIGHTS {
			continue
		}
		fds, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, fd := range fds {
			syscall.CloseOnExec(fd)
		}
		if err := c.fds.push(fds); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// dispatch decodes one message and runs its handler.
func (c *conn) dispatch(h header, body []byte) (err error) {
	c.mu.Lock()
	o := c.objs[h.obj]
	var ifc *iface
	var hd handler
	zombie := false
	if o != nil {
		ifc, hd, zombie = o.iface, o.handle, o.zombie
	}
	c.mu.Unlock()
	if o == nil {
		// Unknown object: libwayland drops such messages too. Any fds the
		// message carried stay queued and are consumed in order by later
		// messages; a mismatch there is detected as a protocol error.
		return nil
	}
	if int(h.opcode) >= len(ifc.events) {
		return fmt.Errorf("wayland: invalid event %d for %s@%d", h.opcode, ifc.name, h.obj)
	}
	ev := ifc.events[h.opcode]
	args, err := decodeArgs(body, ev.sig, &c.fds)
	if err != nil {
		return fmt.Errorf("wayland: %s@%d.%s: %w", ifc.name, h.obj, ev.name, err)
	}
	defer closeArgFDs(args)
	if debugProtocol {
		c.logf("wayland: <- %s@%d.%s %v", ifc.name, h.obj, ev.name, debugArgs(args))
	}
	// Objects created by the server ('n' arguments).
	for i, ch := range stripNullable(ev.sig) {
		if ch != 'n' {
			continue
		}
		id := args[i].u
		if id < serverIDBase {
			return fmt.Errorf("wayland: server created object with client id %d", id)
		}
		if ev.newIface == nil {
			return errors.New("wayland: new_id without interface")
		}
		c.mu.Lock()
		_, exists := c.objs[id]
		tooMany := len(c.objs) >= maxObjects
		if !exists && !tooMany {
			// A server-created object has the version of the object
			// that announced it (wl_data_offer: its wl_data_device's).
			ver := o.version
			if ver == 0 {
				ver = 1
			}
			c.objs[id] = &object{id: id, iface: ev.newIface, version: ver}
		}
		c.mu.Unlock()
		if exists {
			return fmt.Errorf("wayland: server reused live object id %d", id)
		}
		if tooMany {
			return errors.New("wayland: too many objects")
		}
	}
	if zombie || hd == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("wayland: internal error handling %s.%s: %v\n%s", ifc.name, ev.name, r, debug.Stack())
		}
	}()
	hd(h.opcode, args)
	return nil
}

// debugProtocol logs every event when $BROWSER_WAYLAND_DEBUG is set.
var debugProtocol = os.Getenv("BROWSER_WAYLAND_DEBUG") != ""

func debugArgs(args []arg) string {
	var sb strings.Builder
	for i, a := range args {
		if i > 0 {
			sb.WriteByte(' ')
		}
		switch {
		case a.null:
			sb.WriteString("nil")
		case a.fd >= 0:
			fmt.Fprintf(&sb, "fd%d", a.fd)
		case a.s != "":
			fmt.Fprintf(&sb, "%q", sanitize(a.s, 64))
		case a.a != nil:
			fmt.Fprintf(&sb, "[%d bytes]", len(a.a))
		default:
			fmt.Fprintf(&sb, "%d", int32(a.u))
		}
	}
	return sb.String()
}

// stripNullable removes '?' markers so that indexes match the args.
func stripNullable(sig string) string {
	out := make([]byte, 0, len(sig))
	for i := 0; i < len(sig); i++ {
		if sig[i] != '?' {
			out = append(out, sig[i])
		}
	}
	return string(out)
}

// lookup returns the live (non-zombie) object with the given id.
func (c *conn) lookup(id uint32) *object {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.objs[id]; o != nil && !o.zombie {
		return o
	}
	return nil
}

// sanitize makes compositor-supplied text safe to log or display.
func sanitize(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	b := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			r = '?'
		}
		b = append(b, r)
	}
	return string(b)
}

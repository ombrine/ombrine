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

// errObjectDestroyed is returned when a request targets or references
// an object that has already been destroyed.
var errObjectDestroyed = errors.New("wayland: request on destroyed object")

// traceRingSize is the number of recent wire messages kept on a
// connection so that a fatal ProtocolError log includes context even
// when $BROWSER_WAYLAND_DEBUG is unset.
const traceRingSize = 32

type traceEntry struct {
	out    bool
	obj    uint32
	opcode uint16
	ifc    *iface
	nwords uint8
	words  [4]uint32
}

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
	uc      *net.UnixConn
	display *object

	wmu sync.Mutex // serializes writes, object creation and destruction

	mu       sync.Mutex
	objs     map[uint32]*object
	free     []uint32
	nextID   uint32
	closed   bool
	closeErr error
	done     chan struct{}
	trace    [traceRingSize]traceEntry
	traceN   uint64

	fds fdQueue // reader goroutine only

	debug bool
	logf  func(format string, args ...any)
}

func (c *conn) log(format string, args ...any) {
	c.mu.Lock()
	fn := c.logf
	c.mu.Unlock()
	if fn != nil {
		fn(format, args...)
	}
}

func (c *conn) setLogf(fn func(format string, args ...any)) {
	c.mu.Lock()
	c.logf = fn
	c.mu.Unlock()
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
	c := &conn{
		uc:     uc,
		objs:   map[uint32]*object{},
		nextID: 2,
		done:   make(chan struct{}),
		debug:  debugProtocol || os.Getenv("BROWSER_WAYLAND_DEBUG") != "",
	}
	c.logf = log.Printf
	if os.Getenv("BROWSER_WAYLAND_QUIET") != "" {
		c.logf = func(string, ...any) {}
	}
	c.display = &object{id: 1, iface: ifDisplay, version: 1, handle: c.handleDisplay}
	c.objs[1] = c.display
	return c
}

// start launches the reader goroutine.
func (c *conn) start() { go c.readLoop() }

func (c *conn) handleDisplay(op uint16, args []arg) {
	switch op {
	case 0: // error
		e := &ProtocolError{Object: args[0].u, Code: args[1].u, Message: sanitize(args[2].s, 512)}
		c.shutdown(e)
	case 1: // delete_id
		id := args[0].u
		c.mu.Lock()
		if o, ok := c.objs[id]; ok && id != 1 {
			o.zombie = true
			o.handle = nil
			delete(c.objs, id)
			if id < serverIDBase {
				c.free = append(c.free, id)
			}
		}
		c.mu.Unlock()
	}
}

// allocObjectLocked allocates a client object id and registers it in
// c.objs. Called with c.mu held (and c.wmu held when creating on the
// wire). Returns fromFree=true when id was recycled from c.free.
func (c *conn) allocObjectLocked(ifc *iface, version uint32, h func(*object) handler) (o *object, fromFree bool, err error) {
	if c.closed {
		return nil, false, c.closeErrorLocked()
	}
	if len(c.objs) >= maxObjects {
		return nil, false, errors.New("wayland: too many objects")
	}
	var id uint32
	if n := len(c.free); n > 0 {
		id = c.free[n-1]
		c.free = c.free[:n-1]
		fromFree = true
	} else {
		if c.nextID > maxClientID {
			return nil, false, errors.New("wayland: out of object ids")
		}
		id = c.nextID
		c.nextID++
	}
	o = &object{id: id, iface: ifc, version: version}
	if h != nil {
		o.handle = h(o)
	}
	c.objs[id] = o
	return o, fromFree, nil
}

// rollbackObjectLocked undoes allocObjectLocked when building the
// creating message fails before anything is written to the socket.
func (c *conn) rollbackObjectLocked(o *object, fromFree bool) {
	if cur, ok := c.objs[o.id]; !ok || cur != o {
		o.zombie = true
		o.handle = nil
		return
	}
	delete(c.objs, o.id)
	o.zombie = true
	o.handle = nil
	if fromFree {
		c.free = append(c.free, o.id)
	} else if o.id+1 == c.nextID {
		c.nextID--
	}
}

// create allocates a new client object and sends the creating request on
// parent atomically under c.wmu, so that new client ids always arrive at
// the compositor in sequential order (matching libwayland-server's
// wl_map_insert_at). Optional refs are checked for liveness under c.mu.
// The handler factory h must not acquire locks ordered above c.mu.
func (c *conn) create(parent *object, op uint16, ifc *iface, version uint32, h func(*object) handler, build func(m *msg, obj *object), refs ...*object) (*object, error) {
	if parent == nil {
		return nil, errors.New("wayland: request on nil object")
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	if c.closed {
		err := c.closeErrorLocked()
		c.mu.Unlock()
		return nil, err
	}
	if parent.zombie {
		c.mu.Unlock()
		return nil, errObjectDestroyed
	}
	for _, ref := range refs {
		if ref != nil && ref.zombie {
			c.mu.Unlock()
			return nil, errObjectDestroyed
		}
	}
	o, fromFree, err := c.allocObjectLocked(ifc, version, h)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	m := newMsg(parent.id, op)
	if build != nil {
		build(m, o)
	}
	b, err := m.finish()
	if err != nil {
		c.mu.Lock()
		c.rollbackObjectLocked(o, fromFree)
		c.mu.Unlock()
		return nil, err
	}
	if err := c.writeLocked(parent.id, parent.iface, op, b, m.fds); err != nil {
		c.mu.Lock()
		o.zombie = true
		o.handle = nil
		c.mu.Unlock()
		return nil, err
	}
	return o, nil
}

// destroy marks o as destroyed and sends its destructor request op
// atomically under c.wmu. Calling destroy more than once on the same
// object is a no-op, preventing double-destroy protocol errors.
func (c *conn) destroy(o *object, op uint16) error {
	if o == nil {
		return nil
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	if o.zombie {
		c.mu.Unlock()
		return nil
	}
	o.zombie = true
	o.handle = nil
	if o.id >= serverIDBase {
		// Server-created ids are never confirmed with delete_id.
		delete(c.objs, o.id)
	}
	closed := c.closed
	var err error
	if closed {
		err = c.closeErrorLocked()
	}
	c.mu.Unlock()
	if closed {
		return err
	}
	m := newMsg(o.id, op)
	b, err := m.finish()
	if err != nil {
		return err
	}
	return c.writeLocked(o.id, o.iface, op, b, nil)
}

// destroyed marks an object destroyed without sending a request (for
// protocol versions that have no destructor request).
func (c *conn) destroyed(o *object) {
	if o == nil {
		return
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	o.zombie = true
	o.handle = nil
	if o.id >= serverIDBase {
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

// writeLocked writes a finished message to the socket. Called with c.wmu held.
func (c *conn) writeLocked(obj uint32, ifc *iface, op uint16, b []byte, fds []int) error {
	c.recordRequest(obj, ifc, op, b[headerSize:])
	if c.debug {
		c.logRequest(obj, ifc, op, b[headerSize:], fds)
	}
	c.uc.SetWriteDeadline(time.Now().Add(writeTimeout))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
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

// request builds and sends a request on o. Optional refs are checked for
// liveness under c.wmu/c.mu so no request can target or reference a
// destroyed object.
func (c *conn) request(o *object, op uint16, build func(m *msg), refs ...*object) error {
	if o == nil {
		return errors.New("wayland: request on nil object")
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	if c.closed {
		err := c.closeErrorLocked()
		c.mu.Unlock()
		return err
	}
	if o.zombie {
		c.mu.Unlock()
		return errObjectDestroyed
	}
	for _, ref := range refs {
		if ref != nil && ref.zombie {
			c.mu.Unlock()
			return errObjectDestroyed
		}
	}
	c.mu.Unlock()
	m := newMsg(o.id, op)
	if build != nil {
		build(m)
	}
	b, err := m.finish()
	if err != nil {
		return err
	}
	return c.writeLocked(o.id, o.iface, op, b, m.fds)
}

// sync sends wl_display.sync and returns a channel closed when the
// compositor has processed every earlier request.
func (c *conn) sync() (<-chan struct{}, error) {
	ch := make(chan struct{})
	var once sync.Once
	_, err := c.create(c.display, opDisplaySync, ifCallback, 1,
		func(*object) handler {
			return func(op uint16, args []arg) {
				once.Do(func() { close(ch) })
			}
		},
		func(m *msg, cb *object) { m.u32(cb.id) })
	if err != nil {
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

func (c *conn) closeErrorLocked() error {
	if c.closeErr != nil {
		return c.closeErr
	}
	return ErrClosed
}

func (c *conn) closeError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErrorLocked()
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
	var traceDump string
	var pe *ProtocolError
	if errors.As(err, &pe) {
		traceDump = c.formatTraceLocked(pe.Object)
	}
	c.mu.Unlock()
	if err != ErrClosed {
		c.log("%v", err)
		if traceDump != "" {
			c.log("%s", traceDump)
		}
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
	c.recordEvent(h.obj, ifc, h.opcode, args)
	if c.debug {
		c.log("wayland: <- %s@%d.%s %s", ifc.name, h.obj, ev.name, debugArgs(args))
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

// debugProtocol logs every outgoing request and incoming event when
// $BROWSER_WAYLAND_DEBUG is set.
var debugProtocol = os.Getenv("BROWSER_WAYLAND_DEBUG") != ""

func (c *conn) recordRequest(obj uint32, ifc *iface, op uint16, body []byte) {
	e := traceEntry{out: true, obj: obj, opcode: op, ifc: ifc}
	if ifc != nil && int(op) < len(ifc.requests) {
		e.nwords, e.words = extractWireWords(body, ifc.requests[op].sig)
	}
	c.mu.Lock()
	c.trace[c.traceN%traceRingSize] = e
	c.traceN++
	c.mu.Unlock()
}

func (c *conn) recordEvent(obj uint32, ifc *iface, op uint16, args []arg) {
	e := traceEntry{out: false, obj: obj, opcode: op, ifc: ifc}
	if ifc != nil && int(op) < len(ifc.events) {
		sig := stripNullable(ifc.events[op].sig)
		for i := 0; i < len(sig) && i < len(args) && int(e.nwords) < len(e.words); i++ {
			switch sig[i] {
			case 'i', 'u', 'f', 'o', 'n':
				v := args[i].u
				if ifc == ifKeyboard && op == 3 && i == 2 {
					// Mask wl_keyboard.key raw evdev keycodes in fatal traces.
					v = 0
				}
				e.words[e.nwords] = v
				e.nwords++
			}
		}
	}
	c.mu.Lock()
	c.trace[c.traceN%traceRingSize] = e
	c.traceN++
	c.mu.Unlock()
}

// extractWireWords pulls up to 4 scalar/object-id words from an encoded
// request body (skipping strings and arrays so no text is kept in the
// trace ring).
func extractWireWords(body []byte, sig string) (n uint8, words [4]uint32) {
	off := 0
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case '?':
			continue
		case 'i', 'u', 'f', 'o', 'n':
			if off+4 > len(body) {
				return
			}
			if int(n) < len(words) {
				words[n] = ne.Uint32(body[off:])
				n++
			}
			off += 4
		case 's', 'a':
			if off+4 > len(body) {
				return
			}
			rawLen := ne.Uint32(body[off:])
			off += 4
			if uint64(rawLen) > uint64(len(body)-off) {
				return
			}
			padded := (int(rawLen) + 3) &^ 3
			if padded > len(body)-off {
				return
			}
			off += padded
		case 'h':
			// fd is out-of-band
		}
	}
	return
}

func (c *conn) logRequest(obj uint32, ifc *iface, op uint16, body []byte, fds []int) {
	ifaceName := "?"
	reqName := fmt.Sprintf("op%d", op)
	var sig string
	if ifc != nil {
		ifaceName = ifc.name
		if int(op) < len(ifc.requests) {
			reqName = ifc.requests[op].name
			sig = ifc.requests[op].sig
		}
	}
	c.log("wayland: -> %s@%d.%s %s", ifaceName, obj, reqName, formatWireArgs(body, sig, fds))
}

// formatWireArgs formats an outgoing message's encoded arguments for
// $BROWSER_WAYLAND_DEBUG without taking ownership of any fds.
func formatWireArgs(body []byte, sig string, fds []int) string {
	var sb strings.Builder
	off := 0
	fdIdx := 0
	first := true
	sep := func() {
		if !first {
			sb.WriteByte(' ')
		}
		first = false
	}
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case '?':
			continue
		case 'i', 'u', 'f', 'o', 'n':
			if off+4 > len(body) {
				return sb.String()
			}
			v := ne.Uint32(body[off:])
			off += 4
			sep()
			switch sig[i] {
			case 'i':
				fmt.Fprintf(&sb, "%d", int32(v))
			case 'u':
				fmt.Fprintf(&sb, "%d", v)
			case 'f':
				fmt.Fprintf(&sb, "%.2f", float64(int32(v))/256)
			case 'o':
				if v == 0 {
					sb.WriteString("nil")
				} else {
					fmt.Fprintf(&sb, "obj@%d", v)
				}
			case 'n':
				fmt.Fprintf(&sb, "new@%d", v)
			}
		case 's', 'a':
			if off+4 > len(body) {
				return sb.String()
			}
			rawLen := ne.Uint32(body[off:])
			off += 4
			if uint64(rawLen) > uint64(len(body)-off) {
				return sb.String()
			}
			ln := int(rawLen)
			padded := (ln + 3) &^ 3
			if padded > len(body)-off {
				return sb.String()
			}
			data := body[off : off+ln]
			off += padded
			sep()
			if sig[i] == 'a' {
				fmt.Fprintf(&sb, "[%d bytes]", ln)
			} else if ln == 0 {
				sb.WriteString("nil")
			} else {
				s := string(data[:ln-1])
				fmt.Fprintf(&sb, "%q", sanitize(s, 64))
			}
		case 'h':
			sep()
			if fdIdx < len(fds) {
				fmt.Fprintf(&sb, "fd%d", fds[fdIdx])
				fdIdx++
			} else {
				sb.WriteString("fd?")
			}
		}
	}
	return sb.String()
}

// formatTraceLocked formats the object state and recent wire trace for
// diagnostic logging after a fatal ProtocolError. Strings are omitted so
// no clipboard or title content is ever logged without explicit debug.
func (c *conn) formatTraceLocked(errObj uint32) string {
	var sb strings.Builder
	if o := c.objs[errObj]; o != nil {
		fmt.Fprintf(&sb, "wayland: error object %d is %s v%d (zombie=%v); recent wire trace:", errObj, o.iface.name, o.version, o.zombie)
	} else {
		fmt.Fprintf(&sb, "wayland: error object %d is unknown/deleted locally; recent wire trace:", errObj)
	}
	n := c.traceN
	start := uint64(0)
	if n > traceRingSize {
		start = n - traceRingSize
	}
	for i := start; i < n; i++ {
		e := c.trace[i%traceRingSize]
		dir := "<-"
		if e.out {
			dir = "->"
		}
		ifaceName := "?"
		opName := fmt.Sprintf("op%d", e.opcode)
		var sig string
		if e.ifc != nil {
			ifaceName = e.ifc.name
			if e.out && int(e.opcode) < len(e.ifc.requests) {
				opName = e.ifc.requests[e.opcode].name
				sig = e.ifc.requests[e.opcode].sig
			} else if !e.out && int(e.opcode) < len(e.ifc.events) {
				opName = e.ifc.events[e.opcode].name
				sig = e.ifc.events[e.opcode].sig
			}
		}
		fmt.Fprintf(&sb, "\n  %s %s@%d.%s", dir, ifaceName, e.obj, opName)
		if sig != "" {
			sb.WriteByte(' ')
			formatTraceSummary(&sb, sig, e.words[:e.nwords])
		}
	}
	return sb.String()
}

func formatTraceSummary(sb *strings.Builder, sig string, words []uint32) {
	wi := 0
	first := true
	sep := func() {
		if !first {
			sb.WriteByte(' ')
		}
		first = false
	}
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case '?':
			continue
		case 'i', 'u', 'f', 'o', 'n':
			if wi >= len(words) {
				return
			}
			v := words[wi]
			wi++
			sep()
			switch sig[i] {
			case 'o':
				if v == 0 {
					sb.WriteString("nil")
				} else {
					fmt.Fprintf(sb, "obj@%d", v)
				}
			case 'n':
				fmt.Fprintf(sb, "new@%d", v)
			case 'i':
				fmt.Fprintf(sb, "%d", int32(v))
			default:
				fmt.Fprintf(sb, "%d", v)
			}
		case 's':
			sep()
			sb.WriteString("<str>")
		case 'a':
			sep()
			sb.WriteString("<arr>")
		case 'h':
			sep()
			sb.WriteString("<fd>")
		}
	}
}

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

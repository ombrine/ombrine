package dbus

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options tune a connection. The zero value gives the defaults.
type Options struct {
	// MaxMessageSize bounds received messages (default
	// DefaultMaxMessageSize). A larger message is skipped without being
	// buffered (a method call gets a LimitsExceeded error, a reply fails
	// its call); the connection stays open.
	MaxMessageSize int
	// CallTimeout applies to calls whose context has no deadline
	// (default 10 s).
	CallTimeout time.Duration
	// AuthTimeout bounds the SASL handshake and Hello (default 5 s).
	AuthTimeout time.Duration
	// NoHello skips the org.freedesktop.DBus.Hello call: for peer-to-peer
	// connections that are not to a message bus.
	NoHello bool
}

const (
	defaultCallTimeout = 10 * time.Second
	defaultAuthTimeout = 5 * time.Second
	writeTimeout       = 5 * time.Second
	maxAuthLine        = 1024
	callQueueLen       = 128 // incoming method calls waiting for a handler
	subQueueLen        = 64  // signals buffered per subscription
	maxSubscriptions   = 256
	maxPending         = 4096
	// Byte budgets (wire size) of the queues a peer can fill: decoded
	// messages take up to about ten times their wire size.
	callQueueBytes = 4 << 20 // incoming method calls waiting for a handler
	sigQueueBytes  = 4 << 20 // signals waiting in all subscriptions together
	// errorQueueLen bounds the error replies (to calls that overflowed the
	// call queue or the size limit) waiting for the writer; more are
	// dropped.
	errorQueueLen = 32
	// maxTrackedNames bounds the well-known names whose owner the
	// connection follows (see expectedSender).
	maxTrackedNames = 64

	busName = "org.freedesktop.DBus"
	busPath = ObjectPath("/org/freedesktop/DBus")
)

// ErrClosed is returned for operations on a closed connection.
var ErrClosed = errors.New("dbus: connection closed")

// Conn is a connection to a message bus (or a peer). Its methods are safe
// for concurrent use.
type Conn struct {
	nc   net.Conn
	br   *bufio.Reader
	opts Options

	wsem chan struct{} // one token: serialises writes (waits honour contexts)

	mu        sync.Mutex
	serial    uint32
	pending   map[uint32]*pendingCall
	subs      map[*Subscription]struct{}
	objects   map[objectKey]MethodHandler
	subtrees  map[ObjectPath]MethodHandler
	err       error
	unique    string
	callBytes int // wire bytes of the messages in calls
	sigBytes  int // wire bytes of the signals queued in subscriptions
	owners    map[string]*nameOwner

	calls     chan queuedCall
	errq      chan *Message // error replies written by errorLoop
	closed    chan struct{}
	closeOnce sync.Once
	readDone  chan struct{}
}

// pendingCall is a call waiting for its reply. want is the sender whose
// reply is accepted ("" on peer-to-peer connections, where messages carry
// no sender); error replies from the bus itself are accepted too, and,
// for a call to a well-known name, a reply from the name's current owner
// (the name changed hands after the call was sent).
type pendingCall struct {
	ch   chan *Message
	want string
	name string // well-known destination, or ""
}

// nameOwner follows the owner of a well-known name through the bus's
// NameOwnerChanged signals.
type nameOwner struct {
	ready chan struct{} // closed once the NameOwnerChanged rule is in place
	ok    bool          // the rule was added: the entry is maintained
	known bool          // owner is valid
	owner string        // unique name, "" when nobody owns the name
	seq   uint64        // NameOwnerChanged signals seen
}

// queuedCall is an incoming method call and its wire size.
type queuedCall struct {
	m    *Message
	size int
}

type objectKey struct {
	path  ObjectPath
	iface string
}

// MethodHandler serves an incoming method call. It returns the reply
// signature and body, or an error (an *Error is sent as is, any other
// error as org.freedesktop.DBus.Error.Failed). Handlers run one at a time
// on the connection's dispatch goroutine; they may make calls on the same
// connection. The message comes from an untrusted peer: validate Body.
type MethodHandler func(m *Message) (Signature, []any, error)

// Dial connects to the bus at addr (a D-Bus address such as
// "unix:path=/run/user/1000/bus"), authenticates and, unless
// opts.NoHello, registers with Hello. opts may be nil.
func Dial(ctx context.Context, addr string, opts *Options) (*Conn, error) {
	var o Options
	if opts != nil {
		o = *opts
	}
	if o.AuthTimeout <= 0 {
		o.AuthTimeout = defaultAuthTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, o.AuthTimeout)
	defer cancel()
	nc, err := dialAddress(dctx, addr)
	if err != nil {
		return nil, err
	}
	return NewConn(ctx, nc, &o)
}

// SessionBus connects to the session bus (SessionBusAddress).
func SessionBus(ctx context.Context, opts *Options) (*Conn, error) {
	addr, err := SessionBusAddress()
	if err != nil {
		return nil, err
	}
	return Dial(ctx, addr, opts)
}

// NewConn runs the client side of the handshake on an established stream
// (SASL EXTERNAL, then Hello unless opts.NoHello) and returns the
// connection. It takes ownership of nc.
func NewConn(ctx context.Context, nc net.Conn, opts *Options) (*Conn, error) {
	var o Options
	if opts != nil {
		o = *opts
	}
	if o.MaxMessageSize <= 0 {
		o.MaxMessageSize = DefaultMaxMessageSize
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = defaultCallTimeout
	}
	if o.AuthTimeout <= 0 {
		o.AuthTimeout = defaultAuthTimeout
	}
	c := &Conn{
		nc:       nc,
		br:       bufio.NewReaderSize(nc, 8192),
		opts:     o,
		wsem:     make(chan struct{}, 1),
		pending:  map[uint32]*pendingCall{},
		subs:     map[*Subscription]struct{}{},
		objects:  map[objectKey]MethodHandler{},
		subtrees: map[ObjectPath]MethodHandler{},
		owners:   map[string]*nameOwner{},
		calls:    make(chan queuedCall, callQueueLen),
		errq:     make(chan *Message, errorQueueLen),
		closed:   make(chan struct{}),
		readDone: make(chan struct{}),
	}
	deadline := time.Now().Add(o.AuthTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	nc.SetDeadline(deadline)
	if err := c.auth(); err != nil {
		nc.Close()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	go c.readLoop()
	go c.dispatchLoop()
	go c.errorLoop()
	if !o.NoHello {
		hctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		reply, err := c.Call(hctx, busName, busPath, busName, "Hello", "")
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("dbus: Hello: %w", err)
		}
		name, ok := bodyString(reply, 0)
		if !ok || !validBusName(name) || name[0] != ':' {
			c.Close()
			return nil, errors.New("dbus: Hello returned an invalid unique name")
		}
		c.mu.Lock()
		c.unique = name
		c.mu.Unlock()
	}
	return c, nil
}

// auth runs SASL EXTERNAL with our uid.
func (c *Conn) auth() error {
	uid := strconv.Itoa(os.Getuid())
	if _, err := c.nc.Write([]byte("\x00AUTH EXTERNAL " + hex.EncodeToString([]byte(uid)) + "\r\n")); err != nil {
		return err
	}
	for round := 0; round < 3; round++ {
		line, err := c.readAuthLine()
		if err != nil {
			return err
		}
		cmd, _, _ := strings.Cut(line, " ")
		switch cmd {
		case "OK":
			_, err := c.nc.Write([]byte("BEGIN\r\n"))
			return err
		case "DATA":
			// The server wants the (empty) response again.
			if _, err := c.nc.Write([]byte("DATA\r\n")); err != nil {
				return err
			}
		case "REJECTED":
			return errors.New("dbus: authentication rejected")
		default:
			c.nc.Write([]byte("CANCEL\r\n"))
			return fmt.Errorf("dbus: unexpected authentication reply %q", clip(line, 64))
		}
	}
	return errors.New("dbus: authentication did not complete")
}

func (c *Conn) readAuthLine() (string, error) {
	var b []byte
	for len(b) <= maxAuthLine {
		ch, err := c.br.ReadByte()
		if err != nil {
			return "", err
		}
		if ch == '\n' {
			if len(b) == 0 || b[len(b)-1] != '\r' {
				return "", errors.New("dbus: malformed authentication line")
			}
			return string(b[:len(b)-1]), nil
		}
		if ch < 0x20 && ch != '\r' || ch > 0x7e {
			return "", errors.New("dbus: binary data in authentication line")
		}
		b = append(b, ch)
	}
	return "", errors.New("dbus: authentication line too long")
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// UniqueName returns the connection's unique bus name (":1.42"), or "" for
// peer-to-peer connections.
func (c *Conn) UniqueName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unique
}

// Close closes the connection; pending calls fail with ErrClosed and
// subscription channels are closed.
func (c *Conn) Close() error {
	c.fail(ErrClosed)
	<-c.readDone
	return nil
}

// Done is closed when the connection is closed (by Close or an error).
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Err returns the reason the connection closed, or nil while it is open.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) fail(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.closed)
		c.nc.Close()
	})
}

func (c *Conn) nextSerial() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serial++
	if c.serial == 0 {
		c.serial = 1
	}
	return c.serial
}

// send marshals and writes m with a fresh serial (returned).
func (c *Conn) send(m *Message) (uint32, error) {
	serial := c.nextSerial()
	b, err := m.marshal(serial)
	if err != nil {
		return 0, err
	}
	return serial, c.write(context.Background(), b)
}

// write writes b. Waiting for an earlier writer stops when ctx ends; the
// write itself is bounded by writeTimeout and by ctx's deadline. A write
// that times out after part of b went out leaves the stream out of sync
// and closes the connection; one that wrote nothing just fails.
func (c *Conn) write(ctx context.Context, b []byte) error {
	select {
	case <-c.closed:
		return ErrClosed
	default:
	}
	select {
	case c.wsem <- struct{}{}:
	case <-c.closed:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.wsem }()
	dl := time.Now().Add(writeTimeout)
	ctxDL := false
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl, ctxDL = d, true
	}
	c.nc.SetWriteDeadline(dl)
	n, err := c.nc.Write(b)
	if err != nil {
		var ne net.Error
		if n == 0 && ctxDL && errors.As(err, &ne) && ne.Timeout() {
			return context.DeadlineExceeded
		}
		c.fail(fmt.Errorf("dbus: write: %w", err))
		return err
	}
	return nil
}

// Send writes a message as is (a signal, or a raw method call that
// expects no reply). Serial is assigned by the connection.
func (c *Conn) Send(m *Message) error {
	_, err := c.send(m)
	return err
}

// Call invokes dest's method iface.member on path with args encoded
// against sig, and waits for the reply (bounded by ctx, or the
// connection's CallTimeout when ctx has no deadline). An error reply is
// returned as *Error.
func (c *Conn) Call(ctx context.Context, dest string, path ObjectPath, iface, member string, sig Signature, args ...any) (*Message, error) {
	m := &Message{Type: TypeMethodCall, Destination: dest, Path: path, Interface: iface, Member: member, Signature: sig, Body: args}
	return c.CallMessage(ctx, m)
}

// CallMessage sends a method call message and waits for its reply.
func (c *Conn) CallMessage(ctx context.Context, m *Message) (*Message, error) {
	if m.Type != TypeMethodCall {
		return nil, errors.New("dbus: CallMessage needs a method call")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.opts.CallTimeout)
		defer cancel()
	}
	want, err := c.expectedSender(ctx, m.Destination)
	if err != nil {
		return nil, err
	}
	return c.callTo(ctx, m, want)
}

// wellKnown reports whether dest is a well-known name other than the bus.
func wellKnown(dest string) bool {
	return dest != "" && dest[0] != ':' && dest != busName
}

// callTo sends the method call m and waits for a reply from want (see
// pendingCall).
func (c *Conn) callTo(ctx context.Context, m *Message, want string) (*Message, error) {
	ch := make(chan *Message, 1)
	serial := c.nextSerial()
	b, err := m.marshal(serial)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if len(c.pending) >= maxPending {
		c.mu.Unlock()
		return nil, errors.New("dbus: too many pending calls")
	}
	pc := &pendingCall{ch: ch, want: want}
	if want != "" && wellKnown(m.Destination) {
		pc.name = m.Destination
	}
	c.pending[serial] = pc
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
	}()
	if err := c.write(ctx, b); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.Type == TypeError {
			return nil, &Error{Name: r.ErrorName, Body: r.Body}
		}
		return r, nil
	case <-c.closed:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readLoop reads messages until the connection fails.
func (c *Conn) readLoop() {
	defer func() {
		if r := recover(); r != nil {
			c.fail(fmt.Errorf("dbus: reader panic: %v", r))
		}
		c.fail(ErrClosed)
		c.mu.Lock()
		for s := range c.subs {
			s.closeLocked()
		}
		c.subs = map[*Subscription]struct{}{}
		c.mu.Unlock()
		close(c.readDone)
	}()
	for {
		m, size, err := readMessage(c.br, c.opts.MaxMessageSize)
		if err != nil {
			var inv *invalidError
			if errors.As(err, &inv) {
				continue // well-framed but invalid: skip it
			}
			var big *OversizeError
			if errors.As(err, &big) {
				c.oversize(m) // skipped; m is its header or nil
				continue
			}
			if err == io.EOF {
				err = ErrClosed
			}
			c.fail(err)
			return
		}
		c.dispatch(m, size)
	}
}

// oversize handles a message that was skipped for its size: a call is
// answered with LimitsExceeded, a reply fails its call with that error.
func (c *Conn) oversize(h *Message) {
	if h == nil {
		return
	}
	switch h.Type {
	case TypeMethodCall:
		if h.Flags&FlagNoReplyExpected == 0 {
			c.queueError(h, NewError(ErrNameLimitsExceeded, "message too large"))
		}
	case TypeMethodReturn, TypeError:
		c.mu.Lock()
		pc := c.pending[h.ReplySerial]
		if pc != nil && c.replyFrom(pc, h) {
			delete(c.pending, h.ReplySerial)
		} else {
			pc = nil
		}
		c.mu.Unlock()
		if pc != nil {
			pc.ch <- &Message{Type: TypeError, ReplySerial: h.ReplySerial, Sender: h.Sender, ErrorName: ErrNameLimitsExceeded,
				Signature: "s", Body: []any{"reply too large"}}
		}
	}
}

// replyFrom reports whether reply m may answer pc: it must come from the
// expected sender, or be an error generated by the bus (unknown service,
// recipient disconnected, access denied). The bus daemon sets the sender
// field itself, so neither can be forged by another client. c.mu held.
func (c *Conn) replyFrom(pc *pendingCall, m *Message) bool {
	if pc.want == "" || m.Sender == pc.want {
		return true
	}
	if m.Type == TypeError && m.Sender == busName {
		return true
	}
	if pc.name != "" {
		if e := c.owners[pc.name]; e != nil && e.known && e.owner != "" && e.owner == m.Sender {
			return true
		}
	}
	return false
}

func (c *Conn) dispatch(m *Message, size int) {
	switch m.Type {
	case TypeMethodReturn, TypeError:
		c.mu.Lock()
		pc := c.pending[m.ReplySerial]
		if pc != nil && c.replyFrom(pc, m) {
			delete(c.pending, m.ReplySerial)
		} else {
			// unknown serial, or a reply from somebody else than the
			// callee (another bus client guessing serials): dropped, and
			// the call keeps waiting for the real reply
			pc = nil
		}
		c.mu.Unlock()
		if pc != nil {
			pc.ch <- m // buffered, one reply per serial
		}
	case TypeSignal:
		c.mu.Lock()
		if m.Sender == busName && !c.opts.NoHello {
			c.nameOwnerChangedLocked(m)
		}
		for s := range c.subs {
			if s.rule.matchesExceptSender(m) && c.senderMatchesLocked(s.rule.Sender, m.Sender) {
				s.pushLocked(m, size)
			}
		}
		c.mu.Unlock()
	case TypeMethodCall:
		// The queue is bounded in messages and bytes. Only this goroutine
		// sends on c.calls, so the length check cannot race with another
		// sender. When it is full the call gets an error through the
		// bounded error queue (or none at all when that is full too):
		// the peer gets backpressure, we keep a fixed amount of memory.
		c.mu.Lock()
		ok := len(c.calls) < cap(c.calls) && c.callBytes+size <= callQueueBytes
		if ok {
			c.callBytes += size
		}
		c.mu.Unlock()
		if ok {
			c.calls <- queuedCall{m, size}
		} else if m.Flags&FlagNoReplyExpected == 0 {
			c.queueError(m, NewError(ErrNameLimitsExceeded, "too many pending calls"))
		}
	}
}

// queueError queues an error reply to call for errorLoop; it is dropped
// when the queue is full (a peer that floods us with calls and does not
// read the replies).
func (c *Conn) queueError(call *Message, e *Error) {
	m := errorReply(call, e)
	select {
	case c.errq <- m:
	default:
	}
}

// errorLoop writes the queued error replies.
func (c *Conn) errorLoop() {
	for {
		select {
		case <-c.closed:
			return
		case m := <-c.errq:
			c.send(m)
		}
	}
}

// dispatchLoop serves incoming method calls one at a time.
func (c *Conn) dispatchLoop() {
	for {
		select {
		case <-c.closed:
			return
		case q := <-c.calls:
			c.mu.Lock()
			c.callBytes -= q.size
			c.mu.Unlock()
			c.serve(q.m)
		}
	}
}

func (c *Conn) lookupHandler(path ObjectPath, iface string) (MethodHandler, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.objects[objectKey{path, iface}]; h != nil {
		return h, true
	}
	if h := c.objects[objectKey{path, ""}]; h != nil {
		return h, true
	}
	pathKnown := false
	for k := range c.objects {
		if k.path == path {
			pathKnown = true
			break
		}
	}
	// longest exported subtree prefix
	best := ObjectPath("")
	for p := range c.subtrees {
		if (path == p || p == "/" || strings.HasPrefix(string(path), string(p)+"/")) && len(p) > len(best) {
			best = p
		}
	}
	if best != "" {
		return c.subtrees[best], true
	}
	return nil, pathKnown
}

func (c *Conn) serve(m *Message) {
	noReply := m.Flags&FlagNoReplyExpected != 0
	if m.Interface == "org.freedesktop.DBus.Peer" {
		switch m.Member {
		case "Ping":
			if !noReply {
				c.reply(m, "", nil)
			}
			return
		}
	}
	h, known := c.lookupHandler(m.Path, m.Interface)
	if h == nil {
		if !noReply {
			name := ErrNameUnknownObject
			if known {
				name = ErrNameUnknownIface
			}
			c.replyError(m, NewError(name, "no handler for "+string(m.Path)))
		}
		return
	}
	sig, body, err := callHandler(h, m)
	if noReply {
		return
	}
	if err != nil {
		var de *Error
		if !errors.As(err, &de) || !validInterfaceName(de.Name) {
			de = NewError(ErrNameFailed, err.Error())
		}
		c.replyError(m, de)
		return
	}
	if err := c.reply(m, sig, body); err != nil {
		c.replyError(m, NewError(ErrNameFailed, "cannot encode reply: "+err.Error()))
	}
}

func callHandler(h MethodHandler, m *Message) (sig Signature, body []any, err error) {
	defer func() {
		if r := recover(); r != nil {
			sig, body, err = "", nil, fmt.Errorf("handler panic: %v", r)
		}
	}()
	return h(m)
}

func (c *Conn) reply(call *Message, sig Signature, body []any) error {
	_, err := c.send(&Message{Type: TypeMethodReturn, ReplySerial: call.Serial, Destination: call.Sender, Signature: sig, Body: body})
	return err
}

func (c *Conn) replyError(call *Message, e *Error) {
	c.send(errorReply(call, e))
}

func errorReply(call *Message, e *Error) *Message {
	sig := Signature("")
	if len(e.Body) > 0 {
		if s, err := SignatureOf(Struct(e.Body)); err == nil {
			sig = s[1 : len(s)-1]
		}
	}
	body := e.Body
	if sig == "" {
		body = nil
	}
	return &Message{Type: TypeError, ReplySerial: call.Serial, Destination: call.Sender, ErrorName: e.Name, Signature: sig, Body: body}
}

// Export registers h for method calls to path on interface iface (""
// matches every interface not registered separately). A nil h removes the
// registration.
func (c *Conn) Export(path ObjectPath, iface string, h MethodHandler) error {
	if !validObjectPath(string(path)) || (iface != "" && !validInterfaceName(iface)) {
		return errors.New("dbus: invalid path or interface")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h == nil {
		delete(c.objects, objectKey{path, iface})
	} else {
		c.objects[objectKey{path, iface}] = h
	}
	return nil
}

// ExportSubtree registers h for every method call to prefix or a path
// below it that has no exact Export registration (all interfaces). A nil
// h removes it.
func (c *Conn) ExportSubtree(prefix ObjectPath, h MethodHandler) error {
	if !validObjectPath(string(prefix)) {
		return errors.New("dbus: invalid path")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h == nil {
		delete(c.subtrees, prefix)
	} else {
		c.subtrees[prefix] = h
	}
	return nil
}

// Emit sends a signal.
func (c *Conn) Emit(path ObjectPath, iface, member string, sig Signature, args ...any) error {
	return c.Send(&Message{Type: TypeSignal, Path: path, Interface: iface, Member: member, Signature: sig, Body: args})
}

// RequestName asks the bus for a well-known name (flags as in the spec:
// 1 allow replacement, 2 replace existing, 4 do not queue) and returns the
// bus's reply code (1 primary owner, 2 in queue, 3 exists, 4 already owner).
func (c *Conn) RequestName(ctx context.Context, name string, flags uint32) (uint32, error) {
	r, err := c.Call(ctx, busName, busPath, busName, "RequestName", "su", name, flags)
	if err != nil {
		return 0, err
	}
	if len(r.Body) != 1 {
		return 0, errors.New("dbus: bad RequestName reply")
	}
	code, ok := r.Body[0].(uint32)
	if !ok {
		return 0, errors.New("dbus: bad RequestName reply")
	}
	return code, nil
}

// GetProperty reads a property through org.freedesktop.DBus.Properties.Get.
func (c *Conn) GetProperty(ctx context.Context, dest string, path ObjectPath, iface, prop string) (Variant, error) {
	r, err := c.Call(ctx, dest, path, "org.freedesktop.DBus.Properties", "Get", "ss", iface, prop)
	if err != nil {
		return Variant{}, err
	}
	if len(r.Body) != 1 {
		return Variant{}, errors.New("dbus: bad Properties.Get reply")
	}
	v, ok := r.Body[0].(Variant)
	if !ok {
		return Variant{}, errors.New("dbus: bad Properties.Get reply")
	}
	return v, nil
}

// bodyString returns m.Body[i] if it is a string.
func bodyString(m *Message, i int) (string, bool) {
	if m == nil || i >= len(m.Body) {
		return "", false
	}
	s, ok := m.Body[i].(string)
	return s, ok
}

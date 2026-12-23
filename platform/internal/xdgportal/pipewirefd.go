//go:build unix

package xdgportal

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"

	"browser/platform/internal/dbus"
)

// The portals' OpenPipeWireRemote returns a Unix fd ("h"), which package
// dbus does not support (it neither negotiates fd passing nor accepts
// messages carrying fds). PortalConn wraps the session-bus socket so
// that it does, without changing package dbus:
//
//   - during the SASL handshake it sends NEGOTIATE_UNIX_FD before BEGIN;
//   - it reads with recvmsg, queues the SCM_RIGHTS fds, follows the
//     message framing and gives each message the fds its UNIX_FDS header
//     field claims;
//   - fds of method returns are kept by (reply serial, sender) for the
//     caller to take; all others are closed at once;
//   - the UNIX_FDS header field code is rewritten to an unknown code (so
//     the bytes package dbus parses keep their length and alignment, and
//     the field is ignored, as the specification requires for unknown
//     fields).
//
// See platform/TODO.md: once package dbus passes fds this goes away.

const (
	maxPendingFdReplies = 16
	maxFdsPerMessage    = 16
	maxQueuedPortalFds  = 64
	fieldUnixFDs        = 9
	fieldRenamed        = 0xf9 // unknown header field code
)

// PortalConn is a session-bus connection able to receive Unix fds.
type PortalConn struct {
	*dbus.Conn
	fc *fdConn
}

// DialPortal connects to the session bus with fd passing.
func DialPortal(ctx context.Context) (*PortalConn, error) {
	addr, err := dbus.SessionBusAddress()
	if err != nil {
		return nil, err
	}
	return DialPortalAddr(ctx, addr)
}

// DialPortalAddr connects to the bus at addr (unix:path= or
// unix:abstract= transports) with fd passing.
func DialPortalAddr(ctx context.Context, addr string) (*PortalConn, error) {
	uc, err := dialUnix(ctx, addr)
	if err != nil {
		return nil, err
	}
	fc := &fdConn{UnixConn: uc, replies: map[uint32]fdReply{}}
	conn, err := dbus.NewConn(ctx, fc, nil)
	if err != nil {
		return nil, err
	}
	return &PortalConn{Conn: conn, fc: fc}, nil
}

// Close closes the connection and any fds not taken.
func (c *PortalConn) Close() error {
	err := c.Conn.Close()
	c.fc.closeAll()
	return err
}

// FDPassing reports whether the bus agreed to pass fds.
func (c *PortalConn) FDPassing() bool {
	c.fc.mu.Lock()
	defer c.fc.mu.Unlock()
	return c.fc.unixFDs
}

// takeFDs returns (and forgets) the fds that came with reply.
func (c *PortalConn) takeFDs(reply *dbus.Message) []int {
	c.fc.mu.Lock()
	defer c.fc.mu.Unlock()
	r, ok := c.fc.replies[reply.ReplySerial]
	if !ok {
		return nil
	}
	delete(c.fc.replies, reply.ReplySerial)
	if r.sender != reply.Sender {
		closeFDs(r.fds)
		return nil
	}
	return r.fds
}

func closeFDs(fds []int) {
	for _, fd := range fds {
		if fd >= 0 {
			syscall.Close(fd)
		}
	}
}

// callFD makes a call whose reply carries one fd ("h"). The fd belongs to
// the caller.
func (c *PortalConn) callFD(ctx context.Context, dest string, path dbus.ObjectPath, iface, member string, sig dbus.Signature, args ...any) (int, error) {
	reply, err := c.Call(ctx, dest, path, iface, member, sig, args...)
	if err != nil {
		return -1, err
	}
	fds := c.takeFDs(reply)
	if reply.Signature != "h" || len(reply.Body) != 1 {
		closeFDs(fds)
		return -1, errors.New("xdgportal: unexpected reply signature " + string(reply.Signature))
	}
	idx, ok := reply.Body[0].(dbus.UnixFD)
	if !ok || int(idx) >= len(fds) {
		closeFDs(fds)
		return -1, errors.New("xdgportal: reply carries no file descriptor")
	}
	fd := fds[idx]
	fds[idx] = -1
	closeFDs(fds)
	return fd, nil
}

type fdReply struct {
	sender string
	fds    []int
}

type fdConn struct {
	*net.UnixConn

	mu      sync.Mutex
	begun   bool // BEGIN sent: the message stream started
	unixFDs bool
	queue   []int // fds received, not yet claimed by a message
	replies map[uint32]fdReply
	order   []uint32
	closed  bool

	// read side (only the dbus reader goroutine)
	in    []byte // raw bytes received, not yet processed
	out   []byte // processed bytes ready for the reader
	body  uint64 // body bytes of the current message still to pass through
	inbuf []byte
	oob   []byte
}

// Write passes the client's bytes through; before BEGIN it negotiates fd
// passing (the auth exchange is synchronous, so nothing else is read
// meanwhile).
func (c *fdConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	begun := c.begun
	c.mu.Unlock()
	if !begun && string(b) == "BEGIN\r\n" {
		if _, err := c.UnixConn.Write([]byte("NEGOTIATE_UNIX_FD\r\n")); err != nil {
			return 0, err
		}
		line, err := c.readLine()
		if err != nil {
			return 0, err
		}
		c.mu.Lock()
		c.unixFDs = strings.HasPrefix(line, "AGREE_UNIX_FD")
		c.begun = true
		c.mu.Unlock()
	}
	return c.UnixConn.Write(b)
}

// readLine reads one auth line straight from the socket.
func (c *fdConn) readLine() (string, error) {
	var b []byte
	var one [1]byte
	for len(b) < 512 {
		n, err := c.UnixConn.Read(one[:])
		if err != nil {
			return "", err
		}
		if n == 0 {
			continue
		}
		b = append(b, one[0])
		if one[0] == '\n' {
			return string(b), nil
		}
	}
	return "", errors.New("xdgportal: auth line too long")
}

func (c *fdConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	begun := c.begun
	c.mu.Unlock()
	if !begun {
		return c.UnixConn.Read(p)
	}
	for len(c.out) == 0 {
		if err := c.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}

// fill receives more bytes and processes what it can.
func (c *fdConn) fill() error {
	if c.inbuf == nil {
		c.inbuf = make([]byte, 64<<10)
		c.oob = make([]byte, syscall.CmsgSpace(4*maxFdsPerMessage))
	}
	n, oobn, flags, _, err := c.ReadMsgUnix(c.inbuf, c.oob)
	if oobn > 0 {
		c.addFDs(c.oob[:oobn])
	}
	if n > 0 {
		c.in = append(c.in, c.inbuf[:n]...)
	}
	if flags&syscall.MSG_CTRUNC != 0 {
		return errors.New("xdgportal: file descriptors truncated")
	}
	if err == nil && n == 0 && oobn == 0 {
		return net.ErrClosed
	}
	if perr := c.process(); perr != nil {
		return perr
	}
	if len(c.out) > 0 {
		return nil
	}
	return err
}

func (c *fdConn) addFDs(oob []byte) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range msgs {
		if msgs[i].Header.Level != syscall.SOL_SOCKET || msgs[i].Header.Type != syscall.SCM_RIGHTS {
			continue
		}
		fds, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if c.closed || len(c.queue) >= maxQueuedPortalFds {
				syscall.Close(fd)
				continue
			}
			c.queue = append(c.queue, fd)
		}
	}
}

// process moves bytes from in to out, handling message headers.
func (c *fdConn) process() error {
	for len(c.in) > 0 {
		if c.body > 0 {
			n := uint64(len(c.in))
			if n > c.body {
				n = c.body
			}
			c.out = append(c.out, c.in[:n]...)
			c.in = c.in[n:]
			c.body -= n
			continue
		}
		if len(c.in) < 16 {
			return nil
		}
		var order binaryOrder
		switch c.in[0] {
		case 'l':
			order = littleEndian
		case 'B':
			order = bigEndian
		default:
			// Not a message start: pass the bytes on and let package dbus
			// fail the connection.
			c.out = append(c.out, c.in...)
			c.in = c.in[:0]
			return nil
		}
		bodyLen := uint64(order.u32(c.in[4:]))
		fieldsLen := uint64(order.u32(c.in[12:]))
		hdrLen := (16 + fieldsLen + 7) &^ 7
		if hdrLen > 1<<20 || hdrLen+bodyLen > dbus.MaxProtocolMessageSize {
			c.out = append(c.out, c.in...)
			c.in = c.in[:0]
			return nil
		}
		if uint64(len(c.in)) < hdrLen {
			return nil
		}
		hdr := c.in[:hdrLen]
		c.header(hdr, order, 16+int(fieldsLen))
		c.out = append(c.out, hdr...)
		c.in = c.in[hdrLen:]
		c.body = bodyLen
	}
	return nil
}

// header parses the header fields we need (reply serial, sender,
// unix fds), renames the UNIX_FDS field and assigns fds.
func (c *fdConn) header(h []byte, order binaryOrder, end int) {
	typ := h[1]
	var replySerial, nfds uint32
	var sender string
	off := 16
	for off < end {
		off = (off + 7) &^ 7
		if off+4 > end {
			break
		}
		code := h[off]
		sigLen := int(h[off+1])
		if off+2+sigLen+1 > end {
			break
		}
		sig := string(h[off+2 : off+2+sigLen])
		v := off + 2 + sigLen + 1
		switch sig {
		case "u":
			v = (v + 3) &^ 3
			if v+4 > end {
				return
			}
			val := order.u32(h[v:])
			switch code {
			case 5:
				replySerial = val
			case fieldUnixFDs:
				nfds = val
				h[off] = fieldRenamed
			}
			off = v + 4
		case "s", "o":
			v = (v + 3) &^ 3
			if v+4 > end {
				return
			}
			n := int(order.u32(h[v:]))
			if n < 0 || v+4+n+1 > end {
				return
			}
			if code == 7 {
				sender = string(h[v+4 : v+4+n])
			}
			off = v + 4 + n + 1
		case "g":
			if v >= end {
				return
			}
			n := int(h[v])
			off = v + 1 + n + 1
		default:
			// Unknown value type: stop (fds, if any, were renamed before).
			off = end
		}
	}
	if nfds == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if int(nfds) > maxFdsPerMessage || int(nfds) > len(c.queue) {
		n := min(int(nfds), len(c.queue))
		closeFDs(c.queue[:n])
		c.queue = c.queue[n:]
		return
	}
	fds := append([]int(nil), c.queue[:nfds]...)
	c.queue = c.queue[nfds:]
	if typ != 2 || replySerial == 0 { // only method returns may carry fds to us
		closeFDs(fds)
		return
	}
	if old, ok := c.replies[replySerial]; ok {
		closeFDs(old.fds)
	}
	c.replies[replySerial] = fdReply{sender: sender, fds: fds}
	c.order = append(c.order, replySerial)
	for len(c.order) > maxPendingFdReplies {
		if r, ok := c.replies[c.order[0]]; ok {
			closeFDs(r.fds)
			delete(c.replies, c.order[0])
		}
		c.order = c.order[1:]
	}
}

func (c *fdConn) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	closeFDs(c.queue)
	c.queue = nil
	for k, r := range c.replies {
		closeFDs(r.fds)
		delete(c.replies, k)
	}
}

type binaryOrder bool

const (
	littleEndian binaryOrder = false
	bigEndian    binaryOrder = true
)

func (o binaryOrder) u32(b []byte) uint32 {
	if o == bigEndian {
		return uint32(b[3]) | uint32(b[2])<<8 | uint32(b[1])<<16 | uint32(b[0])<<24
	}
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// dialUnix connects to the first unix transport of a D-Bus address.
func dialUnix(ctx context.Context, addr string) (*net.UnixConn, error) {
	var lastErr error = errors.New("xdgportal: no unix transport in bus address")
	for _, entry := range strings.Split(addr, ";") {
		transport, params, ok := strings.Cut(entry, ":")
		if !ok || transport != "unix" {
			continue
		}
		kv := map[string]string{}
		for _, p := range strings.Split(params, ",") {
			k, v, ok := strings.Cut(p, "=")
			if !ok {
				continue
			}
			uv, err := unescapeAddr(v)
			if err != nil {
				lastErr = err
				continue
			}
			kv[k] = uv
		}
		var target string
		switch {
		case kv["path"] != "":
			target = kv["path"]
		case kv["abstract"] != "":
			target = "@" + kv["abstract"]
		default:
			continue
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", target)
		if err != nil {
			lastErr = err
			continue
		}
		if uc, ok := c.(*net.UnixConn); ok {
			return uc, nil
		}
		c.Close()
	}
	return nil, lastErr
}

func unescapeAddr(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", errors.New("xdgportal: bad escape in bus address")
		}
		hi, lo := unhex(s[i+1]), unhex(s[i+2])
		if hi < 0 || lo < 0 {
			return "", errors.New("xdgportal: bad escape in bus address")
		}
		b.WriteByte(byte(hi<<4 | lo))
		i += 2
	}
	return b.String(), nil
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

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
		fc.closeAll()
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
	if r, ok := c.fc.replies[reply.ReplySerial]; ok && r.sender == reply.Sender {
		delete(c.fc.replies, reply.ReplySerial)
		return r.fds
	}
	k := fdReplyKey{sender: reply.Sender, serial: reply.ReplySerial}
	if r, ok := c.fc.extraReplies[k]; ok {
		delete(c.fc.extraReplies, k)
		return r.fds
	}
	return nil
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
	if !ok || uint64(idx) >= uint64(len(fds)) {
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

type fdReplyKey struct {
	sender string
	serial uint32
}

type fdConn struct {
	*net.UnixConn

	mu           sync.Mutex
	begun        bool // BEGIN sent: the message stream started
	unixFDs      bool
	queue        []int // fds received, not yet claimed by a message
	replies      map[uint32]fdReply
	extraReplies map[fdReplyKey]fdReply
	order        []fdReplyKey
	closed       bool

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
		if err := c.header(hdr, order, 16+int(fieldsLen)); err != nil {
			c.closeAll()
			return err
		}
		c.out = append(c.out, hdr...)
		c.in = c.in[hdrLen:]
		c.body = bodyLen
	}
	return nil
}

// header parses the header fields we need (reply serial, sender,
// unix fds), renames the UNIX_FDS field and assigns fds. Any unknown
// header field value is skipped per the D-Bus wire layout so UNIX_FDS
// cannot be bypassed or desynchronized.
func (c *fdConn) header(h []byte, order binaryOrder, end int) error {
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
		if off+2+sigLen+1 > end || h[off+2+sigLen] != 0 {
			return errors.New("xdgportal: malformed header field signature")
		}
		sig := string(h[off+2 : off+2+sigLen])
		v := off + 2 + sigLen + 1
		switch sig {
		case "u":
			v = (v + 3) &^ 3
			if v+4 > end {
				return errors.New("xdgportal: truncated uint32 header field")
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
				return errors.New("xdgportal: truncated string header field")
			}
			n := uint64(order.u32(h[v:]))
			if uint64(v)+4+n+1 > uint64(end) {
				return errors.New("xdgportal: header string exceeds header")
			}
			if code == 7 {
				sender = string(h[v+4 : v+4+int(n)])
			}
			off = v + 4 + int(n) + 1
		case "g":
			if v >= end {
				return errors.New("xdgportal: truncated signature header field")
			}
			n := int(h[v])
			if v+1+n+1 > end {
				return errors.New("xdgportal: header signature exceeds header")
			}
			off = v + 1 + n + 1
		default:
			next, ok := skipHeaderValue(h, order, v, end, sig, 0)
			if !ok {
				return errors.New("xdgportal: malformed header field value")
			}
			off = next
		}
	}
	if nfds == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if uint64(nfds) > maxFdsPerMessage || uint64(nfds) > uint64(len(c.queue)) {
		n := len(c.queue)
		if uint64(nfds) < uint64(n) {
			n = int(nfds)
		}
		closeFDs(c.queue[:n])
		c.queue = c.queue[n:]
		return nil
	}
	n := int(nfds)
	fds := append([]int(nil), c.queue[:n]...)
	c.queue = c.queue[n:]
	if typ != 2 || replySerial == 0 { // only method returns may carry fds to us
		closeFDs(fds)
		return nil
	}
	key := fdReplyKey{sender: sender, serial: replySerial}
	if old, ok := c.replies[replySerial]; !ok || old.sender == sender {
		if ok {
			closeFDs(old.fds)
		}
		c.replies[replySerial] = fdReply{sender: sender, fds: fds}
	} else {
		if c.extraReplies == nil {
			c.extraReplies = map[fdReplyKey]fdReply{}
		}
		if prev, ok := c.extraReplies[key]; ok {
			closeFDs(prev.fds)
		}
		c.extraReplies[key] = fdReply{sender: sender, fds: fds}
	}
	c.order = append(c.order, key)
	for len(c.order) > maxPendingFdReplies {
		ev := c.order[0]
		c.order = c.order[1:]
		if r, ok := c.replies[ev.serial]; ok && r.sender == ev.sender {
			closeFDs(r.fds)
			delete(c.replies, ev.serial)
		} else if r, ok := c.extraReplies[ev]; ok {
			closeFDs(r.fds)
			delete(c.extraReplies, ev)
		}
	}
	return nil
}

// skipHeaderValue advances past one D-Bus value of single complete type sig
// in h[off:end], bounded in recursion depth.
func skipHeaderValue(h []byte, order binaryOrder, off, end int, sig string, depth int) (int, bool) {
	if depth > 16 || len(sig) == 0 || off > end {
		return 0, false
	}
	next, rest, ok := skipOneType(h, order, off, end, sig, depth)
	if !ok || len(rest) != 0 {
		return 0, false
	}
	return next, true
}

func alignOf(sig string) int {
	if len(sig) == 0 {
		return 1
	}
	switch sig[0] {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'b', 'i', 'u', 'h', 's', 'o', 'a':
		return 4
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 1
}

func splitOneSig(sig string) (head, rest string, ok bool) {
	if len(sig) == 0 {
		return "", "", false
	}
	switch sig[0] {
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 'h', 's', 'o', 'g', 'v':
		return sig[:1], sig[1:], true
	case 'a':
		el, rem, ok := splitOneSig(sig[1:])
		if !ok {
			return "", "", false
		}
		return "a" + el, rem, true
	case '(', '{':
		open, closeCh := sig[0], byte(')')
		if open == '{' {
			closeCh = '}'
		}
		depth := 0
		for i := 0; i < len(sig); i++ {
			if sig[i] == open {
				depth++
			} else if sig[i] == closeCh {
				depth--
				if depth == 0 {
					return sig[:i+1], sig[i+1:], true
				}
			}
		}
	}
	return "", "", false
}

func skipOneType(h []byte, order binaryOrder, off, end int, sig string, depth int) (int, string, bool) {
	if depth > 16 || len(sig) == 0 {
		return 0, "", false
	}
	align := func(a int) int { return (off + a - 1) &^ (a - 1) }
	switch sig[0] {
	case 'y':
		if off+1 > end {
			return 0, "", false
		}
		return off + 1, sig[1:], true
	case 'n', 'q':
		off = align(2)
		if off+2 > end {
			return 0, "", false
		}
		return off + 2, sig[1:], true
	case 'b', 'i', 'u', 'h':
		off = align(4)
		if off+4 > end {
			return 0, "", false
		}
		return off + 4, sig[1:], true
	case 'x', 't', 'd':
		off = align(8)
		if off+8 > end {
			return 0, "", false
		}
		return off + 8, sig[1:], true
	case 's', 'o':
		off = align(4)
		if off+4 > end {
			return 0, "", false
		}
		n := uint64(order.u32(h[off:]))
		if uint64(off)+4+n+1 > uint64(end) {
			return 0, "", false
		}
		return off + 4 + int(n) + 1, sig[1:], true
	case 'g':
		if off+1 > end {
			return 0, "", false
		}
		n := int(h[off])
		if off+1+n+1 > end {
			return 0, "", false
		}
		return off + 1 + n + 1, sig[1:], true
	case 'v':
		if off+1 > end {
			return 0, "", false
		}
		sl := int(h[off])
		if off+1+sl+1 > end || h[off+1+sl] != 0 {
			return 0, "", false
		}
		inner := string(h[off+1 : off+1+sl])
		next, ok := skipHeaderValue(h, order, off+1+sl+1, end, inner, depth+1)
		return next, sig[1:], ok
	case 'a':
		el, rest, ok := splitOneSig(sig[1:])
		if !ok {
			return 0, "", false
		}
		off = align(4)
		if off+4 > end {
			return 0, "", false
		}
		n := uint64(order.u32(h[off:]))
		off += 4
		ea := alignOf(el)
		off = (off + ea - 1) &^ (ea - 1)
		if uint64(off)+n > uint64(end) {
			return 0, "", false
		}
		return off + int(n), rest, true
	case '(', '{':
		head, rest, ok := splitOneSig(sig)
		if !ok || len(head) < 3 {
			return 0, "", false
		}
		off = align(8)
		inner := head[1 : len(head)-1]
		for len(inner) > 0 {
			var next int
			next, inner, ok = skipOneType(h, order, off, end, inner, depth+1)
			if !ok {
				return 0, "", false
			}
			off = next
		}
		return off, rest, true
	}
	return 0, "", false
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
	for k, r := range c.extraReplies {
		closeFDs(r.fds)
		delete(c.extraReplies, k)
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

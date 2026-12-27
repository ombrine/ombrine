// Package x11 is a pure-Go X11 client speaking the core wire protocol
// directly over a unix or TCP socket (no Xlib, no cgo, no third-party X
// library). It implements a browser top-level window: MIT-MAGIC-COOKIE-1
// authentication, setup parsing, window creation with ICCCM/EWMH
// properties, MIT-SHM presentation on local servers (else PutImage,
// chunked, BIG-REQUESTS), keyboard
// mapping to DOM key values and text, cursor-font cursors and the
// CLIPBOARD selection.
//
// The connection uses little-endian client byte order; every length read
// from the server is bounds-checked, and X errors are logged, never fatal.
package x11

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var le = binary.LittleEndian

// Limits protecting against hostile servers.
const (
	maxSetupBytes = 8 << 20   // setup reply size cap
	maxReplyBytes = 128 << 20 // single reply cap (GetImage of a huge window)
	maxQueuedEvts = 50000     // event queue cap (oldest dropped beyond)
	replyChunk    = 1 << 20   // replies larger than this are buffered as they arrive
)

// Timeouts (variables so that tests can shorten them).
var (
	replyTimeout = 20 * time.Second
	writeTimeout = 30 * time.Second
	// closeFlushTimeout bounds how long Window.Close waits for the server
	// to acknowledge DestroyWindow before dropping the connection.
	closeFlushTimeout = 2 * time.Second
)

// keyRepeatMark is stored in the (unused) last byte of a KeyPress event
// that the reader identified as an auto-repeat.
const keyRepeatMark = 0xA5

// errMissingReply is delivered to a cookie whose request got no reply
// although a later request did. For a request without a reply sent
// "checked" (see sendChecked) it means success.
var errMissingReply = errors.New("x11: missing reply")

// ErrClosed is returned for requests on a closed connection.
var ErrClosed = errors.New("x11: connection closed")

// Error is an X protocol error reported by the server.
type Error struct {
	Code     byte
	Seq      uint16
	BadValue uint32
	Minor    uint16
	Major    byte
}

var errorNames = [...]string{"", "Request", "Value", "Window", "Pixmap", "Atom", "Cursor",
	"Font", "Match", "Drawable", "Access", "Alloc", "Colormap", "GContext", "IDChoice",
	"Name", "Length", "Implementation"}

func (e *Error) Error() string {
	name := "error " + strconv.Itoa(int(e.Code))
	if int(e.Code) < len(errorNames) && e.Code != 0 {
		name = "Bad" + errorNames[e.Code]
	}
	return fmt.Sprintf("x11: %s (major %d, minor %d, value 0x%x, seq %d)", name, e.Major, e.Minor, e.BadValue, e.Seq)
}

// Format is a pixmap format from the setup reply.
type Format struct {
	Depth, BitsPerPixel, ScanlinePad byte
}

// VisualType describes a visual.
type VisualType struct {
	ID                           uint32
	Class                        byte
	BitsPerRGB                   byte
	ColormapEntries              uint16
	RedMask, GreenMask, BlueMask uint32
}

// Visual classes.
const (
	visualTrueColor   = 4
	visualDirectColor = 5
)

// Depth lists the visuals available at one depth.
type Depth struct {
	Depth   byte
	Visuals []VisualType
}

// Screen is a screen from the setup reply.
type Screen struct {
	Root              uint32
	DefaultColormap   uint32
	WhitePixel        uint32
	BlackPixel        uint32
	Width, Height     uint16
	WidthMM, HeightMM uint16
	RootVisual        uint32
	RootDepth         byte
	Depths            []Depth
}

// Setup is the parsed connection setup reply.
type Setup struct {
	ProtocolMajor, ProtocolMinor uint16
	Release                      uint32
	ResourceIDBase               uint32
	ResourceIDMask               uint32
	MaxRequestLength             uint16 // in 4-byte units
	ImageByteOrder               byte   // 0 LSBFirst, 1 MSBFirst
	BitmapBitOrder               byte
	MinKeycode, MaxKeycode       byte
	Vendor                       string
	Formats                      []Format
	Screens                      []Screen
}

type replyResult struct {
	data []byte
	err  error
}

type cookie struct {
	seq     uint64
	ch      chan replyResult
	discard bool
}

// conn is a connection to an X server.
type conn struct {
	nc net.Conn

	wmu          sync.Mutex
	seq          uint64 // sequence number of the last request written
	sentSeq      atomic.Uint64
	lastReplySeq uint64 // last request that expects a reply

	mu       sync.Mutex
	pending  []*cookie
	closed   bool
	closeErr error
	evq      [][32]byte
	evDrop   int
	evCond   *sync.Cond
	done     chan struct{}

	setup     *Setup
	screen    *Screen
	screenNum int
	maxReqLen uint32 // in 4-byte units (bigreq-adjusted)
	bigReq    bool

	idMu    sync.Mutex
	nextID  uint32
	idShift uint
	idMax   uint32

	extMu        sync.Mutex
	exts         map[string]extInfo
	xkbEventBase byte // first XKEYBOARD event code (valid if xkbEvents)
	xkbEvents    bool // XKB map change events selected

	xi atomic.Pointer[xiState] // XInput2 scrolling (xinput2.go), nil when off

	intercept func(ev *[32]byte) bool // called by the reader (under mu); true consumes the event

	logf func(format string, args ...any)
}

// setIntercept installs a hook run on the reader goroutine for every
// event before it is queued. It must not block or issue requests.
func (c *conn) setIntercept(f func(ev *[32]byte) bool) {
	c.mu.Lock()
	c.intercept = f
	c.mu.Unlock()
}

type extInfo struct {
	present    bool
	major      byte
	firstEvent byte
	firstError byte
}

// parseDisplay splits a DISPLAY value "[proto/][host]:num[.screen]".
func parseDisplay(s string) (proto, host, num string, screen int, err error) {
	if s == "" {
		return "", "", "", 0, errors.New("x11: empty DISPLAY")
	}
	if i := strings.Index(s, "/"); i >= 0 && !strings.HasPrefix(s, "/") {
		proto, s = s[:i], s[i+1:]
	}
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", "", "", 0, fmt.Errorf("x11: bad DISPLAY %q", s)
	}
	host, rest := s[:i], s[i+1:]
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	num = rest
	if j := strings.Index(rest, "."); j >= 0 {
		num = rest[:j]
		if screen, err = strconv.Atoi(rest[j+1:]); err != nil || screen < 0 {
			return "", "", "", 0, fmt.Errorf("x11: bad screen in DISPLAY %q", s)
		}
	}
	if n, e := strconv.Atoi(num); e != nil || n < 0 || n > 59535 {
		return "", "", "", 0, fmt.Errorf("x11: bad display number in DISPLAY %q", s)
	}
	return proto, host, num, screen, nil
}

func dialDisplay(display string) (nc net.Conn, family uint16, addr []byte, num string, screen int, err error) {
	proto, host, num, screen, err := parseDisplay(display)
	if err != nil {
		return nil, 0, nil, "", 0, err
	}
	hostname, _ := os.Hostname()
	d := net.Dialer{Timeout: 5 * time.Second}
	n, _ := strconv.Atoi(num)
	tcp := func(h string) (net.Conn, uint16, []byte, error) {
		c, err := d.Dial("tcp", net.JoinHostPort(h, strconv.Itoa(6000+n)))
		if err != nil {
			return nil, 0, nil, err
		}
		fam, a := uint16(familyLocal), []byte(hostname)
		if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok && !ta.IP.IsLoopback() {
			if ip4 := ta.IP.To4(); ip4 != nil {
				fam, a = familyInternet, []byte(ip4)
			} else {
				fam, a = familyInternet6, []byte(ta.IP.To16())
			}
		}
		return c, fam, a, nil
	}
	switch {
	case strings.HasPrefix(host, "/"):
		// launchd-style path: the socket is the full string before .screen.
		c, err := d.Dial("unix", host+":"+num)
		return c, familyLocal, []byte(hostname), num, screen, err
	case proto == "tcp" || (host != "" && host != "unix"):
		if host == "" {
			host = "localhost"
		}
		c, fam, a, err := tcp(host)
		return c, fam, a, num, screen, err
	default:
		path := "/tmp/.X11-unix/X" + num
		c, err := d.Dial("unix", path)
		if err != nil {
			c, err = d.Dial("unix", "@"+path) // Linux abstract namespace
		}
		if err != nil && host == "" && proto == "" {
			if c2, fam, a, err2 := tcp("localhost"); err2 == nil {
				return c2, fam, a, num, screen, nil
			}
		}
		return c, familyLocal, []byte(hostname), num, screen, err
	}
}

// dial connects to the X server named by display ("" means $DISPLAY).
// A server that is resetting (Xorg/Xvfb regenerate when their last
// client disconnects) drops connections during setup; dial retries
// those a couple of times.
func dial(display string) (*conn, error) {
	if display == "" {
		display = os.Getenv("DISPLAY")
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
		}
		nc, family, addr, num, screen, err := dialDisplay(display)
		if err != nil {
			return nil, fmt.Errorf("x11: connect %q: %w", display, err)
		}
		authName, authData := lookupAuth(family, addr, num)
		c, err := newConn(nc, authName, authData, screen)
		if err == nil {
			return c, nil
		}
		nc.Close()
		lastErr = err
		if !errors.Is(err, errSetupIO) {
			break
		}
	}
	return nil, lastErr
}

// errSetupIO marks I/O failures during the setup handshake (retryable).
var errSetupIO = errors.New("x11: connection dropped during setup")

func pad4(n int) int { return (4 - n&3) & 3 }

// newConn performs the connection handshake on nc and starts the reader.
func newConn(nc net.Conn, authName string, authData []byte, screen int) (*conn, error) {
	c := &conn{nc: nc, done: make(chan struct{}), exts: map[string]extInfo{}, screenNum: screen}
	c.evCond = sync.NewCond(&c.mu)
	c.logf = log.Printf
	if os.Getenv("BROWSER_X11_QUIET") != "" {
		c.logf = func(string, ...any) {}
	}
	if len(authName) > 0xffff || len(authData) > 0xffff {
		authName, authData = "", nil
	}
	b := make([]byte, 12, 12+len(authName)+len(authData)+8)
	b[0] = 'l'
	le.PutUint16(b[2:], 11)
	le.PutUint16(b[4:], 0)
	le.PutUint16(b[6:], uint16(len(authName)))
	le.PutUint16(b[8:], uint16(len(authData)))
	b = append(b, authName...)
	b = append(b, make([]byte, pad4(len(authName)))...)
	b = append(b, authData...)
	b = append(b, make([]byte, pad4(len(authData)))...)
	nc.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := nc.Write(b); err != nil {
		return nil, fmt.Errorf("%w: write: %w", errSetupIO, err)
	}
	var hdr [8]byte
	if _, err := io.ReadFull(nc, hdr[:]); err != nil {
		return nil, fmt.Errorf("%w: read: %w", errSetupIO, err)
	}
	extra := int(le.Uint16(hdr[6:])) * 4
	if extra > maxSetupBytes {
		return nil, errors.New("x11: setup reply too large")
	}
	body := make([]byte, extra)
	if _, err := io.ReadFull(nc, body); err != nil {
		return nil, fmt.Errorf("x11: setup read: %w", err)
	}
	nc.SetDeadline(time.Time{})
	switch hdr[0] {
	case 0:
		n := int(hdr[1])
		if n > len(body) {
			n = len(body)
		}
		return nil, fmt.Errorf("x11: connection refused by server: %s", strings.TrimSpace(string(body[:n])))
	case 2:
		return nil, fmt.Errorf("x11: server requires further authentication: %s", strings.TrimSpace(strings.TrimRight(string(body), "\x00")))
	case 1:
	default:
		return nil, fmt.Errorf("x11: bad setup status %d", hdr[0])
	}
	s, err := parseSetup(body)
	if err != nil {
		return nil, err
	}
	s.ProtocolMajor = le.Uint16(hdr[2:])
	s.ProtocolMinor = le.Uint16(hdr[4:])
	c.setup = s
	if len(s.Screens) == 0 {
		return nil, errors.New("x11: server reports no screens")
	}
	if c.screenNum >= len(s.Screens) {
		c.screenNum = 0
	}
	c.screen = &s.Screens[c.screenNum]
	c.maxReqLen = uint32(s.MaxRequestLength)
	if c.maxReqLen < 4096 {
		// The protocol guarantees at least 4096 units.
		c.maxReqLen = 4096
	}
	mask := s.ResourceIDMask
	if mask == 0 {
		return nil, errors.New("x11: empty resource id mask")
	}
	for mask&1 == 0 {
		mask >>= 1
		c.idShift++
	}
	c.idMax = mask
	c.nextID = 1
	go c.readLoop()
	return c, nil
}

// rd is a bounds-checked little-endian reader.
type rd struct {
	b   []byte
	off int
	err bool
}

func (r *rd) need(n int) bool {
	if r.err || n < 0 || r.off+n > len(r.b) {
		r.err = true
		return false
	}
	return true
}
func (r *rd) u8() byte {
	if !r.need(1) {
		return 0
	}
	v := r.b[r.off]
	r.off++
	return v
}
func (r *rd) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := le.Uint16(r.b[r.off:])
	r.off += 2
	return v
}
func (r *rd) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := le.Uint32(r.b[r.off:])
	r.off += 4
	return v
}
func (r *rd) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	v := r.b[r.off : r.off+n]
	r.off += n
	return v
}
func (r *rd) skip(n int) { r.bytes(n) }

func parseSetup(b []byte) (*Setup, error) {
	r := &rd{b: b}
	s := &Setup{}
	s.Release = r.u32()
	s.ResourceIDBase = r.u32()
	s.ResourceIDMask = r.u32()
	r.skip(4) // motion buffer size
	vlen := int(r.u16())
	s.MaxRequestLength = r.u16()
	nscreens := int(r.u8())
	nformats := int(r.u8())
	s.ImageByteOrder = r.u8()
	s.BitmapBitOrder = r.u8()
	r.skip(2) // scanline unit, pad
	s.MinKeycode = r.u8()
	s.MaxKeycode = r.u8()
	r.skip(4)
	s.Vendor = string(r.bytes(vlen))
	r.skip(pad4(vlen))
	for i := 0; i < nformats && !r.err; i++ {
		f := Format{Depth: r.u8(), BitsPerPixel: r.u8(), ScanlinePad: r.u8()}
		r.skip(5)
		s.Formats = append(s.Formats, f)
	}
	for i := 0; i < nscreens && !r.err; i++ {
		var sc Screen
		sc.Root = r.u32()
		sc.DefaultColormap = r.u32()
		sc.WhitePixel = r.u32()
		sc.BlackPixel = r.u32()
		r.skip(4) // current input masks
		sc.Width = r.u16()
		sc.Height = r.u16()
		sc.WidthMM = r.u16()
		sc.HeightMM = r.u16()
		r.skip(4) // min/max installed maps
		sc.RootVisual = r.u32()
		r.skip(2) // backing stores, save unders
		sc.RootDepth = r.u8()
		ndepths := int(r.u8())
		for j := 0; j < ndepths && !r.err; j++ {
			var d Depth
			d.Depth = r.u8()
			r.skip(1)
			nv := int(r.u16())
			r.skip(4)
			if !r.need(nv * 24) {
				break
			}
			for k := 0; k < nv; k++ {
				var v VisualType
				v.ID = r.u32()
				v.Class = r.u8()
				v.BitsPerRGB = r.u8()
				v.ColormapEntries = r.u16()
				v.RedMask = r.u32()
				v.GreenMask = r.u32()
				v.BlueMask = r.u32()
				r.skip(4)
				d.Visuals = append(d.Visuals, v)
			}
			sc.Depths = append(sc.Depths, d)
		}
		s.Screens = append(s.Screens, sc)
	}
	if r.err {
		return nil, errors.New("x11: truncated setup reply")
	}
	return s, nil
}

// newID allocates a resource id.
func (c *conn) newID() (uint32, error) {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	if c.nextID > c.idMax {
		return 0, errors.New("x11: out of resource ids")
	}
	id := c.setup.ResourceIDBase | (c.nextID << c.idShift)
	c.nextID++
	return id, nil
}

// --- request encoding ---

// req builds a request. The 4-byte header length is filled in by send.
type req struct{ b []byte }

func newReq(opcode, data byte, sizeHint int) *req {
	r := &req{b: make([]byte, 4, 4+sizeHint)}
	r.b[0] = opcode
	r.b[1] = data
	return r
}
func (r *req) u8(v byte) *req    { r.b = append(r.b, v); return r }
func (r *req) u16(v uint16) *req { r.b = le.AppendUint16(r.b, v); return r }
func (r *req) u32(v uint32) *req { r.b = le.AppendUint32(r.b, v); return r }
func (r *req) i16(v int16) *req  { return r.u16(uint16(v)) }
func (r *req) zero(n int) *req   { r.b = append(r.b, make([]byte, n)...); return r }
func (r *req) bytes(p []byte) *req {
	r.b = append(r.b, p...)
	return r
}
func (r *req) str(s string) *req { r.b = append(r.b, s...); return r }
func (r *req) pad() *req         { return r.zero(pad4(len(r.b))) }

var errRequestTooLarge = errors.New("x11: request exceeds maximum request length")

// maxRequestBytes returns the largest request size (bytes) we may send.
func (c *conn) maxRequestBytes() int {
	return int(c.maxReqLen) * 4
}

// send writes a request. If wantReply, the returned cookie receives the
// reply or error. tail, if non-nil, is appended to the request body
// without copying (used for image data); len(r.b)+len(tail) must be a
// multiple of 4.
func (c *conn) send(r *req, tail []byte, wantReply bool) (*cookie, error) {
	return c.sendOOBHook(r, tail, nil, wantReply, nil)
}

// sendOOB is send with ancillary data (SCM_RIGHTS file descriptors)
// written together with the request; oob needs a unix socket.
func (c *conn) sendOOB(r *req, tail, oob []byte, wantReply bool) (*cookie, error) {
	return c.sendOOBHook(r, tail, oob, wantReply, nil)
}

// sendVoidHook sends a request without a reply, invoking onSeq with the
// assigned 64-bit sequence number before writing to the socket. onSeq
// must be fast and must not send requests.
func (c *conn) sendVoidHook(r *req, onSeq func(uint64)) error {
	_, err := c.sendOOBHook(r, nil, nil, false, onSeq)
	return err
}

func (c *conn) sendOOBHook(r *req, tail, oob []byte, wantReply bool, onSeq func(uint64)) (*cookie, error) {
	var uc *net.UnixConn
	if len(oob) > 0 {
		var ok bool
		if uc, ok = c.nc.(*net.UnixConn); !ok || len(tail) > 0 {
			return nil, errors.New("x11: cannot pass file descriptors on this connection")
		}
	}
	total := len(r.b) + len(tail)
	if total%4 != 0 {
		return nil, errors.New("x11: internal error: unpadded request")
	}
	words := total / 4
	var hdr []byte
	switch {
	case words <= 0xffff:
		le.PutUint16(r.b[2:], uint16(words))
		hdr = r.b
	case c.bigReq && uint32(words+1) <= c.maxReqLen:
		hdr = make([]byte, 8, len(r.b)+4)
		hdr[0], hdr[1] = r.b[0], r.b[1]
		le.PutUint32(hdr[4:], uint32(words+1))
		hdr = append(hdr, r.b[4:]...)
	default:
		return nil, errRequestTooLarge
	}
	if uint32(words) > c.maxReqLen && !(c.bigReq && uint32(words+1) <= c.maxReqLen) {
		return nil, errRequestTooLarge
	}

	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.mu.Unlock()

	// Keep reply-expecting requests within 2^16 of each other so that
	// 16-bit sequence numbers in replies/errors are unambiguous.
	if !wantReply && c.seq-c.lastReplySeq >= 60000 {
		sync := newReq(opGetInputFocus, 0, 0)
		le.PutUint16(sync.b[2:], 1)
		c.seq++
		c.sentSeq.Store(c.seq)
		c.lastReplySeq = c.seq
		c.addPending(&cookie{seq: c.seq, discard: true})
		if err := c.write(sync.b, nil); err != nil {
			return nil, err
		}
	}
	c.seq++
	c.sentSeq.Store(c.seq)
	if onSeq != nil {
		onSeq(c.seq)
	}
	var ck *cookie
	if wantReply {
		ck = &cookie{seq: c.seq, ch: make(chan replyResult, 1)}
		c.lastReplySeq = c.seq
		c.addPending(ck)
	}
	if uc != nil {
		if err := c.writeOOB(uc, hdr, oob); err != nil {
			return nil, err
		}
		return ck, nil
	}
	if err := c.write(hdr, tail); err != nil {
		return nil, err
	}
	return ck, nil
}

// writeOOB writes a request with ancillary data (called with wmu).
func (c *conn) writeOOB(uc *net.UnixConn, b, oob []byte) error {
	uc.SetWriteDeadline(time.Now().Add(writeTimeout))
	n, _, err := uc.WriteMsgUnix(b, oob, nil)
	if err == nil && n < len(b) {
		_, err = uc.Write(b[n:])
	}
	if err != nil {
		c.shutdown(fmt.Errorf("x11: write: %w", err))
		return ErrClosed
	}
	return nil
}

// sendChecked sends a request that has no reply in a way that reports
// its X error: the request is registered like one expecting a reply and
// followed by a GetInputFocus. Waiting on the returned cookie yields the
// request's *Error, or errMissingReply (success) once the GetInputFocus
// reply arrives. oob may carry file descriptors (unix sockets only).
func (c *conn) sendChecked(r *req, oob []byte) (*cookie, error) {
	ck, err := c.sendOOB(r, nil, oob, true)
	if err != nil {
		return nil, err
	}
	// The fence's own reply is not awaited (its cookie channel is
	// buffered, so the reader never blocks on it).
	if _, err := c.send(newReq(opGetInputFocus, 0, 0), nil, true); err != nil {
		return nil, err
	}
	return ck, nil
}

// checkedResult interprets the outcome of a cookie from sendChecked.
func checkedResult(data []byte, err error) error {
	if err == errMissingReply || (err == nil && data != nil) {
		return nil
	}
	return err
}

func (c *conn) addPending(ck *cookie) {
	c.mu.Lock()
	c.pending = append(c.pending, ck)
	c.mu.Unlock()
}

func (c *conn) write(a, b []byte) error {
	c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	var err error
	if len(b) == 0 {
		_, err = c.nc.Write(a)
	} else {
		bufs := net.Buffers{a, b}
		_, err = bufs.WriteTo(c.nc)
	}
	if err != nil {
		c.shutdown(fmt.Errorf("x11: write: %w", err))
		return ErrClosed
	}
	return nil
}

// sendVoid sends a request without reply; errors arrive asynchronously
// and are logged.
func (c *conn) sendVoid(r *req) error {
	_, err := c.send(r, nil, false)
	return err
}

// roundTrip sends a request and waits for its reply.
func (c *conn) roundTrip(r *req) ([]byte, error) {
	ck, err := c.send(r, nil, true)
	if err != nil {
		return nil, err
	}
	return c.wait(ck)
}

func (c *conn) wait(ck *cookie) ([]byte, error) {
	t := time.NewTimer(replyTimeout)
	defer t.Stop()
	select {
	case res := <-ck.ch:
		return res.data, res.err
	case <-c.done:
		// The reader may have delivered just before closing.
		select {
		case res := <-ck.ch:
			return res.data, res.err
		default:
		}
		return nil, c.closeError()
	case <-t.C:
		return nil, errors.New("x11: timeout waiting for reply")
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

// sync waits until the server has processed all previous requests.
func (c *conn) sync() error {
	_, err := c.roundTrip(newReq(opGetInputFocus, 0, 0))
	return err
}

// --- reading ---

func (c *conn) readLoop() {
	var hdr [32]byte
	var xiBuf []byte // variable part of XInput2 events
	br := bufio.NewReaderSize(c.nc, 64<<10)
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			c.shutdown(fmt.Errorf("x11: read: %w", err))
			return
		}
		switch hdr[0] {
		case 0: // error
			e := &Error{Code: hdr[1], Seq: le.Uint16(hdr[2:]), BadValue: le.Uint32(hdr[4:]),
				Minor: le.Uint16(hdr[8:]), Major: hdr[10]}
			if ck := c.takeForError(e.Seq); ck != nil {
				if !ck.discard {
					ck.ch <- replyResult{err: e}
				}
			} else {
				c.logf("%v", e)
			}
		case 1: // reply
			extra := uint64(le.Uint32(hdr[4:])) * 4
			seq := le.Uint16(hdr[2:])
			ck := c.takeForReply(seq)
			if extra > maxReplyBytes {
				// Keep the stream in sync, but refuse to buffer it.
				if _, err := io.CopyN(io.Discard, br, int64(extra)); err != nil {
					c.shutdown(fmt.Errorf("x11: read: %w", err))
					return
				}
				if ck != nil && !ck.discard {
					ck.ch <- replyResult{err: errors.New("x11: reply too large")}
				}
				continue
			}
			if ck != nil && !ck.discard {
				data, err := readReply(br, hdr[:], extra)
				if err != nil {
					c.shutdown(fmt.Errorf("x11: read: %w", err))
					return
				}
				ck.ch <- replyResult{data: data}
			} else {
				if extra > 0 {
					if _, err := io.CopyN(io.Discard, br, int64(extra)); err != nil {
						c.shutdown(fmt.Errorf("x11: read: %w", err))
						return
					}
				}
				if ck == nil {
					c.logf("x11: unexpected reply seq %d", seq)
				}
			}
		default: // event
			if hdr[0]&0x7f == evGenericEvent {
				extra := int64(le.Uint32(hdr[4:])) * 4
				if extra > maxReplyBytes {
					c.shutdown(errors.New("x11: generic event too large"))
					return
				}
				if st := c.xi.Load(); st != nil && hdr[1] == st.major && extra <= xiMaxEvent {
					if int64(cap(xiBuf)) < extra {
						xiBuf = make([]byte, extra)
					}
					xiBuf = xiBuf[:extra]
					if _, err := io.ReadFull(br, xiBuf); err != nil {
						c.shutdown(fmt.Errorf("x11: read: %w", err))
						return
					}
					if ev, ok := st.queueEntry(&hdr, xiBuf); ok {
						c.pushEvent(ev)
					}
					continue
				}
				if _, err := io.CopyN(io.Discard, br, extra); err != nil {
					c.shutdown(fmt.Errorf("x11: read: %w", err))
					return
				}
				continue
			}
			if hdr[0]&0x7f == evKeyRelease && br.Buffered() >= 32 {
				// Fold auto-repeat Release+Press pairs (same keycode, time
				// and window) when both arrived together: drop the release
				// and mark the press as a repeat in its unused last byte.
				if next, err := br.Peek(32); err == nil && next[0]&0x7f == evKeyPress &&
					next[1] == hdr[1] && le.Uint32(next[4:]) == le.Uint32(hdr[4:]) &&
					le.Uint32(next[12:]) == le.Uint32(hdr[12:]) {
					var press [32]byte
					copy(press[:], next)
					br.Discard(32)
					press[31] = keyRepeatMark
					c.pushEvent(press)
					continue
				}
			}
			if hdr[0]&0x7f == evSelectionClear {
				// Store the widened 64-bit sequence in the unused tail
				// bytes (16..31) so handleSelectionClear can ignore
				// stale clears from before a newer SetSelectionOwner.
				le.PutUint64(hdr[24:], widenSeq(c.sentSeq.Load(), le.Uint16(hdr[2:])))
			}
			c.pushEvent(hdr)
		}
	}
}

// widenSeq expands a 16-bit X11 event sequence number to 64 bits given
// sent (the latest request sequence written to the server). Because
// send keeps gaps below 2^16, the unique value <= sent with low 16 bits
// equal to seq16 is exact across wraparound.
func widenSeq(sent uint64, seq16 uint16) uint64 {
	delta := uint16(uint16(sent) - seq16)
	if uint64(delta) > sent {
		return uint64(seq16)
	}
	return sent - uint64(delta)
}

// readReply reads the extra bytes of a reply after its 32-byte header.
// The length comes from the server: small replies are allocated at once,
// larger ones grow with the bytes that actually arrive, so a header alone
// cannot make the client reserve up to maxReplyBytes.
func readReply(r io.Reader, hdr []byte, extra uint64) ([]byte, error) {
	if extra <= replyChunk {
		data := make([]byte, 32+extra)
		copy(data, hdr)
		_, err := io.ReadFull(r, data[32:])
		return data, err
	}
	var buf bytes.Buffer
	buf.Grow(32 + replyChunk)
	buf.Write(hdr)
	if _, err := io.CopyN(&buf, r, int64(extra)); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf.Bytes(), nil
}

// takeForReply pops the pending cookie matching a reply's sequence.
// Cookies before it (which should have received a reply but didn't) are
// failed.
func (c *conn) takeForReply(seq uint16) *cookie {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, ck := range c.pending {
		if uint16(ck.seq) == seq {
			for _, old := range c.pending[:i] {
				if !old.discard {
					old.ch <- replyResult{err: errMissingReply}
				}
			}
			c.pending = c.pending[i+1:]
			return ck
		}
	}
	return nil
}

// takeForError pops the head cookie if the error belongs to it. Errors for
// requests without replies return nil.
func (c *conn) takeForError(seq uint16) *cookie {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) > 0 && uint16(c.pending[0].seq) == seq {
		ck := c.pending[0]
		c.pending = c.pending[1:]
		return ck
	}
	return nil
}

func (c *conn) pushEvent(ev [32]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.intercept != nil && c.intercept(&ev) {
		return
	}
	code := ev[0] & 0x7f
	if n := len(c.evq); n > 0 && code == evMotionNotify && c.evq[n-1][0]&0x7f == evMotionNotify &&
		le.Uint32(c.evq[n-1][12:]) == le.Uint32(ev[12:]) && le.Uint16(c.evq[n-1][28:]) == le.Uint16(ev[28:]) {
		// Coalesce consecutive motion with identical button/modifier state.
		c.evq[n-1] = ev
		return
	}
	if n := len(c.evq); n > 0 && mergeXI(&c.evq[n-1], &ev) {
		return
	}
	if len(c.evq) >= maxQueuedEvts {
		copy(c.evq, c.evq[1:])
		c.evq = c.evq[:len(c.evq)-1]
		if c.evDrop == 0 {
			c.logf("x11: event queue overflow, dropping events")
		}
		c.evDrop++
	}
	c.evq = append(c.evq, ev)
	c.evCond.Signal()
}

// nextEvent blocks for the next event; ok is false once the connection is
// closed and the queue drained.
func (c *conn) nextEvent() (ev [32]byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.evq) == 0 && !c.closed {
		c.evCond.Wait()
	}
	if len(c.evq) == 0 {
		return ev, false
	}
	ev = c.evq[0]
	c.evq = c.evq[1:]
	if len(c.evq) == 0 {
		c.evq = nil // release backing array
	}
	return ev, true
}

// peekEvent returns the next queued event without removing it.
func (c *conn) peekEvent() (ev [32]byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.evq) == 0 {
		return ev, false
	}
	return c.evq[0], true
}

// dropEvent removes the head event (after peekEvent).
func (c *conn) dropEvent() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.evq) > 0 {
		c.evq = c.evq[1:]
	}
}

func (c *conn) shutdown(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pend := c.pending
	c.pending = nil
	c.evCond.Broadcast()
	c.mu.Unlock()
	close(c.done)
	c.nc.Close()
	for _, ck := range pend {
		if !ck.discard {
			select {
			case ck.ch <- replyResult{err: ErrClosed}:
			default:
			}
		}
	}
}

func (c *conn) close() error {
	c.shutdown(ErrClosed)
	return nil
}

func (c *conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

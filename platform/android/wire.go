package android

import (
	"encoding/binary"
	"errors"
	"math"
)

// Wire format (android/PROTOCOL.md): every message is a 12-byte header
// of three big-endian uint32 (type, number of file descriptors attached,
// payload length) followed by the payload. File descriptors travel as
// SCM_RIGHTS ancillary data sent with the message's first byte; the
// receiver keeps them in a FIFO and takes nfds of them per message.

// ProtocolVersion is the version both sides announce in HELLO.
const ProtocolVersion = 1

// Bounds.
const (
	headerLen  = 12
	MaxPayload = 1 << 20 // per message
	MaxFDs     = 8       // per message
	maxQueued  = 32      // received fds waiting for their message
	maxString  = MaxPayload
	maxDim     = 16384 // surface width or height, device px
	maxPixels  = 64 << 20
)

// Message types, shell to Go.
const (
	sHello     = 1  // version u32, sdk u32, token str
	sConfig    = 2  // see parseConfig
	sTouch     = 3  // see parseTouch
	sKey       = 4  // down, keycode, scancode, unicode, meta, repeat, seq, time
	sCommit    = 5  // cursor i32, text str
	sCompose   = 6  // cursor i32, text str
	sFinish    = 7  // (finishComposingText)
	sDelete    = 8  // before u32, after u32 (UTF-16 units)
	sAction    = 9  // editor action u32
	sSelect    = 10 // start i32, end i32
	sRegion    = 11 // start i32, end i32
	sAck       = 12 // gen u32, buf u32
	sBack      = 13 //
	sLifecycle = 14 // state u32 (LifecycleState)
	sTrim      = 15 // level u32 (ComponentCallbacks2.TRIM_MEMORY_*)
	sIntent    = 16 // kind u32 (1 view, 2 send text), text str
	sReply     = 17 // req u32, status u32, n u32, n × str; nfds fds for the items
	sNetwork   = 18 // dns str, private str (as OMBRINE_PRIVATE_DNS), metered u32
	sNotifyEv  = 19 // id u32, event u32 (hostsvc.Notify*)
	sLocales   = 20 // str (comma-separated BCP 47)
	sOOMAdj    = 21 // adj i32: the shell's oom_score_adj
	sDebug     = 22 // kind u32; 1 fd (a pipe the browser writes the dump into)
	sLoginFill = 23 // seq u32, field u32, value str (iOS)
	sLoginText = 24 // seq u32, text str (iOS): COMMIT for a sign-in field
)

// Message types, Go to shell.
const (
	gHello       = 101 // version u32, pid u32
	gBuffers     = 102 // Android: w, h, stride, gen, nbuf, size + 1 fd (memfd); iOS: w, h, stride, gen, nbuf, size + nbuf × {addr u64, bufSize u64} (0 fds)
	gFrame       = 103 // gen, buf, x0, y0, x1, y1, seq, renderMicros
	gTitle       = 104 // str
	gTextInput   = 105 // see textInputPayload
	gClipSet     = 106 // str
	gRequest     = 107 // req u32, kind u32, flags u32, n u32, n × str
	gOpenURI     = 108 // str
	gShare       = 109 // title str, text str
	gNotify      = 110 // id u32, flags u32, title str, body str, source str
	gNotifyDone  = 111 // id u32
	gFullscreen  = 112 // on u32
	gLog         = 113 // str
	gMoveToBack  = 114 //
	gHaptic      = 115 // kind u32 (1 long press)
	gOpenFile    = 116 // mime str; 1 fd (superseded by reqOpenFile, which answers; the shell still accepts it)
	gVideoLayers = 117 // count u32 (0..4), then count × {id, dst(4), clip(4), flags, z}
	gSecure      = 118 // on u32 (1 sets FLAG_SECURE, 0 clears it)
	gLoginHint   = 119 // field u32, pair u32, seq u32, origin str (iOS)
)

// Request kinds (gRequest), answered by sReply with the same req id.
const (
	reqClipboard      = 1  // → 1 item: the clipboard text
	reqOpenFiles      = 2  // flags 1 multiple; items: MIME types → n items (display names) + n fds
	reqCreate         = 3  // items: name, MIME type → 1 item (display name) + 1 fd (read-write)
	reqProtect        = 4  // items: vault id, key → 1 item: blob
	reqUnprotect      = 5  // items: vault id, blob → 1 item: key
	reqDownload       = 6  // items: name, MIME type; 1 fd (the finished file, read-only) → 1 item (content URI)
	reqDefault        = 7  // no items: ask for the default-browser role → OK, Cancelled
	reqOpenFile       = 8  // items: MIME type, name; 1 fd (a regular file for ACTION_VIEW) → OK at once, NotFound: no app
	reqCaptureDevices = 12 // no items → 6*N items (kind, id, label, facing, default, formats)
	reqCapturePerm    = 13 // 1 item ("camera"|"microphone") → OK, Cancelled
	reqAudioCapture   = 14 // flags 1 voice; items: id, rate, ch, frames; 1 fd (stream socket) → 2 items: rate, procFlags
	reqVideoCapture   = 15 // items: id, w, h, fps; 1 fd (stream socket) → 3 items: w, h, fps
)

// Reply statuses.
const (
	replyOK        = 0
	replyCancelled = 1
	replyError     = 2 // items[0], when present, is the error text
	replyNotFound  = 3
)

var errProto = errors.New("android: protocol error")

// msg is one decoded message.
type msg struct {
	typ uint32
	p   []byte
	fds []int
}

// framer splits a byte stream plus a FIFO of received fds into
// messages. It owns the fds it holds: closeAll closes them.
type framer struct {
	buf []byte
	fds []int
}

// feed appends received bytes and fds. It fails (and the connection must
// be closed) when too many fds are queued.
func (f *framer) feed(b []byte, fds []int) error {
	f.buf = append(f.buf, b...)
	f.fds = append(f.fds, fds...)
	if len(f.fds) > maxQueued {
		return errProto
	}
	return nil
}

// next returns the next complete message, ok false when more bytes are
// needed, or an error for a malformed stream. The returned fds belong to
// the caller.
func (f *framer) next() (m msg, ok bool, err error) {
	if len(f.buf) < headerLen {
		return msg{}, false, nil
	}
	typ := binary.BigEndian.Uint32(f.buf)
	nfd := binary.BigEndian.Uint32(f.buf[4:])
	n := binary.BigEndian.Uint32(f.buf[8:])
	if n > MaxPayload || nfd > MaxFDs {
		return msg{}, false, errProto
	}
	if len(f.buf) < headerLen+int(n) {
		return msg{}, false, nil
	}
	if int(nfd) > len(f.fds) {
		// the fds are sent with the message's first byte, so they
		// have arrived by now
		return msg{}, false, errProto
	}
	m.typ = typ
	m.p = append([]byte(nil), f.buf[headerLen:headerLen+int(n)]...)
	if nfd > 0 {
		m.fds = append([]int(nil), f.fds[:nfd]...)
		f.fds = append(f.fds[:0], f.fds[nfd:]...)
	}
	rest := len(f.buf) - headerLen - int(n)
	copy(f.buf, f.buf[headerLen+int(n):])
	f.buf = f.buf[:rest]
	if cap(f.buf) > 4*MaxPayload && rest < MaxPayload {
		f.buf = append([]byte(nil), f.buf...)
	}
	return m, true, nil
}

// encode builds a message.
func encode(typ uint32, nfd int, p []byte) []byte {
	b := make([]byte, headerLen, headerLen+len(p))
	binary.BigEndian.PutUint32(b, typ)
	binary.BigEndian.PutUint32(b[4:], uint32(nfd))
	binary.BigEndian.PutUint32(b[8:], uint32(len(p)))
	return append(b, p...)
}

// enc is a payload builder.
type enc struct{ b []byte }

func (e *enc) u32(v uint32) *enc { e.b = binary.BigEndian.AppendUint32(e.b, v); return e }
func (e *enc) u64(v uint64) *enc { e.b = binary.BigEndian.AppendUint64(e.b, v); return e }
func (e *enc) i32(v int) *enc {
	if v > math.MaxInt32 {
		v = math.MaxInt32
	} else if v < math.MinInt32 {
		v = math.MinInt32
	}
	return e.u32(uint32(int32(v)))
}
func (e *enc) bool(v bool) *enc {
	if v {
		return e.u32(1)
	}
	return e.u32(0)
}

// str appends a length-prefixed string, clipped so the message stays
// under MaxPayload (on a UTF-8 boundary).
func (e *enc) str(s string) *enc {
	room := MaxPayload - len(e.b) - 4
	if room < 0 {
		return e
	}
	if len(s) > room {
		s = clipUTF8(s, room)
	}
	e.u32(uint32(len(s)))
	e.b = append(e.b, s...)
	return e
}

func (e *enc) bytes(s []byte) *enc { return e.str(string(s)) }

// dec reads a payload; errors are sticky (ok turns false and every
// later read returns zero).
type dec struct {
	b  []byte
	ok bool
}

func newDec(p []byte) *dec { return &dec{b: p, ok: true} }

func (d *dec) u32() uint32 {
	if !d.ok || len(d.b) < 4 {
		d.ok = false
		return 0
	}
	v := binary.BigEndian.Uint32(d.b)
	d.b = d.b[4:]
	return v
}

func (d *dec) u64() uint64 {
	if !d.ok || len(d.b) < 8 {
		d.ok = false
		return 0
	}
	v := binary.BigEndian.Uint64(d.b)
	d.b = d.b[8:]
	return v
}

func (d *dec) i32() int { return int(int32(d.u32())) }

// f32 reads a float32, mapping NaN and infinities to 0.
func (d *dec) f32() float64 {
	v := float64(math.Float32frombits(d.u32()))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func (d *dec) str(max int) string {
	n := d.u32()
	if !d.ok || uint64(n) > uint64(len(d.b)) || int(n) > max {
		d.ok = false
		return ""
	}
	s := string(d.b[:n])
	d.b = d.b[n:]
	return s
}

func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xc0 == 0x80 {
		n--
	}
	return s[:n]
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

package android

import (
	"strings"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

// Typed decoding of the shell's messages. Every parser validates and
// clamps what it returns; a malformed payload gives ok false and the
// message is ignored (logged), never a panic.

// hello is the shell's HELLO.
type hello struct {
	version int
	sdk     int
	token   string
}

func parseHello(p []byte) (h hello, ok bool) {
	d := newDec(p)
	h.version = int(d.u32())
	h.sdk = int(d.u32())
	h.token = d.str(256)
	return h, d.ok && h.version >= 1 && h.sdk >= 0 && h.sdk < 1000
}

// config is the shell's CONFIG: surface size and display metrics, sent
// at start and on every change (rotation, keyboard, dark mode).
type config struct {
	w, h             int     // surface, device px
	dpi              float64 // densityDpi
	fontScale        float64 // Configuration.fontScale
	dark             bool
	screenW, screenH int    // whole display, device px
	insets           [4]int // system bars and cutout around the surface: left, top, right, bottom (device px)
	ime              int    // keyboard height covering the window bottom (device px)
	orientation      int    // 1 portrait, 2 landscape
}

func parseConfig(p []byte) (c config, ok bool) {
	d := newDec(p)
	c.w, c.h = d.i32(), d.i32()
	c.dpi = float64(d.i32()) / 1000
	c.fontScale = float64(d.i32()) / 1000
	c.dark = d.u32() != 0
	c.screenW, c.screenH = d.i32(), d.i32()
	for i := range c.insets {
		c.insets[i] = clampInt(d.i32(), 0, maxDim)
	}
	c.ime = clampInt(d.i32(), 0, maxDim)
	c.orientation = d.i32()
	if !d.ok || c.w <= 0 || c.h <= 0 || c.w > maxDim || c.h > maxDim || c.w*c.h > maxPixels {
		return config{}, false
	}
	if c.dpi < 60 || c.dpi > 2000 {
		c.dpi = 160
	}
	if c.fontScale < 0.5 || c.fontScale > 4 {
		c.fontScale = 1
	}
	if c.screenW <= 0 || c.screenH <= 0 || c.screenW > maxDim || c.screenH > maxDim {
		c.screenW, c.screenH = c.w, c.h
	}
	return c, true
}

// Android MotionEvent actions.
const (
	actDown        = 0
	actUp          = 1
	actMove        = 2
	actCancel      = 3
	actPointerDown = 5
	actPointerUp   = 6
)

// Android MotionEvent tool types.
const (
	toolUnknown = 0
	toolFinger  = 1
	toolStylus  = 2
	toolMouse   = 3
	toolEraser  = 4
)

type touchPointer struct {
	id       int
	x, y     float64
	pressure float64
	size     float64 // touch major axis, device px
	tool     int
}

// touch is one MotionEvent: all pointers currently down.
type touch struct {
	action int
	index  int // pointer index of ACTION_POINTER_DOWN/UP
	time   int64
	seq    uint32
	meta   int
	ptrs   []touchPointer
}

func parseTouch(p []byte) (t touch, ok bool) {
	d := newDec(p)
	t.action = int(d.u32())
	t.index = int(d.u32())
	t.time = int64(d.u32())
	t.seq = d.u32()
	t.meta = int(d.u32())
	n := int(d.u32())
	if !d.ok || n < 1 || n > 10 { // ptypes.MaxTouchPoints
		return touch{}, false
	}
	t.ptrs = make([]touchPointer, n)
	for i := range t.ptrs {
		tp := &t.ptrs[i]
		tp.id = d.i32()
		tp.x = clampF(d.f32(), -maxDim, 2*maxDim)
		tp.y = clampF(d.f32(), -maxDim, 2*maxDim)
		tp.pressure = clampF(d.f32(), 0, 1)
		tp.size = clampF(d.f32(), 0, maxDim)
		tp.tool = int(d.u32())
		if tp.id < 0 || tp.id > 255 {
			return touch{}, false
		}
	}
	if !d.ok {
		return touch{}, false
	}
	switch t.action {
	case actDown, actUp, actMove, actCancel:
		t.index = 0
	case actPointerDown, actPointerUp:
		if n < 2 || t.index < 0 || t.index >= n {
			return touch{}, false
		}
	default:
		return touch{}, false
	}
	return t, true
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// key is an Android KeyEvent.
type key struct {
	down     bool
	code     int
	scancode int
	unicode  rune
	meta     int
	repeat   int
	seq      uint32
}

func parseKey(p []byte) (k key, ok bool) {
	d := newDec(p)
	k.down = d.u32() != 0
	k.code = int(d.u32())
	k.scancode = int(d.u32())
	k.unicode = rune(d.u32())
	k.meta = int(d.u32())
	k.repeat = int(d.u32())
	k.seq = d.u32()
	if !d.ok || k.code < 0 || k.code > 1000 {
		return key{}, false
	}
	if k.unicode < 0 || !utf8.ValidRune(k.unicode) {
		k.unicode = 0
	}
	return k, true
}

// imeText is COMMIT and COMPOSE: text with Android's newCursorPosition.
type imeText struct {
	cursor int
	text   string
}

const maxIMEText = 64 << 10

func parseIMEText(p []byte) (t imeText, ok bool) {
	d := newDec(p)
	t.cursor = d.i32()
	t.text = d.str(maxIMEText)
	if !d.ok {
		return imeText{}, false
	}
	t.text = strings.ToValidUTF8(t.text, "\uFFFD")
	return t, true
}

// pair reads two ints (DELETE, SELECT, REGION, ACK).
func parsePair(p []byte) (a, b int, ok bool) {
	d := newDec(p)
	a, b = d.i32(), d.i32()
	return a, b, d.ok
}

func parseU32(p []byte) (v uint32, ok bool) {
	d := newDec(p)
	v = d.u32()
	return v, d.ok
}

// intent is a VIEW or SEND intent forwarded by the shell.
type intent struct {
	kind int // 1 view (URL), 2 send (text)
	text string
}

const maxIntentText = 4 << 10

func parseIntent(p []byte) (it intent, ok bool) {
	d := newDec(p)
	it.kind = int(d.u32())
	it.text = d.str(64 << 10)
	if !d.ok || (it.kind != 1 && it.kind != 2) {
		return intent{}, false
	}
	it.text = strings.TrimSpace(strings.ToValidUTF8(it.text, ""))
	if len(it.text) > maxIntentText {
		it.text = clipUTF8(it.text, maxIntentText)
	}
	return it, it.text != ""
}

// reply answers a gRequest.
type reply struct {
	req    uint32
	status int
	items  []string
}

const maxReplyItems = 64

func parseReply(p []byte) (r reply, ok bool) {
	d := newDec(p)
	r.req = d.u32()
	r.status = int(d.u32())
	n := int(d.u32())
	if !d.ok || n < 0 || n > maxReplyItems {
		return reply{}, false
	}
	for i := 0; i < n; i++ {
		r.items = append(r.items, d.str(maxString))
	}
	return r, d.ok
}

// network is NETWORK: the active network's DNS configuration.
type network struct {
	dns, private string
	metered      bool
}

func parseNetwork(p []byte) (n network, ok bool) {
	d := newDec(p)
	n.dns = d.str(4096)
	n.private = d.str(512)
	n.metered = d.u32() != 0
	return n, d.ok
}

// parseString reads a payload that is a single string.
func parseString(p []byte, max int) (string, bool) {
	d := newDec(p)
	s := d.str(max)
	return strings.ToValidUTF8(s, "\uFFFD"), d.ok
}

// parseLoginText parses LOGIN_TEXT: the text and the LoginHint.Seq of the
// field it was typed for.
func parseLoginText(p []byte) (seq uint32, t imeText, ok bool) {
	d := newDec(p)
	seq = d.u32()
	t = imeText{cursor: 1, text: d.str(maxIMEText)}
	if !d.ok || seq == 0 {
		return 0, imeText{}, false
	}
	t.text = strings.ToValidUTF8(t.text, "\uFFFD")
	return seq, t, true
}

// parseLoginFill parses a LOGIN_FILL: the shell's text field got the
// value from the system's password manager.
func parseLoginFill(p []byte) (ptypes.LoginFillEvent, bool) {
	d := newDec(p)
	e := ptypes.LoginFillEvent{Seq: d.u32()}
	f := d.u32()
	e.Value = d.str(ptypes.MaxLoginValue)
	if !d.ok || e.Seq == 0 || e.Value == "" || f != uint32(ptypes.LoginUsername) && f != uint32(ptypes.LoginPassword) {
		return ptypes.LoginFillEvent{}, false
	}
	e.Field = ptypes.LoginField(f)
	return e, true
}

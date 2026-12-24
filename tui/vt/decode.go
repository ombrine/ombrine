package vt

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// MaxPaste is the largest bracketed paste delivered, in bytes. Longer pastes
// are truncated (the rest is read and discarded up to the terminator).
const MaxPaste = 1 << 20

// MaxReply is the longest terminal reply string (DCS, APC, OSC, PM)
// delivered as an EvReply; longer ones are dropped up to their terminator.
const MaxReply = 4096

const (
	maxSeq = 64 // longest CSI/SS3 parameter run accepted before the sequence is dropped
	// pasteIdleFlushes is how many consecutive Flush calls without any input
	// end an unterminated bracketed paste (a terminal that never sends the
	// end marker must not swallow the keyboard forever).
	pasteIdleFlushes = 40
	maxParams        = 8
	maxParamValue    = 1 << 20
)

var pasteEnd = []byte("\x1b[201~")

// evPasteStart is the internal marker returned by the sequence parser for
// CSI 200~; it never leaves the Decoder.
const evPasteStart EventKind = -1

// Decoder turns terminal input bytes into Events. The zero value is ready to
// use. It is not safe for concurrent use.
//
// Feed decodes everything it can and keeps an incomplete trailing sequence
// (a lone ESC, half a CSI sequence, a split UTF-8 character, an open
// bracketed paste) buffered. When Pending reports true and no input has
// arrived for a short while (25-50 ms is typical), the caller calls Flush,
// which resolves what is buffered: a lone ESC becomes KeyEscape, ESC [ and
// ESC O become Alt+[ and Alt+O, other partial sequences are dropped.
type Decoder struct {
	buf     []byte // undecoded input; after Feed only an incomplete item
	skip    bool   // discarding the tail of an oversized CSI sequence
	skipStr bool   // discarding the tail of an oversized reply string
	inPaste bool
	paste   []byte
	idle    int // Flush calls since the last input while inPaste
}

// Pending reports whether input is buffered that a later Feed or Flush will
// resolve.
func (d *Decoder) Pending() bool {
	return len(d.buf) > 0 || d.inPaste || d.skipStr
}

// Feed decodes b (appended to whatever was buffered) and returns the
// complete events. The returned slice holds at most one event per input byte.
func (d *Decoder) Feed(b []byte) []Event {
	if len(b) == 0 {
		return nil
	}
	d.idle = 0
	p := b
	if len(d.buf) > 0 {
		d.buf = append(d.buf, b...)
		p = d.buf
	}
	var evs []Event
	i := 0
	for i < len(p) {
		if d.inPaste {
			n, done := d.pasteData(p[i:])
			i += n
			if !done {
				break
			}
			evs = append(evs, d.endPaste())
			continue
		}
		if d.skipStr {
			n, done := skipString(p[i:])
			i += n
			if !done {
				break
			}
			d.skipStr = false
			continue
		}
		if d.skip {
			c := p[i]
			switch {
			case c >= 0x20 && c <= 0x3f:
				i++
			case c >= 0x40 && c <= 0x7e:
				i++
				d.skip = false
			default:
				d.skip = false
			}
			continue
		}
		n, ev, ok := parse(p[i:])
		if n == 0 {
			break // incomplete; wait for more input or Flush
		}
		if n < 0 { // oversized CSI or reply string: drop it and skip its tail
			if i+1 < len(p) && p[i] == 0x1b && isStrIntro(p[i+1]) {
				d.skipStr = true
			} else {
				d.skip = true
			}
			i += -n
			continue
		}
		i += n
		if !ok {
			continue
		}
		if ev.Kind == evPasteStart {
			d.inPaste = true
			d.paste = d.paste[:0]
			continue
		}
		evs = append(evs, ev)
	}
	d.buf = append(d.buf[:0], p[i:]...) // may overlap p: append copies like memmove
	if cap(d.buf) > 4096 && len(d.buf) < 256 {
		d.buf = append([]byte(nil), d.buf...)
	}
	return evs
}

// Flush resolves buffered input after an input pause; see Decoder.
func (d *Decoder) Flush() []Event {
	d.skip = false
	if d.skipStr {
		// an unterminated oversized reply: whatever follows is input again
		d.skipStr = false
		d.buf = d.buf[:0]
		return nil
	}
	if d.inPaste {
		d.idle++
		if d.idle < pasteIdleFlushes {
			return nil
		}
		d.addPaste(d.buf)
		d.buf = d.buf[:0]
		return []Event{d.endPaste()}
	}
	var evs []Event
	// An unterminated reply string (ESC P, ESC _, ESC ], ESC ^) was a key
	// with Alt: the introducer, then the rest as typed input.
	for n := 0; len(d.buf) >= 2 && d.buf[0] == 0x1b && isStrIntro(d.buf[1]) && n < MaxReply; n++ {
		evs = append(evs, runeEv(rune(d.buf[1]), ModAlt))
		rest := append([]byte(nil), d.buf[2:]...)
		d.buf = d.buf[:0]
		evs = append(evs, d.Feed(rest)...)
		if d.inPaste {
			return evs
		}
		if d.skipStr {
			d.skipStr = false
			d.buf = d.buf[:0]
		}
	}
	d.skip = false
	p := d.buf
	for len(p) > 0 && p[0] == 0x1b {
		if len(p) == 1 {
			evs = append(evs, keyEv(KeyEscape, 0))
			break
		}
		if p[1] == 0x1b {
			evs = append(evs, keyEv(KeyEscape, 0))
			p = p[1:]
			continue
		}
		if len(p) == 2 && (p[1] == '[' || p[1] == 'O') {
			evs = append(evs, runeEv(rune(p[1]), ModAlt))
		} else if p[1] >= 0x80 {
			// ESC followed by an incomplete UTF-8 character.
			evs = append(evs, keyEv(KeyEscape, 0))
		}
		break
	}
	d.buf = d.buf[:0]
	return evs
}

func (d *Decoder) addPaste(b []byte) {
	if room := MaxPaste - len(d.paste); room > 0 {
		if len(b) > room {
			b = b[:room]
		}
		d.paste = append(d.paste, b...)
	}
}

// pasteData consumes paste content from p. It returns the bytes consumed and
// whether the terminator was found (and consumed).
func (d *Decoder) pasteData(p []byte) (int, bool) {
	if j := bytes.Index(p, pasteEnd); j >= 0 {
		d.addPaste(p[:j])
		return j + len(pasteEnd), true
	}
	keep := 0
	for k := min(len(pasteEnd)-1, len(p)); k > 0; k-- {
		if bytes.HasPrefix(pasteEnd, p[len(p)-k:]) {
			keep = k
			break
		}
	}
	d.addPaste(p[:len(p)-keep])
	return len(p) - keep, false
}

func (d *Decoder) endPaste() Event {
	s := strings.ToValidUTF8(string(d.paste), "\uFFFD")
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	d.inPaste = false
	d.idle = 0
	if cap(d.paste) > 64<<10 {
		d.paste = nil
	} else {
		d.paste = d.paste[:0]
	}
	return Event{Kind: EvPaste, Text: s}
}

func keyEv(k Key, m Mod) Event { return Event{Kind: EvKey, Key: k, Mod: m} }

func runeEv(r rune, m Mod) Event { return Event{Kind: EvKey, Key: KeyRune, Rune: r, Mod: m} }

// parse decodes one item at the start of p (len(p) > 0). n == 0 means p is
// an incomplete prefix. ok == false means n bytes are dropped; a negative n
// means an oversized CSI sequence of -n bytes whose tail must be skipped.
func parse(p []byte) (n int, ev Event, ok bool) {
	c := p[0]
	switch {
	case c == 0x1b:
		return parseEsc(p)
	case c < 0x20 || c == 0x7f:
		return 1, ctrlEv(c), true
	case c < 0x80:
		return 1, runeEv(rune(c), 0), true
	}
	if !utf8.FullRune(p) {
		return 0, ev, false
	}
	r, size := utf8.DecodeRune(p)
	if r == utf8.RuneError && size <= 1 {
		return 1, ev, false
	}
	if r <= 0x9f { // C1 control encoded as UTF-8
		return size, ev, false
	}
	return size, runeEv(r, 0), true
}

func ctrlEv(c byte) Event {
	switch c {
	case '\r', '\n':
		return keyEv(KeyEnter, 0)
	case '\t':
		return keyEv(KeyTab, 0)
	case 0x08, 0x7f:
		return keyEv(KeyBackspace, 0)
	case 0x1b:
		return keyEv(KeyEscape, 0)
	case 0:
		return runeEv(' ', ModCtrl)
	}
	if c <= 0x1a {
		return runeEv(rune('a'+c-1), ModCtrl)
	}
	return runeEv(rune(c+0x40), ModCtrl) // 0x1c-0x1f: \ ] ^ _
}

func parseEsc(p []byte) (int, Event, bool) {
	var ev Event
	if len(p) == 1 {
		return 0, ev, false
	}
	switch p[1] {
	case '[':
		return parseCSI(p)
	case 'O':
		return parseSS3(p)
	case 'P', '_', ']', '^':
		return parseString(p)
	case 0x1b:
		if len(p) == 2 {
			return 0, ev, false
		}
		if p[2] == '[' || p[2] == 'O' {
			// ESC ESC [ ... : Alt + a special key (rxvt, some macOS setups).
			n, ev, ok := parseEsc(p[1:])
			if n == 0 {
				return 0, ev, false
			}
			if n < 0 {
				return n - 1, ev, false
			}
			if ok && ev.Kind != EvKey {
				// Esc, then a paste, mouse or focus event: both count
				return 1, keyEv(KeyEscape, 0), true
			}
			if ok {
				ev.Mod |= ModAlt
			}
			return n + 1, ev, ok
		}
		return 1, keyEv(KeyEscape, 0), true
	}
	n, ev, ok := parse(p[1:])
	if n == 0 {
		return 0, ev, false
	}
	if !ok {
		return 1, keyEv(KeyEscape, 0), true
	}
	ev.Mod |= ModAlt
	return n + 1, ev, true
}

// isStrIntro reports the second byte of the string sequences a terminal
// sends as replies: DCS (ESC P), APC (ESC _), OSC (ESC ]) and PM (ESC ^).
func isStrIntro(c byte) bool { return c == 'P' || c == '_' || c == ']' || c == '^' }

// parseString decodes a reply string ESC intro ... terminated by ST
// (ESC \) or BEL. It is incomplete (0) until the terminator arrives;
// longer than MaxReply it is dropped (a negative n: the caller skips the
// rest up to the terminator).
func parseString(p []byte) (int, Event, bool) {
	var ev Event
	for i := 2; i < len(p); i++ {
		if i-2 > MaxReply {
			return -i, ev, false
		}
		switch p[i] {
		case 0x07:
			return i + 1, Event{Kind: EvReply, Rune: rune(p[1]), Text: string(p[2:i])}, true
		case 0x18, 0x1a: // CAN, SUB: cancelled
			return i + 1, ev, false
		case 0x1b:
			if i+1 == len(p) {
				return 0, ev, false
			}
			if p[i+1] == '\\' {
				return i + 2, Event{Kind: EvReply, Rune: rune(p[1]), Text: string(p[2:i])}, true
			}
			return i, ev, false // a new sequence: the string is dropped
		}
	}
	return 0, ev, false
}

// skipString consumes the tail of an oversized reply string: the bytes
// used and whether the terminator was found.
func skipString(p []byte) (int, bool) {
	for i, c := range p {
		switch c {
		case 0x07, 0x18, 0x1a:
			return i + 1, true
		case 0x1b:
			if i+1 == len(p) {
				return i, false
			}
			if p[i+1] == '\\' {
				return i + 2, true
			}
			return i, true
		}
	}
	return len(p), false
}

func parseSS3(p []byte) (int, Event, bool) {
	var ev Event
	i := 2
	for i < len(p) && i < 2+8 && (p[i] >= '0' && p[i] <= '9' || p[i] == ';') {
		i++
	}
	if i == len(p) {
		if i < 2+8 {
			return 0, ev, false
		}
		return i, ev, false
	}
	c := p[i]
	if c < 0x20 || c > 0x7e {
		if i == 2 {
			return 2, runeEv('O', ModAlt), true
		}
		return i, ev, false
	}
	var pbuf [maxParams]int
	params, _ := parseParams(&pbuf, p[2:i])
	var mod Mod
	if len(params) > 0 {
		mod = xmod(params[len(params)-1])
	}
	n := i + 1
	switch c {
	case 'A', 'B', 'C', 'D', 'H', 'F', 'P', 'Q', 'R', 'S':
		return n, keyEv(letterKey(c), mod), true
	case 'a':
		return n, keyEv(KeyUp, mod|ModCtrl), true
	case 'b':
		return n, keyEv(KeyDown, mod|ModCtrl), true
	case 'c':
		return n, keyEv(KeyRight, mod|ModCtrl), true
	case 'd':
		return n, keyEv(KeyLeft, mod|ModCtrl), true
	case 'M':
		return n, keyEv(KeyEnter, mod), true
	case 'I':
		return n, keyEv(KeyTab, mod), true
	case 'X':
		return n, runeEv('=', mod), true
	}
	if c >= 'j' && c <= 'y' {
		return n, runeEv(rune("*+,-./0123456789"[c-'j']), mod), true
	}
	return n, ev, false
}

func letterKey(c byte) Key {
	switch c {
	case 'A':
		return KeyUp
	case 'B':
		return KeyDown
	case 'C':
		return KeyRight
	case 'D':
		return KeyLeft
	case 'H':
		return KeyHome
	case 'F':
		return KeyEnd
	case 'P':
		return KeyF1
	case 'Q':
		return KeyF2
	case 'R':
		return KeyF3
	case 'S':
		return KeyF4
	}
	return KeyNone
}

// xmod decodes an xterm modifier parameter (1 + bitmask).
func xmod(v int) Mod {
	if v < 2 {
		return 0
	}
	v--
	var m Mod
	if v&1 != 0 {
		m |= ModShift
	}
	if v&(2|8) != 0 { // Alt, Meta
		m |= ModAlt
	}
	if v&4 != 0 {
		m |= ModCtrl
	}
	return m
}

func parseCSI(p []byte) (int, Event, bool) {
	var ev Event
	if len(p) == 2 {
		return 0, ev, false
	}
	switch p[2] {
	case '[': // linux console: ESC [ [ A..E = F1..F5
		if len(p) < 4 {
			return 0, ev, false
		}
		if c := p[3]; c >= 'A' && c <= 'E' {
			return 4, keyEv(KeyF1+Key(c-'A'), 0), true
		} else if c >= 0x20 && c <= 0x7e {
			return 4, ev, false
		}
		return 3, ev, false
	case 'M': // legacy X10 mouse: ESC [ M b x y
		if len(p) < 6 {
			return 0, ev, false
		}
		ev, ok := x10Mouse(p[3], p[4], p[5])
		return 6, ev, ok
	}
	i := 2
	for ; i < len(p); i++ {
		c := p[i]
		if c >= 0x40 && c <= 0x7e {
			break
		}
		if c == '$' && i > 2 && allDigits(p[2:i]) {
			break // rxvt Shift+key: ESC [ n $
		}
		if c < 0x20 || c > 0x7e {
			return i, ev, false // malformed: drop, resume at c
		}
		if i-2 >= maxSeq {
			return -i, ev, false
		}
	}
	if i == len(p) {
		return 0, ev, false
	}
	ev, ok := decodeCSI(p[2:i], p[i])
	return i + 1, ev, ok
}

func allDigits(b []byte) bool {
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// parseParams splits CSI parameters at ';' into buf (sub-parameters after
// ':' are ignored). Missing values are 0; values are capped. ok is false for
// bytes other than digits, ';' and ':' and for too many parameters.
func parseParams(buf *[maxParams]int, b []byte) (params []int, ok bool) {
	if len(b) == 0 {
		return nil, true
	}
	n, v, sub := 0, 0, false
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			if !sub {
				v = min(v*10+int(c-'0'), maxParamValue)
			}
		case c == ':':
			sub = true
		case c == ';':
			if n < maxParams {
				buf[n] = v
			}
			n++
			v, sub = 0, false
		default:
			return nil, false
		}
	}
	if n < maxParams {
		buf[n] = v
	}
	n++
	if n > maxParams {
		return nil, false
	}
	return buf[:n], true
}

func param(ps []int, i int) int {
	if i < len(ps) {
		return ps[i]
	}
	return 0
}

func decodeCSI(raw []byte, final byte) (Event, bool) {
	var ev Event
	if len(raw) > 0 && raw[0] == '<' {
		if final != 'M' && final != 'm' {
			return ev, false
		}
		var pbuf [maxParams]int
		ps, ok := parseParams(&pbuf, raw[1:])
		if !ok || len(ps) != 3 {
			return ev, false
		}
		return mouseEv(ps[0], ps[1]-1, ps[2]-1, final == 'm')
	}
	if (final == 'c' || final == 'q') && len(raw) > 0 && (raw[0] == '?' || raw[0] == '>') {
		// device attributes (DA1 ESC [ ? ... c, DA2 ESC [ > ... c)
		return Event{Kind: EvReply, Rune: rune(final), Text: string(raw)}, true
	}
	var pbuf [maxParams]int
	ps, ok := parseParams(&pbuf, raw)
	if !ok {
		return ev, false // private markers (?, >, =) and intermediates: not keys
	}
	if final == 't' && len(ps) == 3 && (ps[0] == 4 || ps[0] == 6 || ps[0] == 8) {
		// XTWINOPS size reports: 4 window px, 6 cell px, 8 text area cells
		return Event{Kind: EvReply, Rune: 't', Text: string(raw)}, true
	}
	switch final {
	case 'A', 'B', 'C', 'D', 'H', 'F', 'P', 'Q', 'R', 'S':
		return keyEv(letterKey(final), xmod(param(ps, 1))), true
	case 'Z':
		return keyEv(KeyBacktab, xmod(param(ps, 1))&^ModShift), true
	case 'I', 'O':
		if len(ps) > 0 {
			return ev, false
		}
		return Event{Kind: EvFocus, Focused: final == 'I'}, true
	case 'a', 'b', 'c', 'd': // rxvt Shift+arrows
		if len(ps) > 0 {
			return ev, false
		}
		return keyEv(letterKey(final-'a'+'A'), ModShift), true
	case 'u': // kitty / fixterms: CSI code ; mod u
		if len(ps) == 0 {
			return ev, false
		}
		return codeEv(ps[0], xmod(param(ps, 1)))
	case '~', '^', '$', '@':
		n := param(ps, 0)
		mod := xmod(param(ps, 1))
		switch final {
		case '^':
			mod |= ModCtrl
		case '$':
			mod |= ModShift
		case '@':
			mod |= ModCtrl | ModShift
		}
		if final == '~' {
			switch n {
			case 27: // xterm modifyOtherKeys: CSI 27 ; mod ; code ~
				if len(ps) != 3 {
					return ev, false
				}
				return codeEv(ps[2], mod)
			case 200:
				return Event{Kind: evPasteStart}, true
			}
		}
		if k := tildeKey(n); k != KeyNone {
			return keyEv(k, mod), true
		}
	}
	return ev, false
}

func tildeKey(n int) Key {
	switch n {
	case 1, 7:
		return KeyHome
	case 4, 8:
		return KeyEnd
	case 2:
		return KeyInsert
	case 3:
		return KeyDelete
	case 5:
		return KeyPgUp
	case 6:
		return KeyPgDn
	case 11, 12, 13, 14, 15:
		return KeyF1 + Key(n-11)
	case 17, 18, 19, 20, 21:
		return KeyF6 + Key(n-17)
	case 23, 24:
		return KeyF11 + Key(n-23)
	}
	return KeyNone
}

// codeEv maps a Unicode code point plus modifiers (kitty CSI u,
// modifyOtherKeys) to a key event.
func codeEv(code int, mod Mod) (Event, bool) {
	switch code {
	case 13:
		return keyEv(KeyEnter, mod), true
	case 9:
		if mod&ModShift != 0 {
			return keyEv(KeyBacktab, mod&^ModShift), true
		}
		return keyEv(KeyTab, mod), true
	case 27:
		return keyEv(KeyEscape, mod), true
	case 8, 127:
		return keyEv(KeyBackspace, mod), true
	}
	r := rune(code)
	if code < 0x20 || code > utf8.MaxRune || r >= 0x7f && r <= 0x9f ||
		r >= 0xe000 && r <= 0xf8ff || !utf8.ValidRune(r) {
		return Event{}, false
	}
	if mod&ModCtrl != 0 && r >= 'A' && r <= 'Z' {
		r += 'a' - 'A'
		mod |= ModShift
	}
	return runeEv(r, mod), true
}

// mouseEv decodes an xterm button code b (SGR or X10 form) at 0-based x, y.
func mouseEv(b, x, y int, release bool) (Event, bool) {
	ev := Event{Kind: EvMouse, X: max(x, 0), Y: max(y, 0)}
	if b&4 != 0 {
		ev.Mod |= ModShift
	}
	if b&8 != 0 {
		ev.Mod |= ModAlt
	}
	if b&16 != 0 {
		ev.Mod |= ModCtrl
	}
	motion := b&32 != 0
	switch {
	case b&128 != 0 || b >= 256:
		return ev, false // extra buttons 8-11 and nonsense
	case b&64 != 0:
		if release || motion {
			return ev, false
		}
		ev.Button = MouseWheelUp + MouseButton(b&3)
		ev.Action = MousePress
		return ev, true
	}
	ev.Button = [4]MouseButton{MouseLeft, MouseMiddle, MouseRight, MouseNone}[b&3]
	switch {
	case motion:
		ev.Action = MouseMotion
	case release || ev.Button == MouseNone:
		ev.Action = MouseRelease
	default:
		ev.Action = MousePress
	}
	return ev, true
}

func x10Mouse(cb, cx, cy byte) (Event, bool) {
	if cb < 32 || cx < 33 || cy < 33 {
		return Event{}, false
	}
	return mouseEv(int(cb)-32, int(cx)-33, int(cy)-33, false)
}

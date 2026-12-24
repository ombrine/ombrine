package web

import (
	"image"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

// Touch gesture recognition and hidden-textarea IME logic in plain Go so
// they build and test on every platform without a browser.
//
// Coordinates enter in canvas-relative CSS pixels; emitted MouseEvents
// and WheelEvents are scaled to device pixels by the current scale
// factor (devicePixelRatio).
//
// Everything is bounded: at most 2 active pointers are tracked (extra
// fingers are ignored), velocity samples sit in a fixed-size ring
// buffer, emitted wheel deltas and fling velocity are capped, and at
// most one timer is ever needed (NextTick reports the next deadline).

const (
	// touchSlopCSS is the movement tolerance (CSS px) within which a
	// touch remains a tap or long press rather than starting a scroll.
	touchSlopCSS = 10.0

	// longPressDelay is how long a stationary touch must be held to emit
	// a right click (context menu).
	longPressDelay = 500 * time.Millisecond

	// Fling parameters (CSS px and seconds).
	flingMinCSS    = 200.0   // minimum release speed to start momentum
	flingStopCSS   = 20.0    // speed below which momentum ends
	flingMaxCSS    = 10000.0 // upper bound on estimated release speed
	flingTau       = 0.33    // exponential decay time constant (s)
	flingFrame     = 16 * time.Millisecond
	flingMaxTime   = 4 * time.Second
	velocityWindow = 100 * time.Millisecond

	// pinchWheelScale converts log(distance ratio) to CSS wheel pixels
	// (matches macOS/Android Ctrl+wheel zoom: 20 CSS px per zoom step).
	pinchWheelScale = 100.0
	maxWheelDelta   = 10000.0

	maxVelSamples = 16
	maxIMEText    = 1024
)

type touchPhase uint8

const (
	touchIdle     touchPhase = iota
	touchPending             // 1 finger down within slop: candidate tap or long press
	touchDragging            // 1 finger scrolling
	touchPinching            // 2 fingers zooming
	touchConsumed            // gesture already finished (long press or ended pinch)
	touchFling               // no fingers down: decelerating momentum scroll
)

type touchFinger struct {
	id     int
	x0, y0 float64 // initial CSS position
	x, y   float64 // current CSS position
	lx, ly float64 // last scroll-emitted CSS position
}

type velSample struct {
	t    time.Duration
	x, y float64
}

// touchRecognizer turns touch/pen pointer events into desktop MouseEvent
// and WheelEvent values (tap -> left click, drag+fling -> pixel wheel,
// long press -> right click, two-finger pinch -> Ctrl+wheel zoom).
type touchRecognizer struct {
	scale float64
	phase touchPhase

	fingers [2]touchFinger
	count   int

	downTime time.Duration
	downMods ptypes.Mods

	samples    [maxVelSamples]velSample
	sampleHead int
	sampleLen  int

	pinchBase float64
	pinchLast float64

	flingX, flingY       float64
	flingVX, flingVY     float64
	flingAccX, flingAccY float64
	flingStart           time.Duration
	flingLast            time.Duration
}

func newTouchRecognizer(scale float64) *touchRecognizer {
	r := &touchRecognizer{scale: 1}
	r.SetScale(scale)
	return r
}

// SetScale updates the devicePixelRatio used to convert CSS coordinates
// and deltas to device pixels.
func (r *touchRecognizer) SetScale(scale float64) {
	if !finite(scale) || scale <= 0 || scale > 8 {
		scale = 1
	}
	r.scale = scale
}

// Down handles pointerdown for a touch/pen pointer at CSS coordinates (x, y).
func (r *touchRecognizer) Down(id int, x, y float64, mods ptypes.Mods, now time.Duration) []ptypes.Event {
	if !finite(x) || !finite(y) {
		return nil
	}
	if r.phase == touchFling {
		r.phase = touchIdle
	}
	if r.count == 0 {
		r.fingers[0] = touchFinger{id: id, x0: x, y0: y, x: x, y: y, lx: x, ly: y}
		r.count = 1
		r.phase = touchPending
		r.downTime = now
		r.downMods = mods
		r.clearSamples()
		r.pushSample(now, x, y)
		return nil
	}
	if r.count == 1 {
		if r.fingers[0].id == id {
			return nil
		}
		r.fingers[1] = touchFinger{id: id, x0: x, y0: y, x: x, y: y, lx: x, ly: y}
		r.count = 2
		r.phase = touchPinching
		r.pinchBase = math.Hypot(r.fingers[0].x-x, r.fingers[0].y-y)
		r.pinchLast = 0
		return nil
	}
	// Third and further fingers are ignored.
	return nil
}

// Move handles pointermove for a touch/pen pointer at CSS coordinates (x, y).
func (r *touchRecognizer) Move(id int, x, y float64, mods ptypes.Mods, now time.Duration) []ptypes.Event {
	if !finite(x) || !finite(y) {
		return nil
	}
	idx := r.findFinger(id)
	if idx < 0 {
		return nil
	}
	r.fingers[idx].x = x
	r.fingers[idx].y = y

	switch r.phase {
	case touchPinching:
		if r.count < 2 {
			return nil
		}
		d := math.Hypot(r.fingers[0].x-r.fingers[1].x, r.fingers[0].y-r.fingers[1].y)
		if d < 1 {
			return nil
		}
		if r.pinchBase < 1 {
			r.pinchBase = d
			r.pinchLast = 0
			return nil
		}
		l := math.Log(d / r.pinchBase)
		// Spreading fingers (d > pinchBase, l > 0) zooms in: negative DY.
		deltaCSS := (r.pinchLast - l) * pinchWheelScale
		if math.Abs(deltaCSS) < 1 {
			return nil
		}
		r.pinchLast = l
		dy := clampWheel(deltaCSS * r.scale)
		if dy == 0 {
			return nil
		}
		mx := r.toDev((r.fingers[0].x + r.fingers[1].x) * 0.5)
		my := r.toDev((r.fingers[0].y + r.fingers[1].y) * 0.5)
		return []ptypes.Event{ptypes.WheelEvent{
			X: mx, Y: my, DY: dy, DeltaMode: ptypes.DeltaPixel, Mods: mods | ptypes.ModCtrl,
		}}

	case touchPending:
		r.pushSample(now, x, y)
		if math.Hypot(x-r.fingers[0].x0, y-r.fingers[0].y0) <= touchSlopCSS {
			return nil
		}
		r.phase = touchDragging
		r.fingers[0].lx, r.fingers[0].ly = r.fingers[0].x0, r.fingers[0].y0
		return r.emitDrag(x, y, mods)

	case touchDragging:
		r.pushSample(now, x, y)
		return r.emitDrag(x, y, mods)
	}
	return nil
}

func (r *touchRecognizer) emitDrag(x, y float64, mods ptypes.Mods) []ptypes.Event {
	// Natural direction: dragging finger up (y < ly) scrolls down (DY > 0).
	dx := clampWheel((r.fingers[0].lx - x) * r.scale)
	dy := clampWheel((r.fingers[0].ly - y) * r.scale)
	r.fingers[0].lx, r.fingers[0].ly = x, y
	if dx == 0 && dy == 0 {
		return nil
	}
	return []ptypes.Event{ptypes.WheelEvent{
		X: r.toDev(x), Y: r.toDev(y), DX: dx, DY: dy, DeltaMode: ptypes.DeltaPixel, Mods: mods,
	}}
}

// Up handles pointerup for a touch/pen pointer. tapped is true when the
// release completed a tap click.
func (r *touchRecognizer) Up(id int, x, y float64, mods ptypes.Mods, now time.Duration) (events []ptypes.Event, tapped bool) {
	idx := r.findFinger(id)
	if idx < 0 {
		return nil, false
	}
	if finite(x) && finite(y) {
		r.fingers[idx].x, r.fingers[idx].y = x, y
	}
	if r.count == 2 {
		// Keep the remaining finger in slot 0; the gesture stays consumed
		// so lifting it later does not trigger a tap or jump-scroll.
		if idx == 0 {
			r.fingers[0] = r.fingers[1]
		}
		r.count = 1
		r.phase = touchConsumed
		return nil, false
	}

	f := r.fingers[0]
	r.count = 0
	switch r.phase {
	case touchPending:
		r.phase = touchIdle
		px, py := r.toDev(f.x), r.toDev(f.y)
		return []ptypes.Event{
			ptypes.MouseEvent{X: px, Y: py, Kind: ptypes.MouseMove, Mods: mods},
			ptypes.MouseEvent{X: px, Y: py, Button: ptypes.ButtonLeft, Buttons: ptypes.ButtonsLeft, Kind: ptypes.MouseDown, Mods: mods},
			ptypes.MouseEvent{X: px, Y: py, Button: ptypes.ButtonLeft, Kind: ptypes.MouseUp, Mods: mods},
		}, true

	case touchDragging:
		r.pushSample(now, f.x, f.y)
		vx, vy := r.velocity()
		if math.Hypot(vx, vy) >= flingMinCSS {
			r.phase = touchFling
			r.flingX, r.flingY = f.x, f.y
			r.flingVX, r.flingVY = vx, vy
			r.flingAccX, r.flingAccY = 0, 0
			r.flingStart, r.flingLast = now, now
		} else {
			r.phase = touchIdle
		}
		return nil, false

	default:
		r.phase = touchIdle
		return nil, false
	}
}

// Cancel handles pointercancel. It ends any active gesture cleanly when
// id is a tracked pointer (or stops an active fling).
func (r *touchRecognizer) Cancel(id int) bool {
	if r.phase == touchFling {
		r.phase = touchIdle
		return true
	}
	if r.findFinger(id) < 0 {
		return false
	}
	r.Reset()
	return true
}

// Reset cancels every tracked pointer and stops any running fling.
func (r *touchRecognizer) Reset() {
	r.count = 0
	r.phase = touchIdle
	r.clearSamples()
}

// Tick advances the long-press timer or one step of momentum scrolling.
func (r *touchRecognizer) Tick(now time.Duration) []ptypes.Event {
	switch r.phase {
	case touchPending:
		if now-r.downTime < longPressDelay {
			return nil
		}
		r.phase = touchConsumed
		px, py := r.toDev(r.fingers[0].x0), r.toDev(r.fingers[0].y0)
		return []ptypes.Event{
			ptypes.MouseEvent{X: px, Y: py, Kind: ptypes.MouseMove, Mods: r.downMods},
			ptypes.MouseEvent{X: px, Y: py, Button: ptypes.ButtonRight, Buttons: ptypes.ButtonsRight, Kind: ptypes.MouseDown, Mods: r.downMods},
			ptypes.MouseEvent{X: px, Y: py, Button: ptypes.ButtonRight, Kind: ptypes.MouseUp, Mods: r.downMods},
		}

	case touchFling:
		if now-r.flingStart >= flingMaxTime {
			r.phase = touchIdle
			return nil
		}
		dt := (now - r.flingLast).Seconds()
		if dt <= 0 {
			return nil
		}
		r.flingLast = now
		if dt > 0.1 {
			dt = 0.1
		}
		decay := math.Exp(-dt / flingTau)
		r.flingAccX += r.flingVX * flingTau * (1 - decay) * r.scale
		r.flingAccY += r.flingVY * flingTau * (1 - decay) * r.scale
		r.flingVX *= decay
		r.flingVY *= decay
		dx := math.Trunc(r.flingAccX)
		dy := math.Trunc(r.flingAccY)
		r.flingAccX -= dx
		r.flingAccY -= dy
		if math.Hypot(r.flingVX, r.flingVY) < flingStopCSS || now-r.flingStart >= flingMaxTime {
			r.phase = touchIdle
		}
		if dx == 0 && dy == 0 {
			return nil
		}
		// Finger velocity is content velocity: scroll delta has opposite sign.
		return []ptypes.Event{ptypes.WheelEvent{
			X: r.toDev(r.flingX), Y: r.toDev(r.flingY),
			DX: clampWheel(-dx), DY: clampWheel(-dy), DeltaMode: ptypes.DeltaPixel,
		}}
	}
	return nil
}

// NextTick reports how long until Tick should next be called (ok is
// false when no timer is needed).
func (r *touchRecognizer) NextTick(now time.Duration) (delay time.Duration, ok bool) {
	switch r.phase {
	case touchPending:
		rem := r.downTime + longPressDelay - now
		if rem < 0 {
			rem = 0
		}
		return rem, true
	case touchFling:
		if now-r.flingStart >= flingMaxTime {
			return 0, true
		}
		rem := r.flingLast + flingFrame - now
		if rem < 0 {
			rem = 0
		}
		return rem, true
	default:
		return 0, false
	}
}

func (r *touchRecognizer) findFinger(id int) int {
	for i := 0; i < r.count; i++ {
		if r.fingers[i].id == id {
			return i
		}
	}
	return -1
}

func (r *touchRecognizer) toDev(v float64) int {
	p := v * r.scale
	if !finite(p) {
		return 0
	}
	if p > 1e6 {
		p = 1e6
	} else if p < -1e6 {
		p = -1e6
	}
	return int(math.Round(p))
}

func (r *touchRecognizer) clearSamples() {
	r.sampleHead = 0
	r.sampleLen = 0
}

func (r *touchRecognizer) pushSample(t time.Duration, x, y float64) {
	if r.sampleLen == maxVelSamples {
		r.samples[r.sampleHead] = velSample{t: t, x: x, y: y}
		r.sampleHead = (r.sampleHead + 1) % maxVelSamples
		return
	}
	idx := (r.sampleHead + r.sampleLen) % maxVelSamples
	r.samples[idx] = velSample{t: t, x: x, y: y}
	r.sampleLen++
}

func (r *touchRecognizer) sampleAt(i int) velSample {
	return r.samples[(r.sampleHead+i)%maxVelSamples]
}

// velocity estimates finger velocity (CSS px/s) over velocityWindow.
func (r *touchRecognizer) velocity() (vx, vy float64) {
	if r.sampleLen < 2 {
		return 0, 0
	}
	last := r.sampleAt(r.sampleLen - 1)
	firstIdx := r.sampleLen - 1
	for j := r.sampleLen - 2; j >= 0; j-- {
		s := r.sampleAt(j)
		if last.t-s.t > velocityWindow {
			break
		}
		firstIdx = j
	}
	if firstIdx == r.sampleLen-1 {
		return 0, 0
	}
	first := r.sampleAt(firstIdx)
	dt := (last.t - first.t).Seconds()
	if dt < 0.005 {
		return 0, 0
	}
	vx = (last.x - first.x) / dt
	vy = (last.y - first.y) / dt
	if !finite(vx) || !finite(vy) {
		return 0, 0
	}
	if speed := math.Hypot(vx, vy); speed > flingMaxCSS {
		s := flingMaxCSS / speed
		vx *= s
		vy *= s
	}
	return vx, vy
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func clampWheel(v float64) float64 {
	if !finite(v) || v == 0 {
		return 0
	}
	if v > maxWheelDelta {
		return maxWheelDelta
	}
	if v < -maxWheelDelta {
		return -maxWheelDelta
	}
	return v
}

// ---------------------------------------------------------------------------
// Hidden <textarea> IME & soft-keyboard routing

// webIME tracks composition and key/input deduplication for the hidden
// <textarea> used to open the on-screen keyboard on touch devices.
type webIME struct {
	composing bool
	// skipInput names a special key already emitted on keydown so a
	// matching beforeinput does not double-deliver it.
	skipInput string
}

func (im *webIME) CompositionStart() []ptypes.Event {
	im.skipInput = ""
	if im.composing {
		return nil
	}
	im.composing = true
	return []ptypes.Event{ptypes.CompositionEvent{Kind: ptypes.CompositionStart}}
}

func (im *webIME) CompositionUpdate(text string) []ptypes.Event {
	im.skipInput = ""
	text = cleanIMEText(text)
	var out []ptypes.Event
	if !im.composing {
		im.composing = true
		out = append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionStart})
	}
	return append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: text, Cursor: len(text)})
}

func (im *webIME) CompositionEnd(text string) []ptypes.Event {
	im.skipInput = ""
	var out []ptypes.Event
	if im.composing {
		im.composing = false
		out = append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
	}
	if text = cleanIMEText(text); text != "" {
		out = append(out, textKeyEvents(text)...)
	}
	return out
}

// Reset ends any in-progress composition cleanly (blur, focus leaving editable).
func (im *webIME) Reset() []ptypes.Event {
	im.skipInput = ""
	if !im.composing {
		return nil
	}
	im.composing = false
	return []ptypes.Event{ptypes.CompositionEvent{Kind: ptypes.CompositionEnd}}
}

// KeyDown processes a keydown on the hidden <textarea>. Printable
// non-shortcut keys are left unprevented so the input event delivers
// them once (covering both virtual keyboards and hardware keyboards);
// special keys and shortcuts are emitted directly and prevented.
func (im *webIME) KeyDown(key, code string, mods ptypes.Mods, repeat, isComposing bool) (events []ptypes.Event, prevent bool) {
	if isComposing || im.composing {
		return nil, false
	}
	if key == "" || key == "Process" || key == "Unidentified" {
		im.skipInput = ""
		return nil, false
	}
	if mods&(ptypes.ModCtrl|ptypes.ModMeta) != 0 && (key == "v" || key == "V") {
		im.skipInput = ""
		return nil, false
	}
	printable := utf8.RuneCountInString(key) == 1 && mods&(ptypes.ModCtrl|ptypes.ModMeta) == 0 &&
		(mods&ptypes.ModAlt == 0 || mods&ptypes.ModAltGraph != 0)
	if printable {
		im.skipInput = ""
		return nil, false
	}
	switch key {
	case "Backspace", "Delete", "Enter":
		im.skipInput = key
	default:
		im.skipInput = ""
	}
	return []ptypes.Event{ptypes.KeyEvent{Key: key, Code: code, Mods: mods, Down: true, Repeat: repeat}}, true
}

// KeyUp processes a keyup on the hidden <textarea>.
func (im *webIME) KeyUp(key, code string, mods ptypes.Mods, isComposing bool) (events []ptypes.Event, prevent bool) {
	if key == im.skipInput {
		im.skipInput = ""
	}
	if isComposing || im.composing {
		return nil, false
	}
	if key == "" || key == "Process" || key == "Unidentified" {
		return nil, false
	}
	printable := utf8.RuneCountInString(key) == 1 && mods&(ptypes.ModCtrl|ptypes.ModMeta) == 0 &&
		(mods&ptypes.ModAlt == 0 || mods&ptypes.ModAltGraph != 0)
	if printable {
		return nil, false
	}
	return []ptypes.Event{ptypes.KeyEvent{Key: key, Code: code, Mods: mods, Down: false}}, true
}

// BeforeInput catches virtual-keyboard delete/newline actions whose
// keydown arrived as "Unidentified".
func (im *webIME) BeforeInput(inputType string, isComposing bool) (events []ptypes.Event, prevent bool) {
	if isComposing || im.composing {
		return nil, false
	}
	var k string
	switch inputType {
	case "deleteContentBackward":
		k = "Backspace"
	case "deleteContentForward":
		k = "Delete"
	case "insertLineBreak", "insertParagraph":
		k = "Enter"
	default:
		return nil, false
	}
	if im.skipInput == k {
		im.skipInput = ""
		return nil, true
	}
	return keyPair(k, k, ""), true
}

// TextInput converts the hidden <textarea>'s input event value into
// KeyEvent pairs, ignoring composition updates (handled by
// CompositionUpdate/CompositionEnd).
func (im *webIME) TextInput(inputType, val string, isComposing bool) []ptypes.Event {
	if isComposing || im.composing {
		return nil
	}
	if inputType == "insertCompositionText" || inputType == "insertFromComposition" {
		return nil
	}
	val = cleanIMEText(val)
	if val == "" {
		return nil
	}
	return textKeyEvents(val)
}

func keyPair(k, code, text string) []ptypes.Event {
	return []ptypes.Event{
		ptypes.KeyEvent{Key: k, Code: code, Text: text, Down: true},
		ptypes.KeyEvent{Key: k, Code: code},
	}
}

// textKeyEvents splits text on newlines into Enter key presses and
// committed-text KeyEvent pairs (matching engine/ime.go's protocol).
func textKeyEvents(text string) []ptypes.Event {
	var out []ptypes.Event
	start := 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && text[i] != '\n' {
			continue
		}
		if seg := text[start:i]; seg != "" {
			out = append(out, keyPair(seg, "", seg)...)
		}
		if i < len(text) {
			out = append(out, keyPair("Enter", "Enter", "")...)
		}
		start = i + 1
	}
	return out
}

// cleanIMEText normalizes line endings, ensures valid UTF-8, and bounds
// the string to maxIMEText bytes on a UTF-8 rune boundary.
func cleanIMEText(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > maxIMEText*2 {
		s = s[:maxIMEText*2]
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ToValidUTF8(s, "")
	if len(s) > maxIMEText {
		n := maxIMEText
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s
}

func inputModeFor(k ptypes.TextInputKind) string {
	switch k {
	case ptypes.TextInputURL:
		return "url"
	case ptypes.TextInputEmail:
		return "email"
	case ptypes.TextInputNumber:
		return "numeric"
	case ptypes.TextInputDecimal:
		return "decimal"
	case ptypes.TextInputTel:
		return "tel"
	case ptypes.TextInputSearch:
		return "search"
	default:
		return "text"
	}
}

func enterKeyHintFor(a ptypes.TextInputAction) string {
	switch a {
	case ptypes.ActionGo:
		return "go"
	case ptypes.ActionSearch:
		return "search"
	case ptypes.ActionSend:
		return "send"
	case ptypes.ActionNext:
		return "next"
	case ptypes.ActionPrevious:
		return "previous"
	case ptypes.ActionDone:
		return "done"
	default:
		return "enter"
	}
}

// clampCaretCSS converts a device-pixel caret rectangle into a CSS
// top-left position clamped inside the canvas box so focusing the hidden
// textarea does not scroll the hosting page off-screen.
func clampCaretCSS(r image.Rectangle, scale, cw, ch float64) (left, top float64) {
	if !finite(scale) || scale <= 0 {
		scale = 1
	}
	left = float64(r.Min.X) / scale
	top = float64(r.Min.Y) / scale
	maxX := math.Max(0, cw-2)
	maxY := math.Max(0, ch-2)
	if !finite(left) || left < 0 {
		left = 0
	} else if left > maxX {
		left = maxX
	}
	if !finite(top) || top < 0 {
		top = 0
	} else if top > maxY {
		top = maxY
	}
	return math.Round(left), math.Round(top)
}

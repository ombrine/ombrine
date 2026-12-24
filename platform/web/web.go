//go:build js && wasm

// Package web is the platform backend of the browser compiled to
// WebAssembly (GOOS=js GOARCH=wasm) and running inside a web page: one
// Window drawn into a <canvas> with putImageData, input from the
// canvas's DOM Pointer/Wheel/Keyboard events (with touch gesture
// recognition and a hidden <textarea> for on-screen keyboards and IME),
// and the async clipboard where the page may use it.
//
// Everything here runs on the single wasm thread: JS event callbacks
// only queue events (never block), Present copies the dirty rectangle
// into an ImageData and puts it on the canvas.
package web

import (
	"errors"
	"image"
	"math"
	"strconv"
	"sync"
	"syscall/js"
	"time"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

// CanvasID is the id of the page's <canvas> the window draws into; Open
// creates a full-page canvas when the document has none.
const CanvasID = "browsergo"

// maxSide bounds the canvas size in device pixels (the backing ImageData
// is allocated at that size).
const maxSide = 8192

// tapFocusTimeout is how long a hidden <textarea> focused synchronously
// on a touch tap stays focused while waiting for the UI/engine to confirm
// whether the tap landed on an editable element.
const tapFocusTimeout = 300 * time.Millisecond

var (
	ErrClosed    = errors.New("web: window closed")
	ErrOneWindow = errors.New("web: the page has one window")
)

var (
	_ ptypes.Window          = (*Window)(nil)
	_ ptypes.Scaler          = (*Window)(nil)
	_ ptypes.Clipboard       = (*Window)(nil)
	_ ptypes.ScreenInfoer    = (*Window)(nil)
	_ ptypes.TextInput       = (*Window)(nil)
	_ ptypes.TextInputStater = (*Window)(nil)
)

// open is the page's window while it is open.
var (
	openMu sync.Mutex
	open   *Window
)

// Window is the canvas window. It implements platform.Window,
// platform.Scaler, platform.Clipboard, platform.ScreenInfoer,
// platform.TextInput and platform.TextInputStater.
type Window struct {
	mu      sync.Mutex
	canvas  js.Value
	ta      js.Value // hidden <textarea> for touch on-screen keyboard and IME
	ctx     js.Value
	imgData js.Value // ImageData of the canvas size
	imgBuf  js.Value // Uint8Array over imgData.data
	stage   []byte
	w, h    int
	scale   float64
	closed  bool
	clip    string // last text written or pasted (fallback clipboard)
	frames  int

	start         time.Time
	touch         *touchRecognizer
	ime           webIME
	focused       bool
	editable      bool
	lastTouch     bool
	tapFocusUntil time.Duration
	lastInputMode string
	lastEnterHint string
	lastCaretRect image.Rectangle
	timerID       js.Value
	timerFn       js.Func

	events chan ptypes.Event
	funcs  []js.Func
	remove []func()
}

// Open finds (or creates) the page's canvas and returns its window. The
// size is the canvas's CSS box times devicePixelRatio; w and h are used
// only for a canvas that has no layout size.
func Open(title string, w, h int) (*Window, error) {
	openMu.Lock()
	defer openMu.Unlock()
	if open != nil {
		return nil, ErrOneWindow
	}
	doc := js.Global().Get("document")
	if !doc.Truthy() {
		return nil, errors.New("web: no document")
	}
	c := doc.Call("getElementById", CanvasID)
	if !c.Truthy() {
		c = doc.Call("createElement", "canvas")
		c.Set("id", CanvasID)
		st := c.Get("style")
		st.Set("position", "fixed")
		st.Set("left", "0")
		st.Set("top", "0")
		st.Set("width", "100vw")
		st.Set("height", "100vh")
		doc.Get("body").Call("appendChild", c)
	}
	c.Set("tabIndex", 0)
	cst := c.Get("style")
	cst.Set("outline", "none")
	cst.Set("touchAction", "none")
	cst.Set("userSelect", "none")
	cst.Set("webkitUserSelect", "none")
	cst.Set("webkitTouchCallout", "none")
	opts := js.Global().Get("Object").New()
	opts.Set("alpha", false)
	ctx := c.Call("getContext", "2d", opts)
	if !ctx.Truthy() {
		return nil, errors.New("web: no 2d context")
	}
	win := &Window{
		canvas: c,
		ta:     createTextInput(doc),
		ctx:    ctx,
		start:  time.Now(),
		events: make(chan ptypes.Event, 1024),
	}
	win.scale = dpr()
	win.touch = newTouchRecognizer(win.scale)
	cw, ch := win.cssSize()
	if cw <= 0 || ch <= 0 {
		cw, ch = float64(w)/win.scale, float64(h)/win.scale
		cst.Set("width", js.ValueOf(cw).String()+"px")
		cst.Set("height", js.ValueOf(ch).String()+"px")
	}
	win.setSize(cw, ch)
	win.SetTitle(title)
	win.listen()
	c.Call("focus")
	open = win
	return win, nil
}

// createTextInput creates the hidden <textarea> used to open the
// on-screen keyboard on touch devices (iOS/iPadOS Safari cannot open a
// soft keyboard on a <canvas>). font-size is 16px so Safari does not
// auto-zoom when focusing it.
func createTextInput(doc js.Value) js.Value {
	body := doc.Get("body")
	if !body.Truthy() {
		return js.Undefined()
	}
	ta := doc.Call("createElement", "textarea")
	ta.Set("tabIndex", -1)
	ta.Set("rows", 1)
	ta.Set("spellcheck", false)
	ta.Call("setAttribute", "autocapitalize", "off")
	ta.Call("setAttribute", "autocorrect", "off")
	ta.Call("setAttribute", "autocomplete", "off")
	ta.Call("setAttribute", "aria-hidden", "true")
	st := ta.Get("style")
	st.Set("position", "fixed")
	st.Set("left", "0px")
	st.Set("top", "0px")
	st.Set("width", "1px")
	st.Set("height", "1px")
	st.Set("padding", "0")
	st.Set("margin", "0")
	st.Set("border", "0")
	st.Set("outline", "none")
	st.Set("opacity", "0")
	st.Set("fontSize", "16px")
	st.Set("background", "transparent")
	st.Set("color", "transparent")
	st.Set("caretColor", "transparent")
	st.Set("resize", "none")
	st.Set("overflow", "hidden")
	st.Set("pointerEvents", "none")
	st.Set("zIndex", "1")
	body.Call("appendChild", ta)
	return ta
}

func dpr() float64 {
	d := js.Global().Get("devicePixelRatio")
	if d.Type() != js.TypeNumber {
		return 1
	}
	f := d.Float()
	if !(f > 0 && f <= 8) {
		return 1
	}
	return f
}

// cssSize is the canvas's layout box in CSS px.
func (win *Window) cssSize() (float64, float64) {
	r := win.canvas.Call("getBoundingClientRect")
	return r.Get("width").Float(), r.Get("height").Float()
}

// setSize resizes the backing store to the CSS box times the scale.
// Caller holds mu (or is Open).
func (win *Window) setSize(cw, ch float64) bool {
	w := clampSide(int(math.Round(cw * win.scale)))
	h := clampSide(int(math.Round(ch * win.scale)))
	if w == win.w && h == win.h && win.imgData.Truthy() {
		return false
	}
	win.w, win.h = w, h
	win.canvas.Set("width", w)
	win.canvas.Set("height", h)
	win.imgData = win.ctx.Call("createImageData", w, h)
	win.imgBuf = js.Global().Get("Uint8Array").New(win.imgData.Get("data").Get("buffer"))
	return true
}

func clampSide(v int) int {
	return min(max(v, 1), maxSide)
}

// Size returns the canvas size in device pixels.
func (win *Window) Size() (int, int) {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.w, win.h
}

// ScaleFactor is devicePixelRatio.
func (win *Window) ScaleFactor() float64 {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.scale
}

// Present copies the dirty rectangle of img into the canvas (alpha
// forced opaque).
func (win *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("web: nil image")
	}
	win.mu.Lock()
	defer win.mu.Unlock()
	if win.closed {
		return ErrClosed
	}
	r := dirty.Intersect(img.Rect).Intersect(image.Rect(0, 0, win.w, win.h))
	if r.Empty() {
		return nil
	}
	// stage the rows r.Min.Y..r.Max.Y at full canvas width, so one copy
	// lands them in the ImageData; only r's columns are put
	rowBytes := win.w * 4
	n := r.Dy() * rowBytes
	if cap(win.stage) < n {
		win.stage = make([]byte, n)
	}
	st := win.stage[:n]
	x0, x1 := r.Min.X*4, r.Max.X*4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		src := img.Pix[img.PixOffset(r.Min.X, y):]
		dst := st[(y-r.Min.Y)*rowBytes+x0 : (y-r.Min.Y)*rowBytes+x1]
		copy(dst, src[:len(dst)])
		for i := 3; i < len(dst); i += 4 {
			dst[i] = 255
		}
	}
	off := r.Min.Y * rowBytes
	js.CopyBytesToJS(win.imgBuf.Call("subarray", off, off+n), st)
	win.ctx.Call("putImageData", win.imgData, 0, 0, r.Min.X, r.Min.Y, r.Dx(), r.Dy())
	win.frames++
	if st := js.Global().Get("browserGoStats"); st.Type() == js.TypeObject {
		// for the hosting page (cmd/wasmdemo: time to first paint)
		if win.frames == 1 {
			st.Set("firstPaint", js.Global().Get("performance").Call("now"))
		}
		st.Set("frames", win.frames)
	}
	return nil
}

// SetTitle sets document.title.
func (win *Window) SetTitle(title string) {
	js.Global().Get("document").Set("title", title)
}

// SetCursor sets the canvas's CSS cursor.
func (win *Window) SetCursor(c ptypes.Cursor) {
	win.canvas.Get("style").Set("cursor", cssCursor(c))
}

// SetPreeditInline implements platform.TextInput. Preedit strings are
// always emitted as CompositionEvents and drawn inline by the browser.
func (win *Window) SetPreeditInline(bool) {}

// SetTextInputRect implements platform.TextInput (used for
// contenteditable elements where SetTextInputState is not sent).
func (win *Window) SetTextInputRect(r image.Rectangle) {
	if r.Empty() {
		return
	}
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return
	}
	win.editable = true
	win.tapFocusUntil = 0
	rectChanged := r != win.lastCaretRect
	if rectChanged {
		win.lastCaretRect = r
	}
	scale := win.scale
	win.mu.Unlock()
	if rectChanged {
		win.positionTextInput(r, scale)
	}
	win.syncTimer()
}

// SetTextInputState implements platform.TextInputStater. It tracks when
// focus enters or leaves an editable field, updates the hidden
// <textarea>'s virtual-keyboard hints, and blurs it when focus leaves
// editable content.
func (win *Window) SetTextInputState(s ptypes.TextInputState) {
	if s.Kind == ptypes.TextInputNone {
		win.mu.Lock()
		if win.closed {
			win.mu.Unlock()
			return
		}
		win.editable = false
		win.tapFocusUntil = 0
		compEnd := win.ime.Reset()
		win.mu.Unlock()
		win.sendAll(compEnd)
		win.blurTextInput()
		win.syncTimer()
		return
	}
	im := inputModeFor(s.Kind)
	eh := enterKeyHintFor(s.Action)
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return
	}
	wasEditable := win.editable
	win.editable = true
	win.tapFocusUntil = 0
	lastTouch := win.lastTouch
	modeChanged := im != win.lastInputMode
	win.lastInputMode = im
	hintChanged := eh != win.lastEnterHint
	win.lastEnterHint = eh
	rectChanged := !s.Rect.Empty() && s.Rect != win.lastCaretRect
	if rectChanged {
		win.lastCaretRect = s.Rect
	}
	scale := win.scale
	ta := win.ta
	win.mu.Unlock()

	if ta.Truthy() {
		if modeChanged {
			ta.Set("inputMode", im)
		}
		if hintChanged {
			ta.Set("enterKeyHint", eh)
		}
		if rectChanged {
			win.positionTextInput(s.Rect, scale)
		}
	}
	win.syncTimer()
	if lastTouch && !wasEditable && !win.isTextInputFocused() {
		win.focusTextInput()
	}
}

func (win *Window) textArea() js.Value {
	win.mu.Lock()
	defer win.mu.Unlock()
	if win.closed {
		return js.Undefined()
	}
	return win.ta
}

func (win *Window) positionTextInput(r image.Rectangle, scale float64) {
	ta := win.textArea()
	if !ta.Truthy() {
		return
	}
	cw, ch := win.cssSize()
	left, top := clampCaretCSS(r, scale, cw, ch)
	st := ta.Get("style")
	st.Set("left", strconv.FormatFloat(left, 'f', 0, 64)+"px")
	st.Set("top", strconv.FormatFloat(top, 'f', 0, 64)+"px")
}

func (win *Window) isTextInputFocused() bool {
	ta := win.textArea()
	if !ta.Truthy() {
		return false
	}
	ae := js.Global().Get("document").Get("activeElement")
	return ae.Truthy() && ae.Equal(ta)
}

func (win *Window) focusTextInput() {
	ta := win.textArea()
	if !ta.Truthy() {
		return
	}
	opts := js.Global().Get("Object").New()
	opts.Set("preventScroll", true)
	if !tryCall(ta, "focus", opts) {
		tryCall(ta, "focus")
	}
}

func (win *Window) focusTextInputOnTap(now time.Duration) {
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return
	}
	if !win.editable {
		win.tapFocusUntil = now + tapFocusTimeout
	} else {
		win.tapFocusUntil = 0
	}
	win.mu.Unlock()
	win.focusTextInput()
}

func (win *Window) blurTextInput() {
	ta := win.textArea()
	if !ta.Truthy() {
		return
	}
	ta.Set("value", "")
	if win.isTextInputFocused() {
		tryCall(ta, "blur")
	}
}

func (win *Window) wantTouchFocus() bool {
	win.mu.Lock()
	defer win.mu.Unlock()
	return !win.closed && win.lastTouch && (win.editable || win.tapFocusUntil > 0)
}

// Events returns the event stream (closed by Close).
func (win *Window) Events() <-chan ptypes.Event { return win.events }

// Close removes the listeners, stops the touch timer, removes the
// hidden textarea, and closes the event stream.
func (win *Window) Close() error {
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return nil
	}
	win.closed = true
	oldTimer := win.timerID
	win.timerID = js.Undefined()
	ta := win.ta
	win.ta = js.Undefined()
	if win.touch != nil {
		win.touch.Reset()
	}
	win.mu.Unlock()

	if oldTimer.Truthy() {
		js.Global().Call("clearTimeout", oldTimer)
	}
	for _, f := range win.remove {
		f()
	}
	if ta.Truthy() {
		tryCall(ta, "remove")
	}
	for _, f := range win.funcs {
		f.Release()
	}
	close(win.events)
	openMu.Lock()
	if open == win {
		open = nil
	}
	openMu.Unlock()
	return nil
}

// ReadClipboard returns the text last pasted into the page (a paste
// event: no permission prompt) or copied from it. navigator.clipboard
// readText is not used: it prompts on every read.
func (win *Window) ReadClipboard() (string, error) {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.clip, nil
}

// WriteClipboard writes navigator.clipboard (asynchronously; a refusal
// keeps the text in the page-local fallback).
func (win *Window) WriteClipboard(text string) error {
	win.mu.Lock()
	win.clip = text
	win.mu.Unlock()
	cb := js.Global().Get("navigator").Get("clipboard")
	if cb.Truthy() && cb.Get("writeText").Truthy() {
		p := cb.Call("writeText", text)
		var f js.Func
		f = js.FuncOf(func(js.Value, []js.Value) any { f.Release(); return nil })
		p.Call("catch", f)
	}
	return nil
}

// ScreenInfo reports window.screen in device pixels.
func (win *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	s := js.Global().Get("screen")
	if !s.Truthy() {
		return ptypes.ScreenInfo{}, false
	}
	k := dpr()
	px := func(v js.Value) int {
		if v.Type() != js.TypeNumber {
			return 0
		}
		return int(v.Float() * k)
	}
	mon := image.Rect(0, 0, px(s.Get("width")), px(s.Get("height")))
	work := image.Rect(0, 0, px(s.Get("availWidth")), px(s.Get("availHeight")))
	if mon.Empty() {
		return ptypes.ScreenInfo{}, false
	}
	if work.Empty() {
		work = mon
	}
	return ptypes.ScreenInfo{Monitor: mon, Work: work}, true
}

// await waits for a JS promise (from a goroutine that is not a JS
// callback).
func await(p js.Value, d time.Duration) (js.Value, error) {
	type res struct {
		v   js.Value
		err error
	}
	ch := make(chan res, 1)
	ok := js.FuncOf(func(_ js.Value, a []js.Value) any {
		var v js.Value
		if len(a) > 0 {
			v = a[0]
		}
		select {
		case ch <- res{v: v}:
		default:
		}
		return nil
	})
	fail := js.FuncOf(func(_ js.Value, a []js.Value) any {
		msg := "rejected"
		if len(a) > 0 {
			msg = a[0].Call("toString").String()
		}
		select {
		case ch <- res{err: errors.New(msg)}:
		default:
		}
		return nil
	})
	defer ok.Release()
	defer fail.Release()
	p.Call("then", ok, fail)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		return js.Undefined(), errors.New("web: timed out")
	}
}

// tryCall invokes a JS method, returning false if the method is absent
// or throws (e.g. setPointerCapture on a synthetic pointer).
func tryCall(obj js.Value, method string, args ...any) (ok bool) {
	if !obj.Truthy() || obj.Get(method).Type() != js.TypeFunction {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	obj.Call(method, args...)
	return true
}

// send queues an event without blocking (called from JS callbacks);
// motion and wheel events are dropped when the queue is full.
func (win *Window) send(e ptypes.Event) {
	win.mu.Lock()
	closed := win.closed
	win.mu.Unlock()
	if closed {
		return
	}
	select {
	case win.events <- e:
	default:
	}
}

func (win *Window) sendAll(evs []ptypes.Event) {
	for _, ev := range evs {
		win.send(ev)
	}
}

func (win *Window) on(target js.Value, typ string, passive bool, fn func(e js.Value)) {
	f := js.FuncOf(func(_ js.Value, a []js.Value) any {
		if len(a) > 0 {
			fn(a[0])
		}
		return nil
	})
	opts := js.Global().Get("Object").New()
	opts.Set("passive", passive)
	target.Call("addEventListener", typ, f, opts)
	win.funcs = append(win.funcs, f)
	win.remove = append(win.remove, func() { target.Call("removeEventListener", typ, f, opts) })
}

// nextTimerLocked returns the soonest deadline needed by the touch
// recognizer (long press or fling) or the tap-focus blur check.
func (win *Window) nextTimerLocked(now time.Duration) (delay time.Duration, ok bool) {
	if d, need := win.touch.NextTick(now); need {
		delay, ok = d, true
	}
	if win.tapFocusUntil > 0 {
		rem := win.tapFocusUntil - now
		if rem < 0 {
			rem = 0
		}
		if !ok || rem < delay {
			delay, ok = rem, true
		}
	}
	return delay, ok
}

// syncTimer maintains at most one active JS setTimeout for long-press,
// fling ticks, and the tap-focus confirmation timeout.
func (win *Window) syncTimer() {
	g := js.Global()
	win.mu.Lock()
	oldID := win.timerID
	win.timerID = js.Undefined()
	if win.closed {
		win.mu.Unlock()
		if oldID.Truthy() {
			g.Call("clearTimeout", oldID)
		}
		return
	}
	delay, need := win.nextTimerLocked(time.Since(win.start))
	fn := win.timerFn
	win.mu.Unlock()

	if oldID.Truthy() {
		g.Call("clearTimeout", oldID)
	}
	if !need {
		return
	}
	ms := int(math.Ceil(delay.Seconds() * 1000))
	if ms < 1 {
		ms = 1
	}
	id := g.Call("setTimeout", fn, ms)
	win.mu.Lock()
	if win.closed || win.timerID.Truthy() {
		win.mu.Unlock()
		g.Call("clearTimeout", id)
		return
	}
	win.timerID = id
	win.mu.Unlock()
}

func mods(e js.Value) ptypes.Mods {
	var m ptypes.Mods
	if e.Get("shiftKey").Bool() {
		m |= ptypes.ModShift
	}
	if e.Get("ctrlKey").Bool() {
		m |= ptypes.ModCtrl
	}
	if e.Get("altKey").Bool() {
		m |= ptypes.ModAlt
	}
	if e.Get("metaKey").Bool() {
		m |= ptypes.ModMeta
	}
	if gms := e.Get("getModifierState"); gms.Type() == js.TypeFunction {
		if e.Call("getModifierState", "AltGraph").Bool() {
			m |= ptypes.ModAltGraph
		}
		if e.Call("getModifierState", "CapsLock").Bool() {
			m |= ptypes.ModCapsLock
		}
		if e.Call("getModifierState", "NumLock").Bool() {
			m |= ptypes.ModNumLock
		}
	}
	return m
}

func (win *Window) cssPos(e js.Value) (float64, float64) {
	r := win.canvas.Call("getBoundingClientRect")
	return e.Get("clientX").Float() - r.Get("left").Float(),
		e.Get("clientY").Float() - r.Get("top").Float()
}

func (win *Window) pos(e js.Value) (int, int) {
	cx, cy := win.cssPos(e)
	win.mu.Lock()
	k := win.scale
	win.mu.Unlock()
	return int(cx * k), int(cy * k)
}

// domButtons converts MouseEvent.buttons (already DOM bits) to ours.
func domButtons(e js.Value) int { return e.Get("buttons").Int() & 31 }

func jsString(v js.Value) string {
	if v.Type() != js.TypeString {
		return ""
	}
	return v.String()
}

func jsBool(v js.Value) bool {
	return v.Type() == js.TypeBoolean && v.Bool()
}

func isMousePointer(e js.Value) bool {
	return jsString(e.Get("pointerType")) == "mouse"
}

func (win *Window) listen() {
	c := win.canvas
	g := js.Global()
	doc := g.Get("document")

	// Single reusable timer callback for long press, fling, and tap-focus check.
	win.timerFn = js.FuncOf(func(js.Value, []js.Value) any {
		now := time.Since(win.start)
		win.mu.Lock()
		win.timerID = js.Undefined()
		if win.closed {
			win.mu.Unlock()
			return nil
		}
		evs := win.touch.Tick(now)
		shouldBlur := false
		if win.tapFocusUntil > 0 && now >= win.tapFocusUntil {
			win.tapFocusUntil = 0
			shouldBlur = !win.editable
		}
		win.mu.Unlock()

		win.sendAll(evs)
		if shouldBlur {
			win.blurTextInput()
		}
		win.syncTimer()
		return nil
	})
	win.funcs = append(win.funcs, win.timerFn)

	// Pointer Events replace mouse events so mouse behaviour stays identical
	// for pointerType "mouse" while touch/pen go through touchRecognizer
	// with no compatibility-mouse double events.
	win.on(c, "pointerdown", false, func(e js.Value) {
		if isMousePointer(e) {
			win.mu.Lock()
			win.lastTouch = false
			win.tapFocusUntil = 0
			win.mu.Unlock()
			win.syncTimer()
			x, y := win.pos(e)
			ev := ptypes.MouseEvent{X: x, Y: y, Button: e.Get("button").Int(), Buttons: domButtons(e), Mods: mods(e), Kind: ptypes.MouseDown}
			e.Call("preventDefault")
			c.Call("focus")
			win.send(ev)
			return
		}
		// Prevent compatibility mousedown focus transfer and selection.
		e.Call("preventDefault")
		id := e.Get("pointerId").Int()
		tryCall(c, "setPointerCapture", id)
		cx, cy := win.cssPos(e)
		m := mods(e)
		now := time.Since(win.start)
		win.mu.Lock()
		win.lastTouch = true
		blurStale := false
		if !win.editable && win.tapFocusUntil > 0 {
			win.tapFocusUntil = 0
			blurStale = true
		}
		evs := win.touch.Down(id, cx, cy, m, now)
		win.mu.Unlock()
		if blurStale {
			win.blurTextInput()
		}
		win.sendAll(evs)
		win.syncTimer()
	})
	win.on(g, "pointerup", false, func(e js.Value) {
		if isMousePointer(e) {
			x, y := win.pos(e)
			ev := ptypes.MouseEvent{X: x, Y: y, Button: e.Get("button").Int(), Buttons: domButtons(e), Mods: mods(e), Kind: ptypes.MouseUp}
			e.Call("preventDefault")
			win.send(ev)
			return
		}
		id := e.Get("pointerId").Int()
		cx, cy := win.cssPos(e)
		m := mods(e)
		now := time.Since(win.start)
		win.mu.Lock()
		evs, tapped := win.touch.Up(id, cx, cy, m, now)
		win.mu.Unlock()
		win.sendAll(evs)
		if tapped {
			// Focus hidden <textarea> synchronously inside the touch handler
			// so iOS/iPadOS Safari opens the on-screen keyboard.
			win.focusTextInputOnTap(now)
		}
		win.syncTimer()
	})
	win.on(c, "pointermove", true, func(e js.Value) {
		if isMousePointer(e) {
			x, y := win.pos(e)
			win.send(ptypes.MouseEvent{X: x, Y: y, Buttons: domButtons(e), Mods: mods(e), Kind: ptypes.MouseMove})
			return
		}
		id := e.Get("pointerId").Int()
		cx, cy := win.cssPos(e)
		m := mods(e)
		now := time.Since(win.start)
		win.mu.Lock()
		evs := win.touch.Move(id, cx, cy, m, now)
		win.mu.Unlock()
		win.sendAll(evs)
		win.syncTimer()
	})
	win.on(g, "pointercancel", true, func(e js.Value) {
		if isMousePointer(e) {
			return
		}
		id := e.Get("pointerId").Int()
		win.mu.Lock()
		cancelled := win.touch.Cancel(id)
		win.mu.Unlock()
		if cancelled {
			win.syncTimer()
		}
	})
	win.on(c, "pointerenter", true, func(e js.Value) {
		if !isMousePointer(e) {
			return
		}
		x, y := win.pos(e)
		win.send(ptypes.MouseEvent{X: x, Y: y, Buttons: domButtons(e), Mods: mods(e), Kind: ptypes.MouseEnter})
	})
	win.on(c, "pointerleave", true, func(e js.Value) {
		if !isMousePointer(e) {
			return
		}
		x, y := win.pos(e)
		win.send(ptypes.MouseEvent{X: x, Y: y, Buttons: domButtons(e), Mods: mods(e), Kind: ptypes.MouseLeave})
	})
	win.on(c, "click", true, func(js.Value) {
		if win.wantTouchFocus() && !win.isTextInputFocused() {
			win.focusTextInput()
		}
	})
	win.on(c, "contextmenu", false, func(e js.Value) { e.Call("preventDefault") })
	win.on(c, "wheel", false, func(e js.Value) {
		e.Call("preventDefault")
		x, y := win.pos(e)
		mode := e.Get("deltaMode").Int()
		dx, dy := e.Get("deltaX").Float(), e.Get("deltaY").Float()
		if mode == ptypes.DeltaPixel {
			win.mu.Lock()
			k := win.scale
			win.mu.Unlock()
			dx, dy = dx*k, dy*k
		}
		win.send(ptypes.WheelEvent{X: x, Y: y, DX: dx, DY: dy, DeltaMode: mode, Mods: mods(e)})
	})

	key := func(down bool) func(js.Value) {
		return func(e js.Value) {
			if e.Get("isComposing").Bool() {
				return
			}
			k := e.Get("key").String()
			m := mods(e)
			ev := ptypes.KeyEvent{Key: k, Code: e.Get("code").String(), Mods: m, Down: down,
				Repeat: e.Get("repeat").Bool()}
			if down && utf8.RuneCountInString(k) == 1 && m&(ptypes.ModCtrl|ptypes.ModMeta) == 0 &&
				(m&ptypes.ModAlt == 0 || m&ptypes.ModAltGraph != 0) {
				ev.Text = k
			}
			if down && m&(ptypes.ModCtrl|ptypes.ModMeta) != 0 && (k == "v" || k == "V") {
				// let the page's paste event happen: it carries the
				// clipboard text and sends the Ctrl+V on (below)
				return
			}
			e.Call("preventDefault")
			win.send(ev)
		}
	}
	win.on(c, "keydown", false, key(true))
	win.on(c, "keyup", false, key(false))
	onPaste := func(clearTA bool) func(js.Value) {
		return func(e js.Value) {
			e.Call("preventDefault")
			if clearTA {
				if ta := win.textArea(); ta.Truthy() {
					ta.Set("value", "")
				}
			}
			dt := e.Get("clipboardData")
			if !dt.Truthy() {
				return
			}
			s := dt.Call("getData", "text/plain").String()
			win.mu.Lock()
			win.clip = s
			win.mu.Unlock()
			// the keydown of Ctrl+V was let through for this event; the
			// browser's paste command now reads this text (ReadClipboard)
			win.send(ptypes.KeyEvent{Key: "v", Code: "KeyV", Mods: ptypes.ModCtrl, Down: true})
			win.send(ptypes.KeyEvent{Key: "v", Code: "KeyV", Mods: ptypes.ModCtrl})
		}
	}
	win.on(c, "paste", false, onPaste(false))

	onFocus := func(js.Value) {
		win.mu.Lock()
		changed := !win.focused
		win.focused = true
		win.mu.Unlock()
		if changed {
			win.send(ptypes.FocusEvent{Focused: true})
		}
	}
	onBlur := func(e js.Value) {
		ta := win.textArea()
		rel := e.Get("relatedTarget")
		if rel.Truthy() && (rel.Equal(c) || (ta.Truthy() && rel.Equal(ta))) {
			// Focus moved between canvas and hidden textarea: keep the
			// window focused, but end any active IME composition when
			// leaving the textarea so it cannot get stuck.
			if ta.Truthy() && e.Get("target").Equal(ta) {
				win.mu.Lock()
				compEnd := win.ime.Reset()
				win.mu.Unlock()
				ta.Set("value", "")
				win.sendAll(compEnd)
			}
			return
		}
		win.mu.Lock()
		compEnd := win.ime.Reset()
		changed := win.focused
		win.focused = false
		win.mu.Unlock()
		win.sendAll(compEnd)
		if changed {
			win.send(ptypes.FocusEvent{Focused: false})
		}
	}
	win.on(c, "focus", true, onFocus)
	win.on(c, "blur", true, onBlur)

	if ta := win.ta; ta.Truthy() {
		win.on(ta, "keydown", false, func(e js.Value) {
			win.mu.Lock()
			evs, prevent := win.ime.KeyDown(jsString(e.Get("key")), jsString(e.Get("code")),
				mods(e), jsBool(e.Get("repeat")), jsBool(e.Get("isComposing")))
			win.mu.Unlock()
			if prevent {
				e.Call("preventDefault")
			}
			win.sendAll(evs)
		})
		win.on(ta, "keyup", false, func(e js.Value) {
			win.mu.Lock()
			evs, prevent := win.ime.KeyUp(jsString(e.Get("key")), jsString(e.Get("code")),
				mods(e), jsBool(e.Get("isComposing")))
			win.mu.Unlock()
			if prevent {
				e.Call("preventDefault")
			}
			win.sendAll(evs)
		})
		win.on(ta, "beforeinput", false, func(e js.Value) {
			win.mu.Lock()
			evs, prevent := win.ime.BeforeInput(jsString(e.Get("inputType")), jsBool(e.Get("isComposing")))
			win.mu.Unlock()
			if prevent {
				e.Call("preventDefault")
			}
			win.sendAll(evs)
		})
		win.on(ta, "input", true, func(e js.Value) {
			inType := jsString(e.Get("inputType"))
			comp := jsBool(e.Get("isComposing"))
			win.mu.Lock()
			composing := comp || win.ime.composing
			win.mu.Unlock()
			if composing {
				return
			}
			val := jsString(ta.Get("value"))
			ta.Set("value", "")
			win.mu.Lock()
			evs := win.ime.TextInput(inType, val, comp)
			win.mu.Unlock()
			win.sendAll(evs)
		})
		win.on(ta, "compositionstart", true, func(js.Value) {
			win.mu.Lock()
			evs := win.ime.CompositionStart()
			win.mu.Unlock()
			win.sendAll(evs)
		})
		win.on(ta, "compositionupdate", true, func(e js.Value) {
			win.mu.Lock()
			evs := win.ime.CompositionUpdate(jsString(e.Get("data")))
			win.mu.Unlock()
			win.sendAll(evs)
		})
		win.on(ta, "compositionend", true, func(e js.Value) {
			win.mu.Lock()
			evs := win.ime.CompositionEnd(jsString(e.Get("data")))
			win.mu.Unlock()
			ta.Set("value", "")
			win.sendAll(evs)
		})
		win.on(ta, "paste", false, onPaste(true))
		win.on(ta, "focus", true, onFocus)
		win.on(ta, "blur", true, onBlur)
	}

	resetTouch := func(js.Value) {
		win.mu.Lock()
		win.touch.Reset()
		win.tapFocusUntil = 0
		win.mu.Unlock()
		win.syncTimer()
	}
	win.on(g, "blur", true, resetTouch)
	if doc.Truthy() {
		win.on(doc, "visibilitychange", true, func(js.Value) {
			if jsBool(doc.Get("hidden")) {
				resetTouch(js.Undefined())
			}
		})
	}

	resize := func(js.Value) {
		cw, ch := win.cssSize()
		win.mu.Lock()
		k := dpr()
		scaled := k != win.scale
		win.scale = k
		win.touch.SetScale(k)
		changed := win.setSize(cw, ch)
		w, h := win.w, win.h
		win.mu.Unlock()
		if scaled {
			win.send(ptypes.ScaleEvent{Scale: k})
		}
		if changed {
			win.send(ptypes.ResizeEvent{W: w, H: h})
			win.send(ptypes.ScreenEvent{})
		}
	}
	win.on(g, "resize", true, resize)
	if ro := g.Get("ResizeObserver"); ro.Type() == js.TypeFunction {
		f := js.FuncOf(func(js.Value, []js.Value) any { resize(js.Undefined()); return nil })
		obs := ro.New(f)
		obs.Call("observe", c)
		win.funcs = append(win.funcs, f)
		win.remove = append(win.remove, func() { obs.Call("disconnect") })
	}
	win.on(g, "beforeunload", true, func(js.Value) { win.send(ptypes.CloseEvent{}) })
}

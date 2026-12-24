//go:build js && wasm

// Package web is the platform backend of the browser compiled to
// WebAssembly (GOOS=js GOARCH=wasm) and running inside a web page: one
// Window drawn into a <canvas> with putImageData, input from the
// canvas's DOM events, the async clipboard where the page may use it.
//
// Everything here runs on the single wasm thread: JS event callbacks
// only queue events (never block), Present copies the dirty rectangle
// into an ImageData and puts it on the canvas.
package web

import (
	"errors"
	"image"
	"math"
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

var (
	ErrClosed    = errors.New("web: window closed")
	ErrOneWindow = errors.New("web: the page has one window")
)

// open is the page's window while it is open.
var (
	openMu sync.Mutex
	open   *Window
)

// Window is the canvas window. It implements platform.Window,
// platform.Scaler, platform.Clipboard and platform.ScreenInfoer.
type Window struct {
	mu      sync.Mutex
	canvas  js.Value
	ctx     js.Value
	imgData js.Value // ImageData of the canvas size
	imgBuf  js.Value // Uint8Array over imgData.data
	stage   []byte
	w, h    int
	scale   float64
	closed  bool
	clip    string // last text written or pasted (fallback clipboard)
	frames  int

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
	c.Get("style").Set("outline", "none")
	c.Get("style").Set("touchAction", "none")
	opts := js.Global().Get("Object").New()
	opts.Set("alpha", false)
	ctx := c.Call("getContext", "2d", opts)
	if !ctx.Truthy() {
		return nil, errors.New("web: no 2d context")
	}
	win := &Window{canvas: c, ctx: ctx, events: make(chan ptypes.Event, 1024)}
	win.scale = dpr()
	cw, ch := win.cssSize()
	if cw <= 0 || ch <= 0 {
		cw, ch = float64(w)/win.scale, float64(h)/win.scale
		c.Get("style").Set("width", js.ValueOf(cw).String()+"px")
		c.Get("style").Set("height", js.ValueOf(ch).String()+"px")
	}
	win.setSize(cw, ch)
	win.SetTitle(title)
	win.listen()
	c.Call("focus")
	open = win
	return win, nil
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

// Events returns the event stream (closed by Close).
func (win *Window) Events() <-chan ptypes.Event { return win.events }

// Close removes the listeners and closes the event stream.
func (win *Window) Close() error {
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return nil
	}
	win.closed = true
	win.mu.Unlock()
	for _, f := range win.remove {
		f()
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

func (win *Window) pos(e js.Value) (int, int) {
	r := win.canvas.Call("getBoundingClientRect")
	win.mu.Lock()
	k := win.scale
	win.mu.Unlock()
	x := (e.Get("clientX").Float() - r.Get("left").Float()) * k
	y := (e.Get("clientY").Float() - r.Get("top").Float()) * k
	return int(x), int(y)
}

// domButtons converts MouseEvent.buttons (already DOM bits) to ours.
func domButtons(e js.Value) int { return e.Get("buttons").Int() & 31 }

func (win *Window) listen() {
	c := win.canvas
	g := js.Global()
	mouse := func(kind ptypes.MouseKind) func(js.Value) {
		return func(e js.Value) {
			x, y := win.pos(e)
			ev := ptypes.MouseEvent{X: x, Y: y, Buttons: domButtons(e), Mods: mods(e), Kind: kind}
			if kind == ptypes.MouseDown || kind == ptypes.MouseUp {
				ev.Button = e.Get("button").Int()
				e.Call("preventDefault")
				if kind == ptypes.MouseDown {
					c.Call("focus")
				}
			}
			win.send(ev)
		}
	}
	win.on(c, "mousedown", false, mouse(ptypes.MouseDown))
	win.on(g, "mouseup", false, mouse(ptypes.MouseUp)) // also when released outside
	win.on(c, "mousemove", true, mouse(ptypes.MouseMove))
	win.on(c, "mouseenter", true, mouse(ptypes.MouseEnter))
	win.on(c, "mouseleave", true, mouse(ptypes.MouseLeave))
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
	win.on(c, "paste", false, func(e js.Value) {
		e.Call("preventDefault")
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
	})
	win.on(c, "focus", true, func(js.Value) { win.send(ptypes.FocusEvent{Focused: true}) })
	win.on(c, "blur", true, func(js.Value) { win.send(ptypes.FocusEvent{Focused: false}) })
	resize := func(js.Value) {
		cw, ch := win.cssSize()
		win.mu.Lock()
		k := dpr()
		scaled := k != win.scale
		win.scale = k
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

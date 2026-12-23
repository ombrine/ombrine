package webapi

// Canvas bindings, part 1: HTMLCanvasElement members, the per-canvas
// drawing surface, encoding (toDataURL/toBlob) and OffscreenCanvas.
// canvas_ctx.go binds CanvasRenderingContext2D, Path2D, gradients,
// patterns and TextMetrics; canvas_image.go ImageData, ImageBitmap,
// createImageBitmap and image sources (incl. origin tainting).

import (
	"image"
	"math"
	"runtime"
	"strconv"
	"strings"
	"weak"

	"browser/canvas"
	"browser/css"
	"browser/dom"
	"browser/js"
)

// canvasState holds per-window state of the canvas bindings.
type canvasState struct {
	// observed records the documents on which the width/height attribute
	// observer is registered.
	observed map[*dom.Document]bool
	// bitmaps tracks the live pixel buffers (context bitmaps and
	// ImageBitmaps) of the window for the memory budget.
	bitmaps map[weak.Pointer[image.RGBA]]struct{}
}

// canvasBudget bounds the pixels of all live canvas bitmaps and
// ImageBitmaps of a window (4 bytes each). An allocation beyond it yields
// an empty bitmap, as browsers do when canvas memory runs out.
var canvasBudget = canvas.MaxPixels

// bitmapPixels is the pixel count of a canvas bitmap of the given size
// (0 when the canvas package would not allocate it).
func bitmapPixels(width, height int) int64 {
	if width <= 0 || height <= 0 || width > canvas.MaxDimension || height > canvas.MaxDimension {
		return 0
	}
	n := int64(width) * int64(height)
	if n > canvas.MaxPixels {
		return 0
	}
	return n
}

// livePixels sums the tracked live buffers (pruning collected ones),
// excluding skip.
func (cv *canvasState) livePixels(skip *image.RGBA) int64 {
	var total int64
	for wp := range cv.bitmaps {
		img := wp.Value()
		if img == nil {
			delete(cv.bitmaps, wp)
			continue
		}
		if img != skip {
			total += int64(len(img.Pix) / 4)
		}
	}
	return total
}

// reservePixels reports whether n more pixels fit in the budget (old, if
// non-nil, is a buffer being replaced). It collects garbage once before
// giving up.
func (w *Window) reservePixels(n int64, old *image.RGBA) bool {
	if n <= 0 {
		return true
	}
	if w.cv.livePixels(old)+n <= canvasBudget {
		return true
	}
	runtime.GC()
	return w.cv.livePixels(old)+n <= canvasBudget
}

// trackBitmap adds a buffer to the budget.
func (w *Window) trackBitmap(img *image.RGBA) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	w.cv.bitmaps[weak.Make(img)] = struct{}{}
}

// canvasUserData is the dom.Node user-data key of a <canvas>'s surface.
const canvasUserData = "webapi.canvas"

// surface is the drawing surface of a <canvas> element or an
// OffscreenCanvas: its size, its 2D context (nil until getContext('2d'))
// and the JS wrappers handed out for it.
type surface struct {
	w             *Window
	node          *dom.Node  // the <canvas> element (nil for OffscreenCanvas)
	offObj        *js.Object // the OffscreenCanvas wrapper (nil for elements)
	width, height int
	ctx           *canvas.Context2D
	ctxObj        *js.Object
	// wrappers maps *canvas.CanvasGradient / *canvas.CanvasPattern values
	// assigned to fillStyle/strokeStyle back to their JS objects, so the
	// getters return the same object. Weak: a wrapper JS no longer
	// references cannot be compared, so recreating it is unobservable.
	wrappers      map[any]weak.Pointer[js.Object]
	renderPending bool
	inSetter      bool // width/height setter running (observer skips)
}

// maxCanvasAttr is the largest value width/height reflect (HTML
// "non-negative integer" limited to the long range).
const maxCanvasAttr = 2147483647

func canvasDim(n *dom.Node, attr string, def int) int {
	v, ok := n.GetAttribute(attr)
	if !ok {
		return def
	}
	i, ok := parseHTMLInt(v)
	if !ok || i < 0 || i > maxCanvasAttr {
		return def
	}
	return int(i)
}

// surfaceOf returns the surface of a <canvas> element, creating it if
// create is set (nil otherwise when none exists).
func (w *Window) surfaceOf(n *dom.Node, create bool) *surface {
	if n == nil {
		return nil
	}
	if s, ok := n.UserData(canvasUserData).(*surface); ok && s.w == w {
		return s
	}
	if !create {
		return nil
	}
	s := &surface{w: w, node: n}
	s.width, s.height = canvasDim(n, "width", 300), canvasDim(n, "height", 150)
	n.SetUserData(canvasUserData, s)
	return s
}

// markDirty asks the engine to repaint a connected canvas after drawing.
// Requests are coalesced until the engine reads the bitmap again.
func (s *surface) markDirty() {
	if s.renderPending || s.node == nil || !s.node.IsConnected() {
		return
	}
	s.renderPending = true
	s.w.host.RequestRender()
}

// resize applies a new size: the bitmap is cleared and the context state
// reset (even when the size is unchanged, as setting width does).
func (s *surface) resize(width, height int) {
	s.width, s.height = width, height
	if s.ctx != nil {
		bw, bh := width, height
		old := s.ctx.Bitmap()
		same := old != nil && old.Rect.Dx() == bw && old.Rect.Dy() == bh
		if !same && !s.w.reservePixels(bitmapPixels(bw, bh), old) {
			bw, bh = 0, 0
		}
		s.ctx.Resize(bw, bh)
		s.w.trackBitmap(s.ctx.Bitmap())
		s.w.updateElementStyle(s)
	}
	if s.node != nil && s.node.IsConnected() {
		s.renderPending = true
		s.w.host.RequestRender()
	}
}

// syncSize re-reads the width/height attributes of an element surface
// (a backstop for attribute changes the observer did not see).
func (s *surface) syncSize() {
	if s.node == nil {
		return
	}
	nw, nh := canvasDim(s.node, "width", 300), canvasDim(s.node, "height", 150)
	if nw != s.width || nh != s.height {
		s.resize(nw, nh)
	}
}

// wrapperFor returns the live JS wrapper recorded for key, or nil.
func (s *surface) wrapperFor(key any) *js.Object {
	if wp, ok := s.wrappers[key]; ok {
		if o := wp.Value(); o != nil {
			return o
		}
		delete(s.wrappers, key)
	}
	return nil
}

// remember records o as the wrapper of key.
func (s *surface) remember(key any, o *js.Object) {
	if s.wrappers == nil {
		s.wrappers = map[any]weak.Pointer[js.Object]{}
	}
	if len(s.wrappers) >= 256 {
		for k, wp := range s.wrappers {
			if wp.Value() == nil {
				delete(s.wrappers, k)
			}
		}
		if len(s.wrappers) >= 4096 {
			clear(s.wrappers)
		}
	}
	s.wrappers[key] = weak.Make(o)
}

// updateElementStyle feeds the canvas element's computed color, font and
// direction into the context (currentcolor and relative font sizes).
func (w *Window) updateElementStyle(s *surface) {
	if s.ctx == nil || s.node == nil {
		return
	}
	es := canvas.ElementStyle{Color: css.Black}
	if s.node.IsConnected() {
		if r := w.host.Resolver(); r != nil {
			if cs := r.Style(s.node); cs != nil {
				es = canvas.ElementStyle{
					Color:      cs.Color,
					FontSize:   cs.FontSize,
					FontFamily: cs.FontFamily,
					FontWeight: int(cs.FontWeight),
					RTL:        cs.Direction == css.DirectionRtl,
				}
				es.Color.Current = false
			}
		}
	}
	s.ctx.SetElementStyle(es)
}

// observeCanvasAttrs registers (once per document) a mutation observer
// that resets canvases whose width/height attributes change.
func (w *Window) observeCanvasAttrs(d *dom.Document) {
	if d == nil || w.cv.observed[d] {
		return
	}
	w.cv.observed[d] = true
	d.AddObserver(func(rec dom.MutationRecord) {
		if w.closed || rec.Type != dom.MutationAttributes || rec.AttributeNamespace != "" {
			return
		}
		if rec.AttributeName != "width" && rec.AttributeName != "height" {
			return
		}
		n := rec.Target
		if n == nil || !n.IsHTMLElement("canvas") {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				w.consoleOut("error", "internal error in canvas attribute hook")
			}
		}()
		if s := w.surfaceOf(n, false); s != nil && !s.inSetter {
			s.resize(canvasDim(n, "width", 300), canvasDim(n, "height", 150))
		}
	})
}

// canvasBitmapOf implements Window.CanvasBitmap.
func (w *Window) canvasBitmapOf(n *dom.Node) *image.RGBA {
	s := w.surfaceOf(n, false)
	if s == nil || s.ctx == nil {
		return nil
	}
	s.syncSize()
	s.renderPending = false
	b := s.ctx.Bitmap()
	if b == nil || b.Rect.Empty() {
		return nil
	}
	return b
}

// CanvasBitmap returns the current bitmap of a <canvas> element (nil if
// it has no 2D context). The engine paints it as the canvas content. The
// returned image is the live backing store (premultiplied RGBA): the
// engine must not modify it and should copy it if it keeps it beyond the
// current paint.
func (w *Window) CanvasBitmap(n *dom.Node) *image.RGBA {
	if w.canvasBitmap == nil {
		return nil
	}
	return w.canvasBitmap(n)
}

// installCanvas defines HTMLCanvasElement's context API,
// CanvasRenderingContext2D, Path2D, ImageData, gradients, patterns,
// TextMetrics, ImageBitmap and createImageBitmap.
func (w *Window) installCanvas() {
	w.cv = &canvasState{observed: map[*dom.Document]bool{}, bitmaps: map[weak.Pointer[image.RGBA]]struct{}{}}
	w.canvasBitmap = w.canvasBitmapOf

	w.installCanvasSupport() // CanvasGradient, CanvasPattern, TextMetrics, Path2D
	w.installImageData()     // ImageData, ImageBitmap, createImageBitmap
	ctx := w.DefineClass("CanvasRenderingContext2D", "", nil, 0)
	w.installContext2D(ctx, false)
	octx := w.DefineClass("OffscreenCanvasRenderingContext2D", "", nil, 0)
	w.installContext2D(octx, true)
	w.installCanvasElement()
	w.installOffscreenCanvas()
}

// contextOptions converts CanvasRenderingContext2DSettings.
func (c *Call) contextOptions(i int) canvas.Options {
	opts := canvas.DefaultOptions()
	v := c.Arg(i)
	if v.IsNullish() {
		return opts
	}
	o := v.Object()
	if o == nil {
		c.TypeError("parameter %d is not of type 'CanvasRenderingContext2DSettings'.", i+1)
	}
	if x := c.Get(o, "alpha"); !x.IsUndefined() {
		opts.Alpha = c.RT.ToBoolean(x)
	}
	if x := c.Get(o, "colorSpace"); !x.IsUndefined() {
		cs := c.W.toStr(x)
		if cs != "srgb" && cs != "display-p3" {
			c.TypeError("The provided value '%s' is not a valid enum value of type PredefinedColorSpace.", cs)
		}
		opts.ColorSpace = cs
	}
	if x := c.Get(o, "desynchronized"); !x.IsUndefined() {
		opts.Desynchronized = c.RT.ToBoolean(x)
	}
	if x := c.Get(o, "willReadFrequently"); !x.IsUndefined() {
		opts.WillReadFrequently = c.RT.ToBoolean(x)
	}
	return opts
}

// newContext creates the 2D context of s.
func (w *Window) newContext(s *surface, opts canvas.Options, offscreen bool) *js.Object {
	bw, bh := s.width, s.height
	if !w.reservePixels(bitmapPixels(bw, bh), nil) {
		bw, bh = 0, 0
	}
	s.ctx = canvas.NewContext2D(bw, bh, w.host.Fonts(), opts)
	s.ctx.SetInterrupt(w.hostInterrupted) // Stop/time limit inside huge draws (hostinterrupt.go)
	w.trackBitmap(s.ctx.Bitmap())
	name := "CanvasRenderingContext2D"
	if offscreen {
		name = "OffscreenCanvasRenderingContext2D"
	}
	s.ctxObj = w.rt.NewHostObject(w.classes[name].JS, &ctx2dHost{s: s})
	w.updateElementStyle(s)
	return s.ctxObj
}

// readContext returns the context to read pixels from: the real one, or
// a fresh transparent one of the canvas size when there is none.
func (w *Window) readContext(s *surface) *canvas.Context2D {
	if s.ctx != nil {
		return s.ctx
	}
	bw, bh := s.width, s.height
	if !w.reservePixels(bitmapPixels(bw, bh), nil) {
		bw, bh = 0, 0
	}
	return canvas.NewContext2D(bw, bh, w.host.Fonts(), canvas.DefaultOptions())
}

// encodeArgs converts the (type, quality) arguments of toDataURL/toBlob.
func (c *Call) encodeArgs(i int) (string, []float64) {
	mime := "image/png"
	if c.Has(i) {
		mime = strings.ToLower(c.Str(i))
	}
	var q []float64
	if v := c.Arg(i + 1); v.IsNumber() {
		q = append(q, v.Float())
	}
	return mime, q
}

func (w *Window) installCanvasElement() {
	cl := w.classes["HTMLCanvasElement"]
	if cl == nil {
		return
	}
	el := func(c *Call) *dom.Node { return c.Node() }
	dim := func(attr string, def int) {
		cl.Prop(attr, func(c *Call) js.Value {
			return Int(canvasDim(el(c), attr, def))
		}, func(c *Call, v js.Value) {
			n := el(c)
			u := toUint32(w.toNum(v))
			if u > maxCanvasAttr {
				u = uint32(def)
			}
			s := w.surfaceOf(n, false)
			if s != nil {
				s.inSetter = true
				defer func() { s.inSetter = false }()
			}
			n.SetAttribute(attr, strconv.FormatUint(uint64(u), 10))
			if s != nil {
				s.resize(canvasDim(n, "width", 300), canvasDim(n, "height", 150))
			}
		})
	}
	dim("width", 300)
	dim("height", 150)

	cl.Method("getContext", 1, func(c *Call) js.Value {
		c.Need(1)
		n := el(c)
		id := c.Str(0)
		s := w.surfaceOf(n, true)
		switch id {
		case "2d":
			if s.ctx == nil {
				opts := c.contextOptions(1)
				s.syncSize()
				w.observeCanvasAttrs(n.OwnerDocument)
				w.newContext(s, opts, false)
			}
			return s.ctxObj.Value()
		}
		// webgl, webgl2, bitmaprenderer, webgpu and unknown ids: no context.
		return js.Null
	})

	cl.Method("toDataURL", 0, func(c *Call) js.Value {
		s := w.surfaceOf(el(c), true)
		s.syncSize()
		mime, q := c.encodeArgs(0)
		ctx := w.readContext(s)
		if !ctx.OriginClean() {
			c.DOMError("SecurityError", "Tainted canvases may not be exported.")
		}
		u, err := ctx.DataURL(mime, q...)
		c.Check(err)
		return Str(u)
	})

	cl.Method("toBlob", 1, func(c *Call) js.Value {
		c.Need(1)
		cb := c.Arg(0)
		if !cb.IsCallable() {
			c.TypeError("parameter 1 is not of type 'BlobCallback'.")
		}
		s := w.surfaceOf(el(c), true)
		s.syncSize()
		mime, q := c.encodeArgs(1)
		ctx := w.readContext(s)
		if !ctx.OriginClean() {
			c.DOMError("SecurityError", "Tainted canvases may not be exported.")
		}
		data, typ, err := ctx.Encode(mime, q...)
		c.Check(err)
		w.Post("canvas", func() {
			blob := js.Null
			if len(data) > 0 && w.makeBlob != nil {
				blob = w.makeBlob(data, typ)
			}
			w.CallFunction(cb, js.Undefined, blob)
		})
		return js.Undefined
	})
}

// ---------------------------------------------------------------------------
// OffscreenCanvas

type offscreenHost struct {
	s         *surface
	listeners dom.ListenerList
}

func (h *offscreenHost) Listeners() *dom.ListenerList            { return &h.listeners }
func (h *offscreenHost) ParentTarget(*dom.Event) dom.EventTarget { return nil }
func (h *offscreenHost) JSObject() *js.Object                    { return h.s.offObj }

// enforceRange converts argument v as a [EnforceRange] integer type with
// the given bounds (TypeError when non-finite or out of range).
func (c *Call) enforceRange(v js.Value, lo, hi float64, what string) float64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Value is not of type '%s'.", what)
	}
	f = math.Trunc(f)
	if f < lo || f > hi {
		c.TypeError("Value is outside the '%s' value range.", what)
	}
	return f
}

const maxSafeInt = 9007199254740991

// offscreenDim clamps an OffscreenCanvas size to int (sizes beyond the
// canvas limits produce an empty bitmap in the canvas package anyway).
func offscreenDim(f float64) int {
	if f > maxCanvasAttr {
		return maxCanvasAttr
	}
	return int(f)
}

func (w *Window) installOffscreenCanvas() {
	cl := w.DefineClass("OffscreenCanvas", "EventTarget", func(c *Call) js.Value {
		c.Need(2)
		ww := c.enforceRange(c.Arg(0), 0, maxSafeInt, "unsigned long long")
		hh := c.enforceRange(c.Arg(1), 0, maxSafeInt, "unsigned long long")
		s := &surface{w: w, width: offscreenDim(ww), height: offscreenDim(hh)}
		o := c.This.Object()
		s.offObj = o
		o.SetHost(&offscreenHost{s: s})
		return js.Undefined
	}, 2)
	sh := func(c *Call) *surface { return HostAs[*offscreenHost](c).s }
	cl.Prop("width", func(c *Call) js.Value { return Int(sh(c).width) }, func(c *Call, v js.Value) {
		s := sh(c)
		s.resize(offscreenDim(c.enforceRange(v, 0, maxSafeInt, "unsigned long long")), s.height)
	})
	cl.Prop("height", func(c *Call) js.Value { return Int(sh(c).height) }, func(c *Call, v js.Value) {
		s := sh(c)
		s.resize(s.width, offscreenDim(c.enforceRange(v, 0, maxSafeInt, "unsigned long long")))
	})
	cl.Method("getContext", 1, func(c *Call) js.Value {
		c.Need(1)
		s := sh(c)
		id := c.Str(0)
		switch id {
		case "2d":
			if s.ctx == nil {
				w.newContext(s, c.contextOptions(1), true)
			}
			return s.ctxObj.Value()
		case "bitmaprenderer", "webgl", "webgl2", "webgpu":
			return js.Null
		}
		c.TypeError("The provided value '%s' is not a valid enum value of type OffscreenRenderingContextId.", id)
		return js.Null
	})
	cl.Method("transferToImageBitmap", 0, func(c *Call) js.Value {
		s := sh(c)
		if s.ctx == nil {
			c.DOMError("InvalidStateError", "Cannot transfer an ImageBitmap from an OffscreenCanvas with no context.")
		}
		b := s.ctx.Bitmap()
		if !w.reservePixels(int64(len(b.Pix)/4), nil) {
			c.Throw(errBitmapAlloc)
		}
		img := cloneRGBA(b)
		clean := s.ctx.OriginClean()
		// The canvas gets a new transparent (opaque black without alpha)
		// bitmap; the drawing state is kept.
		if s.ctx.ContextAttributes().Alpha {
			clear(b.Pix)
		} else {
			for i := 3; i < len(b.Pix); i += 4 {
				b.Pix[i-3], b.Pix[i-2], b.Pix[i-1], b.Pix[i] = 0, 0, 0, 255
			}
		}
		return w.newImageBitmap(img, clean)
	})
	cl.PromiseMethod("convertToBlob", 0, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value {
			s := sh(c)
			mime := "image/png"
			var q []float64
			if o := c.Obj(0); o != nil {
				if t := c.Get(o, "type"); !t.IsUndefined() {
					mime = strings.ToLower(w.toStr(t))
				}
				if qv := c.Get(o, "quality"); !qv.IsUndefined() {
					q = append(q, w.toNum(qv))
				}
			} else if !c.Arg(0).IsNullish() {
				c.TypeError("parameter 1 is not of type 'ImageEncodeOptions'.")
			}
			ctx := w.readContext(s)
			if !ctx.OriginClean() {
				c.DOMError("SecurityError", "Tainted canvases may not be exported.")
			}
			if s.width == 0 || s.height == 0 {
				c.DOMError("IndexSizeError", "The canvas has no pixels.")
			}
			data, typ, err := ctx.Encode(mime, q...)
			c.Check(err)
			if w.makeBlob == nil {
				c.DOMError("NotSupportedError", "Blobs are not supported.")
			}
			p, resolve, reject := w.NewPromise()
			w.Post("canvas", func() {
				if len(data) == 0 {
					reject(w.ErrorValue(DOMErr("EncodingError", "Encoding failed.")))
					return
				}
				resolve(w.makeBlob(data, typ))
			})
			return p.Value()
		})
	})
}

// promiseCall runs fn, converting exceptions it throws into a rejected
// promise (WebIDL operations returning promises never throw).
func (w *Window) promiseCall(fn func() js.Value) (ret js.Value) {
	defer func() {
		if r := recover(); r != nil {
			if ts, ok := r.(throwSignal); ok {
				if _, intr := ts.err.(*js.InterruptedError); !intr {
					ret = w.RejectedPromise(ts.err)
					return
				}
			}
			panic(r)
		}
	}()
	return fn()
}

// cloneRGBA copies an RGBA image (with origin (0, 0)).
func cloneRGBA(b *image.RGBA) *image.RGBA {
	if b == nil {
		return image.NewRGBA(image.Rectangle{})
	}
	out := image.NewRGBA(image.Rect(0, 0, b.Rect.Dx(), b.Rect.Dy()))
	for y := 0; y < out.Rect.Dy(); y++ {
		si := b.PixOffset(b.Rect.Min.X, b.Rect.Min.Y+y)
		copy(out.Pix[y*out.Stride:y*out.Stride+4*out.Rect.Dx()], b.Pix[si:si+4*out.Rect.Dx()])
	}
	return out
}

package webapi

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"sync/atomic"
	"time"

	"browser/canvas"
	"browser/dom"
	"browser/js"
	"browser/webgl"
)

// WebGL: canvas integration of package webgl (getContext('webgl' |
// 'experimental-webgl' | 'webgl2') on HTMLCanvasElement and
// OffscreenCanvas), context loss events and presentation. The interface
// objects and methods are in webgl_api.go, argument conversions in
// webgl_conv.go.

// WebGLEnabled is the WebGL kill switch (default on). When false,
// getContext returns null for the WebGL ids (after firing
// webglcontextcreationerror). Hosts can also implement WebGLPolicy to
// decide per window.
var WebGLEnabled atomic.Bool

func init() { WebGLEnabled.Store(true) }

// WebGLDrawDeadline overrides the per-draw time budget of new contexts
// (0: the webgl default). Tests shorten it.
var WebGLDrawDeadline time.Duration

// WebGLPolicy is an optional Host interface: WebGLEnabled() false
// disables WebGL for the window.
type WebGLPolicy interface {
	WebGLEnabled() bool
}

// glHost is the host of a WebGL context wrapper.
type glHost struct {
	w   *Window
	s   *surface
	ctx *webgl.Context
	obj *js.Object
	v2  bool
	ext map[string]*js.Object // extension objects by canonical name

	restoreAllowed bool // the last webglcontextlost event was canceled
	lostFired      bool // webglcontextlost was dispatched for the current loss
	restoreQueued  bool
	colorSpace     string
	unpackCS       string
}

func (w *Window) webglEnabled() bool {
	if !WebGLEnabled.Load() {
		return false
	}
	if p, ok := w.host.(WebGLPolicy); ok && !p.WebGLEnabled() {
		return false
	}
	return true
}

// glPage returns the window's shared WebGL page state.
func (w *Window) glPage() *webgl.Page {
	if w.cv.glPage == nil {
		w.cv.glPage = webgl.NewPage(0)
		w.cv.glPage.Disabled = w.closed // no contexts after Close
	}
	return w.cv.glPage
}

// WebGLMemory reports the bytes charged by the window's WebGL contexts
// and how many are live (memory diagnostics and tests).
func (w *Window) WebGLMemory() (used int64, live int) {
	if p := w.cv.glPage; p != nil {
		return p.Used(), p.Live()
	}
	return 0, 0
}

// webglClose releases every WebGL context of the window (or worker
// scope, for OffscreenCanvas) and its page budget: called by Window.Close.
// The emptied page stays, disabled, so later getContext calls fail.
func (w *Window) webglClose() {
	if p := w.cv.glPage; p != nil {
		p.ReleaseAll()
	}
}

// isWebGLID reports a WebGL context id and its version.
func isWebGLID(id string) (webgl.Version, bool) {
	switch id {
	case "webgl", "experimental-webgl":
		return webgl.WebGL1, true
	case "webgl2":
		return webgl.WebGL2, true
	}
	return 0, false
}

// glAttributes converts WebGLContextAttributes.
func (c *Call) glAttributes(i int) webgl.ContextAttributes {
	a := webgl.DefaultAttributes()
	v := c.Arg(i)
	if v.IsNullish() {
		return a
	}
	o := v.Object()
	if o == nil {
		c.TypeError("parameter %d is not of type 'WebGLContextAttributes'.", i+1)
	}
	b := func(name string, dst *bool) {
		if x := c.Get(o, name); !x.IsUndefined() {
			*dst = c.RT.ToBoolean(x)
		}
	}
	// dictionary members in lexicographic order (WebIDL)
	b("alpha", &a.Alpha)
	b("antialias", &a.Antialias)
	b("depth", &a.Depth)
	b("desynchronized", &a.Desynchronized)
	b("failIfMajorPerformanceCaveat", &a.FailIfMajorPerformanceCaveat)
	if x := c.Get(o, "powerPreference"); !x.IsUndefined() {
		p := c.W.toStr(x)
		switch p {
		case "default", "low-power", "high-performance":
			a.PowerPreference = p
		default:
			c.TypeError("The provided value '%s' is not a valid enum value of type WebGLPowerPreference.", p)
		}
	}
	b("premultipliedAlpha", &a.PremultipliedAlpha)
	b("preserveDrawingBuffer", &a.PreserveDrawingBuffer)
	b("stencil", &a.Stencil)
	b("xrCompatible", &a.XRCompatible)
	return a
}

// glDrawingSize returns the drawing buffer size for a canvas size,
// reserving the pixels in the canvas budget (1x1 when over budget).
func (w *Window) glDrawingSize(width, height int) (int, int) {
	// a zero side becomes 1 (a 2x0 canvas has a 2x1 drawing buffer)
	width, height = max(width, 1), max(height, 1)
	if n := bitmapPixels(width, height); n == 0 || !w.reservePixels(n, nil) {
		return 1, 1
	}
	return width, height
}

// getGLContext implements getContext for the WebGL ids.
func (w *Window) getGLContext(c *Call, s *surface, ver webgl.Version) js.Value {
	if s.ctx != nil {
		return js.Null
	}
	if s.gl != nil {
		if s.gl.v2 == (ver == webgl.WebGL2) {
			return s.gl.obj.Value()
		}
		return js.Null
	}
	attrs := c.glAttributes(1)
	if !w.webglEnabled() {
		w.glCreationError(s, "WebGL is disabled.")
		return js.Null
	}
	if s.node != nil {
		s.syncSize()
		w.observeCanvasAttrs(s.node.OwnerDocument)
	}
	bw, bh := w.glDrawingSize(s.width, s.height)
	ctx, err := webgl.New(webgl.Options{Version: ver, Attributes: attrs, Width: bw, Height: bh, Page: w.glPage(), DrawDeadline: WebGLDrawDeadline,
		GPU: w.glOpenGPU(ver, attrs, bw, bh)})
	if err != nil {
		w.glCreationError(s, err.Error())
		return js.Null
	}
	h := &glHost{w: w, s: s, ctx: ctx, v2: ver == webgl.WebGL2, ext: map[string]*js.Object{}, colorSpace: "srgb", unpackCS: "srgb"}
	name := "WebGLRenderingContext"
	if h.v2 {
		name = "WebGL2RenderingContext"
	}
	h.obj = w.rt.NewHostObject(w.classes[name].JS, h)
	s.gl = h
	ctx.OnLost = func(webgl.LossReason) {
		w.consoleOut("warn", "WebGL: CONTEXT_LOST_WEBGL: "+ctx.LossDetail())
		w.Post("webgl", h.fireLost)
	}
	ctx.SetOnWarning(func(msg string) { w.consoleOut("warn", "WebGL: "+msg) })
	ctx.OnTaskWork = func() {
		w.Post("webgl", func() { h.ctx.TaskBoundary() })
	}
	ctx.SetOnDirty(func() { s.markDirty() })
	return h.obj.Value()
}

// glTarget returns the event target of a surface.
func (w *Window) glDispatch(s *surface, ev *dom.Event) bool {
	if s.node != nil {
		return w.DispatchEvent(s.node, ev)
	}
	if s.offObj != nil {
		if t, ok := s.offObj.Host().(*offscreenHost); ok {
			return w.DispatchTo(t, ev)
		}
	}
	return true
}

func newGLEvent(typ, msg string, cancelable bool) *dom.Event {
	ev := dom.NewEvent(typ, false, cancelable)
	ev.Interface = "WebGLContextEvent"
	ev.Detail = &EventData{Message: msg}
	return ev
}

// glCreationError fires webglcontextcreationerror (synchronously, as
// browsers do during getContext).
func (w *Window) glCreationError(s *surface, msg string) {
	w.glDispatch(s, newGLEvent("webglcontextcreationerror", msg, false))
}

// fireLost dispatches webglcontextlost (a task queued by OnLost).
func (h *glHost) fireLost() {
	if !h.ctx.IsContextLost() {
		return
	}
	notCanceled := h.w.glDispatch(h.s, newGLEvent("webglcontextlost", "", true))
	h.restoreAllowed = !notCanceled
	h.lostFired = true
	if h.s.node != nil {
		h.s.markDirty() // a lost context presents nothing
	}
}

// requestRestore implements WEBGL_lose_context.restoreContext.
func (h *glHost) requestRestore() {
	if !h.ctx.IsContextLost() {
		h.ctx.ReportError(webgl.INVALID_OPERATION)
		return
	}
	if !h.ctx.CanRestore() {
		h.ctx.RestoreContext() // records INVALID_OPERATION
		return
	}
	if h.lostFired && !h.restoreAllowed {
		// the page did not preventDefault() the webglcontextlost event
		h.ctx.ReportLostError(webgl.INVALID_OPERATION)
		return
	}
	if h.restoreQueued {
		return
	}
	h.restoreQueued = true
	h.w.Post("webgl", func() {
		h.restoreQueued = false
		if !h.restoreAllowed || !h.ctx.CanRestore() {
			return
		}
		bw, bh := h.w.glDrawingSize(h.s.width, h.s.height)
		h.ctx.Resize(bw, bh)
		if h.ctx.RestoreContext() {
			for name, o := range h.ext {
				if name != "WEBGL_lose_context" {
					if eh, ok := o.Host().(*glExtHost); ok {
						eh.lost = true
					}
					delete(h.ext, name)
				}
			}
			h.restoreAllowed, h.lostFired = false, false
			h.w.glDispatch(h.s, newGLEvent("webglcontextrestored", "", false))
			h.s.markDirty()
		}
	})
}

// resize follows a canvas size change.
func (h *glHost) resize(width, height int) {
	bw, bh := h.w.glDrawingSize(width, height)
	h.ctx.Resize(bw, bh)
}

// flushWebGLGPU flushes any buffered GPU WebGL commands for this window
// without blocking, overlapping GPU execution with layout and paint.
func (w *Window) flushWebGLGPU() {
	if w.cv != nil && w.cv.glPage != nil {
		w.cv.glPage.FlushGPU()
	}
}

// glBitmap implements CanvasBitmap for a WebGL canvas: the presented
// frame (premultiplied, top row first).
func (w *Window) glBitmap(s *surface) *image.RGBA {
	s.syncSize()
	s.renderPending = false
	img := s.gl.ctx.Present()
	if img == nil || img.Rect.Empty() {
		return nil
	}
	w.trackBitmap(img)
	return img
}

// glSnapshot returns what drawImage/texImage/toDataURL read from a WebGL
// canvas: the drawing buffer if drawn since the last presentation, else
// the presented frame (transparent black when lost).
func (w *Window) glSnapshot(s *surface) *image.RGBA {
	if img := s.gl.ctx.Snapshot(); img != nil {
		return img
	}
	// lost: transparent, at most drawing-buffer sized, within the canvas
	// pixel budget
	bw, bh := min(max(s.width, 0), webgl.MaxDrawingBufferDim), min(max(s.height, 0), webgl.MaxDrawingBufferDim)
	if n := bitmapPixels(bw, bh); n == 0 || !w.reservePixels(n, nil) {
		bw, bh = 0, 0
	}
	img := image.NewRGBA(image.Rect(0, 0, bw, bh))
	w.trackBitmap(img)
	return img
}

// glStraight returns the straight-alpha drawing buffer of a WebGL canvas
// created with premultipliedAlpha false (nil otherwise).
func (w *Window) glStraight(s *surface) *image.NRGBA {
	if s == nil || s.gl == nil {
		return nil
	}
	img := s.gl.ctx.SnapshotStraight()
	if img == nil || img.Rect.Empty() || s.width == 0 || s.height == 0 {
		return nil
	}
	return img // transient, as glSnapshot's copy
}

// glEncodeStraight encodes a premultipliedAlpha:false WebGL canvas as PNG
// from its straight pixels (going through a premultiplied 2D bitmap would
// lose the color of translucent pixels). ok is false when it does not
// apply: another context, a JPEG request or a zero-sized canvas.
func (w *Window) glEncodeStraight(s *surface, mime string) (data []byte, ok bool) {
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/jpg":
		return nil, false
	}
	img := w.glStraight(s)
	if img == nil {
		return nil, false
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

func pngDataURL(data []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

// glReadContext returns a 2D context holding the WebGL canvas snapshot
// (for toDataURL, toBlob and convertToBlob).
func (w *Window) glReadContext(s *surface) *canvas.Context2D {
	img := w.glSnapshot(s)
	bw, bh := img.Rect.Dx(), img.Rect.Dy()
	ctx := canvas.NewContext2D(bw, bh, w.host.Fonts(), canvas.DefaultOptions())
	if b := ctx.Bitmap(); b != nil && len(b.Pix) == len(img.Pix) {
		copy(b.Pix, img.Pix)
	}
	return ctx
}

// glTransfer implements OffscreenCanvas.transferToImageBitmap for WebGL.
func (w *Window) glTransfer(c *Call, s *surface) js.Value {
	img := w.glSnapshot(s)
	if !w.reservePixels(int64(len(img.Pix)/4), nil) {
		c.Throw(errBitmapAlloc)
	}
	out := cloneRGBA(img)
	s.gl.ctx.Transfer() // starts a new, cleared frame
	return w.newImageBitmap(out, true)
}

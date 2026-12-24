package webapi

// WebCodecs VideoFrame and VideoColorSpace, their use as canvas image
// sources (drawImage, createImageBitmap, createPattern, texImage2D), and
// their structured cloning and transfer.

import (
	"errors"
	"image"
	"math"
	"runtime"
	"sync/atomic"
	"time"
	"weak"

	"browser/dom"
	"browser/js"
	"browser/media/webcodecs"
)

// wcFrameRef is a VideoFrame's [[resource reference]], shared with the
// object's GC cleanup (which releases a frame script never closed).
type wcFrameRef struct {
	f atomic.Pointer[webcodecs.Frame]
}

// take clears the reference and returns the frame (nil when closed).
func (r *wcFrameRef) take() *webcodecs.Frame { return r.f.Swap(nil) }

// videoFrameHost is the host of a VideoFrame.
type videoFrameHost struct {
	ref          *wcFrameRef
	format       webcodecs.PixelFormat
	codedW       int
	codedH       int
	vis          webcodecs.Rect
	dispW, dispH int
	ts           int64
	dur          int64
	hasDur       bool
	rotation     int
	flip         bool
	rtpTS        int64
	hasRTP       bool
	color        webcodecs.ColorSpace

	csObj, codedRectObj, visRectObj *js.Object
}

// frame returns the resource (nil when closed).
func (h *videoFrameHost) frame() *webcodecs.Frame { return h.ref.f.Load() }

// wcFrameMeta is a VideoFrame's state without the resource (for clones
// and transfers between realms).
type wcFrameMeta struct {
	vis          webcodecs.Rect
	dispW, dispH int
	ts, dur      int64
	hasDur       bool
	rotation     int
	flip         bool
	rtpTS        int64
	hasRTP       bool
}

func (h *videoFrameHost) meta() wcFrameMeta {
	return wcFrameMeta{h.vis, h.dispW, h.dispH, h.ts, h.dur, h.hasDur, h.rotation, h.flip, h.rtpTS, h.hasRTP}
}

const wcUnclosedWarning = "A VideoFrame was garbage collected without being closed. Applications should call close() on frames when done with them to prevent stalls."

// wcFrameCleanup is the GC cleanup state of a VideoFrame object.
type wcFrameCleanup struct {
	ref *wcFrameRef
	w   weak.Pointer[Window]
	b   *wcBudget
}

func (cl wcFrameCleanup) run() {
	f := cl.ref.take()
	if f == nil {
		return
	}
	f.Unref()
	w := cl.w.Value()
	if w == nil {
		return
	}
	cl.b.mu.Lock()
	now := time.Now()
	warn := now.Sub(cl.b.lastWarn) >= wcWarnInterval
	if warn {
		cl.b.lastWarn = now
	}
	cl.b.mu.Unlock()
	if warn {
		w.Post("webcodecs", func() { w.consoleOut("warn", wcUnclosedWarning) })
	}
}

// newVideoFrame wraps a frame resource (whose reference the new object
// adopts) in a VideoFrame object.
func (w *Window) newVideoFrame(f *webcodecs.Frame, m wcFrameMeta) js.Value {
	h := &videoFrameHost{ref: &wcFrameRef{}}
	h.ref.f.Store(f)
	h.format, h.codedW, h.codedH, h.color = f.Format, f.CodedWidth, f.CodedHeight, f.Color
	h.vis, h.dispW, h.dispH, h.ts, h.dur, h.hasDur = m.vis, m.dispW, m.dispH, m.ts, m.dur, m.hasDur
	h.rotation, h.flip, h.rtpTS, h.hasRTP = m.rotation, m.flip, m.rtpTS, m.hasRTP
	o := w.rt.NewHostObject(w.classes["VideoFrame"].JS, h)
	runtime.AddCleanup(h, wcFrameCleanup.run, wcFrameCleanup{ref: h.ref, w: weak.Make(w), b: w.wcBudget()})
	return o.Value()
}

// closeFrame is "Close VideoFrame".
func (h *videoFrameHost) close() {
	if f := h.ref.take(); f != nil {
		f.Unref()
	}
	h.format = webcodecs.FormatNone
	h.codedW, h.codedH, h.dispW, h.dispH, h.rotation = 0, 0, 0, 0, 0
	h.vis = webcodecs.Rect{}
	h.flip, h.hasRTP = false, false
	h.codedRectObj, h.visRectObj = nil, nil
}

// drawImage returns the frame as drawn (display size, orientation).
func (h *videoFrameHost) drawImage() image.Image {
	f := h.frame()
	if f == nil {
		return nil
	}
	img := f.DrawImage(h.vis, h.dispW, h.dispH, h.rotation, h.flip)
	if img == nil {
		return nil
	}
	return img
}

// videoFrameSource resolves a VideoFrame CanvasImageSource (canvas
// wiring). A closed frame is an InvalidStateError. Frames are always
// origin-clean: tainted sources cannot make one.
func (w *Window) videoFrameSource(c *Call, h *videoFrameHost) imgSrc {
	if h.frame() == nil {
		c.DOMError("InvalidStateError", "The VideoFrame has been closed.")
	}
	img := h.drawImage()
	if img == nil {
		return imgSrc{}
	}
	return imgSrc{img: img, clean: true}
}

// ---------------------------------------------------------------------------
// VideoColorSpace

type videoColorSpaceHost struct{ cs webcodecs.ColorSpace }

// wcColorSpaceInit converts a VideoColorSpaceInit (members are nullable
// enums and a nullable boolean; absent and null are null).
func (c *Call) wcColorSpaceInit(v js.Value, ctx string) webcodecs.ColorSpace {
	cs := webcodecs.NullColorSpace
	o := c.wcDict(v, ctx, "VideoColorSpaceInit")
	if o == nil {
		return cs
	}
	enum := func(k string, ok func(string) bool, name string) string {
		x := c.wcGet(o, k)
		if x.IsNullish() {
			return ""
		}
		s := c.W.toStr(x)
		if !ok(s) {
			c.TypeError("%sFailed to read the '%s' property from 'VideoColorSpaceInit': The provided value '%s' is not a valid enum value of type %s.", ctx, k, s, name)
		}
		return s
	}
	if x := c.wcGet(o, "fullRange"); !x.IsNullish() {
		cs.FullRange = 0
		if c.RT.ToBoolean(x) {
			cs.FullRange = 1
		}
	}
	cs.Matrix = enum("matrix", webcodecs.ValidMatrix, "VideoMatrixCoefficients")
	cs.Primaries = enum("primaries", webcodecs.ValidPrimaries, "VideoColorPrimaries")
	cs.Transfer = enum("transfer", webcodecs.ValidTransfer, "VideoTransferCharacteristics")
	return cs
}

// wcColorSpaceDict returns a VideoColorSpaceInit dictionary.
func (w *Window) wcColorSpaceDict(cs webcodecs.ColorSpace) js.Value {
	o := w.rt.NewObject()
	str := func(s string) js.Value {
		if s == "" {
			return js.Null
		}
		return Str(s)
	}
	// dictionary members in WebIDL (lexicographic) order, as Chromium
	if cs.FullRange < 0 {
		o.Set(w.rt, "fullRange", js.Null)
	} else {
		o.Set(w.rt, "fullRange", Bool(cs.FullRange == 1))
	}
	o.Set(w.rt, "matrix", str(cs.Matrix))
	o.Set(w.rt, "primaries", str(cs.Primaries))
	o.Set(w.rt, "transfer", str(cs.Transfer))
	return o.Value()
}

func (w *Window) newVideoColorSpace(cs webcodecs.ColorSpace) *js.Object {
	return w.rt.NewHostObject(w.classes["VideoColorSpace"].JS, &videoColorSpaceHost{cs: cs})
}

func (w *Window) installVideoColorSpace() {
	cl := w.DefineClass("VideoColorSpace", "", func(c *Call) js.Value {
		cs := c.wcColorSpaceInit(c.Arg(0), "Failed to construct 'VideoColorSpace': ")
		c.This.Object().SetHost(&videoColorSpaceHost{cs: cs})
		return js.Undefined
	}, 0)
	hs := func(c *Call) webcodecs.ColorSpace { return HostAs[*videoColorSpaceHost](c).cs }
	str := func(s string) js.Value {
		if s == "" {
			return js.Null
		}
		return Str(s)
	}
	cl.Getter("primaries", func(c *Call) js.Value { return str(hs(c).Primaries) })
	cl.Getter("transfer", func(c *Call) js.Value { return str(hs(c).Transfer) })
	cl.Getter("matrix", func(c *Call) js.Value { return str(hs(c).Matrix) })
	cl.Getter("fullRange", func(c *Call) js.Value {
		if fr := hs(c).FullRange; fr >= 0 {
			return Bool(fr == 1)
		}
		return js.Null
	})
	cl.Method("toJSON", 0, func(c *Call) js.Value { return w.wcColorSpaceDict(hs(c)) })
}

// ---------------------------------------------------------------------------
// VideoFrame

func (w *Window) installVideoFrame() {
	const ctorPfx = "Failed to construct 'VideoFrame': "
	cl := w.DefineClass("VideoFrame", "", func(c *Call) js.Value {
		c.Need(1)
		o := c.This.Object()
		var h *videoFrameHost
		if _, isBuf, _ := w.wcBuffer(c.Arg(0)); isBuf {
			h = w.videoFrameFromBuffer(c, ctorPfx)
		} else {
			h = w.videoFrameFromImage(c, ctorPfx)
		}
		o.SetHost(h)
		runtime.AddCleanup(h, wcFrameCleanup.run, wcFrameCleanup{ref: h.ref, w: weak.Make(w), b: w.wcBudget()})
		return js.Undefined
	}, 1)
	hf := func(c *Call) *videoFrameHost { return HostAs[*videoFrameHost](c) }
	cl.Getter("format", func(c *Call) js.Value {
		h := hf(c)
		if h.frame() == nil {
			return js.Null
		}
		return Str(h.format.String())
	})
	cl.Getter("codedWidth", func(c *Call) js.Value { return Int(hf(c).codedW) })
	cl.Getter("codedHeight", func(c *Call) js.Value { return Int(hf(c).codedH) })
	rect := func(r webcodecs.Rect) *js.Object {
		cls := w.classes["DOMRectReadOnly"]
		if cls == nil {
			return nil
		}
		return w.rt.NewHostObject(cls.JS, &rectHost{float64(r.X), float64(r.Y), float64(r.W), float64(r.H)})
	}
	cl.Getter("codedRect", func(c *Call) js.Value {
		h := hf(c)
		if h.frame() == nil {
			return js.Null
		}
		if h.codedRectObj == nil {
			h.codedRectObj = rect(webcodecs.Rect{W: h.codedW, H: h.codedH})
		}
		if h.codedRectObj == nil {
			return js.Null
		}
		return h.codedRectObj.Value()
	})
	cl.Getter("visibleRect", func(c *Call) js.Value {
		h := hf(c)
		if h.frame() == nil {
			return js.Null
		}
		if h.visRectObj == nil {
			h.visRectObj = rect(h.vis)
		}
		if h.visRectObj == nil {
			return js.Null
		}
		return h.visRectObj.Value()
	})
	cl.Getter("rotation", func(c *Call) js.Value { return Int(hf(c).rotation) })
	cl.Getter("flip", func(c *Call) js.Value { return Bool(hf(c).flip) })
	cl.Getter("displayWidth", func(c *Call) js.Value { return Int(hf(c).dispW) })
	cl.Getter("displayHeight", func(c *Call) js.Value { return Int(hf(c).dispH) })
	cl.Getter("duration", func(c *Call) js.Value {
		h := hf(c)
		if !h.hasDur {
			return js.Null
		}
		return Num(float64(h.dur))
	})
	cl.Getter("timestamp", func(c *Call) js.Value { return Num(float64(hf(c).ts)) })
	cl.Getter("colorSpace", func(c *Call) js.Value {
		h := hf(c)
		if h.csObj == nil {
			cs := h.color
			if h.frame() == nil {
				cs = webcodecs.NullColorSpace
			}
			h.csObj = w.newVideoColorSpace(cs)
		}
		return h.csObj.Value()
	})
	cl.Method("metadata", 0, func(c *Call) js.Value {
		h := hf(c)
		if h.frame() == nil {
			c.DOMError("InvalidStateError", "Failed to execute 'metadata' on 'VideoFrame': VideoFrame is closed.")
		}
		o := w.rt.NewObject()
		if h.hasRTP {
			o.Set(w.rt, "rtpTimestamp", Num(float64(h.rtpTS)))
		}
		return o.Value()
	})
	cl.Method("allocationSize", 0, func(c *Call) js.Value {
		const pfx = "Failed to execute 'allocationSize' on 'VideoFrame': "
		h := hf(c)
		f := h.frame()
		if f == nil {
			c.DOMError("InvalidStateError", pfx+"VideoFrame is closed.")
		}
		opts := c.wcCopyOptions(c.Arg(0), pfx)
		_, _, _, n, err := f.PrepareCopy(h.vis, opts)
		if err != nil {
			c.Throw(wcGoErr(err, pfx))
		}
		return Int(n)
	})
	cl.PromiseMethod("copyTo", 1, func(c *Call) js.Value {
		const pfx = "Failed to execute 'copyTo' on 'VideoFrame': "
		h := hf(c)
		c.Need(1)
		f := h.frame()
		if f == nil {
			c.DOMError("InvalidStateError", pfx+"VideoFrame is closed.")
		}
		dst, isBuf, detached := w.wcBuffer(c.Arg(0))
		if !isBuf {
			c.TypeError("%sparameter 1 is not of type '(ArrayBuffer or ArrayBufferView)'.", pfx)
		}
		opts := c.wcCopyOptions(c.Arg(1), pfx)
		// the options' getters may have run script: re-read the buffer
		dst, _, detached = w.wcBuffer(c.Arg(0))
		if detached {
			c.TypeError("%sThe destination buffer is detached.", pfx)
		}
		if h.frame() == nil {
			c.DOMError("InvalidStateError", pfx+"VideoFrame is closed.")
		}
		r, format, layout, n, err := f.PrepareCopy(h.vis, opts)
		if err != nil {
			c.Throw(wcGoErr(err, pfx))
		}
		if len(dst) < n {
			c.TypeError("%sThe provided buffer has byteLength %d, which is less than the minimum size %d.", pfx, len(dst), n)
		}
		f.CopyTo(dst, r, format, layout)
		return w.ResolvedPromise(w.wcLayoutValue(layout))
	})
	cl.Method("clone", 0, func(c *Call) js.Value {
		h := hf(c)
		f := h.frame()
		if f == nil {
			c.DOMError("InvalidStateError", "Failed to execute 'clone' on 'VideoFrame': Cannot clone closed VideoFrame.")
		}
		return w.newVideoFrame(f.Ref(), h.meta())
	})
	cl.Method("close", 0, func(c *Call) js.Value {
		hf(c).close()
		return js.Undefined
	})
}

// wcGoErr converts a media/webcodecs error to the JS error to throw.
func wcGoErr(err error, pfx string) error {
	msg := err.Error()
	if i := len("webcodecs: type error: "); len(msg) > i && msg[:i] == "webcodecs: type error: " {
		msg = msg[i:]
	} else if i := len("webcodecs: range error: "); len(msg) > i && msg[:i] == "webcodecs: range error: " {
		msg = msg[i:]
	}
	switch {
	case errors.Is(err, webcodecs.ErrType):
		return TypeErr("%s%s", pfx, msg)
	case errors.Is(err, webcodecs.ErrRange):
		return RangeErr("%s%s", pfx, msg)
	case errors.Is(err, webcodecs.ErrNotSupported):
		return DOMErr("NotSupportedError", pfx+msg)
	}
	return DOMErr("OperationError", pfx+msg)
}

// wcCopyOptions converts VideoFrameCopyToOptions.
func (c *Call) wcCopyOptions(v js.Value, pfx string) webcodecs.CopyOptions {
	var o webcodecs.CopyOptions
	d := c.wcDict(v, pfx, "VideoFrameCopyToOptions")
	if d == nil {
		return o
	}
	const dict = "VideoFrameCopyToOptions"
	if x := c.wcGet(d, "colorSpace"); !x.IsUndefined() {
		o.DisplayP3 = c.wcEnum(x, []string{"srgb", "display-p3"}, pfx, "colorSpace", dict, "PredefinedColorSpace") == "display-p3"
	}
	if x := c.wcGet(d, "format"); !x.IsUndefined() {
		s := c.W.toStr(x)
		f, ok := webcodecs.ParsePixelFormat(s)
		if !ok {
			c.TypeError("%sFailed to read the 'format' property from '%s': The provided value '%s' is not a valid enum value of type VideoPixelFormat.", pfx, dict, s)
		}
		o.Format = f
	}
	o.Layout = c.wcLayout(c.wcGet(d, "layout"), pfx, dict)
	o.Rect = c.wcRectInit(c.wcGet(d, "rect"), pfx, "rect", dict)
	return o
}

// wcFrameInit holds the members common to VideoFrameInit and
// VideoFrameBufferInit.
type wcFrameInit struct {
	dispW, dispH  int
	hasDispW      bool
	hasDispH      bool
	ts, dur       int64
	hasTS, hasDur bool
	rotation      int
	flip          bool
	vis           *webcodecs.Rect
	rtpTS         int64
	hasRTP        bool
	discardAlpha  bool
}

// wcReadMetadata reads the VideoFrameMetadata members we keep.
func (c *Call) wcReadMetadata(v js.Value, pfx string, in *wcFrameInit) {
	d := c.wcDict(v, pfx, "VideoFrameMetadata")
	if d == nil {
		return
	}
	if x := c.wcGet(d, "rtpTimestamp"); !x.IsUndefined() {
		in.rtpTS = int64(c.wcUL(x, pfx, "rtpTimestamp", "VideoFrameMetadata"))
		in.hasRTP = true
	}
}

// checkDisplay validates displayWidth/displayHeight (both or neither,
// non-zero).
func (c *Call) wcCheckDisplay(in *wcFrameInit, pfx string) {
	if in.hasDispW != in.hasDispH {
		c.TypeError("%sdisplayWidth and displayHeight must both be present or both absent.", pfx)
	}
	if in.hasDispW && (in.dispW == 0 || in.dispH == 0) {
		c.TypeError("%sInvalid display size: displayWidth and displayHeight must be non-zero.", pfx)
	}
}

func (w *Window) videoFrameFromBuffer(c *Call, pfx string) *videoFrameHost {
	const dict = "VideoFrameBufferInit"
	d := c.wcDict(c.Arg(1), pfx, dict)
	if d == nil {
		c.TypeError("%sFailed to read the 'codedHeight' property from '%s': Required member is undefined.", pfx, dict)
	}
	var in wcFrameInit
	// members in lexicographic order
	x := c.wcGet(d, "codedHeight")
	c.wcRequired(x, pfx, "codedHeight", dict)
	codedH := c.wcUL(x, pfx, "codedHeight", dict)
	x = c.wcGet(d, "codedWidth")
	c.wcRequired(x, pfx, "codedWidth", dict)
	codedW := c.wcUL(x, pfx, "codedWidth", dict)
	colorV := c.wcGet(d, "colorSpace")
	var cs webcodecs.ColorSpace
	hasCS := !colorV.IsUndefined()
	if hasCS {
		cs = c.wcColorSpaceInit(colorV, pfx)
	}
	if x = c.wcGet(d, "displayHeight"); !x.IsUndefined() {
		in.dispH, in.hasDispH = c.wcUL(x, pfx, "displayHeight", dict), true
	}
	if x = c.wcGet(d, "displayWidth"); !x.IsUndefined() {
		in.dispW, in.hasDispW = c.wcUL(x, pfx, "displayWidth", dict), true
	}
	if x = c.wcGet(d, "duration"); !x.IsUndefined() {
		in.dur, in.hasDur = c.wcULL(x, pfx, "duration", dict), true
	}
	in.flip = c.RT.ToBoolean(c.wcGet(d, "flip"))
	x = c.wcGet(d, "format")
	c.wcRequired(x, pfx, "format", dict)
	fs := w.toStr(x)
	format, ok := webcodecs.ParsePixelFormat(fs)
	if !ok {
		c.TypeError("%sFailed to read the 'format' property from '%s': The provided value '%s' is not a valid enum value of type VideoPixelFormat.", pfx, dict, fs)
	}
	layout := c.wcLayout(c.wcGet(d, "layout"), pfx, dict)
	c.wcReadMetadata(c.wcGet(d, "metadata"), pfx, &in)
	if x = c.wcGet(d, "rotation"); !x.IsUndefined() {
		in.rotation = wcRotation(c.wcDouble(x, pfx, "rotation", dict))
	}
	x = c.wcGet(d, "timestamp")
	c.wcRequired(x, pfx, "timestamp", dict)
	in.ts = c.wcLL(x, pfx, "timestamp", dict)
	transfer := c.wcTransfer(c.wcGet(d, "transfer"), pfx, dict)
	in.vis = c.wcRectInit(c.wcGet(d, "visibleRect"), pfx, "visibleRect", dict)

	c.wcCheckDisplay(&in, pfx)
	data, _, detached := w.wcBuffer(c.Arg(0))
	if detached {
		c.TypeError("%sThe provided data buffer is detached.", pfx)
	}
	f, vis, err := webcodecs.NewFrameFromBuffer(data, webcodecs.BufferInit{Format: format, CodedWidth: codedW, CodedHeight: codedH, Layout: layout, Visible: in.vis})
	if err != nil {
		c.Throw(wcGoErr(err, pfx))
	}
	if hasCS {
		f.Color = cs
	}
	if !w.chargeFrame(f) {
		c.DOMError("QuotaExceededError", pfx+"Insufficient resources to allocate the VideoFrame.")
	}
	wcDetach(transfer)
	h := &videoFrameHost{ref: &wcFrameRef{}, format: format, codedW: f.CodedWidth, codedH: f.CodedHeight, vis: vis, color: f.Color,
		ts: in.ts, dur: in.dur, hasDur: in.hasDur, rotation: in.rotation, flip: in.flip, rtpTS: in.rtpTS, hasRTP: in.hasRTP}
	h.ref.f.Store(f)
	h.dispW, h.dispH = vis.W, vis.H
	if in.rotation == 90 || in.rotation == 270 {
		h.dispW, h.dispH = vis.H, vis.W
	}
	if in.hasDispW {
		h.dispW, h.dispH = in.dispW, in.dispH
	}
	return h
}

// readFrameInit converts a VideoFrameInit (image constructor).
func (c *Call) wcReadFrameInit(v js.Value, pfx string) wcFrameInit {
	const dict = "VideoFrameInit"
	var in wcFrameInit
	d := c.wcDict(v, pfx, dict)
	if d == nil {
		return in
	}
	if x := c.wcGet(d, "alpha"); !x.IsUndefined() {
		in.discardAlpha = c.wcEnum(x, []string{"keep", "discard"}, pfx, "alpha", dict, "AlphaOption") == "discard"
	}
	if x := c.wcGet(d, "displayHeight"); !x.IsUndefined() {
		in.dispH, in.hasDispH = c.wcUL(x, pfx, "displayHeight", dict), true
	}
	if x := c.wcGet(d, "displayWidth"); !x.IsUndefined() {
		in.dispW, in.hasDispW = c.wcUL(x, pfx, "displayWidth", dict), true
	}
	if x := c.wcGet(d, "duration"); !x.IsUndefined() {
		in.dur, in.hasDur = c.wcULL(x, pfx, "duration", dict), true
	}
	in.flip = c.RT.ToBoolean(c.wcGet(d, "flip"))
	c.wcReadMetadata(c.wcGet(d, "metadata"), pfx, &in)
	if x := c.wcGet(d, "rotation"); !x.IsUndefined() {
		in.rotation = wcRotation(c.wcDouble(x, pfx, "rotation", dict))
	}
	if x := c.wcGet(d, "timestamp"); !x.IsUndefined() {
		in.ts, in.hasTS = c.wcLL(x, pfx, "timestamp", dict), true
	}
	in.vis = c.wcRectInit(c.wcGet(d, "visibleRect"), pfx, "visibleRect", dict)
	return in
}

func (w *Window) videoFrameFromImage(c *Call, pfx string) *videoFrameHost {
	o := c.Obj(0)
	if o == nil {
		c.TypeError("%sThe provided value is not of type '(CSSImageValue or HTMLCanvasElement or HTMLImageElement or HTMLVideoElement or ImageBitmap or OffscreenCanvas or SVGImageElement or VideoFrame)'.", pfx)
	}
	// a VideoFrame source shares its resource
	if src, ok := o.Host().(*videoFrameHost); ok && w.classes["VideoFrame"].Is(o) {
		in := c.wcReadFrameInit(c.Arg(1), pfx)
		f := src.frame()
		if f == nil {
			c.DOMError("InvalidStateError", pfx+"The VideoFrame has been closed.")
		}
		c.wcCheckDisplay(&in, pfx)
		vis := src.vis
		if in.vis != nil {
			r, err := webcodecs.ParseRect(src.vis, in.vis, src.codedW, src.codedH, src.format)
			if err != nil {
				c.Throw(wcGoErr(err, pfx))
			}
			vis = r
		}
		// display size: the source's scale applied to the new visible rect
		dw, dh := src.dispW, src.dispH
		if in.vis != nil {
			sw, sh := src.vis.W, src.vis.H
			if src.rotation == 90 || src.rotation == 270 {
				sw, sh = sh, sw
			}
			vw, vh := vis.W, vis.H
			if src.rotation == 90 || src.rotation == 270 {
				vw, vh = vh, vw
			}
			dw = int(math.Round(float64(vw) * float64(src.dispW) / float64(max(1, sw))))
			dh = int(math.Round(float64(vh) * float64(src.dispH) / float64(max(1, sh))))
		}
		if in.hasDispW {
			dw, dh = in.dispW, in.dispH
		}
		// orientation: the init's rotation applies after the source's
		rot := src.rotation
		if src.flip {
			rot = (rot - in.rotation + 360) % 360
		} else {
			rot = (rot + in.rotation) % 360
		}
		if (in.rotation == 90 || in.rotation == 270) && !in.hasDispW {
			dw, dh = dh, dw
		}
		m := wcFrameMeta{vis: vis, dispW: dw, dispH: dh, ts: src.ts, dur: src.dur, hasDur: src.hasDur,
			rotation: rot, flip: src.flip != in.flip, rtpTS: src.rtpTS, hasRTP: src.hasRTP}
		if in.hasTS {
			m.ts = in.ts
		}
		if in.hasDur {
			m.dur, m.hasDur = in.dur, true
		}
		if in.hasRTP {
			m.rtpTS, m.hasRTP = in.rtpTS, true
		}
		nf := f.Ref()
		if in.discardAlpha {
			nf = f.DiscardAlpha()
			f.Unref()
		}
		return w.frameHostFrom(nf, m)
	}
	// other CanvasImageSources: resolved, checked, copied
	var isVideo bool
	var videoTS int64
	if n, ok := o.Host().(*dom.Node); ok && n.Type == dom.ElementNode && n.IsHTMLElement("video") {
		isVideo = true
		if m, ok := n.UserData(fkMediaEl).(*mediaEl); ok && m.w == w {
			videoTS = int64(m.position() * 1e6)
			if m.player != nil {
				if fr := m.player.CurrentFrame(); fr != nil {
					videoTS = int64(fr.PTS / time.Microsecond)
				}
			}
		}
	}
	src := w.imageSource(c, 0)
	in := c.wcReadFrameInit(c.Arg(1), pfx)
	if src.img == nil || src.img.Bounds().Empty() {
		c.DOMError("InvalidStateError", pfx+"The provided image source is not usable (not loaded, broken or empty).")
	}
	if !src.clean {
		c.DOMError("SecurityError", pfx+"VideoFrames can't be created from tainted sources.")
	}
	if !in.hasTS && !isVideo {
		c.TypeError("%stimestamp required to construct VideoFrame from this source.", pfx)
	}
	c.wcCheckDisplay(&in, pfx)
	f := webcodecs.FrameFromImage(src.img, in.discardAlpha || isVideo)
	if f == nil {
		c.DOMError("InvalidStateError", pfx+"The image is too large.")
	}
	if !w.chargeFrame(f) {
		c.DOMError("QuotaExceededError", pfx+"Insufficient resources to allocate the VideoFrame.")
	}
	coded := webcodecs.Rect{W: f.CodedWidth, H: f.CodedHeight}
	vis, err := webcodecs.ParseRect(coded, in.vis, f.CodedWidth, f.CodedHeight, f.Format)
	if err != nil {
		f.Unref()
		c.Throw(wcGoErr(err, pfx))
	}
	m := wcFrameMeta{vis: vis, dispW: vis.W, dispH: vis.H, ts: in.ts, dur: in.dur, hasDur: in.hasDur,
		rotation: in.rotation, flip: in.flip, rtpTS: in.rtpTS, hasRTP: in.hasRTP}
	if !in.hasTS {
		m.ts = videoTS
	}
	if in.rotation == 90 || in.rotation == 270 {
		m.dispW, m.dispH = vis.H, vis.W
	}
	if in.hasDispW {
		m.dispW, m.dispH = in.dispW, in.dispH
	}
	return w.frameHostFrom(f, m)
}

// frameHostFrom builds a host for a resource reference it adopts.
func (w *Window) frameHostFrom(f *webcodecs.Frame, m wcFrameMeta) *videoFrameHost {
	h := &videoFrameHost{ref: &wcFrameRef{}, format: f.Format, codedW: f.CodedWidth, codedH: f.CodedHeight, color: f.Color,
		vis: m.vis, dispW: m.dispW, dispH: m.dispH, ts: m.ts, dur: m.dur, hasDur: m.hasDur, rotation: m.rotation, flip: m.flip,
		rtpTS: m.rtpTS, hasRTP: m.hasRTP}
	h.ref.f.Store(f)
	return h
}

// ---------------------------------------------------------------------------
// Structured cloning and transfer

// wcFrameClone is a serialized VideoFrame: a reference on the resource
// (released when the serialized value is collected) and the metadata.
type wcFrameClone struct {
	f *webcodecs.Frame
	m wcFrameMeta
}

func (v *wcFrameClone) cloneBytes() int { return 64 }
func (v *wcFrameClone) notForStorage()  {}

// wcAudioClone is a serialized AudioData (the resource is immutable).
type wcAudioClone struct {
	a  *webcodecs.Audio
	ts int64
}

func (v *wcAudioClone) cloneBytes() int { return 64 }
func (v *wcAudioClone) notForStorage()  {}

// wcChunkClone is a serialized EncodedVideoChunk or EncodedAudioChunk.
type wcChunkClone struct {
	audio bool
	c     webcodecs.Chunk
}

func (v *wcChunkClone) cloneBytes() int { return len(v.c.Data) }
func (v *wcChunkClone) notForStorage()  {}

func (w *Window) registerWebCodecsClones() {
	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		switch h := o.Host().(type) {
		case *videoFrameHost:
			if !w.isClass(o, "VideoFrame") {
				return nil, false
			}
			f := h.frame()
			if f == nil {
				panic(throwSignal{DOMErr("DataCloneError", "VideoFrame could not be cloned because it is closed.")})
			}
			v := &wcFrameClone{f: f.Ref(), m: h.meta()}
			runtime.AddCleanup(v, (*webcodecs.Frame).Unref, v.f)
			return v, true
		case *audioDataHost:
			if !w.isClass(o, "AudioData") {
				return nil, false
			}
			if h.a == nil {
				panic(throwSignal{DOMErr("DataCloneError", "AudioData could not be cloned because it is closed.")})
			}
			return &wcAudioClone{a: h.a, ts: h.ts}, true
		case *encodedChunkHost:
			if !w.isClass(o, "EncodedVideoChunk") && !w.isClass(o, "EncodedAudioChunk") {
				return nil, false
			}
			return &wcChunkClone{audio: h.audio, c: h.c}, true
		}
		return nil, false
	}, func(v any) js.Value {
		switch x := v.(type) {
		case *wcFrameClone:
			if w.classes["VideoFrame"] == nil {
				return js.Null
			}
			return w.newVideoFrame(x.f.Ref(), x.m)
		case *wcAudioClone:
			if w.classes["AudioData"] == nil {
				return js.Null
			}
			return w.newAudioData(x.a, x.ts)
		case *wcChunkClone:
			return w.newEncodedChunk(x.audio, x.c)
		}
		return js.Undefined
	})
}

// wcTransferable reports whether o is a VideoFrame or AudioData that may
// be transferred (serializeMessage): close runs once the message is
// serialized. A closed one is a DataCloneError.
func (w *Window) wcTransferable(o *js.Object) (close func(), ok bool, err error) {
	switch h := o.Host().(type) {
	case *videoFrameHost:
		if !w.isClass(o, "VideoFrame") {
			return nil, false, nil
		}
		if h.frame() == nil {
			return nil, true, DOMErr("DataCloneError", "VideoFrame could not be transferred because it is closed.")
		}
		return h.close, true, nil
	case *audioDataHost:
		if !w.isClass(o, "AudioData") {
			return nil, false, nil
		}
		if h.a == nil {
			return nil, true, DOMErr("DataCloneError", "AudioData could not be transferred because it is closed.")
		}
		return h.close, true, nil
	}
	return nil, false, nil
}

// wcTransfer is a VideoFrame or AudioData in a postMessage transfer list
// (clone.go serializeMessage): serialized as a clone, then closed.
type wcTransfer struct {
	o     *js.Object
	close func()
	idx   int
}

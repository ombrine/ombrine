package webapi

import (
	"encoding/binary"
	"image"
	"math"

	"browser/dom"
	"browser/js"
	"browser/webgl"
)

// WebGL argument and result conversions (WebIDL types of the WebGL IDL).

// glEnum converts a GLenum / GLuint / GLbitfield argument.
func (c *Call) glEnum(i int) uint32 { return c.ULong(i) }

// glInt converts a GLint / GLsizei argument.
func (c *Call) glInt(i int) int32 { return int32(c.Long(i)) }

// glFloat converts a GLfloat (unrestricted float) argument.
func (c *Call) glFloat(i int) float32 { return float32(c.Num(i)) }

// glInt64 converts a GLintptr / GLsizeiptr / GLint64 (long long)
// argument.
func (c *Call) glInt64(i int) int64 { return toInt64(c.Num(i)) }

// toInt64 is the WebIDL long long conversion (modulo 2^64).
func toInt64(f float64) int64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	f = math.Trunc(f)
	if f >= -9.2e18 && f <= 9.2e18 {
		return int64(f)
	}
	m := math.Mod(f, 18446744073709551616)
	if m < 0 {
		m += 18446744073709551616
	}
	if m >= 9223372036854775808 {
		return int64(uint64(m-9223372036854775808)) + math.MinInt64
	}
	return int64(m)
}

// glUint64 converts a GLuint64 (unsigned long long) argument.
func (c *Call) glUint64(i int) uint64 { return uint64(toInt64(c.Num(i))) }

// glObj converts a WebGL object argument: nullish gives the zero value
// when nullable, a TypeError otherwise; objects of another interface are
// TypeErrors.
func glObj[T any](c *Call, i int, iface string, nullable bool) T {
	var zero T
	v := c.Arg(i)
	if v.IsNullish() {
		if !nullable {
			c.TypeError("parameter %d is not of type '%s'.", i+1, iface)
		}
		return zero
	}
	if o := v.Object(); o != nil {
		if t, ok := o.Host().(T); ok {
			return t
		}
	}
	c.TypeError("parameter %d is not of type '%s'.", i+1, iface)
	return zero
}

// glView converts an ArrayBufferView (or, with buffers set, a
// BufferSource) argument; nil for null when nullable.
func (c *Call) glView(i int, nullable, buffers bool) *webgl.View {
	v := c.Arg(i)
	if v.IsNullish() {
		if !nullable {
			c.TypeError("parameter %d is not of type 'ArrayBufferView'.", i+1)
		}
		return nil
	}
	o := v.Object()
	if view, ok := viewOf(o, buffers); ok {
		return view
	}
	if buffers {
		c.TypeError("parameter %d is not of type 'BufferSource'.", i+1)
	}
	c.TypeError("parameter %d is not of type 'ArrayBufferView'.", i+1)
	return nil
}

// viewOf returns the bytes of a typed array, DataView or (with buffers)
// ArrayBuffer. Detached buffers give empty views.
func viewOf(o *js.Object, buffers bool) (*webgl.View, bool) {
	if o == nil {
		return nil, false
	}
	if b, kind, ok := o.TypedArrayBytes(); ok {
		return &webgl.View{Bytes: b, Type: webgl.ViewType(kind)}, true
	}
	if o.ViewedBuffer() != nil {
		// a DataView, or a view over a detached buffer (empty)
		b, _ := o.BufferSourceBytes()
		return &webgl.View{Bytes: b, Type: webgl.ViewDataView}, true
	}
	if buffers {
		if b, ok := o.ArrayBufferBytes(); ok {
			return &webgl.View{Bytes: b, Type: webgl.ViewArrayBuffer}, true
		}
	}
	return nil, false
}

// glFloats converts a Float32List argument.
func (c *Call) glFloats(i int) []float32 {
	v := c.Arg(i)
	o := v.Object()
	if o != nil {
		if b, kind, ok := o.TypedArrayBytes(); ok && kind == js.TypedFloat32 {
			out := make([]float32, len(b)/4)
			for k := range out {
				out[k] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*k:]))
			}
			return out
		}
	}
	if o == nil {
		c.TypeError("parameter %d is not of type 'Float32List'.", i+1)
	}
	var out []float32
	c.iterate(v, 1<<24, func(x js.Value) { out = append(out, float32(c.W.toNum(x))) })
	return out
}

// glInts converts an Int32List argument.
func (c *Call) glInts(i int) []int32 {
	v := c.Arg(i)
	o := v.Object()
	if o != nil {
		if b, kind, ok := o.TypedArrayBytes(); ok && kind == js.TypedInt32 {
			out := make([]int32, len(b)/4)
			for k := range out {
				out[k] = int32(binary.LittleEndian.Uint32(b[4*k:]))
			}
			return out
		}
	}
	if o == nil {
		c.TypeError("parameter %d is not of type 'Int32List'.", i+1)
	}
	var out []int32
	c.iterate(v, 1<<24, func(x js.Value) { out = append(out, toInt32(c.W.toNum(x))) })
	return out
}

// glUints converts a Uint32List argument.
func (c *Call) glUints(i int) []uint32 {
	v := c.Arg(i)
	o := v.Object()
	if o != nil {
		if b, kind, ok := o.TypedArrayBytes(); ok && kind == js.TypedUint32 {
			out := make([]uint32, len(b)/4)
			for k := range out {
				out[k] = binary.LittleEndian.Uint32(b[4*k:])
			}
			return out
		}
	}
	if o == nil {
		c.TypeError("parameter %d is not of type 'Uint32List'.", i+1)
	}
	var out []uint32
	c.iterate(v, 1<<24, func(x js.Value) { out = append(out, toUint32(c.W.toNum(x))) })
	return out
}

// glEnums converts a sequence<GLenum> argument.
func (c *Call) glEnums(i int) []uint32 {
	var out []uint32
	c.iterate(c.Arg(i), 1<<16, func(x js.Value) { out = append(out, toUint32(c.W.toNum(x))) })
	return out
}

// glStrings converts a sequence<DOMString> argument.
func (c *Call) glStrings(i int) []string {
	var out []string
	c.iterate(c.Arg(i), 1<<16, func(x js.Value) { out = append(out, c.W.toStr(x)) })
	return out
}

// glFloatsSub is glFloats(i) followed by glSub(sub, ...), but converts
// only the selected range of a Float32Array: WebAssembly toolkits pass a
// view of their whole heap with a small srcOffset/srcLength window, and
// converting the full view on every uniform call dominated their frames.
// sub < 0 means no window (WebGL 1). ok false means INVALID_VALUE.
func (c *Call) glFloatsSub(i, sub int) (out []float32, ok bool) {
	if o := c.Arg(i).Object(); o != nil {
		if b, kind, isTA := o.TypedArrayBytes(); isTA && kind == js.TypedFloat32 {
			lo, hi := 0, len(b)/4
			if sub >= 0 {
				if lo, hi, ok = c.glSub(sub, hi); !ok {
					return nil, false
				}
			}
			out = make([]float32, hi-lo)
			for k := range out {
				out[k] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*(lo+k):]))
			}
			return out, true
		}
	}
	v := c.glFloats(i)
	if sub < 0 {
		return v, true
	}
	lo, hi, ok := c.glSub(sub, len(v))
	if !ok {
		return nil, false
	}
	return v[lo:hi], true
}

// glWords32Sub is the typed-array fast path of glIntsSub and glUintsSub:
// only the window is converted. fast false means "not that typed array".
func (c *Call) glWords32Sub(i, sub int, want js.TypedArrayKind) (out []uint32, ok bool, fast bool) {
	o := c.Arg(i).Object()
	if o == nil {
		return nil, false, false
	}
	b, kind, isTA := o.TypedArrayBytes()
	if !isTA || kind != want {
		return nil, false, false
	}
	lo, hi := 0, len(b)/4
	if sub >= 0 {
		if lo, hi, ok = c.glSub(sub, hi); !ok {
			return nil, false, true
		}
	}
	out = make([]uint32, hi-lo)
	for k := range out {
		out[k] = binary.LittleEndian.Uint32(b[4*(lo+k):])
	}
	return out, true, true
}

// glIntsSub is glFloatsSub for Int32List arguments.
func (c *Call) glIntsSub(i, sub int) ([]int32, bool) {
	if w, ok, fast := c.glWords32Sub(i, sub, js.TypedInt32); fast {
		if !ok {
			return nil, false
		}
		out := make([]int32, len(w))
		for k, x := range w {
			out[k] = int32(x)
		}
		return out, true
	}
	v := c.glInts(i)
	if sub < 0 {
		return v, true
	}
	lo, hi, ok := c.glSub(sub, len(v))
	if !ok {
		return nil, false
	}
	return v[lo:hi], true
}

// glUintsSub is glFloatsSub for Uint32List arguments.
func (c *Call) glUintsSub(i, sub int) ([]uint32, bool) {
	if w, ok, fast := c.glWords32Sub(i, sub, js.TypedUint32); fast {
		return w, ok
	}
	v := c.glUints(i)
	if sub < 0 {
		return v, true
	}
	lo, hi, ok := c.glSub(sub, len(v))
	if !ok {
		return nil, false
	}
	return v[lo:hi], true
}

// glSub applies the WebGL 2 (srcOffset, srcLength) arguments at i, i+1
// to a list of n elements; ok false means INVALID_VALUE.
func (c *Call) glSub(i, n int) (lo, hi int, ok bool) {
	off := uint64(c.ULong(i))
	ln := uint64(c.ULong(i + 1))
	if off > uint64(n) {
		return 0, 0, false
	}
	if ln == 0 {
		return int(off), n, true
	}
	if off+ln > uint64(n) {
		return 0, 0, false
	}
	return int(off), int(off + ln), true
}

// ---------------------------------------------------------------------------
// Results

func le32(vals []uint32) []byte {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint32(b[4*i:], v)
	}
	return b
}

// typedArray creates a typed array of 32-bit values.
func (w *Window) typedArray32(kind js.TypedArrayKind, vals []uint32) js.Value {
	return w.rt.NewTypedArray(kind, le32(vals)).Value()
}

// wrapGL returns the JS object of a WebGL object (created once).
func (h *glHost) wrapGL(o webgl.Object, iface string) js.Value {
	if jo, ok := o.Wrapper().(*js.Object); ok && jo != nil {
		return jo.Value()
	}
	cl := h.w.classes[iface]
	if cl == nil {
		return js.Null
	}
	jo := h.w.rt.NewHostObject(cl.JS, o)
	o.SetWrapper(jo)
	return jo.Value()
}

func (h *glHost) vaoIface() string {
	if h.v2 {
		return "WebGLVertexArrayObject"
	}
	return "WebGLVertexArrayObjectOES"
}

// glValue converts a webgl result. seq selects JS arrays (sequence<T>)
// instead of typed arrays for numeric slices.
func (h *glHost) glValue(v any, seq bool) js.Value {
	w := h.w
	switch x := v.(type) {
	case nil:
		return js.Null
	case bool:
		return Bool(x)
	case int:
		return Int(x)
	case int32:
		return Num(float64(x))
	case uint32:
		return Num(float64(x))
	case int64:
		return Num(float64(x))
	case uint64:
		return Num(float64(x))
	case float32:
		return Num(float64(x))
	case float64:
		return Num(x)
	case string:
		return Str(x)
	case []float32:
		if seq {
			vals := make([]js.Value, len(x))
			for i, f := range x {
				vals[i] = Num(float64(f))
			}
			return w.NewArray(vals...)
		}
		u := make([]uint32, len(x))
		for i, f := range x {
			u[i] = math.Float32bits(f)
		}
		return w.typedArray32(js.TypedFloat32, u)
	case []int32:
		if seq {
			vals := make([]js.Value, len(x))
			for i, f := range x {
				vals[i] = Num(float64(f))
			}
			return w.NewArray(vals...)
		}
		u := make([]uint32, len(x))
		for i, f := range x {
			u[i] = uint32(f)
		}
		return w.typedArray32(js.TypedInt32, u)
	case []uint32:
		if seq {
			vals := make([]js.Value, len(x))
			for i, f := range x {
				vals[i] = Num(float64(f))
			}
			return w.NewArray(vals...)
		}
		return w.typedArray32(js.TypedUint32, x)
	case []bool:
		vals := make([]js.Value, len(x))
		for i, b := range x {
			vals[i] = Bool(b)
		}
		return w.NewArray(vals...)
	case []string:
		return w.StrArray(x)
	case *webgl.Buffer:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLBuffer")
	case *webgl.Texture:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLTexture")
	case *webgl.Framebuffer:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLFramebuffer")
	case *webgl.Renderbuffer:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLRenderbuffer")
	case *webgl.Program:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLProgram")
	case *webgl.Shader:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLShader")
	case *webgl.Sampler:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLSampler")
	case *webgl.Query:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLQuery")
	case *webgl.Sync:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLSync")
	case *webgl.TransformFeedback:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, "WebGLTransformFeedback")
	case *webgl.VertexArray:
		if x == nil {
			return js.Null
		}
		return h.wrapGL(x, h.vaoIface())
	case *webgl.UniformLocation:
		if x == nil {
			return js.Null
		}
		return w.rt.NewHostObject(w.classes["WebGLUniformLocation"].JS, x).Value()
	case *webgl.ActiveInfo:
		if x == nil {
			return js.Null
		}
		return w.rt.NewHostObject(w.classes["WebGLActiveInfo"].JS, x).Value()
	case *webgl.ShaderPrecisionFormat:
		if x == nil {
			return js.Null
		}
		return w.rt.NewHostObject(w.classes["WebGLShaderPrecisionFormat"].JS, x).Value()
	}
	return js.Null
}

// glSourceSRGB resolves a TexImageSource argument (ImageBitmap,
// ImageData, img, canvas, video, OffscreenCanvas, VideoFrame), before
// the unpackColorSpace conversion (glSource, webgl_unpackcs.go).
// Cross-origin data is a SecurityError.
func (w *Window) glSourceSRGB(c *Call, i int) *webgl.Source {
	o := c.Obj(i)
	if o != nil {
		if h, ok := o.Host().(*imageDataHost); ok && w.classes["ImageData"].Is(o) {
			id := w.imageDataGo(c, h)
			return &webgl.Source{Img: imageDataImage(id)}
		}
		// ImageBitmap: uploaded as stored, UNPACK_FLIP_Y and
		// UNPACK_PREMULTIPLY_ALPHA are ignored (its options already applied)
		if h, ok := o.Host().(*imageBitmapHost); ok && w.classes["ImageBitmap"].Is(o) {
			if h.closed {
				c.DOMError("InvalidStateError", "The image source is detached.")
			}
			if !h.clean {
				c.DOMError("SecurityError", "The image element contains cross-origin data, and may not be loaded.")
			}
			// the bytes as they are (straight or premultiplied): no alpha
			// conversion on upload
			return &webgl.Source{Img: &image.NRGBA{Pix: h.img.Pix, Stride: h.img.Stride, Rect: h.img.Rect}, Raw: true}
		}
	}
	// <img>: the decoder's own pixels (straight alpha, full precision)
	// when the host provides them
	if o != nil {
		if n, ok := o.Host().(*dom.Node); ok && n.Type == dom.ElementNode && n.IsHTMLElement("img") {
			if gh, ok := w.host.(WebGLImageHost); ok {
				if img := gh.ImageForWebGL(n); img != nil {
					if !w.imageClean(n) {
						c.DOMError("SecurityError", "The image element contains cross-origin data, and may not be loaded.")
					}
					return &webgl.Source{Img: img}
				}
			}
		}
	}
	// a premultipliedAlpha:false WebGL canvas: its straight pixels
	if o != nil {
		var s *surface
		switch h := o.Host().(type) {
		case *dom.Node:
			if h.Type == dom.ElementNode && h.IsHTMLElement("canvas") {
				s = w.surfaceOf(h, false)
			}
		case *offscreenHost:
			if w.classes["OffscreenCanvas"].Is(o) {
				s = h.s
			}
		}
		if s != nil && s.gl != nil {
			s.syncSize()
			if img := w.glStraight(s); img != nil {
				return &webgl.Source{Img: img}
			}
		}
	}
	src := w.imageSourceGL(c, i)
	if src.img != nil && !src.clean {
		c.DOMError("SecurityError", "The image element contains cross-origin data, and may not be loaded.")
	}
	if src.img == nil {
		return &webgl.Source{Img: image.NewRGBA(image.Rectangle{})}
	}
	return &webgl.Source{Img: src.img}
}

// WebGLImageHost is implemented by hosts that can give WebGL the decoded
// image of an <img> in the decoder's own color model (not premultiplied,
// full precision; an SVG without intrinsic size is 0x0). nil: use
// ImageFor.
type WebGLImageHost interface {
	ImageForWebGL(n *dom.Node) image.Image
}

// imageSourceGL is imageSource with the WebGL TypeError message.
func (w *Window) imageSourceGL(c *Call, i int) imgSrc {
	o := c.Obj(i)
	if o == nil {
		c.TypeError("parameter %d is not of type '(ImageBitmap or ImageData or HTMLImageElement or HTMLCanvasElement or HTMLVideoElement or OffscreenCanvas or VideoFrame)'.", i+1)
	}
	return w.imageSource(c, i)
}

// v2Sub is the argument index of the WebGL 2 srcOffset for the
// overloaded uniform calls, or -1 for a WebGL 1 context (no window).
func v2Sub(h *glHost, i int) int {
	if h.v2 {
		return i
	}
	return -1
}

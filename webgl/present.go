package webgl

import (
	"image"

	"browser/webgl/raster"
	"browser/webgl/tex"
)

// The default framebuffer (drawing buffer) and presentation.

type dbState struct {
	w, h      int
	color     *tex.Image // RGBA8, or RGB8 when alpha is false
	depth     *tex.Image // depth and/or stencil (nil when neither requested)
	charged   int64
	dirty     bool // drawn to since the last presentation
	cleared   bool // contents are the cleared state (nothing drawn since)
	presented *image.RGBA
	// clearPending: the frame was presented with preserveDrawingBuffer
	// false; the buffer is cleared before the next operation using it.
	clearPending bool
}

// OnDirty, if set, is called when the drawing buffer first changes after
// a presentation (the bindings ask the engine for a frame).
func (c *Context) SetOnDirty(f func()) { c.onDirty = f }

// initDrawingBuffer allocates the drawing buffer for a w x h canvas
// (clamped to MAX_VIEWPORT_DIMS, shrunk to fit the budget).
func (c *Context) initDrawingBuffer(w, h int) {
	c.freeDrawingBuffer()
	w, h = max(1, min(w, maxViewportDim)), max(1, min(h, maxViewportDim))
	cf := tex.Lookup(RGBA8)
	if !c.attrs.Alpha {
		cf = tex.Lookup(RGB8)
	}
	var df *tex.Format
	switch {
	case c.attrs.Depth && c.attrs.Stencil, c.attrs.Stencil:
		df = tex.Lookup(DEPTH24_STENCIL8)
	case c.attrs.Depth:
		df = tex.Lookup(DEPTH_COMPONENT24)
	}
	for {
		n := int64(w) * int64(h) * int64(cf.Bytes)
		if df != nil {
			n += int64(w) * int64(h) * int64(df.Bytes)
		}
		n += int64(w) * int64(h) * 4 // presented frame
		n += c.gpuDBBytes(w, h)
		if c.charge(n) {
			c.db.charged = n
			break
		}
		if w <= 1 && h <= 1 {
			c.db.charged = 0
			break
		}
		w, h = max(1, w/2), max(1, h/2)
	}
	c.db.w, c.db.h = w, h
	c.db.color, _ = tex.NewImage(cf, cf.Internal, w, h, 1)
	if df != nil {
		c.db.depth, _ = tex.NewImage(df, df.Internal, w, h, 1)
		fillDepth(c.db.depth, 1)
	}
	c.db.dirty = false
	c.db.cleared = true
	c.db.clearPending = false
	c.db.presented = nil
	if c.gpu != nil {
		c.gpu.resize(w, h)
	}
}

func (c *Context) freeDrawingBuffer() {
	c.uncharge(c.db.charged)
	c.db = dbState{}
}

// fillDepth sets every depth texel to z and stencil to 0.
func fillDepth(img *tex.Image, z float32) {
	if img == nil || len(img.Data) == 0 {
		return
	}
	n := img.Fmt.Bytes
	clear(img.Data[:n])
	if img.Fmt.HasDepth() {
		img.Fmt.StoreDepth(img.Data[:n], z)
	}
	for o := n; o < len(img.Data); o *= 2 {
		copy(img.Data[o:], img.Data[:o])
	}
}

// DrawingBufferSize returns drawingBufferWidth/Height (0, 0 when lost).
func (c *Context) DrawingBufferSize() (int, int) {
	if c.lost {
		return 0, 0
	}
	return c.db.w, c.db.h
}

// Resize reallocates the drawing buffer for a new canvas size (contents
// are cleared; GL state such as the viewport is kept).
func (c *Context) Resize(w, h int) {
	c.opts.Width, c.opts.Height = w, h
	if c.lost {
		return
	}
	if c.db.color != nil && w == c.db.w && h == c.db.h {
		return // same size: the drawing buffer is kept (CTS render-after-resize)
	}
	c.initDrawingBuffer(w, h)
}

// defaultFB returns the drawing buffer as a raster framebuffer.
func (c *Context) defaultFB() *raster.Framebuffer {
	fb := &raster.Framebuffer{}
	fb.Color[0].Img = c.db.color
	fb.DrawBuffers = [raster.MaxDrawBuffers]int{-1, -1, -1, -1}
	if c.st.defDrawBuf == BACK {
		fb.DrawBuffers[0] = 0
	}
	if d := c.db.depth; d != nil {
		if d.Fmt.HasDepth() && c.attrs.Depth {
			fb.Depth.Img = d
		}
		if d.Fmt.HasStencil() && c.attrs.Stencil {
			fb.Stencil.Img = d
		}
	}
	return fb
}

// useDefaultFB is called before an operation reads or writes the drawing
// buffer: it performs the clear owed after a presentation.
func (c *Context) useDefaultFB() {
	if !c.db.clearPending {
		return
	}
	c.db.clearPending = false
	if c.gpu != nil {
		c.gpu.useDefaultFB()
		return
	}
	if c.db.color != nil {
		clear(c.db.color.Data)
	}
	fillDepth(c.db.depth, 1)
	c.db.cleared = true
}

// markDrawn records a write to the drawing buffer.
func (c *Context) markDrawn() {
	c.db.cleared = false
	if !c.db.dirty {
		c.db.dirty = true
		if c.onDirty != nil {
			c.onDirty()
		}
	}
}

// Dirty reports whether the drawing buffer changed since the last
// presentation.
func (c *Context) Dirty() bool { return !c.lost && c.db.dirty }

// Present returns the frame to composite (premultiplied RGBA, top row
// first) and, when the drawing buffer changed, makes it the presented
// frame; without preserveDrawingBuffer the drawing buffer is then cleared
// before its next use. The image belongs to the context: callers must
// not modify it, and it stays valid until the next Present.
func (c *Context) Present() *image.RGBA {
	if c.lost {
		return nil
	}
	if c.gpu != nil {
		return c.gpu.present()
	}
	if c.db.dirty || c.db.presented == nil {
		c.db.presented = c.convertDrawingBuffer(c.db.presented)
		if c.db.dirty && !c.attrs.PreserveDrawingBuffer {
			c.db.clearPending = true
		}
		c.db.dirty = false
	}
	return c.db.presented
}

// Transfer ends the frame for transferToImageBitmap: unlike a
// presentation the drawing buffer is cleared even with
// preserveDrawingBuffer (color, depth and stencil).
func (c *Context) Transfer() {
	if c.lost {
		return
	}
	if c.gpu != nil {
		c.gpu.transfer()
		return
	}
	c.Present()
	c.db.clearPending = true
}

// snapshot implements Snapshot.
func (c *Context) snapshot() *image.RGBA {
	if c.lost {
		return nil
	}
	if c.gpu != nil {
		return c.gpu.snapshot()
	}
	// after a presentation without preserveDrawingBuffer the drawing
	// buffer reads as cleared (as in other browsers, and the CTS)
	if c.db.dirty || c.db.presented == nil || c.db.clearPending {
		return c.convertDrawingBuffer(nil)
	}
	return c.db.presented
}

// SnapshotStraight returns the drawing buffer with straight alpha (top
// row first) for a context created with premultipliedAlpha false and
// alpha true; nil otherwise or when lost. drawImage, texImage and PNG
// export of such a canvas must not lose the color of translucent pixels.
func (c *Context) SnapshotStraight() *image.NRGBA {
	if c.lost || c.attrs.PremultipliedAlpha || !c.attrs.Alpha {
		return nil
	}
	if c.gpu != nil {
		return c.gpu.snapshotStraight()
	}
	w, h := c.db.w, c.db.h
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	src := c.db.color
	if src == nil || c.db.clearPending {
		return dst
	}
	ps := &tex.PixelStore{Alignment: 1}
	if err := src.Read(0, 0, 0, w, h, RGBA, UNSIGNED_BYTE, dst.Pix, ps); err != nil {
		clear(dst.Pix)
	}
	flipRows(dst.Pix, dst.Stride, h)
	return dst
}

func flipRows(p []byte, stride, h int) {
	tmp := make([]byte, stride)
	for y := 0; y < h/2; y++ {
		a := p[y*stride : (y+1)*stride]
		b := p[(h-1-y)*stride : (h-y)*stride]
		copy(tmp, a)
		copy(a, b)
		copy(b, tmp)
	}
}

// convertDrawingBuffer converts the drawing buffer to a premultiplied,
// top-down RGBA image (reusing dst when it has the right size).
func (c *Context) convertDrawingBuffer(dst *image.RGBA) *image.RGBA {
	w, h := c.db.w, c.db.h
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	src := c.db.color
	if src == nil || c.db.clearPending {
		clear(dst.Pix)
		if !c.attrs.Alpha {
			for i := 3; i < len(dst.Pix); i += 4 {
				dst.Pix[i] = 255
			}
		}
		return dst
	}
	// Read RGBA8 rows bottom-up, then flip to top-down.
	ps := &tex.PixelStore{Alignment: 1}
	if err := src.Read(0, 0, 0, w, h, RGBA, UNSIGNED_BYTE, dst.Pix, ps); err != nil {
		clear(dst.Pix)
	}
	flipRows(dst.Pix, dst.Stride, h)
	p := dst.Pix
	switch {
	case !c.attrs.Alpha:
		for i := 3; i < len(p); i += 4 {
			p[i] = 255
		}
	case c.attrs.PremultipliedAlpha:
		// keep the result a valid premultiplied color
		for i := 0; i+3 < len(p); i += 4 {
			a := p[i+3]
			p[i] = min(p[i], a)
			p[i+1] = min(p[i+1], a)
			p[i+2] = min(p[i+2], a)
		}
	default:
		for i := 0; i+3 < len(p); i += 4 {
			a := uint32(p[i+3])
			p[i] = uint8((uint32(p[i])*a + 127) / 255)
			p[i+1] = uint8((uint32(p[i+1])*a + 127) / 255)
			p[i+2] = uint8((uint32(p[i+2])*a + 127) / 255)
		}
	}
	return dst
}

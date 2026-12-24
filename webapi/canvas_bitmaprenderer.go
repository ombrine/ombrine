package webapi

// ImageBitmapRenderingContext (getContext('bitmaprenderer') on
// HTMLCanvasElement and OffscreenCanvas): the canvas shows an ImageBitmap
// handed over with transferFromImageBitmap, without a copy (the bitmap is
// detached).

import (
	"image"

	"browser/canvas"
	"browser/js"
)

// bitmapRenderer is the host of an ImageBitmapRenderingContext.
type bitmapRenderer struct {
	s     *surface
	obj   *js.Object
	img   *image.RGBA // output bitmap (premultiplied); nil: transparent black
	clean bool
	alpha bool
}

func (w *Window) installBitmapRenderer() {
	cl := w.DefineClass("ImageBitmapRenderingContext", "", nil, 0)
	bh := func(c *Call) *bitmapRenderer { return HostAs[*bitmapRenderer](c) }
	cl.Getter("canvas", func(c *Call) js.Value {
		s := bh(c).s
		if s.node != nil {
			return w.Wrap(s.node)
		}
		if s.offObj != nil {
			return s.offObj.Value()
		}
		return js.Null
	})
	cl.Method("transferFromImageBitmap", 1, func(c *Call) js.Value {
		c.Need(1)
		h := bh(c)
		v := c.Arg(0)
		if v.IsNullish() {
			h.img, h.clean = nil, true
			h.s.markDirty()
			return js.Undefined
		}
		o := v.Object()
		var ib *imageBitmapHost
		if o != nil && w.isClass(o, "ImageBitmap") {
			ib, _ = o.Host().(*imageBitmapHost)
		}
		if ib == nil {
			c.TypeError("Failed to execute 'transferFromImageBitmap' on 'ImageBitmapRenderingContext': parameter 1 is not of type 'ImageBitmap'.")
		}
		if ib.closed {
			c.DOMError("InvalidStateError", "Failed to execute 'transferFromImageBitmap' on 'ImageBitmapRenderingContext': The input ImageBitmap has been detached")
		}
		img := ib.img
		if ib.straight {
			premultiplyRGBA(img)
		}
		// (alpha: false does not change the pixels read back, as in
		// Chromium: WPT context-creation-with-alpha)
		h.img, h.clean = img, ib.clean
		ib.closed = true
		ib.img = image.NewRGBA(image.Rectangle{})
		if s := h.s; s.node == nil {
			// an OffscreenCanvas takes the bitmap's size (a placeholder
			// follows at the next commit)
			s.width, s.height = img.Rect.Dx(), img.Rect.Dy()
		}
		h.s.markDirty()
		return js.Undefined
	})
}

// premultiplyRGBA converts straight-alpha pixels to premultiplied in place.
func premultiplyRGBA(img *image.RGBA) {
	p := img.Pix
	for i := 0; i+3 < len(p); i += 4 {
		a := uint32(p[i+3])
		if a == 255 {
			continue
		}
		p[i] = uint8((uint32(p[i])*a + 127) / 255)
		p[i+1] = uint8((uint32(p[i+1])*a + 127) / 255)
		p[i+2] = uint8((uint32(p[i+2])*a + 127) / 255)
	}
}

// bitmapRendererAlpha reads ImageBitmapRenderingContextSettings.alpha.
func (c *Call) bitmapRendererAlpha(i int) bool {
	o := c.Arg(i).Object()
	if o == nil { // getContext: options that are not an object are ignored
		return true
	}
	if x := c.Get(o, "alpha"); !x.IsUndefined() {
		return c.RT.ToBoolean(x)
	}
	return true
}

// getBitmapRenderer implements getContext('bitmaprenderer').
func (w *Window) getBitmapRenderer(c *Call, s *surface) js.Value {
	if s.ctx != nil || s.gl != nil {
		return js.Null
	}
	if s.bmr == nil {
		h := &bitmapRenderer{s: s, clean: true, alpha: c.bitmapRendererAlpha(1)}
		h.obj = w.rt.NewHostObject(w.classes["ImageBitmapRenderingContext"].JS, h)
		s.bmr = h
	}
	return s.bmr.obj.Value()
}

// bmrSize is the size of a bitmap renderer's output: its bitmap's, else
// the canvas'.
func (s *surface) bmrSize() (int, int) {
	if s.bmr.img != nil {
		return s.bmr.img.Rect.Dx(), s.bmr.img.Rect.Dy()
	}
	return s.width, s.height
}

// bmrReadContext returns a 2D context holding a bitmap renderer's output
// (toDataURL, toBlob, convertToBlob), tainted like it.
func (w *Window) bmrReadContext(s *surface) *canvas.Context2D {
	bw, bh := s.bmrSize()
	if !w.reservePixels(bitmapPixels(bw, bh), nil) {
		bw, bh = 0, 0
	}
	ctx := canvas.NewContext2D(bw, bh, w.host.Fonts(), canvas.DefaultOptions())
	if b := ctx.Bitmap(); b != nil && s.bmr.img != nil && len(b.Pix) == len(s.bmr.img.Pix) {
		copyRGBA(b, s.bmr.img)
	}
	if !s.bmr.clean {
		ctx.Taint()
	}
	return ctx
}

// bmrImage is a bitmap renderer canvas as an image source.
func (w *Window) bmrImage(c *Call, s *surface) imgSrc {
	if s.bmr.img != nil {
		return imgSrc{img: s.bmr.img, clean: s.bmr.clean}
	}
	if bitmapPixels(s.width, s.height) == 0 || !w.reservePixels(int64(s.width)*int64(s.height), nil) {
		c.DOMError("InvalidStateError", "The canvas has no bitmap.")
	}
	return imgSrc{img: image.NewRGBA(image.Rect(0, 0, s.width, s.height)), clean: true}
}

// bmrTransfer implements OffscreenCanvas.transferToImageBitmap for a
// bitmap renderer: the output bitmap moves into the ImageBitmap and the
// canvas shows transparent black.
func (w *Window) bmrTransfer(c *Call, s *surface) js.Value {
	img, clean := s.bmr.img, s.bmr.clean
	if img == nil {
		bw, bh := s.width, s.height
		if bitmapPixels(bw, bh) == 0 || !w.reservePixels(int64(bw)*int64(bh), nil) {
			bw, bh = 0, 0
		}
		img = image.NewRGBA(image.Rect(0, 0, bw, bh))
	}
	s.bmr.img, s.bmr.clean = nil, true
	return w.newImageBitmap(img, clean)
}

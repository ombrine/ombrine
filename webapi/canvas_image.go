package webapi

// Canvas bindings, part 3: ImageData, ImageBitmap, createImageBitmap,
// CanvasImageSource resolution and origin tainting, structured cloning.

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"

	"browser/canvas"
	"browser/dom"
	"browser/imagecodec"
	"browser/internal/origin"
	"browser/js"
)

// imageDataHost is the host of an ImageData. The JS Uint8ClampedArray is
// the source of truth for the pixels: it is read when the ImageData is
// consumed (putImageData, createImageBitmap, cloning), so script writes to
// imageData.data are seen.
type imageDataHost struct {
	w, h int
	data js.Value // Uint8ClampedArray
	cs   string
}

type imageBitmapHost struct {
	img    *image.RGBA // premultiplied, origin (0, 0); straight alpha when straight
	clean  bool
	closed bool
	// straight: created with premultiplyAlpha "none", img.Pix holds
	// non-premultiplied RGBA (exact source values, as WebGL uploads need)
	straight bool
}

// image returns the bitmap as an image.Image with the right alpha model.
func (h *imageBitmapHost) image() image.Image {
	if h.straight {
		return &image.NRGBA{Pix: h.img.Pix, Stride: h.img.Stride, Rect: h.img.Rect}
	}
	return h.img
}

// imgSrc is a resolved CanvasImageSource; img is nil when the source is
// not ready (an image still loading, a video): nothing is drawn.
type imgSrc struct {
	img   image.Image
	clean bool
}

// maxBitmapSide bounds the sides of ImageBitmaps and decoded images.
const maxBitmapSide = 65535

// ---------------------------------------------------------------------------
// ImageData

// imageDataSettings converts an ImageDataSettings argument and returns its
// colorSpace (def when absent).
func (c *Call) imageDataSettings(i int, def string) string {
	if def == "" {
		def = "srgb"
	}
	v := c.Arg(i)
	if v.IsNullish() {
		return def
	}
	o := v.Object()
	if o == nil {
		c.TypeError("parameter %d is not of type 'ImageDataSettings'.", i+1)
	}
	x := c.Get(o, "colorSpace")
	if x.IsUndefined() {
		return def
	}
	cs := c.W.toStr(x)
	if cs != "srgb" && cs != "display-p3" {
		c.TypeError("The provided value '%s' is not a valid enum value of type PredefinedColorSpace.", cs)
	}
	return cs
}

func (w *Window) imageDataObject(h *imageDataHost) js.Value {
	return w.rt.NewHostObject(w.classes["ImageData"].JS, h).Value()
}

// newImageDataCharged wraps a Go ImageData whose pixels were already
// charged to ch; its Data becomes the backing store of the new
// Uint8ClampedArray (no copy) and ch is released when Data is collected.
func (w *Window) newImageDataCharged(id *canvas.ImageData, ch *canvasCharge) js.Value {
	ch.attach(id.Data)
	arr := w.rt.NewUint8ClampedArray(id.Data).Value()
	cs := id.ColorSpace
	if cs == "" {
		cs = "srgb"
	}
	return w.imageDataObject(&imageDataHost{w: id.Width, h: id.Height, data: arr, cs: cs})
}

// clampedArray reports whether v is a Uint8ClampedArray and returns its
// length (0 when detached).
func (w *Window) clampedArray(v js.Value) (js.Value, int, bool) {
	o := v.Object()
	if o == nil {
		return v, 0, false
	}
	if b, kind, ok := o.TypedArrayBytes(); ok {
		return v, len(b), kind == js.TypedUint8Clamped
	}
	// detached or out of bounds: still a Uint8ClampedArray
	tag, err := w.callHelper("tag", v)
	if err != nil || tag.StringValue() != "[object Uint8ClampedArray]" || !w.IsBufferSource(v) {
		return v, 0, false
	}
	return v, 0, true
}

// imageDataBytes returns the live bytes of an ImageData's data (nil when
// detached or resized). They alias the Uint8ClampedArray: use them
// before script runs again.
func (w *Window) imageDataBytes(h *imageDataHost) []byte {
	o := h.data.Object()
	if o == nil {
		return nil
	}
	b, _, ok := o.TypedArrayBytes()
	if !ok || len(b) != 4*h.w*h.h {
		return nil
	}
	return b
}

// imageDataGo returns the current pixels of an ImageData. Its Data
// aliases the JS array (no copy): consume it before script runs again.
func (w *Window) imageDataGo(c *Call, h *imageDataHost) *canvas.ImageData {
	b := w.imageDataBytes(h)
	if b == nil {
		c.DOMError("InvalidStateError", "The ImageData's data has been detached.")
	}
	return &canvas.ImageData{Width: h.w, Height: h.h, Data: b, ColorSpace: h.cs}
}

// imageDataImage converts ImageData bytes (straight alpha) to an image.
func imageDataImage(id *canvas.ImageData) image.Image {
	return &image.NRGBA{Pix: id.Data, Stride: 4 * id.Width, Rect: image.Rect(0, 0, id.Width, id.Height)}
}

func (w *Window) installImageData() {
	cl := w.DefineClass("ImageData", "", func(c *Call) js.Value {
		c.Need(2)
		o := c.This.Object()
		// Overload resolution: a Uint8ClampedArray selects the data form;
		// any other value is converted as the unsigned long sw.
		if data, n, ok := w.clampedArray(c.Arg(0)); ok {
			sw := int64(c.ULong(1))
			hasSh := c.Has(2)
			sh := int64(c.ULongOr(2, 0))
			cs := c.imageDataSettings(3, "srgb")
			length := int64(n)
			if length == 0 || length%4 != 0 {
				c.DOMError("InvalidStateError", "The input data has zero elements or its length is not a multiple of 4.")
			}
			if sw == 0 {
				c.DOMError("IndexSizeError", "The source width is zero or not a number.")
			}
			px := length / 4
			if px%sw != 0 {
				c.DOMError("IndexSizeError", "The input data length is not a multiple of (4 * width).")
			}
			h := px / sw
			if hasSh && sh != h {
				c.DOMError("IndexSizeError", "The input data length is not equal to (4 * width * height).")
			}
			o.SetHost(&imageDataHost{w: int(sw), h: int(h), data: data, cs: cs})
			return js.Undefined
		}
		sw, sh := int64(c.ULong(0)), int64(c.ULong(1))
		cs := c.imageDataSettings(2, "srgb")
		if sw == 0 || sh == 0 {
			c.DOMError("IndexSizeError", fmt.Sprintf("The source %s is zero or not a number.", map[bool]string{true: "width", false: "height"}[sw == 0]))
		}
		if sw > canvas.MaxPixels || sh > canvas.MaxPixels || sw*sh > canvas.MaxPixels {
			c.RangeError("Out of memory at ImageData creation.")
		}
		ch, ok := w.chargeImageDataPixels(sw * sh)
		if !ok {
			c.RangeError("Out of memory at ImageData creation.")
		}
		buf := make([]byte, sw*sh*4)
		ch.attach(buf)
		arr := w.rt.NewUint8ClampedArray(buf).Value()
		o.SetHost(&imageDataHost{w: int(sw), h: int(sh), data: arr, cs: cs})
		return js.Undefined
	}, 2)
	idh := func(c *Call) *imageDataHost { return HostAs[*imageDataHost](c) }
	cl.Getter("width", func(c *Call) js.Value { return Int(idh(c).w) })
	cl.Getter("height", func(c *Call) js.Value { return Int(idh(c).h) })
	cl.Getter("data", func(c *Call) js.Value { return idh(c).data })
	cl.Getter("colorSpace", func(c *Call) js.Value { return Str(idh(c).cs) })

	bm := w.DefineClass("ImageBitmap", "", nil, 0)
	bh := func(c *Call) *imageBitmapHost { return HostAs[*imageBitmapHost](c) }
	bm.Getter("width", func(c *Call) js.Value {
		h := bh(c)
		if h.closed {
			return Int(0)
		}
		return Int(h.img.Rect.Dx())
	})
	bm.Getter("height", func(c *Call) js.Value {
		h := bh(c)
		if h.closed {
			return Int(0)
		}
		return Int(h.img.Rect.Dy())
	})
	bm.Method("close", 0, func(c *Call) js.Value {
		h := bh(c)
		h.closed = true
		h.img = image.NewRGBA(image.Rectangle{})
		return js.Undefined
	})

	w.global.DefineDataProperty("createImageBitmap", w.Func("createImageBitmap", 1, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value { return w.createImageBitmap(c) })
	}).Value(), true, false, true)

	// Structured cloning of ImageData and ImageBitmap.
	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		switch h := o.Host().(type) {
		case *imageDataHost:
			if !w.classes["ImageData"].Is(o) {
				return nil, false
			}
			b := w.imageDataBytes(h)
			if b == nil {
				return nil, false
			}
			return &imageDataClone{w: h.w, h: h.h, cs: h.cs, data: bytes.Clone(b)}, true
		case *imageBitmapHost:
			if h.closed || !w.classes["ImageBitmap"].Is(o) {
				return nil, false
			}
			return &imageBitmapClone{img: cloneRGBA(h.img), clean: h.clean, straight: h.straight}, true
		}
		return nil, false
	}, func(v any) js.Value {
		switch x := v.(type) {
		case *imageDataClone:
			ch, ok := w.chargeImageDataPixels(max(int64(x.w)*int64(x.h), int64(len(x.data)/4)))
			if !ok {
				return js.Null
			}
			buf := bytes.Clone(x.data)
			ch.attach(buf)
			arr := w.rt.NewUint8ClampedArray(buf).Value()
			return w.imageDataObject(&imageDataHost{w: x.w, h: x.h, data: arr, cs: x.cs})
		case *imageBitmapClone:
			// the copy is canvas memory of this window: within its budget
			// (a failure is a DataCloneError / messageerror)
			b := x.img.Bounds()
			if !w.reservePixels(int64(b.Dx())*int64(b.Dy()), nil) {
				return js.Null
			}
			return w.newImageBitmapAlpha(cloneRGBA(x.img), x.clean, x.straight)
		}
		return js.Null
	})
}

// imageDataClone and imageBitmapClone are serialized ImageData and
// ImageBitmap objects (structured clone, clone.go). Their buffers count
// towards the serialization bounds (cloneSized).
type imageDataClone struct {
	w, h int
	cs   string
	data []byte
}

type imageBitmapClone struct {
	img      *image.RGBA
	clean    bool
	straight bool
}

func (c *imageDataClone) cloneBytes() int   { return len(c.data) }
func (c *imageBitmapClone) cloneBytes() int { return len(c.img.Pix) }

// ---------------------------------------------------------------------------
// ImageBitmap

func (w *Window) newImageBitmap(img *image.RGBA, clean bool) js.Value {
	return w.newImageBitmapAlpha(img, clean, false)
}

// newImageBitmapAlpha is newImageBitmap for a bitmap whose Pix may hold
// straight alpha.
func (w *Window) newImageBitmapAlpha(img *image.RGBA, clean, straight bool) js.Value {
	w.trackBitmap(img)
	return w.rt.NewHostObject(w.classes["ImageBitmap"].JS, &imageBitmapHost{img: img, clean: clean, straight: straight}).Value()
}

type bitmapOpts struct {
	flipY        bool
	rw, rh       int
	hasRW, hasRH bool
	quality      string
	straight     bool // premultiplyAlpha "none"
}

func (c *Call) bitmapOptions(i int) bitmapOpts {
	o := bitmapOpts{quality: "low"}
	v := c.Arg(i)
	if v.IsNullish() {
		return o
	}
	obj := v.Object()
	if obj == nil {
		c.TypeError("parameter %d is not of type 'ImageBitmapOptions'.", i+1)
	}
	enum := func(key, typ string, allowed ...string) string {
		x := c.Get(obj, key)
		if x.IsUndefined() {
			return ""
		}
		s := c.W.toStr(x)
		for _, a := range allowed {
			if s == a {
				return s
			}
		}
		c.TypeError("The provided value '%s' is not a valid enum value of type %s.", s, typ)
		return ""
	}
	dim := func(key string) (int, bool) {
		x := c.Get(obj, key)
		if x.IsUndefined() {
			return 0, false
		}
		f := c.enforceRange(x, 0, math.MaxUint32, "unsigned long")
		if f == 0 {
			c.DOMError("InvalidStateError", "The "+key+" option is 0.")
		}
		return int(f), true
	}
	// Dictionary members in lexicographic order.
	enum("colorSpaceConversion", "ColorSpaceConversion", "none", "default")
	// "from-image" (the default) applies the EXIF orientation; "none" is
	// its former name (HTML: "renamed to from-image"; the WebGL CTS
	// exif-orientation expects it upright too)
	o.flipY = enum("imageOrientation", "ImageOrientation", "from-image", "flipY", "none") == "flipY"
	o.straight = enum("premultiplyAlpha", "PremultiplyAlpha", "none", "premultiply", "default") == "none"
	o.rh, o.hasRH = dim("resizeHeight")
	if q := enum("resizeQuality", "ResizeQuality", "pixelated", "low", "medium", "high"); q != "" {
		o.quality = q
	}
	o.rw, o.hasRW = dim("resizeWidth")
	return o
}

// decodeSem bounds concurrent createImageBitmap(blob) decodes;
// decodePending bounds total queued decode goroutines across pages.
var (
	decodeSem     = make(chan struct{}, 2)
	decodePending = make(chan struct{}, 64)
)

// bitmapOutPixels estimates the pixels makeBitmap allocates (0 when it
// will fail its own size checks).
func bitmapOutPixels(b image.Rectangle, rect *[4]int, o bitmapOpts) int64 {
	sw, sh := int64(b.Dx()), int64(b.Dy())
	if rect != nil {
		sw, sh = int64(rect[2]), int64(rect[3])
		if sw < 0 {
			sw = -sw
		}
		if sh < 0 {
			sh = -sh
		}
	}
	if sw <= 0 || sh <= 0 || sw > maxBitmapSide || sh > maxBitmapSide {
		return 0
	}
	n := sw * sh
	ow, oh := sw, sh
	switch {
	case o.hasRW && o.hasRH:
		ow, oh = int64(o.rw), int64(o.rh)
	case o.hasRW:
		ow = int64(o.rw)
		oh = int64(math.Ceil(float64(sh) * float64(o.rw) / float64(sw)))
	case o.hasRH:
		oh = int64(o.rh)
		ow = int64(math.Ceil(float64(sw) * float64(o.rh) / float64(sh)))
	}
	if ow > 0 && oh > 0 && ow <= maxBitmapSide && oh <= maxBitmapSide && (ow != sw || oh != sh) {
		n += ow * oh
	}
	return n
}

var errBitmapAlloc = DOMErr("InvalidStateError", "The ImageBitmap could not be allocated.")

// makeBitmap crops src to the rectangle (sx, sy, sw, sh) (nil: the whole
// image; parts outside the image are transparent), resizes and flips it.
func makeBitmap(src image.Image, rect *[4]int, o bitmapOpts) (*image.RGBA, error) {
	b := src.Bounds()
	sx, sy, sw, sh := 0, 0, b.Dx(), b.Dy()
	if rect != nil {
		sx, sy, sw, sh = rect[0], rect[1], rect[2], rect[3]
		if sw < 0 {
			sx, sw = sx+sw, -sw
		}
		if sh < 0 {
			sy, sh = sy+sh, -sh
		}
	}
	if sw <= 0 || sh <= 0 {
		return nil, errBitmapAlloc
	}
	ow, oh := sw, sh
	switch {
	case o.hasRW && o.hasRH:
		ow, oh = o.rw, o.rh
	case o.hasRW:
		ow = o.rw
		oh = int(math.Ceil(float64(sh) * float64(o.rw) / float64(sw)))
	case o.hasRH:
		oh = o.rh
		ow = int(math.Ceil(float64(sw) * float64(o.rh) / float64(sh)))
	}
	ok := func(w, h int) bool {
		return w > 0 && h > 0 && w <= maxBitmapSide && h <= maxBitmapSide && int64(w)*int64(h) <= canvas.MaxPixels
	}
	if !ok(sw, sh) || !ok(ow, oh) {
		return nil, errBitmapAlloc
	}
	crop := image.NewRGBA(image.Rect(0, 0, sw, sh))
	if o.straight {
		// Pix holds straight alpha: copy straight sources exactly (colour
		// under alpha 0 survives), convert the others through NRGBA
		view := &image.NRGBA{Pix: crop.Pix, Stride: crop.Stride, Rect: crop.Rect}
		if n, ok := src.(*image.NRGBA); ok {
			copyNRGBA(view, n, image.Pt(b.Min.X+sx, b.Min.Y+sy))
		} else {
			draw.Draw(view, view.Rect, src, image.Pt(b.Min.X+sx, b.Min.Y+sy), draw.Src)
		}
	} else {
		draw.Draw(crop, crop.Rect, src, image.Pt(b.Min.X+sx, b.Min.Y+sy), draw.Src)
	}
	if ow != sw || oh != sh {
		var sc xdraw.Scaler
		switch o.quality {
		case "pixelated":
			sc = xdraw.NearestNeighbor
		case "high":
			sc = xdraw.CatmullRom
		default:
			sc = xdraw.ApproxBiLinear
		}
		dst := image.NewRGBA(image.Rect(0, 0, ow, oh))
		if o.straight {
			dv := &image.NRGBA{Pix: dst.Pix, Stride: dst.Stride, Rect: dst.Rect}
			sv := &image.NRGBA{Pix: crop.Pix, Stride: crop.Stride, Rect: crop.Rect}
			sc.Scale(dv, dv.Rect, sv, sv.Rect, xdraw.Src, nil)
		} else {
			sc.Scale(dst, dst.Rect, crop, crop.Rect, xdraw.Src, nil)
		}
		crop = dst
	}
	if o.flipY {
		row := make([]byte, crop.Stride)
		for y := 0; y < oh/2; y++ {
			a := crop.Pix[y*crop.Stride : (y+1)*crop.Stride]
			z := crop.Pix[(oh-1-y)*crop.Stride : (oh-y)*crop.Stride]
			copy(row, a)
			copy(a, z)
			copy(z, row)
		}
	}
	return crop, nil
}

// copyNRGBA copies the dst-sized rectangle of src at sp into dst exactly
// (pixels outside src stay transparent).
func copyNRGBA(dst, src *image.NRGBA, sp image.Point) {
	r := dst.Rect.Add(sp).Intersect(src.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := src.PixOffset(r.Min.X, y)
		do := dst.PixOffset(r.Min.X-sp.X+dst.Rect.Min.X, y-sp.Y+dst.Rect.Min.Y)
		copy(dst.Pix[do:do+4*r.Dx()], src.Pix[so:so+4*r.Dx()])
	}
}

// Decode limits for createImageBitmap(blob): the same limits the engine
// applies to web content <img> (engine/images.go: maxImagePixels,
// maxImageDim, 64 MiB input, first frame only), further capped by the
// canvas pixel limit.
const (
	blobImageMaxPixels = 24_000_000
	blobImageMaxDim    = 32768
	blobImageMaxInput  = 64 << 20
)

// decodeImageBytes decodes image data (PNG/APNG, JPEG, GIF, WebP, BMP,
// ICO) with the project's own hardened decoders (imagecodec), whose
// limits reject oversized images from their headers before any pixel
// buffer is allocated.
func decodeImageBytes(data []byte) (img image.Image, err error) {
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, errors.New("decoder panic")
		}
	}()
	maxPix := int64(blobImageMaxPixels)
	if int64(canvas.MaxPixels) < maxPix {
		maxPix = int64(canvas.MaxPixels)
	}
	img, _, err = imagecodec.DecodeBytes(data, imagecodec.Options{Limits: imagecodec.Limits{
		MaxPixels: maxPix, MaxWidth: blobImageMaxDim, MaxHeight: blobImageMaxDim, MaxInputBytes: blobImageMaxInput,
		MaxFrames: 1, MaxTotalFramePixels: maxPix,
	}})
	if err != nil {
		return nil, err
	}
	// upright: imageOrientation "from-image" ("flipY" flips it after)
	img = imagecodec.Orient(img, imagecodec.Orientation(data))
	if b := img.Bounds(); b.Dx() <= 0 || b.Dy() <= 0 || b.Dx() > maxBitmapSide || b.Dy() > maxBitmapSide {
		return nil, errors.New("image too large")
	}
	return img, nil
}

func (w *Window) createImageBitmap(c *Call) js.Value {
	n := len(c.Args)
	c.Need(1)
	var rect *[4]int
	optIdx := 1
	if n >= 3 {
		if n < 5 {
			c.TypeError("Valid arities are: [1, 2, 5, 6], but %d arguments provided.", n)
		}
		var r [4]int
		for i := range r {
			r[i] = int(c.enforceRange(c.Arg(i+1), math.MinInt32, math.MaxInt32, "long"))
		}
		rect = &r
		optIdx = 5
	}
	v := c.Arg(0)
	o := v.Object()
	if o == nil {
		c.TypeError("parameter 1 is not of type '(Blob or HTMLCanvasElement or HTMLImageElement or HTMLVideoElement or ImageBitmap or ImageData or OffscreenCanvas or SVGImageElement or VideoFrame)'.")
	}
	opts := c.bitmapOptions(optIdx)
	if rect != nil && (rect[2] == 0 || rect[3] == 0) {
		c.RangeError("The crop rect %s is 0.", map[bool]string{true: "width", false: "height"}[rect[2] == 0])
	}
	finish := func(src image.Image, clean bool) js.Value {
		if !w.reservePixels(bitmapOutPixels(src.Bounds(), rect, opts), nil) {
			c.Throw(errBitmapAlloc)
		}
		img, err := makeBitmap(src, rect, opts)
		c.Check(err)
		return w.ResolvedPromise(w.newImageBitmapAlpha(img, clean, opts.straight))
	}
	switch h := o.Host().(type) {
	case *imageDataHost:
		if w.classes["ImageData"].Is(o) {
			return finish(imageDataImage(w.imageDataGo(c, h)), true)
		}
	case *dom.Node, *imageBitmapHost, *offscreenHost, *videoFrameHost:
		src := w.imageSource(c, 0)
		if src.img == nil {
			c.DOMError("InvalidStateError", "The source image is not available.")
		}
		if opts.straight {
			src.img = w.straightImage(h, src.img)
		}
		return finish(src.img, src.clean)
	}
	if w.blobBytes != nil {
		if data, _, ok := w.blobBytes(v); ok {
			p, resolve, reject := w.NewPromise()
			select {
			case decodePending <- struct{}{}:
			default:
				reject(w.ErrorValue(DOMErr("InvalidStateError", "Too many pending image decodes.")))
				return p.Value()
			}
			wctx := w.ctx
			go func() {
				defer func() { <-decodePending }()
				var bmp *image.RGBA
				var err error
				select {
				case decodeSem <- struct{}{}:
				case <-wctx.Done():
					return
				}
				func() {
					defer func() {
						<-decodeSem
						if r := recover(); r != nil {
							bmp, err = nil, DOMErr("InvalidStateError", "The source image could not be decoded.")
						}
					}()
					if wctx.Err() != nil {
						return
					}
					var img image.Image
					img, err = decodeImageBytes(data)
					if err != nil {
						err = DOMErr("InvalidStateError", "The source image could not be decoded.")
						return
					}
					if bitmapOutPixels(img.Bounds(), rect, opts) > int64(maxBitmapSide)*int64(maxBitmapSide) {
						err = errBitmapAlloc
						return
					}
					bmp, err = makeBitmap(img, rect, opts)
				}()
				if wctx.Err() != nil {
					return
				}
				w.Post("canvas", func() {
					if err == nil && !w.reservePixels(int64(len(bmp.Pix)/4), nil) {
						err = errBitmapAlloc
					}
					if err != nil {
						reject(w.ErrorValue(err))
						return
					}
					// Blob data is already readable by script: a bitmap
					// decoded from a Blob is origin-clean by provenance
					resolve(w.newImageBitmapAlpha(bmp, true, opts.straight))
				})
			}()
			return p.Value()
		}
	}
	if bl := w.classes["Blob"]; bl != nil && bl.JS.InstanceOf(o) {
		c.DOMError("InvalidStateError", "The source image could not be decoded.")
	}
	c.TypeError("parameter 1 is not of type '(Blob or HTMLCanvasElement or HTMLImageElement or HTMLVideoElement or ImageBitmap or ImageData or OffscreenCanvas or SVGImageElement or VideoFrame)'.")
	return js.Undefined
}

// straightImage returns, for premultiplyAlpha "none", the decoder's own
// (straight, full precision) image of an <img> when the host provides one
// of the same size: unpremultiplying the 8-bit premultiplied ImageFor
// result loses the color of translucent pixels. Otherwise img.
func (w *Window) straightImage(h any, img image.Image) image.Image {
	n, ok := h.(*dom.Node)
	if !ok || n.Type != dom.ElementNode || !n.IsHTMLElement("img") {
		return img
	}
	gh, ok := w.host.(WebGLImageHost)
	if !ok {
		return img
	}
	if s := gh.ImageForWebGL(n); s != nil && s.Bounds().Size() == img.Bounds().Size() {
		return s
	}
	return img
}

// ---------------------------------------------------------------------------
// CanvasImageSource

// imageSource resolves argument i as a CanvasImageSource. It throws a
// TypeError for other values and InvalidStateError for unusable sources
// (closed ImageBitmaps, canvases without pixels).
func (w *Window) imageSource(c *Call, i int) imgSrc {
	o := c.Obj(i)
	bad := func() {
		c.TypeError("The provided value is not of type '(CSSImageValue or HTMLCanvasElement or HTMLImageElement or HTMLVideoElement or ImageBitmap or OffscreenCanvas or SVGImageElement or VideoFrame)'.")
	}
	if o == nil {
		bad()
	}
	switch h := o.Host().(type) {
	case *dom.Node:
		if h.Type != dom.ElementNode {
			break
		}
		switch {
		case h.IsHTMLElement("img") || (h.IsSVG() && h.LocalName == "image"):
			img := w.imageForDraw(c, h)
			if img == nil || img.Bounds().Empty() {
				if w.imageState(h) == ImageBroken {
					c.DOMError("InvalidStateError", "The HTMLImageElement provided is in the 'broken' state.")
				}
				return imgSrc{}
			}
			return imgSrc{img: img, clean: w.imageClean(h)}
		case h.IsHTMLElement("canvas"):
			s := w.surfaceOf(h, true)
			s.syncSize()
			return w.surfaceImage(c, s)
		case h.IsHTMLElement("video"):
			return w.videoImageSource(h)
		}
	case *imageBitmapHost:
		if !w.classes["ImageBitmap"].Is(o) {
			break
		}
		if h.closed {
			c.DOMError("InvalidStateError", "The image source is detached.")
		}
		return imgSrc{img: h.image(), clean: h.clean}
	case *offscreenHost:
		return w.surfaceImage(c, h.s)
	case *videoFrameHost: // webcodecs_frame.go
		if w.isClass(o, "VideoFrame") {
			return w.videoFrameSource(c, h)
		}
	}
	bad()
	return imgSrc{}
}

// videoImageSource is a <video>'s current frame (w.VideoFrame: the
// decoder's or a live MediaStream's), nothing before HAVE_CURRENT_DATA.
// A MediaStream is origin-clean (camera, screen, WebRTC); a resource load
// is clean when it is CORS-same-origin (mediaProv).
func (w *Window) videoImageSource(n *dom.Node) imgSrc {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || m.readyState < haveCurrentData {
		return imgSrc{}
	}
	w.noteVideoPixelRead(n)
	img, _ := w.VideoFrame(n)
	if img == nil || img.Bounds().Empty() {
		return imgSrc{}
	}
	clean := m.srcIsMediaStream() || (m.prov != nil && m.prov.clean.Load())
	return imgSrc{img: img, clean: clean}
}

// surfaceImage returns a canvas' bitmap as an image source.
func (w *Window) surfaceImage(c *Call, s *surface) imgSrc {
	if s.phLink != nil { // a placeholder: its latest committed frame (offscreen_xfer.go)
		return w.placeholderImage(c, s)
	}
	if s.width == 0 || s.height == 0 {
		c.DOMError("InvalidStateError", "The image argument is a canvas element with a width or height of 0.")
	}
	if s.gl != nil {
		return imgSrc{img: w.glSnapshot(s), clean: true}
	}
	if s.bmr != nil {
		return w.bmrImage(c, s)
	}
	if s.ctx != nil {
		return imgSrc{img: s.ctx.Bitmap(), clean: s.ctx.OriginClean()}
	}
	if s.width > canvas.MaxDimension || s.height > canvas.MaxDimension || int64(s.width)*int64(s.height) > canvas.MaxPixels {
		c.DOMError("InvalidStateError", "The canvas has no bitmap.")
	}
	if !w.reservePixels(int64(s.width)*int64(s.height), nil) {
		c.DOMError("InvalidStateError", "The canvas has no bitmap.")
	}
	return imgSrc{img: image.NewRGBA(image.Rect(0, 0, s.width, s.height)), clean: true}
}

// imageClean reports whether an image element's current image data is
// CORS-same-origin with the document (drawing it does not taint a
// canvas). The decision comes from the provenance the host recorded when
// it fetched the bytes (final URL after redirects, the CORS mode requested
// at load start and whether the CORS check passed); it never trusts the
// element's current attributes: adding crossorigin to an image that was
// loaded without CORS does not make it clean (that change starts a new
// load instead). Hosts without provenance tracking only get clean images
// for data: URLs and same-origin src URLs without crossorigin tricks.
func (w *Window) imageClean(n *dom.Node) bool {
	if ip, ok := w.host.(ImageProvenancer); ok {
		if clean, known := ip.ImageOriginClean(n); known {
			return clean
		}
		// unknown to the host: it returns no image data for n either;
		// fall back to the URL check below (which never trusts
		// crossorigin)
	}
	var src string
	if n.IsHTMLElement("img") {
		src, _ = n.GetAttribute("src")
		if strings.TrimSpace(src) == "" || n.HasAttribute("srcset") {
			return false
		}
	} else {
		var ok bool
		if src, ok = n.GetAttribute("href"); !ok {
			src, _ = n.GetAttribute("xlink:href")
		}
	}
	src = strings.TrimSpace(src)
	if src == "" {
		return false
	}
	u, err := w.resolveURLEnc(src)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "data") {
		return true
	}
	return origin.SameOriginURL(w.effOrigin(), u)
}

package webcodecs

import (
	"image"
	"image/draw"

	xdraw "golang.org/x/image/draw"

	"browser/media/codec/video"
)

// FrameFromDecoded wraps a decoder's output frame without copying its
// 8-bit planes (high bit depth planes too: they are uint16 already). The
// frame owns v from now on: its Release runs when the last reference
// goes. Monochrome frames get grey chroma planes. nil when the frame
// geometry is unusable.
func FrameFromDecoded(v *video.Frame) *Frame {
	if v == nil || checkSize(v.Width, v.Height) != nil {
		if v != nil {
			v.Release()
		}
		return nil
	}
	depth := v.BitDepth
	if depth == 0 {
		depth = 8
	}
	chroma := 420
	switch {
	case v.ChromaShiftX == 1 && v.ChromaShiftY == 0:
		chroma = 422
	case v.ChromaShiftX == 0 && v.ChromaShiftY == 0:
		chroma = 444
	case v.ChromaShiftX != 1 || v.ChromaShiftY != 1:
		v.Release()
		return nil
	}
	if depth != 8 && depth != 10 && depth != 12 {
		v.Release()
		return nil
	}
	cw, ch := v.ChromaSize()
	ok := false
	if v.HighBitDepth() {
		ok = fits16(v.Y16, v.YStride, v.Width, v.Height)
		if v.U16 == nil && v.V16 == nil {
			g := make([]uint16, cw*ch)
			for i := range g {
				g[i] = 1 << (depth - 1)
			}
			c := *v // shares v's release
			c.U16, c.V16, c.UVStride = g, g, cw
			v = &c
		}
		ok = ok && fits16(v.U16, v.UVStride, cw, ch) && fits16(v.V16, v.UVStride, cw, ch)
	} else {
		ok = fits8(v.Y, v.YStride, v.Width, v.Height)
		if v.U == nil && v.V == nil {
			g := make([]byte, cw*ch)
			for i := range g {
				g[i] = 128
			}
			c := *v // shares v's release
			c.U, c.V, c.UVStride = g, g, cw
			v = &c
		}
		ok = ok && fits8(v.U, v.UVStride, cw, ch) && fits8(v.V, v.UVStride, cw, ch)
	}
	if !ok {
		v.Release()
		return nil
	}
	fr := &Frame{Format: yuvFormat(chroma, depth, false), CodedWidth: v.Width, CodedHeight: v.Height, YUV: v}
	fr.refs.Store(1)
	fr.Color = ColorSpaceFromInfo(ColorInfoLike{Matrix: int(v.Color.Matrix), Primaries: v.Color.Primaries,
		Transfer: v.Color.Transfer, FullRange: v.Color.FullRange})
	if fr.Color.Matrix == "" && v.Color.Matrix == 2 && v.Color.Primaries <= 2 {
		// unspecified: Chromium tags software decoder output as BT.709
		// limited (REC709) when the bitstream says nothing
		fr.Color = BT709ColorSpace
		if v.Color.FullRange {
			fr.Color.FullRange = 1
		}
	}
	return fr
}

func fits8(b []byte, stride, w, h int) bool {
	return stride >= w && w > 0 && h > 0 && int64(stride)*int64(h-1)+int64(w) <= int64(len(b))
}

func fits16(b []uint16, stride, w, h int) bool {
	return stride >= w && w > 0 && h > 0 && int64(stride)*int64(h-1)+int64(w) <= int64(len(b))
}

// FrameFromImage copies an image into an RGBA (or RGBX when opaque is
// set) frame with straight alpha. Premultiplied sources (image.RGBA) are
// unpremultiplied.
func FrameFromImage(src image.Image, opaque bool) *Frame {
	b := src.Bounds()
	if checkSize(b.Dx(), b.Dy()) != nil {
		return nil
	}
	f := RGBA
	if opaque {
		f = RGBX
	}
	fr := allocFrame(f, b.Dx(), b.Dy())
	dst := &image.NRGBA{Pix: fr.Pix, Stride: fr.PixStride, Rect: image.Rect(0, 0, b.Dx(), b.Dy())}
	switch s := src.(type) {
	case *image.NRGBA:
		for y := 0; y < b.Dy(); y++ {
			copy(dst.Pix[y*dst.Stride:y*dst.Stride+4*b.Dx()], s.Pix[s.PixOffset(b.Min.X, b.Min.Y+y):])
		}
	case *image.RGBA:
		for y := 0; y < b.Dy(); y++ {
			sp := s.Pix[s.PixOffset(b.Min.X, b.Min.Y+y):]
			dp := dst.Pix[y*dst.Stride:]
			for x := 0; x < b.Dx(); x++ {
				r, g, bl, a := sp[4*x], sp[4*x+1], sp[4*x+2], sp[4*x+3]
				switch a {
				case 255:
					dp[4*x], dp[4*x+1], dp[4*x+2], dp[4*x+3] = r, g, bl, a
				case 0:
					dp[4*x], dp[4*x+1], dp[4*x+2], dp[4*x+3] = 0, 0, 0, 0
				default:
					dp[4*x] = byte((int(r)*255 + int(a)/2) / int(a))
					dp[4*x+1] = byte((int(g)*255 + int(a)/2) / int(a))
					dp[4*x+2] = byte((int(bl)*255 + int(a)/2) / int(a))
					dp[4*x+3] = a
				}
			}
		}
	default:
		draw.Draw(dst, dst.Rect, src, b.Min, draw.Src)
	}
	if opaque {
		for i := 3; i < len(fr.Pix); i += 4 {
			fr.Pix[i] = 255
		}
	}
	fr.Color = SRGBColorSpace
	return fr
}

// DiscardAlpha returns a frame sharing f's planes whose format has no
// alpha (alpha "discard" when constructing from another frame). f is
// returned when it has no alpha. The returned frame holds a reference on
// f's planes.
func (fr *Frame) DiscardAlpha() *Frame {
	if !fr.Format.HasAlpha() {
		return fr.Ref()
	}
	c := &Frame{Format: fr.Format.Opaque(), CodedWidth: fr.CodedWidth, CodedHeight: fr.CodedHeight,
		YUV: fr.YUV, Pix: fr.Pix, PixStride: fr.PixStride, Color: fr.Color}
	if c.YUV != nil {
		// share the planes; the release stays with the parent
		v := *fr.YUV
		v.SetRelease(nil)
		c.YUV = &v
	}
	parent := fr.Ref()
	c.onFree = parent.Unref
	c.refs.Store(1)
	return c
}

// I420For returns an 8-bit 4:2:0 frame of the rect r scaled to w x h,
// the encoders' input. Planes are shared with the frame when no
// conversion is needed (I420 / I420A at the frame's size).
func (fr *Frame) I420For(r Rect, w, h int) *video.Frame {
	var src *video.Frame
	switch {
	case (fr.Format == I420 || fr.Format == I420A) && fr.YUV != nil && !fr.YUV.HighBitDepth():
		src = fr.yuvView(r)
	case fr.Format == NV12:
		src = new(video.Frame)
		cx, cy := r.X/2, r.Y/2
		if video.NV12ToI420(src, fr.Y[r.Y*fr.YStride+r.X:], fr.YStride, fr.UV[cy*fr.UVStride+2*cx:], fr.UVStride, r.W, r.H) != nil {
			return nil
		}
	case fr.Format.IsRGB():
		pf := video.PixRGBA
		if fr.Format == BGRA || fr.Format == BGRX {
			pf = video.PixBGRA
		}
		src = new(video.Frame)
		raw := &video.RawImage{Format: pf, Width: r.W, Height: r.H}
		raw.Planes[0] = fr.Pix[r.Y*fr.PixStride+4*r.X:]
		raw.Strides[0] = fr.PixStride
		if video.ConvertToI420(src, raw) != nil {
			return nil
		}
	default:
		src = fr.downTo420(r)
	}
	if src == nil {
		return nil
	}
	if src.Width == w && src.Height == h {
		return src
	}
	dst := video.NewI420(w, h)
	if dst == nil {
		return nil
	}
	video.ScaleI420(dst, src, image.Rect(0, 0, src.Width, src.Height), video.ScaleBilinear)
	return dst
}

// downTo420 converts the rect of a 4:2:2 / 4:4:4 / high bit depth frame
// to 8-bit 4:2:0 (chroma averaged, samples shifted down).
func (fr *Frame) downTo420(r Rect) *video.Frame {
	v := fr.yuvView(r)
	if v == nil {
		return nil
	}
	dst := video.NewI420(r.W, r.H)
	if dst == nil {
		return nil
	}
	sh := uint(max(0, v.BitDepth-8))
	get := func(p8 []byte, p16 []uint16, stride, x, y int) int {
		if p16 != nil {
			return int(p16[y*stride+x] >> sh)
		}
		return int(p8[y*stride+x])
	}
	for y := 0; y < r.H; y++ {
		for x := 0; x < r.W; x++ {
			dst.Y[y*dst.YStride+x] = byte(min(get(v.Y, v.Y16, v.YStride, x, y), 255))
		}
	}
	cw, ch := (r.W+1)/2, (r.H+1)/2
	scw, sch := v.ChromaSize()
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			// source chroma covering luma (2x, 2y)..(2x+1, 2y+1)
			x0, y0 := (2*x)>>v.ChromaShiftX, (2*y)>>v.ChromaShiftY
			x1, y1 := min((2*x+1)>>v.ChromaShiftX, scw-1), min((2*y+1)>>v.ChromaShiftY, sch-1)
			su := get(v.U, v.U16, v.UVStride, x0, y0) + get(v.U, v.U16, v.UVStride, x1, y0) + get(v.U, v.U16, v.UVStride, x0, y1) + get(v.U, v.U16, v.UVStride, x1, y1)
			sv := get(v.V, v.V16, v.UVStride, x0, y0) + get(v.V, v.V16, v.UVStride, x1, y0) + get(v.V, v.V16, v.UVStride, x0, y1) + get(v.V, v.V16, v.UVStride, x1, y1)
			dst.U[y*dst.UVStride+x] = byte(min((su+2)/4, 255))
			dst.V[y*dst.UVStride+x] = byte(min((sv+2)/4, 255))
		}
	}
	dst.Color = v.Color
	return dst
}

// DrawImage returns the frame as it is drawn (canvas drawImage, WebGL
// uploads, createImageBitmap): the visible rect scaled to the display
// size, then rotated (clockwise, 0/90/180/270) and flipped
// horizontally, straight alpha. The result must not be modified.
func (fr *Frame) DrawImage(visible Rect, displayW, displayH, rotation int, flip bool) *image.NRGBA {
	img := fr.ToNRGBA(visible)
	if img == nil {
		return nil
	}
	if displayW <= 0 || displayH <= 0 {
		displayW, displayH = visible.W, visible.H
	}
	// display size is in the rotated orientation; scale before rotating
	sw, sh := displayW, displayH
	if rotation == 90 || rotation == 270 {
		sw, sh = displayH, displayW
	}
	if sw != visible.W || sh != visible.H {
		if checkSize(sw, sh) != nil {
			return nil
		}
		dst := image.NewNRGBA(image.Rect(0, 0, sw, sh))
		xdraw.BiLinear.Scale(dst, dst.Rect, img, img.Rect, xdraw.Src, nil)
		img = dst
	}
	if rotation == 0 && !flip {
		return img
	}
	return orient(img, rotation, flip)
}

// orient rotates img clockwise by rotation degrees, then mirrors it
// horizontally when flip is set.
func orient(img *image.NRGBA, rotation int, flip bool) *image.NRGBA {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	ow, oh := w, h
	if rotation == 90 || rotation == 270 {
		ow, oh = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, ow, oh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch rotation {
			case 90:
				dx, dy = h-1-y, x
			case 180:
				dx, dy = w-1-x, h-1-y
			case 270:
				dx, dy = y, w-1-x
			default:
				dx, dy = x, y
			}
			if flip {
				dx = ow - 1 - dx
			}
			copy(out.Pix[dy*out.Stride+4*dx:dy*out.Stride+4*dx+4], img.Pix[y*img.Stride+4*x:])
		}
	}
	return out
}

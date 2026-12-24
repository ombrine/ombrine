package imagecodec

import (
	"image"
	"image/color"
)

// EXIF orientation (CSS image-orientation: from-image). The decoders never
// rotate (AVIF's irot/imir excepted, see Orientation); DecodeOriented and
// Orient apply the orientation once, so every consumer of the decoded
// pixels (painting, canvas, ImageBitmap, WebGL) sees the image upright.

// DecodeOriented is DecodeBytes followed by Orient with the image's EXIF
// orientation; it returns the orientation that was applied (1: none). On
// a truncated image the partial result is oriented as well.
func DecodeOriented(data []byte, o Options) (m image.Image, format string, orientation int, err error) {
	m, format, err = DecodeBytes(data, o)
	if m == nil {
		return m, format, 1, err
	}
	orientation = Orientation(data)
	return Orient(m, orientation), format, orientation, err
}

// OrientedSize returns the size of a w x h image after orientation o.
func OrientedSize(w, h, o int) (int, int) {
	if o >= 5 && o <= 8 {
		return h, w
	}
	return w, h
}

// InverseOrientation returns the orientation that undoes o: Orient(
// Orient(m, o), InverseOrientation(o)) is m. Rotations by 90 degrees
// (6, 8) invert each other; the flips and 180 degrees are their own
// inverse.
func InverseOrientation(o int) int {
	switch o {
	case 6:
		return 8
	case 8:
		return 6
	case 2, 3, 4, 5, 7:
		return o
	}
	return 1
}

// Orient returns m transformed by EXIF orientation o (1..8, as returned
// by Orientation); 1 and invalid values return m itself. The result has
// bounds starting at (0, 0) and the same concrete type and colour model
// as m for *image.RGBA, *image.NRGBA, *image.RGBA64, *image.NRGBA64,
// *image.Gray, *image.Gray16, *image.Alpha and *image.Paletted (no
// conversion, no precision lost); any other image becomes
// *image.NRGBA64. m is not modified. One new image of m's size is
// allocated (m already fits the decode limits).
//
//	1 normal                     2 mirror horizontal
//	3 rotate 180                 4 mirror vertical
//	5 mirror h + rotate 270 CW   6 rotate 90 CW
//	7 mirror h + rotate 90 CW    8 rotate 270 CW
func Orient(m image.Image, o int) image.Image {
	if o <= 1 || o > 8 || m == nil {
		return m
	}
	b := m.Bounds()
	if b.Empty() {
		return m
	}
	ow, oh := OrientedSize(b.Dx(), b.Dy(), o)
	r := image.Rect(0, 0, ow, oh)
	switch s := m.(type) {
	case *image.RGBA:
		d := image.NewRGBA(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 4, o)
		return d
	case *image.NRGBA:
		d := image.NewNRGBA(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 4, o)
		return d
	case *image.RGBA64:
		d := image.NewRGBA64(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 8, o)
		return d
	case *image.NRGBA64:
		d := image.NewNRGBA64(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 8, o)
		return d
	case *image.Gray:
		d := image.NewGray(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 1, o)
		return d
	case *image.Gray16:
		d := image.NewGray16(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 2, o)
		return d
	case *image.Alpha:
		d := image.NewAlpha(r)
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 1, o)
		return d
	case *image.Paletted:
		d := image.NewPaletted(r, append(color.Palette(nil), s.Palette...))
		orientPix(d.Pix, d.Stride, s.Pix[s.PixOffset(b.Min.X, b.Min.Y):], s.Stride, b.Dx(), b.Dy(), 1, o)
		return d
	}
	// other models (YCbCr, CMYK, ...): straight 16-bit, nothing lost for
	// 8-bit sources
	src := image.NewNRGBA64(b.Sub(b.Min))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			src.SetNRGBA64(x, y, color.NRGBA64Model.Convert(m.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64))
		}
	}
	d := image.NewNRGBA64(r)
	orientPix(d.Pix, d.Stride, src.Pix, src.Stride, b.Dx(), b.Dy(), 8, o)
	return d
}

// OrientRGBA is Orient for premultiplied RGBA (what painting uses).
func OrientRGBA(m *image.RGBA, o int) *image.RGBA {
	if r, ok := Orient(m, o).(*image.RGBA); ok {
		return r
	}
	return m
}

// orientPix copies the w x h pixels of src (bpp bytes each, rows sstride
// bytes apart) to dst (rows dstride bytes apart, OrientedSize(w, h, o)
// pixels) transformed by orientation o (2..8). Source pixel (x, y) goes
// to destination (dx, dy) = (ax*x + bx*y + cx, ay*x + by*y + cy).
func orientPix(dst []byte, dstride int, src []byte, sstride, w, h, bpp, o int) {
	var ax, bx, cx, ay, by, cy int
	switch o {
	case 2: // mirror horizontal
		ax, cx, by = -1, w-1, 1
	case 3: // rotate 180
		ax, cx, by, cy = -1, w-1, -1, h-1
	case 4: // mirror vertical
		ax, by, cy = 1, -1, h-1
	case 5: // transpose
		bx, ay = 1, 1
	case 6: // rotate 90 CW
		bx, cx, ay = -1, h-1, 1
	case 7: // transverse
		bx, cx, ay, cy = -1, h-1, -1, w-1
	case 8: // rotate 270 CW
		bx, ay, cy = 1, -1, w-1
	default:
		return
	}
	step := ay*dstride + ax*bpp
	for y := 0; y < h; y++ {
		srow := src[y*sstride : y*sstride+w*bpp]
		d := (by*y+cy)*dstride + (bx*y+cx)*bpp
		switch bpp {
		case 4:
			for x := 0; x < w; x++ {
				s := srow[4*x : 4*x+4 : 4*x+4]
				t := dst[d : d+4 : d+4]
				t[0], t[1], t[2], t[3] = s[0], s[1], s[2], s[3]
				d += step
			}
		case 1:
			for x := 0; x < w; x++ {
				dst[d] = srow[x]
				d += step
			}
		default:
			for x := 0; x < w; x++ {
				copy(dst[d:d+bpp], srow[x*bpp:x*bpp+bpp])
				d += step
			}
		}
	}
}

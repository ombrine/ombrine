package avif

import "image"

// Transformative item properties applied to the converted 8-bit image:
// clean aperture (when it cannot be applied to the YUV planes directly),
// rotation and mirroring. MIAF (ISO/IEC 23000-22 7.3.6.7) fixes their
// order as clap, irot, imir, which is also how libavif-based browsers
// apply them regardless of the ipma order.

type pixBuf struct {
	pix    []byte
	stride int
	w, h   int
	bpp    int
}

func bufOf(m image.Image) (pixBuf, bool) {
	switch t := m.(type) {
	case *image.Gray:
		return pixBuf{t.Pix, t.Stride, t.Rect.Dx(), t.Rect.Dy(), 1}, true
	case *image.RGBA:
		return pixBuf{t.Pix, t.Stride, t.Rect.Dx(), t.Rect.Dy(), 4}, true
	case *image.NRGBA:
		return pixBuf{t.Pix, t.Stride, t.Rect.Dx(), t.Rect.Dy(), 4}, true
	}
	return pixBuf{}, false
}

// newLike returns an image of m's type with size w x h.
func newLike(m image.Image, w, h int) (image.Image, pixBuf) {
	var out image.Image
	switch m.(type) {
	case *image.Gray:
		out = image.NewGray(image.Rect(0, 0, w, h))
	case *image.NRGBA:
		out = image.NewNRGBA(image.Rect(0, 0, w, h))
	default:
		out = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	b, _ := bufOf(out)
	return out, b
}

// cropImage copies the rectangle (x, y, w, h) of m into a new image.
func cropImage(m image.Image, x, y, w, h int) image.Image {
	src, ok := bufOf(m)
	if !ok {
		return m
	}
	out, dst := newLike(m, w, h)
	for j := 0; j < h; j++ {
		s := src.pix[(y+j)*src.stride+x*src.bpp:]
		copy(dst.pix[j*dst.stride:j*dst.stride+w*dst.bpp], s[:w*src.bpp])
	}
	return out
}

// rotateImage rotates m anticlockwise by angle quarter turns (irot).
func rotateImage(m image.Image, angle int) image.Image {
	angle &= 3
	if angle == 0 {
		return m
	}
	src, ok := bufOf(m)
	if !ok {
		return m
	}
	W, H := src.w, src.h
	ow, oh := W, H
	if angle != 2 {
		ow, oh = H, W
	}
	out, dst := newLike(m, ow, oh)
	bpp := src.bpp
	for y := 0; y < oh; y++ {
		drow := dst.pix[y*dst.stride : y*dst.stride+ow*bpp]
		for x := 0; x < ow; x++ {
			var sx, sy int
			switch angle {
			case 1: // 90 degrees anticlockwise
				sx, sy = W-1-y, x
			case 2:
				sx, sy = W-1-x, H-1-y
			default: // 270 degrees anticlockwise
				sx, sy = y, H-1-x
			}
			si := sy*src.stride + sx*bpp
			copy(drow[x*bpp:x*bpp+bpp], src.pix[si:si+bpp])
		}
	}
	return out
}

// mirrorImage mirrors m in place (imir, ISO/IEC 23008-12:2022 6.5.12):
// axis 0 exchanges the top and bottom parts, axis 1 the left and right.
func mirrorImage(m image.Image, axis int) image.Image {
	b, ok := bufOf(m)
	if !ok {
		return m
	}
	bpp := b.bpp
	if axis == 0 {
		tmp := make([]byte, b.w*bpp)
		for y := 0; y < b.h/2; y++ {
			r0 := b.pix[y*b.stride : y*b.stride+b.w*bpp]
			r1 := b.pix[(b.h-1-y)*b.stride : (b.h-1-y)*b.stride+b.w*bpp]
			copy(tmp, r0)
			copy(r0, r1)
			copy(r1, tmp)
		}
		return m
	}
	for y := 0; y < b.h; y++ {
		row := b.pix[y*b.stride : y*b.stride+b.w*bpp]
		for x := 0; x < b.w/2; x++ {
			i, j := x*bpp, (b.w-1-x)*bpp
			for k := 0; k < bpp; k++ {
				row[i+k], row[j+k] = row[j+k], row[i+k]
			}
		}
	}
	return m
}

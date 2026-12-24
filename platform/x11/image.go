package x11

import (
	"errors"
	"image"
	"math"
	"math/bits"

	"browser/platform/internal/pixconv"
)

// pixfmt describes how to encode pixels for a TrueColor/DirectColor
// visual in ZPixmap format.
type pixfmt struct {
	depth                  byte
	bpp                    int // bits per pixel: 16, 24 or 32
	scanlinePad            int // bits
	msbFirst               bool
	rmask, gmask, bmask    uint32
	rshift, gshift, bshift int // position of the mask's lowest bit
	rbits, gbits, bbits    int
	alphaMask              uint32 // bits not covered by r/g/b within depth (32-bit ARGB visuals)
	fast                   int    // 1: BGRX LSB, 2: XRGB MSB, 0: generic
}

func maskInfo(m uint32) (shift, nbits int) {
	if m == 0 {
		return 0, 0
	}
	shift = bits.TrailingZeros32(m)
	nbits = bits.OnesCount32(m)
	return
}

func newPixfmt(depth byte, v VisualType, formats []Format, msbFirst bool) (*pixfmt, error) {
	pf := &pixfmt{depth: depth, msbFirst: msbFirst, rmask: v.RedMask, gmask: v.GreenMask, bmask: v.BlueMask}
	for _, f := range formats {
		if f.Depth == depth {
			pf.bpp = int(f.BitsPerPixel)
			pf.scanlinePad = int(f.ScanlinePad)
		}
	}
	switch pf.bpp {
	case 16, 24, 32:
	default:
		return nil, errors.New("x11: unsupported bits-per-pixel for visual")
	}
	switch pf.scanlinePad {
	case 8, 16, 32:
	default:
		return nil, errors.New("x11: unsupported scanline pad")
	}
	pf.rshift, pf.rbits = maskInfo(v.RedMask)
	pf.gshift, pf.gbits = maskInfo(v.GreenMask)
	pf.bshift, pf.bbits = maskInfo(v.BlueMask)
	if pf.rbits == 0 || pf.gbits == 0 || pf.bbits == 0 || pf.rbits > 16 || pf.gbits > 16 || pf.bbits > 16 {
		return nil, errors.New("x11: unsupported visual masks")
	}
	if depth == 32 {
		pf.alphaMask = ^(v.RedMask | v.GreenMask | v.BlueMask)
	}
	if pf.bpp == 32 && v.RedMask == 0xff0000 && v.GreenMask == 0xff00 && v.BlueMask == 0xff {
		if msbFirst {
			pf.fast = 2
		} else {
			pf.fast = 1
		}
	}
	return pf, nil
}

// stride returns the padded byte length of a scanline of w pixels.
func (pf *pixfmt) stride(w int) int {
	bitsPerLine := w * pf.bpp
	pad := pf.scanlinePad
	return ((bitsPerLine + pad - 1) / pad) * pad / 8
}

func scale8(v uint8, nbits int) uint32 {
	if nbits >= 8 {
		return uint32(v) << (nbits - 8) // approximate for >8-bit channels
	}
	return uint32(v) >> (8 - nbits)
}

func (pf *pixfmt) pixel(r, g, b uint8) uint32 {
	return scale8(r, pf.rbits)<<pf.rshift | scale8(g, pf.gbits)<<pf.gshift | scale8(b, pf.bbits)<<pf.bshift | pf.alphaMask
}

func clampWindowDims(w, h int) (int, int) {
	const (
		maxWindowDim    = 16384
		maxWindowPixels = 64 << 20
	)
	if w > maxWindowDim {
		w = maxWindowDim
	}
	if h > maxWindowDim {
		h = maxWindowDim
	}
	if w > 0 && h > 0 && int64(w)*int64(h) > maxWindowPixels {
		h = maxWindowPixels / w
		if h < 1 {
			h = 1
		}
	}
	return w, h
}

// encode converts rect r of img to ZPixmap data in dst (resized as
// needed); rows are stride-padded. r must lie within img.
func (pf *pixfmt) encode(dst []byte, img *image.RGBA, r image.Rectangle) []byte {
	stride := pf.stride(r.Dx())
	n64 := int64(stride) * int64(r.Dy())
	if n64 <= 0 || n64 > int64(math.MaxInt) {
		return dst[:0]
	}
	n := int(n64)
	if cap(dst) < n {
		dst = make([]byte, n)
	}
	dst = dst[:n]
	pf.encodeInto(dst, stride, img, r)
	return dst
}

// encodeInto writes rect r of img (r within img) as ZPixmap rows of the
// given stride (>= pf.stride(r.Dx())) to dst, which must hold
// stride*r.Dy() bytes. Row padding bytes are zeroed.
func (pf *pixfmt) encodeInto(dst []byte, stride int, img *image.RGBA, r image.Rectangle) {
	w, h := r.Dx(), r.Dy()
	bpp := pf.bpp / 8
	for y := 0; y < h; y++ {
		row := dst[y*stride : (y+1)*stride]
		srcOff := img.PixOffset(r.Min.X, r.Min.Y+y)
		src := img.Pix[srcOff : srcOff+4*w]
		switch pf.fast {
		case 1:
			pixconv.RGBAToBGRX(row[:4*w], src)
		case 2:
			pixconv.RGBAToXRGB(row[:4*w], src)
		default:
			for x := 0; x < w; x++ {
				s := src[4*x : 4*x+4]
				p := pf.pixel(s[0], s[1], s[2])
				putPixel(row[x*bpp:x*bpp+bpp], p, bpp, pf.msbFirst)
			}
		}
		clear(row[bpp*w:])
	}
}

func putPixel(d []byte, p uint32, bpp int, msb bool) {
	if msb {
		for i := 0; i < bpp; i++ {
			d[i] = byte(p >> (8 * (bpp - 1 - i)))
		}
	} else {
		for i := 0; i < bpp; i++ {
			d[i] = byte(p >> (8 * i))
		}
	}
}

func getPixel(s []byte, bpp int, msb bool) uint32 {
	var p uint32
	if msb {
		for i := 0; i < bpp; i++ {
			p = p<<8 | uint32(s[i])
		}
	} else {
		for i := bpp - 1; i >= 0; i-- {
			p = p<<8 | uint32(s[i])
		}
	}
	return p
}

func expand(v uint32, nbits int) uint8 {
	if nbits >= 8 {
		return uint8(v >> (nbits - 8))
	}
	// Replicate high bits into low bits.
	v <<= 8 - nbits
	return uint8(v | v>>nbits)
}

// decode converts ZPixmap data of size w×h back to an opaque RGBA image.
func (pf *pixfmt) decode(data []byte, w, h int) (*image.RGBA, error) {
	if w <= 0 || h <= 0 {
		return nil, errors.New("x11: invalid image dimensions")
	}
	stride := pf.stride(w)
	need := int64(stride) * int64(h)
	if need <= 0 || int64(len(data)) < need {
		return nil, errors.New("x11: short image data")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bpp := pf.bpp / 8
	for y := 0; y < h; y++ {
		row := data[y*stride:]
		for x := 0; x < w; x++ {
			p := getPixel(row[x*bpp:], bpp, pf.msbFirst)
			o := img.PixOffset(x, y)
			img.Pix[o] = expand((p&pf.rmask)>>pf.rshift, pf.rbits)
			img.Pix[o+1] = expand((p&pf.gmask)>>pf.gshift, pf.gbits)
			img.Pix[o+2] = expand((p&pf.bmask)>>pf.bshift, pf.bbits)
			img.Pix[o+3] = 0xff
		}
	}
	return img, nil
}

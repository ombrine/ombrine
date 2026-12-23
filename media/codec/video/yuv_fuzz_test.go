package video

import (
	"encoding/binary"
	"image"
	"testing"

	"browser/media"
)

// fuzzReader hands out bytes of the fuzz input (zeros when exhausted).
type fuzzReader struct{ b []byte }

func (r *fuzzReader) u8() int {
	if len(r.b) == 0 {
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return int(v)
}

func (r *fuzzReader) i16() int { return int(int16(r.u8() | r.u8()<<8)) }

// FuzzToRGBA builds frames with arbitrary geometry, strides, bit depths,
// subsampling, colour info and plane lengths (often inconsistent), and
// destinations/rectangles anywhere, and checks the converters never panic
// and never write outside the clipped destination.
func FuzzToRGBA(f *testing.F) {
	f.Add([]byte{16, 16, 8, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 16, 0, 16, 0})
	f.Add([]byte{7, 5, 10, 1, 0, 3, 2, 9, 1, 200, 100, 50, 0, 0, 3, 0, 40, 0})
	f.Add([]byte{33, 1, 12, 0, 0, 0, 0, 0, 1, 0, 0, 0, 251, 255, 200, 0, 2, 0})
	f.Add([]byte{64, 48, 8, 1, 1, 0, 0, 2, 0, 0, 0, 0, 0, 0, 5, 0, 3, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &fuzzReader{b: data}
		w, h := r.u8()%80, r.u8()%80
		bd := r.u8() % 14
		fr := &Frame{Width: w, Height: h, BitDepth: bd, ChromaShiftX: r.u8()%4 - 1, ChromaShiftY: r.u8()%4 - 1}
		fr.YStride = w + r.u8()%8 - 2
		fr.UVStride = (w+1)/2 + r.u8()%8 - 2
		fr.Color = media.ColorInfo{Matrix: media.MatrixCoefficients(r.u8() % 16), FullRange: r.u8()&1 == 1}
		cut := r.u8() // plane shortening per plane (bits)
		seed := r.u8()
		ylen := max(fr.YStride*h, 0)
		cw, ch := w, h
		if fr.ChromaShiftX >= 0 && fr.ChromaShiftX <= 1 && fr.ChromaShiftY >= 0 && fr.ChromaShiftY <= 1 {
			cw, ch = fr.ChromaSize()
		}
		clen := max(fr.UVStride*ch, cw)
		short := func(n, bit int) int {
			if cut>>bit&1 == 1 {
				return n / 2
			}
			return n
		}
		fill := func(i int) int { return (i*131 + seed*7 + i*i) & 0xffff }
		if bd > 8 {
			mk := func(n int) []uint16 {
				p := make([]uint16, n)
				for i := range p {
					p[i] = uint16(fill(i))
					if cut&0x80 == 0 {
						p[i] &= 1<<bd - 1
					}
				}
				return p
			}
			if cut&8 == 0 {
				fr.Y16 = mk(short(ylen, 0))
			}
			if cut&16 == 0 {
				fr.U16, fr.V16 = mk(short(clen, 1)), mk(short(clen, 2))
			}
			if cut&32 != 0 {
				fr.Y = make([]byte, ylen)
			}
		} else {
			mk := func(n int) []byte {
				p := make([]byte, n)
				for i := range p {
					p[i] = byte(fill(i))
				}
				return p
			}
			if cut&8 == 0 {
				fr.Y = mk(short(ylen, 0))
			}
			if cut&16 == 0 {
				fr.U, fr.V = mk(short(clen, 1)), mk(short(clen, 2))
			}
			if cut&32 != 0 {
				fr.Y16 = make([]uint16, ylen)
			}
		}
		// Destination: a sub-image of a guarded buffer.
		big := image.NewRGBA(image.Rect(-8, -8, 120, 120))
		const guard = 0x5a
		for i := range big.Pix {
			big.Pix[i] = guard
		}
		sub := image.Rect(r.i16()%130, r.i16()%130, r.i16()%130, r.i16()%130).Canon()
		dst, _ := big.SubImage(sub).(*image.RGBA)
		if dst == nil {
			return
		}
		rect := image.Rect(r.i16()%200, r.i16()%200, r.i16()%400, r.i16()%400)
		if r.u8()&1 == 1 {
			// Occasionally a huge rectangle (clipped by dst).
			rect.Max.X += int(binary.LittleEndian.Uint16([]byte{byte(r.u8()), byte(r.u8())})) * 64
		}
		check := func(name string, clip image.Rectangle) {
			for y := big.Rect.Min.Y; y < big.Rect.Max.Y; y++ {
				for x := big.Rect.Min.X; x < big.Rect.Max.X; x++ {
					p := big.Pix[big.PixOffset(x, y):]
					if !image.Pt(x, y).In(clip) && (p[0] != guard || p[3] != guard) {
						t.Fatalf("%s wrote outside %v at (%d,%d)", name, clip, x, y)
					}
					if image.Pt(x, y).In(clip) && p[3] != guard && p[3] != 255 {
						t.Fatalf("%s: alpha %d", name, p[3])
					}
				}
			}
		}
		ToRGBA(dst, fr)
		check("ToRGBA", dst.Rect.Intersect(image.Rect(0, 0, w, h).Add(dst.Rect.Min)))
		for i := range big.Pix {
			big.Pix[i] = guard
		}
		ToRGBAScaled(dst, rect, fr)
		check("ToRGBAScaled", dst.Rect.Intersect(rect))
	})
}

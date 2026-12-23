package jbig2

import (
	"fmt"

	"browser/pdfread/ccitt"
)

// Generic region decoding procedure (T.88 6.2).

type atPixel struct{ x, y int }

// nominalAT holds the nominal adaptive template pixel positions; templates
// 1 to 3 use only the first.
var nominalAT = [4][4]atPixel{
	{{3, -1}, {-3, -1}, {2, -2}, {-2, -2}},
	{{3, -1}},
	{{2, -1}},
	{{2, -1}},
}

// sltpContext is the context used to decode the TPGDON SLTP bit (6.2.5.7).
var sltpContext = [4]int{0x9B25, 0x0795, 0x00E5, 0x0195}

// genericContextSize is the number of contexts of each template.
var genericContextSize = [4]int{1 << 16, 1 << 13, 1 << 10, 1 << 10}

type genericParams struct {
	w, h     int
	template int
	tpgdon   bool
	at       [4]atPixel
	skip     *bitmap // USESKIP when non-nil (same size as the region)
}

// genericContext computes the context of pixel (x, y) the slow way, with
// the bit layout of T.88 Figures 3-6: pixels in raster order from the
// least recent (most significant) to x-1 on the current row (bit 0), AT
// pixels keeping the bit position of their nominal location. The fast
// decoder below must agree with it.
func genericContext(b *bitmap, x, y int, t int, at *[4]atPixel) int {
	g := func(dx, dy int) int { return b.get(x+dx, y+dy) }
	a := func(i int) int { return b.get(x+at[i].x, y+at[i].y) }
	switch t {
	case 0:
		return g(-1, 0) | g(-2, 0)<<1 | g(-3, 0)<<2 | g(-4, 0)<<3 | a(0)<<4 |
			g(2, -1)<<5 | g(1, -1)<<6 | g(0, -1)<<7 | g(-1, -1)<<8 | g(-2, -1)<<9 |
			a(1)<<10 | a(2)<<11 | g(1, -2)<<12 | g(0, -2)<<13 | g(-1, -2)<<14 | a(3)<<15
	case 1:
		return g(-1, 0) | g(-2, 0)<<1 | g(-3, 0)<<2 | a(0)<<3 |
			g(2, -1)<<4 | g(1, -1)<<5 | g(0, -1)<<6 | g(-1, -1)<<7 | g(-2, -1)<<8 |
			g(2, -2)<<9 | g(1, -2)<<10 | g(0, -2)<<11 | g(-1, -2)<<12
	case 2:
		return g(-1, 0) | g(-2, 0)<<1 | a(0)<<2 |
			g(1, -1)<<3 | g(0, -1)<<4 | g(-1, -1)<<5 | g(-2, -1)<<6 |
			g(1, -2)<<7 | g(0, -2)<<8 | g(-1, -2)<<9
	default:
		return g(-1, 0) | g(-2, 0)<<1 | g(-3, 0)<<2 | g(-4, 0)<<3 | a(0)<<4 |
			g(1, -1)<<5 | g(0, -1)<<6 | g(-1, -1)<<7 | g(-2, -1)<<8 | g(-3, -1)<<9
	}
}

func pixAt(r []byte, x, w int) int {
	if r == nil || x >= w {
		return 0
	}
	return int(r[x>>3]>>(7-uint(x&7))) & 1
}

// decodeGenericArith decodes p.w x p.h pixels into out (which must be
// zeroed and of that size) with the MQ decoder m and contexts cx.
func decodeGenericArith(m *mq, cx []byte, p *genericParams, out *bitmap) {
	w, h, t := p.w, p.h, p.template
	def := true
	n := 1
	if t == 0 {
		n = 4
	}
	for i := 0; i < n; i++ {
		if p.at[i] != nominalAT[t][i] {
			def = false
		}
	}
	if def && p.skip == nil {
		decodeGenericNominal(m, cx, p, out)
		return
	}
	at := &p.at
	ltp := 0
	for y := 0; y < h; y++ {
		row := out.row(y)
		if p.tpgdon {
			ltp ^= m.decode(cx, sltpContext[t])
			if ltp != 0 {
				if y > 0 {
					copy(row, out.row(y-1))
				}
				continue
			}
		}
		var r1, r2 []byte
		if y >= 1 {
			r1 = out.row(y - 1)
		}
		if y >= 2 {
			r2 = out.row(y - 2)
		}
		// Rows holding the AT pixels (nil outside the bitmap).
		var ar [4][]byte
		for i := 0; i < n; i++ {
			if ay := y + at[i].y; ay >= 0 && ay < h {
				ar[i] = out.row(ay)
			}
		}
		// Rolling windows over rows y-2 (w2), y-1 (w1) and y (w0); see
		// genericContext for the bit layout.
		var w2, w1, w0 int
		var e2, e1, m2, m1, m0 int // window right edges (relative to x) and masks
		switch t {
		case 0:
			e2, e1, m2, m1, m0 = 2, 3, 31, 127, 15
		case 1:
			e2, e1, m2, m1, m0 = 2, 3, 15, 63, 7
		case 2:
			e2, e1, m2, m1, m0 = 1, 2, 7, 31, 3
		default:
			e2, e1, m2, m1, m0 = 0, 2, 0, 63, 15
		}
		if m2 != 0 {
			for i := 0; i <= e2; i++ {
				w2 = w2<<1 | pixAt(r2, i, w)
			}
		}
		for i := 0; i <= e1; i++ {
			w1 = w1<<1 | pixAt(r1, i, w)
		}
		for x := 0; x < w; x++ {
			var ctx int
			switch t {
			case 0:
				if def {
					ctx = w2<<11 | w1<<4 | w0
				} else {
					ctx = (w2>>1&7)<<12 | (w1>>1&31)<<5 | w0 |
						atPix(ar[0], x+at[0].x, w)<<4 | atPix(ar[1], x+at[1].x, w)<<10 |
						atPix(ar[2], x+at[2].x, w)<<11 | atPix(ar[3], x+at[3].x, w)<<15
				}
			case 1:
				if def {
					ctx = w2<<9 | w1<<3 | w0
				} else {
					ctx = w2<<9 | (w1>>1)<<4 | atPix(ar[0], x+at[0].x, w)<<3 | w0
				}
			case 2:
				if def {
					ctx = w2<<7 | w1<<2 | w0
				} else {
					ctx = w2<<7 | (w1>>1)<<3 | atPix(ar[0], x+at[0].x, w)<<2 | w0
				}
			default:
				if def {
					ctx = w1<<4 | w0
				} else {
					ctx = (w1>>1)<<5 | atPix(ar[0], x+at[0].x, w)<<4 | w0
				}
			}
			pix := 0
			if p.skip == nil || p.skip.get(x, y) == 0 {
				// Inlined MQ fast path: MPS without renormalisation.
				st := cx[ctx]
				qe := qeByState[st]
				if a := m.a - qe; a&0x8000 != 0 && m.c>>16 >= qe {
					m.c -= qe << 16
					m.a = a
					pix = int(st & 1)
				} else {
					pix = m.decode(cx, ctx)
				}
				if pix != 0 {
					row[x>>3] |= 0x80 >> uint(x&7)
				}
			}
			w0 = (w0<<1 | pix) & m0
			w1 = (w1<<1 | pixAt(r1, x+1+e1, w)) & m1
			if m2 != 0 {
				w2 = (w2<<1 | pixAt(r2, x+1+e2, w)) & m2
			}
		}
	}
}

// atPix is pixel x of row r (nil for a row outside the bitmap), 0 when x
// is outside [0, w).
func atPix(r []byte, x, w int) int {
	if uint(x) >= uint(w) || r == nil {
		return 0
	}
	return int(r[x>>3]>>(7-uint(x&7))) & 1
}

func byteAt(r []byte, i int) uint32 {
	if i < len(r) {
		return uint32(r[i])
	}
	return 0
}

// decodeGenericNominal is decodeGenericArith for nominal AT pixels and no
// skip bitmap: the context is w2<<s2 | w1<<s1 | w0 for windows over rows
// y-2, y-1 and y, and output pixels are produced a byte at a time with the
// rows above prefetched 16 bits at a time. Unused row padding bits are
// zero, so reading past the width yields zeros. (Generalising it to custom
// AT pixels measured slower than decodeGenericArith's per-pixel path.)
func decodeGenericNominal(m *mq, cx []byte, p *genericParams, out *bitmap) {
	w, h, t := p.w, p.h, p.template
	var e2, e1, m2, m1, m0, s2, s1 int
	switch t {
	case 0:
		e2, e1, m2, m1, m0, s2, s1 = 2, 3, 31, 127, 15, 11, 4
	case 1:
		e2, e1, m2, m1, m0, s2, s1 = 2, 3, 15, 63, 7, 9, 3
	case 2:
		e2, e1, m2, m1, m0, s2, s1 = 1, 2, 7, 31, 3, 7, 2
	default:
		e2, e1, m2, m1, m0, s2, s1 = 0, 2, 0, 63, 15, 0, 4
	}
	sltp := sltpContext[t]
	ltp := 0
	for y := 0; y < h; y++ {
		row := out.row(y)
		if p.tpgdon {
			ltp ^= m.decode(cx, sltp)
			if ltp != 0 {
				if y > 0 {
					copy(row, out.row(y-1))
				}
				continue
			}
		}
		var r1, r2 []byte
		if y >= 1 {
			r1 = out.row(y - 1)
		}
		if y >= 2 && m2 != 0 {
			r2 = out.row(y - 2)
		}
		var w2, w1, w0 int
		for i := 0; i <= e2 && m2 != 0; i++ {
			w2 = w2<<1 | pixAt(r2, i, w)
		}
		for i := 0; i <= e1; i++ {
			w1 = w1<<1 | pixAt(r1, i, w)
		}
		for xb := 0; xb < len(row); xb++ {
			l1 := byteAt(r1, xb)<<8 | byteAt(r1, xb+1)
			l2 := byteAt(r2, xb)<<8 | byteAt(r2, xb+1)
			n := w - 8*xb
			if n > 8 {
				n = 8
			}
			var ob byte
			for k := 0; k < n; k++ {
				ctx := w2<<s2 | w1<<s1 | w0
				// Inlined MQ fast path: MPS without renormalisation.
				st := cx[ctx]
				qe := qeByState[st]
				var pix int
				if a := m.a - qe; a&0x8000 != 0 && m.c>>16 >= qe {
					m.c -= qe << 16
					m.a = a
					pix = int(st & 1)
				} else {
					pix = m.decode(cx, ctx)
				}
				ob |= byte(pix) << uint(7-k)
				w0 = (w0<<1 | pix) & m0
				w1 = (w1<<1 | int(l1>>uint(14-k-e1))&1) & m1
				w2 = (w2<<1 | int(l2>>uint(14-k-e2))&1) & m2
			}
			row[xb] = ob
		}
	}
}

// decodeMMR decodes an MMR-coded bitmap and returns it with the number of
// bytes consumed.
func (d *decoder) decodeMMR(data []byte, w, h int) (*bitmap, int, error) {
	b, err := d.alloc(w, h)
	if err != nil {
		return nil, 0, err
	}
	if w == 0 || h == 0 {
		return b, 0, nil
	}
	bits, n, err := ccitt.DecodeMMR(data, w, h)
	if len(bits) == len(b.data) {
		copy(b.data, bits)
	} else if err == nil {
		err = fmt.Errorf("%w: MMR bitmap size mismatch", ErrFormat)
	}
	if err != nil {
		err = fmt.Errorf("%w: MMR: %v", ErrFormat, err)
	}
	return b, n, err
}

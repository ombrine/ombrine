package jbig2

// Generic refinement region decoding procedure (T.88 6.3).

type refineParams struct {
	w, h     int
	template int
	ref      *bitmap
	dx, dy   int // GRREFERENCEDX/DY
	tpgron   bool
	at       [2]atPixel // [0] in the refined bitmap, [1] in the reference
}

// refineContextSize is the number of contexts of each refinement template.
var refineContextSize = [2]int{1 << 13, 1 << 10}

// refineSLTP is the context of the TPGRON SLTP bit (T.88 Figures 14 and
// 15) in the bit layout of refineContext: reference pixel (0,0) for
// template 0, reference pixel (1,0) for template 1. These agree with
// jbig2dec (checked through Ghostscript); poppler's TPGRON differs.
var refineSLTP = [2]int{0x100, 0x40}

// refineContext computes the context of pixel (x, y). Bit layout: bits for
// the refined bitmap in the low bits, then the reference, each in reverse
// raster order (the standard's numbering); AT pixels keep the position of
// their nominal location (-1,-1).
func refineContext(b *bitmap, p *refineParams, x, y int) int {
	c := func(dx, dy int) int { return b.get(x+dx, y+dy) }
	rx, ry := x-p.dx, y-p.dy
	r := func(dx, dy int) int { return p.ref.get(rx+dx, ry+dy) }
	if p.template == 0 {
		return c(-1, 0) | c(1, -1)<<1 | c(0, -1)<<2 | c(p.at[0].x, p.at[0].y)<<3 |
			r(1, 1)<<4 | r(0, 1)<<5 | r(-1, 1)<<6 | r(1, 0)<<7 | r(0, 0)<<8 |
			r(-1, 0)<<9 | r(1, -1)<<10 | r(0, -1)<<11 | r(p.at[1].x, p.at[1].y)<<12
	}
	return c(-1, 0) | c(1, -1)<<1 | c(0, -1)<<2 | c(-1, -1)<<3 |
		r(1, 1)<<4 | r(0, 1)<<5 | r(1, 0)<<6 | r(0, 0)<<7 | r(-1, 0)<<8 | r(0, -1)<<9
}

// decodeRefine decodes the refinement into out (zeroed, p.w x p.h).
func decodeRefine(m *mq, cx []byte, p *refineParams, out *bitmap) {
	ltp := 0
	for y := 0; y < p.h; y++ {
		if p.tpgron {
			ltp ^= m.decode(cx, refineSLTP[p.template])
		}
		ry := y - p.dy
		for x := 0; x < p.w; x++ {
			if ltp != 0 {
				// TPGRON typical prediction: copy the reference pixel
				// when its 3x3 neighbourhood is uniform.
				rx := x - p.dx
				v := p.ref.get(rx, ry)
				uniform := true
				for j := -1; j <= 1 && uniform; j++ {
					for i := -1; i <= 1; i++ {
						if p.ref.get(rx+i, ry+j) != v {
							uniform = false
							break
						}
					}
				}
				if uniform {
					if v != 0 {
						out.set(x, y)
					}
					continue
				}
			}
			if m.decode(cx, refineContext(out, p, x, y)) != 0 {
				out.set(x, y)
			}
		}
	}
}

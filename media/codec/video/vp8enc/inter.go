package vp8enc

// Inter prediction (RFC 6386 section 14), bit-exact with the decoder
// (media/codec/video/vp8/inter.go, mc.go; libvpx reconinter.c,
// filter.c). Reference planes carry a replicated border (libvpx's
// extended frame borders); a block whose filter footprint leaves the
// border is built from an edge-replicated window instead, which gives the
// same pixels.

// plane is one picture plane with a border: pixel (x, y) of the
// macroblock-aligned w x h area is pix[origin+y*stride+x], for
// -border <= x < w+border (same for y).
type plane struct {
	pix    []byte
	stride int
	origin int
	w, h   int
	border int
}

func (p *plane) off(x, y int) int { return p.origin + y*p.stride + x }

// extend replicates the edge pixels of the w x h area into the border.
func (p *plane) extend() {
	b := p.border
	for y := 0; y < p.h; y++ {
		o := p.off(0, y)
		row := p.pix[o-b : o+p.w+b]
		l, r := row[b], row[b+p.w-1]
		for i := 0; i < b; i++ {
			row[i] = l
			row[b+p.w+i] = r
		}
	}
	top := p.pix[p.off(-b, 0) : p.off(-b, 0)+p.w+2*b]
	bot := p.pix[p.off(-b, p.h-1) : p.off(-b, p.h-1)+p.w+2*b]
	for y := 1; y <= b; y++ {
		copy(p.pix[p.off(-b, -y):p.off(-b, -y)+p.w+2*b], top)
		copy(p.pix[p.off(-b, p.h-1+y):p.off(-b, p.h-1+y)+p.w+2*b], bot)
	}
}

// predScratch is per-goroutine scratch for edge emulation and filtering.
type predScratch struct {
	edge [21 * 21]byte
	tmp  [21 * 16]byte
}

func pix(v int32) byte { return byte(max(0, min(255, v))) }

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// predictInter writes the w x h prediction at integer position (x, y)
// with 1/8 fractional offsets (fx, fy) from ref into dst.
func predictInter(s *predScratch, dst []byte, doff, dstride int, ref *plane, x, y, fx, fy, w, h int) {
	src := ref.pix
	sstride := ref.stride
	var soff int
	b := ref.border
	if x-2 >= -b && y-2 >= -b && x+w+3 <= ref.w+b && y+h+3 <= ref.h+b {
		soff = ref.off(x, y)
	} else {
		ew := w + 5
		for j := 0; j < h+5; j++ {
			yy := clampInt(y-2+j, 0, ref.h-1)
			o := ref.off(0, yy)
			row := ref.pix[o : o+ref.w]
			e := s.edge[j*ew : j*ew+ew]
			for i := range e {
				e[i] = row[clampInt(x-2+i, 0, ref.w-1)]
			}
		}
		src = s.edge[:]
		sstride = ew
		soff = 2*ew + 2
	}
	if fx == 0 && fy == 0 {
		for j := 0; j < h; j++ {
			copy(dst[doff+j*dstride:doff+j*dstride+w], src[soff+j*sstride:soff+j*sstride+w])
		}
		return
	}
	switch {
	case fy == 0:
		sixtapHFns[fx](dst, doff, dstride, src, soff, sstride, w, h)
	case fx == 0:
		sixtapVFns[fy](dst, doff, dstride, src, soff, sstride, w, h)
	default:
		tmp := s.tmp[:(h+5)*w]
		sixtapHFns[fx](tmp, 0, w, src, soff-2*sstride, sstride, w, h+5)
		sixtapVFns[fy](dst, doff, dstride, tmp, 2*w, w, w, h)
	}
}

// chromaMV derives the chroma vector of a whole-macroblock luma vector
// (decoder predictInterMB: round away from zero, halve, version 0 keeps
// full 1/8 precision).
func chromaMV(m mv) mv {
	ur := int(m.row)
	uc := int(m.col)
	ur += 1 | (ur >> 31)
	uc += 1 | (uc >> 31)
	return mv{row: int16(ur / 2), col: int16(uc / 2)}
}

// predictInterMB writes the luma and chroma prediction of a 16x16
// inter macroblock at (r, c) into dst at the macroblock's position.
func predictInterMB(s *predScratch, ref *frame, m mv, r, c int, dst *frame) {
	x0, y0 := c*16, r*16
	predictInter(s, dst.y.pix, dst.y.off(x0, y0), dst.y.stride, &ref.y, x0+int(m.col>>3), y0+int(m.row>>3), int(m.col&7), int(m.row&7), 16, 16)
	um := chromaMV(m)
	cx, cy := x0>>1+int(um.col>>3), y0>>1+int(um.row>>3)
	uo := dst.u.off(x0>>1, y0>>1)
	predictInter(s, dst.u.pix, uo, dst.u.stride, &ref.u, cx, cy, int(um.col&7), int(um.row&7), 8, 8)
	predictInter(s, dst.v.pix, uo, dst.v.stride, &ref.v, cx, cy, int(um.col&7), int(um.row&7), 8, 8)
}

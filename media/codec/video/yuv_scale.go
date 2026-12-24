package video

import (
	"encoding/binary"
	"image"
)

// Scaled conversion (ToRGBAScaled). Separable filtering straight from the
// YUV planes: for each destination row a vertical pass blends the needed
// source rows (luma and, at chroma resolution, U and V) into row buffers
// with 4 extra fractional bits, a horizontal pass filters those into
// destination-resolution Y, U, V rows, and the shared kernel converts.
//
// Sample-centre mapping: destination pixel o of an axis with dlen pixels
// covers the luma interval [o, o+1) * llen/dlen; its centre maps to luma
// position (o + 0.5) * llen/dlen - 0.5 (in sample indices). Chroma
// positions follow the siting of ToRGBA: horizontally (subsampled)
// chroma sample i is centred on luma column 2i, vertically (4:2:0) between
// rows 2j and 2j+1. Per axis, bilinear (2 taps) is used when dlen*2 >=
// llen, otherwise an area (box) filter whose weights are the exact overlap
// of the destination pixel with each source sample. Edges replicate.
// Weights are 12-bit and sum exactly to 4096, so at 1:1 the result equals
// ToRGBA (which ToRGBAScaled then uses directly).

// filter holds per-output-sample contributions for one axis: output o
// reads taps source samples from start[o] with weights w[o*taps:].
type filter struct {
	taps  int
	start []int32
	w     []int16
}

// build computes the filter for outputs [o0, o1) of an axis of dlen
// destination pixels covering a luma axis of llen samples; the source has
// n samples at chroma shift sh (0 for luma); cosite means a subsampled
// axis whose samples are co-sited with even luma samples (else centred).
func (ft *filter) build(n, llen, dlen, o0, o1 int, sh uint, cosite, box bool) {
	cnt := o1 - o0
	taps := 2
	if box {
		taps = (llen+(dlen<<sh)-1)/(dlen<<sh) + 2
	}
	taps = min(taps, n)
	ft.taps = taps
	if cap(ft.start) < cnt {
		ft.start = make([]int32, cnt)
	}
	ft.start = ft.start[:cnt]
	if cap(ft.w) < cnt*taps {
		ft.w = make([]int16, cnt*taps)
	}
	ft.w = ft.w[:cnt*taps]
	clear(ft.w)
	var off int64
	if cosite && sh == 1 {
		off = 1 << 15
	}
	ll, dl := int64(llen), int64(dlen)
	pos := func(o int) int64 { // interval edge in source units, 16.16
		return ((int64(o)*ll<<16)/dl + off) >> sh
	}
	last := n - 1
	for k := 0; k < cnt; k++ {
		o := o0 + k
		lo, hi := pos(o), pos(o+1)
		ws := ft.w[k*taps : k*taps+taps]
		if taps == 1 {
			ft.start[k] = 0
			ws[0] = wOne
			continue
		}
		if !box || hi <= lo {
			p := (lo + hi - 1<<16) >> 1
			i0 := int(p >> 16)
			w1 := int((p&0xffff + 8) >> 4)
			a := min(max(i0, 0), last)
			b := min(max(i0+1, 0), last)
			st := min(a, n-taps)
			ft.start[k] = int32(st)
			add(ws, a-st, wOne-w1)
			add(ws, b-st, w1)
			continue
		}
		total := hi - lo
		k0, k1 := int(lo>>16), int((hi-1)>>16)
		st := min(min(max(k0, 0), last), n-taps)
		ft.start[k] = int32(st)
		var cum, prev int64
		for i := k0; i <= k1; i++ {
			ov := min(hi, int64(i+1)<<16) - max(lo, int64(i)<<16)
			cum += ov
			r := (cum*wOne + total/2) / total
			add(ws, min(max(i, 0), last)-st, int(r-prev))
			prev = r
		}
	}
}

// add accumulates w at ws[j], ignoring out-of-window indices (cannot
// happen by construction; kept so no input can make it index out of range).
func add(ws []int16, j, w int) {
	if uint(j) < uint(len(ws)) {
		ws[j] += int16(w)
	}
}

func (ft *filter) span() (lo, hi int) {
	if len(ft.start) == 0 {
		return 0, 0
	}
	return int(ft.start[0]), int(ft.start[len(ft.start)-1]) + ft.taps
}

func toRGBAScaled(dst *image.RGBA, r image.Rectangle, f *Frame) {
	if !rgbaOK(dst) || r.Empty() {
		return
	}
	rw, rh := r.Dx(), r.Dy()
	if rw <= 0 || rh <= 0 || rw > maxRect || rh > maxRect {
		return
	}
	clip := r.Intersect(dst.Rect)
	if clip.Empty() {
		return
	}
	var s yuvSrc
	if !s.init(f) {
		return
	}
	if rw == s.w && rh == s.h {
		s.convert1to1(dst, r.Min, clip)
		return
	}
	s.scale(dst, r, clip)
}

// scale is the filtering path of ToRGBAScaled (also used by tests at 1:1).
func (s *yuvSrc) scale(dst *image.RGBA, r, clip image.Rectangle) {
	rw, rh := r.Dx(), r.Dy()
	ox0, ox1 := clip.Min.X-r.Min.X, clip.Max.X-r.Min.X
	oy0, oy1 := clip.Min.Y-r.Min.Y, clip.Max.Y-r.Min.Y
	boxX, boxY := rw*2 < s.w, rh*2 < s.h
	fb := bufPool.Get().(*yuvBufs)
	defer bufPool.Put(fb)
	fb.fh.build(s.w, s.w, rw, ox0, ox1, 0, false, boxX)
	fb.fv.build(s.h, s.h, rh, oy0, oy1, 0, false, boxY)
	if !s.mono {
		fb.fch.build(s.cw, s.w, rw, ox0, ox1, s.sx, true, boxX)
		fb.fcv.build(s.ch, s.h, rh, oy0, oy1, s.sy, false, boxY)
	} else {
		fb.fch.start, fb.fcv.start = fb.fch.start[:0], fb.fcv.start[:0]
	}
	fb.ents = fb.ents[:0]
	if !s.mono && !s.c.gen && fb.fh.taps == 2 && fb.fch.taps == 2 {
		// Bilinear both ways horizontally: fused horizontal pass + kernel.
		xl0, _ := fb.fh.span()
		xc0, _ := fb.fch.span()
		n := ox1 - ox0
		if cap(fb.ents) < n {
			fb.ents = make([]hent, n)
		}
		fb.ents = fb.ents[:n]
		for o := range fb.ents {
			fb.ents[o] = hent{
				li: fb.fh.start[o] - int32(xl0), lw: int32(fb.fh.w[2*o+1]),
				ci: fb.fch.start[o] - int32(xc0), cw: int32(fb.fch.w[2*o+1]),
			}
		}
	}
	j := scaleJob{s: *s, dst: dst, org: clip.Min, ox0: ox0, ox1: ox1, oy0: oy0, f: fb}
	if (oy1-oy0)*(ox1-ox0) < parallelMinPixels {
		j.rows(oy0, oy1)
		return
	}
	jp := new(scaleJob)
	*jp = j
	parallelRows(oy0, oy1, ox1-ox0, jp.rows)
}

type scaleJob struct {
	s             yuvSrc
	dst           *image.RGBA
	org           image.Point // destination pixel of output (ox0, oy0)
	ox0, ox1, oy0 int
	f             *yuvBufs // filters (read-only here)
}

func (j *scaleJob) rows(a, b int) {
	s := &j.s
	bufs := bufPool.Get().(*yuvBufs)
	defer bufPool.Put(bufs)
	n := j.ox1 - j.ox0
	xl0, xl1 := j.f.fh.span()
	xc0, xc1 := j.f.fch.span()
	vY := growU16(bufs.u[0], xl1-xl0)
	vU := growU16(bufs.u[1], xc1-xc0)
	vV := growU16(bufs.u[2], xc1-xc0)
	qY := growU16(bufs.u[3], n)
	qU := growU16(bufs.u[4], n)
	qV := growU16(bufs.u[5], n)
	vUV := growU16(bufs.u[6], 2*(xc1-xc0))
	bufs.u[6] = vUV
	acc := growI32(bufs.acc, max(xl1-xl0, xc1-xc0))
	bufs.u[0], bufs.u[1], bufs.u[2], bufs.u[3], bufs.u[4], bufs.u[5], bufs.acc = vY, vU, vV, qY, qU, qV, acc
	c := s.c // inputs carry baseFrac fractional bits
	c.maxY = s.maxv << baseFrac
	fv, fcv := &j.f.fv, &j.f.fcv
	for oy := a; oy < b; oy++ {
		k := oy - j.oy0
		off := j.dst.PixOffset(j.org.X, j.org.Y+k)
		d := j.dst.Pix[off : off+4*n]
		st, w := int(fv.start[k]), fv.w[k*fv.taps:(k+1)*fv.taps]
		if s.hi {
			vpass(vY, s.y16, s.ys, xl0, st, w, acc, s.maxv)
		} else {
			vpass(vY, s.y8, s.ys, xl0, st, w, acc, 255)
		}
		if len(j.f.ents) > 0 {
			st, w = int(fcv.start[k]), fcv.w[k*fcv.taps:(k+1)*fcv.taps]
			if s.hi {
				vpassUV(vUV, vU, vV, s.u16, s.v16, s.cs, xc0, st, w, acc, s.maxv)
			} else {
				vpassUV(vUV, vU, vV, s.u8, s.v8, s.cs, xc0, st, w, acc, 255)
			}
			hconvBilinear(d, vY, vUV, j.f.ents, &c)
			continue
		}
		hpass(qY, vY, &j.f.fh, xl0)
		if s.mono {
			rowMono(d, qY, &c)
			continue
		}
		st, w = int(fcv.start[k]), fcv.w[k*fcv.taps:(k+1)*fcv.taps]
		if s.hi {
			vpass(vU, s.u16, s.cs, xc0, st, w, acc, s.maxv)
			vpass(vV, s.v16, s.cs, xc0, st, w, acc, s.maxv)
		} else {
			vpass(vU, s.u8, s.cs, xc0, st, w, acc, 255)
			vpass(vV, s.v8, s.cs, xc0, st, w, acc, 255)
		}
		hpass(qU, vU, &j.f.fch, xc0)
		hpass(qV, vV, &j.f.fch, xc0)
		if c.gen {
			rowGen(d, qY, qU, qV, &c)
		} else {
			rowFull(d, qY, qU, qV, &c)
		}
	}
}

// vpass blends source rows start..start+len(w)-1 of plane p (columns
// x0..x0+len(dst)-1) with weights w into dst at 4 fractional bits.
func vpass[T uint8 | uint16](dst []uint16, p []T, stride, x0, start int, w []int16, acc []int32, maxv int) {
	n := len(dst)
	switch len(w) {
	case 1:
		r := p[start*stride+x0:][:n]
		for i := range dst {
			dst[i] = uint16(ld(r[i], maxv) << baseFrac)
		}
		return
	case 2:
		if vpassSIMD(dst, p, stride, x0, start, w, maxv) { // yuv_simd_amd64.go
			return
		}
		r0 := p[start*stride+x0:][:n]
		r1 := p[(start+1)*stride+x0:][:n]
		w0, w1 := int(w[0]), int(w[1])
		if w1 == 0 {
			for i := range dst {
				dst[i] = uint16(ld(r0[i], maxv) << baseFrac)
			}
			return
		}
		for i := range dst {
			dst[i] = uint16((w0*ld(r0[i], maxv) + w1*ld(r1[i], maxv) + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
		}
		return
	}
	if vpassMultiSIMD(dst, p, stride, x0, start, w, maxv) { // yuv_simd_amd64.go
		return
	}
	acc = acc[:n]
	clear(acc)
	for t, wt := range w {
		if wt == 0 {
			continue
		}
		r := p[(start+t)*stride+x0:][:n]
		wi := int32(wt)
		for i := range acc {
			acc[i] += wi * int32(ld(r[i], maxv))
		}
	}
	for i := range dst {
		dst[i] = uint16((acc[i] + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
	}
}

// vpassUV is vpass for U and V together, writing them interleaved into
// dst (2 per column); tu and tv are scratch rows for the multi-tap case.
func vpassUV[T uint8 | uint16](dst, tu, tv []uint16, pu, pv []T, stride, x0, start int, w []int16, acc []int32, maxv int) {
	n := len(dst) / 2
	if len(w) == 2 && w[1] != 0 {
		if vpassUVSIMD(dst, pu, pv, stride, x0, start, w, maxv) { // yuv_simd_amd64.go
			return
		}
		u0 := pu[start*stride+x0:][:n]
		u1 := pu[(start+1)*stride+x0:][:n]
		v0 := pv[start*stride+x0:][:n]
		v1 := pv[(start+1)*stride+x0:][:n]
		w0, w1 := int(w[0]), int(w[1])
		const rnd = 1 << (wBits - baseFrac - 1)
		for i := 0; i < n; i++ {
			dd := dst[2*i : 2*i+2]
			dd[0] = uint16((w0*ld(u0[i], maxv) + w1*ld(u1[i], maxv) + rnd) >> (wBits - baseFrac))
			dd[1] = uint16((w0*ld(v0[i], maxv) + w1*ld(v1[i], maxv) + rnd) >> (wBits - baseFrac))
		}
		return
	}
	tu, tv = tu[:n], tv[:n]
	vpass(tu, pu, stride, x0, start, w, acc, maxv)
	vpass(tv, pv, stride, x0, start, w, acc, maxv)
	for i := 0; i < n; i++ {
		dd := dst[2*i : 2*i+2]
		dd[0], dd[1] = tu[i], tv[i]
	}
}

// hpass filters src (source columns base..) into dst with ft.
func hpass(dst, src []uint16, ft *filter, base int) {
	taps := ft.taps
	st := ft.start[:len(dst)]
	w := ft.w[:len(dst)*taps]
	const half = 1 << (wBits - 1)
	switch taps {
	case 1:
		for o := range dst {
			dst[o] = src[int(st[o])-base]
		}
	case 2:
		for o := range dst {
			s := src[int(st[o])-base:][:2]
			ww := w[2*o : 2*o+2]
			dst[o] = uint16((int(ww[0])*int(s[0]) + int(ww[1])*int(s[1]) + half) >> wBits)
		}
	default:
		for o := range dst {
			s := src[int(st[o])-base:][:taps]
			ww := w[o*taps : o*taps+taps]
			sum := half
			for t, x := range s {
				sum += int(ww[t]) * int(x)
			}
			dst[o] = uint16(sum >> wBits)
		}
	}
}

// hent is the horizontal bilinear contribution of one output pixel: luma
// samples li, li+1 (relative to the vertical-pass row) with weight lw on
// the second, chroma likewise.
type hent struct{ li, lw, ci, cw int32 }

// hconvBilinear interpolates Y, U, V horizontally (rounded to 4 fractional
// bits exactly like hpass) and converts, in one loop.
// vUV holds U and V interleaved (vpassUV), which keeps the loop within
// the register budget.
func hconvBilinear(d []byte, vY, vUV []uint16, ents []hent, c *coefs) {
	cy, crv, cgu, cgv, cbu := c.cy, c.crv, c.cgu, c.cgv, c.cbu
	kr, kg, kb, a := c.kr, c.kg, c.kb, c.alpha
	if hconvBilinearSIMD(d, vY, vUV, ents, c) { // yuv_simd_amd64.go
		return
	}
	const half = 1 << (wBits - 1)
	d = d[:4*len(ents)]
	for o, e := range ents {
		li, ci := int(e.li), 2*int(e.ci)
		y1, y0 := int(vY[li+1]), int(vY[li])
		v1, u1, v0, u0 := int(vUV[ci+3]), int(vUV[ci+2]), int(vUV[ci+1]), int(vUV[ci])
		y := (y0<<wBits + int(e.lw)*(y1-y0) + half) >> wBits
		u := (u0<<wBits + int(e.cw)*(u1-u0) + half) >> wBits
		v := (v0<<wBits + int(e.cw)*(v1-v0) + half) >> wBits
		binary.LittleEndian.PutUint32(d[4*o:4*o+4], pack(cy*y, crv*v+kr, kg-cgu*u-cgv*v, cbu*u+kb, a))
	}
}

// Derived from libwebp, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// In-loop deblocking filter (RFC 6386 section 15), bit-exact with libwebp.

func abs0(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// sclip1 clamps to [-128, 127]; sclip2 clamps to [-16, 15].
func sclip1(v int) int {
	if v < -128 {
		return -128
	}
	if v > 127 {
		return 127
	}
	return v
}

func sclip2(v int) int {
	if v < -16 {
		return -16
	}
	if v > 15 {
		return 15
	}
	return v
}

func doFilter2(p []byte, i, step int) {
	p1, p0, q0, q1 := int(p[i-2*step]), int(p[i-step]), int(p[i]), int(p[i+step])
	a := 3*(q0-p0) + sclip1(p1-q1)
	a1 := sclip2((a + 4) >> 3)
	a2 := sclip2((a + 3) >> 3)
	p[i-step] = clip8(p0 + a2)
	p[i] = clip8(q0 - a1)
}

func doFilter4(p []byte, i, step int) {
	p1, p0, q0, q1 := int(p[i-2*step]), int(p[i-step]), int(p[i]), int(p[i+step])
	a := 3 * (q0 - p0)
	a1 := sclip2((a + 4) >> 3)
	a2 := sclip2((a + 3) >> 3)
	a3 := (a1 + 1) >> 1
	p[i-2*step] = clip8(p1 + a3)
	p[i-step] = clip8(p0 + a2)
	p[i] = clip8(q0 - a1)
	p[i+step] = clip8(q1 - a3)
}

func doFilter6(p []byte, i, step int) {
	p2, p1, p0 := int(p[i-3*step]), int(p[i-2*step]), int(p[i-step])
	q0, q1, q2 := int(p[i]), int(p[i+step]), int(p[i+2*step])
	a := sclip1(3*(q0-p0) + sclip1(p1-q1))
	a1 := (27*a + 63) >> 7
	a2 := (18*a + 63) >> 7
	a3 := (9*a + 63) >> 7
	p[i-3*step] = clip8(p2 + a3)
	p[i-2*step] = clip8(p1 + a2)
	p[i-step] = clip8(p0 + a1)
	p[i] = clip8(q0 - a1)
	p[i+step] = clip8(q1 - a2)
	p[i+2*step] = clip8(q2 - a3)
}

func hev(p []byte, i, step, thresh int) bool {
	p1, p0, q0, q1 := int(p[i-2*step]), int(p[i-step]), int(p[i]), int(p[i+step])
	return abs0(p1-p0) > thresh || abs0(q1-q0) > thresh
}

func needsFilter(p []byte, i, step, t int) bool {
	p1, p0, q0, q1 := int(p[i-2*step]), int(p[i-step]), int(p[i]), int(p[i+step])
	return 4*abs0(p0-q0)+abs0(p1-q1) <= t
}

func needsFilter2(p []byte, i, step, t, it int) bool {
	p3, p2, p1, p0 := int(p[i-4*step]), int(p[i-3*step]), int(p[i-2*step]), int(p[i-step])
	q0, q1, q2, q3 := int(p[i]), int(p[i+step]), int(p[i+2*step]), int(p[i+3*step])
	if 4*abs0(p0-q0)+abs0(p1-q1) > t {
		return false
	}
	return abs0(p3-p2) <= it && abs0(p2-p1) <= it && abs0(p1-p0) <= it &&
		abs0(q3-q2) <= it && abs0(q2-q1) <= it && abs0(q1-q0) <= it
}

// simpleFilter filters 16 pixels across an edge: hstride steps across the
// edge, vstride along it.
func simpleFilter(p []byte, i, hstride, vstride, thresh int) {
	t2 := 2*thresh + 1
	for k := 0; k < 16; k++ {
		if needsFilter(p, i, hstride, t2) {
			doFilter2(p, i, hstride)
		}
		i += vstride
	}
}

func filterLoop26(p []byte, i, hstride, vstride, size, thresh, ithresh, hevThresh int) {
	t2 := 2*thresh + 1
	for ; size > 0; size-- {
		if needsFilter2(p, i, hstride, t2, ithresh) {
			if hev(p, i, hstride, hevThresh) {
				doFilter2(p, i, hstride)
			} else {
				doFilter6(p, i, hstride)
			}
		}
		i += vstride
	}
}

func filterLoop24(p []byte, i, hstride, vstride, size, thresh, ithresh, hevThresh int) {
	t2 := 2*thresh + 1
	for ; size > 0; size-- {
		if needsFilter2(p, i, hstride, t2, ithresh) {
			if hev(p, i, hstride, hevThresh) {
				doFilter2(p, i, hstride)
			} else {
				doFilter4(p, i, hstride)
			}
		}
		i += vstride
	}
}

func (d *decoder) doFilter(mbx, mby int) {
	fi := d.finfo[mby*d.mbW+mbx]
	limit := int(fi.limit)
	if limit == 0 {
		return
	}
	f := d.f
	ys := f.YStride
	y := f.Y
	yi := mby*16*ys + mbx*16
	ilevel := int(fi.ilevel)
	if d.filterType == 1 {
		if mbx > 0 {
			simpleFilter(y, yi, 1, ys, limit+4)
		}
		if fi.inner {
			for k := 1; k <= 3; k++ {
				simpleFilter(y, yi+4*k, 1, ys, limit)
			}
		}
		if mby > 0 {
			simpleFilter(y, yi, ys, 1, limit+4)
		}
		if fi.inner {
			for k := 1; k <= 3; k++ {
				simpleFilter(y, yi+4*k*ys, ys, 1, limit)
			}
		}
		return
	}
	cs := f.UVStride
	ci := mby*8*cs + mbx*8
	u, v := f.U, f.V
	hevT := int(fi.hevThresh)
	if mbx > 0 {
		filterLoop26(y, yi, 1, ys, 16, limit+4, ilevel, hevT)
		filterLoop26(u, ci, 1, cs, 8, limit+4, ilevel, hevT)
		filterLoop26(v, ci, 1, cs, 8, limit+4, ilevel, hevT)
	}
	if fi.inner {
		for k := 1; k <= 3; k++ {
			filterLoop24(y, yi+4*k, 1, ys, 16, limit, ilevel, hevT)
		}
		filterLoop24(u, ci+4, 1, cs, 8, limit, ilevel, hevT)
		filterLoop24(v, ci+4, 1, cs, 8, limit, ilevel, hevT)
	}
	if mby > 0 {
		filterLoop26(y, yi, ys, 1, 16, limit+4, ilevel, hevT)
		filterLoop26(u, ci, cs, 1, 8, limit+4, ilevel, hevT)
		filterLoop26(v, ci, cs, 1, 8, limit+4, ilevel, hevT)
	}
	if fi.inner {
		for k := 1; k <= 3; k++ {
			filterLoop24(y, yi+4*k*ys, ys, 1, 16, limit, ilevel, hevT)
		}
		filterLoop24(u, ci+4*cs, cs, 1, 8, limit, ilevel, hevT)
		filterLoop24(v, ci+4*cs, cs, 1, 8, limit, ilevel, hevT)
	}
}

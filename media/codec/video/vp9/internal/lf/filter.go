// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package lf

//go:generate go run gen.go

// maxN bounds the edge length so that offset arithmetic cannot overflow.
const maxN = 1 << 16

// argsOK reports whether every tap of an n-sample edge with w taps on each
// side (s[off+i*along+j*across], i in [0,n), j in [-w,w)) lies in [0, l).
func argsOK(l, off, across, along, n, w int) bool {
	if n < 1 || n > maxN || off < 0 || off >= l ||
		across > l || across < -l || along > l || along < -l {
		return false
	}
	// 64-bit arithmetic: no overflow even where int has 32 bits.
	lo, hi := int64(off), int64(off)
	if e := int64(n-1) * int64(along); e < 0 {
		lo += e
	} else {
		hi += e
	}
	a, b := -int64(w)*int64(across), int64(w-1)*int64(across)
	lo += min(a, b)
	hi += max(a, b)
	return lo >= 0 && hi < int64(l)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// filter implements Filter4/8/16 (w = 4, 8, 16): libvpx loopfilter.c
// (highbd_filter_mask, highbd_flat_mask4/5, highbd_filter4/8/16). The
// kernels are in filter_gen.go (see gen.go), specialised by width,
// orientation and 8-bit vs any depth.
func filter[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd, w int) {
	if bd != 8 && bd != 10 && bd != 12 || int(^P(0)) < 1<<bd-1 {
		return
	}
	taps := 4 // Filter4 and Filter8 read p3..q3
	if w == 16 {
		taps = 8
	}
	if !argsOK(len(s), off, across, along, n, taps) {
		return
	}
	if filterSIMD(s, off, across, along, n, blimit, limit, thresh, bd, w) {
		return
	}
	vertical := across == 1
	if s8, ok := any(s).([]uint8); ok {
		switch {
		case w == 4 && vertical:
			filter4V8(s8, off, across, along, n, blimit, limit, thresh)
		case w == 4:
			filter4H8(s8, off, across, along, n, blimit, limit, thresh)
		case w == 8 && vertical:
			filter8V8(s8, off, across, along, n, blimit, limit, thresh)
		case w == 8:
			filter8H8(s8, off, across, along, n, blimit, limit, thresh)
		case vertical:
			filter16V8(s8, off, across, along, n, blimit, limit, thresh)
		default:
			filter16H8(s8, off, across, along, n, blimit, limit, thresh)
		}
		return
	}
	switch {
	case w == 4 && vertical:
		filter4VN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 4:
		filter4HN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 8 && vertical:
		filter8VN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 8:
		filter8HN(s, off, across, along, n, blimit, limit, thresh, bd)
	case vertical:
		filter16VN(s, off, across, along, n, blimit, limit, thresh, bd)
	default:
		filter16HN(s, off, across, along, n, blimit, limit, thresh, bd)
	}
}

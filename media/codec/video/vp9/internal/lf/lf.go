// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package lf holds the VP9 loop filter edge kernels, bit-exact with
// libvpx vpx_dsp/loopfilter.c (filter4 / filter8 / filter16 with the
// hev, mask, flat and flat2 decisions, and the highbd_ variants) and with
// the VP9 specification section 8.8.2. Building the filter masks from the
// mode info (which edges, which filter size, which level) is the VP9
// core's job; this package filters one edge segment at a time.
//
// Owned by the VP9 DSP agent.
package lf

// Pixel is a sample type: uint8 for 8-bit streams, uint16 for 10/12-bit.
type Pixel interface{ ~uint8 | ~uint16 }

// Edge addressing for all filters: s[off] is the first sample on the q
// side of the edge (q0); p0 is s[off-across], p1 s[off-2*across], q1
// s[off+across], ... The edge is n samples long; consecutive positions
// along the edge are `along` apart.
//
//	vertical edge   (filters columns left/right of x): across = 1,      along = stride
//	horizontal edge (filters rows above/below y):      across = stride, along = 1
//
// blimit, limit, thresh are the 8-bit-scale values the core derives from
// the filter level and sharpness (libvpx loop_filter_thresh: mblim, lim,
// hev_thr); the high-bitdepth paths scale them by (bd-8) as libvpx does.
// n is typically 8 (one 8x8 block edge) or 16 (libvpx _dual); any n >= 1
// works. Out-of-range addressing returns without writing.
//
// bd must be 8, 10 or 12 (8 when P is 8 bits wide); other values return
// without writing. libvpx's 8-bit and high-bitdepth filters agree at bd 8.

// Filter4 applies the 4-tap filter (modifies p1..q1); libvpx
// vpx_lpf_{horizontal,vertical}_4.
func Filter4[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd int) {
	filter(s, off, across, along, n, blimit, limit, thresh, bd, 4)
}

// Filter8 applies the 8-wide filter (reads p3..q3, flat -> 7-tap smoothing
// of p2..q2, else filter4); libvpx vpx_lpf_{horizontal,vertical}_8.
func Filter8[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd int) {
	filter(s, off, across, along, n, blimit, limit, thresh, bd, 8)
}

// Filter16 applies the 16-wide filter (reads p7..q7, flat2 -> 15-tap
// smoothing of p6..q6, else filter8 behaviour); libvpx
// vpx_lpf_horizontal_16 (8 samples) / _16_dual / vpx_lpf_vertical_16.
func Filter16[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd int) {
	filter(s, off, across, along, n, blimit, limit, thresh, bd, 16)
}

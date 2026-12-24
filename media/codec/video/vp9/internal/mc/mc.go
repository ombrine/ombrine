// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package mc implements VP9 inter prediction filters: the 8-tap sub-pixel
// convolutions (regular, smooth, sharp) and bilinear, unscaled and scaled
// (reference frames of a different size), with averaging for compound
// prediction; bit-exact with libvpx vpx_dsp/vpx_convolve.c (vpx_convolve8*,
// vpx_scaled_2d, vpx_highbd_convolve8*) and the VP9 specification section
// 8.5.2.3.
//
// Bit-exactness notes. libvpx picks one of copy / horizontal-only /
// vertical-only / 2-D (and their _avg forms) from the phases. The phase-0
// kernel is the identity {0,0,0,128,0,0,0,0}: Round2(128*p, 7) == p and the
// clip is a no-op, so skipping a pass gives exactly the 2-D result of the
// spec, and the _avg variants equal "predict, then Round2(dst + pred, 1)".
// Every path here therefore reproduces the spec's 2-D formula (horizontal
// pass rounded with Round2(sum, 7) and clipped to the pixel range, then the
// vertical pass rounded and clipped) for all inputs.
//
// No function here allocates; intermediates live in fixed-size arrays on
// the stack. Invalid parameters or addressing outside the slices make the
// functions return without writing anything.
//
// Owned by the VP9 DSP agent.
package mc

// Pixel is a sample type: uint8 for 8-bit streams, uint16 for 10/12-bit.
type Pixel interface{ ~uint8 | ~uint16 }

// Interpolation filters (libvpx INTERP_FILTER order; the core maps the
// bitstream's literal_to_filter values to these).
const (
	EightTap       = 0 // regular
	EightTapSmooth = 1
	EightTapSharp  = 2
	Bilinear       = 3
)

// MaxStepQ4 is the largest scaled step PredictScaled accepts (the spec's
// bound on xStep/yStep; conformant streams use at most 32, a 2:1
// downscale).
const MaxStepQ4 = 80

// maxStride bounds strides so that offset arithmetic cannot overflow.
const maxStride = 1 << 28

// Predict writes the w x h prediction for an unscaled reference:
// ref[refOff] is the integer-position sample matching dst[dstOff]; mx, my
// are the 1/16-sample phases (0..15) of the motion vector. The caller
// guarantees ref has 3 samples of valid data left/above and 4 right/below
// the w x h area (frame border or edge emulation). With avg, the result is
// averaged into dst: dst = Round2(dst + pred, 1) (second reference of a
// compound block). w, h are 2..64 (4x4 luma blocks give 2x2 chroma in
// 4:2:0). Uses libvpx's 2-pass order (horizontal into a 64x(h+7)
// intermediate rounded and clipped to pixels, then vertical) and skips a
// pass when its phase is 0 (pure copy when both are 0).
//
// Any w, h in 1..64 is accepted. Only the samples a pass actually reads
// must be inside ref (the 3/4 margins are needed only along an axis whose
// phase is non-zero). bd must be 8 for uint8 samples and 8, 10 or 12 for
// uint16 samples; dstStride must be >= w. Invalid parameters or
// out-of-range addressing: returns without writing.
func Predict[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride int, w, h, mx, my, filter int, avg bool, bd int) {
	maxV, ok := pixelMax[P](bd)
	if !ok || w < 1 || w > 64 || h < 1 || h > 64 || uint(mx) > 15 || uint(my) > 15 || uint(filter) > 3 {
		return
	}
	if !areaOK(len(dst), dstOff, dstStride, w, h, 0, 0, 0, 0) || dstStride < w {
		return
	}
	l, r, t, b := 0, 0, 0, 0
	if mx != 0 {
		l, r = 3, 4
	}
	if my != 0 {
		t, b = 3, 4
	}
	if !areaOK(len(ref), refOff, refStride, w, h, l, r, t, b) {
		return
	}
	if (mx != 0 || my != 0) && predictSIMD(dst, dstOff, dstStride, ref, refOff, refStride, w, h, mx, my, filter, avg, maxV) {
		return // GOEXPERIMENT=simd builds only (simd_amd64.go)
	}
	if d8, ok := any(dst).([]uint8); ok {
		r8 := any(ref).([]uint8)
		switch {
		case mx == 0 && my == 0 && avg:
			avgBlock8(d8, dstOff, dstStride, r8, refOff, refStride, w, h)
			return
		case (mx != 0 || my != 0) && (w&7 == 0 || w == 4):
			predict8(d8, dstOff, dstStride, r8, refOff, refStride, w, h, mx, my, filter, avg)
			return
		}
	}
	switch {
	case mx == 0 && my == 0:
		if avg {
			avgBlock(dst, dstOff, dstStride, ref, refOff, refStride, w, h)
		} else {
			copyBlock(dst, dstOff, dstStride, ref, refOff, refStride, w, h)
		}
	case my == 0:
		k := &kernels[filter][mx]
		for y := 0; y < h; y++ {
			d := dst[dstOff : dstOff+w]
			s := ref[refOff-3 : refOff+w+4]
			if filter == Bilinear {
				hrow2(d, s, k, avg)
			} else {
				hrow(d, s, k, maxV, avg)
			}
			dstOff += dstStride
			refOff += refStride
		}
	case mx == 0:
		k := &kernels[filter][my]
		o := refOff - 3*refStride
		for y := 0; y < h; y++ {
			d := dst[dstOff : dstOff+w]
			if filter == Bilinear {
				vrow2(d, ref[o+3*refStride:], ref[o+4*refStride:], k, avg)
			} else {
				vrow(d, ref[o:], ref[o+refStride:], ref[o+2*refStride:], ref[o+3*refStride:],
					ref[o+4*refStride:], ref[o+5*refStride:], ref[o+6*refStride:], ref[o+7*refStride:],
					k, maxV, avg)
			}
			dstOff += dstStride
			o += refStride
		}
	default:
		predict2D(dst, dstOff, dstStride, ref, refOff, refStride, w, h, &kernels[filter][mx], &kernels[filter][my], filter == Bilinear, maxV, avg)
	}
}

// predict2D runs the horizontal pass into a ring of 8 intermediate rows
// (row y+4 is produced just before output row y needs it) and the vertical
// pass from the ring; equivalent to libvpx's 64x(h+7) temp buffer.
func predict2D[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride int, w, h int, kx, ky *[8]int32, bil bool, maxV int, avg bool) {
	var ring [8 * 64]P
	o := refOff - 3*refStride
	first, last := 0, 7
	if bil {
		// Bilinear only reads intermediate rows y and y+1 (taps 3, 4).
		first, last = 3, 4
	}
	for i := first; i < last; i++ {
		row := o + i*refStride
		if bil {
			hrow2(ring[i*64:i*64+w], ref[row-3:row+w+4], kx, false)
		} else {
			hrow(ring[i*64:i*64+w], ref[row-3:row+w+4], kx, maxV, false)
		}
	}
	for y := 0; y < h; y++ {
		slot := (y + last) & 7
		row := o + (y+last)*refStride
		d := dst[dstOff : dstOff+w]
		if bil {
			hrow2(ring[slot*64:slot*64+w], ref[row-3:row+w+4], kx, false)
			vrow2(d, ring[((y+3)&7)*64:], ring[((y+4)&7)*64:], ky, avg)
		} else {
			hrow(ring[slot*64:slot*64+w], ref[row-3:row+w+4], kx, maxV, false)
			vrow(d, ring[(y&7)*64:], ring[((y+1)&7)*64:], ring[((y+2)&7)*64:], ring[((y+3)&7)*64:],
				ring[((y+4)&7)*64:], ring[((y+5)&7)*64:], ring[((y+6)&7)*64:], ring[((y+7)&7)*64:],
				ky, maxV, avg)
		}
		dstOff += dstStride
	}
}

// PredictScaled is the scaled-reference variant (libvpx vpx_scaled_2d /
// vpx_highbd_convolve8 with x_step_q4 != 16): ref[refOff] is the integer
// sample of the first output's position, x0q4/y0q4 its 1/16 phases, and
// xStepQ4/yStepQ4 the per-output-sample steps in 1/16 units (16 =
// unscaled; VP9 allows 8..32, i.e. 2x upscale .. 2x downscale per axis
// after the 1/16 rounding). The caller guarantees the source area
// [-3, ((w-1)*xStepQ4+x0q4)>>4 + 4] x [-3, ((h-1)*yStepQ4+y0q4)>>4 + 4]
// around refOff is valid. avg as for Predict.
//
// Accepted: w, h in 1..64, phases 0..15, steps 1..MaxStepQ4 (libvpx
// asserts steps <= 32 for 64-row blocks because of its fixed 64x135
// intermediate; here blocks whose intermediate would not fit are split
// into row bands, which gives identical results since every output row
// depends only on its own position). Output follows the spec's 2-D
// formula, which every libvpx scaled path (scaled_2d / scaled_horiz /
// scaled_vert and the avg forms) equals. Invalid parameters or
// out-of-range addressing: returns without writing.
func PredictScaled[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride int, w, h, x0q4, xStepQ4, y0q4, yStepQ4, filter int, avg bool, bd int) {
	maxV, ok := pixelMax[P](bd)
	if !ok || w < 1 || w > 64 || h < 1 || h > 64 || uint(x0q4) > 15 || uint(y0q4) > 15 || uint(filter) > 3 ||
		xStepQ4 < 1 || xStepQ4 > MaxStepQ4 || yStepQ4 < 1 || yStepQ4 > MaxStepQ4 {
		return
	}
	if !areaOK(len(dst), dstOff, dstStride, w, h, 0, 0, 0, 0) || dstStride < w {
		return
	}
	xEnd := ((w-1)*xStepQ4 + x0q4) >> 4 // last integer column used (before taps)
	yEnd := ((h-1)*yStepQ4 + y0q4) >> 4
	if !areaOK(len(ref), refOff, refStride, xEnd+1, yEnd+1, 3, 4, 3, 4) {
		return
	}
	fk := &kernels[filter]
	var colPos [64]int32
	var colPh [64]uint8
	for x := 0; x < w; x++ {
		q := x0q4 + x*xStepQ4
		colPos[x] = int32(q >> 4)
		colPh[x] = uint8(q & 15)
	}
	const tmpRows = 135 // libvpx's 64x135 intermediate
	var tmp [64 * tmpRows]P
	for r0 := 0; r0 < h; {
		yq := y0q4 + r0*yStepQ4
		base, frac := yq>>4, yq&15
		hc := ((tmpRows-8)*16+15-frac)/yStepQ4 + 1
		if hc > h-r0 {
			hc = h - r0
		}
		rows := (((hc-1)*yStepQ4 + frac) >> 4) + 8
		// Horizontal pass: intermediate row i is reference row base+i-3.
		so := refOff + (base-3)*refStride - 3
		for i := 0; i < rows; i++ {
			t := tmp[i*64 : i*64+w]
			s := ref[so : so+xEnd+8]
			for x := range t {
				p := int(colPos[x])
				hs := s[p : p+8 : p+8]
				k := &fk[colPh[x]]
				v := (int(hs[0])*int(k[0]) + int(hs[1])*int(k[1]) + int(hs[2])*int(k[2]) + int(hs[3])*int(k[3]) +
					int(hs[4])*int(k[4]) + int(hs[5])*int(k[5]) + int(hs[6])*int(k[6]) + int(hs[7])*int(k[7]) + 64) >> 7
				t[x] = P(clip(v, maxV))
			}
			so += refStride
		}
		// Vertical pass.
		if d8, ok := any(dst).([]uint8); ok && (w&7 == 0 || w == 4) {
			t8 := any(tmp[:]).([]uint8)
			for r := 0; r < hc; r++ {
				p := frac + r*yStepQ4
				vrowScaled8(d8[dstOff:dstOff+w], t8[(p>>4)*64:], w, &kern64[filter][p&15], filter == Bilinear, avg)
				dstOff += dstStride
			}
		} else {
			for r := 0; r < hc; r++ {
				p := frac + r*yStepQ4
				k := &fk[p&15]
				ti := (p >> 4) * 64
				d := dst[dstOff : dstOff+w]
				vrow(d, tmp[ti:], tmp[ti+64:], tmp[ti+2*64:], tmp[ti+3*64:], tmp[ti+4*64:], tmp[ti+5*64:], tmp[ti+6*64:], tmp[ti+7*64:], k, maxV, avg)
				dstOff += dstStride
			}
		}
		r0 += hc
	}
}

// pixelMax returns the largest sample value for bit depth bd, or false if
// bd is not valid for the sample type.
func pixelMax[P Pixel](bd int) (int, bool) {
	var z P
	switch bd {
	case 8:
		return 255, true
	case 10, 12:
		if ^z > 255 { // 16-bit samples
			return 1<<bd - 1, true
		}
	}
	return 0, false
}

// areaOK reports whether the rectangle [off-l-t*stride, off+(h-1+b)*stride
// + w-1+r] addressed with the given stride lies inside a slice of length n.
func areaOK(n, off, stride, w, h, l, r, t, b int) bool {
	if stride < 1 || stride > maxStride || off < 0 || off > n {
		return false
	}
	lo := off - t*stride - l
	hi := off + (h-1+b)*stride + w - 1 + r
	return lo >= 0 && hi < n
}

func clip(v, maxV int) int {
	if uint(v) > uint(maxV) {
		if v < 0 {
			return 0
		}
		return maxV
	}
	return v
}

func copyBlock[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride, w, h int) {
	for y := 0; y < h; y++ {
		copy(dst[dstOff:dstOff+w], ref[refOff:refOff+w])
		dstOff += dstStride
		refOff += refStride
	}
}

func avgBlock[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride, w, h int) {
	for y := 0; y < h; y++ {
		d := dst[dstOff : dstOff+w]
		s := ref[refOff : refOff+w]
		s = s[:len(d)]
		for x := range d {
			d[x] = P((uint(d[x]) + uint(s[x]) + 1) >> 1)
		}
		dstOff += dstStride
		refOff += refStride
	}
}

// hrow filters one row horizontally with an 8-tap kernel: s holds the
// source samples from column -3 to len(d)+3 (len(d)+7 samples).
func hrow[P Pixel](d, s []P, k *[8]int32, maxV int, avg bool) {
	f0, f1, f2, f3, f4, f5, f6, f7 := int(k[0]), int(k[1]), int(k[2]), int(k[3]), int(k[4]), int(k[5]), int(k[6]), int(k[7])
	if avg {
		for x := range d {
			t := s[x : x+8 : x+8]
			v := (int(t[0])*f0 + int(t[1])*f1 + int(t[2])*f2 + int(t[3])*f3 +
				int(t[4])*f4 + int(t[5])*f5 + int(t[6])*f6 + int(t[7])*f7 + 64) >> 7
			d[x] = P((int(d[x]) + clip(v, maxV) + 1) >> 1)
		}
		return
	}
	for x := range d {
		t := s[x : x+8 : x+8]
		v := (int(t[0])*f0 + int(t[1])*f1 + int(t[2])*f2 + int(t[3])*f3 +
			int(t[4])*f4 + int(t[5])*f5 + int(t[6])*f6 + int(t[7])*f7 + 64) >> 7
		d[x] = P(clip(v, maxV))
	}
}

// hrow2 is hrow for the bilinear kernels (taps 3 and 4 only, both >= 0, so
// the result never needs clipping).
func hrow2[P Pixel](d, s []P, k *[8]int32, avg bool) {
	f3, f4 := uint(k[3]), uint(k[4])
	s = s[3:]
	s = s[:len(d)+1]
	if avg {
		for x := range d {
			v := (uint(s[x])*f3 + uint(s[x+1])*f4 + 64) >> 7
			d[x] = P((uint(d[x]) + v + 1) >> 1)
		}
		return
	}
	for x := range d {
		d[x] = P((uint(s[x])*f3 + uint(s[x+1])*f4 + 64) >> 7)
	}
}

// vrow filters one output row vertically: s0..s7 start at the column of
// d[0] in source rows -3..+4.
func vrow[P Pixel](d, s0, s1, s2, s3, s4, s5, s6, s7 []P, k *[8]int32, maxV int, avg bool) {
	n := len(d)
	s0, s1, s2, s3, s4, s5, s6, s7 = s0[:n], s1[:n], s2[:n], s3[:n], s4[:n], s5[:n], s6[:n], s7[:n]
	f0, f1, f2, f3, f4, f5, f6, f7 := int(k[0]), int(k[1]), int(k[2]), int(k[3]), int(k[4]), int(k[5]), int(k[6]), int(k[7])
	if avg {
		for x := range d {
			v := (int(s0[x])*f0 + int(s1[x])*f1 + int(s2[x])*f2 + int(s3[x])*f3 +
				int(s4[x])*f4 + int(s5[x])*f5 + int(s6[x])*f6 + int(s7[x])*f7 + 64) >> 7
			d[x] = P((int(d[x]) + clip(v, maxV) + 1) >> 1)
		}
		return
	}
	for x := range d {
		v := (int(s0[x])*f0 + int(s1[x])*f1 + int(s2[x])*f2 + int(s3[x])*f3 +
			int(s4[x])*f4 + int(s5[x])*f5 + int(s6[x])*f6 + int(s7[x])*f7 + 64) >> 7
		d[x] = P(clip(v, maxV))
	}
}

// vrow2 is vrow for the bilinear kernels: s3, s4 are source rows 0 and +1.
func vrow2[P Pixel](d, s3, s4 []P, k *[8]int32, avg bool) {
	n := len(d)
	s3, s4 = s3[:n], s4[:n]
	f3, f4 := uint(k[3]), uint(k[4])
	if avg {
		for x := range d {
			v := (uint(s3[x])*f3 + uint(s4[x])*f4 + 64) >> 7
			d[x] = P((uint(d[x]) + v + 1) >> 1)
		}
		return
	}
	for x := range d {
		d[x] = P((uint(s3[x])*f3 + uint(s4[x])*f4 + 64) >> 7)
	}
}

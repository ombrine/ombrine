// Test-only; derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package mc

// A literal transcription of libvpx's C convolution code
// (vpx_dsp/vpx_convolve.c: convolve_horiz, convolve_vert and their _avg
// forms, vpx_convolve8_c with its 64x135 temp buffer, vpx_convolve_copy_c,
// vpx_convolve_avg_c, the highbd variants) and of the function selection
// of vp9_setup_scale_factors_for_frame (sf->predict[subpel_x != 0]
// [subpel_y != 0][avg]), used as the oracle for the fast code.
// Pointers become (slice, offset) pairs.

type refKernel = [16][8]int32

func refClip(v, bd int) int {
	m := 1<<bd - 1
	if v < 0 {
		return 0
	}
	if v > m {
		return m
	}
	return v
}

func round7(sum int) int { return (sum + 64) >> 7 }

func refConvolveHoriz(src []int, so, ss int, dst []int, do, ds int, f *refKernel, x0q4, xStep, w, h, bd int, avg bool) {
	so -= 3
	for y := 0; y < h; y++ {
		xq := x0q4
		for x := 0; x < w; x++ {
			sx := so + (xq >> 4)
			fk := &f[xq&15]
			sum := 0
			for k := 0; k < 8; k++ {
				sum += src[sx+k] * int(fk[k])
			}
			v := refClip(round7(sum), bd)
			if avg {
				dst[do+x] = (dst[do+x] + v + 1) >> 1
			} else {
				dst[do+x] = v
			}
			xq += xStep
		}
		so += ss
		do += ds
	}
}

func refConvolveVert(src []int, so, ss int, dst []int, do, ds int, f *refKernel, y0q4, yStep, w, h, bd int, avg bool) {
	so -= ss * 3
	for x := 0; x < w; x++ {
		yq := y0q4
		for y := 0; y < h; y++ {
			sy := so + (yq>>4)*ss
			fk := &f[yq&15]
			sum := 0
			for k := 0; k < 8; k++ {
				sum += src[sy+k*ss] * int(fk[k])
			}
			v := refClip(round7(sum), bd)
			if avg {
				dst[do+y*ds] = (dst[do+y*ds] + v + 1) >> 1
			} else {
				dst[do+y*ds] = v
			}
			yq += yStep
		}
		so++
		do++
	}
}

// refConvolve8 is vpx_convolve8_c / highbd_convolve (2-D, temp 64x135).
// libvpx asserts h <= 64, w <= 64 and steps <= 32 (64 for some 8-bit
// cases); the oracle only gets called inside those limits.
func refConvolve8(src []int, so, ss int, dst []int, do, ds int, f *refKernel, x0q4, xStep, y0q4, yStep, w, h, bd int) {
	ih := (((h-1)*yStep + y0q4) >> 4) + 8
	temp := make([]int, 64*max(135, ih)) // libvpx: 64*135 (steps <= 32)
	refConvolveHoriz(src, so-ss*3, ss, temp, 0, 64, f, x0q4, xStep, w, ih, bd, false)
	refConvolveVert(temp, 64*3, 64, dst, do, ds, f, y0q4, yStep, w, h, bd, false)
}

func refConvolve8Avg(src []int, so, ss int, dst []int, do, ds int, f *refKernel, x0q4, xStep, y0q4, yStep, w, h, bd int) {
	temp := make([]int, 64*64)
	refConvolve8(src, so, ss, temp, 0, 64, f, x0q4, xStep, y0q4, yStep, w, h, bd)
	refAvg(temp, 0, 64, dst, do, ds, w, h)
}

func refCopy(src []int, so, ss int, dst []int, do, ds, w, h int) {
	for r := 0; r < h; r++ {
		copy(dst[do:do+w], src[so:so+w])
		so += ss
		do += ds
	}
}

func refAvg(src []int, so, ss int, dst []int, do, ds, w, h int) {
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst[do+x] = (dst[do+x] + src[so+x] + 1) >> 1
		}
		so += ss
		do += ds
	}
}

// refPredict mirrors inter_predictor(): sf->predict[subpel_x != 0]
// [subpel_y != 0][ref] with the table of vp9_setup_scale_factors_for_frame
// (8-bit table; the highbd table differs only in using convolve8 where the
// 8-bit one uses scaled_*, which are the same C functions).
func refPredict(src []int, so, ss int, dst []int, do, ds int, filter, subX, xStep, subY, yStep, w, h int, avg bool, bd int) {
	f := (*refKernel)(&kernels[filter])
	horiz := func() { refConvolveHoriz(src, so, ss, dst, do, ds, f, subX, xStep, w, h, bd, avg) }
	vert := func() { refConvolveVert(src, so, ss, dst, do, ds, f, subY, yStep, w, h, bd, avg) }
	twoD := func() {
		if avg {
			refConvolve8Avg(src, so, ss, dst, do, ds, f, subX, xStep, subY, yStep, w, h, bd)
		} else {
			refConvolve8(src, so, ss, dst, do, ds, f, subX, xStep, subY, yStep, w, h, bd)
		}
	}
	sx, sy := subX != 0, subY != 0
	if sx && sy {
		twoD()
		return
	}
	if xStep == 16 && yStep == 16 {
		switch {
		case !sx && !sy:
			if avg {
				refAvg(src, so, ss, dst, do, ds, w, h)
			} else {
				refCopy(src, so, ss, dst, do, ds, w, h)
			}
		case sy:
			vert()
		default:
			horiz()
		}
		return
	}
	if xStep == 16 {
		// predict[0][0] = predict[0][1] = scaled_vert, predict[1][0] = scaled_2d
		if sx {
			twoD()
		} else {
			vert()
		}
		return
	}
	if yStep == 16 {
		// predict[0][0] = predict[1][0] = scaled_horiz, predict[0][1] = scaled_2d
		if sy {
			twoD()
		} else {
			horiz()
		}
		return
	}
	twoD()
}

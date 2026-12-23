package mc

// shiftOK bounds rounding shifts and bit depths of the blend functions.
func shiftOK(postRound, bd int) bool {
	return postRound >= 0 && postRound <= 20 && bd >= 1 && bd <= 16
}

func overlapBlend(dst []uint16, dstStride int, obmc []uint16, obmcStride, w, h int, above bool) {
	var mask []uint8
	if above {
		mask = obmcMask(h)
	} else {
		mask = obmcMask(w)
	}
	if mask == nil || !spanOK(len(dst), dstStride, w, h) || !spanOK(len(obmc), obmcStride, w, h) {
		return
	}
	for i := 0; i < h; i++ {
		d := dst[i*dstStride : i*dstStride+w]
		o := obmc[i*obmcStride : i*obmcStride+w]
		o = o[:len(d)]
		if above {
			m := int(mask[i])
			for j := range d {
				d[j] = uint16((m*int(d[j]) + (64-m)*int(o[j]) + 32) >> 6)
			}
		} else {
			mk := mask[:len(d)]
			for j := range d {
				m := int(mk[j])
				d[j] = uint16((m*int(d[j]) + (64-m)*int(o[j]) + 32) >> 6)
			}
		}
	}
}

// maskRow returns the blend weight for column x from a luma-resolution
// mask (7.11.3.14): m[x] when subX is 0 (and m2 is nil), the rounded mean
// of m[2x], m[2x+1] (and m2[2x], m2[2x+1] when m2 is the second row).
func maskRow(m []uint8, x, subX int, m2 []uint8) int {
	if subX == 0 {
		return int(m[x])
	}
	if m2 == nil {
		return (int(m[2*x]) + int(m[2*x+1]) + 1) >> 1
	}
	return (int(m[2*x]) + int(m[2*x+1]) + int(m2[2*x]) + int(m2[2*x+1]) + 2) >> 2
}

func maskSpanOK(mask []uint8, maskStride, w, h, subX, subY int) bool {
	return subX >= 0 && subX <= 1 && subY >= 0 && subY <= 1 && spanOK(len(mask), maskStride, w<<subX, h<<subY)
}

func maskBlendCompound(dst []uint16, dstStride int, p0, p1 []int32, pStride int, mask []uint8, maskStride, w, h, subX, subY, postRound, bd int) {
	if w > maxBlock || h > maxBlock || !shiftOK(postRound, bd) || !spanOK(len(dst), dstStride, w, h) ||
		!spanOK(len(p0), pStride, w, h) || !spanOK(len(p1), pStride, w, h) || !maskSpanOK(mask, maskStride, w, h, subX, subY) {
		return
	}
	if subY != 0 && subX == 0 {
		// The spec's else branch: 2x2 averaging whenever not (!subX && !subY)
		// and not subX && !subY, i.e. also for subY alone.
		subX = 1
		if !maskSpanOK(mask, maskStride, w, h, 1, 1) {
			return
		}
	}
	sh := 6 + uint(postRound)
	off := rnd(sh)
	pmax := 1<<bd - 1
	for y := 0; y < h; y++ {
		a := p0[y*pStride : y*pStride+w]
		b := p1[y*pStride : y*pStride+w]
		d := dst[y*dstStride : y*dstStride+w]
		a, b = a[:len(d)], b[:len(d)]
		if subX == 0 {
			mr := mask[y*maskStride : y*maskStride+w]
			mr = mr[:len(d)]
			for x := range d {
				m := int(mr[x])
				d[x] = uint16(min(max((m*int(a[x])+(64-m)*int(b[x])+off)>>sh, 0), pmax))
			}
			continue
		}
		var m1, m2 []uint8
		if subY == 0 {
			m1 = mask[y*maskStride : y*maskStride+2*w]
		} else {
			m1 = mask[2*y*maskStride : 2*y*maskStride+2*w]
			m2 = mask[(2*y+1)*maskStride : (2*y+1)*maskStride+2*w]
		}
		for x := range d {
			m := maskRow(m1, x, 1, m2)
			d[x] = uint16(min(max((m*int(a[x])+(64-m)*int(b[x])+off)>>sh, 0), pmax))
		}
	}
}

func maskBlendInterIntra(dst []uint16, dstStride int, inter []int32, interStride int, mask []uint8, maskStride, w, h, subX, subY, postRound, bd int) {
	if w > maxBlock || h > maxBlock || !shiftOK(postRound, bd) || !spanOK(len(dst), dstStride, w, h) ||
		!spanOK(len(inter), interStride, w, h) || !maskSpanOK(mask, maskStride, w, h, subX, subY) {
		return
	}
	if subY != 0 && subX == 0 {
		subX = 1
		if !maskSpanOK(mask, maskStride, w, h, 1, 1) {
			return
		}
	}
	post := uint(postRound)
	off := rnd(post)
	pmax := 1<<bd - 1
	for y := 0; y < h; y++ {
		p := inter[y*interStride : y*interStride+w]
		d := dst[y*dstStride : y*dstStride+w]
		p = p[:len(d)]
		var m1, m2 []uint8
		switch {
		case subX == 0:
			m1 = mask[y*maskStride : y*maskStride+w]
		case subY == 0:
			m1 = mask[y*maskStride : y*maskStride+2*w]
		default:
			m1 = mask[2*y*maskStride : 2*y*maskStride+2*w]
			m2 = mask[(2*y+1)*maskStride : (2*y+1)*maskStride+2*w]
		}
		for x := range d {
			m := maskRow(m1, x, subX, m2)
			pred0 := min(max((int(p[x])+off)>>post, 0), pmax)
			d[x] = uint16((m*int(d[x]) + (64-m)*pred0 + 32) >> 6)
		}
	}
}

func round(dst []uint16, dstStride int, p []int32, pStride, w, h, postRound, bd int) {
	if !shiftOK(postRound, bd) || !spanOK(len(dst), dstStride, w, h) || !spanOK(len(p), pStride, w, h) {
		return
	}
	sh := uint(postRound)
	off := rnd(sh)
	pmax := 1<<bd - 1
	for y := 0; y < h; y++ {
		a := p[y*pStride : y*pStride+w]
		d := dst[y*dstStride : y*dstStride+w]
		a = a[:len(d)]
		for x := range d {
			d[x] = uint16(min(max((int(a[x])+off)>>sh, 0), pmax))
		}
	}
}

func average(dst []uint16, dstStride int, p0, p1 []int32, pStride, w, h, postRound, bd int) {
	if !shiftOK(postRound, bd) || !spanOK(len(dst), dstStride, w, h) || !spanOK(len(p0), pStride, w, h) ||
		!spanOK(len(p1), pStride, w, h) {
		return
	}
	sh := 1 + uint(postRound)
	off := rnd(sh)
	pmax := 1<<bd - 1
	for y := 0; y < h; y++ {
		a := p0[y*pStride : y*pStride+w]
		b := p1[y*pStride : y*pStride+w]
		d := dst[y*dstStride : y*dstStride+w]
		a, b = a[:len(d)], b[:len(d)]
		for x := range d {
			d[x] = uint16(min(max((int(a[x])+int(b[x])+off)>>sh, 0), pmax))
		}
	}
}

func distWeighted(dst []uint16, dstStride int, p0, p1 []int32, pStride, w, h, fwd, bck, postRound, bd int) {
	if !shiftOK(postRound, bd) || !spanOK(len(dst), dstStride, w, h) || !spanOK(len(p0), pStride, w, h) ||
		!spanOK(len(p1), pStride, w, h) || fwd < -16 || fwd > 16 || bck < -16 || bck > 16 {
		return
	}
	sh := 4 + uint(postRound)
	off := rnd(sh)
	pmax := 1<<bd - 1
	for y := 0; y < h; y++ {
		a := p0[y*pStride : y*pStride+w]
		b := p1[y*pStride : y*pStride+w]
		d := dst[y*dstStride : y*dstStride+w]
		a, b = a[:len(d)], b[:len(d)]
		for x := range d {
			d[x] = uint16(min(max((fwd*int(a[x])+bck*int(b[x])+off)>>sh, 0), pmax))
		}
	}
}

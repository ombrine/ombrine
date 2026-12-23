package vp8enc

// Loop filter (RFC 6386 section 15): level computation and per-macroblock
// edge order as in the decoder (media/codec/video/vp8/loopfilter.go), and
// the encoder's filter level choice.

// lfParams are the per-level limits for the frame's sharpness.
type lfParams struct {
	lim, blim, mblim [64]uint8
	hevThr           [64]uint8
}

func (p *lfParams) init(sharpness int, keyFrame bool) {
	for lvl := 0; lvl < 64; lvl++ {
		inside := lvl
		if sharpness > 0 {
			inside >>= 1
		}
		if sharpness > 4 {
			inside >>= 1
		}
		if sharpness > 0 && inside > 9-sharpness {
			inside = 9 - sharpness
		}
		if inside < 1 {
			inside = 1
		}
		p.lim[lvl] = uint8(inside)
		p.blim[lvl] = uint8(2*lvl + inside)
		p.mblim[lvl] = uint8(2*(lvl+2) + inside)
		var t uint8
		switch {
		case lvl >= 40:
			t = 2
			if !keyFrame {
				t = 3
			}
		case lvl >= 20:
			t = 1
			if !keyFrame {
				t = 2
			}
		case lvl >= 15:
			t = 1
		}
		p.hevThr[lvl] = t
	}
}

// Loop filter deltas sent on key frames (libvpx defaults): per reference
// frame (intra, last, golden, altref) and per mode class (B_PRED, ZEROMV,
// other vectors, SPLITMV).
var (
	refLFDeltas  = [4]int8{2, 0, -2, -2}
	modeLFDeltas = [4]int8{4, -2, 2, 4}
)

// lfLevels is the level per [ref][mode class] (decoder filterLevels with
// segmentation off and deltas enabled).
func lfLevels(level int) (out [4][4]uint8) {
	clamp63 := func(v int) uint8 { return uint8(max(0, min(63, v))) }
	ref := level + int(refLFDeltas[refIntra])
	out[refIntra][0] = clamp63(ref + int(modeLFDeltas[0]))
	out[refIntra][1] = clamp63(ref)
	for r := 1; r < 4; r++ {
		ref := level + int(refLFDeltas[r])
		for m := 1; m < 4; m++ {
			out[r][m] = clamp63(ref + int(modeLFDeltas[m]))
		}
	}
	return out
}

// loopFilter filters one frame.
type loopFilter struct {
	p      lfParams
	levels [4][4]uint8
}

func (lf *loopFilter) setup(level int, key bool) {
	lf.p.init(0, key)
	lf.levels = lfLevels(level)
}

// filterMB filters macroblock (r, c) of planes y, u, v (decoder
// filterMB, normal filter). lumaOnly is used by the level search.
func (lf *loopFilter) filterMB(mi *mbInfo, y, u, v *plane, r, c int, lumaOnly bool) {
	lvl := lf.levels[mi.ref&3][modeLFIndex[mi.yMode]]
	if lvl == 0 {
		return
	}
	inner := !(mi.yMode != modeBPred && mi.yMode != modeSplit && mi.skip)
	p := &lf.p
	lim, bl, mbl, thr := int32(p.lim[lvl]), int32(p.blim[lvl]), int32(p.mblim[lvl]), int32(p.hevThr[lvl])
	ys := y.stride
	yo := y.off(c*16, r*16)
	uvs := u.stride
	uvo := u.off(c*8, r*8)
	if c > 0 {
		mbFilterV(y.pix, yo, ys, 16, lim, mbl, thr)
		if !lumaOnly {
			mbFilterV(u.pix, uvo, uvs, 8, lim, mbl, thr)
			mbFilterV(v.pix, uvo, uvs, 8, lim, mbl, thr)
		}
	}
	if inner {
		for x := 4; x < 16; x += 4 {
			innerFilterV(y.pix, yo+x, ys, 16, lim, bl, thr)
		}
		if !lumaOnly {
			innerFilterV(u.pix, uvo+4, uvs, 8, lim, bl, thr)
			innerFilterV(v.pix, uvo+4, uvs, 8, lim, bl, thr)
		}
	}
	if r > 0 {
		mbFilterH(y.pix, yo, ys, 16, lim, mbl, thr)
		if !lumaOnly {
			mbFilterH(u.pix, uvo, uvs, 8, lim, mbl, thr)
			mbFilterH(v.pix, uvo, uvs, 8, lim, mbl, thr)
		}
	}
	if inner {
		for yy := 4; yy < 16; yy += 4 {
			innerFilterH(y.pix, yo+yy*ys, ys, 16, lim, bl, thr)
		}
		if !lumaOnly {
			innerFilterH(u.pix, uvo+4*uvs, uvs, 8, lim, bl, thr)
			innerFilterH(v.pix, uvo+4*uvs, uvs, 8, lim, bl, thr)
		}
	}
}

// filterRow filters macroblock row r of the reconstruction.
func (fe *frameEnc) filterRow(r int) {
	f := fe.rec
	stride := fe.mbCols + 1
	for c := 0; c < fe.mbCols; c++ {
		fe.lf.filterMB(&fe.mbs[(r+1)*stride+1+c], &f.y, &f.u, &f.v, r, c, false)
	}
}

// pickFilterLevel chooses the loop filter level by filtering sample
// macroblock rows of the luma reconstruction at a few candidate levels
// and comparing the error against the source (libvpx
// vp8cx_pick_filter_level_fast in spirit). Rows are filtered in a
// scratch plane, so the reconstruction is untouched.
func (fe *frameEnc) pickFilterLevel(prev int) int {
	q := fe.q.qi
	if q < 8 {
		return 0
	}
	guess := prev
	if guess < 0 {
		guess = q / 3
	}
	step := 4
	if fe.speed >= 3 || fe.mbRows < 2 {
		// No interior row edge to sample (or no time): keep the guess.
		return clampInt(guess, 0, 63)
	}
	cands := [3]int{guess - step, guess, guess + step}
	rowStep := 4
	if fe.mbRows < 8 {
		rowStep = 1
	}
	src := &fe.src.y
	rec := &fe.rec.y
	aw := fe.mbCols * 16
	// Scratch plane: 4 rows above the macroblock row at y = 12..15, the
	// row itself at y = 16..31 (filtered as row 1, top edge included).
	if cap(fe.lfScratch) < 32*aw {
		fe.lfScratch = make([]byte, 32*aw)
	}
	s := &plane{pix: fe.lfScratch[:32*aw], stride: aw, w: aw, h: 32}
	var lf loopFilter
	bestL, bestE := guess, int64(-1)
	stride := fe.mbCols + 1
	for _, l := range cands {
		if l < 0 || l > 63 {
			continue
		}
		lf.setup(l, fe.key)
		var sse int64
		for r := 1; r < fe.mbRows; r += rowStep {
			for y := -4; y < 16; y++ {
				copy(s.pix[(16+y)*aw:(17+y)*aw], rec.pix[rec.off(0, r*16+y):rec.off(0, r*16+y)+aw])
			}
			for c := 0; c < fe.mbCols; c++ {
				lf.filterMB(&fe.mbs[(r+1)*stride+1+c], s, s, s, 1, c, true)
			}
			sse += sseN(s.pix, 13*aw, aw, src.pix, src.off(0, r*16-3), src.stride, aw, 19)
		}
		if bestE < 0 || sse < bestE {
			bestL, bestE = l, sse
		}
	}
	return clampInt(bestL, 0, 63)
}

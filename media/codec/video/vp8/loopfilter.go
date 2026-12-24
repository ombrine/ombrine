// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Loop filters (RFC 6386 section 15), bit-exact with libvpx
// loopfilter_filters.c and vp8_loopfilter.c.

// lfParams are the per-level limits for the frame's sharpness.
type lfParams struct {
	lim, blim, mblim [64]uint8
	hevThr           [64]uint8 // for the frame type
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

// filterLevels computes libvpx lfi->lvl[seg][ref][mode].
func (d *Decoder) filterLevels(h *frameHeader, out *[4][4][4]uint8) {
	clamp63 := func(v int) uint8 {
		if v < 0 {
			return 0
		}
		if v > 63 {
			return 63
		}
		return uint8(v)
	}
	for seg := 0; seg < 4; seg++ {
		lvl := h.filterLevel
		if d.seg.enabled {
			if d.seg.absDelta {
				lvl = int(d.seg.data[1][seg])
			} else {
				lvl += int(d.seg.data[1][seg])
			}
			lvl = int(clamp63(lvl))
		}
		if !d.lfDeltaEnabled {
			for r := 0; r < 4; r++ {
				for m := 0; m < 4; m++ {
					out[seg][r][m] = uint8(lvl)
				}
			}
			continue
		}
		ref := lvl + int(d.refLFDeltas[refIntra])
		out[seg][refIntra][0] = clamp63(ref + int(d.modeLFDeltas[0]))
		out[seg][refIntra][1] = clamp63(ref)
		for r := 1; r < 4; r++ {
			ref := lvl + int(d.refLFDeltas[r])
			for m := 1; m < 4; m++ {
				out[seg][r][m] = clamp63(ref + int(d.modeLFDeltas[m]))
			}
		}
	}
}

// filterMB applies the loop filter to macroblock (r, c)
// (libvpx vp8_loop_filter_row_normal/_simple for one macroblock).
func (fs *frameState) filterMB(r, c int) {
	mi := &fs.mbs[(r+1)*(fs.mbCols+1)+1+c]
	lvl := fs.lfLevels[mi.segment&3][mi.ref&3][modeLFIndex[mi.yMode]]
	if lvl == 0 {
		return
	}
	inner := !(mi.yMode != modeBPred && mi.yMode != modeSplit && mi.skip)
	f := fs.dst
	ys := f.yStride
	yo := r*16*ys + c*16
	p := &fs.lfp
	if fs.h.filterType == 1 {
		mbl, bl := int32(p.mblim[lvl]), int32(p.blim[lvl])
		if c > 0 {
			simpleV(f.y, yo, ys, mbl)
		}
		if inner {
			for x := 4; x < 16; x += 4 {
				simpleV(f.y, yo+x, ys, bl)
			}
		}
		if r > 0 {
			simpleH(f.y, yo, ys, mbl)
		}
		if inner {
			for y := 4; y < 16; y += 4 {
				simpleH(f.y, yo+y*ys, ys, bl)
			}
		}
		return
	}
	lim, bl, mbl, thr := int32(p.lim[lvl]), int32(p.blim[lvl]), int32(p.mblim[lvl]), int32(p.hevThr[lvl])
	uvs := f.uvStride
	uvo := r*8*uvs + c*8
	if c > 0 {
		mbFilterV(f.y, yo, ys, 16, lim, mbl, thr)
		mbFilterV(f.u, uvo, uvs, 8, lim, mbl, thr)
		mbFilterV(f.v, uvo, uvs, 8, lim, mbl, thr)
	}
	if inner {
		for x := 4; x < 16; x += 4 {
			innerFilterV(f.y, yo+x, ys, 16, lim, bl, thr)
		}
		innerFilterV(f.u, uvo+4, uvs, 8, lim, bl, thr)
		innerFilterV(f.v, uvo+4, uvs, 8, lim, bl, thr)
	}
	if r > 0 {
		mbFilterH(f.y, yo, ys, 16, lim, mbl, thr)
		mbFilterH(f.u, uvo, uvs, 8, lim, mbl, thr)
		mbFilterH(f.v, uvo, uvs, 8, lim, mbl, thr)
	}
	if inner {
		for y := 4; y < 16; y += 4 {
			innerFilterH(f.y, yo+y*ys, ys, 16, lim, bl, thr)
		}
		innerFilterH(f.u, uvo+4*uvs, uvs, 8, lim, bl, thr)
		innerFilterH(f.v, uvo+4*uvs, uvs, 8, lim, bl, thr)
	}
}

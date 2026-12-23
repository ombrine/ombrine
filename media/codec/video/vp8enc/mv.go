package vp8enc

// Motion vectors: the near/nearest search and vector coding mirror the
// decoder (media/codec/video/vp8/modes.go: libvpx vp8_find_near_mvs,
// read_mvcomponent) so both sides derive the same predictions.

// mv is a motion vector in 1/8 luma pixels (luma vectors are quarter-pel,
// stored doubled), int16 like libvpx's MV.
type mv struct {
	row, col int16
}

func (m mv) isZero() bool { return m.row == 0 && m.col == 0 }

// mbInfo is the per-macroblock mode info. The array has a border row
// above and a border column on the left (all zero: DC_PRED, intra, zero
// vector), as the decoder's.
type mbInfo struct {
	yMode  uint8
	uvMode uint8
	ref    uint8
	skip   bool // no non-zero coefficients
	mv     mv
	bmodes [16]uint8
}

// mbEdges are the distances to the frame edges in 1/8 pel (libvpx
// mb_to_*_edge).
type mbEdges struct {
	left, right, top, bottom int
}

func edgesOf(r, c, mbRows, mbCols int) mbEdges {
	return mbEdges{
		left:   -((c * 16) << 3),
		right:  ((mbCols - 1 - c) * 16) << 3,
		top:    -((r * 16) << 3),
		bottom: ((mbRows - 1 - r) * 16) << 3,
	}
}

// clampMV2 is libvpx vp8_clamp_mv2 (bounds with a 16-pixel margin).
func clampMV2(m mv, e *mbEdges) mv {
	col, row := int(m.col), int(m.row)
	col = clampInt(col, e.left-128, e.right+128)
	row = clampInt(row, e.top-128, e.bottom+128)
	return mv{row: int16(row), col: int16(col)}
}

func mvInBounds(m mv, e *mbEdges) bool {
	col, row := int(m.col), int(m.row)
	return col >= e.left-128 && col <= e.right+128 && row >= e.top-128 && row <= e.bottom+128
}

// nearMVs is the result of the near-vector search for one macroblock and
// reference frame.
type nearMVs struct {
	nearest, near, best mv
	cnt                 [4]int // vote counts: [0] zero, [1] nearest, [2] near, [3] split
	splitCnt            int
}

// findNearMVs is the decoder's parseInterModes neighbour scan for a
// macroblock at (r, c) referencing ref. mbs has the border layout
// (stride mbCols+1). Sign bias is always 0 in our streams.
func findNearMVs(mbs []mbInfo, stride, idx int, e *mbEdges) nearMVs {
	above := &mbs[idx-stride]
	left := &mbs[idx-1]
	aboveLeft := &mbs[idx-stride-1]
	var near [4]mv
	var cnt [4]int
	n := 0
	if above.ref != refIntra {
		if !above.mv.isZero() {
			n++
			near[n] = above.mv
			cnt[n] += 2
		} else {
			cnt[0] += 2
		}
	}
	if left.ref != refIntra {
		if !left.mv.isZero() {
			m := left.mv
			if m != near[n] {
				n++
				near[n] = m
			}
			cnt[n] += 2
		} else {
			cnt[0] += 2
		}
	}
	if aboveLeft.ref != refIntra {
		if !aboveLeft.mv.isZero() {
			m := aboveLeft.mv
			if m != near[n] {
				n++
				near[n] = m
			}
			cnt[n]++
		} else {
			cnt[0]++
		}
	}
	var res nearMVs
	if cnt[3] > 0 && near[n] == near[1] {
		cnt[1]++
	}
	if cnt[2] > cnt[1] {
		cnt[1], cnt[2] = cnt[2], cnt[1]
		near[1], near[2] = near[2], near[1]
	}
	res.cnt = cnt
	res.nearest = clampMV2(near[1], e)
	res.near = clampMV2(near[2], e)
	bestIdx := 0
	if cnt[1] >= cnt[0] {
		bestIdx = 1
	}
	res.best = clampMV2(near[bestIdx], e)
	if above.yMode == modeSplit {
		res.splitCnt += 2
	}
	if left.yMode == modeSplit {
		res.splitCnt += 2
	}
	if aboveLeft.yMode == modeSplit {
		res.splitCnt++
	}
	return res
}

// interModeCost is the cost of signalling mode (ZERO, NEAREST, NEAR, NEW)
// with the near-vector context.
func interModeCost(n *nearMVs, mode uint8) int32 {
	p0 := modeContexts[n.cnt[0]][0]
	if mode == modeZero {
		return costBool(false, p0)
	}
	c := costBool(true, p0)
	p1 := modeContexts[n.cnt[1]][1]
	if mode == modeNearest {
		return c + costBool(false, p1)
	}
	c += costBool(true, p1)
	p2 := modeContexts[n.cnt[2]][2]
	if mode == modeNear {
		return c + costBool(false, p2)
	}
	return c + costBool(true, p2) + costBool(false, modeContexts[n.splitCnt][3])
}

// putInterMode writes the mode tree (libvpx vp8_mv_ref_tree).
func putInterMode(e *boolEncoder, n *nearMVs, mode uint8) {
	e.putBool(mode != modeZero, modeContexts[n.cnt[0]][0])
	if mode == modeZero {
		return
	}
	e.putBool(mode != modeNearest, modeContexts[n.cnt[1]][1])
	if mode == modeNearest {
		return
	}
	e.putBool(mode != modeNear, modeContexts[n.cnt[2]][2])
	if mode == modeNear {
		return
	}
	e.putBool(false, modeContexts[n.splitCnt][3]) // NEWMV (no SPLITMV)
}

// maxMVDiff bounds |vector - best| in quarter pels (10-bit long form).
const maxMVDiff = 1023

// putMVComponent is libvpx encode_mvcomponent for v in quarter pels.
func putMVComponent(e *boolEncoder, v int, p *[mvpCount]uint8) {
	x := v
	if x < 0 {
		x = -x
	}
	if x < 8 {
		e.putBool(false, p[mvpIsShort])
		e.putTree(smallMVCT, p[mvpShort:mvpShort+7], x)
	} else {
		e.putBool(true, p[mvpIsShort])
		for i := 0; i < 3; i++ {
			e.putBool((x>>uint(i))&1 != 0, p[mvpBits+i])
		}
		for i := mvLongBits - 1; i > 3; i-- {
			e.putBool((x>>uint(i))&1 != 0, p[mvpBits+i])
		}
		if x&0xfff0 != 0 {
			e.putBool((x>>3)&1 != 0, p[mvpBits+3])
		}
	}
	if x != 0 {
		e.putBool(v < 0, p[mvpSign])
	}
}

func mvComponentCost(v int, p *[mvpCount]uint8) int32 {
	x := v
	if x < 0 {
		x = -x
	}
	var c int32
	if x < 8 {
		c = costBool(false, p[mvpIsShort]) + treeCost(smallMVCT, p[mvpShort:mvpShort+7], x)
	} else {
		c = costBool(true, p[mvpIsShort])
		for i := 0; i < 3; i++ {
			c += costBool((x>>uint(i))&1 != 0, p[mvpBits+i])
		}
		for i := mvLongBits - 1; i > 3; i-- {
			c += costBool((x>>uint(i))&1 != 0, p[mvpBits+i])
		}
		if x&0xfff0 != 0 {
			c += costBool((x>>3)&1 != 0, p[mvpBits+3])
		}
	}
	if x != 0 {
		c += costBool(v < 0, p[mvpSign])
	}
	return c
}

// mvCostTab[comp][d+maxMVDiff] is the cost of a vector difference
// component d (quarter pels) with the default probabilities (the encoder
// never updates them: every frame starts from the defaults).
var mvCostTab [2][2*maxMVDiff + 1]int32

func init() {
	for comp := 0; comp < 2; comp++ {
		for d := -maxMVDiff; d <= maxMVDiff; d++ {
			mvCostTab[comp][d+maxMVDiff] = mvComponentCost(d, &defaultMVProbs[comp])
		}
	}
}

// mvCost is the cost of coding m relative to best (both in 1/8 pel, even).
func mvCost(m, best mv) int32 {
	dr := (int(m.row) - int(best.row)) >> 1
	dc := (int(m.col) - int(best.col)) >> 1
	if dr < -maxMVDiff || dr > maxMVDiff || dc < -maxMVDiff || dc > maxMVDiff {
		return 1 << 20
	}
	return mvCostTab[0][dr+maxMVDiff] + mvCostTab[1][dc+maxMVDiff]
}

func putMV(e *boolEncoder, m, best mv) {
	putMVComponent(e, (int(m.row)-int(best.row))>>1, &defaultMVProbs[0])
	putMVComponent(e, (int(m.col)-int(best.col))>>1, &defaultMVProbs[1])
}

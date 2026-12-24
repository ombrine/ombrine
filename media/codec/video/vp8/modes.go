// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// mv is a motion vector in 1/8 luma pixels (luma vectors are quarter-pel,
// stored doubled), int16 like libvpx's MV so overflow behaves the same.
type mv struct {
	row, col int16
}

func (m mv) isZero() bool { return m.row == 0 && m.col == 0 }

// mbInfo is the per-macroblock mode info (libvpx MODE_INFO). The array
// has a border row above and a border column on the left (all zero:
// DC_PRED, intra, zero MV), as libvpx's mip.
type mbInfo struct {
	yMode        uint8
	uvMode       uint8
	ref          uint8
	segment      uint8 // persists across frames unless updated
	skip         bool  // no non-zero coefficients (after token decoding)
	needClamp    bool
	partitioning uint8
	mv           mv
	bmodes       [16]uint8
	bmvs         [16]mv
}

// edges in 1/8 pel of a macroblock (libvpx mb_to_*_edge).
type mbEdges struct {
	left, right, top, bottom int
}

func (fs *frameState) edges(r, c int) mbEdges {
	return mbEdges{
		left:   -((c * 16) << 3),
		right:  ((fs.mbCols - 1 - c) * 16) << 3,
		top:    -((r * 16) << 3),
		bottom: ((fs.mbRows - 1 - r) * 16) << 3,
	}
}

// parseModes decodes the mode info of macroblock row r from the first
// partition (libvpx vp8_decode_mode_mvs for one row).
func (fs *frameState) parseModes(r int) {
	br := &fs.br
	h := &fs.h
	stride := fs.mbCols + 1
	base := (r+1)*stride + 1
	for c := 0; c < fs.mbCols; c++ {
		mi := &fs.mbs[base+c]
		if fs.seg.updateMap {
			p := &fs.seg.treeProbs
			if br.readBool(p[0]) {
				mi.segment = uint8(2 + br.read(p[2]))
			} else {
				mi.segment = uint8(br.read(p[1]))
			}
		} else if h.keyFrame {
			mi.segment = 0
		}
		mi.skip = false
		if h.mbNoCoeffSkip {
			mi.skip = br.readBool(h.probSkip)
		}
		if h.keyFrame {
			fs.parseKFModes(mi, base+c)
		} else {
			fs.parseInterModes(mi, base+c, r, c)
		}
	}
}

// bmodeFromMB maps a neighbouring macroblock's mode to the subblock mode
// used as a context (libvpx above_block_mode / left_block_mode).
func bmodeFromMB(m *mbInfo, b int) uint8 {
	switch m.yMode {
	case modeBPred:
		return m.bmodes[b]
	case modeDC:
		return bDC
	case modeV:
		return bVE
	case modeH:
		return bHE
	case modeTM:
		return bTM
	}
	return bDC
}

func (fs *frameState) parseKFModes(mi *mbInfo, idx int) {
	br := &fs.br
	mi.ref = refIntra
	mi.mv = mv{}
	mi.needClamp = false
	mi.yMode = uint8(br.readTree(kfYmodeTree, kfYmodeProbs[:]))
	if mi.yMode == modeBPred {
		above := &fs.mbs[idx-fs.mbCols-1]
		left := &fs.mbs[idx-1]
		for i := 0; i < 16; i++ {
			var a, l uint8
			if i < 4 {
				a = bmodeFromMB(above, i+12)
			} else {
				a = mi.bmodes[i-4]
			}
			if i&3 == 0 {
				l = bmodeFromMB(left, i+3)
			} else {
				l = mi.bmodes[i-1]
			}
			mi.bmodes[i] = uint8(br.readTree(bmodeTree, kfBmodeProbs[a][l][:]))
		}
	}
	mi.uvMode = uint8(br.readTree(uvModeTree, kfUVModeProbs[:]))
}

// readMVComponent is libvpx read_mvcomponent.
func readMVComponent(br *boolDecoder, p *[mvpCount]uint8) int {
	x := 0
	if br.readBool(p[mvpIsShort]) {
		for i := 0; i < 3; i++ {
			x += br.read(p[mvpBits+i]) << uint(i)
		}
		for i := mvLongBits - 1; i > 3; i-- {
			x += br.read(p[mvpBits+i]) << uint(i)
		}
		if x&0xfff0 == 0 || br.readBool(p[mvpBits+3]) {
			x += 8
		}
	} else {
		x = br.readTree(smallMVTree, p[mvpShort:mvpShort+7])
	}
	if x != 0 && br.readBool(p[mvpSign]) {
		x = -x
	}
	return x
}

func (fs *frameState) readMV(best mv) mv {
	row := readMVComponent(&fs.br, &fs.fc.mv[0]) * 2
	col := readMVComponent(&fs.br, &fs.fc.mv[1]) * 2
	return mv{row: int16(row + int(best.row)), col: int16(col + int(best.col))}
}

// clampMV2 is libvpx vp8_clamp_mv2 (bounds with a 16-pixel margin).
func clampMV2(m mv, e *mbEdges) mv {
	col, row := int(m.col), int(m.row)
	if col < e.left-128 {
		col = e.left - 128
	} else if col > e.right+128 {
		col = e.right + 128
	}
	if row < e.top-128 {
		row = e.top - 128
	} else if row > e.bottom+128 {
		row = e.bottom + 128
	}
	return mv{row: int16(row), col: int16(col)}
}

func mvOutOfBounds(m mv, e *mbEdges) bool {
	col, row := int(m.col), int(m.row)
	return col < e.left-128 || col > e.right+128 || row < e.top-128 || row > e.bottom+128
}

func (fs *frameState) parseInterModes(mi *mbInfo, idx, r, c int) {
	br := &fs.br
	h := &fs.h
	if !br.readBool(h.probIntra) {
		// Intra macroblock in an inter frame.
		mi.ref = refIntra
		mi.mv = mv{}
		mi.needClamp = false
		mi.yMode = uint8(br.readTree(ymodeTree, fs.fc.ymode[:]))
		if mi.yMode == modeBPred {
			for i := 0; i < 16; i++ {
				mi.bmodes[i] = uint8(br.readTree(bmodeTree, bmodeProbs[:]))
			}
		}
		mi.uvMode = uint8(br.readTree(uvModeTree, fs.fc.uvMode[:]))
		return
	}
	mi.ref = refLast
	if br.readBool(h.probLast) {
		mi.ref = uint8(refGolden + br.read(h.probGolden))
	}
	mi.needClamp = false
	stride := fs.mbCols + 1
	above := &fs.mbs[idx-stride]
	left := &fs.mbs[idx-1]
	aboveLeft := &fs.mbs[idx-stride-1]
	sb := &h.signBias
	var near [4]mv
	var cnt [4]int
	n := 0
	bias := func(m mv, ref uint8) mv {
		if sb[ref] != sb[mi.ref] {
			m.row, m.col = -m.row, -m.col
		}
		return m
	}
	if above.ref != refIntra {
		if !above.mv.isZero() {
			n++
			near[n] = bias(above.mv, above.ref)
			cnt[n] += 2
		} else {
			cnt[0] += 2
		}
	}
	if left.ref != refIntra {
		if !left.mv.isZero() {
			m := bias(left.mv, left.ref)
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
			m := bias(aboveLeft.mv, aboveLeft.ref)
			if m != near[n] {
				n++
				near[n] = m
			}
			cnt[n]++
		} else {
			cnt[0]++
		}
	}
	e := fs.edges(r, c)
	if !br.readBool(modeContexts[cnt[0]][0]) {
		mi.yMode = modeZero
		mi.mv = mv{}
		return
	}
	// Merge above-left with nearest when there are three distinct MVs.
	if cnt[3] > 0 && near[n] == near[1] {
		cnt[1]++
	}
	if cnt[2] > cnt[1] {
		cnt[1], cnt[2] = cnt[2], cnt[1]
		near[1], near[2] = near[2], near[1]
	}
	if !br.readBool(modeContexts[cnt[1]][1]) {
		mi.yMode = modeNearest
		mi.mv = clampMV2(near[1], &e)
		return
	}
	if !br.readBool(modeContexts[cnt[2]][2]) {
		mi.yMode = modeNear
		mi.mv = clampMV2(near[2], &e)
		return
	}
	bestIdx := 0
	if cnt[1] >= cnt[0] {
		bestIdx = 1
	}
	best := clampMV2(near[bestIdx], &e)
	splitCnt := 0
	if above.yMode == modeSplit {
		splitCnt += 2
	}
	if left.yMode == modeSplit {
		splitCnt += 2
	}
	if aboveLeft.yMode == modeSplit {
		splitCnt++
	}
	if br.readBool(modeContexts[splitCnt][3]) {
		fs.parseSplitMV(mi, left, above, best, &e)
		mi.mv = mi.bmvs[15]
		mi.yMode = modeSplit
		return
	}
	mi.mv = fs.readMV(best)
	mi.needClamp = mvOutOfBounds(mi.mv, &e)
	mi.yMode = modeNew
}

// parseSplitMV is libvpx decode_split_mv.
func (fs *frameState) parseSplitMV(mi, left, above *mbInfo, best mv, e *mbEdges) {
	br := &fs.br
	s, num := 3, 16
	if br.readBool(110) {
		s, num = 2, 4
		if br.readBool(111) {
			s, num = br.read(150), 2
		}
	}
	fill := mbSplitFillCount[s]
	for j := 0; j < num; j++ {
		k := int(mbSplitOffset[s][j])
		var lm, am mv
		if k&3 == 0 {
			if left.yMode != modeSplit {
				lm = left.mv
			} else {
				lm = left.bmvs[k+3]
			}
		} else {
			lm = mi.bmvs[k-1]
		}
		if k>>2 == 0 {
			if above.yMode != modeSplit {
				am = above.mv
			} else {
				am = above.bmvs[k+12]
			}
		} else {
			am = mi.bmvs[k-4]
		}
		ctx := 0
		if am.isZero() {
			ctx |= 4
		}
		if lm.isZero() {
			ctx |= 2
		}
		if lm == am {
			ctx |= 1
		}
		p := &subMVRefProbs[ctx]
		var bm mv
		if !br.readBool(p[0]) {
			bm = lm
		} else if !br.readBool(p[1]) {
			bm = am
		} else if br.readBool(p[2]) {
			bm = fs.readMV(best)
		}
		if mvOutOfBounds(bm, e) {
			mi.needClamp = true
		}
		for _, b := range mbSplitFill[s][j*fill : j*fill+fill] {
			mi.bmvs[b] = bm
		}
	}
	mi.partitioning = uint8(s)
}

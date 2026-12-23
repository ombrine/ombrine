package vp9

import "browser/media/codec/video"

// ---- segment ids ----

func (t *tileState) setSegmentID(bc *blockCtx, id uint8) {
	fs := t.fs
	for y := 0; y < bc.yMis; y++ {
		m := fs.segCur[(bc.miRow+y)*fs.miCols+bc.miCol:]
		for x := 0; x < bc.xMis; x++ {
			m[x] = id
		}
	}
}

func (t *tileState) copySegmentID(bc *blockCtx) {
	fs := t.fs
	for y := 0; y < bc.yMis; y++ {
		o := (bc.miRow+y)*fs.miCols + bc.miCol
		copy(fs.segCur[o:o+bc.xMis], fs.segPrev[o:o+bc.xMis])
	}
}

func (t *tileState) predictedSegmentID(bc *blockCtx) uint8 {
	fs := t.fs
	id := uint8(maxSegments - 1)
	for y := 0; y < bc.yMis; y++ {
		m := fs.segPrev[(bc.miRow+y)*fs.miCols+bc.miCol:]
		for x := 0; x < bc.xMis; x++ {
			if m[x] < id {
				id = m[x]
			}
		}
	}
	return id & 7
}

func (t *tileState) readIntraSegmentID(bc *blockCtx) uint8 {
	seg := &t.fs.d.seg
	if !seg.enabled {
		return 0
	}
	if !seg.updateMap {
		t.copySegmentID(bc)
		return 0
	}
	id := uint8(t.bd.readTree(segmentTree[:], seg.treeProbs[:]))
	t.setSegmentID(bc, id)
	return id
}

func (t *tileState) readInterSegmentID(bc *blockCtx) uint8 {
	seg := &t.fs.d.seg
	if !seg.enabled {
		return 0
	}
	pred := t.predictedSegmentID(bc)
	if !seg.updateMap {
		t.copySegmentID(bc)
		return pred
	}
	var id uint8
	if seg.temporalUpdate {
		ctx := 0
		if bc.above != nil && bc.above.segPred {
			ctx++
		}
		if bc.left != nil && bc.left.segPred {
			ctx++
		}
		bc.b.segPred = t.bd.read(int(seg.predProbs[ctx])) != 0
		if bc.b.segPred {
			id = pred
		} else {
			id = uint8(t.bd.readTree(segmentTree[:], seg.treeProbs[:]))
		}
	} else {
		id = uint8(t.bd.readTree(segmentTree[:], seg.treeProbs[:]))
	}
	t.setSegmentID(bc, id)
	return id
}

func (t *tileState) readSkip(bc *blockCtx) bool {
	fs := t.fs
	if fs.d.seg.active(int(bc.b.segID), segLvlSkip) {
		return true
	}
	ctx := 0
	if bc.above != nil && bc.above.skip {
		ctx++
	}
	if bc.left != nil && bc.left.skip {
		ctx++
	}
	s := t.bd.read(int(fs.fc.skip[ctx]))
	if fs.counting {
		t.counts.skip[ctx][s]++
	}
	return s != 0
}

func (t *tileState) readTxSize(bc *blockCtx, allowSelect bool) uint8 {
	fs := t.fs
	bsize := bc.b.bsize
	maxTx := maxTxSize[bsize]
	if allowSelect && fs.txMode == txModeSelect && bsize >= block8x8 {
		// get_tx_size_context
		aboveCtx, leftCtx := int(maxTx), int(maxTx)
		if bc.above != nil && !bc.above.skip {
			aboveCtx = int(bc.above.txSize)
		}
		if bc.left != nil && !bc.left.skip {
			leftCtx = int(bc.left.txSize)
		}
		if bc.left == nil {
			leftCtx = aboveCtx
		}
		if bc.above == nil {
			aboveCtx = leftCtx
		}
		ctx := 0
		if aboveCtx+leftCtx > int(maxTx) {
			ctx = 1
		}
		fc := fs.fc
		var tx int
		switch maxTx {
		case tx8x8:
			tx = t.bd.read(int(fc.tx8x8[ctx][0]))
			if fs.counting {
				t.counts.tx8x8[ctx][tx]++
			}
		case tx16x16:
			p := &fc.tx16x16[ctx]
			tx = t.bd.read(int(p[0]))
			if tx != tx4x4 {
				tx += t.bd.read(int(p[1]))
			}
			if fs.counting {
				t.counts.tx16x16[ctx][tx]++
			}
		default:
			p := &fc.tx32x32[ctx]
			tx = t.bd.read(int(p[0]))
			if tx != tx4x4 {
				tx += t.bd.read(int(p[1]))
				if tx != tx8x8 {
					tx += t.bd.read(int(p[2]))
				}
			}
			if fs.counting {
				t.counts.tx32x32[ctx][tx]++
			}
		}
		return uint8(tx)
	}
	b := txModeToBiggest[fs.txMode]
	if maxTx < b {
		return maxTx
	}
	return b
}

// ---- intra frames ----

func leftBlockMode(cur, left *blockInfo, b int) uint8 {
	if b == 0 || b == 2 {
		if left == nil || left.isInter {
			return dcPred
		}
		return left.yModeAt(b + 1)
	}
	return cur.subModes[b-1]
}

func aboveBlockMode(cur, above *blockInfo, b int) uint8 {
	if b == 0 || b == 1 {
		if above == nil || above.isInter {
			return dcPred
		}
		return above.yModeAt(b + 2)
	}
	return cur.subModes[b-2]
}

func (t *tileState) readKFYMode(bc *blockCtx, blk int) uint8 {
	a := aboveBlockMode(bc.b, bc.above, blk)
	l := leftBlockMode(bc.b, bc.left, blk)
	return uint8(t.bd.readTree(intraModeTree[:], kfYModeProb[a][l][:]))
}

// readIntraFrameModeInfo is read_intra_frame_mode_info (key frames and
// intra-only frames).
func (t *tileState) readIntraFrameModeInfo(bc *blockCtx) {
	b := bc.b
	b.segID = t.readIntraSegmentID(bc)
	b.skip = t.readSkip(bc)
	b.txSize = t.readTxSize(bc, true)
	b.refFrame = [2]int8{refIntra, refNone}
	b.isInter = false
	switch b.bsize {
	case block4x4:
		for i := 0; i < 4; i++ {
			b.subModes[i] = t.readKFYMode(bc, i)
		}
		b.yMode = b.subModes[3]
	case block4x8:
		m := t.readKFYMode(bc, 0)
		b.subModes[0], b.subModes[2] = m, m
		m = t.readKFYMode(bc, 1)
		b.subModes[1], b.subModes[3] = m, m
		b.yMode = m
	case block8x4:
		m := t.readKFYMode(bc, 0)
		b.subModes[0], b.subModes[1] = m, m
		m = t.readKFYMode(bc, 2)
		b.subModes[2], b.subModes[3] = m, m
		b.yMode = m
	default:
		b.yMode = t.readKFYMode(bc, 0)
	}
	b.uvMode = uint8(t.bd.readTree(intraModeTree[:], kfUVModeProb[b.yMode][:]))
}

// ---- inter frames ----

func (t *tileState) readIntraModeY(sizeGroup int) uint8 {
	fs := t.fs
	m := t.bd.readTree(intraModeTree[:], fs.fc.yMode[sizeGroup][:])
	if fs.counting {
		t.counts.yMode[sizeGroup][m]++
	}
	return uint8(m)
}

func (t *tileState) readIntraBlockModeInfo(bc *blockCtx) {
	b := bc.b
	fs := t.fs
	switch b.bsize {
	case block4x4:
		for i := 0; i < 4; i++ {
			b.subModes[i] = t.readIntraModeY(0)
		}
		b.yMode = b.subModes[3]
	case block4x8:
		m := t.readIntraModeY(0)
		b.subModes[0], b.subModes[2] = m, m
		m = t.readIntraModeY(0)
		b.subModes[1], b.subModes[3] = m, m
		b.yMode = m
	case block8x4:
		m := t.readIntraModeY(0)
		b.subModes[0], b.subModes[1] = m, m
		m = t.readIntraModeY(0)
		b.subModes[2], b.subModes[3] = m, m
		b.yMode = m
	default:
		b.yMode = t.readIntraModeY(int(sizeGroup[b.bsize]))
	}
	uv := t.bd.readTree(intraModeTree[:], fs.fc.uvMode[b.yMode][:])
	if fs.counting {
		t.counts.uvMode[b.yMode][uv]++
	}
	b.uvMode = uint8(uv)
	b.filter = 3 // SWITCHABLE_FILTERS: excluded from interp contexts
	b.refFrame = [2]int8{refIntra, refNone}
}

func (t *tileState) readIsInter(bc *blockCtx) bool {
	fs := t.fs
	seg := &fs.d.seg
	sid := int(bc.b.segID)
	if seg.active(sid, segLvlRefFrame) {
		return seg.featureData[sid][segLvlRefFrame] != refIntra
	}
	// get_intra_inter_context
	ctx := 0
	a, l := bc.above, bc.left
	switch {
	case a != nil && l != nil:
		ai, li := !a.isInter, !l.isInter
		if ai && li {
			ctx = 3
		} else if ai || li {
			ctx = 1
		}
	case a != nil:
		ctx = 2 * b2i(!a.isInter)
	case l != nil:
		ctx = 2 * b2i(!l.isInter)
	}
	v := t.bd.read(int(fs.fc.intraInter[ctx]))
	if fs.counting {
		t.counts.intraInter[ctx][v]++
	}
	return v != 0
}

// readInterFrameModeInfo is read_inter_frame_mode_info.
func (t *tileState) readInterFrameModeInfo(bc *blockCtx) error {
	b := bc.b
	b.segID = t.readInterSegmentID(bc)
	b.skip = t.readSkip(bc)
	inter := t.readIsInter(bc)
	b.isInter = inter
	b.txSize = t.readTxSize(bc, !b.skip || !inter)
	if inter {
		return t.readInterBlockModeInfo(bc)
	}
	t.readIntraBlockModeInfo(bc)
	return nil
}

func (t *tileState) compRefContext(bc *blockCtx) int {
	fs := t.fs
	a, l := bc.above, bc.left
	fixIdx := b2i(fs.h.signBias[fs.compFixedRef])
	varIdx := 1 - fixIdx
	var1 := int8(fs.compVarRef[1])
	var0 := int8(fs.compVarRef[0])
	fixed := int8(fs.compFixedRef)
	switch {
	case a != nil && l != nil:
		ai, li := !a.isInter, !l.isInter
		if ai && li {
			return 2
		}
		if ai || li {
			e := a
			if ai {
				e = l
			}
			if !e.hasSecondRef() {
				return 1 + 2*b2i(e.refFrame[0] != var1)
			}
			return 1 + 2*b2i(e.refFrame[varIdx] != var1)
		}
		lsg, asg := !l.hasSecondRef(), !a.hasSecondRef()
		vrfa := a.refFrame[varIdx]
		if asg {
			vrfa = a.refFrame[0]
		}
		vrfl := l.refFrame[varIdx]
		if lsg {
			vrfl = l.refFrame[0]
		}
		switch {
		case vrfa == vrfl && var1 == vrfa:
			return 0
		case lsg && asg:
			if (vrfa == fixed && vrfl == var0) || (vrfl == fixed && vrfa == var0) {
				return 4
			}
			if vrfa == vrfl {
				return 3
			}
			return 1
		case lsg || asg:
			vrfc, rfs := vrfl, vrfa
			if lsg {
				vrfc = vrfa
			}
			if !asg {
				rfs = vrfl
			}
			if vrfc == var1 && rfs != var1 {
				return 1
			}
			if rfs == var1 && vrfc != var1 {
				return 2
			}
			return 4
		case vrfa == vrfl:
			return 4
		default:
			return 2
		}
	case a != nil || l != nil:
		e := a
		if e == nil {
			e = l
		}
		if !e.isInter {
			return 2
		}
		if e.hasSecondRef() {
			return 4 * b2i(e.refFrame[varIdx] != var1)
		}
		return 3 * b2i(e.refFrame[0] != var1)
	}
	return 2
}

func singleRefP1Context(a, l *blockInfo) int {
	switch {
	case a != nil && l != nil:
		ai, li := !a.isInter, !l.isInter
		if ai && li {
			return 2
		}
		if ai || li {
			e := a
			if ai {
				e = l
			}
			if !e.hasSecondRef() {
				return 4 * b2i(e.refFrame[0] == refLast)
			}
			return 1 + b2i(e.refFrame[0] == refLast || e.refFrame[1] == refLast)
		}
		ah, lh := a.hasSecondRef(), l.hasSecondRef()
		a0, a1, l0, l1 := a.refFrame[0], a.refFrame[1], l.refFrame[0], l.refFrame[1]
		if ah && lh {
			return 1 + b2i(a0 == refLast || a1 == refLast || l0 == refLast || l1 == refLast)
		}
		if ah || lh {
			rfs, crf1, crf2 := a0, l0, l1
			if ah {
				rfs, crf1, crf2 = l0, a0, a1
			}
			if rfs == refLast {
				return 3 + b2i(crf1 == refLast || crf2 == refLast)
			}
			return b2i(crf1 == refLast || crf2 == refLast)
		}
		return 2*b2i(a0 == refLast) + 2*b2i(l0 == refLast)
	case a != nil || l != nil:
		e := a
		if e == nil {
			e = l
		}
		if !e.isInter {
			return 2
		}
		if !e.hasSecondRef() {
			return 4 * b2i(e.refFrame[0] == refLast)
		}
		return 1 + b2i(e.refFrame[0] == refLast || e.refFrame[1] == refLast)
	}
	return 2
}

func singleRefP2Context(a, l *blockInfo) int {
	switch {
	case a != nil && l != nil:
		ai, li := !a.isInter, !l.isInter
		if ai && li {
			return 2
		}
		if ai || li {
			e := a
			if ai {
				e = l
			}
			if !e.hasSecondRef() {
				if e.refFrame[0] == refLast {
					return 3
				}
				return 4 * b2i(e.refFrame[0] == refGolden)
			}
			return 1 + 2*b2i(e.refFrame[0] == refGolden || e.refFrame[1] == refGolden)
		}
		ah, lh := a.hasSecondRef(), l.hasSecondRef()
		a0, a1, l0, l1 := a.refFrame[0], a.refFrame[1], l.refFrame[0], l.refFrame[1]
		if ah && lh {
			if a0 == l0 && a1 == l1 {
				return 3 * b2i(a0 == refGolden || a1 == refGolden || l0 == refGolden || l1 == refGolden)
			}
			return 2
		}
		if ah || lh {
			rfs, crf1, crf2 := a0, l0, l1
			if ah {
				rfs, crf1, crf2 = l0, a0, a1
			}
			if rfs == refGolden {
				return 3 + b2i(crf1 == refGolden || crf2 == refGolden)
			}
			if rfs == refAltref {
				return b2i(crf1 == refGolden || crf2 == refGolden)
			}
			return 1 + 2*b2i(crf1 == refGolden || crf2 == refGolden)
		}
		if a0 == refLast && l0 == refLast {
			return 3
		}
		if a0 == refLast || l0 == refLast {
			e0 := a0
			if a0 == refLast {
				e0 = l0
			}
			return 4 * b2i(e0 == refGolden)
		}
		return 2*b2i(a0 == refGolden) + 2*b2i(l0 == refGolden)
	case a != nil || l != nil:
		e := a
		if e == nil {
			e = l
		}
		if !e.isInter || (e.refFrame[0] == refLast && !e.hasSecondRef()) {
			return 2
		}
		if !e.hasSecondRef() {
			return 4 * b2i(e.refFrame[0] == refGolden)
		}
		return 3 * b2i(e.refFrame[0] == refGolden || e.refFrame[1] == refGolden)
	}
	return 2
}

func (t *tileState) compInterContext(bc *blockCtx) int {
	fs := t.fs
	a, l := bc.above, bc.left
	fixed := int8(fs.compFixedRef)
	switch {
	case a != nil && l != nil:
		if !a.hasSecondRef() && !l.hasSecondRef() {
			return b2i(a.refFrame[0] == fixed) ^ b2i(l.refFrame[0] == fixed)
		}
		if !a.hasSecondRef() {
			return 2 + b2i(a.refFrame[0] == fixed || !a.isInter)
		}
		if !l.hasSecondRef() {
			return 2 + b2i(l.refFrame[0] == fixed || !l.isInter)
		}
		return 4
	case a != nil || l != nil:
		e := a
		if e == nil {
			e = l
		}
		if !e.hasSecondRef() {
			return b2i(e.refFrame[0] == fixed)
		}
		return 3
	}
	return 1
}

func (t *tileState) readRefFrames(bc *blockCtx) {
	fs := t.fs
	b := bc.b
	seg := &fs.d.seg
	sid := int(b.segID)
	if seg.active(sid, segLvlRefFrame) {
		b.refFrame = [2]int8{int8(seg.featureData[sid][segLvlRefFrame]), refNone}
		return
	}
	mode := fs.referenceMode
	if mode == referenceModeSelect {
		ctx := t.compInterContext(bc)
		mode = t.bd.read(int(fs.fc.compInter[ctx]))
		if fs.counting {
			t.counts.compInter[ctx][mode]++
		}
	}
	if mode == compoundReference {
		idx := b2i(fs.h.signBias[fs.compFixedRef])
		ctx := t.compRefContext(bc)
		bit := t.bd.read(int(fs.fc.compRef[ctx]))
		if fs.counting {
			t.counts.compRef[ctx][bit]++
		}
		b.refFrame[idx] = int8(fs.compFixedRef)
		b.refFrame[1-idx] = int8(fs.compVarRef[bit])
		return
	}
	ctx0 := singleRefP1Context(bc.above, bc.left)
	bit0 := t.bd.read(int(fs.fc.singleRef[ctx0][0]))
	if fs.counting {
		t.counts.singleRef[ctx0][0][bit0]++
	}
	if bit0 != 0 {
		ctx1 := singleRefP2Context(bc.above, bc.left)
		bit1 := t.bd.read(int(fs.fc.singleRef[ctx1][1]))
		if fs.counting {
			t.counts.singleRef[ctx1][1][bit1]++
		}
		if bit1 != 0 {
			b.refFrame[0] = refAltref
		} else {
			b.refFrame[0] = refGolden
		}
	} else {
		b.refFrame[0] = refLast
	}
	b.refFrame[1] = refNone
}

func (t *tileState) readInterMode(ctx int) uint8 {
	fs := t.fs
	m := t.bd.readTree(interModeTree[:], fs.fc.interMode[ctx][:])
	if fs.counting {
		t.counts.interMode[ctx][m]++
	}
	return uint8(nearestMv + m)
}

func (t *tileState) readSwitchableFilter(bc *blockCtx) uint8 {
	fs := t.fs
	lt, at := uint8(3), uint8(3) // SWITCHABLE_FILTERS when unavailable
	if bc.left != nil {
		lt = bc.left.filter
	}
	if bc.above != nil {
		at = bc.above.filter
	}
	var ctx int
	switch {
	case lt == at:
		ctx = int(lt)
	case lt == 3:
		ctx = int(at)
	case at == 3:
		ctx = int(lt)
	default:
		ctx = 3
	}
	if ctx > 3 {
		ctx = 3
	}
	f := t.bd.readTree(switchableInterpTree[:], fs.fc.switchableInterp[ctx][:])
	if fs.counting {
		t.counts.switchableInterp[ctx][f]++
	}
	return uint8(f)
}

func useMVHP(m mv) bool {
	return abs16(m.row) < 64 && abs16(m.col) < 64
}

func abs16(v int16) int {
	if v < 0 {
		return -int(v)
	}
	return int(v)
}

func lowerMVPrecision(m *mv, allowHP bool) {
	if !(allowHP && useMVHP(*m)) {
		if m.row&1 != 0 {
			if m.row > 0 {
				m.row--
			} else {
				m.row++
			}
		}
		if m.col&1 != 0 {
			if m.col > 0 {
				m.col--
			} else {
				m.col++
			}
		}
	}
}

func (t *tileState) readMVComponent(comp int, useHP bool) int {
	fs := t.fs
	p := &fs.fc.mvComp[comp]
	sign := t.bd.read(int(p.sign))
	class := t.bd.readTree(mvClassTree[:], p.classes[:])
	class0 := class == 0
	var mag, d, fr, hp int
	if class0 {
		d = t.bd.read(int(p.class0[0]))
		mag = 0
	} else {
		n := class // CLASS0_BITS (1) + class - 1
		for i := 0; i < n; i++ {
			d |= t.bd.read(int(p.bits[i])) << uint(i)
		}
		mag = 2 << uint(class+2)
	}
	if class0 {
		fr = t.bd.readTree(mvFPTree[:], p.class0FP[d][:])
	} else {
		fr = t.bd.readTree(mvFPTree[:], p.fp[:])
	}
	hp = 1
	if useHP {
		if class0 {
			hp = t.bd.read(int(p.class0HP))
		} else {
			hp = t.bd.read(int(p.hp))
		}
	}
	mag += ((d << 3) | (fr << 1) | hp) + 1
	if sign != 0 {
		return -mag
	}
	return mag
}

func (t *tileState) incMVComponent(v int, comp int) {
	c := &t.counts.mvComp[comp]
	s := 0
	if v < 0 {
		s = 1
		v = -v
	}
	c.sign[s]++
	z := v - 1
	var class int
	if z >= 2*4096 {
		class = 10
	} else {
		class = mvLog2(z >> 3)
	}
	c.classes[class]++
	base := 0
	if class != 0 {
		base = 2 << uint(class+2)
	}
	o := z - base
	d := o >> 3
	f := (o >> 1) & 3
	e := o & 1
	if class == 0 {
		c.class0[d&1]++
		c.class0FP[d&1][f]++
		c.class0HP[e]++
	} else {
		nb := class // class + CLASS0_BITS - 1
		for i := 0; i < nb && i < 10; i++ {
			c.bits[i][(d>>uint(i))&1]++
		}
		c.fp[f]++
		c.hp[e]++
	}
}

// mvLog2 is log_in_base_2 for 0..1023 (floor(log2(v)), 0 for 0).
func mvLog2(v int) int {
	n := 0
	for v > 1 {
		v >>= 1
		n++
	}
	return n
}

const (
	mvLow = -(1 << 14)
	mvUpp = (1 << 14) - 1
)

// readMV is read_mv; it returns false when the result is out of range.
func (t *tileState) readMV(ref mv, allowHP bool) (mv, bool) {
	fs := t.fs
	joint := t.bd.readTree(mvJointTree[:], fs.fc.mvJoints[:])
	useHP := allowHP && useMVHP(ref)
	var dr, dc int
	if joint == 2 || joint == 3 { // MV_JOINT_HZVNZ, HNZVNZ: vertical nonzero
		dr = t.readMVComponent(0, useHP)
	}
	if joint == 1 || joint == 3 { // horizontal nonzero
		dc = t.readMVComponent(1, useHP)
	}
	if fs.counting {
		t.counts.mvJoints[joint]++
		if dr != 0 {
			t.incMVComponent(dr, 0)
		}
		if dc != 0 {
			t.incMVComponent(dc, 1)
		}
	}
	r := int(ref.row) + dr
	c := int(ref.col) + dc
	ok := r > mvLow && r < mvUpp && c > mvLow && c < mvUpp
	return mv{int16(r), int16(c)}, ok
}

// readInterBlockModeInfo is read_inter_block_mode_info.
func (t *tileState) readInterBlockModeInfo(bc *blockCtx) error {
	fs := t.fs
	b := bc.b
	allowHP := fs.h.allowHP
	t.readRefFrames(bc)
	for i := 0; i < 2; i++ {
		rf := b.refFrame[i]
		if rf > refAltref {
			return video.Corruptf("vp9: invalid reference frame")
		}
		if rf > refIntra && (fs.refs[rf-1] == nil || !fs.sf[rf-1].valid()) {
			return video.Corruptf("vp9: reference frame has invalid dimensions")
		}
	}
	isCompound := b.hasSecondRef()
	search := &mvRefBlocks[b.bsize]
	modeCtx := t.modeContext(bc, search)

	if fs.d.seg.active(int(b.segID), segLvlSkip) {
		b.yMode = zeroMv
		if b.bsize < block8x8 {
			return video.Unsupportedf("vp9: invalid usage of segment feature on small blocks")
		}
	} else if b.bsize >= block8x8 {
		b.yMode = t.readInterMode(modeCtx)
	}
	if fs.h.interpFilter == filterSwitchable {
		b.filter = t.readSwitchableFilter(bc)
	} else {
		b.filter = uint8(fs.h.interpFilter)
	}

	var bestRef [2]mv
	if b.bsize < block8x8 {
		n4w := 1 << uint(bc.bmodeWl)
		n4h := 1 << uint(bc.bmodeHl)
		gotNew := false
		var bestSub [2]mv
		var bmode uint8
		for idy := 0; idy < 2; idy += n4h {
			for idx := 0; idx < 2; idx += n4w {
				j := idy*2 + idx
				bmode = t.readInterMode(modeCtx)
				if bmode == nearestMv || bmode == nearMv {
					for r := 0; r < 1+b2i(isCompound); r++ {
						bestSub[r] = t.appendSub8x8MVs(bc, search, bmode, j, r)
					}
				} else if bmode == newMv && !gotNew {
					for r := 0; r < 1+b2i(isCompound); r++ {
						var list [2]mv
						t.findMVRefs(bc, newMv, b.refFrame[r], search, &list, -1)
						lowerMVPrecision(&list[0], allowHP)
						bestRef[r] = list[0]
						gotNew = true
					}
				}
				switch bmode {
				case newMv:
					for r := 0; r < 1+b2i(isCompound); r++ {
						m, ok := t.readMV(bestRef[r], allowHP)
						if !ok {
							return video.Corruptf("vp9: invalid motion vector")
						}
						b.bmv[j][r] = m
					}
				case nearestMv, nearMv:
					b.bmv[j][0], b.bmv[j][1] = bestSub[0], bestSub[1]
					if !isCompound {
						b.bmv[j][1] = mv{}
					}
				case zeroMv:
					b.bmv[j] = [2]mv{}
				}
				b.subModes[j] = bmode
				if n4h == 2 {
					b.bmv[j+2] = b.bmv[j]
					b.subModes[j+2] = bmode
				}
				if n4w == 2 {
					b.bmv[j+1] = b.bmv[j]
					b.subModes[j+1] = bmode
				}
			}
		}
		b.yMode = bmode
		b.mv = b.bmv[3]
		return nil
	}

	if b.yMode != zeroMv {
		for r := 0; r < 1+b2i(isCompound); r++ {
			var list [2]mv
			n := t.findMVRefs(bc, b.yMode, b.refFrame[r], search, &list, -1)
			lowerMVPrecision(&list[n-1], allowHP)
			bestRef[r] = list[n-1]
		}
	}
	switch b.yMode {
	case newMv:
		for r := 0; r < 1+b2i(isCompound); r++ {
			m, ok := t.readMV(bestRef[r], allowHP)
			if !ok {
				return video.Corruptf("vp9: invalid motion vector")
			}
			b.mv[r] = m
		}
	case nearestMv, nearMv:
		b.mv = bestRef
	case zeroMv:
		b.mv = [2]mv{}
	}
	for j := 0; j < 4; j++ {
		b.bmv[j] = b.mv
	}
	return nil
}

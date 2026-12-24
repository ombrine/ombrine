// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

// mvComponentProbs is libvpx nmv_component.
type mvComponentProbs struct {
	sign     uint8
	classes  [10]uint8
	class0   [1]uint8
	bits     [10]uint8
	class0FP [2][3]uint8
	fp       [3]uint8
	class0HP uint8
	hp       uint8
}

// frameContext holds the adaptive probabilities (libvpx FRAME_CONTEXT).
type frameContext struct {
	yMode            [4][9]uint8
	uvMode           [10][9]uint8
	partition        [16][3]uint8
	coef             [4][2][2][6][6][3]uint8
	switchableInterp [4][2]uint8
	interMode        [7][3]uint8
	intraInter       [4]uint8
	compInter        [5]uint8
	singleRef        [5][2]uint8
	compRef          [5]uint8
	tx8x8            [2][1]uint8
	tx16x16          [2][2]uint8
	tx32x32          [2][3]uint8
	skip             [3]uint8
	mvJoints         [3]uint8
	mvComp           [2]mvComponentProbs
	initialized      bool
}

type mvComponentCounts struct {
	sign     [2]uint32
	classes  [11]uint32
	class0   [2]uint32
	bits     [10][2]uint32
	class0FP [2][4]uint32
	fp       [4]uint32
	class0HP [2]uint32
	hp       [2]uint32
}

// frameCounts accumulates symbol counts for backward adaptation
// (libvpx FRAME_COUNTS). One per tile column; summed after the frame.
type frameCounts struct {
	yMode            [4][10]uint32
	uvMode           [10][10]uint32
	partition        [16][4]uint32
	coef             [4][2][2][6][6][4]uint32
	eobBranch        [4][2][2][6][6]uint32
	switchableInterp [4][3]uint32
	interMode        [7][4]uint32
	intraInter       [4][2]uint32
	compInter        [5][2]uint32
	singleRef        [5][2][2]uint32
	compRef          [5][2]uint32
	tx8x8            [2][2]uint32
	tx16x16          [2][3]uint32
	tx32x32          [2][4]uint32
	skip             [3][2]uint32
	mvJoints         [4]uint32
	mvComp           [2]mvComponentCounts
}

func addCounts(dst, src *frameCounts) {
	addSlice := func(d, s []uint32) {
		for i := range d {
			d[i] += s[i]
		}
	}
	for i := range dst.yMode {
		addSlice(dst.yMode[i][:], src.yMode[i][:])
	}
	for i := range dst.uvMode {
		addSlice(dst.uvMode[i][:], src.uvMode[i][:])
	}
	for i := range dst.partition {
		addSlice(dst.partition[i][:], src.partition[i][:])
	}
	for a := range dst.coef {
		for b := range dst.coef[a] {
			for c := range dst.coef[a][b] {
				for d := range dst.coef[a][b][c] {
					addSlice(dst.eobBranch[a][b][c][d][:], src.eobBranch[a][b][c][d][:])
					for e := range dst.coef[a][b][c][d] {
						addSlice(dst.coef[a][b][c][d][e][:], src.coef[a][b][c][d][e][:])
					}
				}
			}
		}
	}
	for i := range dst.switchableInterp {
		addSlice(dst.switchableInterp[i][:], src.switchableInterp[i][:])
	}
	for i := range dst.interMode {
		addSlice(dst.interMode[i][:], src.interMode[i][:])
	}
	for i := range dst.intraInter {
		addSlice(dst.intraInter[i][:], src.intraInter[i][:])
	}
	for i := range dst.compInter {
		addSlice(dst.compInter[i][:], src.compInter[i][:])
	}
	for i := range dst.singleRef {
		addSlice(dst.singleRef[i][0][:], src.singleRef[i][0][:])
		addSlice(dst.singleRef[i][1][:], src.singleRef[i][1][:])
	}
	for i := range dst.compRef {
		addSlice(dst.compRef[i][:], src.compRef[i][:])
	}
	for i := 0; i < 2; i++ {
		addSlice(dst.tx8x8[i][:], src.tx8x8[i][:])
		addSlice(dst.tx16x16[i][:], src.tx16x16[i][:])
		addSlice(dst.tx32x32[i][:], src.tx32x32[i][:])
	}
	for i := range dst.skip {
		addSlice(dst.skip[i][:], src.skip[i][:])
	}
	addSlice(dst.mvJoints[:], src.mvJoints[:])
	for i := 0; i < 2; i++ {
		d, s := &dst.mvComp[i], &src.mvComp[i]
		addSlice(d.sign[:], s.sign[:])
		addSlice(d.classes[:], s.classes[:])
		addSlice(d.class0[:], s.class0[:])
		for j := range d.bits {
			addSlice(d.bits[j][:], s.bits[j][:])
		}
		addSlice(d.class0FP[0][:], s.class0FP[0][:])
		addSlice(d.class0FP[1][:], s.class0FP[1][:])
		addSlice(d.fp[:], s.fp[:])
		addSlice(d.class0HP[:], s.class0HP[:])
		addSlice(d.hp[:], s.hp[:])
	}
}

var defaultMVComps = [2]mvComponentProbs{
	{ // vertical
		sign:     128,
		classes:  [10]uint8{224, 144, 192, 168, 192, 176, 192, 198, 198, 245},
		class0:   [1]uint8{216},
		bits:     [10]uint8{136, 140, 148, 160, 176, 192, 224, 234, 234, 240},
		class0FP: [2][3]uint8{{128, 128, 64}, {96, 112, 64}},
		fp:       [3]uint8{64, 96, 64},
		class0HP: 160,
		hp:       128,
	},
	{ // horizontal
		sign:     128,
		classes:  [10]uint8{216, 128, 176, 160, 176, 176, 192, 198, 198, 208},
		class0:   [1]uint8{208},
		bits:     [10]uint8{136, 140, 148, 160, 176, 192, 224, 234, 234, 240},
		class0FP: [2][3]uint8{{128, 128, 64}, {96, 112, 64}},
		fp:       [3]uint8{64, 96, 64},
		class0HP: 160,
		hp:       128,
	},
}

// setDefaults loads the default probabilities (vp9_default_coef_probs,
// init_mode_probs, vp9_init_mv_probs).
func (fc *frameContext) setDefaults() {
	fc.coef[0] = defaultCoefProbs4x4
	fc.coef[1] = defaultCoefProbs8x8
	fc.coef[2] = defaultCoefProbs16x16
	fc.coef[3] = defaultCoefProbs32x32
	fc.uvMode = defaultIfUVProbs
	fc.yMode = defaultIfYProbs
	fc.switchableInterp = defaultSwitchableInterpProb
	fc.partition = defaultPartitionProbs
	fc.intraInter = defaultIntraInterP
	fc.compInter = defaultCompInterP
	fc.compRef = defaultCompRefP
	fc.singleRef = defaultSingleRefP
	fc.tx8x8 = [2][1]uint8{{100}, {66}}
	fc.tx16x16 = [2][2]uint8{{20, 152}, {15, 101}}
	fc.tx32x32 = [2][3]uint8{{3, 136, 37}, {5, 52, 13}}
	fc.skip = defaultSkipProbs
	fc.interMode = defaultInterModeProbs
	fc.mvJoints = [3]uint8{32, 64, 96}
	fc.mvComp = defaultMVComps
	fc.initialized = true
}

// ---- compressed header probability updates ----

func invRecenterNonneg(v, m int) int {
	if v > 2*m {
		return v
	}
	if v&1 != 0 {
		return m - ((v + 1) >> 1)
	}
	return m + (v >> 1)
}

func decodeUniform(r *boolDecoder) int {
	const l = 8
	const m = (1 << l) - 191
	v := r.readLiteral(l - 1)
	if v < m {
		return v
	}
	return (v << 1) - m + r.readBit()
}

func decodeTermSubexp(r *boolDecoder) int {
	if r.readBit() == 0 {
		return r.readLiteral(4)
	}
	if r.readBit() == 0 {
		return r.readLiteral(4) + 16
	}
	if r.readBit() == 0 {
		return r.readLiteral(5) + 32
	}
	return decodeUniform(r) + 64
}

func invRemapProb(v, m int) int {
	if v < 0 || v >= len(invMapTable) {
		v = len(invMapTable) - 1
	}
	v = int(invMapTable[v])
	m--
	if (m << 1) <= 255 {
		return 1 + invRecenterNonneg(v, m)
	}
	return 255 - invRecenterNonneg(v, 255-1-m)
}

// diffUpdateProb is vp9_diff_update_prob.
func diffUpdateProb(r *boolDecoder, p *uint8) {
	if r.read(252) != 0 {
		delp := decodeTermSubexp(r)
		*p = uint8(invRemapProb(delp, int(*p)))
	}
}

func updateMVProbs(r *boolDecoder, p []uint8) {
	for i := range p {
		if r.read(252) != 0 {
			p[i] = uint8(r.readLiteral(7)<<1 | 1)
		}
	}
}

// ---- backward adaptation ----

func getProb(num, den uint32) uint8 {
	if den == 0 {
		return 128
	}
	p := int((uint64(num)*256 + uint64(den>>1)) / uint64(den))
	if p > 255 {
		p = 255
	}
	if p < 1 {
		p = 1
	}
	return uint8(p)
}

func weightedProb(p1, p2 uint8, factor uint32) uint8 {
	return uint8((uint32(p1)*(256-factor) + uint32(p2)*factor + 128) >> 8)
}

func mergeProbs(pre uint8, ct0, ct1 uint32, countSat, maxUpdate uint32) uint8 {
	den := ct0 + ct1
	var prob uint8 = 128
	if den != 0 {
		prob = getProb(ct0, den)
	}
	count := den
	if count > countSat {
		count = countSat
	}
	factor := maxUpdate * count / countSat
	return weightedProb(pre, prob, factor)
}

func modeMVMergeProbs(pre uint8, ct0, ct1 uint32) uint8 {
	den := ct0 + ct1
	if den == 0 {
		return pre
	}
	count := den
	if count > 20 {
		count = 20
	}
	return weightedProb(pre, getProb(ct0, den), countToUpdateFactor[count])
}

// treeMergeProbs is vpx_tree_merge_probs.
func treeMergeProbs(tree []int8, pre []uint8, counts []uint32, out []uint8) {
	var rec func(i int) uint32
	rec = func(i int) uint32 {
		l := int(tree[i])
		var lc, rc uint32
		if l <= 0 {
			lc = counts[-l]
		} else {
			lc = rec(l)
		}
		r := int(tree[i+1])
		if r <= 0 {
			rc = counts[-r]
		} else {
			rc = rec(r)
		}
		out[i>>1] = modeMVMergeProbs(pre[i>>1], lc, rc)
		return lc + rc
	}
	rec(0)
}

// adaptCoefProbs is vp9_adapt_coef_probs.
func adaptCoefProbs(fc *frameContext, pre *frameContext, c *frameCounts, intraOnly, lastWasKey bool) {
	countSat, update := uint32(24), uint32(112)
	if intraOnly {
		countSat, update = 24, 112
	} else if lastWasKey {
		countSat, update = 24, 128
	}
	for t := 0; t < 4; t++ {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				for k := 0; k < 6; k++ {
					nctx := 6
					if k == 0 {
						nctx = 3
					}
					for l := 0; l < nctx; l++ {
						cc := &c.coef[t][i][j][k][l]
						n0, n1, n2, neob := cc[0], cc[1], cc[2], cc[3]
						eb := c.eobBranch[t][i][j][k][l]
						pp := &pre.coef[t][i][j][k][l]
						p := &fc.coef[t][i][j][k][l]
						p[0] = mergeProbs(pp[0], neob, eb-neob, countSat, update)
						p[1] = mergeProbs(pp[1], n0, n1+n2, countSat, update)
						p[2] = mergeProbs(pp[2], n1, n2, countSat, update)
					}
				}
			}
		}
	}
}

// adaptModeProbs is vp9_adapt_mode_probs.
func adaptModeProbs(fc, pre *frameContext, c *frameCounts, interpSwitchable, txSelect bool) {
	for i := range fc.intraInter {
		fc.intraInter[i] = modeMVMergeProbs(pre.intraInter[i], c.intraInter[i][0], c.intraInter[i][1])
	}
	for i := range fc.compInter {
		fc.compInter[i] = modeMVMergeProbs(pre.compInter[i], c.compInter[i][0], c.compInter[i][1])
	}
	for i := range fc.compRef {
		fc.compRef[i] = modeMVMergeProbs(pre.compRef[i], c.compRef[i][0], c.compRef[i][1])
	}
	for i := range fc.singleRef {
		for j := 0; j < 2; j++ {
			fc.singleRef[i][j] = modeMVMergeProbs(pre.singleRef[i][j], c.singleRef[i][j][0], c.singleRef[i][j][1])
		}
	}
	for i := range fc.interMode {
		treeMergeProbs(interModeTree[:], pre.interMode[i][:], c.interMode[i][:], fc.interMode[i][:])
	}
	for i := range fc.yMode {
		treeMergeProbs(intraModeTree[:], pre.yMode[i][:], c.yMode[i][:], fc.yMode[i][:])
	}
	for i := range fc.uvMode {
		treeMergeProbs(intraModeTree[:], pre.uvMode[i][:], c.uvMode[i][:], fc.uvMode[i][:])
	}
	for i := range fc.partition {
		treeMergeProbs(partitionTree[:], pre.partition[i][:], c.partition[i][:], fc.partition[i][:])
	}
	if interpSwitchable {
		for i := range fc.switchableInterp {
			treeMergeProbs(switchableInterpTree[:], pre.switchableInterp[i][:], c.switchableInterp[i][:], fc.switchableInterp[i][:])
		}
	}
	if txSelect {
		for i := 0; i < 2; i++ {
			t8 := c.tx8x8[i]
			fc.tx8x8[i][0] = modeMVMergeProbs(pre.tx8x8[i][0], t8[0], t8[1])
			t16 := c.tx16x16[i]
			fc.tx16x16[i][0] = modeMVMergeProbs(pre.tx16x16[i][0], t16[0], t16[1]+t16[2])
			fc.tx16x16[i][1] = modeMVMergeProbs(pre.tx16x16[i][1], t16[1], t16[2])
			t32 := c.tx32x32[i]
			fc.tx32x32[i][0] = modeMVMergeProbs(pre.tx32x32[i][0], t32[0], t32[1]+t32[2]+t32[3])
			fc.tx32x32[i][1] = modeMVMergeProbs(pre.tx32x32[i][1], t32[1], t32[2]+t32[3])
			fc.tx32x32[i][2] = modeMVMergeProbs(pre.tx32x32[i][2], t32[2], t32[3])
		}
	}
	for i := range fc.skip {
		fc.skip[i] = modeMVMergeProbs(pre.skip[i], c.skip[i][0], c.skip[i][1])
	}
}

// adaptMVProbs is vp9_adapt_mv_probs.
func adaptMVProbs(fc, pre *frameContext, c *frameCounts, allowHP bool) {
	treeMergeProbs(mvJointTree[:], pre.mvJoints[:], c.mvJoints[:], fc.mvJoints[:])
	for i := 0; i < 2; i++ {
		comp, pc, cc := &fc.mvComp[i], &pre.mvComp[i], &c.mvComp[i]
		comp.sign = modeMVMergeProbs(pc.sign, cc.sign[0], cc.sign[1])
		treeMergeProbs(mvClassTree[:], pc.classes[:], cc.classes[:], comp.classes[:])
		treeMergeProbs(mvClass0Tree[:], pc.class0[:], cc.class0[:], comp.class0[:])
		for j := 0; j < 10; j++ {
			comp.bits[j] = modeMVMergeProbs(pc.bits[j], cc.bits[j][0], cc.bits[j][1])
		}
		for j := 0; j < 2; j++ {
			treeMergeProbs(mvFPTree[:], pc.class0FP[j][:], cc.class0FP[j][:], comp.class0FP[j][:])
		}
		treeMergeProbs(mvFPTree[:], pc.fp[:], cc.fp[:], comp.fp[:])
		if allowHP {
			comp.class0HP = modeMVMergeProbs(pc.class0HP, cc.class0HP[0], cc.class0HP[1])
			comp.hp = modeMVMergeProbs(pc.hp, cc.hp[0], cc.hp[1])
		}
	}
}

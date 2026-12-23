package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Motion vector prediction for inter frames: find_mv_stack (7.10.2) with
// the temporal candidates of the motion field estimation (7.9), the
// overlappable candidate check (7.10.3), find_warp_samples (7.10.4) and
// the motion field motion vector storage process (7.19).
//
// Inputs (read only): d.fh (MiRows, MiCols, OrderHint, OrderHints,
// RefFrameSignBias, ref_frame_idx, gm_params, GmType,
// allow_high_precision_mv, force_integer_mv, use_ref_frame_mvs), d.vs.refs
// (orderHint, savedOrderHints, miRows, miCols, frameType, motion), the
// current block in d.tile (MiRow, MiCol, MiSize, bw4, bh4, RefFrame,
// AvailU, AvailL, tile bounds through d.isInside) and the frame arrays of
// d.frame written by earlier blocks: MiSizes, YModes, RefFrames, Mvs,
// Written (RefFrames "has been written for this frame"), MotionFieldMvs.

// REFMVS_LIMIT bounds the motion vectors saved for temporal prediction
// (7.19): (1 << 12) - 1.
const REFMVS_LIMIT = (1 << 12) - 1

// invalidMv marks a hole in MotionFieldMvs (7.9.1).
const invalidMv = -1 << 15

// mvPred holds the outputs of find_mv_stack and find_warp_samples for the
// current block (spec names).
type mvPred struct {
	NumMvFound  int
	NewMvCount  int
	RefStackMv  [MAX_REF_MV_STACK_SIZE + 1][2][2]int // [idx][list][comp]
	WeightStack [MAX_REF_MV_STACK_SIZE + 1]int
	GlobalMvs   [2][2]int // [list][comp]

	NewMvContext, RefMvContext, ZeroMvContext int
	DrlCtxStack                               [MAX_REF_MV_STACK_SIZE + 1]int

	NumSamples, NumSamplesScanned int
	CandList                      [LEAST_SQUARES_SAMPLES_MAX][4]int

	// Internal state of find_mv_stack.
	FoundMatch                 bool
	CloseMatches, TotalMatches int
	isCompound                 bool
	// Extra search (7.10.2.12).
	RefIdCount, RefDiffCount [2]int
	RefIdMvs, RefDiffMvs     [2][2][2]int // [list][idx][comp]
}

// findMvStack implements the find MV stack process (7.10.2) for the
// current block; results go to d.mvp.
func (d *decoder) findMvStack(isCompound bool) {
	t := &d.tile
	p := &d.mvp
	bw4, bh4 := t.bw4, t.bh4
	p.isCompound = isCompound
	p.NumMvFound = 0
	p.NewMvCount = 0
	p.GlobalMvs[0] = d.setupGlobalMv(0)
	p.GlobalMvs[1] = [2]int{}
	if isCompound {
		p.GlobalMvs[1] = d.setupGlobalMv(1)
	}
	p.FoundMatch = false
	d.mvScanRow(-1)
	foundAboveMatch := p.FoundMatch
	p.FoundMatch = false
	d.mvScanCol(-1)
	foundLeftMatch := p.FoundMatch
	p.FoundMatch = false
	if max(bw4, bh4) <= 16 {
		d.mvScanPoint(-1, bw4)
	}
	if p.FoundMatch {
		foundAboveMatch = true
	}
	p.CloseMatches = b2i(foundAboveMatch) + b2i(foundLeftMatch)
	numNearest := p.NumMvFound
	numNew := p.NewMvCount
	for idx := 0; idx < numNearest; idx++ {
		p.WeightStack[idx] += REF_CAT_LEVEL
	}
	p.ZeroMvContext = 0
	if d.fh.use_ref_frame_mvs {
		d.temporalScan()
	}
	d.mvScanPoint(-1, -1)
	if p.FoundMatch {
		foundAboveMatch = true
	}
	p.FoundMatch = false
	d.mvScanRow(-3)
	if p.FoundMatch {
		foundAboveMatch = true
	}
	p.FoundMatch = false
	d.mvScanCol(-3)
	if p.FoundMatch {
		foundLeftMatch = true
	}
	p.FoundMatch = false
	if bh4 > 1 {
		d.mvScanRow(-5)
	}
	if p.FoundMatch {
		foundAboveMatch = true
	}
	p.FoundMatch = false
	if bw4 > 1 {
		d.mvScanCol(-5)
	}
	if p.FoundMatch {
		foundLeftMatch = true
	}
	p.TotalMatches = b2i(foundAboveMatch) + b2i(foundLeftMatch)
	p.sortStack(0, numNearest)
	p.sortStack(numNearest, p.NumMvFound)
	if p.NumMvFound < 2 {
		d.extraSearch()
	}
	d.contextAndClamping(numNew)
}

// setupGlobalMv implements the setup global MV process (7.10.2.1).
func (d *decoder) setupGlobalMv(refList int) [2]int {
	t := &d.tile
	f := &d.fh
	ref := t.RefFrame[refList]
	var mv [2]int
	if ref > INTRA_FRAME && ref < TOTAL_REFS_PER_FRAME {
		typ := f.GmType[ref]
		gm := &f.gm_params[ref]
		switch {
		case typ == IDENTITY:
		case typ == TRANSLATION:
			mv[0] = gm[0] >> (WARPEDMODEL_PREC_BITS - 3)
			mv[1] = gm[1] >> (WARPEDMODEL_PREC_BITS - 3)
		default:
			bw := Block_Width[t.MiSize]
			bh := Block_Height[t.MiSize]
			x := t.MiCol*MI_SIZE + bw/2 - 1
			y := t.MiRow*MI_SIZE + bh/2 - 1
			xc := (gm[2]-(1<<WARPEDMODEL_PREC_BITS))*x + gm[3]*y + gm[0]
			yc := gm[4]*x + (gm[5]-(1<<WARPEDMODEL_PREC_BITS))*y + gm[1]
			if f.allow_high_precision_mv {
				mv[0] = round2Signed(yc, WARPEDMODEL_PREC_BITS-3)
				mv[1] = round2Signed(xc, WARPEDMODEL_PREC_BITS-3)
			} else {
				mv[0] = round2Signed(yc, WARPEDMODEL_PREC_BITS-2) * 2
				mv[1] = round2Signed(xc, WARPEDMODEL_PREC_BITS-2) * 2
			}
		}
	}
	d.lowerMvPrec(&mv)
	return mv
}

func round2Signed(x, n int) int {
	if x >= 0 {
		return round2(x, n)
	}
	return -round2(-x, n)
}

// lowerMvPrec implements the lower precision process (7.10.2.10).
func (d *decoder) lowerMvPrec(mv *[2]int) {
	lowerMvPrecFlags(mv, d.fh.allow_high_precision_mv, d.fh.force_integer_mv)
}

func lowerMvPrecFlags(mv *[2]int, allowHP, forceInteger bool) {
	if allowHP {
		return
	}
	for i := 0; i < 2; i++ {
		if forceInteger {
			a := abs(mv[i])
			aInt := (a + 3) >> 3
			if mv[i] > 0 {
				mv[i] = aInt << 3
			} else {
				mv[i] = -(aInt << 3)
			}
		} else if mv[i]&1 != 0 {
			if mv[i] > 0 {
				mv[i]--
			} else {
				mv[i]++
			}
		}
	}
}

// miSize returns MiSizes at index o, defensively clamped.
func (fs *frameState) miSize(o int) int {
	sz := int(fs.MiSizes[o])
	if sz >= BLOCK_SIZES {
		sz = BLOCK_4X4
	}
	return sz
}

// mvScanRow implements the scan row process (7.10.2.2).
func (d *decoder) mvScanRow(deltaRow int) {
	t := &d.tile
	f := &d.fh
	bw4 := t.bw4
	end4 := min(bw4, f.MiCols-t.MiCol, 16)
	deltaCol := 0
	useStep16 := bw4 >= 16
	if abs(deltaRow) > 1 {
		deltaRow += t.MiRow & 1
		deltaCol = 1 - (t.MiCol & 1)
	}
	for i := 0; i < end4; {
		mvRow := t.MiRow + deltaRow
		mvCol := t.MiCol + deltaCol + i
		if !d.isInside(mvRow, mvCol) {
			break
		}
		ln := min(bw4, Num_4x4_Blocks_Wide[d.frame.miSize(mvRow*f.MiCols+mvCol)])
		if abs(deltaRow) > 1 {
			ln = max(2, ln)
		}
		if useStep16 {
			ln = max(4, ln)
		}
		d.addRefMv(mvRow, mvCol, ln*2)
		i += ln
	}
}

// mvScanCol implements the scan col process (7.10.2.3).
func (d *decoder) mvScanCol(deltaCol int) {
	t := &d.tile
	f := &d.fh
	bh4 := t.bh4
	end4 := min(bh4, f.MiRows-t.MiRow, 16)
	deltaRow := 0
	useStep16 := bh4 >= 16
	if abs(deltaCol) > 1 {
		deltaRow = 1 - (t.MiRow & 1)
		deltaCol += t.MiCol & 1
	}
	for i := 0; i < end4; {
		mvRow := t.MiRow + deltaRow + i
		mvCol := t.MiCol + deltaCol
		if !d.isInside(mvRow, mvCol) {
			break
		}
		ln := min(bh4, Num_4x4_Blocks_High[d.frame.miSize(mvRow*f.MiCols+mvCol)])
		if abs(deltaCol) > 1 {
			ln = max(2, ln)
		}
		if useStep16 {
			ln = max(4, ln)
		}
		d.addRefMv(mvRow, mvCol, ln*2)
		i += ln
	}
}

// written reports whether the mode info at (row, col) has been written
// for this frame.
func (d *decoder) written(row, col int) bool {
	fs := d.frame
	o := row*d.fh.MiCols + col
	return fs.Written != nil && o >= 0 && o < len(fs.Written) && fs.Written[o]
}

// mvScanPoint implements the scan point process (7.10.2.4).
func (d *decoder) mvScanPoint(deltaRow, deltaCol int) {
	t := &d.tile
	mvRow := t.MiRow + deltaRow
	mvCol := t.MiCol + deltaCol
	if d.isInside(mvRow, mvCol) && d.written(mvRow, mvCol) {
		d.addRefMv(mvRow, mvCol, 4)
	}
}

// temporalScan implements the temporal scan process (7.10.2.5).
func (d *decoder) temporalScan() {
	t := &d.tile
	bw4, bh4 := t.bw4, t.bh4
	stepW4 := 2
	if bw4 >= 16 {
		stepW4 = 4
	}
	stepH4 := 2
	if bh4 >= 16 {
		stepH4 = 4
	}
	for deltaRow := 0; deltaRow < min(bh4, 16); deltaRow += stepH4 {
		for deltaCol := 0; deltaCol < min(bw4, 16); deltaCol += stepW4 {
			d.addTplRefMv(deltaRow, deltaCol)
		}
	}
	allowExtension := bh4 >= Num_4x4_Blocks_High[BLOCK_8X8] && bh4 < Num_4x4_Blocks_High[BLOCK_64X64] &&
		bw4 >= Num_4x4_Blocks_Wide[BLOCK_8X8] && bw4 < Num_4x4_Blocks_Wide[BLOCK_64X64]
	if allowExtension {
		pos := [3][2]int{{bh4, -2}, {bh4, bw4}, {bh4 - 2, bw4}}
		for i := 0; i < 3; i++ {
			deltaRow, deltaCol := pos[i][0], pos[i][1]
			row := (t.MiRow & 15) + deltaRow
			col := (t.MiCol & 15) + deltaCol
			if row >= 0 && row < 16 && col >= 0 && col < 16 { // check_sb_border
				d.addTplRefMv(deltaRow, deltaCol)
			}
		}
	}
}

// addTplRefMv implements the temporal sample process (7.10.2.6).
func (d *decoder) addTplRefMv(deltaRow, deltaCol int) {
	t := &d.tile
	f := &d.fh
	p := &d.mvp
	fs := d.frame
	mvRow := (t.MiRow + deltaRow) | 1
	mvCol := (t.MiCol + deltaCol) | 1
	if !d.isInside(mvRow, mvCol) {
		return
	}
	w8 := f.MiCols >> 1
	o8 := (mvRow>>1)*w8 + (mvCol >> 1)
	ref0 := t.RefFrame[0]
	if ref0 <= INTRA_FRAME || ref0 >= TOTAL_REFS_PER_FRAME {
		return
	}
	if o8 < 0 || o8 >= len(fs.MotionField) {
		return
	}
	mfe := fs.MotionField[o8]
	zero := deltaRow == 0 && deltaCol == 0
	if zero {
		p.ZeroMvContext = 1
	}
	if !p.isCompound {
		if mfe.refOffset == 0 {
			return
		}
		candMv := d.mfProjection(mfe, ref0)
		d.lowerMvPrec(&candMv)
		if zero {
			if abs(candMv[0]-p.GlobalMvs[0][0]) >= 16 || abs(candMv[1]-p.GlobalMvs[0][1]) >= 16 {
				p.ZeroMvContext = 1
			} else {
				p.ZeroMvContext = 0
			}
		}
		idx := 0
		for ; idx < p.NumMvFound; idx++ {
			if candMv == p.RefStackMv[idx][0] {
				break
			}
		}
		if idx < p.NumMvFound {
			p.WeightStack[idx] += 2
		} else if p.NumMvFound < MAX_REF_MV_STACK_SIZE {
			p.RefStackMv[p.NumMvFound][0] = candMv
			p.WeightStack[p.NumMvFound] = 2
			p.NumMvFound++
		}
		return
	}
	ref1 := t.RefFrame[1]
	if ref1 <= INTRA_FRAME || ref1 >= TOTAL_REFS_PER_FRAME {
		return
	}
	if mfe.refOffset == 0 {
		return
	}
	candMv0 := d.mfProjection(mfe, ref0)
	candMv1 := d.mfProjection(mfe, ref1)
	d.lowerMvPrec(&candMv0)
	d.lowerMvPrec(&candMv1)
	if zero {
		if abs(candMv0[0]-p.GlobalMvs[0][0]) >= 16 || abs(candMv0[1]-p.GlobalMvs[0][1]) >= 16 ||
			abs(candMv1[0]-p.GlobalMvs[1][0]) >= 16 || abs(candMv1[1]-p.GlobalMvs[1][1]) >= 16 {
			p.ZeroMvContext = 1
		} else {
			p.ZeroMvContext = 0
		}
	}
	idx := 0
	for ; idx < p.NumMvFound; idx++ {
		if candMv0 == p.RefStackMv[idx][0] && candMv1 == p.RefStackMv[idx][1] {
			break
		}
	}
	if idx < p.NumMvFound {
		p.WeightStack[idx] += 2
	} else if p.NumMvFound < MAX_REF_MV_STACK_SIZE {
		p.RefStackMv[p.NumMvFound][0] = candMv0
		p.RefStackMv[p.NumMvFound][1] = candMv1
		p.WeightStack[p.NumMvFound] = 2
		p.NumMvFound++
	}
}

func hasNewmv(mode int) bool {
	return mode == NEWMV || mode == NEW_NEWMV || mode == NEAR_NEWMV || mode == NEW_NEARMV ||
		mode == NEAREST_NEWMV || mode == NEW_NEARESTMV
}

// addRefMv implements the add reference motion vector process (7.10.2.7)
// with the search stack (7.10.2.8) and compound search stack (7.10.2.9)
// processes.
func (d *decoder) addRefMv(mvRow, mvCol, weight int) {
	t := &d.tile
	f := &d.fh
	fs := d.frame
	p := &d.mvp
	o := mvRow*f.MiCols + mvCol
	if fs.IsInters[o] == 0 || fs.RefFrames == nil {
		return
	}
	candRefs := fs.RefFrames[o]
	candMode := int(fs.YModes[o])
	if !p.isCompound {
		for candList := 0; candList < 2; candList++ {
			if int(candRefs[candList]) != t.RefFrame[0] {
				continue
			}
			// search stack process
			candSize := fs.miSize(o)
			large := min(Block_Width[candSize], Block_Height[candSize]) >= 8
			var candMv [2]int
			if (candMode == GLOBALMV || candMode == GLOBAL_GLOBALMV) && d.gmType(t.RefFrame[0]) > TRANSLATION && large {
				candMv = p.GlobalMvs[0]
			} else {
				mv := fs.Mvs[o][candList]
				candMv = [2]int{int(mv[0]), int(mv[1])}
			}
			d.lowerMvPrec(&candMv)
			if hasNewmv(candMode) {
				p.NewMvCount++
			}
			p.FoundMatch = true
			idx := 0
			for ; idx < p.NumMvFound; idx++ {
				if candMv == p.RefStackMv[idx][0] {
					break
				}
			}
			if idx < p.NumMvFound {
				p.WeightStack[idx] += weight
			} else if p.NumMvFound < MAX_REF_MV_STACK_SIZE {
				p.RefStackMv[p.NumMvFound][0] = candMv
				p.WeightStack[p.NumMvFound] = weight
				p.NumMvFound++
			}
		}
		return
	}
	if int(candRefs[0]) != t.RefFrame[0] || int(candRefs[1]) != t.RefFrame[1] {
		return
	}
	// compound search stack process
	var candMvs [2][2]int
	for l := 0; l < 2; l++ {
		mv := fs.Mvs[o][l]
		candMvs[l] = [2]int{int(mv[0]), int(mv[1])}
	}
	if candMode == GLOBAL_GLOBALMV {
		for refList := 0; refList < 2; refList++ {
			if d.gmType(t.RefFrame[refList]) > TRANSLATION {
				candMvs[refList] = p.GlobalMvs[refList]
			}
		}
	}
	d.lowerMvPrec(&candMvs[0])
	d.lowerMvPrec(&candMvs[1])
	p.FoundMatch = true
	idx := 0
	for ; idx < p.NumMvFound; idx++ {
		if candMvs[0] == p.RefStackMv[idx][0] && candMvs[1] == p.RefStackMv[idx][1] {
			break
		}
	}
	if idx < p.NumMvFound {
		p.WeightStack[idx] += weight
	} else if p.NumMvFound < MAX_REF_MV_STACK_SIZE {
		p.RefStackMv[p.NumMvFound][0] = candMvs[0]
		p.RefStackMv[p.NumMvFound][1] = candMvs[1]
		p.WeightStack[p.NumMvFound] = weight
		p.NumMvFound++
	}
	if hasNewmv(candMode) {
		p.NewMvCount++
	}
}

func (d *decoder) gmType(ref int) int {
	if ref <= INTRA_FRAME || ref >= TOTAL_REFS_PER_FRAME {
		return IDENTITY
	}
	return d.fh.GmType[ref]
}

func (d *decoder) signBias(ref int) bool {
	if ref <= INTRA_FRAME || ref >= TOTAL_REFS_PER_FRAME {
		return false
	}
	return d.fh.RefFrameSignBias[ref]
}

// sortStack implements the sorting process (7.10.2.11). Both lists are
// swapped (harmless for single prediction, where list 1 is unused).
func (p *mvPred) sortStack(start, end int) {
	for end > start {
		newEnd := start
		for idx := start + 1; idx < end; idx++ {
			if p.WeightStack[idx-1] < p.WeightStack[idx] {
				p.WeightStack[idx-1], p.WeightStack[idx] = p.WeightStack[idx], p.WeightStack[idx-1]
				p.RefStackMv[idx-1], p.RefStackMv[idx] = p.RefStackMv[idx], p.RefStackMv[idx-1]
				newEnd = idx
			}
		}
		end = newEnd
	}
}

// extraSearch implements the extra search process (7.10.2.12).
func (d *decoder) extraSearch() {
	t := &d.tile
	f := &d.fh
	p := &d.mvp
	fs := d.frame
	p.RefIdCount = [2]int{}
	p.RefDiffCount = [2]int{}
	w4 := min(16, t.bw4, f.MiCols-t.MiCol)
	h4 := min(16, t.bh4, f.MiRows-t.MiRow)
	num4x4 := min(w4, h4)
	for pass := 0; pass < 2; pass++ {
		idx := 0
		for idx < num4x4 && p.NumMvFound < 2 {
			var mvRow, mvCol int
			if pass == 0 {
				mvRow, mvCol = t.MiRow-1, t.MiCol+idx
			} else {
				mvRow, mvCol = t.MiRow+idx, t.MiCol-1
			}
			if !d.isInside(mvRow, mvCol) {
				break
			}
			d.addExtraMvCandidate(mvRow, mvCol)
			sz := fs.miSize(mvRow*f.MiCols + mvCol)
			if pass == 0 {
				idx += Num_4x4_Blocks_Wide[sz]
			} else {
				idx += Num_4x4_Blocks_High[sz]
			}
		}
	}
	if p.isCompound {
		var combinedMvs [2][2][2]int // [idx][list][comp]
		for list := 0; list < 2; list++ {
			compCount := 0
			for idx := 0; idx < p.RefIdCount[list]; idx++ {
				combinedMvs[compCount][list] = p.RefIdMvs[list][idx]
				compCount++
			}
			for idx := 0; idx < p.RefDiffCount[list] && compCount < 2; idx++ {
				combinedMvs[compCount][list] = p.RefDiffMvs[list][idx]
				compCount++
			}
			for compCount < 2 {
				combinedMvs[compCount][list] = p.GlobalMvs[list]
				compCount++
			}
		}
		if p.NumMvFound == 1 {
			if combinedMvs[0][0] == p.RefStackMv[0][0] && combinedMvs[0][1] == p.RefStackMv[0][1] {
				p.RefStackMv[p.NumMvFound][0] = combinedMvs[1][0]
				p.RefStackMv[p.NumMvFound][1] = combinedMvs[1][1]
			} else {
				p.RefStackMv[p.NumMvFound][0] = combinedMvs[0][0]
				p.RefStackMv[p.NumMvFound][1] = combinedMvs[0][1]
			}
			p.WeightStack[p.NumMvFound] = 2
			p.NumMvFound++
		} else {
			for idx := 0; idx < 2; idx++ {
				p.RefStackMv[p.NumMvFound][0] = combinedMvs[idx][0]
				p.RefStackMv[p.NumMvFound][1] = combinedMvs[idx][1]
				p.WeightStack[p.NumMvFound] = 2
				p.NumMvFound++
			}
		}
		return
	}
	for idx := p.NumMvFound; idx < 2; idx++ {
		p.RefStackMv[idx][0] = p.GlobalMvs[0]
	}
}

// addExtraMvCandidate implements the add extra MV candidate process
// (7.10.2.13).
func (d *decoder) addExtraMvCandidate(mvRow, mvCol int) {
	t := &d.tile
	fs := d.frame
	p := &d.mvp
	o := mvRow*d.fh.MiCols + mvCol
	if fs.RefFrames == nil {
		return
	}
	if p.isCompound {
		for candList := 0; candList < 2; candList++ {
			candRef := int(fs.RefFrames[o][candList])
			if candRef <= INTRA_FRAME {
				continue
			}
			for list := 0; list < 2; list++ {
				mv := fs.Mvs[o][candList]
				candMv := [2]int{int(mv[0]), int(mv[1])}
				if candRef == t.RefFrame[list] && p.RefIdCount[list] < 2 {
					p.RefIdMvs[list][p.RefIdCount[list]] = candMv
					p.RefIdCount[list]++
				} else if p.RefDiffCount[list] < 2 {
					if d.signBias(candRef) != d.signBias(t.RefFrame[list]) {
						candMv[0] *= -1
						candMv[1] *= -1
					}
					p.RefDiffMvs[list][p.RefDiffCount[list]] = candMv
					p.RefDiffCount[list]++
				}
			}
		}
		return
	}
	for candList := 0; candList < 2; candList++ {
		candRef := int(fs.RefFrames[o][candList])
		if candRef <= INTRA_FRAME {
			continue
		}
		mv := fs.Mvs[o][candList]
		candMv := [2]int{int(mv[0]), int(mv[1])}
		if d.signBias(candRef) != d.signBias(t.RefFrame[0]) {
			candMv[0] *= -1
			candMv[1] *= -1
		}
		idx := 0
		for ; idx < p.NumMvFound; idx++ {
			if candMv == p.RefStackMv[idx][0] {
				break
			}
		}
		if idx == p.NumMvFound && idx < len(p.RefStackMv) {
			p.RefStackMv[idx][0] = candMv
			p.WeightStack[idx] = 2
			p.NumMvFound++
		}
	}
}

// contextAndClamping implements the context and clamping process
// (7.10.2.14).
func (d *decoder) contextAndClamping(numNew int) {
	t := &d.tile
	p := &d.mvp
	bw := Block_Width[t.MiSize]
	bh := Block_Height[t.MiSize]
	numLists := 1
	if p.isCompound {
		numLists = 2
	}
	for idx := 0; idx < p.NumMvFound; idx++ {
		z := 0
		if idx+1 < p.NumMvFound {
			w0 := p.WeightStack[idx]
			w1 := p.WeightStack[idx+1]
			if w0 >= REF_CAT_LEVEL {
				if w1 < REF_CAT_LEVEL {
					z = 1
				}
			} else {
				z = 2
			}
		}
		p.DrlCtxStack[idx] = z
	}
	for list := 0; list < numLists; list++ {
		for idx := 0; idx < p.NumMvFound; idx++ {
			refMv := &p.RefStackMv[idx][list]
			refMv[0] = d.clampMvRow(refMv[0], MV_BORDER+bh*8)
			refMv[1] = d.clampMvCol(refMv[1], MV_BORDER+bw*8)
		}
	}
	switch p.CloseMatches {
	case 0:
		p.NewMvContext = min(p.TotalMatches, 1)
		p.RefMvContext = p.TotalMatches
	case 1:
		p.NewMvContext = 3 - min(numNew, 1)
		p.RefMvContext = 2 + p.TotalMatches
	default:
		p.NewMvContext = 5 - min(numNew, 1)
		p.RefMvContext = 5
	}
}

// hasOverlappableCandidates implements 7.10.3.
func (d *decoder) hasOverlappableCandidates() bool {
	t := &d.tile
	f := &d.fh
	fs := d.frame
	if fs.RefFrames == nil {
		return false
	}
	if t.AvailU {
		w4 := Num_4x4_Blocks_Wide[t.MiSize]
		for x4 := t.MiCol; x4 < min(f.MiCols, t.MiCol+w4); x4 += 2 {
			c := x4 | 1
			if c >= f.MiCols {
				break
			}
			if fs.RefFrames[(t.MiRow-1)*f.MiCols+c][0] > INTRA_FRAME {
				return true
			}
		}
	}
	if t.AvailL {
		h4 := Num_4x4_Blocks_High[t.MiSize]
		for y4 := t.MiRow; y4 < min(f.MiRows, t.MiRow+h4); y4 += 2 {
			r := y4 | 1
			if r >= f.MiRows {
				break
			}
			if fs.RefFrames[r*f.MiCols+t.MiCol-1][0] > INTRA_FRAME {
				return true
			}
		}
	}
	return false
}

// findWarpSamples implements the find warp samples process (7.10.4):
// d.mvp.NumSamples, NumSamplesScanned and CandList.
func (d *decoder) findWarpSamples() {
	t := &d.tile
	f := &d.fh
	fs := d.frame
	p := &d.mvp
	p.NumSamples = 0
	p.NumSamplesScanned = 0
	w4 := Num_4x4_Blocks_Wide[t.MiSize]
	h4 := Num_4x4_Blocks_High[t.MiSize]
	doTopLeft, doTopRight := true, true
	if t.AvailU {
		srcW := Num_4x4_Blocks_Wide[fs.miSize((t.MiRow-1)*f.MiCols+t.MiCol)]
		if w4 <= srcW {
			colOffset := -(t.MiCol & (srcW - 1))
			if colOffset < 0 {
				doTopLeft = false
			}
			if colOffset+srcW > w4 {
				doTopRight = false
			}
			d.addSample(-1, 0)
		} else {
			for i := 0; i < min(w4, f.MiCols-t.MiCol); {
				srcW = Num_4x4_Blocks_Wide[fs.miSize((t.MiRow-1)*f.MiCols+t.MiCol+i)]
				miStep := min(w4, srcW)
				d.addSample(-1, i)
				i += miStep
			}
		}
	}
	if t.AvailL {
		srcH := Num_4x4_Blocks_High[fs.miSize(t.MiRow*f.MiCols+t.MiCol-1)]
		if h4 <= srcH {
			rowOffset := -(t.MiRow & (srcH - 1))
			if rowOffset < 0 {
				doTopLeft = false
			}
			d.addSample(0, -1)
		} else {
			for i := 0; i < min(h4, f.MiRows-t.MiRow); {
				srcH = Num_4x4_Blocks_High[fs.miSize((t.MiRow+i)*f.MiCols+t.MiCol-1)]
				miStep := min(h4, srcH)
				d.addSample(i, -1)
				i += miStep
			}
		}
	}
	if doTopLeft {
		d.addSample(-1, -1)
	}
	if doTopRight && max(w4, h4) <= 16 {
		d.addSample(-1, w4)
	}
	if p.NumSamples == 0 && p.NumSamplesScanned > 0 {
		p.NumSamples = 1
	}
}

// addSample implements the add sample process (7.10.4.2).
func (d *decoder) addSample(deltaRow, deltaCol int) {
	t := &d.tile
	f := &d.fh
	fs := d.frame
	p := &d.mvp
	if p.NumSamplesScanned >= LEAST_SQUARES_SAMPLES_MAX {
		return
	}
	mvRow := t.MiRow + deltaRow
	mvCol := t.MiCol + deltaCol
	if !d.isInside(mvRow, mvCol) || !d.written(mvRow, mvCol) || fs.RefFrames == nil {
		return
	}
	o := mvRow*f.MiCols + mvCol
	if int(fs.RefFrames[o][0]) != t.RefFrame[0] || int(fs.RefFrames[o][1]) != NONE {
		return
	}
	candSz := fs.miSize(o)
	candW4 := Num_4x4_Blocks_Wide[candSz]
	candH4 := Num_4x4_Blocks_High[candSz]
	candRow := mvRow &^ (candH4 - 1)
	candCol := mvCol &^ (candW4 - 1)
	midY := candRow*4 + candH4*2 - 1
	midX := candCol*4 + candW4*2 - 1
	threshold := clip3(16, 112, max(Block_Width[t.MiSize], Block_Height[t.MiSize]))
	co := candRow*f.MiCols + candCol
	if co < 0 || co >= len(fs.Mvs) {
		return
	}
	cmv := fs.Mvs[co][0]
	mvDiffRow := abs(int(cmv[0]) - t.Mv[0][0])
	mvDiffCol := abs(int(cmv[1]) - t.Mv[0][1])
	valid := mvDiffRow+mvDiffCol <= threshold
	p.NumSamplesScanned++
	if !valid && p.NumSamplesScanned > 1 {
		return
	}
	p.CandList[p.NumSamples] = [4]int{midY * 8, midX * 8, midY*8 + int(cmv[0]), midX*8 + int(cmv[1])}
	if valid {
		p.NumSamples++
	}
}

// motionFieldEstimation implements 7.9 (invoked when use_ref_frame_mvs
// is 1, after the frame state is allocated): fills d.frame.MotionFieldMvs.
func (d *decoder) motionFieldEstimation() {
	f := &d.fh
	fs := d.frame
	if d.vs == nil {
		clear(fs.MotionField)
		return
	}
	for dst := LAST_FRAME; dst <= ALTREF_FRAME; dst++ {
		d.mfRefToDst[dst] = d.getRelativeDist(f.OrderHint, f.OrderHints[dst])
	}
	// The projections to run, in order (whether a projection counts for
	// refStamp only depends on the reference's properties).
	var projs [5][2]int
	np := 0
	add := func(src, dstSign int) bool {
		ok, data := d.mfProjectable(src)
		if data {
			projs[np] = [2]int{src, dstSign}
			np++
		}
		return ok
	}
	lastIdx := f.ref_frame_idx[0]
	curGoldOrderHint := f.OrderHints[GOLDEN_FRAME]
	lastAltOrderHint := d.vs.refs[lastIdx&7].savedOrderHints[ALTREF_FRAME]
	if lastAltOrderHint != curGoldOrderHint {
		add(LAST_FRAME, -1)
	}
	refStamp := MFMV_STACK_SIZE - 2
	if d.getRelativeDist(f.OrderHints[BWDREF_FRAME], f.OrderHint) > 0 {
		if add(BWDREF_FRAME, 1) {
			refStamp--
		}
	}
	if d.getRelativeDist(f.OrderHints[ALTREF2_FRAME], f.OrderHint) > 0 {
		if add(ALTREF2_FRAME, 1) {
			refStamp--
		}
	}
	if d.getRelativeDist(f.OrderHints[ALTREF_FRAME], f.OrderHint) > 0 && refStamp >= 0 {
		if add(ALTREF_FRAME, 1) {
			refStamp--
		}
	}
	if refStamp >= 0 {
		add(LAST2_FRAME, -1)
	}
	// MAX_OFFSET_HEIGHT is 0: a projection never leaves its band of 8
	// rows of 8x8 blocks (64 luma rows), so bands are independent and are
	// projected concurrently, each running the projections in order.
	w8 := f.MiCols >> 1
	h8 := f.MiRows >> 1
	nb := (h8 + 7) >> 3
	parallelFor(d.threads, nb, func(b int) {
		y0, y1 := b*8, min(h8, b*8+8)
		clear(fs.MotionField[min(y0*w8, len(fs.MotionField)):min(y1*w8, len(fs.MotionField))])
		for _, p := range projs[:np] {
			d.mfProject(p[0], p[1], y0, y1)
		}
	})
	if h8*w8 < len(fs.MotionField) {
		clear(fs.MotionField[h8*w8:])
	}
}

// mfProjectable reports whether reference src is a valid projection
// source (ok, the projection process does not exit early) and whether it
// has stored motion to project (data).
func (d *decoder) mfProjectable(src int) (ok, data bool) {
	f := &d.fh
	srcIdx := f.ref_frame_idx[src-LAST_FRAME] & 7
	r := &d.vs.refs[srcIdx]
	w8 := f.MiCols >> 1
	h8 := f.MiRows >> 1
	if r.miRows != f.MiRows || r.miCols != f.MiCols || r.frameType == INTRA_ONLY_FRAME || r.frameType == KEY_FRAME {
		return false, false
	}
	m := r.motion
	if m == nil || m.refFrames == nil || m.w8 != w8 || m.h8 != h8 ||
		len(m.refFrames) < w8*h8 || len(m.mvs) < w8*h8 {
		// No inter candidates stored: valid source, nothing projected.
		return true, false
	}
	return true, true
}

// mfProject implements the projection process (7.9.2) for the rows y8 in
// [y0, y1) of a source mfProjectable accepted with data.
func (d *decoder) mfProject(src, dstSign, y0, y1 int) {
	f := &d.fh
	fs := d.frame
	srcIdx := f.ref_frame_idx[src-LAST_FRAME] & 7
	r := &d.vs.refs[srcIdx]
	w8 := f.MiCols >> 1
	h8 := f.MiRows >> 1
	m := r.motion
	refToCur := d.getRelativeDist(f.OrderHints[src], f.OrderHint)
	for y8 := y0; y8 < y1; y8++ {
		for x8 := 0; x8 < w8; x8++ {
			i := y8*w8 + x8
			srcRef := int(m.refFrames[i])
			if srcRef <= INTRA_FRAME || srcRef >= TOTAL_REFS_PER_FRAME {
				continue
			}
			refOffset := d.getRelativeDist(f.OrderHints[src], r.savedOrderHints[srcRef])
			posValid := abs(refToCur) <= MAX_FRAME_DISTANCE && abs(refOffset) <= MAX_FRAME_DISTANCE && refOffset > 0
			if !posValid {
				continue
			}
			mv := [2]int{int(m.mvs[i][0]), int(m.mvs[i][1])}
			projMv := getMvProjection(mv, refToCur*dstSign, refOffset)
			posY8, ok1 := mfProjectPos(y8, projMv[0], dstSign, h8, MAX_OFFSET_HEIGHT)
			posX8, ok2 := mfProjectPos(x8, projMv[1], dstSign, w8, MAX_OFFSET_WIDTH)
			if !ok1 || !ok2 {
				continue
			}
			// MotionFieldMvs[dst][posY8][posX8] for every dst is the
			// projection of mv over refToDst[dst] / refOffset: keep mv and
			// refOffset and project on use (mfProjection).
			if o := posY8*w8 + posX8; o < len(fs.MotionField) && posY8>>3 == y8>>3 {
				fs.MotionField[o] = mfEntry{mv: m.mvs[i], refOffset: int8(refOffset)}
			}
		}
	}
}

// mfEntry is one position of the projected motion field (7.9.2): the
// source motion vector and its refOffset (1 .. MAX_FRAME_DISTANCE; 0 marks
// a position without projection, i.e. MotionFieldMvs equal to -1 << 15).
type mfEntry struct {
	mv        [2]int16
	refOffset int8
}

// mfProjection returns MotionFieldMvs[ref] of entry e (valid entries
// only).
func (d *decoder) mfProjection(e mfEntry, ref int) [2]int {
	return getMvProjection([2]int{int(e.mv[0]), int(e.mv[1])}, d.mfRefToDst[ref&7], int(e.refOffset))
}

// getMvProjection implements the get MV projection process (7.9.3).
func getMvProjection(mv [2]int, numerator, denominator int) [2]int {
	clippedDenominator := min(MAX_FRAME_DISTANCE, denominator)
	if clippedDenominator < 0 {
		clippedDenominator = 0
	}
	clippedNumerator := clip3(-MAX_FRAME_DISTANCE, MAX_FRAME_DISTANCE, numerator)
	var projMv [2]int
	for i := 0; i < 2; i++ {
		scaled := round2Signed(mv[i]*clippedNumerator*Div_Mult[clippedDenominator], 14)
		projMv[i] = clip3(-(1<<14)+1, (1<<14)-1, scaled)
	}
	return projMv
}

// mfProjectPos implements project() of the get block position process
// (7.9.4); ok is posValid for this coordinate.
func mfProjectPos(v8, delta, dstSign, max8, maxOff8 int) (int, bool) {
	base8 := (v8 >> 3) << 3
	var offset8 int
	if delta >= 0 {
		offset8 = delta >> (3 + 1 + MI_SIZE_LOG2)
	} else {
		offset8 = -((-delta) >> (3 + 1 + MI_SIZE_LOG2))
	}
	v8 += dstSign * offset8
	if v8 < 0 || v8 >= max8 || v8 < base8-maxOff8 || v8 >= base8+8+maxOff8 {
		return v8, false
	}
	return v8, true
}

// motionFieldStorage implements the motion field motion vector storage
// process (7.19) for the finished frame and returns the values the
// reference update process saves (SavedRefFrames / SavedMvs).
func (d *decoder) motionFieldStorage() *savedMotion {
	f := &d.fh
	fs := d.frame
	w8, h8 := f.MiCols>>1, f.MiRows>>1
	sm := &savedMotion{w8: w8, h8: h8}
	if fs == nil || fs.RefFrames == nil || len(fs.RefFrames) < f.MiRows*f.MiCols {
		return sm
	}
	sm.refFrames = make([]int8, w8*h8)
	sm.mvs = make([][2]int16, w8*h8)
	var useRef [TOTAL_REFS_PER_FRAME]bool
	for r := LAST_FRAME; r <= ALTREF_FRAME; r++ {
		// RefOrderHint[ref_frame_idx[r - LAST_FRAME]] == OrderHints[r]
		// (the slots are updated only after this process).
		useRef[r] = d.getRelativeDist(f.OrderHints[r], f.OrderHint) < 0
	}
	for y8 := 0; y8 < h8; y8++ {
		row := 2*y8 + 1
		for x8 := 0; x8 < w8; x8++ {
			col := 2*x8 + 1
			o := row*f.MiCols + col
			i := y8*w8 + x8
			ref := int8(NONE)
			var mvOut [2]int16
			for list := 0; list < 2; list++ {
				r := int(fs.RefFrames[o][list])
				if r > INTRA_FRAME && r < TOTAL_REFS_PER_FRAME && useRef[r] {
					mv := fs.Mvs[o][list]
					if abs(int(mv[0])) <= REFMVS_LIMIT && abs(int(mv[1])) <= REFMVS_LIMIT {
						ref = int8(r)
						mvOut = mv
					}
				}
			}
			sm.refFrames[i] = ref
			sm.mvs[i] = mvOut
		}
	}
	return sm
}

package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Intra block copy (allow_intrabc). In an intra frame the only "inter"
// blocks are intra block copy blocks: RefFrame[0] is INTRA_FRAME,
// RefFrame[1] is NONE, motion vectors are whole-sample and GlobalMvs are
// zero, so find_mv_stack reduces to the spatial scan of the neighbouring
// intrabc vectors and the prediction to a clamped copy from the current
// frame.

// mvStack holds the find_mv_stack state for the current block.
type mvStack struct {
	NumMvFound  int
	RefStackMv  [MAX_REF_MV_STACK_SIZE + 2][2]int
	WeightStack [MAX_REF_MV_STACK_SIZE + 2]int
	FoundMatch  bool
}

// findMvStackIntrabc implements find_mv_stack(0) (7.10.2) for an intra
// block copy block in an intra frame.
func (d *decoder) findMvStackIntrabc() {
	t := &d.tile
	st := &d.mvs
	bw4, bh4 := t.bw4, t.bh4
	st.NumMvFound = 0
	st.FoundMatch = false
	d.scanRow(-1)
	foundAboveMatch := st.FoundMatch
	st.FoundMatch = false
	d.scanCol(-1)
	foundLeftMatch := st.FoundMatch
	st.FoundMatch = false
	if max(bw4, bh4) <= 16 {
		d.scanPoint(-1, bw4)
	}
	if st.FoundMatch {
		foundAboveMatch = true
	}
	_ = foundAboveMatch
	_ = foundLeftMatch
	numNearest := st.NumMvFound
	for idx := 0; idx < numNearest; idx++ {
		st.WeightStack[idx] += REF_CAT_LEVEL
	}
	st.FoundMatch = false
	d.scanPoint(-1, -1)
	st.FoundMatch = false
	d.scanRow(-3)
	st.FoundMatch = false
	d.scanCol(-3)
	st.FoundMatch = false
	if bh4 > 1 {
		d.scanRow(-5)
	}
	st.FoundMatch = false
	if bw4 > 1 {
		d.scanCol(-5)
	}
	st.sort(0, numNearest)
	st.sort(numNearest, st.NumMvFound)
	// Extra search: candidates need RefFrames[..][0] > INTRA_FRAME, which
	// never holds in an intra frame; only the global (zero) fill remains.
	for idx := st.NumMvFound; idx < 2; idx++ {
		st.RefStackMv[idx] = [2]int{}
	}
	// Context and clamping process (the contexts are unused for intrabc).
	bw := Block_Width[t.MiSize]
	bh := Block_Height[t.MiSize]
	for idx := 0; idx < st.NumMvFound; idx++ {
		st.RefStackMv[idx][0] = d.clampMvRow(st.RefStackMv[idx][0], MV_BORDER+bh*8)
		st.RefStackMv[idx][1] = d.clampMvCol(st.RefStackMv[idx][1], MV_BORDER+bw*8)
	}
}

func (st *mvStack) sort(start, end int) {
	for end > start {
		newEnd := start
		for idx := start + 1; idx < end; idx++ {
			if st.WeightStack[idx-1] < st.WeightStack[idx] {
				st.WeightStack[idx-1], st.WeightStack[idx] = st.WeightStack[idx], st.WeightStack[idx-1]
				st.RefStackMv[idx-1], st.RefStackMv[idx] = st.RefStackMv[idx], st.RefStackMv[idx-1]
				newEnd = idx
			}
		}
		end = newEnd
	}
}

func (d *decoder) clampMvRow(mvec, border int) int {
	t := &d.tile
	mbToTopEdge := -((t.MiRow * MI_SIZE) * 8)
	mbToBottomEdge := ((d.fh.MiRows - t.bh4 - t.MiRow) * MI_SIZE) * 8
	return clip3(mbToTopEdge-border, mbToBottomEdge+border, mvec)
}

func (d *decoder) clampMvCol(mvec, border int) int {
	t := &d.tile
	mbToLeftEdge := -((t.MiCol * MI_SIZE) * 8)
	mbToRightEdge := ((d.fh.MiCols - t.bw4 - t.MiCol) * MI_SIZE) * 8
	return clip3(mbToLeftEdge-border, mbToRightEdge+border, mvec)
}

// scanRow implements the scan row process (7.10.2.2).
func (d *decoder) scanRow(deltaRow int) {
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
		ln := min(bw4, Num_4x4_Blocks_Wide[d.frame.MiSizes[mvRow*f.MiCols+mvCol]])
		if abs(deltaRow) > 1 {
			ln = max(2, ln)
		}
		if useStep16 {
			ln = max(4, ln)
		}
		d.addRefMvCandidate(mvRow, mvCol, ln*2)
		i += ln
	}
}

// scanCol implements the scan col process (7.10.2.3).
func (d *decoder) scanCol(deltaCol int) {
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
		ln := min(bh4, Num_4x4_Blocks_High[d.frame.MiSizes[mvRow*f.MiCols+mvCol]])
		if abs(deltaCol) > 1 {
			ln = max(2, ln)
		}
		if useStep16 {
			ln = max(4, ln)
		}
		d.addRefMvCandidate(mvRow, mvCol, ln*2)
		i += ln
	}
}

// scanPoint implements the scan point process (7.10.2.4).
func (d *decoder) scanPoint(deltaRow, deltaCol int) {
	t := &d.tile
	mvRow := t.MiRow + deltaRow
	mvCol := t.MiCol + deltaCol
	if d.isInside(mvRow, mvCol) && d.frame.Written[mvRow*d.fh.MiCols+mvCol] {
		d.addRefMvCandidate(mvRow, mvCol, 4)
	}
}

// addRefMvCandidate implements the add reference motion vector process
// (7.10.2.7) and the search stack process (7.10.2.8) for single prediction
// from INTRA_FRAME: only intrabc blocks (IsInters set, RefFrames[0] ==
// INTRA_FRAME) match, through list 0.
func (d *decoder) addRefMvCandidate(mvRow, mvCol, weight int) {
	fs := d.frame
	o := mvRow*d.fh.MiCols + mvCol
	if fs.IsInters[o] == 0 {
		return
	}
	st := &d.mvs
	mv := fs.IntrabcMvs[o]
	// lower_mv_precision with force_integer_mv (a no-op for valid
	// intrabc vectors, which are whole-sample).
	candMv := [2]int{lowerMvPrecision(int(mv[0])), lowerMvPrecision(int(mv[1]))}
	st.FoundMatch = true
	for idx := 0; idx < st.NumMvFound; idx++ {
		if st.RefStackMv[idx] == candMv {
			st.WeightStack[idx] += weight
			return
		}
	}
	if st.NumMvFound < MAX_REF_MV_STACK_SIZE {
		st.RefStackMv[st.NumMvFound] = candMv
		st.WeightStack[st.NumMvFound] = weight
		st.NumMvFound++
	}
}

func lowerMvPrecision(v int) int {
	a := abs(v)
	aInt := (a + 3) >> 3
	if v > 0 {
		return aInt << 3
	}
	return -(aInt << 3)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// assignMvIntrabc implements assign_mv(0) (5.11.26) for intra block copy,
// including read_mv, and checks is_mv_valid (a conformance requirement
// that keeps the copy inside already decoded parts of the tile).
func (d *decoder) assignMvIntrabc() {
	t := &d.tile
	st := &d.mvs
	predMv := st.RefStackMv[0]
	if predMv[0] == 0 && predMv[1] == 0 {
		predMv = st.RefStackMv[1]
	}
	if predMv[0] == 0 && predMv[1] == 0 {
		sbSize := BLOCK_64X64
		if d.seq.use_128x128_superblock {
			sbSize = BLOCK_128X128
		}
		sbSize4 := Num_4x4_Blocks_High[sbSize]
		if t.MiRow-sbSize4 < t.MiRowStart {
			predMv[0] = 0
			predMv[1] = -(sbSize4*MI_SIZE + INTRABC_DELAY_PIXELS) * 8
		} else {
			predMv[0] = -(sbSize4 * MI_SIZE * 8)
			predMv[1] = 0
		}
	}
	// read_mv(0) with MvCtx == MV_INTRABC_CONTEXT.
	var diffMv [2]int
	mvJoint := t.sd.symbol(t.cdf.MvJoint[MV_INTRABC_CONTEXT][:])
	if mvJoint == MV_JOINT_HZVNZ || mvJoint == MV_JOINT_HNZVNZ {
		diffMv[0] = d.readMvComponent(0)
	}
	if mvJoint == MV_JOINT_HNZVZ || mvJoint == MV_JOINT_HNZVNZ {
		diffMv[1] = d.readMvComponent(1)
	}
	t.Mv = [2][2]int{{predMv[0] + diffMv[0], predMv[1] + diffMv[1]}}
	if !d.isMvValid() {
		d.fail(errFormat("invalid intra block copy vector"))
	}
}

// readMvComponent implements read_mv_component (5.11.32) with
// force_integer_mv equal to 1 and allow_high_precision_mv equal to 0.
func (d *decoder) readMvComponent(comp int) int {
	t := &d.tile
	c := &t.cdf
	const ctx = MV_INTRABC_CONTEXT
	mvSign := t.sd.symbol(c.MvSign[ctx][comp][:])
	mvClass := t.sd.symbol(c.MvClass[ctx][comp][:])
	var mag int
	if mvClass == MV_CLASS_0 {
		mvClass0Bit := t.sd.symbol(c.MvClass0Bit[ctx][comp][:])
		mag = ((mvClass0Bit << 3) | (3 << 1) | 1) + 1
	} else {
		dd := 0
		for i := 0; i < mvClass; i++ {
			dd |= t.sd.symbol(c.MvBit[ctx][comp][i][:]) << uint(i)
		}
		mag = CLASS0_SIZE << uint(mvClass+2)
		mag += ((dd << 3) | (3 << 1) | 1) + 1
	}
	if mvSign != 0 {
		return -mag
	}
	return mag
}

// isMvValid implements is_mv_valid(0) (6.10.25).
func (d *decoder) isMvValid() bool {
	t := &d.tile
	s := d.seq
	mv := t.Mv[0]
	if abs(mv[0]) >= 1<<14 || abs(mv[1]) >= 1<<14 {
		return false
	}
	bw := Block_Width[t.MiSize]
	bh := Block_Height[t.MiSize]
	if mv[0]&7 != 0 || mv[1]&7 != 0 {
		return false
	}
	deltaRow := mv[0] >> 3
	deltaCol := mv[1] >> 3
	srcTopEdge := t.MiRow*MI_SIZE + deltaRow
	srcLeftEdge := t.MiCol*MI_SIZE + deltaCol
	srcBottomEdge := srcTopEdge + bh
	srcRightEdge := srcLeftEdge + bw
	if t.HasChroma {
		if bw < 8 && s.subsampling_x != 0 {
			srcLeftEdge -= 4
		}
		if bh < 8 && s.subsampling_y != 0 {
			srcTopEdge -= 4
		}
	}
	if srcTopEdge < t.MiRowStart*MI_SIZE || srcLeftEdge < t.MiColStart*MI_SIZE ||
		srcBottomEdge > t.MiRowEnd*MI_SIZE || srcRightEdge > t.MiColEnd*MI_SIZE {
		return false
	}
	sbH := 64
	if s.use_128x128_superblock {
		sbH = 128
	}
	activeSbRow := (t.MiRow * MI_SIZE) / sbH
	activeSb64Col := (t.MiCol * MI_SIZE) >> 6
	srcSbRow := (srcBottomEdge - 1) / sbH
	srcSb64Col := (srcRightEdge - 1) >> 6
	totalSb64PerRow := ((t.MiColEnd - t.MiColStart - 1) >> 4) + 1
	activeSb64 := activeSbRow*totalSb64PerRow + activeSb64Col
	srcSb64 := srcSbRow*totalSb64PerRow + srcSb64Col
	if srcSb64 >= activeSb64-INTRABC_DELAY_SB64 {
		return false
	}
	gradient := 1 + INTRABC_DELAY_SB64 + b2i(s.use_128x128_superblock)
	wfOffset := gradient * (activeSbRow - srcSbRow)
	if srcSbRow > activeSbRow || srcSb64Col >= activeSb64Col-INTRABC_DELAY_SB64+wfOffset {
		return false
	}
	return true
}

// predictIntrabc implements compute_prediction (5.11.33) for an intra block
// copy block. In an intra frame someUseIntra is always 1, so each plane is
// predicted by one predict_inter call with the block's own vector, using
// the block inter prediction process (7.11.3.4) on CurrFrame with the
// BILINEAR filter and no scaling. Luma vectors are whole-sample; chroma
// positions may be at half samples when subsampled.
func (d *decoder) predictIntrabc() {
	t := &d.tile
	s := d.seq
	f := &d.fh
	np := 1
	if t.HasChroma {
		np = 3
	}
	interRound0, interRound1 := 3, 11
	if s.BitDepth == 12 {
		interRound0, interRound1 = 5, 9
	}
	maxV := (1 << uint(s.BitDepth)) - 1
	for plane := 0; plane < np; plane++ {
		planeSz := d.getPlaneResidualSize(t.MiSize, plane)
		num4x4W := Num_4x4_Blocks_Wide[planeSz]
		num4x4H := Num_4x4_Blocks_High[planeSz]
		subX, subY := 0, 0
		if plane > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		baseX := (t.MiCol >> uint(subX)) * MI_SIZE
		baseY := (t.MiRow >> uint(subY)) * MI_SIZE
		w, h := num4x4W*4, num4x4H*4
		// Motion vector scaling process (7.11.3.3) with xScale == yScale ==
		// 1 << REF_SCALE_SHIFT: positions in 1/16 sample.
		posX := (baseX << SUBPEL_BITS) + ((2 * t.Mv[0][1]) >> uint(subX))
		posY := (baseY << SUBPEL_BITS) + ((2 * t.Mv[0][0]) >> uint(subY))
		intX, fracX := posX>>SUBPEL_BITS, posX&SUBPEL_MASK
		intY, fracY := posY>>SUBPEL_BITS, posY&SUBPEL_MASK
		lastX := ((f.MiCols*MI_SIZE + subX) >> uint(subX)) - 1
		lastY := ((f.MiRows*MI_SIZE + subY) >> uint(subY)) - 1
		pl := &d.frame.planes[plane]
		ih := h + 7
		need := ih * w
		if cap(d.interBuf) < need {
			d.interBuf = make([]int32, need)
		}
		inter := d.interBuf[:need]
		// Subpel_Filters[BILINEAR][frac] is {0, 0, 0, 128-8*frac, 8*frac,
		// 0, 0, 0}.
		fx0, fx1 := 128-8*fracX, 8*fracX
		fy0, fy1 := 128-8*fracY, 8*fracY
		// Only rows 3..h+3 (+1 for a fractional vertical position) of the
		// intermediate array are read by the bilinear filter.
		for r := 3; r < h+3+b2i(fy1 != 0); r++ {
			src := pl.pix[clip3(0, lastY, intY+r-3)*pl.stride:]
			for c := 0; c < w; c++ {
				sum := fx0 * int(src[clip3(0, lastX, intX+c)])
				if fx1 != 0 {
					sum += fx1 * int(src[clip3(0, lastX, intX+c+1)])
				}
				inter[r*w+c] = int32(round2(sum, interRound0))
			}
		}
		for r := 0; r < h; r++ {
			dy := baseY + r
			if dy >= pl.h {
				break
			}
			dst := pl.pix[dy*pl.stride:]
			for c := 0; c < w; c++ {
				dx := baseX + c
				if dx >= pl.w {
					break
				}
				sum := fy0 * int(inter[(r+3)*w+c])
				if fy1 != 0 {
					sum += fy1 * int(inter[(r+4)*w+c])
				}
				dst[dx] = uint16(clip3(0, maxV, round2(sum, interRound1)))
			}
		}
	}
}

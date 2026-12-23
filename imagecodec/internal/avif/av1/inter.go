package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Block-level syntax of inter frames (5.11.18 - 5.11.32) and the CDF
// selection contexts of its syntax elements (8.3.2).

// interFrameModeInfo implements inter_frame_mode_info() (5.11.18).
func (d *decoder) interFrameModeInfo() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	t.use_intrabc = false
	t.LeftRefFrame = [2]int{INTRA_FRAME, NONE}
	t.AboveRefFrame = [2]int{INTRA_FRAME, NONE}
	if t.AvailL {
		rf := fs.RefFrames[t.MiRow*f.MiCols+t.MiCol-1]
		t.LeftRefFrame = [2]int{int(rf[0]), int(rf[1])}
	}
	if t.AvailU {
		rf := fs.RefFrames[(t.MiRow-1)*f.MiCols+t.MiCol]
		t.AboveRefFrame = [2]int{int(rf[0]), int(rf[1])}
	}
	t.LeftIntra = t.LeftRefFrame[0] <= INTRA_FRAME
	t.AboveIntra = t.AboveRefFrame[0] <= INTRA_FRAME
	t.LeftSingle = t.LeftRefFrame[1] <= INTRA_FRAME
	t.AboveSingle = t.AboveRefFrame[1] <= INTRA_FRAME
	t.skip = false
	d.interSegmentId(true)
	d.readSkipMode()
	if t.skip_mode {
		t.skip = true
	} else {
		d.readSkip()
	}
	if !f.SegIdPreSkip {
		d.interSegmentId(false)
	}
	t.Lossless = f.LosslessArray[t.segment_id]
	d.readCdef()
	d.readDeltaQIndex()
	d.readDeltaLf()
	t.ReadDeltas = false
	d.readIsInter()
	// Defaults of the inter-only syntax for intra blocks.
	t.motion_mode = SIMPLE
	t.interintra = false
	t.IsInterIntra = false
	t.compound_type = COMPOUND_AVERAGE
	t.comp_group_idx = 0
	t.compound_idx = 1
	t.interp_filter = [2]int{}
	t.Mv = [2][2]int{}
	if t.is_inter {
		d.interBlockModeInfo()
	} else {
		d.intraBlockModeInfo()
	}
}

// readSkip implements read_skip() (5.11.11).
func (d *decoder) readSkip() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if f.SegIdPreSkip && d.segFeatureActive(SEG_LVL_SKIP) {
		t.skip = true
		return
	}
	ctx := 0
	if t.AvailU {
		ctx += int(fs.Skips[(t.MiRow-1)*f.MiCols+t.MiCol])
	}
	if t.AvailL {
		ctx += int(fs.Skips[t.MiRow*f.MiCols+t.MiCol-1])
	}
	t.skip = t.sd.symbol(t.cdf.Skip[ctx][:]) != 0
}

// readSkipMode implements read_skip_mode() (5.11.10).
func (d *decoder) readSkipMode() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	t.skip_mode = false
	if d.segFeatureActive(SEG_LVL_SKIP) || d.segFeatureActive(SEG_LVL_REF_FRAME) ||
		d.segFeatureActive(SEG_LVL_GLOBALMV) || !f.skip_mode_present ||
		Block_Width[t.MiSize] < 8 || Block_Height[t.MiSize] < 8 {
		return
	}
	ctx := 0
	if t.AvailU {
		ctx += int(fs.SkipModes[(t.MiRow-1)*f.MiCols+t.MiCol])
	}
	if t.AvailL {
		ctx += int(fs.SkipModes[t.MiRow*f.MiCols+t.MiCol-1])
	}
	t.skip_mode = t.sd.symbol(t.cdf.SkipMode[ctx][:]) != 0
}

// getSegmentId implements get_segment_id() (5.11.21).
func (d *decoder) getSegmentId() int {
	f := &d.fh
	t := &d.tile
	prev := d.frame.PrevSegmentIds
	if prev == nil {
		return 0
	}
	xMis := min(f.MiCols-t.MiCol, t.bw4)
	yMis := min(f.MiRows-t.MiRow, t.bh4)
	seg := 7
	for y := 0; y < yMis; y++ {
		o := (t.MiRow+y)*f.MiCols + t.MiCol
		for x := 0; x < xMis; x++ {
			seg = min(seg, int(prev[o+x]))
		}
	}
	return seg
}

// interSegmentId implements inter_segment_id(preSkip) (5.11.19).
func (d *decoder) interSegmentId(preSkip bool) {
	f := &d.fh
	t := &d.tile
	if !f.segmentation_enabled {
		t.segment_id = 0
		return
	}
	predictedSegmentId := d.getSegmentId()
	if !f.segmentation_update_map {
		t.segment_id = predictedSegmentId
		return
	}
	if preSkip && !f.SegIdPreSkip {
		t.segment_id = 0
		return
	}
	setCtx := func(v uint8) {
		for i := 0; i < t.bw4; i++ {
			if c := t.MiCol + i; c < len(t.AboveSegPredContext) {
				t.AboveSegPredContext[c] = v
			}
		}
		for i := 0; i < t.bh4; i++ {
			if r := t.MiRow + i; r < len(t.LeftSegPredContext) {
				t.LeftSegPredContext[r] = v
			}
		}
	}
	if !preSkip && t.skip {
		setCtx(0)
		d.readSegmentId()
		return
	}
	if f.segmentation_temporal_update {
		ctx := int(t.LeftSegPredContext[t.MiRow]) + int(t.AboveSegPredContext[t.MiCol])
		predicted := t.sd.symbol(t.cdf.SegmentIdPredicted[ctx][:]) != 0
		if predicted {
			t.segment_id = predictedSegmentId
		} else {
			d.readSegmentId()
		}
		setCtx(b2u(predicted))
	} else {
		d.readSegmentId()
	}
	if t.segment_id < 0 || t.segment_id >= MAX_SEGMENTS {
		t.segment_id = 0
	}
}

// readIsInter implements read_is_inter() (5.11.20).
func (d *decoder) readIsInter() {
	f := &d.fh
	t := &d.tile
	switch {
	case t.skip_mode:
		t.is_inter = true
	case d.segFeatureActive(SEG_LVL_REF_FRAME):
		t.is_inter = f.FeatureData[t.segment_id][SEG_LVL_REF_FRAME] != INTRA_FRAME
	case d.segFeatureActive(SEG_LVL_GLOBALMV):
		t.is_inter = true
	default:
		ctx := 0
		switch {
		case t.AvailU && t.AvailL:
			if t.LeftIntra && t.AboveIntra {
				ctx = 3
			} else if t.LeftIntra || t.AboveIntra {
				ctx = 1
			}
		case t.AvailU:
			ctx = 2 * b2i(t.AboveIntra)
		case t.AvailL:
			ctx = 2 * b2i(t.LeftIntra)
		}
		t.is_inter = t.sd.symbol(t.cdf.IsInter[ctx][:]) != 0
	}
}

// intraBlockModeInfo implements intra_block_mode_info() (5.11.22).
func (d *decoder) intraBlockModeInfo() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	t.RefFrame = [2]int{INTRA_FRAME, NONE}
	t.PaletteSizeY, t.PaletteSizeUV = 0, 0
	t.use_filter_intra = false
	t.AngleDeltaY, t.AngleDeltaUV = 0, 0
	t.CflAlphaU, t.CflAlphaV = 0, 0
	t.YMode = t.sd.symbol(t.cdf.YMode[Size_Group[t.MiSize]][:])
	if t.MiSize >= BLOCK_8X8 && isDirectionalMode(t.YMode) {
		t.AngleDeltaY = t.sd.symbol(t.cdf.AngleDelta[t.YMode-V_PRED][:]) - MAX_ANGLE_DELTA
	}
	if t.HasChroma {
		cflAllowed := false
		if t.Lossless && Subsampled_Size[t.MiSize][s.subsampling_x][s.subsampling_y] == BLOCK_4X4 {
			cflAllowed = true
		} else if !t.Lossless && max(Block_Width[t.MiSize], Block_Height[t.MiSize]) <= 32 {
			cflAllowed = true
		}
		if cflAllowed {
			t.UVMode = t.sd.symbol(t.cdf.UVModeCflAllowed[t.YMode][:])
		} else {
			t.UVMode = t.sd.symbol(t.cdf.UVModeCflNotAllowed[t.YMode][:])
		}
		if t.UVMode == UV_CFL_PRED {
			d.readCflAlphas()
		}
		if t.MiSize >= BLOCK_8X8 && isDirectionalMode(t.UVMode) {
			t.AngleDeltaUV = t.sd.symbol(t.cdf.AngleDelta[t.UVMode-V_PRED][:]) - MAX_ANGLE_DELTA
		}
	} else {
		t.UVMode = DC_PRED
	}
	if t.MiSize >= BLOCK_8X8 && Block_Width[t.MiSize] <= 64 && Block_Height[t.MiSize] <= 64 &&
		f.allow_screen_content_tools {
		d.paletteModeInfo()
	}
	if s.enable_filter_intra && t.YMode == DC_PRED && t.PaletteSizeY == 0 &&
		max(Block_Width[t.MiSize], Block_Height[t.MiSize]) <= 32 {
		t.use_filter_intra = t.sd.symbol(t.cdf.FilterIntra[t.MiSize][:]) != 0
		if t.use_filter_intra {
			t.filter_intra_mode = t.sd.symbol(t.cdf.FilterIntraMode[:])
		}
	}
}

// interBlockModeInfo implements inter_block_mode_info() (5.11.23).
func (d *decoder) interBlockModeInfo() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	mp := &d.mvp
	t.PaletteSizeY, t.PaletteSizeUV = 0, 0
	t.use_filter_intra = false
	t.AngleDeltaY, t.AngleDeltaUV = 0, 0
	t.UVMode = DC_PRED
	d.readRefFrames()
	isCompound := t.RefFrame[1] > INTRA_FRAME
	d.findMvStack(isCompound)
	switch {
	case t.skip_mode:
		t.YMode = NEAREST_NEARESTMV
	case d.segFeatureActive(SEG_LVL_SKIP) || d.segFeatureActive(SEG_LVL_GLOBALMV):
		t.YMode = GLOBALMV
	case isCompound:
		ctx := Compound_Mode_Ctx_Map[mp.RefMvContext>>1][min(mp.NewMvContext, COMP_NEWMV_CTXS-1)]
		t.YMode = NEAREST_NEARESTMV + t.sd.symbol(t.cdf.CompoundMode[ctx][:])
	default:
		if t.sd.symbol(t.cdf.NewMv[mp.NewMvContext][:]) == 0 {
			t.YMode = NEWMV
		} else if t.sd.symbol(t.cdf.ZeroMv[mp.ZeroMvContext][:]) == 0 {
			t.YMode = GLOBALMV
		} else if t.sd.symbol(t.cdf.RefMv[mp.RefMvContext][:]) == 0 {
			t.YMode = NEARESTMV
		} else {
			t.YMode = NEARMV
		}
	}
	t.RefMvIdx = 0
	if t.YMode == NEWMV || t.YMode == NEW_NEWMV {
		for idx := 0; idx < 2; idx++ {
			if mp.NumMvFound > idx+1 {
				drl := t.sd.symbol(t.cdf.DrlMode[mp.DrlCtxStack[idx]][:])
				if drl == 0 {
					t.RefMvIdx = idx
					break
				}
				t.RefMvIdx = idx + 1
			}
		}
	} else if hasNearmv(t.YMode) {
		t.RefMvIdx = 1
		for idx := 1; idx < 3; idx++ {
			if mp.NumMvFound > idx+1 {
				drl := t.sd.symbol(t.cdf.DrlMode[mp.DrlCtxStack[idx]][:])
				if drl == 0 {
					t.RefMvIdx = idx
					break
				}
				t.RefMvIdx = idx + 1
			}
		}
	}
	d.assignMv(isCompound)
	d.readInterIntraMode(isCompound)
	d.readMotionMode(isCompound)
	d.readCompoundType(isCompound)
	if f.interpolation_filter == SWITCHABLE {
		n := 1
		if s.enable_dual_filter {
			n = 2
		}
		for dir := 0; dir < n; dir++ {
			if d.needsInterpFilter() {
				t.interp_filter[dir] = t.sd.symbol(t.cdf.InterpFilter[d.interpFilterCtx(dir)][:])
			} else {
				t.interp_filter[dir] = EIGHTTAP
			}
		}
		if !s.enable_dual_filter {
			t.interp_filter[1] = t.interp_filter[0]
		}
	} else {
		t.interp_filter = [2]int{f.interpolation_filter, f.interpolation_filter}
	}
}

func hasNearmv(m int) bool {
	return m == NEARMV || m == NEAR_NEARMV || m == NEAR_NEWMV || m == NEW_NEARMV
}

// needsInterpFilter implements needs_interp_filter() (5.11.23).
func (d *decoder) needsInterpFilter() bool {
	f := &d.fh
	t := &d.tile
	large := min(Block_Width[t.MiSize], Block_Height[t.MiSize]) >= 8
	switch {
	case t.skip_mode || t.motion_mode == LOCALWARP:
		return false
	case large && t.YMode == GLOBALMV:
		return f.GmType[t.RefFrame[0]] == TRANSLATION
	case large && t.YMode == GLOBAL_GLOBALMV:
		return f.GmType[t.RefFrame[0]] == TRANSLATION || f.GmType[t.RefFrame[1]] == TRANSLATION
	}
	return true
}

// interpFilterCtx is the CDF selection context of interp_filter.
func (d *decoder) interpFilterCtx(dir int) int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	ctx := ((dir&1)*2 + b2i(t.RefFrame[1] > INTRA_FRAME)) * 4
	leftType, aboveType := 3, 3
	if t.AvailL {
		o := t.MiRow*f.MiCols + t.MiCol - 1
		if int(fs.RefFrames[o][0]) == t.RefFrame[0] || int(fs.RefFrames[o][1]) == t.RefFrame[0] {
			leftType = int(fs.InterpFilters[o][dir])
		}
	}
	if t.AvailU {
		o := (t.MiRow-1)*f.MiCols + t.MiCol
		if int(fs.RefFrames[o][0]) == t.RefFrame[0] || int(fs.RefFrames[o][1]) == t.RefFrame[0] {
			aboveType = int(fs.InterpFilters[o][dir])
		}
	}
	switch {
	case leftType == aboveType:
		ctx += leftType
	case leftType == 3:
		ctx += aboveType
	case aboveType == 3:
		ctx += leftType
	default:
		ctx += 3
	}
	return ctx
}

// countRefs implements count_refs (8.3.2).
func (d *decoder) countRefs(frameType int) int {
	t := &d.tile
	c := 0
	if t.AvailU {
		if t.AboveRefFrame[0] == frameType {
			c++
		}
		if t.AboveRefFrame[1] == frameType {
			c++
		}
	}
	if t.AvailL {
		if t.LeftRefFrame[0] == frameType {
			c++
		}
		if t.LeftRefFrame[1] == frameType {
			c++
		}
	}
	return c
}

func refCountCtx(counts0, counts1 int) int {
	switch {
	case counts0 < counts1:
		return 0
	case counts0 == counts1:
		return 1
	}
	return 2
}

func checkBackward(refFrame int) bool {
	return refFrame >= BWDREF_FRAME && refFrame <= ALTREF_FRAME
}

// Reference frame contexts (8.3.2), named after the syntax elements that
// define them.
func (d *decoder) ctxCompRef() int {
	return refCountCtx(d.countRefs(LAST_FRAME)+d.countRefs(LAST2_FRAME),
		d.countRefs(LAST3_FRAME)+d.countRefs(GOLDEN_FRAME))
}

func (d *decoder) ctxCompRefP1() int {
	return refCountCtx(d.countRefs(LAST_FRAME), d.countRefs(LAST2_FRAME))
}

func (d *decoder) ctxCompRefP2() int {
	return refCountCtx(d.countRefs(LAST3_FRAME), d.countRefs(GOLDEN_FRAME))
}

func (d *decoder) ctxCompBwdref() int {
	return refCountCtx(d.countRefs(BWDREF_FRAME)+d.countRefs(ALTREF2_FRAME), d.countRefs(ALTREF_FRAME))
}

func (d *decoder) ctxCompBwdrefP1() int {
	return refCountCtx(d.countRefs(BWDREF_FRAME), d.countRefs(ALTREF2_FRAME))
}

func (d *decoder) ctxSingleRefP1() int {
	fwd := d.countRefs(LAST_FRAME) + d.countRefs(LAST2_FRAME) + d.countRefs(LAST3_FRAME) +
		d.countRefs(GOLDEN_FRAME)
	bwd := d.countRefs(BWDREF_FRAME) + d.countRefs(ALTREF2_FRAME) + d.countRefs(ALTREF_FRAME)
	return refCountCtx(fwd, bwd)
}

func (d *decoder) ctxUniCompRefP1() int {
	return refCountCtx(d.countRefs(LAST2_FRAME), d.countRefs(LAST3_FRAME)+d.countRefs(GOLDEN_FRAME))
}

func (d *decoder) ctxCompMode() int {
	t := &d.tile
	switch {
	case t.AvailU && t.AvailL:
		switch {
		case t.AboveSingle && t.LeftSingle:
			return b2i(checkBackward(t.AboveRefFrame[0])) ^ b2i(checkBackward(t.LeftRefFrame[0]))
		case t.AboveSingle:
			return 2 + b2i(checkBackward(t.AboveRefFrame[0]) || t.AboveIntra)
		case t.LeftSingle:
			return 2 + b2i(checkBackward(t.LeftRefFrame[0]) || t.LeftIntra)
		}
		return 4
	case t.AvailU:
		if t.AboveSingle {
			return b2i(checkBackward(t.AboveRefFrame[0]))
		}
		return 3
	case t.AvailL:
		if t.LeftSingle {
			return b2i(checkBackward(t.LeftRefFrame[0]))
		}
		return 3
	}
	return 1
}

func isSamedirRefPair(ref0, ref1 int) bool {
	return (ref0 >= BWDREF_FRAME) == (ref1 >= BWDREF_FRAME)
}

func (d *decoder) ctxCompRefType() int {
	t := &d.tile
	above0, above1 := t.AboveRefFrame[0], t.AboveRefFrame[1]
	left0, left1 := t.LeftRefFrame[0], t.LeftRefFrame[1]
	aboveCompInter := t.AvailU && !t.AboveIntra && !t.AboveSingle
	leftCompInter := t.AvailL && !t.LeftIntra && !t.LeftSingle
	aboveUniComp := aboveCompInter && isSamedirRefPair(above0, above1)
	leftUniComp := leftCompInter && isSamedirRefPair(left0, left1)
	switch {
	case t.AvailU && !t.AboveIntra && t.AvailL && !t.LeftIntra:
		samedir := b2i(isSamedirRefPair(above0, left0))
		switch {
		case !aboveCompInter && !leftCompInter:
			return 1 + 2*samedir
		case !aboveCompInter:
			if !leftUniComp {
				return 1
			}
			return 3 + samedir
		case !leftCompInter:
			if !aboveUniComp {
				return 1
			}
			return 3 + samedir
		}
		switch {
		case !aboveUniComp && !leftUniComp:
			return 0
		case !aboveUniComp || !leftUniComp:
			return 2
		}
		return 3 + b2i((above0 == BWDREF_FRAME) == (left0 == BWDREF_FRAME))
	case t.AvailU && t.AvailL:
		switch {
		case aboveCompInter:
			return 1 + 2*b2i(aboveUniComp)
		case leftCompInter:
			return 1 + 2*b2i(leftUniComp)
		}
		return 2
	case aboveCompInter:
		return 4 * b2i(aboveUniComp)
	case leftCompInter:
		return 4 * b2i(leftUniComp)
	}
	return 2
}

// readRefFrames implements read_ref_frames() (5.11.25).
func (d *decoder) readRefFrames() {
	f := &d.fh
	t := &d.tile
	c := &t.cdf
	switch {
	case t.skip_mode:
		t.RefFrame = [2]int{f.SkipModeFrame[0], f.SkipModeFrame[1]}
		return
	case d.segFeatureActive(SEG_LVL_REF_FRAME):
		t.RefFrame = [2]int{f.FeatureData[t.segment_id][SEG_LVL_REF_FRAME], NONE}
		return
	case d.segFeatureActive(SEG_LVL_SKIP) || d.segFeatureActive(SEG_LVL_GLOBALMV):
		t.RefFrame = [2]int{LAST_FRAME, NONE}
		return
	}
	compMode := SINGLE_REFERENCE
	if f.reference_select && min(t.bw4, t.bh4) >= 2 {
		compMode = t.sd.symbol(c.CompMode[d.ctxCompMode()][:])
	}
	if compMode == COMPOUND_REFERENCE {
		compRefType := t.sd.symbol(c.CompRefType[d.ctxCompRefType()][:])
		if compRefType == UNIDIR_COMP_REFERENCE {
			if t.sd.symbol(c.UniCompRef[d.ctxSingleRefP1()][0][:]) != 0 {
				t.RefFrame = [2]int{BWDREF_FRAME, ALTREF_FRAME}
			} else if t.sd.symbol(c.UniCompRef[d.ctxUniCompRefP1()][1][:]) != 0 {
				if t.sd.symbol(c.UniCompRef[d.ctxCompRefP2()][2][:]) != 0 {
					t.RefFrame = [2]int{LAST_FRAME, GOLDEN_FRAME}
				} else {
					t.RefFrame = [2]int{LAST_FRAME, LAST3_FRAME}
				}
			} else {
				t.RefFrame = [2]int{LAST_FRAME, LAST2_FRAME}
			}
			return
		}
		if t.sd.symbol(c.CompRef[d.ctxCompRef()][0][:]) == 0 {
			if t.sd.symbol(c.CompRef[d.ctxCompRefP1()][1][:]) != 0 {
				t.RefFrame[0] = LAST2_FRAME
			} else {
				t.RefFrame[0] = LAST_FRAME
			}
		} else {
			if t.sd.symbol(c.CompRef[d.ctxCompRefP2()][2][:]) != 0 {
				t.RefFrame[0] = GOLDEN_FRAME
			} else {
				t.RefFrame[0] = LAST3_FRAME
			}
		}
		if t.sd.symbol(c.CompBwdRef[d.ctxCompBwdref()][0][:]) == 0 {
			if t.sd.symbol(c.CompBwdRef[d.ctxCompBwdrefP1()][1][:]) != 0 {
				t.RefFrame[1] = ALTREF2_FRAME
			} else {
				t.RefFrame[1] = BWDREF_FRAME
			}
		} else {
			t.RefFrame[1] = ALTREF_FRAME
		}
		return
	}
	if t.sd.symbol(c.SingleRef[d.ctxSingleRefP1()][0][:]) != 0 {
		if t.sd.symbol(c.SingleRef[d.ctxCompBwdref()][1][:]) == 0 {
			if t.sd.symbol(c.SingleRef[d.ctxCompBwdrefP1()][5][:]) != 0 {
				t.RefFrame[0] = ALTREF2_FRAME
			} else {
				t.RefFrame[0] = BWDREF_FRAME
			}
		} else {
			t.RefFrame[0] = ALTREF_FRAME
		}
	} else {
		if t.sd.symbol(c.SingleRef[d.ctxCompRef()][2][:]) != 0 {
			if t.sd.symbol(c.SingleRef[d.ctxCompRefP2()][4][:]) != 0 {
				t.RefFrame[0] = GOLDEN_FRAME
			} else {
				t.RefFrame[0] = LAST3_FRAME
			}
		} else {
			if t.sd.symbol(c.SingleRef[d.ctxCompRefP1()][3][:]) != 0 {
				t.RefFrame[0] = LAST2_FRAME
			} else {
				t.RefFrame[0] = LAST_FRAME
			}
		}
	}
	t.RefFrame[1] = NONE
}

// getMode implements get_mode(refList) (5.11.30).
func getMode(yMode, refList int) int {
	if refList == 0 {
		switch {
		case yMode < NEAREST_NEARESTMV:
			return yMode
		case yMode == NEW_NEWMV || yMode == NEW_NEARESTMV || yMode == NEW_NEARMV:
			return NEWMV
		case yMode == NEAREST_NEARESTMV || yMode == NEAREST_NEWMV:
			return NEARESTMV
		case yMode == NEAR_NEARMV || yMode == NEAR_NEWMV:
			return NEARMV
		}
		return GLOBALMV
	}
	switch {
	case yMode == NEW_NEWMV || yMode == NEAREST_NEWMV || yMode == NEAR_NEWMV:
		return NEWMV
	case yMode == NEAREST_NEARESTMV || yMode == NEW_NEARESTMV:
		return NEARESTMV
	case yMode == NEAR_NEARMV || yMode == NEW_NEARMV:
		return NEARMV
	}
	return GLOBALMV
}

// assignMv implements assign_mv(isCompound) (5.11.26) for inter blocks
// (use_intrabc is 0 in inter frames).
func (d *decoder) assignMv(isCompound bool) {
	t := &d.tile
	mp := &d.mvp
	n := 1 + b2i(isCompound)
	for i := 0; i < n; i++ {
		compMode := getMode(t.YMode, i)
		if compMode == GLOBALMV {
			t.PredMv[i] = mp.GlobalMvs[i]
		} else {
			pos := t.RefMvIdx
			if compMode == NEARESTMV {
				pos = 0
			}
			if compMode == NEWMV && mp.NumMvFound <= 1 {
				pos = 0
			}
			t.PredMv[i] = mp.RefStackMv[pos][i]
		}
		if compMode == NEWMV {
			d.readMv(i)
		} else {
			t.Mv[i] = t.PredMv[i]
		}
	}
	// is_mv_valid (conformance): keeps every later computation bounded.
	for i := 0; i < n; i++ {
		if abs(t.Mv[i][0]) >= 1<<14 || abs(t.Mv[i][1]) >= 1<<14 {
			d.fail(errFormat("motion vector out of range"))
		}
	}
	if !isCompound {
		t.Mv[1] = [2]int{}
	}
}

// readMv implements read_mv(ref) (5.11.31) with MvCtx = 0.
func (d *decoder) readMv(ref int) {
	t := &d.tile
	var diffMv [2]int
	mvJoint := t.sd.symbol(t.cdf.MvJoint[0][:])
	if mvJoint == MV_JOINT_HZVNZ || mvJoint == MV_JOINT_HNZVNZ {
		diffMv[0] = d.readMvComponentInter(0)
	}
	if mvJoint == MV_JOINT_HNZVZ || mvJoint == MV_JOINT_HNZVNZ {
		diffMv[1] = d.readMvComponentInter(1)
	}
	t.Mv[ref] = [2]int{t.PredMv[ref][0] + diffMv[0], t.PredMv[ref][1] + diffMv[1]}
}

// readMvComponentInter implements read_mv_component(comp) (5.11.32) for
// MvCtx = 0.
func (d *decoder) readMvComponentInter(comp int) int {
	f := &d.fh
	t := &d.tile
	c := &t.cdf
	mvSign := t.sd.symbol(c.MvSign[0][comp][:])
	mvClass := t.sd.symbol(c.MvClass[0][comp][:])
	var mag int
	if mvClass == MV_CLASS_0 {
		mvClass0Bit := t.sd.symbol(c.MvClass0Bit[0][comp][:])
		fr, hp := 3, 1
		if !f.force_integer_mv {
			fr = t.sd.symbol(c.MvClass0Fr[0][comp][mvClass0Bit][:])
		}
		if f.allow_high_precision_mv {
			hp = t.sd.symbol(c.MvClass0Hp[0][comp][:])
		}
		mag = ((mvClass0Bit << 3) | (fr << 1) | hp) + 1
	} else {
		dd := 0
		for i := 0; i < mvClass; i++ {
			dd |= t.sd.symbol(c.MvBit[0][comp][i][:]) << uint(i)
		}
		mag = CLASS0_SIZE << uint(mvClass+2)
		fr, hp := 3, 1
		if !f.force_integer_mv {
			fr = t.sd.symbol(c.MvFr[0][comp][:])
		}
		if f.allow_high_precision_mv {
			hp = t.sd.symbol(c.MvHp[0][comp][:])
		}
		mag += ((dd << 3) | (fr << 1) | hp) + 1
	}
	if mvSign != 0 {
		return -mag
	}
	return mag
}

// isScaled implements is_scaled(refFrame) (5.11.27).
func (d *decoder) isScaled(refFrame int) bool {
	f := &d.fh
	r := &d.vs.refs[f.ref_frame_idx[refFrame-LAST_FRAME]]
	xScale := ((r.upscaledWidth << REF_SCALE_SHIFT) + f.FrameWidth/2) / f.FrameWidth
	yScale := ((r.frameHeight << REF_SCALE_SHIFT) + f.FrameHeight/2) / f.FrameHeight
	const noScale = 1 << REF_SCALE_SHIFT
	return xScale != noScale || yScale != noScale
}

// readMotionMode implements read_motion_mode(isCompound) (5.11.27).
func (d *decoder) readMotionMode(isCompound bool) {
	f := &d.fh
	t := &d.tile
	t.motion_mode = SIMPLE
	if t.skip_mode || !f.is_motion_mode_switchable {
		return
	}
	if min(Block_Width[t.MiSize], Block_Height[t.MiSize]) < 8 {
		return
	}
	if !f.force_integer_mv && (t.YMode == GLOBALMV || t.YMode == GLOBAL_GLOBALMV) {
		if f.GmType[t.RefFrame[0]] > TRANSLATION {
			return
		}
	}
	if isCompound || t.RefFrame[1] == INTRA_FRAME || !d.hasOverlappableCandidates() {
		return
	}
	d.findWarpSamples()
	if f.force_integer_mv || d.mvp.NumSamples == 0 || !f.allow_warped_motion || d.isScaled(t.RefFrame[0]) {
		if t.sd.symbol(t.cdf.UseObmc[t.MiSize][:]) != 0 {
			t.motion_mode = OBMC
		}
	} else {
		t.motion_mode = t.sd.symbol(t.cdf.MotionMode[t.MiSize][:])
	}
}

// readInterIntraMode implements read_interintra_mode(isCompound) (5.11.28).
func (d *decoder) readInterIntraMode(isCompound bool) {
	s := d.seq
	t := &d.tile
	t.interintra = false
	if !t.skip_mode && s.enable_interintra_compound && !isCompound &&
		t.MiSize >= BLOCK_8X8 && t.MiSize <= BLOCK_32X32 {
		ctx := Size_Group[t.MiSize] - 1
		t.interintra = t.sd.symbol(t.cdf.InterIntra[ctx][:]) != 0
		if t.interintra {
			t.interintra_mode = t.sd.symbol(t.cdf.InterIntraMode[ctx][:])
			t.RefFrame[1] = INTRA_FRAME
			t.AngleDeltaY, t.AngleDeltaUV = 0, 0
			t.use_filter_intra = false
			t.wedge_interintra = t.sd.symbol(t.cdf.WedgeInterIntra[t.MiSize][:]) != 0
			if t.wedge_interintra {
				t.wedge_index = t.sd.symbol(t.cdf.WedgeIndex[t.MiSize][:])
				t.wedge_sign = 0
			}
		}
	}
}

// readCompoundType implements read_compound_type(isCompound) (5.11.29).
func (d *decoder) readCompoundType(isCompound bool) {
	s := d.seq
	t := &d.tile
	t.comp_group_idx = 0
	t.compound_idx = 1
	if t.skip_mode {
		t.compound_type = COMPOUND_AVERAGE
		return
	}
	if isCompound {
		n := Wedge_Bits[t.MiSize]
		if s.enable_masked_compound {
			t.comp_group_idx = t.sd.symbol(t.cdf.CompGroupIdx[d.ctxCompGroupIdx()][:])
		}
		if t.comp_group_idx == 0 {
			if s.enable_jnt_comp {
				t.compound_idx = t.sd.symbol(t.cdf.CompoundIdx[d.ctxCompoundIdx()][:])
				if t.compound_idx != 0 {
					t.compound_type = COMPOUND_AVERAGE
				} else {
					t.compound_type = COMPOUND_DISTANCE
				}
			} else {
				t.compound_type = COMPOUND_AVERAGE
			}
		} else if n == 0 {
			t.compound_type = COMPOUND_DIFFWTD
		} else {
			t.compound_type = t.sd.symbol(t.cdf.CompoundType[t.MiSize][:])
		}
		if t.compound_type == COMPOUND_WEDGE {
			t.wedge_index = t.sd.symbol(t.cdf.WedgeIndex[t.MiSize][:])
			t.wedge_sign = t.sd.literal(1)
		} else if t.compound_type == COMPOUND_DIFFWTD {
			t.mask_type = t.sd.literal(1)
		}
		return
	}
	if t.interintra {
		if t.wedge_interintra {
			t.compound_type = COMPOUND_WEDGE
		} else {
			t.compound_type = COMPOUND_INTRA
		}
	} else {
		t.compound_type = COMPOUND_AVERAGE
	}
}

func (d *decoder) ctxCompGroupIdx() int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	ctx := 0
	if t.AvailU {
		if !t.AboveSingle {
			ctx += int(fs.CompGroupIdxs[(t.MiRow-1)*f.MiCols+t.MiCol])
		} else if t.AboveRefFrame[0] == ALTREF_FRAME {
			ctx += 3
		}
	}
	if t.AvailL {
		if !t.LeftSingle {
			ctx += int(fs.CompGroupIdxs[t.MiRow*f.MiCols+t.MiCol-1])
		} else if t.LeftRefFrame[0] == ALTREF_FRAME {
			ctx += 3
		}
	}
	return min(5, ctx)
}

func (d *decoder) ctxCompoundIdx() int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	fwd := abs(d.getRelativeDist(f.OrderHints[t.RefFrame[0]], f.OrderHint))
	bck := abs(d.getRelativeDist(f.OrderHints[t.RefFrame[1]], f.OrderHint))
	ctx := 0
	if fwd == bck {
		ctx = 3
	}
	if t.AvailU {
		if !t.AboveSingle {
			ctx += int(fs.CompoundIdxs[(t.MiRow-1)*f.MiCols+t.MiCol])
		} else if t.AboveRefFrame[0] == ALTREF_FRAME {
			ctx++
		}
	}
	if t.AvailL {
		if !t.LeftSingle {
			ctx += int(fs.CompoundIdxs[t.MiRow*f.MiCols+t.MiCol-1])
		} else if t.LeftRefFrame[0] == ALTREF_FRAME {
			ctx++
		}
	}
	return ctx
}

// storeInterModeInfo stores the inter mode info of the current block
// (decode_block, 5.11.5) for the rows x cols positions inside the frame.
func (d *decoder) storeInterModeInfo(rows, cols int) {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	rf := [2]int8{int8(t.RefFrame[0]), int8(t.RefFrame[1])}
	var mvs [2][2]int16
	var filt [2]uint8
	var cgi, ci uint8
	if t.is_inter {
		mvs[0] = [2]int16{int16(t.Mv[0][0]), int16(t.Mv[0][1])}
		if t.RefFrame[1] > INTRA_FRAME {
			mvs[1] = [2]int16{int16(t.Mv[1][0]), int16(t.Mv[1][1])}
		}
		filt = [2]uint8{uint8(t.interp_filter[0]), uint8(t.interp_filter[1])}
		cgi, ci = uint8(t.comp_group_idx), uint8(t.compound_idx)
	}
	sm := b2u(t.skip_mode)
	for y := 0; y < rows; y++ {
		o := (t.MiRow+y)*f.MiCols + t.MiCol
		for x := o; x < o+cols; x++ {
			fs.RefFrames[x] = rf
			fs.RefFrame0[x] = rf[0]
			fs.Mvs[x] = mvs
			fs.InterpFilters[x] = filt
			fs.CompGroupIdxs[x] = cgi
			fs.CompoundIdxs[x] = ci
			fs.SkipModes[x] = sm
			fs.Written[x] = true
		}
	}
}

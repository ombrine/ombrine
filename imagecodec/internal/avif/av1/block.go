package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// decodeBlock implements decode_block() (5.11.5).
func (d *decoder) decodeBlock(r, c, subSize int) {
	f := &d.fh
	s := d.seq
	t := &d.tile
	fs := d.frame
	t.MiRow, t.MiCol, t.MiSize = r, c, subSize
	bw4 := Num_4x4_Blocks_Wide[subSize]
	bh4 := Num_4x4_Blocks_High[subSize]
	t.bw4, t.bh4 = bw4, bh4
	switch {
	case bh4 == 1 && s.subsampling_y != 0 && (r&1) == 0:
		t.HasChroma = false
	case bw4 == 1 && s.subsampling_x != 0 && (c&1) == 0:
		t.HasChroma = false
	default:
		t.HasChroma = s.NumPlanes > 1
	}
	t.AvailU = d.isInside(r-1, c)
	t.AvailL = d.isInside(r, c-1)
	t.AvailUChroma, t.AvailLChroma = t.AvailU, t.AvailL
	if t.HasChroma {
		if s.subsampling_y != 0 && bh4 == 1 {
			t.AvailUChroma = d.isInside(r-2, c)
		}
		if s.subsampling_x != 0 && bw4 == 1 {
			t.AvailLChroma = d.isInside(r, c-2)
		}
		// get_plane_residual_size must not return BLOCK_INVALID.
		if Subsampled_Size[subSize][s.subsampling_x][s.subsampling_y] == BLOCK_INVALID {
			d.fail(errFormat("invalid chroma block size"))
		}
	} else {
		t.AvailUChroma, t.AvailLChroma = false, false
	}
	if f.FrameIsIntra {
		d.intraFrameModeInfo()
	} else {
		d.interFrameModeInfo()
	}
	d.paletteTokens()
	d.readBlockTxSize()
	if t.skip {
		d.resetBlockContext(bw4, bh4)
	}
	// Store the mode info needed by later blocks (only the part inside
	// the frame).
	rows := min(bh4, f.MiRows-r)
	cols := min(bw4, f.MiCols-c)
	isInter := b2u(t.is_inter)
	for y := 0; y < rows; y++ {
		o := (r+y)*f.MiCols + c
		for x := 0; x < cols; x++ {
			fs.YModes[o+x] = uint8(t.YMode)
			if t.HasChroma && !t.is_inter {
				fs.UVModes[o+x] = uint8(t.UVMode)
			}
			fs.IsInters[o+x] = isInter
			if fs.IntrabcMvs != nil {
				fs.IntrabcMvs[o+x] = [2]int16{int16(t.Mv[0][0]), int16(t.Mv[0][1])}
				fs.Written[o+x] = true
			}
		}
	}
	if fs.RefFrames != nil {
		d.storeInterModeInfo(rows, cols)
	}
	if t.is_inter && !t.use_intrabc && t.motion_mode == LOCALWARP {
		d.localWarpParams()
	}
	if d.mode == modeParse {
		d.saveBlock()
	} else {
		d.computePrediction()
	}
	d.residual()
	skip := b2u(t.skip)
	for y := 0; y < rows; y++ {
		o := (r+y)*f.MiCols + c
		for x := 0; x < cols; x++ {
			fs.Skips[o+x] = skip
			fs.TxSizes[o+x] = uint8(t.TxSize)
			fs.MiSizes[o+x] = uint8(t.MiSize)
			fs.SegmentIds[o+x] = uint8(t.segment_id)
			fs.PaletteSizes[0][o+x] = uint8(t.PaletteSizeY)
			fs.PaletteSizes[1][o+x] = uint8(t.PaletteSizeUV)
			if fs.DeltaLFs[0] != nil {
				for i := 0; i < FRAME_LF_COUNT; i++ {
					fs.DeltaLFs[i][o+x] = int8(t.DeltaLF[i])
				}
			}
		}
	}
	if t.PaletteSizeY > 0 || t.PaletteSizeUV > 0 {
		for x := 0; x < cols; x++ {
			t.abovePalColors[0][c+x] = t.palette_colors_y
			t.abovePalColors[1][c+x] = t.palette_colors_u
		}
		for y := 0; y < rows; y++ {
			t.leftPalColors[0][r+y] = t.palette_colors_y
			t.leftPalColors[1][r+y] = t.palette_colors_u
		}
	}
}

func b2u(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// resetBlockContext implements reset_block_context() (5.11.5).
func (d *decoder) resetBlockContext(bw4, bh4 int) {
	s := d.seq
	t := &d.tile
	np := 1
	if t.HasChroma {
		np = 3
	}
	for p := 0; p < np; p++ {
		subX, subY := 0, 0
		if p > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		for i := t.MiCol >> uint(subX); i < (t.MiCol+bw4)>>uint(subX); i++ {
			t.AboveLevelContext[p][i] = 0
			t.AboveDcContext[p][i] = 0
		}
		for i := t.MiRow >> uint(subY); i < (t.MiRow+bh4)>>uint(subY); i++ {
			t.LeftLevelContext[p][i] = 0
			t.LeftDcContext[p][i] = 0
		}
	}
}

// intraFrameModeInfo implements intra_frame_mode_info() (5.11.7).
func (d *decoder) intraFrameModeInfo() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	fs := d.frame
	t.skip = false
	if f.SegIdPreSkip {
		d.intraSegmentId()
	}
	// read_skip()
	if f.SegIdPreSkip && d.segFeatureActive(SEG_LVL_SKIP) {
		t.skip = true
	} else {
		ctx := 0
		if t.AvailU {
			ctx += int(fs.Skips[(t.MiRow-1)*f.MiCols+t.MiCol])
		}
		if t.AvailL {
			ctx += int(fs.Skips[t.MiRow*f.MiCols+t.MiCol-1])
		}
		t.skip = t.sd.symbol(t.cdf.Skip[ctx][:]) != 0
	}
	if !f.SegIdPreSkip {
		d.intraSegmentId()
	}
	d.readCdef()
	d.readDeltaQIndex()
	d.readDeltaLf()
	t.ReadDeltas = false
	t.use_intrabc = false
	if f.allow_intrabc {
		t.use_intrabc = t.sd.symbol(t.cdf.Intrabc[:]) != 0
	}
	t.PaletteSizeY, t.PaletteSizeUV = 0, 0
	t.use_filter_intra = false
	t.AngleDeltaY, t.AngleDeltaUV = 0, 0
	t.CflAlphaU, t.CflAlphaV = 0, 0
	if t.use_intrabc {
		t.is_inter = true
		t.YMode = DC_PRED
		t.UVMode = DC_PRED
		d.findMvStackIntrabc()
		d.assignMvIntrabc()
		return
	}
	t.is_inter = false
	t.Mv = [2][2]int{}
	// intra_frame_y_mode
	aboveMode, leftMode := DC_PRED, DC_PRED
	if t.AvailU {
		aboveMode = int(fs.YModes[(t.MiRow-1)*f.MiCols+t.MiCol])
	}
	if t.AvailL {
		leftMode = int(fs.YModes[t.MiRow*f.MiCols+t.MiCol-1])
	}
	t.YMode = t.sd.symbol(t.cdf.IntraFrameYMode[Intra_Mode_Context[aboveMode]][Intra_Mode_Context[leftMode]][:])
	// intra_angle_info_y()
	if t.MiSize >= BLOCK_8X8 && isDirectionalMode(t.YMode) {
		t.AngleDeltaY = t.sd.symbol(t.cdf.AngleDelta[t.YMode-V_PRED][:]) - MAX_ANGLE_DELTA
	}
	if t.HasChroma {
		// uv_mode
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
		// intra_angle_info_uv()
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
	// filter_intra_mode_info()
	if s.enable_filter_intra && t.YMode == DC_PRED && t.PaletteSizeY == 0 &&
		max(Block_Width[t.MiSize], Block_Height[t.MiSize]) <= 32 {
		t.use_filter_intra = t.sd.symbol(t.cdf.FilterIntra[t.MiSize][:]) != 0
		if t.use_filter_intra {
			t.filter_intra_mode = t.sd.symbol(t.cdf.FilterIntraMode[:])
		}
	}
}

func isDirectionalMode(mode int) bool { return mode >= V_PRED && mode <= D67_PRED }

func (d *decoder) segFeatureActive(feature int) bool {
	f := &d.fh
	return f.segmentation_enabled && f.FeatureEnabled[d.tile.segment_id][feature]
}

// intraSegmentId implements intra_segment_id() (5.11.8).
func (d *decoder) intraSegmentId() {
	f := &d.fh
	t := &d.tile
	if f.segmentation_enabled {
		d.readSegmentId()
	} else {
		t.segment_id = 0
	}
	t.Lossless = f.LosslessArray[t.segment_id]
}

// readSegmentId implements read_segment_id() (5.11.9).
func (d *decoder) readSegmentId() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	prevUL, prevU, prevL := -1, -1, -1
	if t.AvailU && t.AvailL {
		prevUL = int(fs.SegmentIds[(t.MiRow-1)*f.MiCols+t.MiCol-1])
	}
	if t.AvailU {
		prevU = int(fs.SegmentIds[(t.MiRow-1)*f.MiCols+t.MiCol])
	}
	if t.AvailL {
		prevL = int(fs.SegmentIds[t.MiRow*f.MiCols+t.MiCol-1])
	}
	var pred int
	switch {
	case prevU == -1:
		if prevL != -1 {
			pred = prevL
		}
	case prevL == -1:
		pred = prevU
	case prevUL == prevU:
		pred = prevU
	default:
		pred = prevL
	}
	if t.skip {
		t.segment_id = pred
	} else {
		ctx := 0
		switch {
		case prevUL < 0:
			ctx = 0
		case prevUL == prevU && prevUL == prevL:
			ctx = 2
		case prevUL == prevU || prevUL == prevL || prevU == prevL:
			ctx = 1
		}
		v := t.sd.symbol(t.cdf.SegmentId[ctx][:])
		t.segment_id = negDeinterleave(v, pred, f.LastActiveSegId+1)
	}
	// Out-of-range values are non-conformant; keep indices valid.
	if t.segment_id < 0 || t.segment_id >= MAX_SEGMENTS {
		t.segment_id = 0
	}
}

func negDeinterleave(diff, ref, max int) int {
	if ref == 0 {
		return diff
	}
	if ref >= max-1 {
		return max - diff - 1
	}
	if 2*ref < max {
		if diff <= 2*ref {
			if diff&1 != 0 {
				return ref + ((diff + 1) >> 1)
			}
			return ref - (diff >> 1)
		}
		return diff
	}
	if diff <= 2*(max-ref-1) {
		if diff&1 != 0 {
			return ref + ((diff + 1) >> 1)
		}
		return ref - (diff >> 1)
	}
	return max - (diff + 1)
}

// readCdef implements read_cdef() (5.11.56).
func (d *decoder) readCdef() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if t.skip || f.CodedLossless || !d.seq.enable_cdef || f.allow_intrabc {
		return
	}
	cdefSize4 := Num_4x4_Blocks_Wide[BLOCK_64X64]
	r := t.MiRow &^ (cdefSize4 - 1)
	c := t.MiCol &^ (cdefSize4 - 1)
	idx := (r>>4)*fs.cdefStride + (c >> 4)
	if fs.CdefIdx[idx] == -1 {
		v := int8(t.sd.literal(f.cdef_bits))
		fs.CdefIdx[idx] = v
		w4 := t.bw4
		h4 := t.bh4
		for i := r; i < r+h4; i += cdefSize4 {
			for j := c; j < c+w4; j += cdefSize4 {
				if i < f.MiRows && j < f.MiCols {
					fs.CdefIdx[(i>>4)*fs.cdefStride+(j>>4)] = v
				}
			}
		}
	}
}

// readDeltaQIndex implements read_delta_qindex() (5.11.12).
func (d *decoder) readDeltaQIndex() {
	f := &d.fh
	t := &d.tile
	sbSize := BLOCK_64X64
	if d.seq.use_128x128_superblock {
		sbSize = BLOCK_128X128
	}
	if t.MiSize == sbSize && t.skip {
		return
	}
	if t.ReadDeltas {
		deltaQAbs := t.sd.symbol(t.cdf.DeltaQ[:])
		if deltaQAbs == DELTA_Q_SMALL {
			remBits := t.sd.literal(3) + 1
			absBits := t.sd.literal(remBits)
			deltaQAbs = absBits + (1 << uint(remBits)) + 1
		}
		if deltaQAbs != 0 {
			reduced := deltaQAbs
			if t.sd.literal(1) != 0 {
				reduced = -deltaQAbs
			}
			t.CurrentQIndex = clip3(1, 255, t.CurrentQIndex+(reduced<<uint(f.delta_q_res)))
		}
	}
}

// readDeltaLf implements read_delta_lf() (5.11.13).
func (d *decoder) readDeltaLf() {
	f := &d.fh
	t := &d.tile
	sbSize := BLOCK_64X64
	if d.seq.use_128x128_superblock {
		sbSize = BLOCK_128X128
	}
	if t.MiSize == sbSize && t.skip {
		return
	}
	if t.ReadDeltas && f.delta_lf_present {
		frameLfCount := 1
		if f.delta_lf_multi {
			if d.seq.NumPlanes > 1 {
				frameLfCount = FRAME_LF_COUNT
			} else {
				frameLfCount = FRAME_LF_COUNT - 2
			}
		}
		for i := 0; i < frameLfCount; i++ {
			var cdf []uint16
			if f.delta_lf_multi {
				cdf = t.cdf.DeltaLFMulti[i][:]
			} else {
				cdf = t.cdf.DeltaLF[:]
			}
			deltaLfAbs := t.sd.symbol(cdf)
			if deltaLfAbs == DELTA_LF_SMALL {
				n := t.sd.literal(3) + 1
				absBits := t.sd.literal(n)
				deltaLfAbs = absBits + (1 << uint(n)) + 1
			}
			if deltaLfAbs != 0 {
				reduced := deltaLfAbs
				if t.sd.literal(1) != 0 {
					reduced = -deltaLfAbs
				}
				t.DeltaLF[i] = clip3(-MAX_LOOP_FILTER, MAX_LOOP_FILTER, t.DeltaLF[i]+(reduced<<uint(f.delta_lf_res)))
			}
		}
	}
}

// readCflAlphas implements read_cfl_alphas() (5.11.45).
func (d *decoder) readCflAlphas() {
	t := &d.tile
	signs := t.sd.symbol(t.cdf.CflSign[:])
	signU := (signs + 1) / 3
	signV := (signs + 1) % 3
	if signU != CFL_SIGN_ZERO {
		ctx := (signU-1)*3 + signV
		t.CflAlphaU = 1 + t.sd.symbol(t.cdf.CflAlpha[ctx][:])
		if signU == CFL_SIGN_NEG {
			t.CflAlphaU = -t.CflAlphaU
		}
	} else {
		t.CflAlphaU = 0
	}
	if signV != CFL_SIGN_ZERO {
		ctx := (signV-1)*3 + signU
		t.CflAlphaV = 1 + t.sd.symbol(t.cdf.CflAlpha[ctx][:])
		if signV == CFL_SIGN_NEG {
			t.CflAlphaV = -t.CflAlphaV
		}
	} else {
		t.CflAlphaV = 0
	}
}

// readBlockTxSize implements read_block_tx_size() (5.11.15) and
// read_tx_size() / read_var_tx_size().
func (d *decoder) readBlockTxSize() {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	bw4, bh4 := t.bw4, t.bh4
	if f.TxMode == TX_MODE_SELECT && t.MiSize > BLOCK_4X4 && t.is_inter && !t.skip && !t.Lossless {
		maxTxSz := Max_Tx_Size_Rect[t.MiSize]
		txW4 := Tx_Width[maxTxSz] / MI_SIZE
		txH4 := Tx_Height[maxTxSz] / MI_SIZE
		for row := t.MiRow; row < t.MiRow+bh4; row += txH4 {
			for col := t.MiCol; col < t.MiCol+bw4; col += txW4 {
				d.readVarTxSize(row, col, maxTxSz, 0)
			}
		}
		return
	}
	d.readTxSize(!t.skip || !t.is_inter)
	rows := min(bh4, f.MiRows-t.MiRow)
	cols := min(bw4, f.MiCols-t.MiCol)
	for y := 0; y < rows; y++ {
		o := (t.MiRow+y)*f.MiCols + t.MiCol
		for x := 0; x < cols; x++ {
			fs.InterTxSizes[o+x] = uint8(t.TxSize)
		}
	}
}

func (d *decoder) readTxSize(allowSelect bool) {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if t.Lossless {
		t.TxSize = TX_4X4
		return
	}
	maxRectTxSize := Max_Tx_Size_Rect[t.MiSize]
	maxTxDepth := Max_Tx_Depth[t.MiSize]
	t.TxSize = maxRectTxSize
	if t.MiSize > BLOCK_4X4 && allowSelect && f.TxMode == TX_MODE_SELECT {
		// CDF selection for tx_depth.
		maxTxWidth := Tx_Width[maxRectTxSize]
		maxTxHeight := Tx_Height[maxRectTxSize]
		aboveW, leftH := 0, 0
		if t.AvailU {
			o := (t.MiRow-1)*f.MiCols + t.MiCol
			if fs.IsInters[o] != 0 {
				aboveW = Block_Width[fs.MiSizes[o]]
			} else {
				aboveW = d.getAboveTxWidth(t.MiRow, t.MiCol)
			}
		}
		if t.AvailL {
			o := t.MiRow*f.MiCols + t.MiCol - 1
			if fs.IsInters[o] != 0 {
				leftH = Block_Height[fs.MiSizes[o]]
			} else {
				leftH = d.getLeftTxHeight(t.MiRow, t.MiCol)
			}
		}
		ctx := b2i(aboveW >= maxTxWidth) + b2i(leftH >= maxTxHeight)
		var depth int
		switch maxTxDepth {
		case 4:
			depth = t.sd.symbol(t.cdf.Tx64x64[ctx][:])
		case 3:
			depth = t.sd.symbol(t.cdf.Tx32x32[ctx][:])
		case 2:
			depth = t.sd.symbol(t.cdf.Tx16x16[ctx][:])
		default:
			depth = t.sd.symbol(t.cdf.Tx8x8[ctx][:])
		}
		for i := 0; i < depth; i++ {
			t.TxSize = Split_Tx_Size[t.TxSize]
		}
	}
}

func (d *decoder) getAboveTxWidth(row, col int) int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if row == t.MiRow {
		if !t.AvailU {
			return 64
		}
		o := (row-1)*f.MiCols + col
		if fs.Skips[o] != 0 && fs.IsInters[o] != 0 {
			return Block_Width[fs.MiSizes[o]]
		}
	}
	return Tx_Width[fs.InterTxSizes[(row-1)*f.MiCols+col]]
}

func (d *decoder) getLeftTxHeight(row, col int) int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if col == t.MiCol {
		if !t.AvailL {
			return 64
		}
		o := row*f.MiCols + col - 1
		if fs.Skips[o] != 0 && fs.IsInters[o] != 0 {
			return Block_Height[fs.MiSizes[o]]
		}
	}
	return Tx_Height[fs.InterTxSizes[row*f.MiCols+col-1]]
}

func findTxSize(w, h int) int {
	txSz := 0
	for ; txSz < TX_SIZES_ALL; txSz++ {
		if Tx_Width[txSz] == w && Tx_Height[txSz] == h {
			break
		}
	}
	return txSz
}

// readVarTxSize implements read_var_tx_size() (5.11.17).
func (d *decoder) readVarTxSize(row, col, txSz, depth int) {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if row >= f.MiRows || col >= f.MiCols {
		return
	}
	split := false
	if !(txSz == TX_4X4 || depth == MAX_VARTX_DEPTH) {
		above := b2i(d.getAboveTxWidth(row, col) < Tx_Width[txSz])
		left := b2i(d.getLeftTxHeight(row, col) < Tx_Height[txSz])
		size := min(64, max(Block_Width[t.MiSize], Block_Height[t.MiSize]))
		maxTxSz := findTxSize(size, size)
		txSzSqrUp := Tx_Size_Sqr_Up[txSz]
		ctx := b2i(txSzSqrUp != maxTxSz)*3 + (TX_SIZES-1-maxTxSz)*6 + above + left
		split = t.sd.symbol(t.cdf.TxfmSplit[ctx][:]) != 0
	}
	w4 := Tx_Width[txSz] / MI_SIZE
	h4 := Tx_Height[txSz] / MI_SIZE
	if split {
		subTxSz := Split_Tx_Size[txSz]
		stepW := Tx_Width[subTxSz] / MI_SIZE
		stepH := Tx_Height[subTxSz] / MI_SIZE
		for i := 0; i < h4; i += stepH {
			for j := 0; j < w4; j += stepW {
				d.readVarTxSize(row+i, col+j, subTxSz, depth+1)
			}
		}
		return
	}
	for i := 0; i < h4 && row+i < f.MiRows; i++ {
		o := (row+i)*f.MiCols + col
		for j := 0; j < w4 && col+j < f.MiCols; j++ {
			fs.InterTxSizes[o+j] = uint8(txSz)
		}
	}
	t.TxSize = txSz
}

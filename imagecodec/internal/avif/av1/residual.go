package av1

import (
	"browser/imagecodec/internal/avif/av1/ipred"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// getPlaneResidualSize implements get_plane_residual_size() (5.11.38).
func (d *decoder) getPlaneResidualSize(subsize, plane int) int {
	if plane == 0 {
		return subsize
	}
	return Subsampled_Size[subsize][d.seq.subsampling_x][d.seq.subsampling_y]
}

// getTxSize implements get_tx_size() (5.11.37).
func (d *decoder) getTxSize(plane, txSz int) int {
	if plane == 0 {
		return txSz
	}
	uvTx := Max_Tx_Size_Rect[d.getPlaneResidualSize(d.tile.MiSize, plane)]
	if Tx_Width[uvTx] == 64 || Tx_Height[uvTx] == 64 {
		if Tx_Width[uvTx] == 16 {
			return TX_16X32
		}
		if Tx_Height[uvTx] == 16 {
			return TX_32X16
		}
		return TX_32X32
	}
	return uvTx
}

// computePrediction implements compute_prediction() (5.11.33). Intra
// blocks are predicted per transform block in transformBlock; intra block
// copy and inter blocks predict here.
func (d *decoder) computePrediction() {
	t := &d.tile
	if !t.is_inter {
		return
	}
	if t.use_intrabc {
		d.predictIntrabc()
		return
	}
	d.predictInterBlock()
}

// residual implements residual() (5.11.34).
func (d *decoder) residual() {
	s := d.seq
	t := &d.tile
	widthChunks := max(1, Block_Width[t.MiSize]>>6)
	heightChunks := max(1, Block_Height[t.MiSize]>>6)
	miSizeChunk := t.MiSize
	if widthChunks > 1 || heightChunks > 1 {
		miSizeChunk = BLOCK_64X64
	}
	np := 1
	if t.HasChroma {
		np = 3
	}
	for chunkY := 0; chunkY < heightChunks; chunkY++ {
		for chunkX := 0; chunkX < widthChunks; chunkX++ {
			miRowChunk := t.MiRow + (chunkY << 4)
			miColChunk := t.MiCol + (chunkX << 4)
			for p := 0; p < np; p++ {
				txSz := TX_4X4
				if !t.Lossless {
					txSz = d.getTxSize(p, t.TxSize)
				}
				stepX := Tx_Width[txSz] >> 2
				stepY := Tx_Height[txSz] >> 2
				planeSz := d.getPlaneResidualSize(miSizeChunk, p)
				num4x4W := Num_4x4_Blocks_Wide[planeSz]
				num4x4H := Num_4x4_Blocks_High[planeSz]
				subX, subY := 0, 0
				if p > 0 {
					subX, subY = s.subsampling_x, s.subsampling_y
				}
				if t.is_inter && !t.Lossless && p == 0 {
					baseX := (miColChunk >> uint(subX)) * MI_SIZE
					baseY := (miRowChunk >> uint(subY)) * MI_SIZE
					d.transformTree(baseX, baseY, num4x4W*4, num4x4H*4)
				} else {
					baseXBlock := (t.MiCol >> uint(subX)) * MI_SIZE
					baseYBlock := (t.MiRow >> uint(subY)) * MI_SIZE
					for y := 0; y < num4x4H; y += stepY {
						for x := 0; x < num4x4W; x += stepX {
							d.transformBlock(p, baseXBlock, baseYBlock, txSz,
								x+((chunkX<<4)>>uint(subX)), y+((chunkY<<4)>>uint(subY)))
						}
					}
				}
			}
		}
	}
}

// transformTree implements transform_tree() (5.11.36).
func (d *decoder) transformTree(startX, startY, w, h int) {
	f := &d.fh
	fs := d.frame
	maxX := f.MiCols * MI_SIZE
	maxY := f.MiRows * MI_SIZE
	if startX >= maxX || startY >= maxY {
		return
	}
	row := startY >> MI_SIZE_LOG2
	col := startX >> MI_SIZE_LOG2
	lumaTxSz := int(fs.InterTxSizes[row*f.MiCols+col])
	lumaW := Tx_Width[lumaTxSz]
	lumaH := Tx_Height[lumaTxSz]
	switch {
	case w <= lumaW && h <= lumaH:
		txSz := findTxSize(w, h)
		if txSz >= TX_SIZES_ALL {
			d.fail(errFormat("invalid transform tree"))
		}
		d.transformBlock(0, startX, startY, txSz, 0, 0)
	case w > h:
		d.transformTree(startX, startY, w/2, h)
		d.transformTree(startX+w/2, startY, w/2, h)
	case w < h:
		d.transformTree(startX, startY, w, h/2)
		d.transformTree(startX, startY+h/2, w, h/2)
	default:
		d.transformTree(startX, startY, w/2, h/2)
		d.transformTree(startX+w/2, startY, w/2, h/2)
		d.transformTree(startX, startY+h/2, w/2, h/2)
		d.transformTree(startX+w/2, startY+h/2, w/2, h/2)
	}
}

// transformBlock implements transform_block() (5.11.35).
func (d *decoder) transformBlock(plane, baseX, baseY, txSz, x, y int) {
	f := &d.fh
	s := d.seq
	t := &d.tile
	fs := d.frame
	startX := baseX + 4*x
	startY := baseY + 4*y
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	row := (startY << uint(subY)) >> MI_SIZE_LOG2
	col := (startX << uint(subX)) >> MI_SIZE_LOG2
	sbMask := 15
	if s.use_128x128_superblock {
		sbMask = 31
	}
	subBlockMiRow := row & sbMask
	subBlockMiCol := col & sbMask
	stepX := Tx_Width[txSz] >> MI_SIZE_LOG2
	stepY := Tx_Height[txSz] >> MI_SIZE_LOG2
	maxX := (f.MiCols * MI_SIZE) >> uint(subX)
	maxY := (f.MiRows * MI_SIZE) >> uint(subY)
	if startX >= maxX || startY >= maxY {
		return
	}
	pl := &fs.planes[plane]
	bd := &t.BlockDecoded[plane]
	if !t.is_inter && d.mode != modeParse {
		if (plane == 0 && t.PaletteSizeY != 0) || (plane != 0 && t.PaletteSizeUV != 0) {
			d.predictPalette(plane, startX, startY, x, y, txSz)
		} else {
			isCfl := plane > 0 && t.UVMode == UV_CFL_PRED
			mode := t.YMode
			if plane > 0 {
				mode = t.UVMode
				if isCfl {
					mode = DC_PRED
				}
			}
			p := &t.iprm
			p.Plane = plane
			p.X, p.Y = startX, startY
			if plane == 0 {
				p.HaveLeft = t.AvailL || x > 0
				p.HaveAbove = t.AvailU || y > 0
				p.AngleDelta = t.AngleDeltaY
			} else {
				p.HaveLeft = t.AvailLChroma || x > 0
				p.HaveAbove = t.AvailUChroma || y > 0
				p.AngleDelta = t.AngleDeltaUV
			}
			p.HaveAboveRight = bd[(subBlockMiRow>>uint(subY))-1+1][(subBlockMiCol>>uint(subX))+stepX+1]
			p.HaveBelowLeft = bd[(subBlockMiRow>>uint(subY))+stepY+1][(subBlockMiCol>>uint(subX))-1+1]
			p.Mode = mode
			p.Log2W = Tx_Width_Log2[txSz]
			p.Log2H = Tx_Height_Log2[txSz]
			p.MaxX = maxX - 1
			p.MaxY = maxY - 1
			p.BitDepth = s.BitDepth
			p.UseFilterIntra = t.use_filter_intra
			p.FilterIntraMode = t.filter_intra_mode
			p.EnableIntraEdgeFilter = s.enable_intra_edge_filter
			p.FilterType = 0
			if s.enable_intra_edge_filter && isDirectionalMode(mode) {
				p.FilterType = d.getFilterType(plane)
			}
			t.predictor.Predict(pl.pix, pl.stride, p)
			if isCfl {
				alpha := t.CflAlphaU
				if plane == 2 {
					alpha = t.CflAlphaV
				}
				lp := &fs.planes[0]
				ipred.PredictCfL(pl.pix, pl.stride, lp.pix, lp.stride, startX, startY, txSz,
					subX, subY, t.MaxLumaW, t.MaxLumaH, alpha, s.BitDepth)
			}
		}
		if plane == 0 {
			t.MaxLumaW = startX + stepX*4
			t.MaxLumaH = startY + stepY*4
		}
	}
	if !t.skip {
		switch d.mode {
		case modeBoth:
			if eob := d.coeffs(plane, startX, startY, txSz); eob > 0 {
				d.reconstruct(plane, startX, startY, txSz, eob)
			}
		case modeParse:
			d.pushCoefs(d.coeffs(plane, startX, startY, txSz), txSz)
		default:
			if eob := d.popCoefs(); eob > 0 {
				d.reconstruct(plane, startX, startY, txSz, eob)
			}
		}
	}
	if d.mode == modeRecon {
		for i := 0; i < stepY; i++ {
			for j := 0; j < stepX; j++ {
				bd[(subBlockMiRow>>uint(subY))+i+1][(subBlockMiCol>>uint(subX))+j+1] = true
			}
		}
		return
	}
	lf := fs.LoopfilterTxSizes[min(plane, 1)]
	lfStride, lfRows := f.MiCols, f.MiRows
	if plane > 0 {
		lfStride, lfRows = fs.lfStride1, f.MiRows>>uint(subY)
	}
	for i := 0; i < stepY; i++ {
		rr := (row >> uint(subY)) + i
		for j := 0; j < stepX; j++ {
			cc := (col >> uint(subX)) + j
			if rr < lfRows && cc < lfStride {
				lf[rr*lfStride+cc] = uint8(txSz)
			}
			bd[(subBlockMiRow>>uint(subY))+i+1][(subBlockMiCol>>uint(subX))+j+1] = true
		}
	}
}

// getFilterType implements get_filter_type() (7.11.2.8).
func (d *decoder) getFilterType(plane int) int {
	f := &d.fh
	s := d.seq
	t := &d.tile
	fs := d.frame
	isSmooth := func(row, col int) bool {
		var mode int
		o := row*f.MiCols + col
		if plane == 0 {
			mode = int(fs.YModes[o])
		} else {
			// RefFrames[row][col][0] is INTRA_FRAME for every block of an
			// intra frame (intra block copy included).
			mode = int(fs.UVModes[o])
		}
		return mode == SMOOTH_PRED || mode == SMOOTH_V_PRED || mode == SMOOTH_H_PRED
	}
	aboveSmooth, leftSmooth := false, false
	availU, availL := t.AvailU, t.AvailL
	if plane > 0 {
		availU, availL = t.AvailUChroma, t.AvailLChroma
	}
	if availU {
		r := t.MiRow - 1
		c := t.MiCol
		if plane > 0 {
			if s.subsampling_x != 0 && (t.MiCol&1) == 0 {
				c++
			}
			if s.subsampling_y != 0 && (t.MiRow&1) != 0 {
				r--
			}
		}
		aboveSmooth = isSmooth(r, c)
	}
	if availL {
		r := t.MiRow
		c := t.MiCol - 1
		if plane > 0 {
			if s.subsampling_x != 0 && (t.MiCol&1) != 0 {
				c--
			}
			if s.subsampling_y != 0 && (t.MiRow&1) == 0 {
				r++
			}
		}
		leftSmooth = isSmooth(r, c)
	}
	return b2i(aboveSmooth || leftSmooth)
}

// predictPalette implements the palette prediction process (7.11.4).
func (d *decoder) predictPalette(plane, startX, startY, x, y, txSz int) {
	t := &d.tile
	pl := &d.frame.planes[plane]
	w := Tx_Width[txSz]
	h := Tx_Height[txSz]
	var palette *[PALETTE_COLORS]uint16
	var m []uint8
	switch plane {
	case 0:
		palette, m = &t.palette_colors_y, t.ColorMapY[:]
	case 1:
		palette, m = &t.palette_colors_u, t.ColorMapUV[:]
	default:
		palette, m = &t.palette_colors_v, t.ColorMapUV[:]
	}
	for i := 0; i < h; i++ {
		row := pl.pix[(startY+i)*pl.stride+startX:]
		mrow := m[(y*4+i)*64+x*4:]
		for j := 0; j < w; j++ {
			row[j] = palette[mrow[j]&7]
		}
	}
}

// reconstruct calls the reconstruct process (7.12.3).
func (d *decoder) reconstruct(plane, x, y, txSz, eob int) {
	f := &d.fh
	s := d.seq
	t := &d.tile
	pl := &d.frame.planes[plane]
	qindex := d.getQIndex(false, t.segment_id, t.CurrentQIndex)
	bdIdx := (s.BitDepth - 8) >> 1
	var dcDelta, acDelta int
	switch plane {
	case 0:
		dcDelta = f.DeltaQYDc
	case 1:
		dcDelta, acDelta = f.DeltaQUDc, f.DeltaQUAc
	default:
		dcDelta, acDelta = f.DeltaQVDc, f.DeltaQVAc
	}
	dcQ := Dc_Qlookup[bdIdx][clip3(0, 255, qindex+dcDelta)]
	acQ := Ac_Qlookup[bdIdx][clip3(0, 255, qindex+acDelta)]
	var qm []uint8
	if f.using_qmatrix && t.planeTxType < IDTX {
		lvl := f.SegQMLevel[plane][t.segment_id]
		if lvl < 15 {
			qm = Quantizer_Matrix[lvl][b2i(plane > 0)][Qm_Offset[txSz]:]
		}
	}
	t.itx.ReconstructNZ(pl.pix[y*pl.stride+x:], pl.stride, t.Quant[:], txSz, t.planeTxType,
		dcQ, acQ, qm, t.Lossless, s.BitDepth, eob, t.nzRows, t.nzCols)
}

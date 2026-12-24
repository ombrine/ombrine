package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// getTxSet implements get_tx_set() (5.11.48).
func (d *decoder) getTxSet(txSz int) int {
	t := &d.tile
	txSzSqr := Tx_Size_Sqr[txSz]
	txSzSqrUp := Tx_Size_Sqr_Up[txSz]
	if txSzSqrUp > TX_32X32 {
		return TX_SET_DCTONLY
	}
	if t.is_inter {
		if d.fh.reduced_tx_set || txSzSqrUp == TX_32X32 {
			return TX_SET_INTER_3
		} else if txSzSqr == TX_16X16 {
			return TX_SET_INTER_2
		}
		return TX_SET_INTER_1
	}
	if txSzSqrUp == TX_32X32 {
		return TX_SET_DCTONLY
	} else if d.fh.reduced_tx_set {
		return TX_SET_INTRA_2
	} else if txSzSqr == TX_16X16 {
		return TX_SET_INTRA_2
	}
	return TX_SET_INTRA_1
}

// transformType implements transform_type() (5.11.47).
func (d *decoder) transformType(x4, y4, txSz int) {
	f := &d.fh
	t := &d.tile
	set := d.getTxSet(txSz)
	qidx := f.base_q_idx
	if f.segmentation_enabled {
		qidx = d.getQIndex(true, t.segment_id, t.CurrentQIndex)
	}
	txType := DCT_DCT
	if set > 0 && qidx > 0 {
		if t.is_inter {
			switch set {
			case TX_SET_INTER_1:
				txType = Tx_Type_Inter_Inv_Set1[t.sd.symbol(t.cdf.InterTxTypeSet1[Tx_Size_Sqr[txSz]][:])]
			case TX_SET_INTER_2:
				txType = Tx_Type_Inter_Inv_Set2[t.sd.symbol(t.cdf.InterTxTypeSet2[:])]
			default:
				txType = Tx_Type_Inter_Inv_Set3[t.sd.symbol(t.cdf.InterTxTypeSet3[Tx_Size_Sqr[txSz]][:])]
			}
		} else {
			intraDir := t.YMode
			if t.use_filter_intra {
				intraDir = Filter_Intra_Mode_To_Intra_Dir[t.filter_intra_mode]
			}
			if set == TX_SET_INTRA_1 {
				txType = Tx_Type_Intra_Inv_Set1[t.sd.symbol(t.cdf.IntraTxTypeSet1[Tx_Size_Sqr[txSz]][intraDir][:])]
			} else {
				txType = Tx_Type_Intra_Inv_Set2[t.sd.symbol(t.cdf.IntraTxTypeSet2[Tx_Size_Sqr[txSz]][intraDir][:])]
			}
		}
	}
	d.setTxTypes(x4, y4, txSz, txType)
}

func (d *decoder) setTxTypes(x4, y4, txSz, txType int) {
	f := &d.fh
	fs := d.frame
	w4 := Tx_Width[txSz] >> 2
	h4 := Tx_Height[txSz] >> 2
	for j := 0; j < h4 && y4+j < f.MiRows; j++ {
		o := (y4+j)*f.MiCols + x4
		for i := 0; i < w4 && x4+i < f.MiCols; i++ {
			fs.TxTypes[o+i] = uint8(txType)
		}
	}
}

// computeTxType implements compute_tx_type() (5.11.40).
func (d *decoder) computeTxType(plane, txSz, blockX, blockY int) int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	txSzSqrUp := Tx_Size_Sqr_Up[txSz]
	if t.Lossless || txSzSqrUp > TX_32X32 {
		return DCT_DCT
	}
	txSet := d.getTxSet(txSz)
	if plane == 0 {
		if blockY < f.MiRows && blockX < f.MiCols {
			return int(fs.TxTypes[blockY*f.MiCols+blockX])
		}
		return DCT_DCT
	}
	var txType int
	if t.is_inter {
		x4 := max(t.MiCol, blockX<<uint(d.seq.subsampling_x))
		y4 := max(t.MiRow, blockY<<uint(d.seq.subsampling_y))
		txType = DCT_DCT
		if y4 < f.MiRows && x4 < f.MiCols {
			txType = int(fs.TxTypes[y4*f.MiCols+x4])
		}
		if Tx_Type_In_Set_Inter[txSet][txType] == 0 {
			return DCT_DCT
		}
		return txType
	}
	txType = Mode_To_Txfm[t.UVMode]
	if Tx_Type_In_Set_Intra[txSet][txType] == 0 {
		return DCT_DCT
	}
	return txType
}

func getTxClass(txType int) int {
	switch txType {
	case V_DCT, V_ADST, V_FLIPADST:
		return TX_CLASS_VERT
	case H_DCT, H_ADST, H_FLIPADST:
		return TX_CLASS_HORIZ
	}
	return TX_CLASS_2D
}

// getScan implements get_scan() (5.11.41).
func getScan(txSz, planeTxType int) []uint16 {
	switch {
	case txSz == TX_16X64:
		return Default_Scan_16x32[:]
	case txSz == TX_64X16:
		return Default_Scan_32x16[:]
	case Tx_Size_Sqr_Up[txSz] == TX_64X64:
		return Default_Scan_32x32[:]
	}
	if planeTxType == IDTX {
		return defaultScan(txSz)
	}
	switch planeTxType {
	case V_DCT, V_ADST, V_FLIPADST:
		return mrowScan(txSz)
	case H_DCT, H_ADST, H_FLIPADST:
		return mcolScan(txSz)
	}
	return defaultScan(txSz)
}

func mrowScan(txSz int) []uint16 {
	switch txSz {
	case TX_4X4:
		return Mrow_Scan_4x4[:]
	case TX_4X8:
		return Mrow_Scan_4x8[:]
	case TX_8X4:
		return Mrow_Scan_8x4[:]
	case TX_8X8:
		return Mrow_Scan_8x8[:]
	case TX_8X16:
		return Mrow_Scan_8x16[:]
	case TX_16X8:
		return Mrow_Scan_16x8[:]
	case TX_16X16:
		return Mrow_Scan_16x16[:]
	case TX_4X16:
		return Mrow_Scan_4x16[:]
	}
	return Mrow_Scan_16x4[:]
}

func mcolScan(txSz int) []uint16 {
	switch txSz {
	case TX_4X4:
		return Mcol_Scan_4x4[:]
	case TX_4X8:
		return Mcol_Scan_4x8[:]
	case TX_8X4:
		return Mcol_Scan_8x4[:]
	case TX_8X8:
		return Mcol_Scan_8x8[:]
	case TX_8X16:
		return Mcol_Scan_8x16[:]
	case TX_16X8:
		return Mcol_Scan_16x8[:]
	case TX_16X16:
		return Mcol_Scan_16x16[:]
	case TX_4X16:
		return Mcol_Scan_4x16[:]
	}
	return Mcol_Scan_16x4[:]
}

func defaultScan(txSz int) []uint16 {
	switch txSz {
	case TX_4X4:
		return Default_Scan_4x4[:]
	case TX_4X8:
		return Default_Scan_4x8[:]
	case TX_8X4:
		return Default_Scan_8x4[:]
	case TX_8X8:
		return Default_Scan_8x8[:]
	case TX_8X16:
		return Default_Scan_8x16[:]
	case TX_16X8:
		return Default_Scan_16x8[:]
	case TX_16X16:
		return Default_Scan_16x16[:]
	case TX_16X32:
		return Default_Scan_16x32[:]
	case TX_32X16:
		return Default_Scan_32x16[:]
	case TX_4X16:
		return Default_Scan_4x16[:]
	case TX_16X4:
		return Default_Scan_16x4[:]
	case TX_8X32:
		return Default_Scan_8x32[:]
	case TX_32X8:
		return Default_Scan_32x8[:]
	}
	return Default_Scan_32x32[:]
}

// coeffs implements coeffs() (5.11.39) and returns eob. Non-zero
// coefficients are left in t.Quant for the reconstruct process, which
// clears them again.
func (d *decoder) coeffs(plane, startX, startY, txSz int) int {
	f := &d.fh
	s := d.seq
	t := &d.tile
	x4 := startX >> 2
	y4 := startY >> 2
	w4 := Tx_Width[txSz] >> 2
	h4 := Tx_Height[txSz] >> 2
	txSzCtx := (Tx_Size_Sqr[txSz] + Tx_Size_Sqr_Up[txSz] + 1) >> 1
	ptype := b2i(plane > 0)
	maxX4, maxY4 := f.MiCols, f.MiRows
	if plane > 0 {
		maxX4 >>= uint(s.subsampling_x)
		maxY4 >>= uint(s.subsampling_y)
	}
	aboveL := t.AboveLevelContext[plane]
	aboveD := t.AboveDcContext[plane]
	leftL := t.LeftLevelContext[plane]
	leftD := t.LeftDcContext[plane]

	// all_zero context.
	var ctx int
	w := Tx_Width[txSz]
	h := Tx_Height[txSz]
	bsize := d.getPlaneResidualSize(t.MiSize, plane)
	bw := Block_Width[bsize]
	bh := Block_Height[bsize]
	if plane == 0 {
		top, left := 0, 0
		for k := 0; k < w4; k++ {
			if x4+k < maxX4 {
				top = max(top, int(aboveL[x4+k]))
			}
		}
		for k := 0; k < h4; k++ {
			if y4+k < maxY4 {
				left = max(left, int(leftL[y4+k]))
			}
		}
		top = min(top, 255)
		left = min(left, 255)
		switch {
		case bw == w && bh == h:
			ctx = 0
		case top == 0 && left == 0:
			ctx = 1
		case top == 0 || left == 0:
			ctx = 2 + b2i(max(top, left) > 3)
		case max(top, left) <= 3:
			ctx = 4
		case min(top, left) <= 3:
			ctx = 5
		default:
			ctx = 6
		}
	} else {
		above, left := 0, 0
		for i := 0; i < w4; i++ {
			if x4+i < maxX4 {
				above |= int(aboveL[x4+i]) | int(aboveD[x4+i])
			}
		}
		for i := 0; i < h4; i++ {
			if y4+i < maxY4 {
				left |= int(leftL[y4+i]) | int(leftD[y4+i])
			}
		}
		ctx = b2i(above != 0) + b2i(left != 0) + 7
		if bw*bh > w*h {
			ctx += 3
		}
	}
	eob := 0
	culLevel := 0
	dcCategory := 0
	allZero := t.sd.symbol(t.cdf.TxbSkip[txSzCtx][ctx][:]) != 0
	if allZero {
		if plane == 0 {
			d.setTxTypes(x4, y4, txSz, DCT_DCT)
		}
	} else {
		if plane == 0 {
			d.transformType(x4, y4, txSz)
		}
		t.planeTxType = d.computeTxType(plane, txSz, x4, y4)
		planeTxType := t.planeTxType
		scan := getScan(txSz, planeTxType)
		txClass := getTxClass(planeTxType)
		eobCtx := b2i(txClass != TX_CLASS_2D)
		eobMultisize := min(Tx_Width_Log2[txSz], 5) + min(Tx_Height_Log2[txSz], 5) - 4
		var eobPt int
		switch eobMultisize {
		case 0:
			eobPt = t.sd.symbol(t.cdf.EobPt16[ptype][eobCtx][:]) + 1
		case 1:
			eobPt = t.sd.symbol(t.cdf.EobPt32[ptype][eobCtx][:]) + 1
		case 2:
			eobPt = t.sd.symbol(t.cdf.EobPt64[ptype][eobCtx][:]) + 1
		case 3:
			eobPt = t.sd.symbol(t.cdf.EobPt128[ptype][eobCtx][:]) + 1
		case 4:
			eobPt = t.sd.symbol(t.cdf.EobPt256[ptype][eobCtx][:]) + 1
		case 5:
			eobPt = t.sd.symbol(t.cdf.EobPt512[ptype][:]) + 1
		default:
			eobPt = t.sd.symbol(t.cdf.EobPt1024[ptype][:]) + 1
		}
		eob = eobPt
		if eobPt >= 2 {
			eob = (1 << uint(eobPt-2)) + 1
		}
		eobShift := max(-1, eobPt-3)
		if eobShift >= 0 {
			if t.sd.symbol(t.cdf.EobExtra[txSzCtx][ptype][eobPt-3][:]) != 0 {
				eob += 1 << uint(eobShift)
			}
			for i := 1; i < max(0, eobPt-2); i++ {
				eobShift = max(0, eobPt-2) - 1 - i
				if t.sd.bool() != 0 {
					eob += 1 << uint(eobShift)
				}
			}
		}
		if eob > len(scan) {
			d.fail(errFormat("eob out of range"))
		}

		adjTxSz := Adjusted_Tx_Size[txSz]
		bwl := uint(Tx_Width_Log2[adjTxSz])
		width := 1 << bwl
		height := Tx_Height[adjTxSz]
		q := t.Quant[:]
		baseCdf := &t.cdf.CoeffBase[txSzCtx][ptype]
		brCdf := &t.cdf.CoeffBr[min(txSzCtx, TX_32X32)][ptype]
		// The contexts read the levels from t.levels (see tileState), where
		// neighbours outside the block are zero margin samples: the spec's
		// refRow < height && refCol < width tests (all offsets are
		// non-negative) become plain loads. Levels are at most
		// NUM_BASE_LEVELS+COEFF_BASE_RANGE+1 = 15 in this loop, so the br
		// context's Min(.., 15) is the level itself.
		lv := &t.levels
		lw := width + 4
		var sigOff [SIG_REF_DIFF_OFFSET_NUM]int
		for i, o := range &Sig_Ref_Diff_Offset[txClass] {
			sigOff[i] = o[0]*lw + o[1]
		}
		var magOff [3]int
		for i, o := range &Mag_Ref_Offset_With_Tx_Class[txClass] {
			magOff[i] = o[0]*lw + o[1]
		}
		maxRow, maxCol := 0, 0
		for c := eob - 1; c >= 0; c-- {
			pos := int(scan[c])
			row := pos >> bwl
			col := pos - (row << bwl)
			li := row*lw + col
			var level int
			if c == eob-1 {
				// coeff_base_eob context.
				var ectx int
				switch {
				case c == 0:
					ectx = 0
				case c <= (height<<bwl)/8:
					ectx = 1
				case c <= (height<<bwl)/4:
					ectx = 2
				default:
					ectx = 3
				}
				level = t.sd.symbol(t.cdf.CoeffBaseEob[txSzCtx][ptype][ectx][:]) + 1
			} else {
				// get_coeff_base_ctx
				mag := min(int(lv[(li+sigOff[0])&levelsMask]), 3) +
					min(int(lv[(li+sigOff[1])&levelsMask]), 3) +
					min(int(lv[(li+sigOff[2])&levelsMask]), 3) +
					min(int(lv[(li+sigOff[3])&levelsMask]), 3) +
					min(int(lv[(li+sigOff[4])&levelsMask]), 3)
				bctx := min((mag+1)>>1, 4)
				if txClass == TX_CLASS_2D {
					if row == 0 && col == 0 {
						bctx = 0
					} else {
						bctx += Coeff_Base_Ctx_Offset[txSz][min(row, 4)][min(col, 4)]
					}
				} else {
					idx := col
					if txClass == TX_CLASS_VERT {
						idx = row
					}
					bctx += Coeff_Base_Pos_Ctx_Offset[min(idx, 2)]
				}
				level = t.sd.symbol4(&baseCdf[bctx])
			}
			if level > NUM_BASE_LEVELS {
				// coeff_br context.
				mag := int(lv[(li+magOff[0])&levelsMask]) + int(lv[(li+magOff[1])&levelsMask]) +
					int(lv[(li+magOff[2])&levelsMask])
				mag = min((mag+1)>>1, 6)
				var brCtx int
				switch {
				case pos == 0:
					brCtx = mag
				case txClass == TX_CLASS_2D:
					if row < 2 && col < 2 {
						brCtx = mag + 7
					} else {
						brCtx = mag + 14
					}
				case txClass == TX_CLASS_HORIZ:
					if col == 0 {
						brCtx = mag + 7
					} else {
						brCtx = mag + 14
					}
				default:
					if row == 0 {
						brCtx = mag + 7
					} else {
						brCtx = mag + 14
					}
				}
				for idx := 0; idx < COEFF_BASE_RANGE/(BR_CDF_SIZE-1); idx++ {
					coeffBr := t.sd.symbol4(&brCdf[brCtx])
					level += coeffBr
					if coeffBr < BR_CDF_SIZE-1 {
						break
					}
				}
			}
			q[pos] = int32(level)
			lv[li&levelsMask] = uint8(level)
			if level != 0 {
				maxRow, maxCol = max(maxRow, row), max(maxCol, col)
			}
		}
		clear(lv[:height*lw])
		t.nzRows, t.nzCols = maxRow+1, maxCol+1

		for c := 0; c < eob; c++ {
			pos := int(scan[c])
			if q[pos] == 0 {
				continue
			}
			sign := 0
			if c == 0 {
				// dc_sign context.
				dcSign := 0
				for k := 0; k < w4; k++ {
					if x4+k < maxX4 {
						switch aboveD[x4+k] {
						case 1:
							dcSign--
						case 2:
							dcSign++
						}
					}
				}
				for k := 0; k < h4; k++ {
					if y4+k < maxY4 {
						switch leftD[y4+k] {
						case 1:
							dcSign--
						case 2:
							dcSign++
						}
					}
				}
				dctx := 0
				if dcSign < 0 {
					dctx = 1
				} else if dcSign > 0 {
					dctx = 2
				}
				sign = t.sd.symbol(t.cdf.DcSign[ptype][dctx][:])
			} else {
				sign = t.sd.bool()
			}
			v := int(q[pos])
			if v > NUM_BASE_LEVELS+COEFF_BASE_RANGE {
				length := 0
				for {
					length++
					if t.sd.bool() != 0 {
						break
					}
					if length >= 32 {
						d.fail(errFormat("invalid golomb code"))
					}
				}
				x := 1
				for i := length - 2; i >= 0; i-- {
					x = (x << 1) | t.sd.bool()
				}
				v = x + COEFF_BASE_RANGE + NUM_BASE_LEVELS
			}
			if pos == 0 && v > 0 {
				dcCategory = 2
				if sign != 0 {
					dcCategory = 1
				}
			}
			v &= 0xFFFFF
			culLevel += v
			if sign != 0 {
				v = -v
			}
			q[pos] = int32(v)
		}
		culLevel = min(63, culLevel)
	}
	for i := 0; i < w4; i++ {
		aboveL[x4+i] = uint8(culLevel)
		aboveD[x4+i] = uint8(dcCategory)
	}
	for i := 0; i < h4; i++ {
		leftL[y4+i] = uint8(culLevel)
		leftD[y4+i] = uint8(dcCategory)
	}
	return eob
}

// levelsSize bounds tileState.levels: (32+4) x (32+4) entries, rounded up
// to a power of two so that masked indices need no bounds checks.
const (
	levelsSize = 2048
	levelsMask = levelsSize - 1
)

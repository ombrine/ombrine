package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// readLr implements read_lr() (5.11.57).
func (d *decoder) readLr(r, c, bSize int) {
	f := &d.fh
	s := d.seq
	fs := d.frame
	if f.allow_intrabc {
		return
	}
	w := Num_4x4_Blocks_Wide[bSize]
	h := Num_4x4_Blocks_High[bSize]
	for p := 0; p < s.NumPlanes; p++ {
		if f.FrameRestorationType[p] == RESTORE_NONE {
			continue
		}
		subX, subY := 0, 0
		if p > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		unitSize := f.LoopRestorationSize[p]
		unitRows := fs.lrUnitRows[p]
		unitCols := fs.lrUnitCols[p]
		unitRowStart := (r*(MI_SIZE>>uint(subY)) + unitSize - 1) / unitSize
		unitRowEnd := min(unitRows, ((r+h)*(MI_SIZE>>uint(subY))+unitSize-1)/unitSize)
		var numerator, denominator int
		if f.use_superres {
			numerator = (MI_SIZE >> uint(subX)) * f.SuperresDenom
			denominator = unitSize * SUPERRES_NUM
		} else {
			numerator = MI_SIZE >> uint(subX)
			denominator = unitSize
		}
		unitColStart := (c*numerator + denominator - 1) / denominator
		unitColEnd := min(unitCols, ((c+w)*numerator+denominator-1)/denominator)
		for unitRow := unitRowStart; unitRow < unitRowEnd; unitRow++ {
			for unitCol := unitColStart; unitCol < unitColEnd; unitCol++ {
				d.readLrUnit(p, unitRow*unitCols+unitCol)
			}
		}
	}
}

// readLrUnit implements read_lr_unit() (5.11.58) for unit index u.
func (d *decoder) readLrUnit(p, u int) {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	var restorationType int
	switch f.FrameRestorationType[p] {
	case RESTORE_WIENER:
		if t.sd.symbol(t.cdf.UseWiener[:]) != 0 {
			restorationType = RESTORE_WIENER
		}
	case RESTORE_SGRPROJ:
		if t.sd.symbol(t.cdf.UseSgrproj[:]) != 0 {
			restorationType = RESTORE_SGRPROJ
		}
	default:
		restorationType = t.sd.symbol(t.cdf.RestorationType[:])
	}
	unit := &fs.LrUnits[p][u]
	unit.Type = uint8(restorationType)
	switch restorationType {
	case RESTORE_WIENER:
		for pass := 0; pass < 2; pass++ {
			firstCoeff := 0
			if p > 0 {
				firstCoeff = 1
				unit.Wiener[pass][0] = 0
			}
			for j := firstCoeff; j < 3; j++ {
				mn := Wiener_Taps_Min[j]
				mx := Wiener_Taps_Max[j]
				k := Wiener_Taps_K[j]
				v := d.decodeSignedSubexpWithRefBool(mn, mx+1, k, t.RefLrWiener[p][pass][j])
				unit.Wiener[pass][j] = int8(v)
				t.RefLrWiener[p][pass][j] = v
			}
		}
	case RESTORE_SGRPROJ:
		set := t.sd.literal(SGRPROJ_PARAMS_BITS)
		unit.SgrSet = uint8(set)
		for i := 0; i < 2; i++ {
			radius := Sgr_Params[set][i*2]
			mn := Sgrproj_Xqd_Min[i]
			mx := Sgrproj_Xqd_Max[i]
			v := 0
			if radius != 0 {
				v = d.decodeSignedSubexpWithRefBool(mn, mx+1, SGRPROJ_PRJ_SUBEXP_K, t.RefSgrXqd[p][i])
			} else if i == 1 {
				v = clip3(mn, mx, (1<<SGRPROJ_PRJ_BITS)-t.RefSgrXqd[p][0])
			}
			unit.SgrXqd[i] = int8(v)
			t.RefSgrXqd[p][i] = v
		}
	}
}

func (d *decoder) decodeSignedSubexpWithRefBool(low, high, k, r int) int {
	x := d.decodeUnsignedSubexpWithRefBool(high-low, k, r-low)
	return x + low
}

func (d *decoder) decodeUnsignedSubexpWithRefBool(mx, k, r int) int {
	v := d.decodeSubexpBool(mx, k)
	if (r << 1) <= mx {
		return inverseRecenter(r, v)
	}
	return mx - 1 - inverseRecenter(mx-1-r, v)
}

func (d *decoder) decodeSubexpBool(numSyms, k int) int {
	t := &d.tile
	i := 0
	mk := 0
	for {
		b2 := k
		if i != 0 {
			b2 = k + i - 1
		}
		a := 1 << uint(b2)
		if numSyms <= mk+3*a {
			return d.readNS(numSyms-mk) + mk
		}
		if t.sd.literal(1) != 0 {
			i++
			mk += a
		} else {
			return t.sd.literal(b2) + mk
		}
	}
}

func inverseRecenter(r, v int) int {
	switch {
	case v > 2*r:
		return v
	case v&1 != 0:
		return r - ((v + 1) >> 1)
	}
	return r + (v >> 1)
}

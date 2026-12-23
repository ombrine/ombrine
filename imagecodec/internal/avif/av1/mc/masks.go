package mc

import (
	"sync"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Wedge directions (7.11.3.11).
const (
	wedgeHorizontal = 0
	wedgeVertical   = 1
	wedgeOblique27  = 2
	wedgeOblique63  = 3
	wedgeOblique117 = 4
	wedgeOblique153 = 5
)

// wedgeCodebook is the spec's Wedge_Codebook[3][16][3] (direction, xoff,
// yoff), indexed by block_shape.
var wedgeCodebook = [3][WEDGE_TYPES][3]uint8{
	{
		{wedgeOblique27, 4, 4}, {wedgeOblique63, 4, 4},
		{wedgeOblique117, 4, 4}, {wedgeOblique153, 4, 4},
		{wedgeHorizontal, 4, 2}, {wedgeHorizontal, 4, 4},
		{wedgeHorizontal, 4, 6}, {wedgeVertical, 4, 4},
		{wedgeOblique27, 4, 2}, {wedgeOblique27, 4, 6},
		{wedgeOblique153, 4, 2}, {wedgeOblique153, 4, 6},
		{wedgeOblique63, 2, 4}, {wedgeOblique63, 6, 4},
		{wedgeOblique117, 2, 4}, {wedgeOblique117, 6, 4},
	},
	{
		{wedgeOblique27, 4, 4}, {wedgeOblique63, 4, 4},
		{wedgeOblique117, 4, 4}, {wedgeOblique153, 4, 4},
		{wedgeVertical, 2, 4}, {wedgeVertical, 4, 4},
		{wedgeVertical, 6, 4}, {wedgeHorizontal, 4, 4},
		{wedgeOblique27, 4, 2}, {wedgeOblique27, 4, 6},
		{wedgeOblique153, 4, 2}, {wedgeOblique153, 4, 6},
		{wedgeOblique63, 2, 4}, {wedgeOblique63, 6, 4},
		{wedgeOblique117, 2, 4}, {wedgeOblique117, 6, 4},
	},
	{
		{wedgeOblique27, 4, 4}, {wedgeOblique63, 4, 4},
		{wedgeOblique117, 4, 4}, {wedgeOblique153, 4, 4},
		{wedgeHorizontal, 4, 2}, {wedgeHorizontal, 4, 6},
		{wedgeVertical, 2, 4}, {wedgeVertical, 6, 4},
		{wedgeOblique27, 4, 2}, {wedgeOblique27, 4, 6},
		{wedgeOblique153, 4, 2}, {wedgeOblique153, 4, 6},
		{wedgeOblique63, 2, 4}, {wedgeOblique63, 6, 4},
		{wedgeOblique117, 2, 4}, {wedgeOblique117, 6, 4},
	},
}

func blockShape(bsize int) int {
	w4, h4 := Num_4x4_Blocks_Wide[bsize], Num_4x4_Blocks_High[bsize]
	switch {
	case h4 > w4:
		return 0
	case h4 < w4:
		return 1
	}
	return 2
}

var (
	wedgeOnce  sync.Once
	wedgeMasks [BLOCK_SIZES][2][WEDGE_TYPES][]uint8
	wedgeSigns [BLOCK_SIZES][WEDGE_TYPES]uint8
)

// initWedges is initialise_wedge_mask_table.
func initWedges() {
	const sz = MASK_MASTER_SIZE
	var master [6][sz][sz]uint8
	for j := 0; j < sz; j++ {
		shift := sz / 4
		for i := 0; i < sz; i += 2 {
			master[wedgeOblique63][i][j] = uint8(Wedge_Master_Oblique_Even[min(max(j-shift, 0), sz-1)])
			shift--
			master[wedgeOblique63][i+1][j] = uint8(Wedge_Master_Oblique_Odd[min(max(j-shift, 0), sz-1)])
			master[wedgeVertical][i][j] = uint8(Wedge_Master_Vertical[j])
			master[wedgeVertical][i+1][j] = uint8(Wedge_Master_Vertical[j])
		}
	}
	for i := 0; i < sz; i++ {
		for j := 0; j < sz; j++ {
			msk := master[wedgeOblique63][i][j]
			master[wedgeOblique27][j][i] = msk
			master[wedgeOblique117][i][sz-1-j] = 64 - msk
			master[wedgeOblique153][sz-1-j][i] = 64 - msk
			master[wedgeHorizontal][j][i] = master[wedgeVertical][i][j]
		}
	}
	total := 0
	for bsize := BLOCK_8X8; bsize < BLOCK_SIZES; bsize++ {
		if Wedge_Bits[bsize] > 0 {
			total += 2 * WEDGE_TYPES * 16 * Num_4x4_Blocks_Wide[bsize] * Num_4x4_Blocks_High[bsize]
		}
	}
	store := make([]uint8, total)
	for bsize := BLOCK_8X8; bsize < BLOCK_SIZES; bsize++ {
		if Wedge_Bits[bsize] == 0 {
			continue
		}
		w, h := 4*Num_4x4_Blocks_Wide[bsize], 4*Num_4x4_Blocks_High[bsize]
		shape := blockShape(bsize)
		for wedge := 0; wedge < WEDGE_TYPES; wedge++ {
			cb := wedgeCodebook[shape][wedge]
			dir := int(cb[0])
			xoff := sz/2 - ((int(cb[1]) * w) >> 3)
			yoff := sz/2 - ((int(cb[2]) * h) >> 3)
			sum := 0
			for i := 0; i < w; i++ {
				sum += int(master[dir][yoff][xoff+i])
			}
			for i := 1; i < h; i++ {
				sum += int(master[dir][yoff+i][xoff])
			}
			avg := (sum + (w+h-1)/2) / (w + h - 1)
			flip := 0
			if avg < 32 {
				flip = 1
			}
			wedgeSigns[bsize][wedge] = uint8(flip)
			a, b := store[:w*h:w*h], store[w*h:2*w*h:2*w*h]
			store = store[2*w*h:]
			for i := 0; i < h; i++ {
				for j := 0; j < w; j++ {
					m := master[dir][yoff+i][xoff+j]
					a[i*w+j] = m
					b[i*w+j] = 64 - m
				}
			}
			wedgeMasks[bsize][flip][wedge] = a
			wedgeMasks[bsize][1-flip][wedge] = b
		}
	}
}

func wedgeMask(bsize, sign, wedgeIndex int) []uint8 {
	if bsize < 0 || bsize >= BLOCK_SIZES || sign < 0 || sign > 1 || wedgeIndex < 0 || wedgeIndex >= WEDGE_TYPES ||
		Wedge_Bits[bsize] == 0 {
		return nil
	}
	wedgeOnce.Do(initWedges)
	return wedgeMasks[bsize][sign][wedgeIndex]
}

func wedgeSign(bsize, wedgeIndex int) int {
	if bsize < 0 || bsize >= BLOCK_SIZES || wedgeIndex < 0 || wedgeIndex >= WEDGE_TYPES || Wedge_Bits[bsize] == 0 {
		return 0
	}
	wedgeOnce.Do(initWedges)
	return int(wedgeSigns[bsize][wedgeIndex])
}

var obmcMasks = [6][]uint8{
	{64},
	{45, 64},
	{39, 50, 59, 64},
	{36, 42, 48, 53, 57, 61, 64, 64},
	{34, 37, 40, 43, 46, 49, 52, 54, 56, 58, 60, 61, 64, 64, 64, 64},
	{33, 35, 36, 38, 40, 41, 43, 44, 45, 47, 48, 50, 51, 52, 53, 55,
		56, 57, 58, 59, 60, 60, 61, 62, 64, 64, 64, 64, 64, 64, 64, 64},
}

func obmcMask(n int) []uint8 {
	switch n {
	case 1:
		return obmcMasks[0]
	case 2:
		return obmcMasks[1]
	case 4:
		return obmcMasks[2]
	case 8:
		return obmcMasks[3]
	case 16:
		return obmcMasks[4]
	case 32:
		return obmcMasks[5]
	}
	return nil
}

func differenceWeightMask(mask []uint8, maskStride int, p0, p1 []int32, pStride, w, h, maskType, bd, postRound int) {
	if w > maxBlock || h > maxBlock || !spanOK(len(mask), maskStride, w, h) || !spanOK(len(p0), pStride, w, h) ||
		!spanOK(len(p1), pStride, w, h) || bd < 8 || bd > 16 || postRound < 0 || postRound > 20 {
		return
	}
	sh := uint(bd - 8 + postRound)
	off := rnd(sh)
	inv := maskType != 0
	for i := 0; i < h; i++ {
		a := p0[i*pStride : i*pStride+w]
		b := p1[i*pStride : i*pStride+w]
		m := mask[i*maskStride : i*maskStride+w]
		for j := range m {
			d := int(a[j]) - int(b[j])
			if d < 0 {
				d = -d
			}
			d = (d + off) >> sh
			v := min(38+d/16, 64)
			if inv {
				v = 64 - v
			}
			m[j] = uint8(v)
		}
	}
}

func intraModeVariantMask(mask []uint8, maskStride, w, h, mode int) {
	if w > maxBlock || h > maxBlock || !spanOK(len(mask), maskStride, w, h) {
		return
	}
	scale := MAX_SB_SIZE / max(h, w)
	for i := 0; i < h; i++ {
		m := mask[i*maskStride : i*maskStride+w]
		for j := range m {
			var v int
			switch mode {
			case II_V_PRED:
				v = Ii_Weights_1d[i*scale]
			case II_H_PRED:
				v = Ii_Weights_1d[j*scale]
			case II_SMOOTH_PRED:
				v = Ii_Weights_1d[min(i, j)*scale]
			default:
				v = 32
			}
			m[j] = uint8(v)
		}
	}
}

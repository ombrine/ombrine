package mc

// Literal transcriptions of the AV1 specification pseudo-code (section
// 7.11.3), used as the reference the optimised code is checked against.
// They favour resemblance to the text over speed; the warp estimation uses
// math/big for the spec's arbitrary-precision integers.

import (
	"math/big"

	. "browser/imagecodec/internal/avif/av1/spec"
)

func sRound2(x, n int) int {
	if n == 0 {
		return x
	}
	return (x + (1 << (n - 1))) >> n
}

func sRound2Signed(x, n int) int {
	if x >= 0 {
		return sRound2(x, n)
	}
	return -sRound2(-x, n)
}

func sClip3(lo, hi, x int) int {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func sAbs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func sFloorLog2(x int) int {
	s := 0
	for x != 0 {
		x >>= 1
		s++
	}
	return s - 1
}

func refSample(ref *Plane, r, c int) int { return int(ref.Pix[r*ref.Stride+c]) }

// refBlockInter is 7.11.3.4. filterH = InterpFilters[..][1],
// filterV = InterpFilters[..][0].
func refBlockInter(ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, interRound0, interRound1 int) [][]int {
	lastX, lastY := ref.LastX, ref.LastY
	intermediateHeight := (((h-1)*yStep + (1 << SCALE_SUBPEL_BITS) - 1) >> SCALE_SUBPEL_BITS) + 8
	intermediate := make([][]int, intermediateHeight)
	interpFilter := filterH
	if w <= 4 {
		if interpFilter == EIGHTTAP || interpFilter == EIGHTTAP_SHARP {
			interpFilter = 4
		} else if interpFilter == EIGHTTAP_SMOOTH {
			interpFilter = 5
		}
	}
	for r := 0; r < intermediateHeight; r++ {
		intermediate[r] = make([]int, w)
		for c := 0; c < w; c++ {
			s := 0
			p := x + xStep*c
			for t := 0; t < 8; t++ {
				s += Subpel_Filters[interpFilter][(p>>6)&SUBPEL_MASK][t] *
					refSample(ref, sClip3(0, lastY, (y>>10)+r-3), sClip3(0, lastX, (p>>10)+t-3))
			}
			intermediate[r][c] = sRound2(s, interRound0)
		}
	}
	interpFilter = filterV
	if h <= 4 {
		if interpFilter == EIGHTTAP || interpFilter == EIGHTTAP_SHARP {
			interpFilter = 4
		} else if interpFilter == EIGHTTAP_SMOOTH {
			interpFilter = 5
		}
	}
	pred := make([][]int, h)
	for r := 0; r < h; r++ {
		pred[r] = make([]int, w)
		for c := 0; c < w; c++ {
			s := 0
			p := (y & 1023) + yStep*r
			for t := 0; t < 8; t++ {
				s += Subpel_Filters[interpFilter][(p>>6)&SUBPEL_MASK][t] *
					intermediate[(p>>10)+t][c]
			}
			pred[r][c] = sRound2(s, interRound1)
		}
	}
	return pred
}

func clip1(x, bd int) int { return sClip3(0, (1<<bd)-1, x) }

// refResolveDivisor is 7.11.3.7.
func refResolveDivisor(d int) (divShift, divFactor int) {
	n := sFloorLog2(sAbs(d))
	e := sAbs(d) - (1 << n)
	var f int
	if n > DIV_LUT_BITS {
		f = sRound2(e, n-DIV_LUT_BITS)
	} else {
		f = e << (DIV_LUT_BITS - n)
	}
	divShift = n + DIV_LUT_PREC_BITS
	if d < 0 {
		divFactor = -Div_Lut[f]
	} else {
		divFactor = Div_Lut[f]
	}
	return
}

// refSetupShear is 7.11.3.6.
func refSetupShear(warpParams *[6]int) (warpValid bool, alpha, beta, gamma, delta int) {
	alpha0 := sClip3(-32768, 32767, warpParams[2]-(1<<WARPEDMODEL_PREC_BITS))
	beta0 := sClip3(-32768, 32767, warpParams[3])
	divShift, divFactor := refResolveDivisor(warpParams[2])
	v := warpParams[4] << WARPEDMODEL_PREC_BITS
	gamma0 := sClip3(-32768, 32767, sRound2Signed(v*divFactor, divShift))
	w := warpParams[3] * warpParams[4]
	delta0 := sClip3(-32768, 32767, warpParams[5]-sRound2Signed(w*divFactor, divShift)-(1<<WARPEDMODEL_PREC_BITS))
	alpha = sRound2Signed(alpha0, WARP_PARAM_REDUCE_BITS) << WARP_PARAM_REDUCE_BITS
	beta = sRound2Signed(beta0, WARP_PARAM_REDUCE_BITS) << WARP_PARAM_REDUCE_BITS
	gamma = sRound2Signed(gamma0, WARP_PARAM_REDUCE_BITS) << WARP_PARAM_REDUCE_BITS
	delta = sRound2Signed(delta0, WARP_PARAM_REDUCE_BITS) << WARP_PARAM_REDUCE_BITS
	warpValid = true
	if 4*sAbs(alpha)+7*sAbs(beta) >= (1 << WARPEDMODEL_PREC_BITS) {
		warpValid = false
	}
	if 4*sAbs(gamma)+4*sAbs(delta) >= (1 << WARPEDMODEL_PREC_BITS) {
		warpValid = false
	}
	return
}

// refBlockWarp is 7.11.3.5 for one 8x8 block at plane position (x, y)
// (i.e. x + j8*8, y + i8*8 of the spec) of a block at least 8x8 in size.
func refBlockWarp(ref *Plane, warpParams *[6]int, x, y, subX, subY, interRound0, interRound1 int) [8][8]int {
	lastX, lastY := ref.LastX, ref.LastY
	srcX := (x + 4) << subX
	srcY := (y + 4) << subY
	dstX := warpParams[2]*srcX + warpParams[3]*srcY + warpParams[0]
	dstY := warpParams[4]*srcX + warpParams[5]*srcY + warpParams[1]
	_, alpha, beta, gamma, delta := refSetupShear(warpParams)
	var intermediate [15][8]int
	x4 := dstX >> subX
	y4 := dstY >> subY
	ix4 := x4 >> WARPEDMODEL_PREC_BITS
	sx4 := x4 & ((1 << WARPEDMODEL_PREC_BITS) - 1)
	iy4 := y4 >> WARPEDMODEL_PREC_BITS
	sy4 := y4 & ((1 << WARPEDMODEL_PREC_BITS) - 1)
	for i1 := -7; i1 < 8; i1++ {
		for i2 := -4; i2 < 4; i2++ {
			sx := sx4 + alpha*i2 + beta*i1
			offs := sRound2(sx, WARPEDDIFF_PREC_BITS) + warpedPixelPrecShifts
			s := 0
			for i3 := 0; i3 < 8; i3++ {
				s += int(warpedFilters[offs][i3]) *
					refSample(ref, sClip3(0, lastY, iy4+i1), sClip3(0, lastX, ix4+i2-3+i3))
			}
			intermediate[(i1 + 7)][(i2 + 4)] = sRound2(s, interRound0)
		}
	}
	var pred [8][8]int
	for i1 := -4; i1 < 4; i1++ {
		for i2 := -4; i2 < 4; i2++ {
			sy := sy4 + gamma*i2 + delta*i1
			offs := sRound2(sy, WARPEDDIFF_PREC_BITS) + warpedPixelPrecShifts
			s := 0
			for i3 := 0; i3 < 8; i3++ {
				s += int(warpedFilters[offs][i3]) * intermediate[(i1 + i3 + 4)][(i2+4)]
			}
			pred[i1+4][i2+4] = sRound2(s, interRound1)
		}
	}
	return pred
}

// Big-integer helpers for the warp estimation reference.
func bi(v int) *big.Int { return big.NewInt(int64(v)) }

func bRound2Signed(x *big.Int, n int) *big.Int {
	r := new(big.Int)
	if n == 0 {
		return r.Set(x)
	}
	half := new(big.Int).Lsh(big.NewInt(1), uint(n-1))
	if x.Sign() >= 0 {
		r.Add(x, half)
		return r.Rsh(r, uint(n))
	}
	r.Neg(x)
	r.Add(r, half)
	r.Rsh(r, uint(n))
	return r.Neg(r)
}

func bClip3(lo, hi int, x *big.Int) int {
	if x.Cmp(bi(lo)) < 0 {
		return lo
	}
	if x.Cmp(bi(hi)) > 0 {
		return hi
	}
	return int(x.Int64())
}

// refWarpEstimation is 7.11.3.8 with arbitrary precision.
func refWarpEstimation(candList [][4]int, w4, h4, miRow, miCol int, mv [2]int) (localWarpParams [6]int, localValid bool) {
	var A [2][2]*big.Int
	var Bx, By [2]*big.Int
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			A[i][j] = new(big.Int)
		}
		Bx[i] = new(big.Int)
		By[i] = new(big.Int)
	}
	midY := miRow*4 + h4*2 - 1
	midX := miCol*4 + w4*2 - 1
	suy := midY * 8
	sux := midX * 8
	duy := suy + mv[0]
	dux := sux + mv[1]
	lsProduct := func(a, b int) *big.Int {
		p := new(big.Int).Mul(bi(a), bi(b))
		p.Rsh(p, 2)
		return p.Add(p, bi(a+b))
	}
	add := func(dst *big.Int, p *big.Int, k int) { dst.Add(dst, p.Add(p, bi(k))) }
	for i := range candList {
		sy := candList[i][0] - suy
		sx := candList[i][1] - sux
		dy := candList[i][2] - duy
		dx := candList[i][3] - dux
		if sAbs(sx-dx) < LS_MV_MAX && sAbs(sy-dy) < LS_MV_MAX {
			add(A[0][0], lsProduct(sx, sx), 8)
			add(A[0][1], lsProduct(sx, sy), 4)
			add(A[1][1], lsProduct(sy, sy), 8)
			add(Bx[0], lsProduct(sx, dx), 8)
			add(Bx[1], lsProduct(sy, dx), 4)
			add(By[0], lsProduct(sx, dy), 4)
			add(By[1], lsProduct(sy, dy), 8)
		}
	}
	det := new(big.Int).Mul(A[0][0], A[1][1])
	det.Sub(det, new(big.Int).Mul(A[0][1], A[0][1]))
	if det.Sign() == 0 {
		return localWarpParams, false
	}
	localValid = true
	// resolve divisor on det (big).
	ad := new(big.Int).Abs(det)
	n := ad.BitLen() - 1
	e := new(big.Int).Sub(ad, new(big.Int).Lsh(big.NewInt(1), uint(n)))
	var f int
	if n > DIV_LUT_BITS {
		f = int(bRound2Signed(e, n-DIV_LUT_BITS).Int64())
	} else {
		f = int(e.Int64()) << (DIV_LUT_BITS - n)
	}
	divShift := n + DIV_LUT_PREC_BITS
	divFactor := Div_Lut[f]
	if det.Sign() < 0 {
		divFactor = -divFactor
	}
	divShift -= WARPEDMODEL_PREC_BITS
	if divShift < 0 {
		divFactor = divFactor << (-divShift)
		divShift = 0
	}
	mul := func(a, b *big.Int) *big.Int { return new(big.Int).Mul(a, b) }
	sub := func(a, b *big.Int) *big.Int { return new(big.Int).Sub(a, b) }
	nondiag := func(v *big.Int) int {
		return bClip3(-warpedModelNondiagaffineClamp+1, warpedModelNondiagaffineClamp-1,
			bRound2Signed(mul(v, bi(divFactor)), divShift))
	}
	diag := func(v *big.Int) int {
		return bClip3((1<<WARPEDMODEL_PREC_BITS)-warpedModelNondiagaffineClamp+1,
			(1<<WARPEDMODEL_PREC_BITS)+warpedModelNondiagaffineClamp-1,
			bRound2Signed(mul(v, bi(divFactor)), divShift))
	}
	localWarpParams[2] = diag(sub(mul(A[1][1], Bx[0]), mul(A[0][1], Bx[1])))
	localWarpParams[3] = nondiag(sub(mul(A[0][0], Bx[1]), mul(A[0][1], Bx[0])))
	localWarpParams[4] = nondiag(sub(mul(A[1][1], By[0]), mul(A[0][1], By[1])))
	localWarpParams[5] = diag(sub(mul(A[0][0], By[1]), mul(A[0][1], By[0])))
	mvx := mv[1]
	mvy := mv[0]
	vx := mvx*(1<<(WARPEDMODEL_PREC_BITS-3)) - (midX*(localWarpParams[2]-(1<<WARPEDMODEL_PREC_BITS)) + midY*localWarpParams[3])
	vy := mvy*(1<<(WARPEDMODEL_PREC_BITS-3)) - (midX*localWarpParams[4] + midY*(localWarpParams[5]-(1<<WARPEDMODEL_PREC_BITS)))
	localWarpParams[0] = sClip3(-warpedModelTransClamp, warpedModelTransClamp-1, vx)
	localWarpParams[1] = sClip3(-warpedModelTransClamp, warpedModelTransClamp-1, vy)
	return
}

// refWedgeMasks is initialise_wedge_mask_table, literally.
func refWedgeMasks() (masks map[[3]int][][]int, signs map[[2]int]int) {
	masks = map[[3]int][][]int{}
	signs = map[[2]int]int{}
	var MasterMask [6][MASK_MASTER_SIZE][MASK_MASTER_SIZE]int
	w := MASK_MASTER_SIZE
	h := MASK_MASTER_SIZE
	for j := 0; j < w; j++ {
		shift := MASK_MASTER_SIZE / 4
		for i := 0; i < h; i += 2 {
			MasterMask[wedgeOblique63][i][j] = Wedge_Master_Oblique_Even[sClip3(0, MASK_MASTER_SIZE-1, j-shift)]
			shift -= 1
			MasterMask[wedgeOblique63][i+1][j] = Wedge_Master_Oblique_Odd[sClip3(0, MASK_MASTER_SIZE-1, j-shift)]
			MasterMask[wedgeVertical][i][j] = Wedge_Master_Vertical[j]
			MasterMask[wedgeVertical][i+1][j] = Wedge_Master_Vertical[j]
		}
	}
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			msk := MasterMask[wedgeOblique63][i][j]
			MasterMask[wedgeOblique27][j][i] = msk
			MasterMask[wedgeOblique117][i][w-1-j] = 64 - msk
			MasterMask[wedgeOblique153][w-1-j][i] = 64 - msk
			MasterMask[wedgeHorizontal][j][i] = MasterMask[wedgeVertical][i][j]
		}
	}
	blockShape := func(bsize int) int {
		w4 := Num_4x4_Blocks_Wide[bsize]
		h4 := Num_4x4_Blocks_High[bsize]
		if h4 > w4 {
			return 0
		} else if h4 < w4 {
			return 1
		}
		return 2
	}
	for bsize := BLOCK_8X8; bsize < BLOCK_SIZES; bsize++ {
		if Wedge_Bits[bsize] > 0 {
			w := Num_4x4_Blocks_Wide[bsize] * 4
			h := Num_4x4_Blocks_High[bsize] * 4
			for wedge := 0; wedge < WEDGE_TYPES; wedge++ {
				cb := wedgeCodebook[blockShape(bsize)][wedge]
				dir := int(cb[0])
				xoff := MASK_MASTER_SIZE/2 - ((int(cb[1]) * w) >> 3)
				yoff := MASK_MASTER_SIZE/2 - ((int(cb[2]) * h) >> 3)
				sum := 0
				for i := 0; i < w; i++ {
					sum += MasterMask[dir][yoff][xoff+i]
				}
				for i := 1; i < h; i++ {
					sum += MasterMask[dir][yoff+i][xoff]
				}
				avg := (sum + (w+h-1)/2) / (w + h - 1)
				flipSign := 0
				if avg < 32 {
					flipSign = 1
				}
				signs[[2]int{bsize, wedge}] = flipSign
				a := make([][]int, h)
				b := make([][]int, h)
				for i := 0; i < h; i++ {
					a[i] = make([]int, w)
					b[i] = make([]int, w)
					for j := 0; j < w; j++ {
						a[i][j] = MasterMask[dir][yoff+i][xoff+j]
						b[i][j] = 64 - MasterMask[dir][yoff+i][xoff+j]
					}
				}
				masks[[3]int{bsize, flipSign, wedge}] = a
				masks[[3]int{bsize, 1 - flipSign, wedge}] = b
			}
		}
	}
	return
}

// refMaskValue is the m of 7.11.3.14.
func refMaskValue(mask [][]int, x, y, subX, subY int, unsub bool) int {
	if (subX == 0 && subY == 0) || unsub {
		return mask[y][x]
	} else if subX != 0 && subY == 0 {
		return sRound2(mask[y][2*x]+mask[y][2*x+1], 1)
	}
	return sRound2(mask[2*y][2*x]+mask[2*y][2*x+1]+mask[2*y+1][2*x]+mask[2*y+1][2*x+1], 2)
}

// refDiffWeight is 7.11.3.12.
func refDiffWeight(p0, p1 [][]int, w, h, maskType, bitDepth, interPostRound int) [][]int {
	mask := make([][]int, h)
	for i := 0; i < h; i++ {
		mask[i] = make([]int, w)
		for j := 0; j < w; j++ {
			diff := sAbs(p0[i][j] - p1[i][j])
			diff = sRound2(diff, (bitDepth-8)+interPostRound)
			m := sClip3(0, 64, 38+diff/16)
			if maskType != 0 {
				mask[i][j] = 64 - m
			} else {
				mask[i][j] = m
			}
		}
	}
	return mask
}

// refIntraVariant is 7.11.3.13.
func refIntraVariant(w, h, mode int) [][]int {
	mask := make([][]int, h)
	sizeScale := MAX_SB_SIZE / max(h, w)
	for i := 0; i < h; i++ {
		mask[i] = make([]int, w)
		for j := 0; j < w; j++ {
			if mode == II_V_PRED {
				mask[i][j] = Ii_Weights_1d[i*sizeScale]
			} else if mode == II_H_PRED {
				mask[i][j] = Ii_Weights_1d[j*sizeScale]
			} else if mode == II_SMOOTH_PRED {
				mask[i][j] = Ii_Weights_1d[min(i, j)*sizeScale]
			} else {
				mask[i][j] = 32
			}
		}
	}
	return mask
}

// refObmcMask is get_obmc_mask.
func refObmcMask(length int) []int {
	switch length {
	case 2:
		return Obmc_Mask_2[:]
	case 4:
		return Obmc_Mask_4[:]
	case 8:
		return Obmc_Mask_8[:]
	case 16:
		return Obmc_Mask_16[:]
	}
	return Obmc_Mask_32[:]
}

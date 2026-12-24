// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Macroblock-level luma prediction modes (libvpx MB_PREDICTION_MODE).
const (
	modeDC = iota
	modeV
	modeH
	modeTM
	modeBPred
	modeNearest
	modeNear
	modeZero
	modeNew
	modeSplit
)

// Subblock intra modes (libvpx B_PREDICTION_MODE order).
const (
	bDC = iota
	bTM
	bVE
	bHE
	bLD
	bRD
	bVR
	bVL
	bHD
	bHU
)

// Reference frames.
const (
	refIntra = iota
	refLast
	refGolden
	refAltRef
)

// Trees (RFC 6386 / libvpx entropymode.c): pairs of entries, a value
// <= 0 is a leaf holding -value.
var (
	bmodeTree = []int8{
		-bDC, 2,
		-bTM, 4,
		-bVE, 6,
		8, 12,
		-bHE, 10,
		-bRD, -bVR,
		-bLD, 14,
		-bVL, 16,
		-bHD, -bHU,
	}
	ymodeTree   = []int8{-modeDC, 2, 4, 6, -modeV, -modeH, -modeTM, -modeBPred}
	kfYmodeTree = []int8{-modeBPred, 2, 4, 6, -modeDC, -modeV, -modeH, -modeTM}
	uvModeTree  = []int8{-modeDC, 2, -modeV, 4, -modeH, -modeTM}
	smallMVTree = []int8{2, 8, 4, 6, -0, -1, -2, -3, 10, 12, -4, -5, -6, -7}
)

var (
	defaultYmodeProbs  = [4]uint8{112, 86, 140, 37}
	kfYmodeProbs       = [4]uint8{145, 156, 163, 128}
	defaultUVModeProbs = [3]uint8{162, 101, 204}
	kfUVModeProbs      = [3]uint8{142, 114, 183}
	bmodeProbs         = [9]uint8{120, 90, 79, 133, 87, 85, 80, 111, 151}
)

// modeContexts are the inter mode probabilities indexed by the
// near-MV vote counts (libvpx vp8_mode_contexts).
var modeContexts = [6][4]uint8{
	{7, 1, 1, 143},
	{14, 18, 14, 107},
	{135, 64, 57, 68},
	{60, 56, 128, 65},
	{159, 134, 128, 34},
	{234, 188, 128, 28},
}

// subMVRefProbs is indexed by (above==0)<<2 | (left==0)<<1 | (left==above)
// (libvpx vp8_sub_mv_ref_prob3).
var subMVRefProbs = [8][3]uint8{
	{147, 136, 18},
	{223, 1, 34},
	{106, 145, 1},
	{208, 1, 1},
	{179, 121, 1},
	{223, 1, 34},
	{179, 121, 1},
	{208, 1, 1},
}

// mbSplitOffset gives the first subblock of each partition of a split
// type; mbSplitFill lists the subblocks of each partition in order.
var (
	mbSplitOffset = [4][16]uint8{
		{0, 8},
		{0, 2},
		{0, 2, 8, 10},
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	}
	mbSplitCount     = [4]int{2, 2, 4, 16}
	mbSplitFillCount = [4]int{8, 8, 4, 1}
	mbSplitFill      = [4][16]uint8{
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
		{0, 1, 4, 5, 8, 9, 12, 13, 2, 3, 6, 7, 10, 11, 14, 15},
		{0, 1, 4, 5, 2, 3, 6, 7, 8, 9, 12, 13, 10, 11, 14, 15},
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	}
)

// MV probability layout (libvpx entropymv.h).
const (
	mvpIsShort = 0
	mvpSign    = 1
	mvpShort   = 2
	mvpBits    = mvpShort + 8 - 1 // 9
	mvpCount   = mvpBits + 10     // 19
	mvLongBits = 10
)

var defaultMVProbs = [2][mvpCount]uint8{
	{162, 128, 225, 146, 172, 147, 214, 39, 156, 128, 129, 132, 75, 145, 178, 206, 239, 254, 254},
	{164, 128, 204, 170, 119, 235, 140, 230, 228, 128, 130, 130, 74, 148, 180, 203, 236, 254, 254},
}

var mvUpdateProbs = [2][mvpCount]uint8{
	{237, 246, 253, 253, 254, 254, 254, 254, 254, 254, 254, 254, 254, 254, 250, 250, 252, 254, 254},
	{231, 243, 245, 253, 254, 254, 254, 254, 254, 254, 254, 254, 254, 254, 251, 251, 254, 254, 254},
}

// Coefficient token decoding.
var (
	coefBands = [17]uint8{0, 1, 2, 3, 6, 4, 5, 6, 6, 6, 6, 6, 6, 6, 6, 7, 0}
	zigzag    = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}
	cat3Probs = []uint8{173, 148, 140}
	cat4Probs = []uint8{176, 155, 140, 135}
	cat5Probs = []uint8{180, 157, 141, 134, 130}
	cat6Probs = []uint8{254, 254, 243, 230, 196, 177, 153, 140, 133, 130, 129}
	catProbs  = [4][]uint8{cat3Probs, cat4Probs, cat5Probs, cat6Probs}
)

// Block types for coefficient probabilities.
const (
	btYNoDC = 0 // luma blocks of a macroblock with a Y2 block
	btY2    = 1
	btUV    = 2
	btYDC   = 3 // luma blocks with their own DC (B_PRED, SPLITMV)
)

// Segment feature data bit widths (quantizer, loop filter level).
var segFeatureBits = [2]int{7, 6}

// Bilinear interpolation filters (libvpx filter.c); the 6-tap kernels
// are generated into mc_gen.go.
var bilinearFilters = [8][2]int32{
	{128, 0}, {112, 16}, {96, 32}, {80, 48},
	{64, 64}, {48, 80}, {32, 96}, {16, 112},
}

// modeLFIndex maps a macroblock mode to its loop filter delta index
// (libvpx mode_lf_lut).
var modeLFIndex = [10]uint8{1, 1, 1, 1, 0, 2, 2, 1, 2, 3}

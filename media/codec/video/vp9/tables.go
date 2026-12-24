// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

// Block sizes (libvpx BLOCK_SIZE order).
const (
	block4x4 = iota
	block4x8
	block8x4
	block8x8
	block8x16
	block16x8
	block16x16
	block16x32
	block32x16
	block32x32
	block32x64
	block64x32
	block64x64
	blockInvalid
)

// Partition types.
const (
	partitionNone = iota
	partitionHorz
	partitionVert
	partitionSplit
)

// Transform sizes and modes.
const (
	tx4x4 = iota
	tx8x8
	tx16x16
	tx32x32
)

const (
	txModeOnly4x4 = iota
	txModeAllow8x8
	txModeAllow16x16
	txModeAllow32x32
	txModeSelect
)

// Prediction modes: intra 0..9, inter 10..13.
const (
	dcPred = iota
	vPred
	hPred
	d45Pred
	d135Pred
	d117Pred
	d153Pred
	d207Pred
	d63Pred
	tmPred
	nearestMv
	nearMv
	zeroMv
	newMv
)

// Reference frames.
const (
	refNone   = -1
	refIntra  = 0
	refLast   = 1
	refGolden = 2
	refAltref = 3
)

// Interpolation filters (also the mc package's values); 4 = switchable.
const (
	filterRegular    = 0
	filterSmooth     = 1
	filterSharp      = 2
	filterBilinear   = 3
	filterSwitchable = 4
)

// Reference modes.
const (
	singleReference = iota
	compoundReference
	referenceModeSelect
)

// Segmentation features.
const (
	segLvlAltQ = iota
	segLvlAltLF
	segLvlRefFrame
	segLvlSkip
	segLvlMax
)

const (
	maxSegments   = 8
	maxLoopFilter = 63
	miBlockSize   = 8 // MI units per superblock
)

var bWidthLog2 = [13]uint8{0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4}
var bHeightLog2 = [13]uint8{0, 1, 0, 1, 2, 1, 2, 3, 2, 3, 4, 3, 4}
var num4x4W = [13]uint8{1, 1, 2, 2, 2, 4, 4, 4, 8, 8, 8, 16, 16}
var num4x4H = [13]uint8{1, 2, 1, 2, 4, 2, 4, 8, 4, 8, 16, 8, 16}
var num8x8W = [13]uint8{1, 1, 1, 1, 1, 2, 2, 2, 4, 4, 4, 8, 8}
var num8x8H = [13]uint8{1, 1, 1, 1, 2, 1, 2, 4, 2, 4, 8, 4, 8}
var sizeGroup = [13]uint8{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 3}
var maxTxSize = [13]uint8{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 3}
var txModeToBiggest = [5]uint8{0, 1, 2, 3, 3}

// subsizeLookup[partition][bsize].
var subsizeLookup = [4][13]uint8{
	{block4x4, block4x8, block8x4, block8x8, block8x16, block16x8, block16x16, block16x32, block32x16, block32x32, block32x64, block64x32, block64x64},
	{blockInvalid, blockInvalid, blockInvalid, block8x4, blockInvalid, blockInvalid, block16x8, blockInvalid, blockInvalid, block32x16, blockInvalid, blockInvalid, block64x32},
	{blockInvalid, blockInvalid, blockInvalid, block4x8, blockInvalid, blockInvalid, block8x16, blockInvalid, blockInvalid, block16x32, blockInvalid, blockInvalid, block32x64},
	{blockInvalid, blockInvalid, blockInvalid, block4x4, blockInvalid, blockInvalid, block8x8, blockInvalid, blockInvalid, block16x16, blockInvalid, blockInvalid, block32x32},
}

// ssSizeLookup[bsize][ssx][ssy]: the chroma block size.
var ssSizeLookup = [13][2][2]uint8{
	{{block4x4, blockInvalid}, {blockInvalid, blockInvalid}},
	{{block4x8, block4x4}, {blockInvalid, blockInvalid}},
	{{block8x4, blockInvalid}, {block4x4, blockInvalid}},
	{{block8x8, block8x4}, {block4x8, block4x4}},
	{{block8x16, block8x8}, {blockInvalid, block4x8}},
	{{block16x8, blockInvalid}, {block8x8, block8x4}},
	{{block16x16, block16x8}, {block8x16, block8x8}},
	{{block16x32, block16x16}, {blockInvalid, block8x16}},
	{{block32x16, blockInvalid}, {block16x16, block16x8}},
	{{block32x32, block32x16}, {block16x32, block16x16}},
	{{block32x64, block32x32}, {blockInvalid, block16x32}},
	{{block64x32, blockInvalid}, {block32x32, block32x16}},
	{{block64x64, block64x32}, {block32x64, block32x32}},
}

// uvTxSize is libvpx uv_txsize_lookup: the chroma transform size.
func uvTxSize(bsize, txSize uint8, ssx, ssy int) uint8 {
	if bsize < block8x8 {
		return tx4x4
	}
	uvb := ssSizeLookup[bsize][ssx][ssy]
	if uvb == blockInvalid {
		return tx4x4
	}
	m := maxTxSize[uvb]
	if txSize < m {
		return txSize
	}
	return m
}

// partitionContextLookup[bsize] = {above, left}.
var partitionContextLookup = [13][2]uint8{
	{15, 15}, {15, 14}, {14, 15}, {14, 14}, {14, 12}, {12, 14}, {12, 12},
	{12, 8}, {8, 12}, {8, 8}, {8, 0}, {0, 8}, {0, 0},
}

// Trees (libvpx vpx_tree_index layout: index <= 0 is a leaf -value).
var intraModeTree = [18]int8{
	-dcPred, 2, -tmPred, 4, -vPred, 6, 8, 12, -hPred, 10,
	-d135Pred, -d117Pred, -d45Pred, 14, -d63Pred, 16, -d153Pred, -d207Pred,
}
var segmentTree = [14]int8{2, 4, 6, 8, 10, 12, 0, -1, -2, -3, -4, -5, -6, -7}

// interModeTree leaves are INTER_OFFSET(mode) = mode - NEARESTMV.
var interModeTree = [6]int8{-(zeroMv - nearestMv), 2, -(nearestMv - nearestMv), 4, -(nearMv - nearestMv), -(newMv - nearestMv)}
var partitionTree = [6]int8{-partitionNone, 2, -partitionHorz, 4, -partitionVert, -partitionSplit}
var switchableInterpTree = [4]int8{-filterRegular, 2, -filterSmooth, -filterSharp}
var mvJointTree = [6]int8{0, 2, -1, 4, -2, -3}
var mvClassTree = [20]int8{0, 2, -1, 4, 6, 8, -2, -3, 10, 12, -4, -5, -6, 14, 16, 18, -7, -8, -9, -10}
var mvClass0Tree = [2]int8{0, -1}
var mvFPTree = [6]int8{0, 2, -1, 4, -2, -3}

// literalToFilter maps the 2-bit frame interp_filter literal.
var literalToFilter = [4]uint8{filterSmooth, filterRegular, filterSharp, filterBilinear}

// intraModeToTxType: DCT_DCT 0, ADST_DCT 1, DCT_ADST 2, ADST_ADST 3.
var intraModeToTxType = [10]uint8{0, 1, 2, 0, 3, 1, 2, 2, 1, 3}

var cat1Prob = [1]uint8{159}
var cat2Prob = [2]uint8{165, 145}
var cat3Prob = [3]uint8{173, 148, 140}
var cat4Prob = [4]uint8{176, 155, 140, 135}
var cat5Prob = [5]uint8{180, 157, 141, 134, 130}

// MV reference search positions {row, col} per block size (libvpx mv_ref_blocks).
var mvRefBlocks = [13][8][2]int8{
	{{-1, 0}, {0, -1}, {-1, -1}, {-2, 0}, {0, -2}, {-2, -1}, {-1, -2}, {-2, -2}},
	{{-1, 0}, {0, -1}, {-1, -1}, {-2, 0}, {0, -2}, {-2, -1}, {-1, -2}, {-2, -2}},
	{{-1, 0}, {0, -1}, {-1, -1}, {-2, 0}, {0, -2}, {-2, -1}, {-1, -2}, {-2, -2}},
	{{-1, 0}, {0, -1}, {-1, -1}, {-2, 0}, {0, -2}, {-2, -1}, {-1, -2}, {-2, -2}},
	{{0, -1}, {-1, 0}, {1, -1}, {-1, -1}, {0, -2}, {-2, 0}, {-2, -1}, {-1, -2}},
	{{-1, 0}, {0, -1}, {-1, 1}, {-1, -1}, {-2, 0}, {0, -2}, {-1, -2}, {-2, -1}},
	{{-1, 0}, {0, -1}, {-1, 1}, {1, -1}, {-1, -1}, {-3, 0}, {0, -3}, {-3, -3}},
	{{0, -1}, {-1, 0}, {2, -1}, {-1, -1}, {-1, 1}, {0, -3}, {-3, 0}, {-3, -3}},
	{{-1, 0}, {0, -1}, {-1, 2}, {-1, -1}, {1, -1}, {-3, 0}, {0, -3}, {-3, -3}},
	{{-1, 1}, {1, -1}, {-1, 2}, {2, -1}, {-1, -1}, {-3, 0}, {0, -3}, {-3, -3}},
	{{0, -1}, {-1, 0}, {4, -1}, {-1, 2}, {-1, -1}, {0, -3}, {-3, 0}, {2, -1}},
	{{-1, 0}, {0, -1}, {-1, 4}, {2, -1}, {-1, -1}, {-3, 0}, {0, -3}, {-1, 2}},
	{{-1, 3}, {3, -1}, {-1, 4}, {4, -1}, {-1, -1}, {-1, 0}, {0, -1}, {-1, 6}},
}

var mode2Counter = [14]uint8{9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 0, 0, 3, 1}
var counterToContext = [19]uint8{2, 3, 4, 1, 3, 9, 0, 9, 9, 5, 5, 9, 5, 9, 9, 9, 9, 9, 6}
var idxNColumnToSubblock = [4][2]uint8{{1, 2}, {1, 3}, {3, 2}, {3, 3}}

// modeLFLut: 0 for intra modes and ZEROMV, 1 for other inter modes.
var modeLFLut = [14]uint8{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 0, 1}

var segFeatureDataMax = [4]int{255, maxLoopFilter, 3, 0}
var segFeatureSigned = [4]bool{true, true, false, false}

// invMapTable for subexponential probability updates.
var invMapTable = [255]uint8{
	7, 20, 33, 46, 59, 72, 85, 98, 111, 124, 137, 150, 163, 176, 189,
	202, 215, 228, 241, 254, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11,
	12, 13, 14, 15, 16, 17, 18, 19, 21, 22, 23, 24, 25, 26, 27,
	28, 29, 30, 31, 32, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43,
	44, 45, 47, 48, 49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 60,
	61, 62, 63, 64, 65, 66, 67, 68, 69, 70, 71, 73, 74, 75, 76,
	77, 78, 79, 80, 81, 82, 83, 84, 86, 87, 88, 89, 90, 91, 92,
	93, 94, 95, 96, 97, 99, 100, 101, 102, 103, 104, 105, 106, 107, 108,
	109, 110, 112, 113, 114, 115, 116, 117, 118, 119, 120, 121, 122, 123, 125,
	126, 127, 128, 129, 130, 131, 132, 133, 134, 135, 136, 138, 139, 140, 141,
	142, 143, 144, 145, 146, 147, 148, 149, 151, 152, 153, 154, 155, 156, 157,
	158, 159, 160, 161, 162, 164, 165, 166, 167, 168, 169, 170, 171, 172, 173,
	174, 175, 177, 178, 179, 180, 181, 182, 183, 184, 185, 186, 187, 188, 190,
	191, 192, 193, 194, 195, 196, 197, 198, 199, 200, 201, 203, 204, 205, 206,
	207, 208, 209, 210, 211, 212, 213, 214, 216, 217, 218, 219, 220, 221, 222,
	223, 224, 225, 226, 227, 229, 230, 231, 232, 233, 234, 235, 236, 237, 238,
	239, 240, 242, 243, 244, 245, 246, 247, 248, 249, 250, 251, 252, 253, 253,
}

// countToUpdateFactor: MODE_MV_MAX_UPDATE_FACTOR (128) * count / 20.
var countToUpdateFactor = [21]uint32{0, 6, 12, 19, 25, 32, 38, 44, 51, 57, 64, 70, 76, 83, 89, 96, 102, 108, 115, 121, 128}

// scanOrder bundles a scan with its neighbour table.
type scanOrder struct {
	scan      []int16
	neighbors []int16
}

// scanOrders[txSize][txType].
var scanOrders [4][4]scanOrder

func init() {
	d4 := scanOrder{defaultScan4x4[:], defaultScan4x4Neighbors[:]}
	r4 := scanOrder{rowScan4x4[:], rowScan4x4Neighbors[:]}
	c4 := scanOrder{colScan4x4[:], colScan4x4Neighbors[:]}
	d8 := scanOrder{defaultScan8x8[:], defaultScan8x8Neighbors[:]}
	r8 := scanOrder{rowScan8x8[:], rowScan8x8Neighbors[:]}
	c8 := scanOrder{colScan8x8[:], colScan8x8Neighbors[:]}
	d16 := scanOrder{defaultScan16x16[:], defaultScan16x16Neighbors[:]}
	r16 := scanOrder{rowScan16x16[:], rowScan16x16Neighbors[:]}
	c16 := scanOrder{colScan16x16[:], colScan16x16Neighbors[:]}
	d32 := scanOrder{defaultScan32x32[:], defaultScan32x32Neighbors[:]}
	scanOrders = [4][4]scanOrder{
		{d4, r4, c4, d4},
		{d8, r8, c8, d8},
		{d16, r16, c16, d16},
		{d32, d32, d32, d32},
	}
}

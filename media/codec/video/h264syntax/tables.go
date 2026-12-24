package h264syntax

// Default scaling lists (Tables 7-3 and 7-4) in raster order: [0] intra,
// [1] inter. Carried over from the tables_gen.go of the former pure-Go
// H.264 decoder in media/codec/video/h264 (since removed), which
// transcribed them via the OpenH264 tables (Copyright (c) 2013 Cisco
// Systems, BSD-2-Clause; see THIRD_PARTY_NOTICES.md) and checked them
// against the specification.
var defaultScaling4x4Raster = [2][16]uint8{
	{6, 13, 20, 28, 13, 20, 28, 32, 20, 28, 32, 37, 28, 32, 37, 42},
	{10, 14, 20, 24, 14, 20, 24, 27, 20, 24, 27, 30, 24, 27, 30, 34},
}

var defaultScaling8x8Raster = [2][64]uint8{
	{
		6, 10, 13, 16, 18, 23, 25, 27, 10, 11, 16, 18, 23, 25, 27, 29,
		13, 16, 18, 23, 25, 27, 29, 31, 16, 18, 23, 25, 27, 29, 31, 33,
		18, 23, 25, 27, 29, 31, 33, 36, 23, 25, 27, 29, 31, 33, 36, 38,
		25, 27, 29, 31, 33, 36, 38, 40, 27, 29, 31, 33, 36, 38, 40, 42,
	},
	{
		9, 13, 15, 17, 19, 21, 22, 24, 13, 13, 17, 19, 21, 22, 24, 25,
		15, 17, 19, 21, 22, 24, 25, 27, 17, 19, 21, 22, 24, 25, 27, 28,
		19, 21, 22, 24, 25, 27, 28, 30, 21, 22, 24, 25, 27, 28, 30, 32,
		22, 24, 25, 27, 28, 30, 32, 33, 24, 25, 27, 28, 30, 32, 33, 35,
	},
}

// Zig-zag scans (frame macroblocks, Table 8-12 and 8-13): scan index to
// raster index.
var zigzag4x4 = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

var zigzag8x8 = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

// Default lists in scan (bitstream) order, derived at init.
var defaultScaling4x4, defaultScaling8x8 = func() ([2][16]uint8, [2][64]uint8) {
	var a [2][16]uint8
	var b [2][64]uint8
	for k := 0; k < 2; k++ {
		for i := 0; i < 16; i++ {
			a[k][i] = defaultScaling4x4Raster[k][zigzag4x4[i]]
		}
		for i := 0; i < 64; i++ {
			b[k][i] = defaultScaling8x8Raster[k][zigzag8x8[i]]
		}
	}
	return a, b
}()

// ScanToRaster4x4 converts a 4x4 scaling list from scan (bitstream) order
// to raster order.
func ScanToRaster4x4(scan *[16]uint8) (raster [16]uint8) {
	for i := 0; i < 16; i++ {
		raster[zigzag4x4[i]] = scan[i]
	}
	return
}

// ScanToRaster8x8 converts an 8x8 scaling list from scan (bitstream) order
// to raster order.
func ScanToRaster8x8(scan *[64]uint8) (raster [64]uint8) {
	for i := 0; i < 64; i++ {
		raster[zigzag8x8[i]] = scan[i]
	}
	return
}

// maxDpbMbs returns MaxDpbMbs of Table A-1 for a level, or 0 for an
// unknown level. constraintSet3 with level_idc 11 means level 1b in the
// Baseline, Main and Extended profiles.
func maxDpbMbs(profile, levelIdc int, constraintSet3 bool) int {
	switch levelIdc {
	case 9, 10:
		return 396
	case 11:
		if constraintSet3 && (profile == 66 || profile == 77 || profile == 88) {
			return 396 // level 1b
		}
		return 900
	case 12, 13, 20:
		return 2376
	case 21:
		return 4752
	case 22, 30:
		return 8100
	case 31:
		return 18000
	case 32:
		return 20480
	case 40, 41:
		return 32768
	case 42:
		return 34816
	case 50:
		return 110400
	case 51, 52:
		return 184320
	case 60, 61, 62:
		return 696320
	}
	return 0
}

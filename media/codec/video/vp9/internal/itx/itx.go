// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package itx implements the VP9 inverse transforms and reconstruction
// (dequantised coefficients -> residual added to the prediction), bit-exact
// with libvpx's C code (vpx_dsp/inv_txfm.c, high-bitdepth variants
// included) and with the VP9 bitstream specification section 8.7.
//
// Owned by the VP9 DSP agent; the VP9 core calls only the functions below.
package itx

// Pixel is a sample type: uint8 for 8-bit streams, uint16 for 10/12-bit.
type Pixel interface{ ~uint8 | ~uint16 }

// Transform sizes (libvpx TX_SIZE).
const (
	TX4x4   = 0
	TX8x8   = 1
	TX16x16 = 2
	TX32x32 = 3
)

// Transform types (libvpx TX_TYPE). ADST_DCT is ADST vertically (columns)
// and DCT horizontally (rows), as in libvpx.
const (
	DCT_DCT   = 0
	ADST_DCT  = 1
	DCT_ADST  = 2
	ADST_ADST = 3
)

// Add adds the inverse transform of coef to the n x n block of dst whose
// top-left sample is dst[off] (row stride `stride`), clipping each result
// to [0, (1<<bd)-1]. n = 4 << txSize.
//
// coef holds the dequantised coefficients in raster order (coef[r*n+c],
// r = row/vertical frequency), as libvpx's dqcoeff; len(coef) >= n*n. eob
// is the number of coded coefficients in scan order (libvpx eob, >= 1);
// implementations use it to pick reduced transforms (eob == 1: DC only;
// libvpx's idct8x8_12, idct16x16_10/38, idct32x32_34/135 thresholds),
// which give the same output as the full transform. For 32x32 the
// dequantised values already include libvpx's divide-by-2.
//
// On return coef[0:n*n] is all zero (the core reuses the buffer).
// Invalid txSize/txType or short slices: returns without writing.
//
// Implementation notes: the scan order behind eob is the bitstream's
// (libvpx vp9_scan_orders[txSize][txType]: default scan for DCT_DCT,
// ADST_ADST and all 32x32, row scan for ADST_DCT, column scan for DCT_ADST);
// coefficients at scan positions >= eob must be zero, as the token decoder
// guarantees. From eob the implementation derives which rows and columns
// can hold non-zero values and runs reduced butterflies for those only.
// Arithmetic follows libvpx's high-bitdepth build (vpx_highbd_* functions:
// 64-bit intermediates, no 16-bit wrapping) for every bit depth, including
// its range handling for invalid streams (a 1-D input with a magnitude
// >= 2^25 yields an all-zero 1-D output; the DC-only path has no such
// check). For valid streams this is identical to libvpx's 8-bit build.
// bd must be 8, 10 or 12, and 8 when P is 8 bits wide.
func Add[P Pixel](dst []P, off, stride int, coef []int32, txSize, txType, eob, bd int) {
	add(dst, off, stride, coef, txSize, txType, eob, bd)
}

// AddWHT is the lossless 4x4 Walsh-Hadamard inverse transform
// (vpx_iwht4x4_16_add / _1_add, chosen by eob), used when the frame is
// lossless (base_q_idx == 0 and all deltas 0). coef as for Add (16 entries,
// zeroed on return).
func AddWHT[P Pixel](dst []P, off, stride int, coef []int32, eob, bd int) {
	addWHT(dst, off, stride, coef, eob, bd)
}

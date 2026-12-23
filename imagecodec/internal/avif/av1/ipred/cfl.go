package ipred

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// PredictCfL implements the predict chroma from luma process (7.11.5) for one
// chroma transform block: chroma/cstride is CurrFrame[plane] (already holding
// the DC prediction), luma/lstride is CurrFrame[0]; startX/startY, txSz as in
// the spec; subX/subY the subsampling; maxLumaW/maxLumaH are the spec's
// MaxLumaW/MaxLumaH; alpha is CflAlphaU or CflAlphaV. Invalid parameters, or
// ones that would read or write outside the slices, leave chroma unchanged.
//
// The subsampled luma array L is not stored: it is recomputed in the second
// pass, which is as cheap as storing it and needs no scratch memory.
func PredictCfL(chroma []uint16, cstride int, luma []uint16, lstride int, startX, startY, txSz, subX, subY,
	maxLumaW, maxLumaH, alpha, bitDepth int) {
	if txSz < 0 || txSz >= TX_SIZES_ALL || subX < 0 || subX > 1 || subY < 0 || subY > 1 ||
		!validBitDepth(bitDepth) || cstride <= 0 || lstride <= 0 || cstride > maxCoord ||
		lstride > maxCoord || startX < 0 || startY < 0 || startX > maxCoord || startY > maxCoord ||
		maxLumaW < 1<<subX || maxLumaH < 1<<subY || maxLumaW > 2*maxCoord || maxLumaH > 2*maxCoord ||
		!fitsIndex(startY+64, cstride) || !fitsIndex(maxLumaH+2, lstride) {
		return
	}
	if alpha == 0 {
		// scaledLuma is 0 everywhere; Clip1(dc) == dc for every in-range dc.
		return
	}
	w, h := Tx_Width[txSz], Tx_Height[txSz]
	if (startY+h-1)*cstride+startX+w-1 >= len(chroma) {
		return
	}
	// Luma column of every chroma column (the spec's lumaX).
	var lumaX [64]int
	xs := lumaX[:w]
	limX := maxLumaW - (1 << subX)
	for j := range xs {
		xs[j] = min((startX+j)<<subX, limX)
	}
	limY := maxLumaH - (1 << subY)
	lastY := min((startY+h-1)<<subY, limY) + subY
	if lastY*lstride+xs[w-1]+subX >= len(luma) {
		return
	}

	var lrow [64]int
	row := lrow[:w]
	sum := 0
	for i := 0; i < h; i++ {
		lumaY := min((startY+i)<<subY, limY)
		cflLumaRow(row, luma, lumaY*lstride, lstride, xs, subX, subY)
		for _, v := range row {
			sum += v
		}
	}
	log2 := uint(Tx_Width_Log2[txSz] + Tx_Height_Log2[txSz])
	lumaAvg := (sum + (1 << (log2 - 1))) >> log2

	maxV := 1<<bitDepth - 1
	pos := startY*cstride + startX
	for i := 0; i < h; i++ {
		lumaY := min((startY+i)<<subY, limY)
		cflLumaRow(row, luma, lumaY*lstride, lstride, xs, subX, subY)
		out := chroma[pos : pos+w]
		for j, v := range row {
			scaled := round2Signed(alpha*(v-lumaAvg), 6)
			out[j] = clip1(int(out[j])+scaled, maxV)
		}
		pos += cstride
	}
}

// cflLumaRow computes one row of the spec's L array (subsampled luma with 3
// fractional bits) into dst. r0 is the index of the first luma row.
func cflLumaRow(dst []int, luma []uint16, r0, lstride int, xs []int, subX, subY int) {
	switch {
	case subX == 1 && subY == 1:
		a := luma[r0:]
		b := luma[r0+lstride:]
		for j, lx := range xs {
			dst[j] = (int(a[lx]) + int(a[lx+1]) + int(b[lx]) + int(b[lx+1])) << 1
		}
	case subX == 1:
		a := luma[r0:]
		for j, lx := range xs {
			dst[j] = (int(a[lx]) + int(a[lx+1])) << 2
		}
	case subY == 1:
		a := luma[r0:]
		b := luma[r0+lstride:]
		for j, lx := range xs {
			dst[j] = (int(a[lx]) + int(b[lx])) << 2
		}
	default:
		a := luma[r0:]
		for j, lx := range xs {
			dst[j] = int(a[lx]) << 3
		}
	}
}

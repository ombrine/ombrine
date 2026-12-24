//go:build !(goexperiment.simd && amd64)

package lf

// filterSIMD is the AVX2 loop filter of the experimental SIMD build
// (simd_amd64.go); without GOEXPERIMENT=simd on amd64 it does nothing and
// the scalar kernels run.
func filterSIMD[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd, w int) bool {
	return false
}

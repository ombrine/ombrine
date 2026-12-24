//go:build !(goexperiment.simd && amd64)

package mc

// Without GOEXPERIMENT=simd on amd64 there is no vector path: the scalar
// and SWAR code in mc.go / swar8.go handles everything (see
// simd_amd64.go). This stub inlines to false, so the hook in Predict
// compiles away.
func predictSIMD[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride, w, h, mx, my, filter int, avg bool, maxV int) bool {
	return false
}

//go:build !(goexperiment.simd && amd64)

package video

import "image"

// Without GOEXPERIMENT=simd on amd64 there are no SIMD paths: these stubs
// report "not handled" and compile away (see yuv_simd_amd64.go).

func rows1to1SIMD(s *yuvSrc, dst *image.RGBA, org image.Point, x0, x1, y0, y1 int) bool {
	return false
}

func hconvBilinearSIMD(d []byte, vY, vUV []uint16, ents []hent, c *coefs) bool { return false }

func vpassSIMD[T uint8 | uint16](dst []uint16, p []T, stride, x0, start int, w []int16, maxv int) bool {
	return false
}

func vpassUVSIMD[T uint8 | uint16](dst []uint16, pu, pv []T, stride, x0, start int, w []int16, maxv int) bool {
	return false
}

func vpassMultiSIMD[T uint8 | uint16](dst []uint16, p []T, stride, x0, start int, w []int16, maxv int) bool {
	return false
}

func rowMonoSIMD[T uint8 | uint16](d []byte, ys []T, c *coefs) bool { return false }

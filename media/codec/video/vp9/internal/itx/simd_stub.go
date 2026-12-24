//go:build !(goexperiment.simd && amd64)

package itx

// Without GOEXPERIMENT=simd on amd64 there are no vector paths; these
// always decline and the compiler removes the calls.

func colsAddSIMD[P Pixel](dst []P, off, stride int, tmp []int32, n, colT, kr, rows, maxv int) bool {
	return false
}

func addResSIMD[P Pixel](dst []P, off, stride int, res []int32, n, maxv int) bool { return false }

func addDCSIMD[P Pixel](dst []P, off, stride, n, a1, maxv int) bool { return false }

func rowsSIMD(c, tmp []int32, n, rowT, ri, ci int, lim int32) (last, done int) { return -1, 0 }

package ipred

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// smWeights holds the smooth prediction weights of 7.11.2.6 for every block
// dimension n in one array: the weights for size n start at index n, so
// smWeights[n:2*n] is Sm_Weights_Tx_NxN.
var smWeights [128]uint8

// Sm_Weights_Tx_4x4 and Sm_Weights_Tx_8x8 from spec section 10.3 (conversion
// tables); the generated spec package lacks them. The larger tables come from
// the spec package.
var (
	smWeights4 = [4]int{255, 149, 85, 64}
	smWeights8 = [8]int{255, 197, 146, 105, 73, 50, 37, 32}
)

func init() {
	put := func(n int, ws []int) {
		for i, v := range ws {
			smWeights[n+i] = uint8(v)
		}
	}
	put(4, smWeights4[:])
	put(8, smWeights8[:])
	put(16, Sm_Weights_Tx_16x16[:])
	put(32, Sm_Weights_Tx_32x32[:])
	put(64, Sm_Weights_Tx_64x64[:])
}

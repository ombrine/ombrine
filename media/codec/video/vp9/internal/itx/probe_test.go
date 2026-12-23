package itx

import "testing"

// BenchmarkAddConst8 measures the saturating DC add of a 32x32 8-bit block.
func BenchmarkAddConst8(b *testing.B) {
	d := make([]uint8, 64*32)
	for i := 0; i < b.N; i++ {
		addConst8(d, 0, 64, 32, 3+(i&7)-(i&8))
	}
}

// BenchmarkAddRes measures the residual add of an 8x8 8-bit block (no
// clipping, the common case).
func BenchmarkAddRes(b *testing.B) {
	d := make([]uint8, 64*8)
	for i := range d {
		d[i] = 128
	}
	var res [2][64]int32 // alternate signs keep dst away from the clip
	for i := range res[0] {
		res[0][i] = int32(i%17) - 8
		res[1][i] = -res[0][i]
	}
	for i := 0; i < b.N; i++ {
		addRes(d, 0, 64, res[i&1][:], 8, 255)
	}
}

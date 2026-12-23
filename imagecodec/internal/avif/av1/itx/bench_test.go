package itx

import (
	"fmt"
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// benchReconstruct measures one transform block with the given coefficient
// pattern: nz non-zero coefficients in the top-left kxk corner (nz < 0:
// every coefficient non-zero).
func benchReconstruct(b *testing.B, txSz, txType, nz, k int) {
	w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
	tw, th := min(32, w), min(32, h)
	rng := rand.New(rand.NewSource(1))
	src := make([]int32, tw*th)
	if nz < 0 {
		for i := range src {
			src[i] = int32(rng.Intn(41) - 20)
		}
	} else {
		src[0] = 50
		for c := 1; c < nz; c++ {
			src[rng.Intn(min(k, th))*tw+rng.Intn(min(k, tw))] = int32(rng.Intn(41) - 20)
		}
	}
	eob := tw * th
	if nz == 1 {
		eob = 1
	}
	quant := make([]int32, tw*th)
	dst := make([]uint16, 64*64)
	for i := range dst {
		dst[i] = 128
	}
	var s Scratch
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(quant, src)
		s.Reconstruct(dst, 64, quant, txSz, txType, 40, 48, nil, false, 8, eob)
	}
}

func BenchmarkReconstruct(b *testing.B) {
	sizes := []struct {
		name string
		txSz int
	}{{"4x4", TX_4X4}, {"8x8", TX_8X8}, {"16x16", TX_16X16}, {"32x32", TX_32X32}, {"64x64", TX_64X64}}
	for _, sz := range sizes {
		b.Run(fmt.Sprintf("DCT_%s_dc", sz.name), func(b *testing.B) { benchReconstruct(b, sz.txSz, DCT_DCT, 1, 1) })
		b.Run(fmt.Sprintf("DCT_%s_few", sz.name), func(b *testing.B) { benchReconstruct(b, sz.txSz, DCT_DCT, 6, 4) })
		b.Run(fmt.Sprintf("DCT_%s_dense", sz.name), func(b *testing.B) { benchReconstruct(b, sz.txSz, DCT_DCT, -1, 0) })
	}
	b.Run("ADST_16x16_few", func(b *testing.B) { benchReconstruct(b, TX_16X16, ADST_ADST, 6, 4) })
	b.Run("ADST_8x8_dense", func(b *testing.B) { benchReconstruct(b, TX_8X8, ADST_ADST, -1, 0) })
	b.Run("IDTX_8x8_dense", func(b *testing.B) { benchReconstruct(b, TX_8X8, IDTX, -1, 0) })
	b.Run("ADST_4x4_dense", func(b *testing.B) { benchReconstruct(b, TX_4X4, ADST_ADST, -1, 0) })
}

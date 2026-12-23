package ipred

import (
	"fmt"
	"testing"
)

var modeNames = [10]string{"DC", "V", "H", "D45", "D135", "D117", "D153", "D207", "D63", "TM"}

func benchPredict[P Pixel](b *testing.B, bd int) {
	buf := make([]P, 128*128)
	r := splitmix{s: 7}
	for i := range buf {
		buf[i] = P(r.n(1 << bd))
	}
	for tx := 0; tx < 4; tx++ {
		for mode := 0; mode < 10; mode++ {
			n := 4 << tx
			blk := Block{X: 32, Y: 32, TxSize: tx, Mode: mode, HaveLeft: true, HaveAbove: true,
				HaveAboveRight: tx == 0, MaxX: 127, MaxY: 127, BitDepth: bd}
			b.Run(fmt.Sprintf("%dx%d/%s", n, n, modeNames[mode]), func(b *testing.B) {
				b.SetBytes(int64(n * n))
				for i := 0; i < b.N; i++ {
					Predict(buf, 128, &blk)
				}
			})
		}
	}
}

func BenchmarkPredict8(b *testing.B)  { benchPredict[uint8](b, 8) }
func BenchmarkPredict10(b *testing.B) { benchPredict[uint16](b, 10) }

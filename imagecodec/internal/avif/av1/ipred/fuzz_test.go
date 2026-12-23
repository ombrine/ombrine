package ipred

import (
	"encoding/binary"
	"testing"
)

// FuzzPredict derives prediction parameters and neighbour samples from the
// fuzz input, checks Predict against the literal spec transcription when the
// parameters are valid, and otherwise only checks that nothing panics.
func FuzzPredict(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	f.Add([]byte{0xff, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 16 {
			return
		}
		const stride, rows = 176, 176
		bd := []int{8, 10, 12, 9}[data[0]&3]
		fl := data[1]
		prm := Params{
			Plane: int(data[2] % 3), X: 1 + int(data[3]%40), Y: 1 + int(data[4]%40),
			HaveLeft: fl&1 != 0, HaveAbove: fl&2 != 0, HaveAboveRight: fl&4 != 0, HaveBelowLeft: fl&8 != 0,
			UseFilterIntra: fl&16 != 0, EnableIntraEdgeFilter: fl&32 != 0, FilterType: int(fl>>6) & 1,
			Mode: int(data[5] % 14), Log2W: 2 + int(data[6]%5), Log2H: 2 + int(data[7]%5),
			BitDepth: bd, FilterIntraMode: int(data[8] % 6), AngleDelta: int(data[9]%8) - 3,
		}
		prm.MaxX = prm.X + int(data[10]%160)
		prm.MaxY = prm.Y + int(data[11]%160)
		seed := binary.LittleEndian.Uint32(data[12:16])
		r := splitmix{uint64(seed)}
		got := make([]uint16, stride*rows)
		maxV := 1<<bd - 1
		for i := range got {
			got[i] = uint16(r.n(maxV + 1))
		}
		var p Predictor
		valid := bd != 9 && prm.Mode <= 12 && prm.AngleDelta <= 3 && prm.FilterIntraMode < 5 &&
			prm.X+2*(1<<prm.Log2W) < stride && prm.Y+2*(1<<prm.Log2H) < rows
		if !valid {
			p.Predict(got, stride, &prm)
			return
		}
		want := append([]uint16(nil), got...)
		p.Predict(got, stride, &prm)
		refPredict(want, stride, &prm)
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%+v: sample (%d,%d) got %d want %d", prm, i%stride, i/stride, got[i], want[i])
			}
		}
	})
}

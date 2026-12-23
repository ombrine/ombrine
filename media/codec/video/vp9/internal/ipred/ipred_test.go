package ipred

import (
	"math/rand/v2"
	"testing"
)

const (
	tStride = 192
	tRows   = 160
)

func fillPlane(r *rand.Rand, p []int, maxV, dist int) {
	base := r.IntN(maxV + 1)
	for i := range p {
		switch dist {
		case 0:
			p[i] = r.IntN(maxV + 1)
		case 1:
			if r.IntN(2) == 0 {
				p[i] = 0
			} else {
				p[i] = maxV
			}
		default:
			base = min(max(base+r.IntN(9)-4, 0), maxV)
			p[i] = base
		}
	}
}

// randBlock draws a block that satisfies the decoder's invariants (the
// block starts inside the decoded area: X <= MaxX, Y <= MaxY).
func randBlock(r *rand.Rand, bd int) Block {
	tx := r.IntN(4)
	n := 4 << tx
	b := Block{
		TxSize: tx, Mode: r.IntN(10), BitDepth: bd,
		HaveLeft: r.IntN(3) != 0, HaveAbove: r.IntN(3) != 0, HaveAboveRight: r.IntN(2) == 0,
	}
	b.X = 4 * r.IntN((tStride-2*n-8)/4)
	b.Y = 4 * r.IntN((tRows-n-8)/4)
	if b.HaveLeft && b.X == 0 {
		b.X = 4
	}
	if b.HaveAbove && b.Y == 0 {
		b.Y = 4
	}
	// MaxX/MaxY: often inside the block or its above-right extension.
	switch r.IntN(3) {
	case 0:
		b.MaxX = b.X + r.IntN(2*n+4)
	case 1:
		b.MaxX = b.X + n - 1 + r.IntN(n+1)
	default:
		b.MaxX = tStride - 1
	}
	b.MaxX = min(b.MaxX, tStride-1)
	if r.IntN(2) == 0 {
		b.MaxY = b.Y + r.IntN(n+2)
	} else {
		b.MaxY = tRows - 1
	}
	return b
}

func runBlock[P Pixel](t *testing.T, r *rand.Rand, b Block) {
	maxV := 1<<b.BitDepth - 1
	plane := make([]int, tStride*tRows)
	fillPlane(r, plane, maxV, r.IntN(3))
	got := make([]P, len(plane))
	for i, v := range plane {
		got[i] = P(v)
	}
	refBuild(plane, tStride, &b)
	Predict(got, tStride, &b)
	for i := range plane {
		if int(got[i]) != plane[i] {
			t.Fatalf("block %+v: mismatch at (%d,%d): got %d want %d", b, i%tStride, i/tStride, got[i], plane[i])
		}
	}
}

func TestPredictMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	n := 10000
	if testing.Short() {
		n = 1000
	}
	for i := 0; i < n; i++ {
		runBlock[uint8](t, r, randBlock(r, 8))
		runBlock[uint16](t, r, randBlock(r, []int{8, 10, 12}[r.IntN(3)]))
	}
}

// TestAllCombinations covers every mode x size x availability on extreme
// and random content.
func TestAllCombinations(t *testing.T) {
	r := rand.New(rand.NewPCG(13, 14))
	for mode := 0; mode < 10; mode++ {
		for tx := 0; tx < 4; tx++ {
			for av := 0; av < 8; av++ {
				for _, bd := range []int{8, 10, 12} {
					b := randBlock(r, bd)
					b.Mode, b.TxSize = mode, tx
					b.HaveLeft, b.HaveAbove, b.HaveAboveRight = av&1 != 0, av&2 != 0, av&4 != 0
					b.X, b.Y = 64, 64
					b.MaxX, b.MaxY = tStride-1, tRows-1
					if bd == 8 {
						runBlock[uint8](t, r, b)
					}
					runBlock[uint16](t, r, b)
					b.MaxX, b.MaxY = 64+r.IntN(4<<tx), 64+r.IntN(4<<tx)
					runBlock[uint16](t, r, b)
				}
			}
		}
	}
}

func TestInvalidNoWrite(t *testing.T) {
	buf := make([]uint16, 64*64)
	for i := range buf {
		buf[i] = 0x7777
	}
	ok := Block{X: 8, Y: 8, TxSize: 1, Mode: TM_PRED, HaveLeft: true, HaveAbove: true, MaxX: 63, MaxY: 63, BitDepth: 10}
	bad := []func(b *Block){
		func(b *Block) { b.TxSize = 4 },
		func(b *Block) { b.TxSize = -1 },
		func(b *Block) { b.Mode = 10 },
		func(b *Block) { b.BitDepth = 9 },
		func(b *Block) { b.BitDepth = 16 },
		func(b *Block) { b.X = -1 },
		func(b *Block) { b.X = 57 },    // X+n > stride
		func(b *Block) { b.Y = 57 },    // past end
		func(b *Block) { b.X = 0 },     // HaveLeft at X=0
		func(b *Block) { b.Y = 0 },     // HaveAbove at Y=0
		func(b *Block) { b.MaxX = 64 }, // MaxX >= stride
		func(b *Block) { b.MaxX = -1 },
		func(b *Block) { b.MaxY = -1 },
		func(b *Block) { b.Y = 1 << 40 },
		func(b *Block) { b.MaxY = 1 << 40 },
	}
	for i, f := range bad {
		b := ok
		f(&b)
		Predict(buf, 64, &b)
		for j, v := range buf {
			if v != 0x7777 {
				t.Fatalf("bad case %d (%+v) wrote buf[%d]", i, b, j)
			}
		}
	}
	Predict(buf, 0, &ok)
	Predict(buf, -64, &ok)
	Predict(buf[:15*64+15], 64, &ok) // one sample short
	Predict[uint16](nil, 64, &ok)
	Predict(buf, 64, nil)
	b8 := make([]uint8, 64*64)
	Predict(b8, 64, &ok) // bd 10 with 8-bit samples
	for j := range buf {
		if buf[j] != 0x7777 || b8[j] != 0 {
			t.Fatalf("invalid call wrote %d", j)
		}
	}
	// X = 0 is fine for modes that do not read the left edge.
	v := ok
	v.X, v.Mode = 0, V_PRED
	buf[7*64] = 5
	Predict(buf, 64, &v)
	if buf[8*64] == 0x7777 {
		t.Fatal("valid V_PRED at X=0 did not write")
	}
}

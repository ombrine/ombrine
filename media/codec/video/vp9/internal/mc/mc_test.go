package mc

import (
	"math/rand/v2"
	"testing"
)

// fillPlane fills p with samples of one of several distributions: uniform,
// extremes (0 / max, which drive the 8-tap sums out of range so clipping
// matters), and smooth.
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
			base += r.IntN(9) - 4
			base = min(max(base, 0), maxV)
			p[i] = base
		}
	}
}

func toP[P Pixel](a []int) []P {
	out := make([]P, len(a))
	for i, v := range a {
		out[i] = P(v)
	}
	return out
}

type mcCase struct {
	w, h, mx, my, xs, ys, filter, bd int
	avg, scaled                      bool
}

var blockSizes = []int{1, 2, 4, 8, 16, 32, 64, 3, 6, 12}

func randCase(r *rand.Rand, highbd, scaled bool) mcCase {
	c := mcCase{
		w: blockSizes[r.IntN(len(blockSizes))], h: blockSizes[r.IntN(len(blockSizes))],
		mx: r.IntN(16), my: r.IntN(16), filter: r.IntN(4), avg: r.IntN(2) == 0, bd: 8,
		xs: 16, ys: 16, scaled: scaled,
	}
	if r.IntN(4) == 0 {
		c.mx = 0
	}
	if r.IntN(4) == 0 {
		c.my = 0
	}
	if highbd {
		c.bd = []int{8, 10, 12}[r.IntN(3)]
	}
	if scaled {
		steps := []int{16, 32, 8, 24, 20, 21, 27, 31, 12, 9, 1, 2, 5, 40, 64, 80}
		c.xs = steps[r.IntN(len(steps))]
		c.ys = steps[r.IntN(len(steps))]
	}
	return c
}

func runCase[P Pixel](t *testing.T, r *rand.Rand, c mcCase) {
	maxV := 1<<c.bd - 1
	stride := (((c.w-1)*c.xs + 15) >> 4) + 20
	rows := (((c.h-1)*c.ys + 15) >> 4) + 16
	ref := make([]int, stride*rows)
	fillPlane(r, ref, maxV, r.IntN(3))
	dst := make([]int, 80*70)
	fillPlane(r, dst, maxV, 0)
	refOff := 4*stride + 4 + r.IntN(8)
	dstOff := 80 + 3
	want := append([]int(nil), dst...)
	refPredict(ref, refOff, stride, want, dstOff, 80, c.filter, c.mx, c.xs, c.my, c.ys, c.w, c.h, c.avg, c.bd)
	got := toP[P](dst)
	if c.scaled {
		PredictScaled(got, dstOff, 80, toP[P](ref), refOff, stride, c.w, c.h, c.mx, c.xs, c.my, c.ys, c.filter, c.avg, c.bd)
	} else {
		Predict(got, dstOff, 80, toP[P](ref), refOff, stride, c.w, c.h, c.mx, c.my, c.filter, c.avg, c.bd)
	}
	for i := range want {
		if int(got[i]) != want[i] {
			t.Fatalf("case %+v: mismatch at dst[%d] (row %d col %d): got %d want %d",
				c, i, (i-dstOff)/80, (i-dstOff)%80, got[i], want[i])
		}
	}
}

func TestPredictMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	n := 4000
	if testing.Short() {
		n = 500
	}
	for i := 0; i < n; i++ {
		runCase[uint8](t, r, randCase(r, false, false))
		runCase[uint16](t, r, randCase(r, true, false))
	}
}

func TestPredictScaledMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	n := 3000
	if testing.Short() {
		n = 400
	}
	for i := 0; i < n; i++ {
		runCase[uint8](t, r, randCase(r, false, true))
		runCase[uint16](t, r, randCase(r, true, true))
	}
}

// TestExhaustivePhases covers every filter x phase pair x avg for a few
// block sizes on extreme inputs.
func TestExhaustivePhases(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	for filter := 0; filter < 4; filter++ {
		for mx := 0; mx < 16; mx++ {
			for my := 0; my < 16; my++ {
				for _, wh := range [][2]int{{4, 4}, {8, 2}, {64, 64}, {2, 8}} {
					c := mcCase{w: wh[0], h: wh[1], mx: mx, my: my, filter: filter, bd: 8, xs: 16, ys: 16, avg: r.IntN(2) == 0}
					runCase[uint8](t, r, c)
					c.bd = 12
					runCase[uint16](t, r, c)
				}
			}
		}
	}
}

func TestInvalidNoWrite(t *testing.T) {
	ref := make([]uint8, 100*100)
	for i := range ref {
		ref[i] = uint8(i)
	}
	dst := make([]uint8, 100*100)
	check := func(name string) {
		t.Helper()
		for i, v := range dst {
			if v != 0 {
				t.Fatalf("%s: wrote dst[%d]", name, i)
			}
		}
	}
	type args struct {
		dstOff, dstStride, refOff, refStride, w, h, mx, my, filter, bd int
	}
	bad := []args{
		{0, 100, 303, 100, 0, 4, 0, 0, 0, 8},
		{0, 100, 303, 100, 65, 4, 0, 0, 0, 8},
		{0, 100, 303, 100, 4, 4, 16, 0, 0, 8},
		{0, 100, 303, 100, 4, 4, 0, -1, 0, 8},
		{0, 100, 303, 100, 4, 4, 0, 0, 4, 8},
		{0, 100, 303, 100, 4, 4, 0, 0, 0, 10}, // 10-bit in uint8
		{0, 100, 303, 100, 4, 4, 0, 0, 0, 9},
		{0, 3, 303, 100, 4, 4, 0, 0, 0, 8},      // dst stride < w
		{-1, 100, 303, 100, 4, 4, 0, 0, 0, 8},   // negative offset
		{9997, 100, 303, 100, 4, 4, 0, 0, 0, 8}, // dst past end
		{0, 100, 2, 100, 4, 4, 1, 0, 0, 8},      // 3 left missing
		{0, 100, 102, 100, 4, 4, 0, 1, 0, 8},    // 3 above missing
		{0, 100, 9895, 100, 4, 4, 1, 0, 0, 8},   // right margin missing
		{0, 100, 9600 - 300, 100, 4, 4, 0, 1, 0, 8},
		{0, 100, 303, 0, 4, 4, 0, 0, 0, 8},
		{0, 100, 303, -100, 4, 4, 0, 0, 0, 8},
		{0, 1 << 40, 303, 100, 4, 4, 0, 0, 0, 8},
	}
	for i, a := range bad {
		Predict(dst, a.dstOff, a.dstStride, ref, a.refOff, a.refStride, a.w, a.h, a.mx, a.my, a.filter, true, a.bd)
		Predict(dst, a.dstOff, a.dstStride, ref, a.refOff, a.refStride, a.w, a.h, a.mx, a.my, a.filter, false, a.bd)
		check("Predict case " + string(rune('A'+i)))
	}
	badScaled := [][14]int{
		// dstOff, dstStride, refOff, refStride, w, h, x0, xs, y0, ys, filter, bd
		{0, 100, 303, 100, 4, 4, 0, 0, 0, 16, 0, 8},
		{0, 100, 303, 100, 4, 4, 0, 81, 0, 16, 0, 8},
		{0, 100, 303, 100, 4, 4, 16, 16, 0, 16, 0, 8},
		{0, 100, 303, 100, 4, 4, 0, 16, 0, -1, 0, 8},
		{0, 100, 303, 100, 64, 64, 0, 32, 0, 32, 0, 8}, // needs 130 rows
		{0, 100, 303, 100, 4, 4, 0, 16, 0, 16, 0, 16},
	}
	for _, a := range badScaled {
		PredictScaled(dst, a[0], a[1], ref, a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], a[10], false, a[11])
		check("PredictScaled")
	}
	// Valid control: must write.
	Predict(dst, 0, 100, ref, 303, 100, 4, 4, 3, 5, 0, false, 8)
	if dst[0] == 0 && dst[1] == 0 && dst[2] == 0 {
		t.Fatal("valid call did not write")
	}
}

// TestMinimalArea checks that Predict only needs the samples its passes
// read (exact-fit slices work, one sample less is rejected).
func TestMinimalArea(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	for i := 0; i < 500; i++ {
		w, h := 1+r.IntN(64), 1+r.IntN(64)
		mx, my, filter := r.IntN(16), r.IntN(16), r.IntN(4)
		if r.IntN(3) == 0 {
			mx = 0
		}
		if r.IntN(3) == 0 {
			my = 0
		}
		l, rr, tp, b := 0, 0, 0, 0
		if mx != 0 {
			l, rr = 3, 4
		}
		if my != 0 {
			tp, b = 3, 4
		}
		stride := w + l + rr + r.IntN(3)
		n := (h+tp+b-1)*stride + l + w + rr
		ref := make([]uint16, n)
		for j := range ref {
			ref[j] = uint16(r.IntN(256))
		}
		refOff := tp*stride + l
		dst := make([]uint16, w*h)
		Predict(dst, 0, w, ref, refOff, stride, w, h, mx, my, filter, false, 8)
		want := make([]int, w*h)
		refPredict(toInt(ref), refOff, stride, want, 0, w, filter, mx, 16, my, 16, w, h, false, 8)
		for j := range dst {
			if int(dst[j]) != want[j] {
				t.Fatalf("exact fit w=%d h=%d mx=%d my=%d: dst[%d]=%d want %d", w, h, mx, my, j, dst[j], want[j])
			}
		}
		for j := range dst {
			dst[j] = 0xffff
		}
		Predict(dst, 0, w, ref[:n-1], refOff, stride, w, h, mx, my, filter, false, 8)
		for _, v := range dst {
			if v != 0xffff {
				t.Fatalf("short slice accepted: w=%d h=%d mx=%d my=%d", w, h, mx, my)
			}
		}
	}
}

func toInt[P Pixel](a []P) []int {
	out := make([]int, len(a))
	for i, v := range a {
		out[i] = int(v)
	}
	return out
}

// TestSWARLaneRange checks the premise of the 8-bit SWAR path: every lane
// sum v of an 8-tap kernel over 8-bit inputs satisfies 0 <= v+64+16384 <=
// 65535, and bilinear sums stay below 65536 without bias.
func TestSWARLaneRange(t *testing.T) {
	for f := range kernels {
		for p, k := range kernels[f] {
			pos, neg := 0, 0
			for _, v := range k {
				if v > 0 {
					pos += int(v)
				} else {
					neg -= int(v)
				}
			}
			lo, hi := -255*neg+64+16384, 255*pos+64+16384
			if lo < 0 || hi > 65535 {
				t.Errorf("filter %d phase %d: lane range [%d, %d]", f, p, lo, hi)
			}
			if f == Bilinear && 255*pos+64 > 65535 {
				t.Errorf("bilinear phase %d overflows", p)
			}
		}
	}
}

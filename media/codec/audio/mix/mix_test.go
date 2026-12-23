package mix

import (
	"math"
	"testing"

	"browser/media/codec/audio"
)

const ep = float32(math.Sqrt2 / 2)

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-6 }

func TestMatrices(t *testing.T) {
	type coef struct {
		o, i int
		v    float32
	}
	cases := []struct {
		name        string
		inCh, outCh int
		inL, outL   audio.Layout
		nonzero     []coef
	}{
		{"mono->stereo", 1, 2, 0, 0, []coef{{0, 0, 1}, {1, 0, 1}}},
		{"stereo->mono", 2, 1, 0, 0, []coef{{0, 0, 0.5}, {0, 1, 0.5}}},
		// 5.1 (FL FR FC LFE SL SR) -> stereo.
		{"5.1->stereo", 6, 2, 0, 0, []coef{
			{0, 0, 1}, {0, 2, ep}, {0, 3, ep}, {0, 4, ep},
			{1, 1, 1}, {1, 2, ep}, {1, 3, ep}, {1, 5, ep},
		}},
		// 5.1 -> mono: L/R at 1/sqrt2 (not the stereo 1/2 rule), C, LFE, sides.
		{"5.1->mono", 6, 1, 0, 0, []coef{{0, 0, ep}, {0, 1, ep}, {0, 2, 1}, {0, 3, ep}, {0, 4, ep}, {0, 5, ep}}},
		// 5.1 back (FL FR FC LFE BL BR) -> 5.1 side: back copied to side.
		{"5.1back->5.1", 6, 6, audio.Layout5_1Back, audio.Layout5_1, []coef{
			{0, 0, 1}, {1, 1, 1}, {2, 2, 1}, {3, 3, 1}, {4, 4, 1}, {5, 5, 1},
		}},
		// 7.1 (FL FR FC LFE BL BR SL SR) -> 5.1: back folded into side.
		{"7.1->5.1", 8, 6, 0, 0, []coef{
			{0, 0, 1}, {1, 1, 1}, {2, 2, 1}, {3, 3, 1},
			{4, 4, ep}, {4, 6, 1}, {5, 5, ep}, {5, 7, 1},
		}},
		{"stereo->5.1", 2, 6, 0, 0, []coef{{0, 0, 1}, {1, 1, 1}}},
		{"mono->5.1", 1, 6, 0, 0, []coef{{2, 0, 1}}},
		// Quad (FL FR BL BR) -> stereo.
		{"quad->stereo", 4, 2, 0, 0, []coef{{0, 0, 1}, {0, 2, ep}, {1, 1, 1}, {1, 3, ep}}},
	}
	for _, tc := range cases {
		m := New(tc.inCh, tc.inL, tc.outCh, tc.outL)
		want := map[[2]int]float32{}
		for _, c := range tc.nonzero {
			want[[2]int{c.o, c.i}] = c.v
		}
		for o := 0; o < tc.outCh; o++ {
			for i := 0; i < tc.inCh; i++ {
				if got := m.Coefficient(o, i); !near(got, want[[2]int{o, i}]) {
					t.Errorf("%s: coef[%d][%d] = %v, want %v", tc.name, o, i, got, want[[2]int{o, i}])
				}
			}
		}
	}
}

func TestMixFastPaths(t *testing.T) {
	src := []float32{1, 2, 3, 4, 5, 6}
	if got := New(2, 0, 2, 0).Mix(nil, src); len(got) != 6 || got[5] != 6 {
		t.Errorf("identity: %v", got)
	}
	if got := New(2, 0, 1, 0).Mix(nil, src); len(got) != 3 || got[0] != 1.5 || got[2] != 5.5 {
		t.Errorf("stereo->mono: %v", got)
	}
	if got := New(1, 0, 2, 0).Mix(nil, []float32{1, 2}); len(got) != 4 || got[0] != 1 || got[1] != 1 || got[3] != 2 {
		t.Errorf("mono->stereo: %v", got)
	}
	got := New(2, 0, 6, 0).Mix(nil, []float32{1, 2})
	if len(got) != 6 || got[0] != 1 || got[1] != 2 || got[2] != 0 || got[5] != 0 {
		t.Errorf("stereo->5.1: %v", got)
	}
	// General path: 5.1 -> stereo.
	got = New(6, 0, 2, 0).Mix(nil, []float32{1, 0, 1, 0, 0, 0})
	if !near(got[0], 1+ep) || !near(got[1], ep) {
		t.Errorf("5.1->stereo: %v", got)
	}
	// Discrete fallback for >8 channels.
	m := New(10, 0, 2, 0)
	if got := m.Mix(nil, []float32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}); got[0] != 1 || got[1] != 2 {
		t.Errorf("discrete: %v", got)
	}
	if New(0, 0, 2, 0) != nil || New(2, 0, 33, 0) != nil {
		t.Error("invalid counts accepted")
	}
}

func BenchmarkMix51ToStereo(b *testing.B) {
	m := New(6, 0, 2, 0)
	src := make([]float32, 6*48000)
	dst := make([]float32, 0, 2*48000)
	for i := 0; i < b.N; i++ {
		dst = m.Mix(dst[:0], src)
	}
}

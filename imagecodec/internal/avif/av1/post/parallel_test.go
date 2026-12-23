package post

import (
	"fmt"
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// TestThreadsMatch checks that the parallel filters give exactly the
// serial result (and the literal reference).
func TestThreadsMatch(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	cases := []genOpts{
		{w: 333, h: 290, bitDepth: 8, subX: 1, subY: 1, lf: true, cdef: true, lr: true, inter: true, seg: true},
		{w: 300, h: 257, bitDepth: 10, subX: 1, subY: 0, lf: true, cdef: true, lr: true, inter: true, deltaLF: true},
		{w: 200, h: 330, bitDepth: 12, lf: true, cdef: true, lr: true},
		{w: 260, h: 200, upW: 390, bitDepth: 8, subX: 1, subY: 1, lf: true, cdef: true, lr: true},
		{w: 180, h: 300, bitDepth: 10, subX: 1, subY: 1, mono: true, cdef: true, lr: true, lrType: RESTORE_SGRPROJ},
	}
	for i, o := range cases {
		f := genFrame(rng, o)
		name := fmt.Sprintf("case%d", i)
		a := cloneFrame(f)
		pa, sa, err := Apply(a)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, th := range []int{2, 3, 8} {
			b := cloneFrame(f)
			b.Threads = th
			pb, sb, err := Apply(b)
			if err != nil {
				t.Fatalf("%s threads %d: %v", name, th, err)
			}
			for p := 0; p < f.NumPlanes; p++ {
				subX, subY := f.planeSub(p)
				w, h := round2(f.UpscaledWidth, subX), round2(f.FrameHeight, subY)
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						if pa[p][y*sa[p]+x] != pb[p][y*sb[p]+x] {
							t.Fatalf("%s threads %d: plane %d (%d,%d) differs", name, th, p, x, y)
						}
					}
				}
			}
		}
		if i < 2 {
			c := cloneFrame(f)
			c.Threads = 4
			compareWithRef(t, name, c)
		}
	}
}

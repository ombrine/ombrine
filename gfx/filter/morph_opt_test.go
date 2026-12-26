package filter

import (
	"image"
	"math/rand"
	"runtime"
	"testing"
)

// refMorphology is a straightforward O(w*h*rx*ry) reference for verifying
// Morphology produces bit-exact results across edge cases.
func refMorphology(src *image.RGBA, r image.Rectangle, op MorphOp, rx, ry int) *image.RGBA {
	if rx < 0 || ry < 0 || (rx == 0 && ry == 0) {
		return Copy(src, r)
	}
	rx, ry = min(rx, MaxMorphRadius), min(ry, MaxMorphRadius)
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	isMax := op == Dilate
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			var best [4]uint8
			if !isMax {
				best = [4]uint8{255, 255, 255, 255}
			}
			for dy := -ry; dy <= ry; dy++ {
				for dx := -rx; dx <= rx; dx++ {
					cr, cg, cb, ca := at(src, x+dx, y+dy, EdgeNone)
					px := [4]uint8{cr, cg, cb, ca}
					for c := 0; c < 4; c++ {
						if isMax == (px[c] > best[c]) {
							best[c] = px[c]
						}
					}
				}
			}
			di := dst.PixOffset(x, y)
			copy(dst.Pix[di:di+4], best[:])
		}
	}
	return dst
}

func TestMorphologyMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	src := image.NewRGBA(image.Rect(-5, -3, 75, 67))
	for i := range src.Pix {
		src.Pix[i] = uint8(rng.Intn(256))
	}
	cases := []struct {
		r      image.Rectangle
		op     MorphOp
		rx, ry int
	}{
		{image.Rect(-5, -3, 75, 67), Erode, 3, 2},
		{image.Rect(-5, -3, 75, 67), Dilate, 4, 5},
		{image.Rect(0, 0, 33, 29), Erode, 0, 3},
		{image.Rect(0, 0, 33, 29), Dilate, 5, 0},
		{image.Rect(-10, -10, 40, 40), Dilate, 1, 7},
		{image.Rect(10, 10, 11, 50), Erode, 2, 6},  // 1px wide
		{image.Rect(10, 10, 50, 11), Dilate, 6, 2}, // 1px tall
		{image.Rect(0, 0, 31, 37), Erode, 20, 20},  // radius > half size
		{image.Rect(0, 0, 1, 1), Dilate, 1, 1},     // 1x1
		{image.Rect(0, 0, 3, 4), Dilate, 1, 1},     // exact multiple / blockW=1 tail
		{image.Rect(0, 0, 4, 3), Erode, 1, 1},      // exact multiple / blockH=1 tail
		{image.Rect(0, 0, 17, 17), Dilate, 2, 2},   // crosses stripW=16 boundary
	}
	for _, tc := range cases {
		got := Morphology(src, tc.r, tc.op, tc.rx, tc.ry)
		want := refMorphology(src, tc.r, tc.op, tc.rx, tc.ry)
		if got.Rect != want.Rect {
			t.Fatalf("rect mismatch %v vs %v", got.Rect, want.Rect)
		}
		for i := range want.Pix {
			if got.Pix[i] != want.Pix[i] {
				t.Fatalf("op=%v rx=%d ry=%d r=%v byte %d: got %d want %d", tc.op, tc.rx, tc.ry, tc.r, i, got.Pix[i], want.Pix[i])
			}
		}
	}
	// Large image exercising parallel path: single-worker vs multi-worker bit-exact.
	big := image.NewRGBA(image.Rect(0, 0, 400, 300))
	for i := range big.Pix {
		big.Pix[i] = uint8(rng.Intn(256))
	}
	oldW := Workers
	defer func() { Workers = oldW }()
	Workers = 1
	seq := Morphology(big, big.Rect, Dilate, 5, 7)
	Workers = 4
	par := Morphology(big, big.Rect, Dilate, 5, 7)
	for i := range seq.Pix {
		if seq.Pix[i] != par.Pix[i] {
			t.Fatalf("parallel vs sequential mismatch at byte %d: %d vs %d", i, par.Pix[i], seq.Pix[i])
		}
	}
}

// TestMorphologyBoundedScratch verifies that thin-tall and wide-thin filter
// regions do not amplify temporary scratch allocations beyond dst + buf.
func TestMorphologyBoundedScratch(t *testing.T) {
	oldW := Workers
	defer func() { Workers = oldW }()
	Workers = 4

	measureBytes := func(r image.Rectangle, rx, ry int) uint64 {
		src := image.NewRGBA(image.Rect(0, 0, 4, 4))
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		out := Morphology(src, r, Dilate, rx, ry)
		runtime.ReadMemStats(&after)
		if out.Rect != r {
			t.Fatalf("unexpected rect %v != %v", out.Rect, r)
		}
		return after.TotalAlloc - before.TotalAlloc
	}

	// Thin-tall 1 x 200,000 (dst ~0.8 MiB, buf ~0.8 MiB).
	// Unbounded 16-pixel vertical L/R would allocate ~25.6 MiB.
	if got := measureBytes(image.Rect(0, 0, 1, 200000), 1, 1); got > 4<<20 {
		t.Errorf("thin-tall Morphology allocated %d bytes, want <= %d", got, 4<<20)
	}

	// Wide-thin 200,000 x 1 with ry=1 (bh=3, dst ~0.8 MiB, buf ~2.4 MiB).
	// Per-worker full-row f/L/R would allocate ~2.4 MiB * workers (~7-10 MiB extra).
	if got := measureBytes(image.Rect(0, 0, 200000, 1), 1, 1); got > 5<<20 {
		t.Errorf("wide-thin Morphology allocated %d bytes, want <= %d", got, 5<<20)
	}
}

func BenchmarkMorphologyLarge(b *testing.B) {
	r := image.Rect(0, 0, 640, 480)
	src := image.NewRGBA(r)
	for i := range src.Pix {
		src.Pix[i] = uint8(i * 37)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Morphology(src, r, Dilate, 6, 6)
	}
}

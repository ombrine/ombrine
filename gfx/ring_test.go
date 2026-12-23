package gfx

import (
	"image"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

func insetRing(r geom.Rect, t, rt, b, l float64) geom.Rect {
	return geom.Rect{Min: geom.Pt(r.Min.X+l, r.Min.Y+t), Max: geom.Pt(r.Max.X-rt, r.Max.Y-b)}
}

// FillRing paints what Fill of the two round rects with EvenOdd paints,
// within the rounding of antialiased coverage, for random rings (fractional
// positions, uneven widths, elliptical and zero radii), transforms, clips
// and alphas, in direct and deferred (parallel) mode.
func TestFillRingMatchesEvenOddFill(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	worst, diffs, fast := 0, 0, 0
	for iter := 0; iter < 400; iter++ {
		x, y := rng.Float64()*60-10, rng.Float64()*60-10
		w, h := 4+rng.Float64()*200, 4+rng.Float64()*150
		if rng.Intn(4) == 0 {
			x, y, w, h = float64(int(x)), float64(int(y)), float64(int(w)), float64(int(h))
		}
		outer := geom.RectXYWH(x, y, w, h)
		// widths of at least one device pixel: where the outer and inner
		// edges cross the same pixel row (zero or hairline widths), Fill
		// folds the summed areas (0.8 + 0.3 -> 0.9) while FillRing covers
		// the exact area (0.5); CSS borders are snapped to whole pixels
		bw := func() float64 {
			switch rng.Intn(4) {
			case 0:
				return 1
			case 1:
				return float64(1 + rng.Intn(6))
			}
			return 1 + rng.Float64()*11
		}
		bt, br, bb, bl := bw(), bw(), bw(), bw()
		inner := insetRing(outer, bt, br, bb, bl)
		var ro CornerRadii
		if rng.Intn(4) != 0 {
			for i := range ro {
				r := []float64{0, 3, 6, 6, 10.5, 40}[rng.Intn(6)]
				ro[i] = geom.Pt(r, r*(0.5+rng.Float64()))
			}
		}
		ri := ro
		// inner radii: outer minus the adjacent border widths (CSS)
		sub := func(v, d float64) float64 { return max(0, v-d) }
		ri[0] = geom.Pt(sub(ro[0].X, bl), sub(ro[0].Y, bt))
		ri[1] = geom.Pt(sub(ro[1].X, br), sub(ro[1].Y, bt))
		ri[2] = geom.Pt(sub(ro[2].X, br), sub(ro[2].Y, bb))
		ri[3] = geom.Pt(sub(ro[3].X, bl), sub(ro[3].Y, bb))
		s := []float64{1, 1, 1.25, 1.5, 2, 3}[rng.Intn(6)]
		m := geom.Translate(rng.Float64()*10, rng.Float64()*10).Mul(geom.Scale(s, s))
		clip := geom.RectXYWH(float64(rng.Intn(80)), float64(rng.Intn(80)), float64(20+rng.Intn(400)), float64(20+rng.Intn(400)))
		alpha := 1.0
		if rng.Intn(3) == 0 {
			alpha = rng.Float64()
		}
		paint := SolidRGBA(uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), []uint8{255, 255, 128}[rng.Intn(3)])
		bg := randPremulImage(rng, 500, 420)
		draw := func(ring bool, workers int) *image.RGBA {
			img := image.NewRGBA(bg.Rect)
			copy(img.Pix, bg.Pix)
			c := NewCanvas(img)
			c.BeginParallel(workers)
			c.ClipRect(clip)
			c.SetGlobalAlpha(alpha)
			c.SetTransform(m)
			if ring {
				c.FillRing(outer, ro, inner, ri, paint)
			} else {
				c.Fill(ringPath(outer, ro, inner, ri), EvenOdd, paint)
			}
			c.Flush()
			return img
		}
		want := draw(false, 1)
		c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		c.SetTransform(m)
		if _, ok := c.ringCoverage(ringPath(outer, ro, inner, ri), outer, ro, inner, ri); ok {
			fast++
		}
		for _, workers := range []int{1, 8} {
			got := draw(true, workers)
			for i := range want.Pix {
				d := int(want.Pix[i]) - int(got.Pix[i])
				if d < 0 {
					d = -d
				}
				if d > 0 {
					diffs++
				}
				worst = max(worst, d)
				if d > 2 {
					t.Fatalf("iter %d (workers %d, ctm %v, clip %v, outer %v widths %v %v %v %v radii %v): pixel (%d,%d) channel %d: %d vs %d",
						iter, workers, m, clip, outer, bt, br, bb, bl, ro, (i%want.Stride)/4, i/want.Stride, i%4, want.Pix[i], got.Pix[i])
				}
			}
		}
	}
	t.Logf("fast path %d/400, differing channels %d, worst %d", fast, diffs, worst)
	if fast < 200 {
		t.Errorf("fast path used for only %d of 400 rings", fast)
	}
}

func BenchmarkFillRing(b *testing.B) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 120))
	outer := geom.RectXYWH(10.5, 10, 232, 62.3)
	inner := insetRing(outer, 1, 1, 1, 1)
	ro, ri := UniformRadii(6), UniformRadii(5)
	paint := SolidRGBA(0xdd, 0xdd, 0xdd, 255)
	for _, mode := range []string{"evenodd", "ring"} {
		b.Run(mode, func(b *testing.B) {
			c := NewCanvas(img)
			for range b.N {
				if mode == "ring" {
					c.FillRing(outer, ro, inner, ri, paint)
				} else {
					c.Fill(ringPath(outer, ro, inner, ri), EvenOdd, paint)
				}
			}
		})
	}
}

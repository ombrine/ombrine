package filter

import (
	"image"
	"image/color"
	"testing"
	"time"
)

// blurTestImage is a w×h image with hard-edged opaque and translucent
// rectangles (premultiplied) on transparency.
func blurTestImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill := func(r image.Rectangle, c color.RGBA) {
		r = r.Intersect(img.Rect)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	fill(image.Rect(w/8, h/8, w/2, h/2), color.RGBA{200, 30, 30, 255})
	fill(image.Rect(w/3, h/3, w*7/8, h*5/6), color.RGBA{0, 60, 100, 128})
	fill(image.Rect(0, h*3/4, w, h), color.RGBA{10, 200, 10, 255})
	return img
}

// Large deviations are blurred at a reduced resolution: the result stays
// within a few levels of the full-resolution blur, alpha bounds colour,
// and it is much cheaper.
func TestBlurDownMatchesFull(t *testing.T) {
	src := blurTestImage(300, 400)
	for _, edge := range []EdgeMode{EdgeNone, EdgeDuplicate} {
		for _, sigma := range []float64{32, 60, 160, 400} {
			px, py := makePlan(sigma), makePlan(sigma)
			m := px.margin
			r := image.Rect(-m/2, -m/3, 300+m/2, 400+m/4)
			t0 := time.Now()
			got := GaussianBlur(src, r, sigma, sigma, edge)
			tDown := time.Since(t0)
			t0 = time.Now()
			want := gaussianBlur(src, r, px, py, edge)
			tFull := time.Since(t0)
			if got.Rect != r || want.Rect != r {
				t.Fatalf("sigma %v: rects %v %v, want %v", sigma, got.Rect, want.Rect, r)
			}
			worst := 0
			var sumG, sumW int64
			for i := range got.Pix {
				d := int(got.Pix[i]) - int(want.Pix[i])
				worst = max(worst, d, -d)
				if i%4 == 3 {
					sumG += int64(got.Pix[i])
					sumW += int64(want.Pix[i])
					if got.Pix[i-1] > got.Pix[i] || got.Pix[i-2] > got.Pix[i] || got.Pix[i-3] > got.Pix[i] {
						t.Fatalf("sigma %v: not premultiplied at %d", sigma, i/4)
					}
				}
			}
			t.Logf("edge %d sigma %v: worst channel difference %d, alpha mass %d vs %d, %v vs %v full", edge, sigma, worst, sumG, sumW, tDown, tFull)
			if worst > 4 {
				t.Errorf("edge %d sigma %v: differs from the full blur by %d levels", edge, sigma, worst)
			}
			if d := sumG - sumW; d > sumW/33 || -d > sumW/33 { // (faint tails round differently over large areas)
				t.Errorf("edge %d sigma %v: alpha mass %d, want %d", edge, sigma, sumG, sumW)
			}
		}
	}
	// small deviations keep the full-resolution path
	if blurDown(src, src.Rect, 20, 20, makePlan(20), makePlan(20), EdgeNone) != nil {
		t.Error("sigma 20 downsampled")
	}
	// one axis only
	got := GaussianBlur(src, src.Rect, 100, 0, EdgeNone)
	want := gaussianBlur(src, src.Rect, makePlan(100), makePlan(0), EdgeNone)
	for i := range got.Pix {
		if d := int(got.Pix[i]) - int(want.Pix[i]); d > 4 || d < -4 {
			t.Fatalf("horizontal blur differs by %d at %d", d, i/4)
		}
	}
}

func BenchmarkBlurLarge(b *testing.B) {
	src := blurTestImage(300, 400)
	m := makePlan(160).margin
	r := image.Rect(-m, -m, 300+m, 400+m)
	for i := 0; i < b.N; i++ {
		GaussianBlur(src, r, 160, 160, EdgeNone)
	}
}

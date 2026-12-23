package filter

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

// TestParallelBlurMatches checks that split blurs equal sequential ones.
func TestParallelBlurMatches(t *testing.T) {
	old := Workers
	defer func() { Workers = old }()
	rng := rand.New(rand.NewSource(1))
	for _, sigma := range []float64{0.8, 1.7, 3, 11.5, 40} {
		a := image.NewAlpha(image.Rect(-3, 5, 517, 333))
		rng.Read(a.Pix)
		b := image.NewAlpha(a.Rect)
		copy(b.Pix, a.Pix)
		Workers = 1
		BlurAlpha(a, sigma)
		Workers = 7
		BlurAlpha(b, sigma)
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Fatalf("BlurAlpha sigma %v differs", sigma)
		}
		src := image.NewRGBA(image.Rect(0, 0, 300, 260))
		rng.Read(src.Pix)
		for i := 0; i < len(src.Pix); i += 4 {
			for k := 0; k < 3; k++ {
				src.Pix[i+k] = min(src.Pix[i+k], src.Pix[i+3])
			}
		}
		Workers = 1
		g1 := GaussianBlur(src, src.Rect, sigma, sigma/2, EdgeNone)
		Workers = 5
		g2 := GaussianBlur(src, src.Rect, sigma, sigma/2, EdgeNone)
		if !bytes.Equal(g1.Pix, g2.Pix) {
			t.Fatalf("GaussianBlur sigma %v differs", sigma)
		}
	}
}

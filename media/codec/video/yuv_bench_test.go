package video

import (
	"image"
	"math/rand"
	"testing"
)

// Run with -cpu 1,8 to see single-thread and parallel timings
// (DefaultThreads follows GOMAXPROCS).

func benchFrame(w, h, bd, sx, sy int) *Frame {
	rng := rand.New(rand.NewSource(7))
	return newFrame(frameSpec{w: w, h: h, bd: bd, sx: sx, sy: sy, ypad: 64, cpad: 32, matrix: 1}, smoothFill(rng, bd))
}

func benchToRGBA(b *testing.B, w, h, bd, sx, sy int) {
	f := benchFrame(w, h, bd, sx, sy)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	b.SetBytes(int64(w * h * 4))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ToRGBA(img, f)
	}
}

func benchScaled(b *testing.B, w, h, bd, dw, dh int) {
	f := benchFrame(w, h, bd, 1, 1)
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	b.SetBytes(int64(dw * dh * 4))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ToRGBAScaled(img, img.Rect, f)
	}
}

func BenchmarkToRGBA1080p420(b *testing.B)    { benchToRGBA(b, 1920, 1080, 8, 1, 1) }
func BenchmarkToRGBA1080p420b10(b *testing.B) { benchToRGBA(b, 1920, 1080, 10, 1, 1) }
func BenchmarkToRGBA1080p444(b *testing.B)    { benchToRGBA(b, 1920, 1080, 8, 0, 0) }
func BenchmarkToRGBA720p420(b *testing.B)     { benchToRGBA(b, 1280, 720, 8, 1, 1) }
func BenchmarkScaled1080pTo720p(b *testing.B) { benchScaled(b, 1920, 1080, 8, 1280, 720) }
func BenchmarkScaled1080pTo720pb10(b *testing.B) {
	benchScaled(b, 1920, 1080, 10, 1280, 720)
}
func BenchmarkScaled720pTo1080p(b *testing.B) { benchScaled(b, 1280, 720, 8, 1920, 1080) }
func BenchmarkScaled1080pTo360p(b *testing.B) { benchScaled(b, 1920, 1080, 8, 640, 360) }
func BenchmarkScaled1080pTo1440p(b *testing.B) {
	benchScaled(b, 1920, 1080, 8, 2560, 1440)
}

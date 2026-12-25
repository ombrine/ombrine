package filter

import (
	"image"
	"runtime"
	"testing"
)

// blurDown must clamp sdx/sdy to MaxStdDev before dividing by fx/fy.
func TestSec4BlurDownClampsHugeStdDev(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = GaussianBlur(src, src.Bounds(), 100000, 100000, EdgeNone)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("GaussianBlur(256x256, stdDev=100000) allocated %d MiB", allocMiB)
	if allocMiB > 8 {
		t.Errorf("GaussianBlur allocated %d MiB (> 8 MiB) for unclamped stdDev in blurDown", allocMiB)
	}
}

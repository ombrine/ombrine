package text

import (
	"image"
	"runtime"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

// A deferred canvas must not retain unbounded memory for large text runs
// (each run records its own glyph path or mask): the recording is bounded
// in bytes.
func TestDeferredTextRecordingMemory(t *testing.T) {
	f := goOnlyDB().Match([]string{"Go"}, 400, StyleNormal, 100)
	run := Shape(f, 200, "MMMMMMMMMM", ShapeOptions{})
	const n = 400
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	c := gfx.NewCanvas(img)
	c.BeginParallel(8)
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	for i := 0; i < n; i++ {
		DrawText(c, run, geom.Pt(float64(i%7), 300+float64(i%500)), gfx.SolidRGBA(0, 0, 0, 255))
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	grow := (int64(m1.HeapAlloc) - int64(m0.HeapAlloc)) >> 20
	c.Flush()
	runtime.KeepAlive(c)
	if grow > 48 {
		t.Errorf("live heap grew by %d MiB recording %d text runs", grow, n)
	}
}

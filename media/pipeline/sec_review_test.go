package pipeline

import (
	"sync/atomic"
	"testing"
	"time"

	"browser/media/codec/video"
)

// TestSecPipelineStretchExtremeRateNoOOM verifies SetRate clamps extreme tiny
// rates and stretch bounds its output allocation so rate=1e-9 cannot trigger
// a multi-terabyte allocation panic.
func TestSecPipelineStretchExtremeRateNoOOM(t *testing.T) {
	in := make([]float32, 200)
	out := stretch(in, 2, 1e-9)
	// Clamped to min rate 0.0625 => at most 16x expansion (3200 samples).
	if len(out) > 16*len(in)+16 {
		t.Fatalf("stretch(len=%d, rate=1e-9) returned %d samples (unbounded expansion)", len(in), len(out))
	}
	p := New(Config{})
	defer p.Close()
	p.SetRate(1e-9)
	p.mu.Lock()
	r := p.rate
	p.mu.Unlock()
	if r > 0 && r < 0.0625 {
		t.Fatalf("SetRate(1e-9) stored unclamped rate %g (want >= 0.0625)", r)
	}
}

// TestSecPipelineSurfacePacerCurrentFrameRace verifies that advanceSurfaceLocked
// (running on the surfacePacer goroutine) does not Release a CPU video.Frame's
// planes while CurrentFrame is concurrently reading them without p.mu.
func TestSecPipelineSurfacePacerCurrentFrameRace(t *testing.T) {
	p := New(Config{})
	defer p.Close()

	// Build a CPU frame whose Release() mutates its Y plane (simulating
	// decoder pool reuse immediately overwriting the released buffer).
	const w, h = 64, 64
	yPlane := make([]byte, w*h)
	uPlane := make([]byte, (w/2)*(h/2))
	vPlane := make([]byte, (w/2)*(h/2))
	var released atomic.Bool
	cpuFrame := &video.Frame{
		Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: yPlane, U: uPlane, V: vPlane, YStride: w, UVStride: w / 2,
	}
	cpuFrame.SetRelease(func() {
		released.Store(true)
		for i := range yPlane {
			yPlane[i] = 0x55 // pool reuse overwrites Y plane
		}
	})

	surfFrame := &video.Frame{
		Width: w, Height: h, SurfaceFrame: 1,
	}
	surfFrame.SetPresenter(func(bool, time.Duration) {})

	p.mu.Lock()
	p.shown = &Frame{PTS: 0, yuv: cpuFrame}
	p.v = &vtrack{
		queue: []*vframe{{pts: 0, yuv: surfFrame}},
		ready: true,
	}
	p.shownSeek = 1 // force fresh=true so advanceSurfaceLocked pops immediately
	p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		p.mu.Lock()
		acts, _, _ := p.advanceSurfaceLocked(0)
		p.mu.Unlock()
		execSurfActions(acts)
	}()

	// Concurrently read CurrentFrame while surfacePacer replaces p.shown.
	_ = p.CurrentFrame()
	<-done

	p.mu.Lock()
	p.v = nil
	p.mu.Unlock()

	if !released.Load() {
		t.Fatalf("old CPU frame was never released after surface replacement")
	}
}

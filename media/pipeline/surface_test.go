package pipeline

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

const testSurfaceCodec = "x-test-surface"

type surfPresentEvent struct {
	pts    time.Duration
	render bool
	delay  time.Duration
}

type fakeSurfaceDecoder struct {
	mu       sync.Mutex
	layerID  uint32
	nextID   uint64
	switches []uint32
	events   []surfPresentEvent
	rendered atomic.Int32
}

var (
	fakeSurfRegOnce sync.Once
	fakeSurfMu      sync.Mutex
	fakeSurfLast    *fakeSurfaceDecoder
)

func registerFakeSurfaceCodec() {
	fakeSurfRegOnce.Do(func() {
		video.Register(testSurfaceCodec, func() video.Decoder {
			d := &fakeSurfaceDecoder{}
			fakeSurfMu.Lock()
			fakeSurfLast = d
			fakeSurfMu.Unlock()
			return d
		})
	})
}

func (d *fakeSurfaceDecoder) SetOptions(opts video.Options) {
	d.mu.Lock()
	d.layerID = opts.SurfaceLayer
	d.mu.Unlock()
}

func (d *fakeSurfaceDecoder) Configure([]byte, int, int) error { return nil }
func (d *fakeSurfaceDecoder) Flush() []*video.Frame            { return nil }
func (d *fakeSurfaceDecoder) Close()                           {}

func (d *fakeSurfaceDecoder) SetSurfaceLayer(layerID uint32) bool {
	d.mu.Lock()
	d.layerID = layerID
	d.switches = append(d.switches, layerID)
	d.mu.Unlock()
	return true
}

func (d *fakeSurfaceDecoder) Decode(s media.Sample) ([]*video.Frame, error) {
	d.mu.Lock()
	lid := d.layerID
	d.nextID++
	fid := d.nextID
	d.mu.Unlock()
	if lid != 0 {
		f := &video.Frame{
			Width:        320,
			Height:       180,
			PTS:          s.PTS,
			Duration:     s.Duration,
			SurfaceFrame: fid,
		}
		pts := s.PTS
		f.SetPresenter(func(render bool, delay time.Duration) {
			d.mu.Lock()
			d.events = append(d.events, surfPresentEvent{pts: pts, render: render, delay: delay})
			d.mu.Unlock()
			if render {
				d.rendered.Add(1)
			}
		})
		return []*video.Frame{f}, nil
	}
	return []*video.Frame{{
		Width:        320,
		Height:       180,
		BitDepth:     8,
		ChromaShiftX: 1,
		ChromaShiftY: 1,
		Y:            make([]byte, 320*180),
		U:            make([]byte, 160*90),
		V:            make([]byte, 160*90),
		YStride:      320,
		UVStride:     160,
		PTS:          s.PTS,
		Duration:     s.Duration,
	}}, nil
}

type sliceVideoReader struct {
	mu      sync.Mutex
	samples []media.Sample
	pos     int
}

func (r *sliceVideoReader) Next() (media.Sample, *media.Track, media.ReadStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pos >= len(r.samples) {
		return media.Sample{}, nil, media.ReadEOF
	}
	s := r.samples[r.pos]
	r.pos++
	return s, nil, media.ReadOK
}

func (r *sliceVideoReader) Seek(t time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pos = 0
	for i, s := range r.samples {
		if s.PTS >= t {
			r.pos = i
			return
		}
	}
	r.pos = len(r.samples)
}

func (r *sliceVideoReader) SetWake(func()) {}
func (r *sliceVideoReader) Close()         {}

func makeTestSamples(n int, step time.Duration) []media.Sample {
	out := make([]media.Sample, n)
	for i := range out {
		out[i] = media.Sample{
			PTS:      time.Duration(i) * step,
			Duration: step,
			Key:      i%5 == 0,
			Data:     []byte{1, 2, 3, 4},
		}
	}
	return out
}

func TestSurfaceLayerSwitchAndLookahead(t *testing.T) {
	registerFakeSurfaceCodec()
	clk := &vclock{t: time.Unix(2000, 0)}
	p := New(Config{Now: clk.Now})
	t.Cleanup(p.Close)

	p.SetSurfaceLayer(7)
	samples := makeTestSamples(20, 20*time.Millisecond)
	vr := &sliceVideoReader{samples: samples}
	vt := &media.Track{Kind: media.KindVideo, Codec: testSurfaceCodec, Width: 320, Height: 180}
	p.Attach(vr, vt, nil, nil, 400*time.Millisecond)

	st := waitState(t, p, "surface ready", func(s State) bool {
		return s.Ready == HaveEnoughData && s.SurfaceLayer == 7
	})
	if st.SurfaceLayer != 7 {
		t.Fatalf("SurfaceLayer = %d, want 7", st.SurfaceLayer)
	}
	if id, active := p.HardwareLayer(); !active || id != 7 {
		t.Fatalf("HardwareLayer() = (%d, %v), want (7, true)", id, active)
	}
	p.Play()
	clk.Add(30 * time.Millisecond)
	st = p.Update()
	if st.Waiting || st.Ready != HaveEnoughData {
		t.Fatalf("spurious underflow in surface mode: %+v", st)
	}

	fakeSurfMu.Lock()
	dec := fakeSurfLast
	fakeSurfMu.Unlock()
	if dec == nil || dec.rendered.Load() < 2 {
		t.Fatalf("expected surface frames presented, got %v", dec)
	}

	// Switch back to software mode (e.g. canvas pixel readback).
	p.SetSurfaceLayer(0)
	st = waitState(t, p, "software fallback", func(s State) bool {
		return s.SurfaceLayer == 0 && p.CurrentFrame() != nil && p.CurrentFrame().Img != nil
	})
	if id, active := p.HardwareLayer(); active || id != 0 {
		t.Fatalf("after fallback HardwareLayer() = (%d, %v), want (0, false)", id, active)
	}
}

func TestSurfacePacerAutonomousPresentation(t *testing.T) {
	registerFakeSurfaceCodec()
	// Real clock (Now == nil) activates the autonomous surfacePacer goroutine.
	p := New(Config{})
	t.Cleanup(p.Close)

	p.SetSurfaceLayer(3)
	samples := makeTestSamples(12, 15*time.Millisecond)
	vr := &sliceVideoReader{samples: samples}
	vt := &media.Track{Kind: media.KindVideo, Codec: testSurfaceCodec, Width: 320, Height: 180}
	p.Attach(vr, vt, nil, nil, 180*time.Millisecond)

	waitState(t, p, "surface preroll", func(s State) bool {
		return s.Ready == HaveEnoughData && s.SurfaceLayer == 3
	})
	p.Play()
	p.Update() // starts the clock once

	fakeSurfMu.Lock()
	dec := fakeSurfLast
	fakeSurfMu.Unlock()

	// Do NOT call p.Update() while playback runs: surfacePacer must
	// present frames autonomously even if the page event loop is busy.
	deadline := time.Now().Add(2 * time.Second)
	for dec.rendered.Load() < 8 {
		if time.Now().After(deadline) {
			t.Fatalf("surfacePacer only presented %d frames without Update()", dec.rendered.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (p *Player) pacerRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pacerStarted
}

func waitPacer(t *testing.T, p *Player, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for p.pacerRunning() != want {
		if time.Now().After(deadline) {
			t.Fatalf("surfacePacer running = %v, want %v", !want, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// The pacer exits once the layer is dropped, starts again for a new
// layer, and is gone after Close.
func TestSurfacePacerLifecycle(t *testing.T) {
	registerFakeSurfaceCodec()
	p := New(Config{}) // real clock
	closed := false
	t.Cleanup(func() {
		if !closed {
			p.Close()
		}
	})

	p.SetSurfaceLayer(3)
	samples := makeTestSamples(100, 20*time.Millisecond)
	vr := &sliceVideoReader{samples: samples}
	vt := &media.Track{Kind: media.KindVideo, Codec: testSurfaceCodec, Width: 320, Height: 180}
	p.Attach(vr, vt, nil, nil, 2*time.Second)
	waitState(t, p, "surface frame (paused)", func(s State) bool {
		return s.Ready == HaveEnoughData && s.SurfaceLayer == 3
	})
	waitPacer(t, p, true)
	if p.HasSoftwareFrame() {
		t.Fatal("HasSoftwareFrame with a Surface frame shown")
	}

	p.SetSurfaceLayer(0)
	if p.HasSoftwareFrame() {
		t.Fatal("HasSoftwareFrame before the first CPU frame")
	}
	waitState(t, p, "software frame", func(s State) bool {
		return s.SurfaceLayer == 0 && p.HasSoftwareFrame()
	})
	waitPacer(t, p, false)
	if f := p.CurrentFrame(); f == nil || f.Img == nil {
		t.Fatal("no pixels after the switch back")
	}

	p.SetSurfaceLayer(5)
	waitState(t, p, "surface frame on the new layer", func(s State) bool {
		return s.SurfaceLayer == 5
	})
	waitPacer(t, p, true)

	p.Close()
	closed = true
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("player goroutines (surfacePacer) still running after Close")
	}
}

// A virtual clock never starts the pacer: Update presents.
func TestSurfaceNoPacerVirtualClock(t *testing.T) {
	registerFakeSurfaceCodec()
	clk := &vclock{t: time.Unix(2000, 0)}
	p := New(Config{Now: clk.Now})
	t.Cleanup(p.Close)
	p.SetSurfaceLayer(2)
	vr := &sliceVideoReader{samples: makeTestSamples(20, 20*time.Millisecond)}
	vt := &media.Track{Kind: media.KindVideo, Codec: testSurfaceCodec, Width: 320, Height: 180}
	p.Attach(vr, vt, nil, nil, 400*time.Millisecond)
	waitState(t, p, "surface frame", func(s State) bool { return s.SurfaceLayer == 2 })
	if p.pacerRunning() {
		t.Fatal("surfacePacer started on a virtual clock")
	}
}

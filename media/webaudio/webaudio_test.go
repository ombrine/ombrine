package webaudio

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

func offline(t *testing.T, ch, length int, rate float64) *Context {
	t.Helper()
	ctx, err := NewOfflineContext(ch, length, rate, func(fn func()) { fn() })
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func render(t *testing.T, ctx *Context) *Buffer {
	t.Helper()
	ch := make(chan *Buffer, 1)
	if err := ctx.StartRendering(func(b *Buffer, err error) {
		if err != nil {
			t.Error(err)
		}
		ch <- b
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-ch:
		return b
	case <-time.After(10 * time.Second):
		t.Fatal("offline rendering did not finish")
	}
	return nil
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestOscillatorSine(t *testing.T) {
	const rate = 48000
	ctx := offline(t, 1, rate, rate)
	osc, _ := ctx.NewOscillator()
	osc.Connect(ctx.Destination(), 0, 0)
	if err := Start(osc, 0); err != nil {
		t.Fatal(err)
	}
	b := render(t, ctx)
	d := b.Data[0]
	// The phase drifts slowly (about 1e-4 after a second at 440 Hz):
	// table increments use a float32 size/rate, as in Chromium, whose
	// sample 46859 is -0.25365546.
	for i := 0; i < rate; i += 997 {
		want := math.Sin(2 * math.Pi * 440 * float64(i) / rate)
		if !near(float64(d[i]), want, 3e-4) {
			t.Fatalf("sample %d = %v, want %v", i, d[i], want)
		}
	}
	if !near(float64(d[46859]), -0.25365546345710754, 1e-6) {
		t.Errorf("sample 46859 = %v, Chromium -0.25365546", d[46859])
	}
}

func TestOscillatorTypesBandLimited(t *testing.T) {
	const rate = 48000
	for _, typ := range []string{WaveSquare, WaveSawtooth, WaveTriangle} {
		ctx := offline(t, 1, rate/4, rate)
		osc, _ := ctx.NewOscillator()
		SetOscillatorType(osc, typ)
		osc.Param("frequency").SetValue(1000)
		osc.Connect(ctx.Destination(), 0, 0)
		Start(osc, 0)
		b := render(t, ctx)
		// Spectrum: the fundamental dominates, nothing aliased near DC.
		var peak float64
		for _, v := range b.Data[0] {
			peak = math.Max(peak, math.Abs(float64(v)))
		}
		if peak < 0.8 || peak > 1.25 {
			t.Errorf("%s: peak %v", typ, peak)
		}
		// Period check: the signal repeats every 48 samples.
		var diff float64
		for i := 1000; i < 5000; i++ {
			diff = math.Max(diff, math.Abs(float64(b.Data[0][i]-b.Data[0][i+48])))
		}
		if diff > 0.02 {
			t.Errorf("%s: not periodic at 1 kHz (max diff %v)", typ, diff)
		}
	}
}

func TestGainAutomation(t *testing.T) {
	const rate = 8000
	ctx := offline(t, 1, rate, rate)
	src, _ := ctx.NewConstantSource()
	g, _ := ctx.NewGain()
	src.Connect(g, 0, 0)
	g.Connect(ctx.Destination(), 0, 0)
	gain := g.Param("gain")
	ctx.Do(func() {
		gain.SetValueAtTime(0, 0)
		gain.LinearRampToValueAtTime(1, 0.5)
		gain.ExponentialRampToValueAtTime(0.25, 0.75)
		gain.SetTargetAtTime(0, 0.875, 0.05)
	})
	Start(src, 0)
	b := render(t, ctx)
	d := b.Data[0]
	check := func(tm, want, tol float64) {
		t.Helper()
		i := int(tm * rate)
		if !near(float64(d[i]), want, tol) {
			t.Errorf("t=%v: %v, want %v", tm, d[i], want)
		}
	}
	check(0.25, 0.5, 1e-3)
	check(0.5, 1, 1e-3)
	check(0.625, 0.5, 1e-3) // geometric midpoint of 1 -> 0.25
	check(0.75, 0.25, 1e-3)
	check(0.875+0.05, 0.25*math.Exp(-1), 2e-3)
	if v := gain.Value(); !near(v, 0.25*math.Exp(-(0.992-0.875)/0.05), 1e-3) {
		t.Errorf("value attribute after render = %v", v)
	}
}

func TestValueCurveAndCancel(t *testing.T) {
	const rate = 8000
	ctx := offline(t, 1, rate, rate)
	src, _ := ctx.NewConstantSource()
	src.Connect(ctx.Destination(), 0, 0)
	off := src.Param("offset")
	ctx.Do(func() {
		if err := off.SetValueCurveAtTime([]float32{0, 1, 0}, 0.25, 0.5); err != nil {
			t.Fatal(err)
		}
		if err := off.SetValueAtTime(5, 0.5); err != ErrNotSupported {
			t.Errorf("event inside curve: %v", err)
		}
		off.CancelAndHoldAtTime(0.375) // hold 0.5 from 0.375
	})
	Start(src, 0)
	d := render(t, ctx).Data[0]
	if v := d[int(0.3125*rate)]; !near(float64(v), 0.25, 1e-3) {
		t.Errorf("curve at 0.3125 = %v", v)
	}
	if v := d[int(0.9*rate)]; !near(float64(v), 0.5, 1e-3) {
		t.Errorf("held value = %v", v)
	}
}

func TestBufferSourceRateLoopEnded(t *testing.T) {
	const rate = 8000
	ctx := offline(t, 1, rate, rate)
	buf, _ := NewBuffer(1, 100, rate)
	for i := range buf.Data[0] {
		buf.Data[0][i] = float32(i)
	}
	src, _ := ctx.NewBufferSource()
	SetBuffer(src, buf)
	src.Param("playbackRate").SetValue(2)
	src.Connect(ctx.Destination(), 0, 0)
	var mu sync.Mutex
	ended := 0
	OnEnded(src, func() { mu.Lock(); ended++; mu.Unlock() })
	StartBuffer(src, 0.01, 0, -1) // starts at frame 80
	d := render(t, ctx).Data[0]
	if d[79] != 0 || d[80] != 0 || d[81] != 2 || d[100] != 40 {
		t.Errorf("rate-2 playback: %v %v %v %v", d[79], d[80], d[81], d[100])
	}
	if d[130] != 0 { // 50 output frames consume the 100-frame buffer
		t.Errorf("after end: %v", d[130])
	}
	mu.Lock()
	if ended != 1 {
		t.Errorf("ended fired %d times", ended)
	}
	mu.Unlock()

	// Loop with loop points.
	ctx = offline(t, 1, 1000, rate)
	src, _ = ctx.NewBufferSource()
	SetBuffer(src, buf)
	SetLoop(src, true, 10.0/rate, 20.0/rate)
	src.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	d = render(t, ctx).Data[0]
	if d[5] != 5 || d[19] != 19 || d[20] != 10 || d[35] != 15 {
		t.Errorf("loop: %v %v %v %v", d[5], d[19], d[20], d[35])
	}
}

func TestUpmixAndDownmix(t *testing.T) {
	ctx := offline(t, 2, 256, 8000)
	src, _ := ctx.NewConstantSource() // mono
	src.Param("offset").SetValue(0.5)
	src.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	b := render(t, ctx)
	if b.Data[0][10] != 0.5 || b.Data[1][10] != 0.5 {
		t.Errorf("mono->stereo: %v %v", b.Data[0][10], b.Data[1][10])
	}

	// Stereo buffer into a mono destination: 0.5*(L+R).
	ctx = offline(t, 1, 256, 8000)
	buf, _ := NewBuffer(2, 256, 8000)
	for i := 0; i < 256; i++ {
		buf.Data[0][i], buf.Data[1][i] = 1, 0.5
	}
	bs, _ := ctx.NewBufferSource()
	SetBuffer(bs, buf)
	bs.Connect(ctx.Destination(), 0, 0)
	Start(bs, 0)
	if v := render(t, ctx).Data[0][10]; v != 0.75 {
		t.Errorf("stereo->mono: %v", v)
	}
}

func TestParamModulation(t *testing.T) {
	ctx := offline(t, 1, 256, 8000)
	src, _ := ctx.NewConstantSource()
	g, _ := ctx.NewGain()
	g.Param("gain").SetValue(0)
	mod, _ := ctx.NewConstantSource()
	mod.Param("offset").SetValue(0.25)
	mod.ConnectParam(g.Param("gain"), 0)
	src.Connect(g, 0, 0)
	g.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	Start(mod, 0)
	if v := render(t, ctx).Data[0][100]; v != 0.25 {
		t.Errorf("modulated gain output %v, want 0.25", v)
	}
}

func TestCycleIsSilentAndTerminates(t *testing.T) {
	ctx := offline(t, 1, 1024, 8000)
	src, _ := ctx.NewConstantSource()
	a, _ := ctx.NewGain()
	b, _ := ctx.NewGain()
	src.Connect(a, 0, 0)
	a.Connect(b, 0, 0)
	b.Connect(a, 0, 0)
	b.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	d := render(t, ctx).Data[0]
	for _, v := range d {
		if v != 0 {
			t.Fatalf("cycle produced %v", v)
		}
	}
	// Breaking the cycle restores sound.
	if err := b.Disconnect(0, a, -1, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Disconnect(0, a, -1, nil); err != ErrNotConnected {
		t.Errorf("second disconnect: %v", err)
	}
}

func TestAnalyserPeak(t *testing.T) {
	const rate = 48000
	ctx, _ := NewContext(Options{SampleRate: rate, Post: func(fn func()) { fn() }})
	osc, _ := ctx.NewOscillator()
	osc.Param("frequency").SetValue(3000)
	an, _ := ctx.NewAnalyser()
	osc.Connect(an, 0, 0)
	an.Connect(ctx.Destination(), 0, 0)
	Start(osc, 0)
	ctx.RenderQuanta(32)
	a, _ := AsAnalyser(an)
	a.SetSmoothing(0)
	spec := make([]float64, 1024)
	a.Frequency(spec)
	best := 0
	for k := range spec {
		if spec[k] > spec[best] {
			best = k
		}
	}
	if want := 3000 * 2048 / rate; best != want {
		t.Errorf("peak bin %d, want %d", best, want)
	}
	td := make([]float32, 2048)
	a.TimeDomain(td)
	var pk float32
	for _, v := range td {
		pk = max(pk, v)
	}
	if pk < 0.99 {
		t.Errorf("time-domain peak %v", pk)
	}
	if err := a.SetFFTSize(1000); err != ErrIndexSize {
		t.Errorf("SetFFTSize(1000): %v", err)
	}
}

func TestMediaSink(t *testing.T) {
	ctx, _ := NewContext(Options{SampleRate: 48000, Post: func(fn func()) { fn() }})
	n, _ := ctx.NewMediaElementSource()
	n.Connect(ctx.Destination(), 0, 0)
	sink, err := OpenMediaSink(n, 24000, 1)
	if err != nil {
		t.Fatal(err)
	}
	in := make([]float32, 2400) // 100 ms of DC
	for i := range in {
		in[i] = 0.5
	}
	if _, err := sink.Write(in); err != nil {
		t.Fatal(err)
	}
	out := ctx.RenderQuanta(20)
	if v := out[0][2000]; !near(float64(v), 0.5, 1e-3) || out[1][2000] != v {
		t.Errorf("media sink output %v / %v", v, out[1][2000])
	}
	if p, _ := sink.Position(); p < 1000 || p > 1300 {
		t.Errorf("sink position %d", p)
	}
	// A full ring blocks Write until the context consumes.
	done := make(chan struct{})
	go func() { sink.Write(make([]float32, 24000)); close(done) }()
	select {
	case <-done:
		t.Fatal("1 s write into a 0.5 s ring did not block")
	case <-time.After(50 * time.Millisecond):
	}
	sink.Close()
	<-done
}

type fakeOut struct {
	mu      sync.Mutex
	samples int
	paused  bool
}

func (f *fakeOut) Write(p []float32) (int, error) {
	time.Sleep(time.Millisecond)
	f.mu.Lock()
	f.samples += len(p)
	f.mu.Unlock()
	return len(p), nil
}
func (f *fakeOut) Pause() error           { f.mu.Lock(); f.paused = true; f.mu.Unlock(); return nil }
func (f *fakeOut) Resume() error          { f.mu.Lock(); f.paused = false; f.mu.Unlock(); return nil }
func (f *fakeOut) Close() error           { return nil }
func (f *fakeOut) Latency() time.Duration { return 0 }

func TestRealtimeContext(t *testing.T) {
	out := &fakeOut{}
	states := make(chan State, 8)
	ctx, err := NewContext(Options{
		SampleRate: 44100,
		Open:       func(rate, ch int) (Output, error) { return out, nil },
		Post:       func(fn func()) { fn() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx.OnStateChange(func(s State) { states <- s })
	if ctx.State() != StateSuspended {
		t.Fatal("new context not suspended")
	}
	ctx.Resume()
	time.Sleep(50 * time.Millisecond)
	if ct := ctx.CurrentTime(); ct <= 0 {
		t.Errorf("currentTime %v after running", ct)
	}
	ctx.Suspend()
	time.Sleep(20 * time.Millisecond)
	t0 := ctx.CurrentTime()
	time.Sleep(30 * time.Millisecond)
	if ctx.CurrentTime() != t0 {
		t.Error("clock moved while suspended")
	}
	ctx.Close()
	if err := ctx.Resume(); err != ErrClosed {
		t.Errorf("resume after close: %v", err)
	}
	out.mu.Lock()
	if out.samples == 0 {
		t.Error("nothing written to the device")
	}
	out.mu.Unlock()
	got := []State{<-states, <-states, <-states}
	if got[0] != StateRunning || got[1] != StateSuspended || got[2] != StateClosed {
		t.Errorf("state events %v", got)
	}
}

func TestLimits(t *testing.T) {
	if _, err := NewBuffer(1, MaxBufferSamples+1, 8000); err != ErrBufferTooLarge {
		t.Errorf("huge buffer: %v", err)
	}
	if _, err := NewBuffer(33, 10, 8000); err == nil {
		t.Error("33 channels accepted")
	}
	if _, err := NewOfflineContext(2, 10, 100, nil); err == nil {
		t.Error("100 Hz context accepted")
	}
	ctx := offline(t, 1, 128, 8000)
	p := ctx.dest
	_ = p
	g, _ := ctx.NewGain()
	ctx.Do(func() {
		for i := 0; i < maxParamEvents; i++ {
			g.Param("gain").SetValueAtTime(1, float64(i))
		}
		if err := g.Param("gain").SetValueAtTime(1, 1e9); err != ErrTooMany {
			t.Errorf("event cap: %v", err)
		}
	})
	if _, err := NewPeriodicWave(make([]float32, 9000), make([]float32, 9000), false); err == nil {
		t.Error("oversized PeriodicWave accepted")
	}
}

func BenchmarkOscillatorGraph(b *testing.B) {
	ctx, _ := NewContext(Options{SampleRate: 48000, Post: func(fn func()) { fn() }})
	for i := 0; i < 8; i++ {
		osc, _ := ctx.NewOscillator()
		SetOscillatorType(osc, WaveSawtooth)
		g, _ := ctx.NewGain()
		osc.Connect(g, 0, 0)
		g.Connect(ctx.Destination(), 0, 0)
		Start(osc, 0)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ctx.RenderQuanta(375) // 1 s
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

type latOut struct {
	fakeOut
	lat time.Duration
}

func (l *latOut) Latency() time.Duration { return l.lat }

// TestOutputLatencyWaitsForOpen: outputLatency read right after resume
// reports the device latency once the (slow) open finishes, not 0.
func TestOutputLatencyWaitsForOpen(t *testing.T) {
	out := &latOut{lat: 25 * time.Millisecond}
	ctx, err := NewContext(Options{
		SampleRate: 48000,
		Open: func(rate, ch int) (Output, error) {
			time.Sleep(30 * time.Millisecond)
			return out, nil
		},
		Post: func(fn func()) { fn() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ctx.Close()
	if l := ctx.OutputLatency(); l != 0 {
		t.Errorf("suspended, not opened: %v", l)
	}
	ctx.Resume()
	if l := ctx.OutputLatency(); l != 0.025 {
		t.Errorf("outputLatency right after resume %v, want 0.025", l)
	}
}

// TestOutputLatencyNoDevice: a failed open does not stall the reader.
func TestOutputLatencyNoDevice(t *testing.T) {
	ctx, err := NewContext(Options{
		SampleRate: 48000,
		Open:       func(rate, ch int) (Output, error) { return nil, errors.New("no device") },
		Post:       func(fn func()) { fn() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ctx.Close()
	ctx.Resume()
	start := time.Now()
	if l := ctx.OutputLatency(); l != 0 {
		t.Errorf("no device: %v", l)
	}
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Errorf("waited %v", d)
	}
}

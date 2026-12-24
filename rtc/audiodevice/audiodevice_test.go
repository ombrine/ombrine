package audiodevice

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/media/mstream"
)

// fakeOutput hands every written frame to the test through frames; Write
// blocks until the test takes it, which paces the render loop.
type fakeOutput struct {
	frames  chan []float32
	fail    atomic.Int32 // fail the next n writes
	closed  atomic.Bool
	done    chan struct{}
	device  string
	latency time.Duration
	noCopy  atomic.Bool
}

func newFakeOutput(dev string) *fakeOutput {
	return &fakeOutput{frames: make(chan []float32), done: make(chan struct{}), device: dev, latency: 20 * time.Millisecond}
}

func (o *fakeOutput) Write(p []float32) (int, error) {
	if o.fail.Load() > 0 {
		o.fail.Add(-1)
		return 0, errors.New("device unplugged")
	}
	if o.closed.Load() {
		return 0, errors.New("closed")
	}
	if !o.noCopy.Load() {
		p = append([]float32(nil), p...)
	}
	select {
	case o.frames <- p:
		return len(p), nil
	case <-o.done:
		return 0, errors.New("closed")
	}
}
func (o *fakeOutput) Latency() time.Duration { return o.latency }
func (o *fakeOutput) Done() <-chan struct{}  { return o.done }
func (o *fakeOutput) Err() error             { return nil }
func (o *fakeOutput) Close() error {
	if !o.closed.Swap(true) {
		close(o.done)
	}
	return nil
}

type constSource struct {
	v     float32
	muted bool
	calls atomic.Int64
}

func (s *constSource) GetAudio(now time.Time, out []float32) bool {
	s.calls.Add(1)
	for i := range out {
		out[i] = s.v
	}
	return s.muted
}

type fakeProc struct {
	mu      sync.Mutex
	renders [][]float32
	caps    int
	gain    float32
}

func (p *fakeProc) AnalyzeRender(f []float32) {
	p.mu.Lock()
	p.renders = append(p.renders, append([]float32(nil), f...))
	p.mu.Unlock()
}
func (p *fakeProc) ProcessCapture(f []float32, d time.Duration) bool {
	p.mu.Lock()
	p.caps++
	g := p.gain
	p.mu.Unlock()
	for i := range f {
		f[i] *= g
	}
	return true
}

type fakeInput struct {
	frames chan []float32
	err    chan error
	closed atomic.Bool
	done   chan struct{}
}

func newFakeInput() *fakeInput {
	return &fakeInput{frames: make(chan []float32, 4), err: make(chan error, 1), done: make(chan struct{})}
}

func (in *fakeInput) Read(p []float32) (int, error) {
	select {
	case f := <-in.frames:
		return copy(p, f), nil
	case err := <-in.err:
		return 0, err
	case <-in.done:
		return 0, errors.New("closed")
	}
}
func (in *fakeInput) Latency() time.Duration { return 10 * time.Millisecond }
func (in *fakeInput) Done() <-chan struct{}  { return in.done }
func (in *fakeInput) Err() error             { return nil }
func (in *fakeInput) Close() error {
	if !in.closed.Swap(true) {
		close(in.done)
	}
	return nil
}

type collector struct {
	mu     sync.Mutex
	chunks [][]float32
	got    chan struct{}
}

func (c *collector) OnAudio(ch *mstream.AudioChunk) {
	c.mu.Lock()
	c.chunks = append(c.chunks, append([]float32(nil), ch.Data...))
	c.mu.Unlock()
	select {
	case c.got <- struct{}{}:
	default:
	}
}

type outputs struct {
	mu   sync.Mutex
	list []*fakeOutput
	fail int
}

func (o *outputs) open(c OutputConfig) (Output, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fail > 0 {
		o.fail--
		return nil, errors.New("no device")
	}
	if c.SampleRate != 48000 || c.Channels != 2 || c.TargetLatency != 20*time.Millisecond {
		return nil, errors.New("unexpected config")
	}
	f := newFakeOutput(c.DeviceID)
	o.list = append(o.list, f)
	return f, nil
}

func (o *outputs) last() *fakeOutput {
	for {
		o.mu.Lock()
		if n := len(o.list); n > 0 {
			f := o.list[n-1]
			o.mu.Unlock()
			return f
		}
		o.mu.Unlock()
		runtime.Gosched()
	}
}

func TestMixAndReference(t *testing.T) {
	outs := &outputs{}
	proc := &fakeProc{gain: 1}
	in := newFakeInput()
	e := New(Config{OpenOutput: outs.open, OpenInput: func(InputConfig) (Input, error) { return in, nil },
		NewProcessor: func(ProcessorConfig) (Processor, error) { return proc, nil }, Sleep: func(time.Duration) {}})
	defer e.Close()
	mic, err := e.OpenMicrophone("", MicOptions{EchoCancellation: true})
	if err != nil {
		t.Fatal(err)
	}
	defer mic.Stop()
	a, b, m := &constSource{v: 0.25}, &constSource{v: 0.5}, &constSource{v: 0.7, muted: true}
	ra := e.AddPlayout(a)
	e.AddPlayout(b)
	e.AddPlayout(m)
	e.AddRenderReference(make([]float32, 480), 48000, 1) // silence, mono
	ref := make([]float32, 960)
	for i := range ref {
		ref[i] = 0.1
	}
	e.AddRenderReference(ref, 48000, 2)
	out := outs.last()
	f := <-out.frames
	if len(f) != 960 {
		t.Fatalf("frame of %d samples", len(f))
	}
	for i, v := range f {
		if v != 0.75 {
			t.Fatalf("sample %d = %v, want 0.75 (muted sources excluded, reference not played)", i, v)
		}
	}
	<-out.frames
	<-out.frames
	ra()
	f = <-out.frames // may still include a (frame in flight)
	f = <-out.frames
	if f[0] != 0.5 {
		t.Errorf("after removing a source: %v", f[0])
	}
	proc.mu.Lock()
	r := proc.renders
	proc.mu.Unlock()
	if len(r) < 3 {
		t.Fatalf("%d render references", len(r))
	}
	// First frames: silence then 0.1 of reference on top of the mix.
	if r[0][0] != 0.75 || r[1][0] != 0.85 {
		t.Errorf("echo reference %v %v, want 0.75 then 0.85", r[0][0], r[1][0])
	}
}

func TestLimiter(t *testing.T) {
	x := []float32{0.5, 0.95, -1.5, 3, float32(nanf())}
	n := limit(x)
	if n != 4 || x[0] != 0.5 || x[1] <= 0.9 || x[1] >= 1 || x[2] >= -0.9 || x[2] < -1 || x[3] > 1 || x[4] != 0 {
		t.Errorf("limit: %d %v", n, x)
	}
}

func nanf() float64 { var z float64; return z / z }

func TestStopsWhenIdleAndReopens(t *testing.T) {
	outs := &outputs{fail: 2}
	e := New(Config{OpenOutput: outs.open, Sleep: func(time.Duration) {}})
	defer e.Close()
	src := &constSource{v: 0.1}
	rm := e.AddPlayout(src)
	out := outs.last() // after two failed opens
	<-out.frames
	// Device lost: the next write fails, the loop reopens.
	out.fail.Store(1)
	out2 := outs.last()
	for out2 == out {
		select {
		case <-out.frames: // a frame already in flight
		default:
			runtime.Gosched()
		}
		out2 = outs.last()
	}
	<-out2.frames
	// Switch device.
	if err := e.SetOutputDevice("headset"); err != nil {
		t.Fatal(err)
	}
	var out3 *fakeOutput
	for out3 == nil || out3.device != "headset" {
		select {
		case <-out2.frames:
		default:
		}
		out3 = outs.last()
	}
	<-out3.frames
	st := e.Stats()
	if st.OutputErrors < 3 || st.Reopens < 2 {
		t.Errorf("stats %+v", st)
	}
	rm()
	// The loop drains its last frame and stops, closing the output.
	for !out3.closed.Load() {
		select {
		case <-out3.frames:
		default:
			runtime.Gosched()
		}
	}
	if src.calls.Load() == 0 {
		t.Error("source never pulled")
	}
}

func TestMicrophoneSharingAndLoss(t *testing.T) {
	var opens atomic.Int32
	in := newFakeInput()
	proc := &fakeProc{gain: 2}
	e := New(Config{
		OpenInput: func(c InputConfig) (Input, error) {
			if opens.Add(1) > 1 {
				return nil, errors.New("gone")
			}
			if c.SampleRate != 48000 || c.Frames != 480 || c.Channels != 1 || !c.Voice {
				return nil, errors.New("unexpected config")
			}
			return in, nil
		},
		NewProcessor: func(c ProcessorConfig) (Processor, error) { return proc, nil },
		Sleep:        func(time.Duration) {},
	})
	defer e.Close()
	s1, err := e.OpenMicrophone("mic0", MicOptions{EchoCancellation: true, NoiseSuppression: true})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := e.OpenMicrophone("mic0", MicOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if opens.Load() != 1 {
		t.Fatalf("device opened %d times", opens.Load())
	}
	c1, c2 := &collector{got: make(chan struct{}, 8)}, &collector{got: make(chan struct{}, 8)}
	s1.AddAudioSink(c1)
	s2.AddAudioSink(c2)
	frame := make([]float32, 480)
	for i := range frame {
		frame[i] = 0.25
	}
	// Two half frames make one 10 ms chunk.
	in.frames <- frame[:240]
	in.frames <- frame[240:]
	<-c1.got
	<-c2.got
	c1.mu.Lock()
	v := c1.chunks[0][0]
	n := len(c1.chunks[0])
	c1.mu.Unlock()
	if v != 0.5 || n != 480 {
		t.Errorf("processed chunk: %v x%d", v, n)
	}
	if st := s1.Settings(); !st.EchoCancellation || st.SampleRate != 48000 {
		t.Errorf("settings %+v", st)
	}
	s2.Stop()
	in.frames <- frame
	<-c1.got
	if len(c2.chunks) != 1 {
		t.Errorf("stopped source still receives audio")
	}
	// Device failure; reopening fails: the remaining source ends.
	ended := make(chan struct{})
	s1.OnEnded(func() { close(ended) })
	in.err <- errors.New("unplugged")
	<-ended
	if !in.closed.Load() {
		t.Error("input not closed")
	}
	if e.Stats().InputErrors == 0 {
		t.Error("input error not counted")
	}
	// A new open gets a fresh device (open fails here: error reported).
	if _, err := e.OpenMicrophone("mic0", MicOptions{}); err == nil {
		t.Error("open after loss succeeded with a failing backend")
	}
}

func TestRenderZeroAlloc(t *testing.T) {
	outs := &outputs{}
	e := New(Config{OpenOutput: outs.open, Sleep: func(time.Duration) {}})
	defer e.Close()
	for i := 0; i < 9; i++ {
		e.AddPlayout(&constSource{v: 0.01})
	}
	out := outs.last()
	out.noCopy.Store(true)
	for i := 0; i < 50; i++ {
		<-out.frames
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	const n = 2000
	for i := 0; i < n; i++ {
		<-out.frames
	}
	runtime.ReadMemStats(&m1)
	if per := float64(m1.Mallocs-m0.Mallocs) / n; per > 0.05 {
		t.Errorf("%.2f allocations per render frame", per)
	}
}

func TestClosedEngine(t *testing.T) {
	e := New(Config{})
	if _, err := e.OpenMicrophone("", MicOptions{}); err == nil {
		t.Error("open without a backend")
	}
	if err := e.SetOutputDevice("x"); err == nil {
		t.Error("output device without a backend")
	}
	e.Close()
	e.Close()
	e.AddPlayout(&constSource{})()
	e.AddRenderReference([]float32{1, 2, 3}, 44100, 3)
	e.AddRenderReference(nil, 0, 0)
}

// osInput is a fakeInput whose OS path cancels echo.
type osInput struct{ *fakeInput }

func (osInput) OSProcessing() OSProcessing { return OSProcessing{EchoCancelled: true} }

// TestReferenceWithoutPlayout: with no remote stream in the mix (call
// audio plays through media elements), the microphone's capture loop
// feeds the AddRenderReference audio to the processor, 10 ms per
// captured frame; without a processing microphone the reference is
// dropped at once. The input's OS processing reaches ProcessorConfig.
func TestReferenceWithoutPlayout(t *testing.T) {
	proc := &fakeProc{gain: 1}
	in := newFakeInput()
	var pcfg ProcessorConfig
	e := New(Config{OpenInput: func(InputConfig) (Input, error) { return osInput{in}, nil },
		NewProcessor: func(c ProcessorConfig) (Processor, error) { pcfg = c; return proc, nil }, Sleep: func(time.Duration) {}})
	defer e.Close()
	if e.WantsReference() {
		t.Fatal("reference wanted without a microphone")
	}
	e.AddRenderReference(make([]float32, 960), 48000, 2) // dropped
	mic, err := e.OpenMicrophone("", MicOptions{EchoCancellation: true})
	if err != nil {
		t.Fatal(err)
	}
	if !pcfg.OS.EchoCancelled || pcfg.OS.NoiseSuppressed {
		t.Errorf("processor OS flags %+v", pcfg.OS)
	}
	if !e.WantsReference() {
		t.Fatal("no reference wanted with a processing microphone")
	}
	col := &collector{got: make(chan struct{}, 8)}
	mic.AddAudioSink(col)
	ref := make([]float32, 960) // 10 ms stereo at 0.2, then 0.4
	for i := range ref {
		ref[i] = 0.2
	}
	e.AddRenderReference(ref, 48000, 2)
	for i := range ref {
		ref[i] = 0.4
	}
	e.AddRenderReference(ref, 48000, 2)
	for i := 0; i < 3; i++ {
		in.frames <- make([]float32, 480)
		<-col.got
	}
	proc.mu.Lock()
	r := proc.renders
	proc.mu.Unlock()
	if len(r) != 3 || r[0][0] != 0.2 || r[1][0] != 0.4 || r[2][0] != 0 {
		t.Fatalf("references %d: %v", len(r), func() (v []float32) {
			for _, f := range r {
				v = append(v, f[0])
			}
			return
		}())
	}
	mic.Stop()
	if e.WantsReference() {
		t.Error("reference still wanted after the microphone closed")
	}
}

// TestMicShutdownClosesStalledInput: stopping the last source closes the
// input from the stopping goroutine, so a Read blocked in a stalled
// device returns and the capture goroutine exits; an OnEnded handler
// installed after the device was lost fires at once.
func TestMicShutdownClosesStalledInput(t *testing.T) {
	in := newFakeInput() // Read blocks until a frame, an error or Close
	opens := 0
	e := New(Config{
		OpenInput: func(InputConfig) (Input, error) {
			opens++
			if opens > 1 {
				return nil, errors.New("gone")
			}
			return in, nil
		},
		Sleep: func(time.Duration) {},
	})
	defer e.Close()
	s, err := e.OpenMicrophone("mic0", MicOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.Stop()
	select {
	case <-in.done:
	case <-time.After(10 * time.Second):
		t.Fatal("stalled input not closed by Stop")
	}

	in = newFakeInput()
	opens = 0
	s, err = e.OpenMicrophone("mic1", MicOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan struct{})
	s.OnEnded(func() { close(first) })
	in.err <- errors.New("unplugged") // reopen fails: the source ends
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("source not ended by the loss")
	}
	late := false
	s.OnEnded(func() { late = true })
	if !late {
		t.Error("OnEnded installed after the loss did not fire")
	}
}

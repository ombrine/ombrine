package audiodevice

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"browser/media/codec/audio/resample"
	"browser/media/mstream"
	"browser/rtc"
)

const (
	rate        = 48000
	frame10     = rate / 100
	outChannels = 2
	// Output stream latency asked of the platform (design b.5).
	targetLatency = 20 * time.Millisecond
	// Bounded device recovery: attempts and the pause between them.
	reopenAttempts = 3
	reopenPause    = 100 * time.Millisecond
	// Reference ring for other browser audio (AddRenderReference).
	refRingFrames  = 200 * rate / 1000
	maxMicChannels = 2
	// Limiter knee: the mix is linear below it and saturates smoothly to 1.
	limiterKnee = 0.9
)

var errClosed = fmt.Errorf("audiodevice: engine closed: %w", rtc.ErrClosed)

// Input is an open microphone (platform.AudioCapture satisfies it).
type Input interface {
	Read(p []float32) (n int, err error)
	Latency() time.Duration
	Done() <-chan struct{}
	Err() error
	Close() error
}

// Output is an open playback stream (platform.AudioStream satisfies it).
type Output interface {
	Write(p []float32) (n int, err error)
	Latency() time.Duration
	Done() <-chan struct{}
	Err() error
	Close() error
}

// InputConfig asks for a capture stream (mapped onto
// platform.AudioCaptureConfig by the engine).
type InputConfig struct {
	DeviceID             string
	SampleRate, Channels int
	Frames               int  // per Read: 10 ms
	Voice                bool // ask the OS for communications processing
}

// OutputConfig asks for a playback stream (platform.AudioConfig).
type OutputConfig struct {
	DeviceID             string
	SampleRate, Channels int
	TargetLatency        time.Duration // 20 ms low-latency mode
}

// Processor is the audio processing module (*audioproc.Processor).
type Processor interface {
	AnalyzeRender(frame []float32)
	ProcessCapture(frame []float32, streamDelay time.Duration) (voice bool)
}

// ProcessorConfig mirrors audioproc.Config.
type ProcessorConfig struct {
	SampleRate, CaptureChannels, RenderChannels                   int
	EchoCancellation, NoiseSuppression, AutoGainControl, HighPass bool
	// OS: what the input's OS capture path already does (OSProcessor,
	// audioproc.Config.OS); those stages are not run twice.
	OS OSProcessing
}

// OSProcessing says which stages an input's OS path performs
// (ptypes.AudioProcessingFlags, copied by the engine wiring).
type OSProcessing struct {
	EchoCancelled, NoiseSuppressed, GainControlled bool
}

// OSProcessor is an optional Input extension: the processing the OS
// applies to the capture (macOS VoiceProcessingIO, Windows
// communications mode).
type OSProcessor interface {
	OSProcessing() OSProcessing
}

// Config configures the Engine.
type Config struct {
	OpenInput    func(c InputConfig) (Input, error)
	OpenOutput   func(c OutputConfig) (Output, error)
	NewProcessor func(c ProcessorConfig) (Processor, error)
	Clock        rtc.Clock
	// Sleep pauses between device reopen attempts and paces the render
	// loop while no output device works (nil: time.Sleep). Tests inject
	// a fake.
	Sleep func(d time.Duration)
}

// MicOptions are the audio constraints of a getUserMedia request.
type MicOptions struct {
	EchoCancellation, NoiseSuppression, AutoGainControl bool
	SampleRate, Channels                                int
}

// PullSource is a remote audio stream (*neteq.Stream satisfies it).
type PullSource interface {
	GetAudio(now time.Time, out []float32) bool
}

// Stats are engine counters (for tests, about:webrtc and the soak).
type Stats struct {
	RenderTicks   uint64 // 10 ms frames written
	CaptureFrames uint64 // 10 ms frames captured
	OutputErrors  uint64
	InputErrors   uint64
	Reopens       uint64
	Clipped       uint64 // samples the limiter touched
	// LowWater counts writes made with less than 5 ms buffered in the
	// output (the device was about to run dry: deadline pressure).
	LowWater uint64
}

type playout struct{ src PullSource }

// Engine is the process audio engine (one per process).
type Engine struct {
	cfg   Config
	clock rtc.Clock
	sleep func(time.Duration)

	mu         sync.Mutex
	closed     bool
	playouts   []*playout
	outDevice  string
	reopenOut  bool
	rendering  bool
	renderEnd  chan struct{} // closed when the render loop exits
	mics       map[string]*micDevice
	stats      Stats
	curOut     Output       // the render loop's output, closed by Close to unblock Write
	outLatency atomic.Int64 // live Output.Latency() in nanoseconds while rendering (0: use targetLatency)

	// refOwner is the microphone whose capture loop feeds the echo
	// reference to the processors while the render loop is not running
	// (remote audio plays through media elements: AddRenderReference
	// is then the only reference). procMics counts open microphones
	// with a processor: AddRenderReference does nothing without one.
	refOwner *micDevice
	procMics atomic.Int32

	refMu  sync.Mutex
	ref    []float32 // ring, interleaved stereo
	refR   int       // read position (frames)
	refN   int       // frames buffered
	refRS  *resample.Resampler
	refIn  [2]int // rate, channels of refRS
	refTmp []float32
	refCv  []float32
}

// New creates the engine; loops start on demand.
func New(c Config) *Engine {
	e := &Engine{cfg: c, clock: c.Clock, sleep: c.Sleep, mics: map[string]*micDevice{}}
	if e.clock == nil {
		e.clock = rtc.SystemClock
	}
	if e.sleep == nil {
		e.sleep = time.Sleep
	}
	e.ref = make([]float32, refRingFrames*outChannels)
	return e
}

// Stats returns the counters.
func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stats
}

// AddPlayout adds a remote stream to the mix; remove takes it out (the
// render loop stops and the output closes when nothing plays).
func (e *Engine) AddPlayout(src PullSource) (remove func()) {
	if src == nil {
		return func() {}
	}
	p := &playout{src: src}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return func() {}
	}
	e.playouts = append(e.playouts, p)
	if !e.rendering {
		e.rendering = true
		e.renderEnd = make(chan struct{})
		go e.renderLoop(e.renderEnd)
	}
	e.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			for i, q := range e.playouts {
				if q == p {
					e.playouts = append(e.playouts[:i], e.playouts[i+1:]...)
					break
				}
			}
			e.mu.Unlock()
		})
	}
}

// AddRenderReference feeds other browser audio (media elements, Web
// Audio) to the echo canceller. It is mixed into the reference only, not
// played (that audio has its own output). Excess beyond 200 ms is dropped.
func (e *Engine) AddRenderReference(pcm []float32, inRate, channels int) {
	if !e.WantsReference() {
		return
	}
	if channels < 1 || channels > 8 || inRate < 8000 || inRate > 192000 || len(pcm) < channels {
		return
	}
	e.refMu.Lock()
	defer e.refMu.Unlock()
	src := pcm[:len(pcm)/channels*channels]
	if inRate != rate {
		if e.refRS == nil || e.refIn != [2]int{inRate, channels} {
			e.refRS = resample.New(channels, inRate, rate)
			e.refIn = [2]int{inRate, channels}
		}
		e.refTmp = e.refRS.Process(e.refTmp[:0], src)
		src = e.refTmp
	}
	frames := len(src) / channels
	for i := 0; i < frames; i++ {
		var l, r float32
		switch channels {
		case 1:
			l = src[i]
			r = l
		default:
			l, r = src[i*channels], src[i*channels+1]
		}
		if e.refN == refRingFrames { // full: drop the oldest
			e.refR = (e.refR + 1) % refRingFrames
			e.refN--
		}
		w := (e.refR + e.refN) % refRingFrames
		e.ref[w*2], e.ref[w*2+1] = l, r
		e.refN++
	}
}

// WantsReference reports whether a microphone with echo cancellation or
// other processing is open (AddRenderReference is wasted otherwise).
func (e *Engine) WantsReference() bool { return e.procMics.Load() > 0 }

// takeReference adds up to 10 ms of buffered reference audio to dst
// (interleaved stereo).
func (e *Engine) takeReference(dst []float32) {
	e.refMu.Lock()
	n := min(e.refN, len(dst)/2)
	for i := 0; i < n; i++ {
		dst[i*2] += e.ref[e.refR*2]
		dst[i*2+1] += e.ref[e.refR*2+1]
		e.refR = (e.refR + 1) % refRingFrames
	}
	e.refN -= n
	e.refMu.Unlock()
}

// SetOutputDevice switches the playback device (applied by the render
// loop at its next frame; "" is the default device).
func (e *Engine) SetOutputDevice(deviceID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errClosed
	}
	if e.cfg.OpenOutput == nil {
		return fmt.Errorf("audiodevice: no output backend: %w", rtc.ErrUnsupported)
	}
	if deviceID != e.outDevice {
		e.outDevice = deviceID
		e.reopenOut = true
	}
	return nil
}

// Close stops the loops and closes the devices.
func (e *Engine) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	e.playouts = nil
	end := e.renderEnd
	rendering := e.rendering
	if e.curOut != nil {
		e.curOut.Close() // unblocks a pending Write
	}
	mics := make([]*micDevice, 0, len(e.mics))
	for _, m := range e.mics {
		mics = append(mics, m)
	}
	e.mu.Unlock()
	for _, m := range mics {
		m.shutdown(nil)
	}
	if rendering && end != nil {
		<-end
	}
}

// --- render loop ---

func (e *Engine) openOutput(dev string) (Output, error) {
	if e.cfg.OpenOutput == nil {
		return nil, fmt.Errorf("audiodevice: no output backend: %w", rtc.ErrUnsupported)
	}
	return e.cfg.OpenOutput(OutputConfig{DeviceID: dev, SampleRate: rate, Channels: outChannels, TargetLatency: targetLatency})
}

// renderLoop pulls 10 ms from every playout, mixes, feeds the echo
// reference and writes to the output, paced by the blocking Write. It
// exits when no playout remains.
func (e *Engine) renderLoop(end chan struct{}) {
	defer close(end)
	var out Output
	defer func() {
		if out != nil {
			out.Close()
		}
		e.mu.Lock()
		e.curOut = nil
		e.mu.Unlock()
		e.outLatency.Store(0)
	}()
	mix := make([]float32, frame10*outChannels)
	buf := make([]float32, frame10*outChannels)
	ref := make([]float32, frame10*outChannels)
	var srcs []PullSource
	var procs []Processor
	failures := 0
	for {
		e.mu.Lock()
		if e.closed || len(e.playouts) == 0 {
			e.rendering = false
			e.mu.Unlock()
			return
		}
		srcs = srcs[:0]
		for _, p := range e.playouts {
			srcs = append(srcs, p.src)
		}
		procs = procs[:0]
		for _, m := range e.mics {
			if m.proc != nil {
				procs = append(procs, m.proc)
			}
		}
		reopen := e.reopenOut
		e.reopenOut = false
		dev := e.outDevice
		e.mu.Unlock()

		if reopen && out != nil {
			out.Close()
			out = nil
		}
		if out == nil {
			o, err := e.openOutput(dev)
			if err != nil {
				failures++
				e.count(func(s *Stats) { s.OutputErrors++ })
				// Keep pulling at the real-time rate so remote streams
				// advance (and stay muted), retrying the device now and then.
				e.pull(srcs, mix, buf)
				e.sleep(10 * time.Millisecond)
				if failures%100 == 0 {
					e.count(func(s *Stats) { s.Reopens++ })
				}
				continue
			}
			if failures > 0 || reopen {
				e.count(func(s *Stats) { s.Reopens++ })
			}
			failures = 0
			out = o
			e.mu.Lock()
			e.curOut = o
			closed := e.closed
			e.mu.Unlock()
			if closed {
				continue // Close raced with the open: the loop exits above
			}
		}

		clipped := e.pull(srcs, mix, buf)
		// Echo reference: what goes to the speaker plus other browser audio.
		copy(ref, mix)
		e.takeReference(ref)
		for _, p := range procs {
			p.AnalyzeRender(ref)
		}
		lat := out.Latency()
		if lat > 0 {
			e.outLatency.Store(int64(lat))
		}
		low := lat < 5*time.Millisecond
		_, err := out.Write(mix)
		e.count(func(s *Stats) {
			s.RenderTicks++
			s.Clipped += uint64(clipped)
			if low {
				s.LowWater++
			}
		})
		if err != nil {
			// Device lost (unplugged, server restart): reopen next frame.
			e.count(func(s *Stats) { s.OutputErrors++ })
			out.Close()
			out = nil
			e.sleep(reopenPause)
		}
	}
}

func (e *Engine) count(f func(*Stats)) {
	e.mu.Lock()
	f(&e.stats)
	e.mu.Unlock()
}

// pull mixes 10 ms of every source into mix (stereo) and applies the
// limiter; it returns the samples limited.
func (e *Engine) pull(srcs []PullSource, mix, buf []float32) int {
	clear(mix)
	now := e.clock.Now()
	for _, s := range srcs {
		if s.GetAudio(now, buf) {
			continue // muted: silence
		}
		for i, v := range buf {
			mix[i] += v
		}
	}
	return limit(mix)
}

// limit saturates samples above the knee smoothly toward 1 and replaces
// NaN with 0; it returns how many samples it changed.
func limit(x []float32) int {
	n := 0
	for i, v := range x {
		a := v
		if a < 0 {
			a = -a
		}
		if a <= limiterKnee {
			continue
		}
		if v != v {
			x[i] = 0
			n++
			continue
		}
		y := limiterKnee + (1-limiterKnee)*float32(math.Tanh(float64((a-limiterKnee)/(1-limiterKnee))))
		if v < 0 {
			y = -y
		}
		x[i] = y
		n++
	}
	return n
}

// --- capture ---

// micDevice is one open microphone shared by its tracks.
type micDevice struct {
	e      *Engine
	id     string
	opts   MicOptions
	ch     int
	proc   Processor
	in     Input // replaced only by the loop goroutine (reopen), under inMu
	inMu   sync.Mutex
	inDone bool // in is closed (closeInput)
	mu     sync.Mutex
	tracks []*micTrack
	stop   chan struct{}
	done   chan struct{}
	ended  bool
}

// OpenMicrophone returns a source for a device, shared per device and
// refcounted: each call returns a new source; the device closes when the
// last one is stopped. The processing options of the first opener apply
// to every source of the device.
func (e *Engine) OpenMicrophone(deviceID string, o MicOptions) (mstream.Source, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errClosed
	}
	if e.cfg.OpenInput == nil {
		return nil, fmt.Errorf("audiodevice: no capture backend: %w", rtc.ErrUnsupported)
	}
	m := e.mics[deviceID]
	if m == nil {
		ch := o.Channels
		if ch < 1 || ch > maxMicChannels {
			ch = 1
		}
		voice := o.EchoCancellation || o.NoiseSuppression || o.AutoGainControl
		in, err := e.cfg.OpenInput(InputConfig{DeviceID: deviceID, SampleRate: rate, Channels: ch, Frames: frame10, Voice: voice})
		if err != nil {
			return nil, err
		}
		m = &micDevice{e: e, id: deviceID, opts: o, ch: ch, in: in, stop: make(chan struct{}), done: make(chan struct{})}
		if voice && e.cfg.NewProcessor != nil {
			pc := ProcessorConfig{SampleRate: rate, CaptureChannels: ch, RenderChannels: outChannels,
				EchoCancellation: o.EchoCancellation, NoiseSuppression: o.NoiseSuppression, AutoGainControl: o.AutoGainControl, HighPass: true}
			if op, ok := in.(OSProcessor); ok {
				pc.OS = op.OSProcessing()
			}
			p, err := e.cfg.NewProcessor(pc)
			if err != nil {
				in.Close()
				return nil, err
			}
			m.proc = p
			e.procMics.Add(1)
			if e.refOwner == nil {
				e.refOwner = m
			}
		}
		e.mics[deviceID] = m
		go m.loop()
	}
	t := &micTrack{dev: m}
	m.mu.Lock()
	m.tracks = append(m.tracks, t)
	m.mu.Unlock()
	return t, nil
}

// loop reads 10 ms frames, processes them and fans them out.
func (m *micDevice) loop() {
	defer close(m.done)
	frame := make([]float32, frame10*m.ch)
	ref := make([]float32, frame10*outChannels)
	var procs []Processor
	var sinks []mstream.AudioSink
	chunk := mstream.AudioChunk{SampleRate: rate, Channels: m.ch}
	have := 0
	errs := 0
	for {
		select {
		case <-m.stop:
			m.closeInput()
			return
		default:
		}
		n, err := m.in.Read(frame[have:])
		if n > 0 {
			have += n
			errs = 0
		}
		if err != nil {
			select {
			case <-m.stop:
				m.closeInput()
				return
			default:
			}
			m.e.count(func(s *Stats) { s.InputErrors++ })
			errs++
			if !m.reopen() {
				m.closeInput()
				m.shutdown(err)
				return
			}
			have = 0
			continue
		}
		if n == 0 {
			errs++
			if errs > 1000 { // a device that never delivers
				m.closeInput()
				m.shutdown(errors.New("audiodevice: input stalled"))
				return
			}
			continue
		}
		if have < len(frame) {
			continue
		}
		have = 0
		captured := m.e.clock.Now().Add(-m.in.Latency())
		if m.proc != nil {
			m.feedReference(ref, &procs)
			m.proc.ProcessCapture(frame, m.streamDelay())
		}
		m.mu.Lock()
		sinks = sinks[:0]
		for _, t := range m.tracks {
			if !t.stopped {
				sinks = append(sinks, t.sinks...)
			}
		}
		m.mu.Unlock()
		chunk.Data, chunk.Captured = frame, captured
		for _, s := range sinks {
			s.OnAudio(&chunk)
		}
		m.e.count(func(s *Stats) { s.CaptureFrames++ })
	}
}

// feedReference: while the render loop is not running, the reference
// owner hands 10 ms of the AddRenderReference audio to every processor
// (the render loop does it otherwise), paced by its own capture.
func (m *micDevice) feedReference(ref []float32, procs *[]Processor) {
	e := m.e
	e.mu.Lock()
	if e.refOwner != m || e.rendering {
		e.mu.Unlock()
		return
	}
	*procs = (*procs)[:0]
	for _, o := range e.mics {
		if o.proc != nil {
			*procs = append(*procs, o.proc)
		}
	}
	e.mu.Unlock()
	clear(ref)
	e.takeReference(ref)
	for _, p := range *procs {
		p.AnalyzeRender(ref)
	}
}

// streamDelay estimates the echo path delay for the canceller: what is
// queued in the output plus the input's own buffering.
func (m *micDevice) streamDelay() time.Duration {
	outLat := time.Duration(m.e.outLatency.Load())
	if outLat <= 0 {
		outLat = targetLatency
	}
	return m.in.Latency() + outLat
}

// reopen tries to reopen a failed input; false when it cannot.
func (m *micDevice) reopen() bool {
	m.closeInput()
	for i := 0; i < reopenAttempts; i++ {
		select {
		case <-m.stop:
			return false
		default:
		}
		m.e.sleep(reopenPause)
		in, err := m.e.cfg.OpenInput(InputConfig{DeviceID: m.id, SampleRate: rate, Channels: m.ch, Frames: frame10,
			Voice: m.opts.EchoCancellation || m.opts.NoiseSuppression || m.opts.AutoGainControl})
		if err == nil {
			m.inMu.Lock()
			select {
			case <-m.stop: // shut down meanwhile: it closed the old input only
				m.inMu.Unlock()
				in.Close()
				return false
			default:
			}
			m.in, m.inDone = in, false
			m.inMu.Unlock()
			m.e.count(func(s *Stats) { s.Reopens++ })
			return true
		}
	}
	return false
}

// closeInput closes the current input once. shutdown calls it from
// another goroutine so that a Read blocked in a stalled device returns
// and the loop exits.
func (m *micDevice) closeInput() {
	m.inMu.Lock()
	in, done := m.in, m.inDone
	m.inDone = true
	m.inMu.Unlock()
	if !done && in != nil {
		in.Close()
	}
}

// shutdown ends the device: from Close (err nil), the last track's Stop
// (err nil) or a device failure (err set: the tracks end).
func (m *micDevice) shutdown(err error) {
	m.mu.Lock()
	if m.ended {
		m.mu.Unlock()
		return
	}
	m.ended = true
	tracks := append([]*micTrack(nil), m.tracks...)
	m.mu.Unlock()
	m.e.mu.Lock()
	if m.e.mics[m.id] == m {
		delete(m.e.mics, m.id)
	}
	if m.proc != nil {
		m.e.procMics.Add(-1)
	}
	if m.e.refOwner == m {
		m.e.refOwner = nil
		for _, o := range m.e.mics {
			if o.proc != nil {
				m.e.refOwner = o
				break
			}
		}
	}
	m.e.mu.Unlock()
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	m.closeInput() // unblocks a Read stuck in a stalled device
	for _, t := range tracks {
		t.end()
	}
}

// micTrack is one source handed out by OpenMicrophone.
type micTrack struct {
	dev     *micDevice
	sinks   []mstream.AudioSink // guarded by dev.mu
	stopped bool
	lost    bool // ended by the device (not by Stop): late OnEnded handlers fire at once
	onEnded []func()
	onMuted []func(bool)
	endOnce sync.Once
}

var _ mstream.Source = (*micTrack)(nil)

func (t *micTrack) Kind() mstream.Kind { return mstream.Audio }
func (t *micTrack) Label() string {
	if t.dev.id == "" {
		return "Default microphone"
	}
	return t.dev.id
}
func (t *micTrack) Remote() bool                                  { return false }
func (t *micTrack) AddVideoSink(mstream.VideoSink, mstream.Wants) {}
func (t *micTrack) RemoveVideoSink(mstream.VideoSink)             {}

func (t *micTrack) AddAudioSink(s mstream.AudioSink) {
	if s == nil {
		return
	}
	t.dev.mu.Lock()
	defer t.dev.mu.Unlock()
	for _, k := range t.sinks {
		if k == s {
			return
		}
	}
	t.sinks = append(t.sinks, s)
}

func (t *micTrack) RemoveAudioSink(s mstream.AudioSink) {
	t.dev.mu.Lock()
	defer t.dev.mu.Unlock()
	for i, k := range t.sinks {
		if k == s {
			t.sinks = append(t.sinks[:i], t.sinks[i+1:]...)
			return
		}
	}
}

func (t *micTrack) Capabilities() mstream.Capabilities {
	return mstream.Capabilities{
		DeviceID:         t.dev.id,
		SampleRate:       mstream.Range{Min: rate, Max: rate},
		SampleSize:       mstream.Range{Min: 32, Max: 32},
		ChannelCount:     mstream.Range{Min: 1, Max: maxMicChannels},
		EchoCancellation: []bool{true, false},
		AutoGainControl:  []bool{true, false},
		NoiseSuppression: []bool{true, false},
		Latency:          mstream.Range{Min: 0.01, Max: 0.01},
		Width:            mstream.Range{Min: 1, Max: 0},
		Height:           mstream.Range{Min: 1, Max: 0},
		AspectRatio:      mstream.Range{Min: 1, Max: 0},
		FrameRate:        mstream.Range{Min: 1, Max: 0},
	}
}

func (t *micTrack) Settings() mstream.Settings {
	o := t.dev.opts
	return mstream.Settings{DeviceID: t.dev.id, SampleRate: rate, SampleSize: 32, ChannelCount: t.dev.ch,
		EchoCancellation: o.EchoCancellation && t.dev.proc != nil, AutoGainControl: o.AutoGainControl && t.dev.proc != nil,
		NoiseSuppression: o.NoiseSuppression && t.dev.proc != nil, Latency: 0.01}
}

// Apply accepts constraints the shared device already satisfies; WEB-MEDIA
// resolves them first (mstream constraint resolution).
func (t *micTrack) Apply(mstream.Constraints) error { return nil }

// Stop releases this source; the device closes with its last source.
func (t *micTrack) Stop() {
	d := t.dev
	d.mu.Lock()
	if t.stopped {
		d.mu.Unlock()
		return
	}
	t.stopped = true
	t.sinks = nil
	live := 0
	for _, o := range d.tracks {
		if !o.stopped {
			live++
		}
	}
	d.mu.Unlock()
	if live == 0 {
		d.shutdown(nil)
	}
}

// end fires the ended callbacks once (device lost or engine closed).
func (t *micTrack) end() {
	t.endOnce.Do(func() {
		t.dev.mu.Lock()
		was := t.stopped
		t.stopped = true
		t.lost = !was
		cbs := append([]func(){}, t.onEnded...)
		t.dev.mu.Unlock()
		if was {
			return // track.stop() fires no ended event
		}
		for _, f := range cbs {
			f()
		}
	})
}

func (t *micTrack) OnEnded(fn func()) {
	if fn == nil {
		return
	}
	t.dev.mu.Lock()
	if t.lost {
		t.dev.mu.Unlock()
		fn() // the device was lost before the handler was installed
		return
	}
	t.onEnded = append(t.onEnded, fn)
	t.dev.mu.Unlock()
}

func (t *micTrack) OnMuted(fn func(muted bool)) {
	if fn == nil {
		return
	}
	t.dev.mu.Lock()
	t.onMuted = append(t.onMuted, fn)
	t.dev.mu.Unlock()
}

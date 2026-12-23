package webaudio

import (
	"math"
	"sync"
)

func (ctx *Context) addParam(n *Node, name string, def, lo, hi float64, rate AutomationRate) *Param {
	p := newParam(ctx, name, def, lo, hi, rate)
	p.owner = n
	n.params = append(n.params, p)
	return p
}

const maxFloat = math.MaxFloat32

// ---- GainNode ----

type gainProc struct{ gain *Param }

// NewGain creates a GainNode.
func (ctx *Context) NewGain() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	g := &gainProc{}
	n, err := ctx.newNode("GainNode", 1, 1, 2, ModeMax, InterpSpeakers, g)
	if err != nil {
		return nil, err
	}
	g.gain = ctx.addParam(n, "gain", 1, -maxFloat, maxFloat, ARate)
	return n, nil
}

func (g *gainProc) process(n *Node, in, out []*Bus, _ int64) {
	src, dst := in[0], out[0]
	dst.setChannels(src.Channels())
	if src.silent {
		dst.zero(src.Channels())
		return
	}
	dst.silent = false
	vals := g.gain.values[:]
	for c := range dst.ch {
		s, d := src.ch[c][:], dst.ch[c][:]
		if g.gain.constantValue {
			v := vals[0]
			for i := range d {
				d[i] = s[i] * v
			}
		} else {
			for i := range d {
				d[i] = s[i] * vals[i]
			}
		}
	}
}

// ---- Scheduled sources ----

// Scheduled is the AudioScheduledSourceNode state shared by sources.
type Scheduled struct {
	startFrame int64 // -1: not started
	stopFrame  int64 // -1: no stop scheduled
	ended      bool
	onEnded    func()
	n          *Node
}

func (s *Scheduled) init(n *Node) {
	s.startFrame, s.stopFrame, s.n = -1, -1, n
}

// Started reports whether start() was called.
func (s *Scheduled) Started() bool { return s.startFrame >= 0 }

// active implements tailer: started sources run until they end.
func (s *Scheduled) active() bool { return s.startFrame >= 0 && !s.ended }

func (s *Scheduled) timeToFrame(t float64) int64 {
	f := math.Ceil(t*s.n.ctx.rate - 1e-9)
	if f < 0 {
		return 0
	}
	if f > math.MaxInt64/2 {
		return math.MaxInt64 / 2
	}
	return int64(f)
}

// start schedules playback at context time t (mu held).
func (s *Scheduled) start(t float64) error {
	if s.startFrame >= 0 {
		return ErrInvalidState
	}
	if t < 0 || math.IsNaN(t) || math.IsInf(t, 0) {
		return ErrRange
	}
	s.startFrame = s.timeToFrame(t)
	s.n.ctx.activate(s.n)
	return nil
}

// stop schedules the end at context time t (mu held).
func (s *Scheduled) stop(t float64) error {
	if s.startFrame < 0 {
		return ErrInvalidState
	}
	if t < 0 || math.IsNaN(t) || math.IsInf(t, 0) {
		return ErrRange
	}
	s.stopFrame = s.timeToFrame(t)
	return nil
}

// span returns the part [a, b) of the quantum at frame that plays, and
// marks the source ended when the stop time has passed.
func (s *Scheduled) span(frame int64) (a, b int, play bool) {
	if s.startFrame < 0 || s.ended {
		return 0, 0, false
	}
	end := frame + Quantum
	if s.startFrame >= end {
		return 0, 0, false
	}
	a = int(max(0, s.startFrame-frame))
	b = Quantum
	if s.stopFrame >= 0 && s.stopFrame < end {
		b = int(max(0, s.stopFrame-frame))
		if b <= a {
			s.finish()
			return 0, 0, false
		}
		defer s.finish()
	}
	return a, b, true
}

func (s *Scheduled) finish() {
	if s.ended {
		return
	}
	s.ended = true
	if fn := s.onEnded; fn != nil {
		s.n.ctx.later(fn)
	}
}

// SourceNode is a scheduled source node (oscillator, buffer source,
// constant source).
type SourceNode interface {
	scheduled() *Scheduled
}

// Start calls start(when) on a source node.
func Start(n *Node, when float64) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	sn, ok := n.proc.(SourceNode)
	if !ok {
		return ErrInvalidState
	}
	if bs, ok := n.proc.(*bufferSource); ok {
		return bs.startAt(when, 0, -1)
	}
	return sn.scheduled().start(when)
}

// Stop calls stop(when) on a source node.
func Stop(n *Node, when float64) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	sn, ok := n.proc.(SourceNode)
	if !ok {
		return ErrInvalidState
	}
	return sn.scheduled().stop(when)
}

// OnEnded sets the callback run (on the script thread) when a source
// ends.
func OnEnded(n *Node, fn func()) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if sn, ok := n.proc.(SourceNode); ok {
		sn.scheduled().onEnded = fn
	}
}

// ---- ConstantSourceNode ----

type constantSource struct {
	Scheduled
	offset *Param
}

func (c *constantSource) scheduled() *Scheduled { return &c.Scheduled }

// NewConstantSource creates a ConstantSourceNode.
func (ctx *Context) NewConstantSource() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	cs := &constantSource{}
	n, err := ctx.newNode("ConstantSourceNode", 0, 1, 2, ModeMax, InterpSpeakers, cs)
	if err != nil {
		return nil, err
	}
	cs.init(n)
	cs.offset = ctx.addParam(n, "offset", 1, -maxFloat, maxFloat, ARate)
	return n, nil
}

func (c *constantSource) process(n *Node, _, out []*Bus, frame int64) {
	a, b, ok := c.span(frame)
	o := out[0]
	o.zero(1)
	if !ok {
		return
	}
	o.silent = false
	copy(o.ch[0][a:b], c.offset.values[a:b])
}

// ---- OscillatorNode ----

// Waveform types.
const (
	WaveSine     = "sine"
	WaveSquare   = "square"
	WaveSawtooth = "sawtooth"
	WaveTriangle = "triangle"
	WaveCustom   = "custom"
)

type oscillator struct {
	Scheduled
	freq, detune *Param
	typ          string
	wave         *PeriodicWave
	phase        float64 // cycles, [0,1)
}

func (o *oscillator) scheduled() *Scheduled { return &o.Scheduled }

// NewOscillator creates an OscillatorNode (type sine, 440 Hz).
func (ctx *Context) NewOscillator() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	o := &oscillator{typ: WaveSine}
	n, err := ctx.newNode("OscillatorNode", 0, 1, 2, ModeMax, InterpSpeakers, o)
	if err != nil {
		return nil, err
	}
	o.init(n)
	nyq := ctx.rate / 2
	o.freq = ctx.addParam(n, "frequency", 440, -nyq, nyq, ARate)
	o.detune = ctx.addParam(n, "detune", 0, -153600, 153600, ARate)
	return n, nil
}

// OscillatorType returns the type attribute.
func OscillatorType(n *Node) string {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if o, ok := n.proc.(*oscillator); ok {
		return o.typ
	}
	return ""
}

// SetOscillatorType sets a built-in type (ErrInvalidState for
// "custom": use SetPeriodicWave).
func SetOscillatorType(n *Node, typ string) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	o, ok := n.proc.(*oscillator)
	if !ok {
		return ErrInvalidState
	}
	switch typ {
	case WaveSine:
		o.wave = nil
	case WaveSquare, WaveSawtooth, WaveTriangle:
		o.wave = builtinWave(typ)
	case WaveCustom:
		return ErrInvalidState
	default:
		return nil // invalid enum values are ignored
	}
	o.typ = typ
	return nil
}

// SetPeriodicWave sets a custom waveform.
func SetPeriodicWave(n *Node, w *PeriodicWave) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if o, ok := n.proc.(*oscillator); ok && w != nil {
		o.wave = w
		o.typ = WaveCustom
	}
}

func (o *oscillator) process(n *Node, _, out []*Bus, frame int64) {
	a, b, ok := o.span(frame)
	ob := out[0]
	ob.zero(1)
	if !ok {
		return
	}
	ob.silent = false
	rate := n.ctx.rate
	d := ob.ch[0][:]
	fv, dv := o.freq.values[:], o.detune.values[:]
	nyq := rate / 2
	for i := a; i < b; i++ {
		f := float64(fv[i])
		if dt := dv[i]; dt != 0 {
			f *= math.Exp2(float64(dt) / 1200)
		}
		if f > nyq || f < -nyq || f != f {
			d[i] = 0 // spec: output silence outside the Nyquist range
			continue
		}
		if o.wave == nil {
			d[i] = float32(math.Sin(2 * math.Pi * o.phase))
		} else {
			d[i] = o.wave.sample(o.phase, math.Abs(f), rate)
		}
		o.phase += f / rate
		o.phase -= math.Floor(o.phase)
	}
}

// PeriodicWave is a band-limited wavetable set.
type PeriodicWave struct {
	real, imag []float64 // Fourier coefficients (index 0 ignored)
	normalize  bool
	mu         sync.Mutex
	tables     *waveTables // built on first use
}

// MaxPeriodicWaveCoefficients bounds custom waves.
const MaxPeriodicWaveCoefficients = 8192

const (
	waveTableSize   = 4096
	rangesPerOctave = 3
	numRanges       = 36 // covers 12 octaves of partial counts
)

type waveTables struct {
	tables [numRanges][]float32
	scale  float32
}

// NewPeriodicWave creates a custom wave from real and imag coefficients
// (equal lengths, at least 2, at most MaxPeriodicWaveCoefficients).
func NewPeriodicWave(real, imag []float32, disableNormalization bool) (*PeriodicWave, error) {
	if len(real) != len(imag) || len(real) < 2 || len(real) > MaxPeriodicWaveCoefficients {
		return nil, ErrIndexSize
	}
	w := &PeriodicWave{real: make([]float64, len(real)), imag: make([]float64, len(imag)), normalize: !disableNormalization}
	for i := range real {
		w.real[i] = float64(real[i])
		w.imag[i] = float64(imag[i])
	}
	return w, nil
}

var (
	builtinMu    sync.Mutex
	builtinWaves = map[string]*PeriodicWave{}
)

// builtinWave returns the shared PeriodicWave of a standard type, with
// the coefficients the spec defines.
func builtinWave(typ string) *PeriodicWave {
	builtinMu.Lock()
	defer builtinMu.Unlock()
	if w := builtinWaves[typ]; w != nil {
		return w
	}
	const n = waveTableSize / 2
	w := &PeriodicWave{real: make([]float64, n), imag: make([]float64, n), normalize: true}
	for k := 1; k < n; k++ {
		fk := float64(k)
		var b float64
		switch typ {
		case WaveSquare:
			if k%2 == 1 {
				b = 4 / (math.Pi * fk)
			}
		case WaveSawtooth:
			b = 2 / (math.Pi * fk)
			if k%2 == 0 {
				b = -b
			}
		case WaveTriangle:
			if k%2 == 1 {
				b = 8 / (math.Pi * math.Pi * fk * fk)
				if (k/2)%2 == 1 {
					b = -b
				}
			}
		}
		w.imag[k] = b
	}
	builtinWaves[typ] = w
	return w
}

// tablesFor builds (once; they do not depend on the rate) the
// band-limited tables: table r keeps the partials below Nyquist for
// fundamentals in range r. One inverse FFT per range (36 x 4096 points:
// a few ms), so custom waves cannot stall the render thread.
func (w *PeriodicWave) tablesFor(float64) *waveTables {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tables != nil {
		return w.tables
	}
	t := &waveTables{scale: 1}
	maxPartials := min(len(w.real)-1, waveTableSize/2-1)
	re, im := make([]float64, waveTableSize), make([]float64, waveTableSize)
	var peak float64
	for r := 0; r < numRanges; r++ {
		// Range r covers partial counts maxPartials / 2^(r/rangesPerOctave).
		np := int(float64(maxPartials) / math.Exp2(float64(r)/rangesPerOctave))
		if np < 1 {
			np = 1
		}
		// x[i] = sum a_k cos(2 pi k i/N) + b_k sin(2 pi k i/N)
		//      = Re(FFT(a + j b)[i]) with the forward (e^-j) transform.
		clear(re)
		clear(im)
		for k := 1; k <= np; k++ {
			re[k], im[k] = w.real[k], w.imag[k]
		}
		fft(re, im)
		if r == 0 {
			for _, v := range re {
				peak = math.Max(peak, math.Abs(v))
			}
		}
		t.tables[r] = make([]float32, waveTableSize+1)
		for i, v := range re {
			t.tables[r][i] = float32(v)
		}
		t.tables[r][waveTableSize] = t.tables[r][0]
	}
	if w.normalize && peak > 0 {
		t.scale = float32(1 / peak)
	}
	w.tables = t
	return t
}

// sample returns the wave at phase (cycles) for fundamental f.
func (w *PeriodicWave) sample(phase, f, rate float64) float32 {
	t := w.tablesFor(rate)
	maxPartials := float64(min(len(w.real)-1, waveTableSize/2-1))
	// Highest partial allowed: nyquist / f.
	allowed := rate / 2 / math.Max(f, 1e-9)
	r := 0
	if allowed < maxPartials {
		r = int(math.Ceil(math.Log2(maxPartials/allowed) * rangesPerOctave))
		r = min(r, numRanges-1)
	}
	tab := t.tables[r]
	x := phase * waveTableSize
	i := int(x)
	if i >= waveTableSize {
		i = waveTableSize - 1
	}
	fr := float32(x - float64(i))
	return (tab[i] + fr*(tab[i+1]-tab[i])) * t.scale
}

// ---- AudioBufferSourceNode ----

type bufferSource struct {
	Scheduled
	buf                *Buffer
	rate, detune       *Param
	loop               bool
	loopStart, loopEnd float64
	offset             float64 // start offset (s)
	duration           float64 // -1: until the end
	pos                float64 // read position in buffer frames
	played             float64 // seconds of buffer time played (for duration)
	begun              bool
}

func (b *bufferSource) scheduled() *Scheduled { return &b.Scheduled }

// NewBufferSource creates an AudioBufferSourceNode.
func (ctx *Context) NewBufferSource() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	bs := &bufferSource{duration: -1}
	n, err := ctx.newNode("AudioBufferSourceNode", 0, 1, 2, ModeMax, InterpSpeakers, bs)
	if err != nil {
		return nil, err
	}
	bs.init(n)
	bs.rate = ctx.addParam(n, "playbackRate", 1, -maxFloat, maxFloat, KRate)
	bs.rate.FixedRate = true
	bs.detune = ctx.addParam(n, "detune", 0, -maxFloat, maxFloat, KRate)
	bs.detune.FixedRate = true
	return n, nil
}

// SetBuffer sets the buffer (once non-nil it cannot be replaced:
// ErrInvalidState). The caller passes a snapshot it no longer mutates.
func SetBuffer(n *Node, b *Buffer) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	bs, ok := n.proc.(*bufferSource)
	if !ok {
		return ErrInvalidState
	}
	if bs.buf != nil && b != nil {
		return ErrInvalidState
	}
	bs.buf = b
	return nil
}

// SetLoop sets loop, loopStart and loopEnd.
func SetLoop(n *Node, loop bool, start, end float64) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if bs, ok := n.proc.(*bufferSource); ok {
		bs.loop = loop
		if !math.IsNaN(start) && !math.IsInf(start, 0) {
			bs.loopStart = start
		}
		if !math.IsNaN(end) && !math.IsInf(end, 0) {
			bs.loopEnd = end
		}
	}
}

// StartBuffer calls start(when, offset, duration) (duration < 0: none).
func StartBuffer(n *Node, when, offset, duration float64) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	bs, ok := n.proc.(*bufferSource)
	if !ok {
		return ErrInvalidState
	}
	return bs.startAt(when, offset, duration)
}

func (b *bufferSource) startAt(when, offset, duration float64) error {
	if offset < 0 || math.IsNaN(offset) || math.IsInf(offset, 0) || math.IsNaN(duration) || math.IsInf(duration, 1) && duration > 0 {
		return ErrRange
	}
	if err := b.start(when); err != nil {
		return err
	}
	b.offset = offset
	b.duration = duration
	return nil
}

func (b *bufferSource) process(n *Node, _, out []*Bus, frame int64) {
	o := out[0]
	a, e, ok := b.span(frame)
	nch := 1
	if b.buf != nil {
		nch = b.buf.Channels()
	}
	o.zero(nch)
	if !ok {
		return
	}
	if b.buf == nil {
		return // plays silence until stopped
	}
	buf := b.buf
	if !b.begun {
		b.begun = true
		b.pos = b.offset * buf.Rate
		if b.loop {
			ls, le := b.loopBounds()
			if b.pos >= le {
				b.pos = ls + math.Mod(b.pos-ls, math.Max(le-ls, 1))
			}
		}
	}
	ratio := float64(b.rate.values[0]) * math.Exp2(float64(b.detune.values[0])/1200)
	if ratio != ratio || math.IsInf(ratio, 0) {
		ratio = 0
	}
	step := ratio * buf.Rate / n.ctx.rate
	o.silent = false
	length := float64(buf.Length)
	ls, le := b.loopBounds()
	for i := a; i < e; i++ {
		if b.duration >= 0 && b.played >= b.duration {
			b.finish()
			break
		}
		p := b.pos
		if !b.loop && (p >= length || p < 0) {
			b.finish()
			break
		}
		// Linear interpolation between neighbouring frames.
		i0 := int(math.Floor(p))
		fr := float32(p - float64(i0))
		i1 := i0 + 1
		if b.loop && float64(i1) >= le {
			i1 = int(ls)
		}
		for c := 0; c < nch; c++ {
			d := buf.Data[c]
			var v0, v1 float32
			if i0 >= 0 && i0 < buf.Length {
				v0 = d[i0]
			}
			if i1 >= 0 && i1 < buf.Length {
				v1 = d[i1]
			}
			o.ch[c][i] = v0 + fr*(v1-v0)
		}
		b.pos += step
		b.played += math.Abs(step) / buf.Rate
		if b.loop {
			span := le - ls
			if span <= 0 {
				b.pos = ls
			} else if b.pos >= le {
				b.pos -= span * math.Floor((b.pos-ls)/span)
			} else if b.pos < ls && step < 0 {
				b.pos += span * math.Ceil((ls-b.pos)/span)
			}
		}
	}
}

// loopBounds returns the loop region in buffer frames.
func (b *bufferSource) loopBounds() (float64, float64) {
	length := float64(b.buf.Length)
	ls, le := b.loopStart*b.buf.Rate, b.loopEnd*b.buf.Rate
	if !(b.loopStart >= 0 && b.loopEnd > 0 && b.loopStart < b.loopEnd) {
		ls, le = 0, length
	}
	ls = math.Max(0, math.Min(ls, length))
	le = math.Max(0, math.Min(le, length))
	if le <= ls {
		ls, le = 0, length
	}
	return ls, le
}

// ---- AnalyserNode ----

type analyser struct {
	fftSize   int
	minDB     float64
	maxDB     float64
	smoothing float64
	ring      []float32 // last maxFFT samples (mono down-mix)
	w         int
	smooth    []float64 // smoothed magnitudes
	lastFrame int64     // frame of the last frequency analysis
}

// MaxFFTSize and MinFFTSize bound AnalyserNode.fftSize.
const (
	MinFFTSize = 32
	MaxFFTSize = 32768
)

// NewAnalyser creates an AnalyserNode.
func (ctx *Context) NewAnalyser() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	an := &analyser{fftSize: 2048, minDB: -100, maxDB: -30, smoothing: 0.8, ring: make([]float32, MaxFFTSize), lastFrame: -1}
	n, err := ctx.newNode("AnalyserNode", 1, 1, 2, ModeMax, InterpSpeakers, an)
	if err != nil {
		return nil, err
	}
	return n, nil
}

func (a *analyser) active() bool { return false }

func (a *analyser) process(n *Node, in, out []*Bus, _ int64) {
	src := in[0]
	o := out[0]
	o.setChannels(src.Channels())
	o.silent = src.silent
	for c := range o.ch {
		o.ch[c] = src.ch[c]
	}
	// Down-mix to mono into the ring.
	inv := 1 / float32(src.Channels())
	for i := 0; i < Quantum; i++ {
		var v float32
		for c := range src.ch {
			v += src.ch[c][i]
		}
		a.ring[a.w] = v * inv
		a.w = (a.w + 1) % len(a.ring)
	}
}

// Analyser gives access to an AnalyserNode's settings and data.
type Analyser struct{ n *Node }

// AsAnalyser returns the analyser view of n (ok=false for other nodes).
func AsAnalyser(n *Node) (Analyser, bool) {
	_, ok := n.proc.(*analyser)
	return Analyser{n}, ok
}

func (x Analyser) a() *analyser { return x.n.proc.(*analyser) }

// FFTSize returns fftSize.
func (x Analyser) FFTSize() int {
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	return x.a().fftSize
}

// SetFFTSize sets fftSize (power of two in 32..32768, else ErrIndexSize).
func (x Analyser) SetFFTSize(s int) error {
	if s < MinFFTSize || s > MaxFFTSize || s&(s-1) != 0 {
		return ErrIndexSize
	}
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	a := x.a()
	a.fftSize = s
	a.smooth = nil
	return nil
}

// Decibels returns minDecibels and maxDecibels.
func (x Analyser) Decibels() (lo, hi float64) {
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	return x.a().minDB, x.a().maxDB
}

// SetDecibels sets the range (ErrIndexSize unless lo < hi).
func (x Analyser) SetDecibels(lo, hi float64) error {
	if !(lo < hi) {
		return ErrIndexSize
	}
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	x.a().minDB, x.a().maxDB = lo, hi
	return nil
}

// Smoothing returns smoothingTimeConstant.
func (x Analyser) Smoothing() float64 {
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	return x.a().smoothing
}

// SetSmoothing sets smoothingTimeConstant (0..1, else ErrIndexSize).
func (x Analyser) SetSmoothing(s float64) error {
	if !(s >= 0 && s <= 1) {
		return ErrIndexSize
	}
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	x.a().smoothing = s
	return nil
}

// TimeDomain copies the most recent min(len(dst), fftSize) samples.
func (x Analyser) TimeDomain(dst []float32) {
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	a := x.a()
	n := min(len(dst), a.fftSize)
	start := (a.w - a.fftSize + len(a.ring)) % len(a.ring)
	for i := 0; i < n; i++ {
		dst[i] = a.ring[(start+i)%len(a.ring)]
	}
}

// Frequency computes the smoothed spectrum in dB into dst (len up to
// fftSize/2). Smoothing advances once per render quantum, as browsers
// do when the method is called repeatedly within one quantum.
func (x Analyser) Frequency(dst []float64) {
	x.n.ctx.mu.Lock()
	defer x.n.ctx.mu.Unlock()
	a := x.a()
	N := a.fftSize
	bins := N / 2
	if len(a.smooth) != bins {
		a.smooth = make([]float64, bins)
		a.lastFrame = -1
	}
	if a.lastFrame != x.n.ctx.frame {
		a.lastFrame = x.n.ctx.frame
		re := make([]float64, N)
		im := make([]float64, N)
		start := (a.w - N + len(a.ring)) % len(a.ring)
		for i := 0; i < N; i++ {
			// Blackman window (spec).
			const alpha = 0.16
			a0, a1, a2 := (1-alpha)/2, 0.5, alpha/2
			w := a0 - a1*math.Cos(2*math.Pi*float64(i)/float64(N)) + a2*math.Cos(4*math.Pi*float64(i)/float64(N))
			re[i] = float64(a.ring[(start+i)%len(a.ring)]) * w
		}
		fft(re, im)
		for k := 0; k < bins; k++ {
			mag := math.Hypot(re[k], im[k]) / float64(N)
			a.smooth[k] = a.smoothing*a.smooth[k] + (1-a.smoothing)*mag
		}
	}
	for k := 0; k < min(len(dst), bins); k++ {
		v := a.smooth[k]
		if v <= 0 {
			dst[k] = math.Inf(-1)
		} else {
			dst[k] = 20 * math.Log10(v)
		}
	}
}

// fft is an in-place iterative radix-2 complex FFT (len power of two).
func fft(re, im []float64) {
	n := len(re)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		ang := -2 * math.Pi / float64(size)
		wr, wi := math.Cos(ang), math.Sin(ang)
		for start := 0; start < n; start += size {
			cr, ci := 1.0, 0.0
			for k := 0; k < size/2; k++ {
				a, b := start+k, start+k+size/2
				tr := re[b]*cr - im[b]*ci
				ti := re[b]*ci + im[b]*cr
				re[b], im[b] = re[a]-tr, im[a]-ti
				re[a], im[a] = re[a]+tr, im[a]+ti
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}

// LoopState returns an AudioBufferSourceNode's loop, loopStart and
// loopEnd.
func LoopState(n *Node) (bool, float64, float64) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if bs, ok := n.proc.(*bufferSource); ok {
		return bs.loop, bs.loopStart, bs.loopEnd
	}
	return false, 0, 0
}

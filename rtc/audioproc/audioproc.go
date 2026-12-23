package audioproc

import (
	"errors"
	"math"
	"sync"
	"time"
)

// Config selects the sample format and the processing stages.
type Config struct {
	SampleRate      int // 8000, 16000, 24000, 32000 or 48000
	CaptureChannels int // 1..MaxChannels; processing runs on the downmix and writes it to every channel
	RenderChannels  int // 1..MaxChannels; 0 means 1

	EchoCancellation, NoiseSuppression, AutoGainControl, HighPass bool

	// OS says which stages the capture backend's OS path already performs;
	// those stages are skipped here even when requested above.
	OS OSProcessing
}

// Stats reports the canceller's state for getStats (media-source stats:
// echoReturnLoss, echoReturnLossEnhancement) and diagnostics. Levels in dB.
type Stats struct {
	ERL                             float64       // echo return loss: render level over echo level in the capture
	ERLE                            float64       // echo return loss enhancement of the whole chain (linear filter + suppression)
	LinearERLE                      float64       // ERLE of the linear filter alone
	Delay                           time.Duration // estimated render-to-capture delay
	DelayLocked                     bool          // the delay comes from the estimator, not from the caller's hint
	ResidualEchoLikelihood          float64       // 0..1, last frame
	ResidualEchoLikelihoodRecentMax float64       // 0..1, max over about the last second
	Converged                       bool          // the linear filter removes at least 6 dB
	GainDB                          float64       // gain control's digital gain
	SpeechLevelDBFS                 float64
	NoiseLevelDBFS                  float64
	Voice                           bool // last frame
	CaptureFrames                   uint64
	RenderFrames                    uint64
	DelayChanges                    uint64
	Divergences                     uint64
	RenderStalls                    uint64 // capture ran ahead of render (render padded with silence)
	RenderSkips                     uint64 // render ran ahead of capture (old render dropped)
	BadFrames                       uint64 // frames with the wrong length or non-finite samples
}

// Limits.
const (
	MaxChannels  = 8
	maxRenderLen = 100 // ms: longest AnalyzeRender frame accepted
)

var (
	ErrSampleRate = errors.New("audioproc: unsupported sample rate")
	ErrChannels   = errors.New("audioproc: unsupported channel count")
)

// Processor is the capture-path audio processing module. AnalyzeRender and
// ProcessCapture may be called from different goroutines (the render loop
// and the capture loop); SetConfig and Stats from any goroutine.
// ProcessCapture does not allocate in steady state.
type Processor struct {
	procMu sync.Mutex // serializes ProcessCapture and SetConfig
	c      *core

	mu       sync.Mutex // guards the render ring
	ring     []float32
	mask     int64
	w        int64 // render samples written
	renderCh int
	rframes  uint64
	rscratch []float32

	statsMu sync.Mutex
	stats   Stats
}

func validate(c *Config) error {
	switch c.SampleRate {
	case 8000, 16000, 24000, 32000, 48000:
	default:
		return ErrSampleRate
	}
	if c.RenderChannels == 0 {
		c.RenderChannels = 1
	}
	if c.CaptureChannels < 1 || c.CaptureChannels > MaxChannels || c.RenderChannels < 1 || c.RenderChannels > MaxChannels {
		return ErrChannels
	}
	return nil
}

// New returns a processor for c.
func New(c Config) (*Processor, error) {
	if err := validate(&c); err != nil {
		return nil, err
	}
	p := &Processor{}
	p.install(c)
	return p, nil
}

func ringSize(rate int) int {
	n := 1
	for n < rate*6/5 {
		n <<= 1
	}
	return n
}

// install builds the processing state for c (allocates; caller holds procMu
// or is New).
func (p *Processor) install(c Config) {
	nc := newCore(c)
	ring := make([]float32, ringSize(c.SampleRate))
	p.mu.Lock()
	p.ring, p.mask, p.w, p.renderCh = ring, int64(len(ring)-1), 0, c.RenderChannels
	p.rscratch = make([]float32, 0, c.SampleRate*maxRenderLen/1000)
	p.mu.Unlock()
	p.c = nc
}

// SetConfig changes the configuration. Changing only the stage switches
// keeps the adapted state; a new sample rate or channel layout restarts.
func (p *Processor) SetConfig(c Config) error {
	if err := validate(&c); err != nil {
		return err
	}
	p.procMu.Lock()
	defer p.procMu.Unlock()
	old := p.c.cfg
	if old.SampleRate != c.SampleRate || old.CaptureChannels != c.CaptureChannels || old.RenderChannels != c.RenderChannels {
		p.install(c)
		return nil
	}
	p.c.setFlags(c)
	return nil
}

// AnalyzeRender records 10 ms (any length up to 100 ms is accepted) of
// interleaved audio that is about to be played, as the echo reference.
// Frames whose length is not a multiple of RenderChannels are ignored.
func (p *Processor) AnalyzeRender(frame []float32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch := p.renderCh
	if ch <= 0 || len(frame)%ch != 0 {
		return
	}
	n := len(frame) / ch
	if n == 0 || n > cap(p.rscratch) {
		return
	}
	inv := 1 / float32(ch)
	for i := 0; i < n; i++ {
		var s float32
		for c := 0; c < ch; c++ {
			s += frame[i*ch+c]
		}
		s *= inv
		if s != s || s > 4 || s < -4 { // NaN or out of range (incl. infinities)
			if s != s {
				s = 0
			} else if s > 4 {
				s = 4
			} else {
				s = -4
			}
		}
		p.ring[(p.w+int64(i))&p.mask] = s
	}
	p.w += int64(n)
	p.rframes++
}

// ProcessCapture processes one 10 ms frame of interleaved capture audio in
// place. streamDelay is the caller's estimate of the time between a render
// frame's AnalyzeRender and its echo reaching ProcessCapture (render buffer
// plus capture buffer latency); it seeds the delay estimator. The result
// reports voice activity.
func (p *Processor) ProcessCapture(frame []float32, streamDelay time.Duration) (voice bool) {
	p.procMu.Lock()
	defer p.procMu.Unlock()
	c := p.c
	if len(frame) != c.n*c.cfg.CaptureChannels {
		for i, v := range frame {
			frame[i] = sanitizeOut(v)
		}
		c.badFrames++
		p.publish(c)
		return false
	}
	voice = c.processFrame(p, frame, streamDelay)
	p.publish(c)
	return voice
}

// Stats returns a snapshot of the processor state.
func (p *Processor) Stats() Stats {
	p.statsMu.Lock()
	defer p.statsMu.Unlock()
	s := p.stats
	p.mu.Lock()
	s.RenderFrames = p.rframes
	p.mu.Unlock()
	return s
}

func (p *Processor) publish(c *core) {
	p.statsMu.Lock()
	c.fillStats(&p.stats)
	p.statsMu.Unlock()
}

func sanitizeOut(v float32) float32 {
	if v != v {
		return 0
	}
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

// readRender copies render samples [from, from+len(dst)) into dst; samples
// not written yet or already overwritten read as zero. Caller holds p.mu.
func (p *Processor) readRender(from int64, dst []float64) {
	oldest := p.w - int64(len(p.ring))
	for i := range dst {
		idx := from + int64(i)
		if idx >= p.w || idx < oldest || idx < 0 {
			dst[i] = 0
			continue
		}
		dst[i] = float64(p.ring[idx&p.mask])
	}
}

// ---------------------------------------------------------------------------

const (
	partitionsMS   = 220 // linear filter length
	renderLeadMS   = 200 // render may run this far ahead of capture before we skip
	renderStallMS  = 60  // capture may run this far ahead of render before we pad
	renderActiveDB = -70.0
)

type core struct {
	cfg  Config
	n    int
	rate int

	aecOn, nsOn, agcOn, hpOn bool

	hp [2]biquad

	aec *echoCanceller
	dly *delayEstimator
	sup *suppressor
	ag  *agc

	d      []float64 // mono capture
	xblk   []float64 // 2n aligned render for the filter
	xdly   []float64 // n render samples for the delay estimator
	xal    []float64 // n render samples aligned with the echo (for suppression)
	outBuf []float64

	started    bool
	r          int64 // read pointer in render samples
	align      int   // filter alignment A (samples behind r)
	delay      int   // current delay estimate (samples)
	locked     bool
	pendDelay  int
	havePend   bool
	margin     int
	jest       int // render lag of the delay estimator stream
	maxDelay   int
	lastHint   int
	activeThr  float64
	renderSecs float64 // seconds of far-end activity seen

	// stats
	frames, delayChanges, stalls, skips, badFrames, pathChanges uint64
	sdd, sout, srender                                          float64 // smoothed powers during far-end single talk
	resMax                                                      [100]float64
	resIdx                                                      int
	lastVoice                                                   bool
	voiceHang                                                   int
}

func newCore(c Config) *core {
	n := c.SampleRate / 100
	k := &core{cfg: c, n: n, rate: c.SampleRate}
	parts := (partitionsMS*c.SampleRate/1000 + n - 1) / n
	k.aec = newEchoCanceller(n, parts)
	k.dly = newDelayEstimator(c.SampleRate)
	k.sup = newSuppressor(n, c.SampleRate)
	k.ag = newAGC(n, c.SampleRate)
	k.d = make([]float64, n)
	k.xblk = make([]float64, 2*n)
	k.xdly = make([]float64, n)
	k.xal = make([]float64, n)
	k.outBuf = make([]float64, n)
	k.margin = n + n/2
	k.jest = n
	k.maxDelay = dlyMaxLag*k.dly.q + k.jest
	k.activeThr = float64(n) * math.Pow(10, renderActiveDB/10)
	k.hp[0] = highPassBiquad(80, float64(c.SampleRate), bwQ1)
	k.hp[1] = highPassBiquad(80, float64(c.SampleRate), bwQ2)
	k.setFlags(c)
	return k
}

func (k *core) setFlags(c Config) {
	aec := c.EchoCancellation && !c.OS.EchoCancelled
	ns := c.NoiseSuppression && !c.OS.NoiseSuppressed
	if (aec || ns) != (k.aecOn || k.nsOn) {
		k.sup.reset()
	}
	if aec && !k.aecOn {
		k.dly.reset()
		k.locked = false
	}
	if c.AutoGainControl && !c.OS.GainControlled && !k.agcOn {
		k.ag.reset()
	}
	k.aecOn, k.nsOn = aec, ns
	k.agcOn = c.AutoGainControl && !c.OS.GainControlled
	k.hpOn = c.HighPass
	k.cfg.EchoCancellation, k.cfg.NoiseSuppression = c.EchoCancellation, c.NoiseSuppression
	k.cfg.AutoGainControl, k.cfg.HighPass, k.cfg.OS = c.AutoGainControl, c.HighPass, c.OS
}

func (k *core) processFrame(p *Processor, frame []float32, streamDelay time.Duration) bool {
	n, ch := k.n, k.cfg.CaptureChannels
	k.frames++
	if !k.aecOn && !k.nsOn && !k.agcOn && !k.hpOn {
		// Nothing to do: keep the channels as they are (sanitized), but
		// keep the render read pointer moving.
		for i, v := range frame {
			frame[i] = sanitizeOut(v)
		}
		if k.started {
			k.r += int64(n)
		}
		k.lastVoice = false
		return false
	}
	// Downmix and sanitize.
	inv := 1 / float64(ch)
	saturated, bad := false, false
	for i := 0; i < n; i++ {
		var s float64
		for c := 0; c < ch; c++ {
			v := float64(frame[i*ch+c])
			if !finite(v) {
				v, bad = 0, true
			}
			s += v
		}
		s *= inv
		if s > 4 {
			s = 4
		} else if s < -4 {
			s = -4
		}
		if s >= 0.999 || s <= -0.999 {
			saturated = true
		}
		k.d[i] = s
	}
	if bad {
		k.badFrames++
	}
	if k.hpOn {
		for i := 0; i < n; i++ {
			k.d[i] = k.hp[1].step(k.hp[0].step(k.d[i]))
		}
		k.hp[0].flush()
		k.hp[1].flush()
	}

	out := k.d
	if k.aecOn {
		k.echoPath(p, streamDelay, saturated)
	}
	if k.aecOn || k.nsOn {
		e := k.d
		if k.aecOn {
			e = k.aec.ef
		}
		k.sup.process(e, k.aec.yf, k.xal, k.aecOn, k.nsOn)
		out = k.sup.out
	} else {
		k.sup.voiceProb = 0
	}
	if !allFinite(out) { // defence in depth: inputs are sanitized above
		clear(out)
		k.aec.reset()
		k.sup.reset()
		k.badFrames++
	}
	copy(k.outBuf, out)
	voiceP := k.sup.voiceProb
	if !k.aecOn && !k.nsOn {
		voiceP = k.energyVAD()
	}
	nv := k.sup.noisePow
	if k.nsOn {
		nv *= k.sup.nsFloor * k.sup.nsFloor
	}
	if k.agcOn {
		echo := k.aecOn && k.srender > k.activeThr && k.sup.resEchoLikely > 0.02
		k.ag.process(k.outBuf, voiceP, nv, true, echo)
	}
	// Single-talk power tracking for ERLE (output vs capture).
	if k.aecOn && k.aec.frames > 0 {
		var dd, oo float64
		for i := 0; i < n; i++ {
			dd += k.d[i] * k.d[i]
			oo += k.outBuf[i] * k.outBuf[i]
		}
		if k.srender > k.activeThr && voiceP < 0.5 {
			k.sdd = 0.95*k.sdd + 0.05*dd
			k.sout = 0.95*k.sout + 0.05*oo
		}
	}
	for i := 0; i < n; i++ {
		v := float32(k.outBuf[i])
		v = sanitizeOut(v)
		for c := 0; c < ch; c++ {
			frame[i*ch+c] = v
		}
	}
	voice := voiceP > 0.5
	if voice {
		k.voiceHang = 15
	} else if k.voiceHang > 0 {
		k.voiceHang--
		voice = true
	}
	k.lastVoice = voice
	k.resMax[k.resIdx%len(k.resMax)] = k.sup.resEchoLikely
	k.resIdx++
	return voice
}

// energyVAD is the fallback voice detector when no spectral stage runs.
func (k *core) energyVAD() float64 {
	var e float64
	for _, v := range k.d {
		e += v * v
	}
	db := 10 * math.Log10(e/float64(k.n)+1e-12)
	if db > -50 {
		return 1
	}
	return 0
}

// echoPath aligns the render reference, runs the delay estimator and the
// linear filter.
func (k *core) echoPath(p *Processor, streamDelay time.Duration, saturated bool) {
	n := k.n
	hint := int(streamDelay.Seconds() * float64(k.rate))
	if hint < 0 || streamDelay > 2*time.Second {
		hint = 0
	}
	if hint > k.maxDelay {
		hint = k.maxDelay
	}
	p.mu.Lock()
	if !k.started {
		k.started = true
		k.r = p.w
		k.delay = hint
		k.lastHint = hint
		k.align = max(0, hint-k.margin)
	} else {
		k.r += int64(n)
	}
	lead := p.w - k.r
	if lead > int64(renderLeadMS*k.rate/1000) {
		jump := lead - int64(n)
		k.r += jump
		k.skips++
		k.delay += int(jump)
		if k.delay > k.maxDelay {
			k.delay = k.maxDelay
		}
		k.dly.soften()
	} else if -lead > int64(renderStallMS*k.rate/1000) {
		for p.w < k.r {
			p.ring[p.w&p.mask] = 0
			p.w++
		}
		k.stalls++
	}
	p.readRender(k.r-int64(k.jest+n), k.xdly)
	p.mu.Unlock()

	// Delay estimation. A new estimate that would move the filter is taken
	// only when the filter is not doing well where it is: a converged
	// filter is better evidence of where the echo is than a peak.
	if k.dly.push(k.xdly, k.d) {
		if est := k.dly.estimate(); est >= 0 {
			k.pendDelay, k.havePend = est+k.jest, true
		}
	} else if !k.locked && !k.havePend && absInt(hint-k.lastHint) >= n {
		k.delay = hint
		k.lastHint = hint
	}
	if k.havePend {
		// Inside the filter's window a new estimate only refines the
		// reported delay; outside it, it must be a real move (more than two
		// blocks) to re-align the filter, so the estimator wavering between
		// the direct sound and an early reflection costs nothing.
		// A converged filter (6 dB or better) is not moved at all: it is
		// better evidence of where the echo is than the estimator.
		pp := k.pendDelay - k.align
		switch {
		case k.inWindow(pp) || !k.locked:
			k.delay, k.locked, k.havePend = k.pendDelay, true, false
		case absInt(k.pendDelay-k.delay) <= 2*n:
			k.havePend = false
		case k.aec.erleLin < 4:
			k.delay, k.havePend = k.pendDelay, false
		}
	}
	// Re-align the filter when the echo would sit outside its comfortable
	// window, by whole partitions so the adapted coefficients carry over.
	pos := k.delay - k.align
	if !k.inWindow(pos) {
		shift := int(math.Round(float64(pos-k.margin) / float64(n)))
		if k.align+shift*n < 0 {
			shift = -k.align / n
		}
		if shift != 0 {
			k.align += shift * n
			k.aec.shift(-shift) // the reference moved later: the echo sits earlier in the filter
			k.delayChanges++
			p.mu.Lock()
			for i := 0; i < k.aec.p; i++ { // partition i becomes i+1 blocks old after this frame's insert
				p.readRender(k.r-int64(k.align+(i+3)*n), k.xblk)
				k.aec.setHistory(i, k.xblk)
			}
			p.mu.Unlock()
			k.aec.recomputeSx()
		}
	}
	p.mu.Lock()
	p.readRender(k.r-int64(k.align+2*n), k.xblk)
	p.readRender(k.r-int64(k.delay+n), k.xal)
	p.mu.Unlock()
	var xe float64
	for _, v := range k.xblk[n:] {
		xe += v * v
	}
	k.srender = 0.9*k.srender + 0.1*xe
	k.aec.process(k.d, k.xblk, xe > k.activeThr, saturated)
	if xe > k.activeThr {
		k.renderSecs += float64(n) / float64(k.rate)
	}
	// After a few seconds of far-end activity (or once the filter has
	// adapted) the suppressor trusts the filter's view of how strong the
	// echo path is.
	k.sup.capOn = k.aec.adapted || k.renderSecs > 3
	if k.sup.capOn {
		k.aec.pathGain(k.sup.hgain)
		k.sup.erleHold = math.Max(1, k.aec.erleHold)
	}
	if k.aec.pathChanged {
		k.aec.pathChanged = false
		k.sup.pathChanged()
		k.dly.pathChanged()
		k.pathChanges++
	}
}

func allFinite(v []float64) bool {
	for _, x := range v {
		if !finite(x) {
			return false
		}
	}
	return true
}

// inWindow reports whether an echo pos samples into the filter leaves it
// enough room before (estimation error) and after (the reverberant tail).
func (k *core) inWindow(pos int) bool { return pos >= k.n/4 && pos <= 5*k.n }

func powDB(v float64) float64 { return 10 * math.Log10(v+1e-20) }

func (k *core) fillStats(s *Stats) {
	s.CaptureFrames = k.frames
	s.BadFrames = k.badFrames
	s.Delay = time.Duration(float64(k.delay) / float64(k.rate) * float64(time.Second))
	s.DelayLocked = k.locked
	s.DelayChanges = k.delayChanges
	s.RenderStalls, s.RenderSkips = k.stalls, k.skips
	s.Voice = k.lastVoice
	s.GainDB = k.ag.gainDB
	s.SpeechLevelDBFS = k.ag.levelDB
	s.NoiseLevelDBFS = powDB(k.sup.noisePow)
	s.ResidualEchoLikelihood = k.sup.resEchoLikely
	m := 0.0
	for _, v := range k.resMax {
		m = math.Max(m, v)
	}
	s.ResidualEchoLikelihoodRecentMax = m
	if k.aecOn {
		s.LinearERLE = powDB(k.aec.erleLin)
		s.Converged = k.aec.erleLin > 4
		s.Divergences = uint64(k.aec.divergences)
		if k.sout > 0 {
			s.ERLE = powDB(k.sdd / k.sout)
		}
		if k.sdd > 0 && k.srender > 0 {
			s.ERL = powDB(k.srender / k.sdd)
		}
	} else {
		s.LinearERLE, s.ERLE, s.ERL, s.Converged = 0, 0, 0, false
	}
}

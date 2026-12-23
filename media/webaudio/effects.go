package webaudio

import (
	"math"
	"math/cmplx"
)

// ---- BiquadFilterNode ----

// Biquad filter types.
var BiquadTypes = []string{"lowpass", "highpass", "bandpass", "lowshelf", "highshelf", "peaking", "notch", "allpass"}

type biquad struct {
	typ                   string
	freq, detune, q, gain *Param
	// per-channel state (direct form I)
	x1, x2, y1, y2 []float64
}

// NewBiquadFilter creates a BiquadFilterNode (lowpass, 350 Hz).
func (ctx *Context) NewBiquadFilter() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	b := &biquad{typ: "lowpass"}
	n, err := ctx.newNode("BiquadFilterNode", 1, 1, 2, ModeMax, InterpSpeakers, b)
	if err != nil {
		return nil, err
	}
	nyq := ctx.rate / 2
	b.freq = ctx.addParam(n, "frequency", 350, 0, nyq, ARate)
	b.detune = ctx.addParam(n, "detune", 0, -153600, 153600, ARate)
	b.q = ctx.addParam(n, "Q", 1, -maxFloat, maxFloat, ARate)
	b.gain = ctx.addParam(n, "gain", 0, -maxFloat, 1541, ARate)
	return n, nil
}

// BiquadType returns the filter type.
func BiquadType(n *Node) string {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if b, ok := n.proc.(*biquad); ok {
		return b.typ
	}
	return ""
}

// SetBiquadType sets the filter type (unknown names are ignored).
func SetBiquadType(n *Node, typ string) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	b, ok := n.proc.(*biquad)
	if !ok {
		return
	}
	for _, t := range BiquadTypes {
		if t == typ {
			b.typ = typ
		}
	}
}

// coefficients returns normalised b0,b1,b2,a1,a2 (spec formulas, Audio
// EQ Cookbook).
func biquadCoefs(typ string, f0, q, g, rate float64) (b0, b1, b2, a1, a2 float64) {
	nyq := rate / 2
	f := math.Max(0, math.Min(f0, nyq)) / nyq // normalised 0..1
	A := math.Pow(10, g/40)
	w0 := math.Pi * f
	cw, sw := math.Cos(w0), math.Sin(w0)
	var a0 float64
	switch typ {
	case "lowpass", "highpass":
		if f >= 1 {
			if typ == "lowpass" {
				return 1, 0, 0, 0, 0
			}
			return 0, 0, 0, 0, 0
		}
		if f <= 0 {
			if typ == "lowpass" {
				return 0, 0, 0, 0, 0
			}
			return 1, 0, 0, 0, 0
		}
		alpha := sw / (2 * math.Pow(10, q/20))
		if typ == "lowpass" {
			b0, b1, b2 = (1-cw)/2, 1-cw, (1-cw)/2
		} else {
			b0, b1, b2 = (1+cw)/2, -(1 + cw), (1+cw)/2
		}
		a0, a1, a2 = 1+alpha, -2*cw, 1-alpha
	case "bandpass", "notch", "allpass", "peaking":
		if f <= 0 || f >= 1 {
			switch typ {
			case "bandpass":
				return 0, 0, 0, 0, 0
			case "peaking":
				return 1, 0, 0, 0, 0
			case "allpass":
				return 1, 0, 0, 0, 0
			}
			return 1, 0, 0, 0, 0
		}
		if q <= 0 {
			switch typ {
			case "bandpass":
				return 1, 0, 0, 0, 0
			case "notch":
				return 0, 0, 0, 0, 0
			case "allpass":
				return -1, 0, 0, 0, 0
			case "peaking":
				return A * A, 0, 0, 0, 0
			}
		}
		alpha := sw / (2 * q)
		switch typ {
		case "bandpass":
			b0, b1, b2 = alpha, 0, -alpha
			a0, a1, a2 = 1+alpha, -2*cw, 1-alpha
		case "notch":
			b0, b1, b2 = 1, -2*cw, 1
			a0, a1, a2 = 1+alpha, -2*cw, 1-alpha
		case "allpass":
			b0, b1, b2 = 1-alpha, -2*cw, 1+alpha
			a0, a1, a2 = 1+alpha, -2*cw, 1-alpha
		case "peaking":
			b0, b1, b2 = 1+alpha*A, -2*cw, 1-alpha*A
			a0, a1, a2 = 1+alpha/A, -2*cw, 1-alpha/A
		}
	case "lowshelf", "highshelf":
		if f >= 1 {
			if typ == "lowshelf" {
				return A * A, 0, 0, 0, 0
			}
			return 1, 0, 0, 0, 0
		}
		if f <= 0 {
			if typ == "lowshelf" {
				return 1, 0, 0, 0, 0
			}
			return A * A, 0, 0, 0, 0
		}
		alpha := sw / 2 * math.Sqrt2 // S = 1
		sa := 2 * math.Sqrt(A) * alpha
		if typ == "lowshelf" {
			b0 = A * ((A + 1) - (A-1)*cw + sa)
			b1 = 2 * A * ((A - 1) - (A+1)*cw)
			b2 = A * ((A + 1) - (A-1)*cw - sa)
			a0 = (A + 1) + (A-1)*cw + sa
			a1 = -2 * ((A - 1) + (A+1)*cw)
			a2 = (A + 1) + (A-1)*cw - sa
		} else {
			b0 = A * ((A + 1) + (A-1)*cw + sa)
			b1 = -2 * A * ((A - 1) + (A+1)*cw)
			b2 = A * ((A + 1) + (A-1)*cw - sa)
			a0 = (A + 1) - (A-1)*cw + sa
			a1 = 2 * ((A - 1) - (A+1)*cw)
			a2 = (A + 1) - (A-1)*cw - sa
		}
	default:
		return 1, 0, 0, 0, 0
	}
	return b0 / a0, b1 / a0, b2 / a0, a1 / a0, a2 / a0
}

func (b *biquad) process(n *Node, in, out []*Bus, _ int64) {
	src, dst := in[0], out[0]
	nch := src.Channels()
	dst.setChannels(nch)
	dst.silent = false
	if len(b.x1) != nch {
		b.x1, b.x2, b.y1, b.y2 = make([]float64, nch), make([]float64, nch), make([]float64, nch), make([]float64, nch)
	}
	rate := n.ctx.rate
	varying := !(b.freq.constantValue && b.detune.constantValue && b.q.constantValue && b.gain.constantValue)
	coef := func(i int) (float64, float64, float64, float64, float64) {
		f := float64(b.freq.values[i]) * math.Exp2(float64(b.detune.values[i])/1200)
		return biquadCoefs(b.typ, f, float64(b.q.values[i]), float64(b.gain.values[i]), rate)
	}
	b0, b1, b2, a1, a2 := coef(0)
	for c := 0; c < nch; c++ {
		x1, x2, y1, y2 := b.x1[c], b.x2[c], b.y1[c], b.y2[c]
		s, d := src.ch[c][:], dst.ch[c][:]
		for i := range d {
			if varying && i > 0 && i%16 == 0 {
				b0, b1, b2, a1, a2 = coef(i)
			}
			x := float64(s[i])
			y := b0*x + b1*x1 + b2*x2 - a1*y1 - a2*y2
			if math.Abs(y) < 1e-30 || y != y {
				y = 0 // flush denormals and NaN
			}
			x2, x1 = x1, x
			y2, y1 = y1, y
			d[i] = float32(y)
		}
		b.x1[c], b.x2[c], b.y1[c], b.y2[c] = x1, x2, y1, y2
		if varying {
			b0, b1, b2, a1, a2 = coef(0)
		}
	}
}

// BiquadFrequencyResponse fills mag and phase for the frequencies (Hz)
// at the node's current parameter values; out-of-range frequencies give
// NaN.
func BiquadFrequencyResponse(n *Node, freqs, mag, phase []float32) {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	b, ok := n.proc.(*biquad)
	if !ok {
		return
	}
	f := b.freq.Value() * math.Exp2(b.detune.Value()/1200)
	b0, b1, b2, a1, a2 := biquadCoefs(b.typ, f, b.q.Value(), b.gain.Value(), n.ctx.rate)
	nyq := n.ctx.rate / 2
	for i := range freqs {
		if i >= len(mag) || i >= len(phase) {
			break
		}
		fr := float64(freqs[i])
		if !(fr >= 0 && fr <= nyq) {
			mag[i], phase[i] = float32(math.NaN()), float32(math.NaN())
			continue
		}
		z := cmplx.Exp(complex(0, -math.Pi*fr/nyq))
		h := (complex(b0, 0) + complex(b1, 0)*z + complex(b2, 0)*z*z) / (1 + complex(a1, 0)*z + complex(a2, 0)*z*z)
		mag[i], phase[i] = float32(cmplx.Abs(h)), float32(cmplx.Phase(h))
	}
}

// ---- DelayNode ----

// MaxDelayTime bounds DelayNode.maxDelayTime (spec: < 180 s).
const MaxDelayTime = 180

type delay struct {
	time    *Param
	maxTime float64
	ring    [][]float32 // per channel
	w       int
	split   bool // in a cycle: read before inputs, write after (min delay one quantum)
}

// NewDelay creates a DelayNode with the given maximum delay (seconds).
func (ctx *Context) NewDelay(maxTime float64) (*Node, error) {
	if !(maxTime > 0 && maxTime < MaxDelayTime) {
		return nil, ErrNotSupported
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	size := int(math.Ceil(maxTime*ctx.rate)) + 2*Quantum + 1
	if int64(size)*2 > MaxBufferSamples {
		return nil, ErrBufferTooLarge
	}
	d := &delay{maxTime: maxTime, ring: [][]float32{make([]float32, size)}}
	n, err := ctx.newNode("DelayNode", 1, 1, 2, ModeMax, InterpSpeakers, d)
	if err != nil {
		return nil, err
	}
	d.time = ctx.addParam(n, "delayTime", 0, 0, maxTime, ARate)
	return n, nil
}

// ensure grows the ring to nch channels, keeping the node's storage
// within MaxBufferSamples (a long delay fed many channels would
// otherwise allocate channels x maxDelayTime x rate samples); channels
// beyond that are dropped.
func (d *delay) ensure(nch int) {
	for len(d.ring) < nch && int64(len(d.ring)+1)*int64(len(d.ring[0])) <= MaxBufferSamples {
		d.ring = append(d.ring, make([]float32, len(d.ring[0])))
	}
}

// read fills out from the ring for the current quantum (before write
// when split, else after).
func (d *delay) read(n *Node, out *Bus, minDelay float64) {
	nch := len(d.ring)
	out.setChannels(nch)
	out.silent = false
	size := len(d.ring[0])
	rate := n.ctx.rate
	for i := 0; i < Quantum; i++ {
		dt := float64(d.time.values[i]) * rate
		if !(dt >= minDelay) { // also NaN
			dt = minDelay
		}
		dt = math.Min(dt, float64(size-Quantum-1))
		// Position of output sample i relative to the write head (which
		// points at the start of this quantum's input).
		pos := float64(d.w+i) - dt
		for pos < 0 {
			pos += float64(size)
		}
		k := int(pos)
		f := float32(pos - float64(k))
		k0, k1 := k%size, (k+1)%size
		for c := 0; c < nch; c++ {
			r := d.ring[c]
			out.ch[c][i] = r[k0] + f*(r[k1]-r[k0])
		}
	}
}

func (d *delay) write(src *Bus) {
	d.ensure(src.Channels())
	size := len(d.ring[0])
	for c := range d.ring {
		r := d.ring[c]
		for i := 0; i < Quantum; i++ {
			var v float32
			if c < src.Channels() {
				v = src.ch[c][i]
			}
			r[(d.w+i)%size] = v
		}
	}
}

func (d *delay) process(n *Node, in, out []*Bus, _ int64) {
	if d.split {
		// Output already produced in renderQuantumLocked's first pass.
		d.write(in[0])
		d.w = (d.w + Quantum) % len(d.ring[0])
		return
	}
	d.write(in[0])
	d.read(n, out[0], 0)
	d.w = (d.w + Quantum) % len(d.ring[0])
}

// ---- StereoPannerNode ----

type stereoPanner struct{ pan *Param }

// NewStereoPanner creates a StereoPannerNode.
func (ctx *Context) NewStereoPanner() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	p := &stereoPanner{}
	n, err := ctx.newNode("StereoPannerNode", 1, 1, 2, ModeClampedMax, InterpSpeakers, p)
	if err != nil {
		return nil, err
	}
	n.maxCount = 2
	n.noMax = true
	p.pan = ctx.addParam(n, "pan", 0, -1, 1, ARate)
	return n, nil
}

func (p *stereoPanner) process(n *Node, in, out []*Bus, _ int64) {
	src, dst := in[0], out[0]
	dst.setChannels(2)
	dst.silent = src.silent
	L, R := dst.ch[0][:], dst.ch[1][:]
	for i := 0; i < Quantum; i++ {
		pan := float64(p.pan.values[i])
		if src.Channels() == 1 {
			x := (pan + 1) / 2
			v := src.ch[0][i]
			L[i] = v * float32(math.Cos(x*math.Pi/2))
			R[i] = v * float32(math.Sin(x*math.Pi/2))
			continue
		}
		l, r := src.ch[0][i], src.ch[1][i]
		if pan <= 0 {
			x := pan + 1
			L[i] = l + r*float32(math.Cos(x*math.Pi/2))
			R[i] = r * float32(math.Sin(x*math.Pi/2))
		} else {
			x := pan
			L[i] = l * float32(math.Cos(x*math.Pi/2))
			R[i] = r + l*float32(math.Sin(x*math.Pi/2))
		}
	}
}

// ---- ChannelSplitterNode / ChannelMergerNode ----

type splitter struct{}

// NewChannelSplitter creates a ChannelSplitterNode with outputs outputs.
func (ctx *Context) NewChannelSplitter(outputs int) (*Node, error) {
	if outputs < 1 || outputs > MaxChannels {
		return nil, ErrIndexSize
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	n, err := ctx.newNode("ChannelSplitterNode", 1, outputs, outputs, ModeExplicit, InterpDiscrete, splitter{})
	if err != nil {
		return nil, err
	}
	n.fixed = true
	n.fixedInterp = true
	n.minCount, n.maxCount = outputs, outputs
	return n, nil
}

func (splitter) process(n *Node, in, out []*Bus, _ int64) {
	src := in[0]
	for o, b := range out {
		b.setChannels(1)
		if o < src.Channels() {
			b.ch[0] = src.ch[o]
			b.silent = src.silent
		} else {
			b.zero(1)
		}
	}
}

type merger struct{}

// NewChannelMerger creates a ChannelMergerNode with inputs inputs.
func (ctx *Context) NewChannelMerger(inputs int) (*Node, error) {
	if inputs < 1 || inputs > MaxChannels {
		return nil, ErrIndexSize
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	n, err := ctx.newNode("ChannelMergerNode", inputs, 1, 1, ModeExplicit, InterpSpeakers, merger{})
	if err != nil {
		return nil, err
	}
	n.fixed = true
	n.minCount, n.maxCount = 1, 1
	return n, nil
}

func (merger) process(n *Node, in, out []*Bus, _ int64) {
	dst := out[0]
	dst.setChannels(len(in))
	dst.silent = true
	for i, b := range in {
		dst.ch[i] = b.ch[0]
		if !b.silent {
			dst.silent = false
		}
	}
}

// ---- WaveShaperNode ----

type waveShaper struct {
	curve      []float32
	oversample string
}

// NewWaveShaper creates a WaveShaperNode.
func (ctx *Context) NewWaveShaper() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	ws := &waveShaper{oversample: "none"}
	return ctx.newNode("WaveShaperNode", 1, 1, 2, ModeMax, InterpSpeakers, ws)
}

// SetWaveShaperCurve sets the curve (nil: pass-through; len >= 2).
func SetWaveShaperCurve(n *Node, curve []float32) error {
	if curve != nil && len(curve) < 2 {
		return ErrInvalidState
	}
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if ws, ok := n.proc.(*waveShaper); ok {
		ws.curve = append([]float32(nil), curve...)
		if curve == nil {
			ws.curve = nil
		}
	}
	return nil
}

// WaveShaperOversample gets/sets the oversample attribute (stored only:
// shaping runs at the context rate).
func WaveShaperOversample(n *Node, set string) string {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	ws, ok := n.proc.(*waveShaper)
	if !ok {
		return ""
	}
	switch set {
	case "none", "2x", "4x":
		ws.oversample = set
	}
	return ws.oversample
}

func (ws *waveShaper) process(n *Node, in, out []*Bus, _ int64) {
	src, dst := in[0], out[0]
	dst.setChannels(src.Channels())
	dst.silent = src.silent && ws.curve == nil
	c := ws.curve
	for ch := range dst.ch {
		s, d := src.ch[ch][:], dst.ch[ch][:]
		if c == nil {
			copy(d, s)
			continue
		}
		last := len(c) - 1
		for i, x := range s {
			v := float64(last) * (float64(x) + 1) / 2
			switch {
			case v != v:
				d[i] = 0
			case v <= 0:
				d[i] = c[0]
			case v >= float64(last):
				d[i] = c[last]
			default:
				k := int(v)
				f := float32(v - float64(k))
				d[i] = c[k] + f*(c[k+1]-c[k])
			}
		}
	}
}

// ---- DynamicsCompressorNode ----

type compressor struct {
	threshold, knee, ratio, attack, release *Param
	env                                     float64 // detector level (linear)
	reduction                               float64 // last gain reduction in dB (<= 0)
}

// NewDynamicsCompressor creates a DynamicsCompressorNode. The gain
// computer follows the spec's soft-knee curve with Chromium's makeup gain;
// the detector is a simpler attack/release peak follower than Chromium's
// adaptive one (output differs in detail, not in character).
func (ctx *Context) NewDynamicsCompressor() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	c := &compressor{}
	n, err := ctx.newNode("DynamicsCompressorNode", 1, 1, 2, ModeClampedMax, InterpSpeakers, c)
	if err != nil {
		return nil, err
	}
	n.maxCount = 2
	n.noMax = true
	c.threshold = ctx.addParam(n, "threshold", -24, -100, 0, KRate)
	c.knee = ctx.addParam(n, "knee", 30, 0, 40, KRate)
	c.ratio = ctx.addParam(n, "ratio", 12, 1, 20, KRate)
	c.attack = ctx.addParam(n, "attack", 0.003, 0, 1, KRate)
	c.release = ctx.addParam(n, "release", 0.25, 0, 1, KRate)
	for _, p := range n.params {
		p.FixedRate = true
	}
	return n, nil
}

// CompressorReduction returns the reduction attribute (dB).
func CompressorReduction(n *Node) float64 {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if c, ok := n.proc.(*compressor); ok {
		return c.reduction
	}
	return 0
}

// curve returns the static compression curve output level (dB) for an
// input level x (dB).
func compCurve(x, thr, knee, ratio float64) float64 {
	switch {
	case x < thr-knee/2 || knee == 0 && x < thr:
		return x
	case knee > 0 && x <= thr+knee/2:
		d := x - thr + knee/2
		return x + (1/ratio-1)*d*d/(2*knee)
	}
	return thr + (x-thr)/ratio
}

func (c *compressor) process(n *Node, in, out []*Bus, _ int64) {
	src, dst := in[0], out[0]
	dst.setChannels(src.Channels())
	dst.silent = src.silent
	rate := n.ctx.rate
	thr, knee, ratio := float64(c.threshold.values[0]), float64(c.knee.values[0]), float64(c.ratio.values[0])
	att := math.Exp(-1 / (math.Max(float64(c.attack.values[0]), 1e-4) * rate))
	rel := math.Exp(-1 / (math.Max(float64(c.release.values[0]), 1e-3) * rate))
	// Makeup gain (Chromium): compensate the curve's gain at 0 dBFS.
	full := compCurve(0, thr, knee, ratio)
	makeup := math.Pow(math.Pow(10, -full/20), 0.6)
	var minGain float64 = 1
	for i := 0; i < Quantum; i++ {
		var peak float64
		for ch := range src.ch {
			peak = math.Max(peak, math.Abs(float64(src.ch[ch][i])))
		}
		if peak > c.env {
			c.env = att*c.env + (1-att)*peak
		} else {
			c.env = rel*c.env + (1-rel)*peak
		}
		g := 1.0
		if c.env > 1e-9 {
			lv := 20 * math.Log10(c.env)
			g = math.Pow(10, (compCurve(lv, thr, knee, ratio)-lv)/20)
		}
		minGain = math.Min(minGain, g)
		g *= makeup
		for ch := range dst.ch {
			dst.ch[ch][i] = float32(float64(src.ch[ch][i]) * g)
		}
	}
	c.reduction = 20 * math.Log10(minGain)
}

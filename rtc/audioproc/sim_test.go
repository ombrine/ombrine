package audioproc

// Synthetic test fixtures: speech-like talkers, room impulse responses,
// far-end/near-end mixes with bulk delay, delay jumps, double talk,
// loudspeaker non-linearity and background noise; plus the metrics the
// acceptance criteria use (ERLE, near-end attenuation and distortion in
// double talk, re-convergence time, noise reduction).

import (
	"math"
	"math/rand"
	"time"
)

// talker describes a synthetic voice.
type talker struct {
	f0      float64 // mean pitch, Hz
	seed    int64
	levelDB float64 // RMS while active, dBFS
}

var vowels = [][3]float64{ // formants F1..F3, Hz
	{730, 1090, 2440}, {270, 2290, 3010}, {300, 870, 2240}, {530, 1840, 2480},
	{640, 1190, 2390}, {440, 1020, 2240}, {660, 1720, 2410}, {490, 1350, 1690},
}

// speech synthesizes a speech-like signal: syllables of voiced (glottal
// pulse train with jitter and declination) or unvoiced (noise) excitation
// through three moving formant resonators, with syllabic envelopes, word
// gaps and phrase pauses. activeFrac controls how much of the time is
// speech (roughly).
func speech(rate int, dur float64, tk talker, activeFrac float64) []float32 {
	n := int(dur * float64(rate))
	out := make([]float64, n)
	rnd := rand.New(rand.NewSource(tk.seed))
	fs := float64(rate)
	type reson struct{ a1, a2, g, z1, z2 float64 }
	mkRes := func(f, bw float64) reson {
		r := math.Exp(-math.Pi * bw / fs)
		th := 2 * math.Pi * f / fs
		return reson{a1: -2 * r * math.Cos(th), a2: r * r, g: 1 - r}
	}
	var res [3]reson
	cur := vowels[0]
	phase := 0.0
	i := 0
	for i < n {
		// A phrase: 3-8 syllables, then a pause.
		syl := 3 + rnd.Intn(6)
		for s := 0; s < syl && i < n; s++ {
			sl := int((0.12 + 0.18*rnd.Float64()) * fs)
			target := vowels[rnd.Intn(len(vowels))]
			voiced := rnd.Float64() < 0.8
			f0 := tk.f0 * (0.85 + 0.3*rnd.Float64())
			for j := 0; j < sl && i < n; j, i = j+1, i+1 {
				t := float64(j) / float64(sl)
				// Formant glide toward the target over the first 40%.
				g := math.Min(1, t/0.4)
				var f [3]float64
				for q := 0; q < 3; q++ {
					f[q] = cur[q] + (target[q]-cur[q])*g
				}
				if j%32 == 0 {
					for q, bw := range [3]float64{80, 100, 140} {
						nr := mkRes(f[q], bw)
						nr.z1, nr.z2 = res[q].z1, res[q].z2
						res[q] = nr
					}
				}
				env := math.Sin(math.Pi * t)
				env = math.Sqrt(env)
				var exc float64
				if voiced {
					fi := f0 * (1 - 0.15*t) * (1 + 0.01*rnd.NormFloat64())
					phase += fi / fs
					if phase >= 1 {
						phase -= 1
						exc = 1
					}
					// Glottal pulse shaping: a decaying pulse.
					exc = exc*0.8 + 0.02*rnd.NormFloat64()
				} else {
					exc = 0.15 * rnd.NormFloat64()
				}
				var y float64
				for q := 0; q < 3; q++ {
					r := &res[q]
					v := r.g*exc - r.a1*r.z1 - r.a2*r.z2
					r.z2, r.z1 = r.z1, v
					y += v * [3]float64{1, 0.6, 0.3}[q]
				}
				out[i] = y * env
			}
			cur = target
			// Short gap between syllables / words.
			gap := int((0.01 + 0.06*rnd.Float64()) * fs)
			if rnd.Float64() < 0.3 {
				gap += int(0.1 * fs)
			}
			i += gap
		}
		// Phrase pause sized to reach the requested activity.
		pause := (0.3 + 0.5*rnd.Float64()) * (1 - activeFrac) / math.Max(activeFrac, 0.05) * 1.5
		i += int(pause * fs)
	}
	// Normalize active RMS.
	var e float64
	var cnt int
	for _, v := range out {
		if math.Abs(v) > 1e-4 {
			e += v * v
			cnt++
		}
	}
	scale := 0.0
	if cnt > 0 {
		scale = math.Pow(10, tk.levelDB/20) / math.Sqrt(e/float64(cnt))
	}
	res32 := make([]float32, n)
	for i, v := range out {
		res32[i] = float32(v * scale)
	}
	return res32
}

// rir builds a room impulse response: a direct path at predelay, a few
// early reflections and an exponentially decaying noise tail with the given
// reverberation time, scaled so the echo is gainDB relative to the source.
func rir(rate int, rt60, predelay float64, gainDB float64, seed int64) []float64 {
	fs := float64(rate)
	l := int((predelay + rt60) * fs)
	h := make([]float64, l)
	rnd := rand.New(rand.NewSource(seed))
	d0 := int(predelay * fs)
	h[d0] = 1
	for i := 0; i < 6; i++ {
		d := d0 + int((0.002+0.018*rnd.Float64())*fs)
		if d < l {
			h[d] += (0.3 + 0.4*rnd.Float64()) * float64(1-2*rnd.Intn(2))
		}
	}
	tau := rt60 / 6.908 // amplitude decay constant (60 dB)
	lp := 0.0
	for i := d0 + int(0.005*fs); i < l; i++ {
		t := float64(i-d0) / fs
		lp = 0.6*lp + 0.4*rnd.NormFloat64() // mild low-pass on the tail
		h[i] += 0.5 * lp * math.Exp(-t/tau)
	}
	var e float64
	for _, v := range h {
		e += v * v
	}
	s := math.Pow(10, gainDB/20) / math.Sqrt(e)
	for i := range h {
		h[i] *= s
	}
	return h
}

// convolve returns x * h truncated to len(x), by FFT overlap-add.
func convolve(x []float32, h []float64) []float64 {
	m := 1
	for m < 2*len(h) {
		m <<= 1
	}
	if m < 1024 {
		m = 1024
	}
	block := m - len(h) + 1
	f := newRFFT(m)
	H := make([]complex128, m/2+1)
	hb := make([]float64, m)
	copy(hb, h)
	f.forward(hb, H)
	out := make([]float64, len(x)+m)
	buf := make([]float64, m)
	X := make([]complex128, m/2+1)
	for s := 0; s < len(x); s += block {
		clear(buf)
		for i := 0; i < block && s+i < len(x); i++ {
			buf[i] = float64(x[s+i])
		}
		f.forward(buf, X)
		for k := range X {
			X[k] *= H[k]
		}
		f.inverse(X, buf)
		for i := 0; i < m; i++ {
			out[s+i] += buf[i]
		}
	}
	return out[:len(x)]
}

// noise generates pink-ish (one-pole tilted) noise at levelDB dBFS RMS.
func noise(n int, levelDB float64, seed int64, pink bool) []float64 {
	rnd := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	var b0, b1, b2 float64
	var e float64
	for i := range out {
		w := rnd.NormFloat64()
		v := w
		if pink {
			b0 = 0.99765*b0 + w*0.0990460
			b1 = 0.96300*b1 + w*0.2965164
			b2 = 0.57000*b2 + w*1.0526913
			v = b0 + b1 + b2 + w*0.1848
		}
		out[i] = v
		e += v * v
	}
	s := math.Pow(10, levelDB/20) / math.Sqrt(e/float64(n))
	for i := range out {
		out[i] *= s
	}
	return out
}

// scenario is one simulated call side.
type scenario struct {
	rate   int
	dur    float64
	far    []float32 // render reference
	near   []float32 // near-end talker (clean), nil for none
	echo   []float64 // echo component of the capture
	bg     []float64 // background noise component
	hint   time.Duration
	jumpAt float64 // seconds; delay jump time (0 = none)
}

type scenarioOpts struct {
	rate       int
	dur        float64
	delay      float64 // bulk render-to-capture delay (s), includes acoustic predelay
	rt60       float64
	echoGainDB float64 // echo level relative to the render signal
	nearFrom   float64 // near-end speech start/end (s); 0,0 = none
	nearTo     float64
	farFrom    float64
	farTo      float64 // 0 = till the end
	noiseDB    float64
	pinkNoise  bool
	nonlinear  bool
	jumpAt     float64
	jumpBy     float64 // seconds added to delay at jumpAt
	hintErr    float64 // error of the delay hint (s)
	seed       int64
}

func buildScenario(o scenarioOpts) *scenario {
	n := int(o.dur * float64(o.rate))
	sc := &scenario{rate: o.rate, dur: o.dur, jumpAt: o.jumpAt}
	far := speech(o.rate, o.dur, talker{f0: 120, seed: o.seed + 11, levelDB: -20}, 0.8)
	farTo := o.farTo
	if farTo == 0 {
		farTo = o.dur
	}
	for i := range far {
		t := float64(i) / float64(o.rate)
		if t < o.farFrom || t >= farTo {
			far[i] = 0
		}
	}
	sc.far = far
	// What the loudspeaker emits.
	spk := make([]float32, n)
	for i, v := range far {
		if o.nonlinear {
			spk[i] = float32(math.Tanh(3*float64(v)) / 3 * 1.3)
		} else {
			spk[i] = v
		}
	}
	// Echo: room response with an acoustic predelay of 2 ms; the bulk delay
	// is applied by shifting.
	h := rir(o.rate, o.rt60, 0.002, o.echoGainDB, o.seed+23)
	room := convolve(spk, h)
	bulk := int((o.delay - 0.002) * float64(o.rate))
	bulk2 := bulk + int(o.jumpBy*float64(o.rate))
	sc.echo = make([]float64, n)
	for i := range sc.echo {
		b := bulk
		if o.jumpAt > 0 && float64(i)/float64(o.rate) >= o.jumpAt {
			b = bulk2
		}
		if j := i - b; j >= 0 && j < n {
			sc.echo[i] = room[j]
		}
	}
	if o.nearTo > o.nearFrom {
		near := speech(o.rate, o.dur, talker{f0: 210, seed: o.seed + 37, levelDB: -24}, 0.85)
		for i := range near {
			t := float64(i) / float64(o.rate)
			if t < o.nearFrom || t >= o.nearTo {
				near[i] = 0
			}
		}
		sc.near = near
	}
	sc.bg = noise(n, o.noiseDB, o.seed+41, o.pinkNoise)
	sc.hint = time.Duration((o.delay + o.hintErr) * float64(time.Second))
	return sc
}

// capture returns the microphone signal.
func (sc *scenario) capture() []float32 {
	c := make([]float32, len(sc.echo))
	for i := range c {
		v := sc.echo[i] + sc.bg[i]
		if sc.near != nil {
			v += float64(sc.near[i])
		}
		c[i] = float32(v)
	}
	return c
}

// run feeds the scenario through p frame by frame (render first, then
// capture, as the audio engine's loops would in steady state) and returns
// the processed capture and the per-frame CPU time.
func (sc *scenario) run(p *Processor) (out []float32, cpu []time.Duration, voice []bool) {
	n := sc.rate / 100
	capt := sc.capture()
	out = make([]float32, len(capt))
	frames := len(capt) / n
	cpu = make([]time.Duration, frames)
	voice = make([]bool, frames)
	buf := make([]float32, n)
	for f := 0; f < frames; f++ {
		p.AnalyzeRender(sc.far[f*n : (f+1)*n])
		copy(buf, capt[f*n:(f+1)*n])
		t0 := time.Now()
		voice[f] = p.ProcessCapture(buf, sc.hint)
		cpu[f] = time.Since(t0)
		copy(out[f*n:], buf)
	}
	return out, cpu, voice
}

// erleWindow measures 10*log10(sum d^2 / sum out^2) over [from, to)
// seconds, counting only frames where the echo is active.
func erleWindow(sc *scenario, out []float32, from, to float64) float64 {
	n := sc.rate / 100
	capt := sc.capture()
	var de, oe float64
	for f := int(from * 100); f < int(to*100) && (f+1)*n <= len(out); f++ {
		var ee float64
		for i := f * n; i < (f+1)*n; i++ {
			ee += sc.echo[i] * sc.echo[i]
		}
		if ee/float64(n) < 1e-6 { // echo below -60 dBFS: skip
			continue
		}
		for i := f * n; i < (f+1)*n; i++ {
			de += float64(capt[i]) * float64(capt[i])
			oe += float64(out[i]) * float64(out[i])
		}
	}
	if oe == 0 {
		return 99
	}
	return 10 * math.Log10(de/oe)
}

// nearEndQuality measures, over [from, to) seconds, how the near-end voice
// survives: the projection gain of the output on the (high-passed, latency
// aligned) clean near-end signal gives the attenuation; what is left after
// the projection gives the distortion (signal to distortion+residual ratio).
func nearEndQuality(sc *scenario, out []float32, from, to float64, latency int) (attenDB, sdrDB float64) {
	ref := highPassed(sc.near, sc.rate)
	a, b := int(from*float64(sc.rate)), int(to*float64(sc.rate))
	var so, ss float64
	for i := a; i < b && i+latency < len(out); i++ {
		so += float64(out[i+latency]) * ref[i]
		ss += ref[i] * ref[i]
	}
	if ss == 0 {
		return 0, 0
	}
	g := so / ss
	var dd float64
	for i := a; i < b && i+latency < len(out); i++ {
		d := float64(out[i+latency]) - g*ref[i]
		dd += d * d
	}
	return -20 * math.Log10(math.Max(g, 1e-6)), 10 * math.Log10(g*g*ss/math.Max(dd, 1e-20))
}

func highPassed(x []float32, rate int) []float64 {
	h0 := highPassBiquad(80, float64(rate), bwQ1)
	h1 := highPassBiquad(80, float64(rate), bwQ2)
	out := make([]float64, len(x))
	for i, v := range x {
		out[i] = h1.step(h0.step(float64(v)))
	}
	return out
}

// levelDB is the RMS level of x over [from, to) seconds.
func levelDB(x []float32, rate int, from, to float64) float64 {
	a, b := int(from*float64(rate)), int(to*float64(rate))
	var e float64
	for i := a; i < b && i < len(x); i++ {
		e += float64(x[i]) * float64(x[i])
	}
	return 10 * math.Log10(e/float64(b-a)+1e-20)
}

func levelDB64(x []float64, rate int, from, to float64) float64 {
	a, b := int(from*float64(rate)), int(to*float64(rate))
	var e float64
	for i := a; i < b && i < len(x); i++ {
		e += x[i] * x[i]
	}
	return 10 * math.Log10(e/float64(b-a)+1e-20)
}

// streamConv convolves a stream block by block (overlap-add), for closed
// loops where the input of the next block depends on the output.
type streamConv struct {
	n   int
	f   *rfft
	H   []complex128
	buf []float64
	X   []complex128
	acc []float64 // pending output, len m
}

func newStreamConv(h []float64, n int) *streamConv {
	m := 1
	for m < len(h)+n {
		m <<= 1
	}
	c := &streamConv{n: n, f: newRFFT(m), H: make([]complex128, m/2+1), buf: make([]float64, m),
		X: make([]complex128, m/2+1), acc: make([]float64, m)}
	hb := make([]float64, m)
	copy(hb, h)
	c.f.forward(hb, c.H)
	return c
}

// push convolves one block of n input samples and writes n output samples.
func (c *streamConv) push(in []float32, out []float64) {
	clear(c.buf)
	for i, v := range in {
		c.buf[i] = float64(v)
	}
	c.f.forward(c.buf, c.X)
	for k := range c.X {
		c.X[k] *= c.H[k]
	}
	c.f.inverse(c.X, c.buf)
	for i := range c.acc {
		c.acc[i] += c.buf[i]
	}
	copy(out, c.acc[:c.n])
	copy(c.acc, c.acc[c.n:])
	clear(c.acc[len(c.acc)-c.n:])
}

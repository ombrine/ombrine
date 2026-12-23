package check

import (
	"errors"
	"math"
	"math/cmplx"
	"sort"
)

// Bounds of the tone analysis.
const (
	MaxSamples     = 1 << 24 // PCM samples analysed (about 5.8 min at 48 kHz); the rest is ignored
	MaxBursts      = 4096    // burst onsets recorded
	MaxGlitchTimes = 64      // glitch times recorded (Glitches keeps counting)
	minRate        = 4000
	maxRate        = 384000
	maxFFT         = 1 << 16
)

// ToneOptions configure AnalyzeTone. Zero fields take the defaults of the
// test sources: a 440 Hz tone and a 1 kHz burst every second.
type ToneOptions struct {
	ToneHz  float64 // steady tone (default 440)
	BurstHz float64 // burst frequency (default 1000)
	// SilenceRMS: below this RMS the signal is silent and not analysed
	// (default 1e-4, like common.js).
	SilenceRMS float64
}

// ToneReport is the result of AnalyzeTone. Times are seconds from the
// first sample.
type ToneReport struct {
	Rate    int
	Samples int // samples analysed (at most MaxSamples)
	Seconds float64
	RMS     float64
	Peak    float64
	Silent  bool

	DominantHz float64 // strongest frequency (FFT peak, interpolated)
	ToneLevel  float64 // amplitude of the steady tone (0..1 full scale)

	BurstOnsets    []float64 // rising edges of the burst (half-amplitude crossing)
	BurstDurations []float64 // matching burst lengths (0 if still running at the end)
	BurstLevel     float64   // burst amplitude
	BurstPeriod    float64   // median interval between onsets, 0 with fewer than 2

	Glitches    int       // phase jumps and dropouts of the steady tone
	GlitchTimes []float64 // the first MaxGlitchTimes of them
}

// ErrRate reports a sample rate outside 4 kHz .. 384 kHz.
var ErrRate = errors.New("check: unsupported sample rate")

func clean(v float32) float64 {
	f := float64(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	if f > 4 {
		return 4
	}
	if f < -4 {
		return -4
	}
	return f
}

func boundPCM(pcm []float32) []float32 {
	if len(pcm) > MaxSamples {
		return pcm[:MaxSamples]
	}
	return pcm
}

func hann(n int) []float64 {
	w := make([]float64, n)
	if n == 1 {
		w[0] = 1
		return w
	}
	for i := range w {
		w[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1))
	}
	return w
}

// fft is an in-place iterative radix-2 FFT; len(a) must be a power of 2.
func fft(a []complex128) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j |= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		step := cmplx.Exp(complex(0, -2*math.Pi/float64(size)))
		for start := 0; start < n; start += size {
			w := complex(1, 0)
			for k := 0; k < size/2; k++ {
				u, v := a[start+k], a[start+k+size/2]*w
				a[start+k], a[start+k+size/2] = u+v, u-v
				w *= step
			}
		}
	}
}

// DominantFrequency estimates the strongest frequency of pcm (Hann
// window, FFT of up to 65536 samples taken from the middle, Gaussian
// interpolation of the peak) and its amplitude. It returns 0, 0 for
// silence, fewer than 64 samples or an unsupported rate.
func DominantFrequency(pcm []float32, rate int) (hz, level float64) {
	pcm = boundPCM(pcm)
	if rate < minRate || rate > maxRate || len(pcm) < 64 {
		return 0, 0
	}
	n := 64
	for n*2 <= len(pcm) && n < maxFFT {
		n *= 2
	}
	off := (len(pcm) - n) / 2
	w := hann(n)
	a := make([]complex128, n)
	wsum := 0.0
	for i := range a {
		a[i] = complex(clean(pcm[off+i])*w[i], 0)
		wsum += w[i]
	}
	fft(a)
	lo := int(math.Ceil(20 * float64(n) / float64(rate)))
	if lo < 1 {
		lo = 1
	}
	best, bestMag := -1, 0.0
	for k := lo; k < n/2-1; k++ {
		if m := cmplx.Abs(a[k]); m > bestMag {
			best, bestMag = k, m
		}
	}
	if best < 0 || bestMag*2/wsum < 1e-6 {
		return 0, 0
	}
	off2 := 0.0
	l, c, r := cmplx.Abs(a[best-1]), bestMag, cmplx.Abs(a[best+1])
	if l > 0 && r > 0 {
		ll, lc, lr := math.Log(l), math.Log(c), math.Log(r)
		if den := ll - 2*lc + lr; den < 0 {
			off2 = 0.5 * (ll - lr) / den
			off2 = math.Max(-0.5, math.Min(0.5, off2))
		}
	}
	hz = (float64(best) + off2) * float64(rate) / float64(n)
	// Amplitude at the interpolated frequency (direct windowed DFT).
	return hz, windowedAmp(pcm[off:off+n], w, wsum, hz, rate)
}

// windowedAmp is the amplitude of frequency hz in x with window w.
func windowedAmp(x []float32, w []float64, wsum, hz float64, rate int) float64 {
	re, im := 0.0, 0.0
	d := 2 * math.Pi * hz / float64(rate)
	cs, sn := math.Cos(d), math.Sin(d)
	c, s := 1.0, 0.0
	for i := range x {
		v := clean(x[i]) * w[i]
		re += v * c
		im -= v * s
		c, s = c*cs-s*sn, s*cs+c*sn
		if i&1023 == 1023 { // renormalise the rotator
			m := math.Hypot(c, s)
			c, s = c/m, s/m
		}
	}
	if wsum == 0 {
		return 0
	}
	return 2 * math.Hypot(re, im) / wsum
}

// Goertzel returns the amplitude (0..1 full scale for a full-scale sine)
// of frequency hz in pcm, rectangular window. 0 for bad arguments.
func Goertzel(pcm []float32, rate int, hz float64) float64 {
	pcm = boundPCM(pcm)
	if rate < minRate || rate > maxRate || len(pcm) == 0 || !(hz > 0 && hz < float64(rate)/2) {
		return 0
	}
	coef := 2 * math.Cos(2*math.Pi*hz/float64(rate))
	var s1, s2 float64
	for _, v := range pcm {
		s0 := clean(v) + coef*s1 - s2
		s2, s1 = s1, s0
	}
	p := s1*s1 + s2*s2 - coef*s1*s2
	if p < 0 {
		p = 0
	}
	return 2 * math.Sqrt(p) / float64(len(pcm))
}

// dft is a precomputed windowed DFT kernel at one frequency.
type dft struct {
	re, im []float64 // w[i]*cos, -w[i]*sin of the phase relative to the block start
	wsum   float64
	omega  float64 // radians per sample
}

func newDFT(n int, hz float64, rate int) *dft {
	w := hann(n)
	k := &dft{re: make([]float64, n), im: make([]float64, n), omega: 2 * math.Pi * hz / float64(rate)}
	for i := range w {
		k.re[i] = w[i] * math.Cos(k.omega*float64(i))
		k.im[i] = -w[i] * math.Sin(k.omega*float64(i))
		k.wsum += w[i]
	}
	return k
}

// at returns the complex amplitude of block x[start:start+n] with the
// phase referred to sample 0 of the whole signal.
func (k *dft) at(x []float32, start int) complex128 {
	re, im := 0.0, 0.0
	b := x[start : start+len(k.re)]
	for i, v := range b {
		f := clean(v)
		re += f * k.re[i]
		im += f * k.im[i]
	}
	z := complex(2*re/k.wsum, 2*im/k.wsum)
	ph := math.Mod(k.omega*float64(start), 2*math.Pi)
	return z * cmplx.Exp(complex(0, -ph))
}

func wrap(a float64) float64 {
	a = math.Mod(a, 2*math.Pi)
	if a > math.Pi {
		a -= 2 * math.Pi
	} else if a < -math.Pi {
		a += 2 * math.Pi
	}
	return a
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// AnalyzeTone measures a test tone: dominant frequency, steady-tone
// level, burst onsets and glitches. pcm is mono float32 at rate Hz.
func AnalyzeTone(pcm []float32, rate int, opt ToneOptions) (ToneReport, error) {
	rep := ToneReport{Rate: rate}
	if rate < minRate || rate > maxRate {
		return rep, ErrRate
	}
	pcm = boundPCM(pcm)
	rep.Samples = len(pcm)
	rep.Seconds = float64(len(pcm)) / float64(rate)
	if opt.ToneHz <= 0 || opt.ToneHz >= float64(rate)/2 || math.IsNaN(opt.ToneHz) {
		opt.ToneHz = 440
	}
	if opt.BurstHz <= 0 || opt.BurstHz >= float64(rate)/2 || math.IsNaN(opt.BurstHz) {
		opt.BurstHz = 1000
	}
	if !(opt.SilenceRMS > 0) {
		opt.SilenceRMS = 1e-4
	}
	if len(pcm) == 0 {
		rep.Silent = true
		return rep, nil
	}
	sum := 0.0
	for _, v := range pcm {
		f := clean(v)
		sum += f * f
		if a := math.Abs(f); a > rep.Peak {
			rep.Peak = a
		}
	}
	rep.RMS = math.Sqrt(sum / float64(len(pcm)))
	if rep.RMS < opt.SilenceRMS {
		rep.Silent = true
		return rep, nil
	}
	rep.DominantHz, _ = DominantFrequency(pcm, rate)

	// Bursts: 5 ms Hann DFT at BurstHz every 1 ms.
	type span struct{ a, b float64 }
	var bursts []span
	bw := rate / 200
	hop := rate / 1000
	if hop < 1 {
		hop = 1
	}
	if bw >= 8 && len(pcm) >= bw {
		k := newDFT(bw, opt.BurstHz, rate)
		nf := (len(pcm)-bw)/hop + 1
		env := make([]float64, nf)
		maxE := 0.0
		for i := range env {
			env[i] = cmplx.Abs(k.at(pcm, i*hop))
			if env[i] > maxE {
				maxE = env[i]
			}
		}
		floor := median(env)
		if maxE > 1e-3 && maxE > 4*floor {
			rep.BurstLevel = maxE
			thr := maxE / 2
			centre := float64(bw) / 2
			tAt := func(i int, frac float64) float64 {
				return (float64(i*hop) + frac*float64(hop) + centre) / float64(rate)
			}
			in := env[0] > thr
			var cur span
			if in {
				cur.a = -1 // running from the start: no usable onset
			}
			for i := 1; i < nf; i++ {
				prev, e := env[i-1], env[i]
				switch {
				case !in && e > thr:
					in = true
					cur = span{a: tAt(i-1, (thr-prev)/(e-prev))}
				case in && e <= thr:
					in = false
					cur.b = tAt(i-1, (prev-thr)/(prev-e))
					// A burst running from the first sample (a < 0) has no
					// onset but still masks the tone analysis.
					if (cur.a < 0 || cur.b-cur.a >= 0.005) && len(bursts) < MaxBursts {
						bursts = append(bursts, cur)
					}
				}
			}
			if in && len(bursts) < MaxBursts {
				bursts = append(bursts, span{a: cur.a, b: -1})
			}
		}
	}
	for _, b := range bursts {
		if b.a < 0 {
			continue
		}
		rep.BurstOnsets = append(rep.BurstOnsets, b.a)
		d := 0.0
		if b.b >= 0 {
			d = b.b - b.a
		}
		rep.BurstDurations = append(rep.BurstDurations, d)
	}
	if len(rep.BurstOnsets) >= 2 {
		iv := make([]float64, 0, len(rep.BurstOnsets)-1)
		for i := 1; i < len(rep.BurstOnsets); i++ {
			iv = append(iv, rep.BurstOnsets[i]-rep.BurstOnsets[i-1])
		}
		rep.BurstPeriod = median(iv)
	}

	// Steady tone: 20 ms Hann blocks every 10 ms, phase referred to sample
	// 0. Blocks overlapping a burst (plus one block of margin) are skipped.
	f0 := opt.ToneHz
	if d := rep.DominantHz; d > 0 && math.Abs(d-f0) < 0.03*f0 {
		f0 = d
	}
	tw := rate / 50
	thop := tw / 2
	if tw < 16 || len(pcm) < tw {
		rep.ToneLevel = Goertzel(pcm, rate, f0)
		return rep, nil
	}
	k := newDFT(tw, f0, rate)
	nb := (len(pcm)-tw)/thop + 1
	z := make([]complex128, nb)
	skip := make([]bool, nb)
	margin := float64(tw) / float64(rate)
	bi := 0
	mags := make([]float64, 0, nb)
	for i := range z {
		t0 := float64(i*thop) / float64(rate)
		t1 := t0 + float64(tw)/float64(rate)
		for bi < len(bursts) && bursts[bi].b >= 0 && bursts[bi].b+margin < t0 {
			bi++
		}
		for j := bi; j < len(bursts) && j < bi+2; j++ {
			end := bursts[j].b
			if end < 0 {
				end = math.Inf(1)
			}
			start := bursts[j].a
			if start < 0 {
				start = math.Inf(-1)
			}
			if start-margin < t1 && end+margin > t0 {
				skip[i] = true
			}
		}
		z[i] = k.at(pcm, i*thop)
		if !skip[i] {
			mags = append(mags, cmplx.Abs(z[i]))
		}
	}
	level := median(mags)
	rep.ToneLevel = level
	if level < 1e-3 {
		return rep, nil
	}
	glitch := func(i int) {
		rep.Glitches++
		if len(rep.GlitchTimes) < MaxGlitchTimes {
			rep.GlitchTimes = append(rep.GlitchTimes, float64(i*thop+tw/2)/float64(rate))
		}
	}
	refractory := 0
	for i := 1; i+1 < nb; i++ {
		if refractory > 0 {
			refractory--
			continue
		}
		if skip[i-1] || skip[i] || skip[i+1] {
			continue
		}
		m := cmplx.Abs(z[i])
		if m < 0.3*level {
			glitch(i)
			refractory = 2
			continue
		}
		if cmplx.Abs(z[i-1]) < 0.3*level || cmplx.Abs(z[i+1]) < 0.3*level {
			continue
		}
		d1 := wrap(cmplx.Phase(z[i]) - cmplx.Phase(z[i-1]))
		d2 := wrap(cmplx.Phase(z[i+1]) - cmplx.Phase(z[i]))
		if math.Abs(wrap(d2-d1)) > 0.25 {
			glitch(i)
			refractory = 2
		}
	}
	return rep, nil
}

// MatchOnsets pairs every onset in got with the latest onset in ref at or
// before it, within one period (seconds; default 1), and returns the
// delays got-ref in got order. Both lists are expected in ascending
// order; at most MaxBursts of each are used.
func MatchOnsets(ref, got []float64, period float64) []float64 {
	if !(period > 0) || math.IsInf(period, 0) {
		period = 1
	}
	if len(ref) > MaxBursts {
		ref = ref[:MaxBursts]
	}
	if len(got) > MaxBursts {
		got = got[:MaxBursts]
	}
	r := make([]float64, 0, len(ref))
	for _, v := range ref {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			r = append(r, v)
		}
	}
	sort.Float64s(r)
	var out []float64
	for _, g := range got {
		if math.IsNaN(g) || math.IsInf(g, 0) {
			continue
		}
		i := sort.SearchFloat64s(r, g+1e-12) - 1 // last ref <= g
		if i >= 0 && g-r[i] < period {
			out = append(out, g-r[i])
		}
	}
	return out
}

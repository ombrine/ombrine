// Package resample converts interleaved float32 PCM between sample rates
// with a polyphase windowed-sinc filter (Kaiser window). Rate pairs whose
// reduced ratio has at most maxExactPhases output phases (every common
// pair: 44.1k<->48k, 8/11.025/16/22.05/24/32/88.2/96k -> 48k) use an
// exact per-phase kernel table; other pairs interpolate linearly between
// tablePhases precomputed phases. Positions advance in exact rational
// steps, so there is no drift over long streams.
//
// Quality: 128 taps per phase at full band (proportionally more when
// downsampling, up to 512), Kaiser beta 9, cutoff at 0.97 of the lower
// Nyquist frequency: flat (< 0.01 dB ripple) to about 0.92 Nyquist (20.3
// kHz at 44.1 kHz), > 90 dB stopband attenuation from 1.02 Nyquist.
// Kernel tables are shared between resamplers with the same parameters.
// Output is time aligned with the input (no group delay): the first
// output frame corresponds to the first input frame.
package resample

import (
	"math"
	"sync"
)

const (
	baseHalfTaps    = 64   // taps on each side of the centre at full band
	maxHalfTaps     = 256  // cap when downsampling by large factors
	kaiserBeta      = 9.0  // ~90 dB stopband
	cutoff          = 0.97 // -6 dB point as a fraction of the lower Nyquist
	maxExactPhases  = 512  // largest L with an exact phase table
	tablePhases     = 256  // phases of the interpolated table otherwise
	maxRate         = 768000
	maxCachedTables = 16
)

type kernelKey struct {
	rows, den, half int
	exact           bool
	fc              float64
}

var (
	kernelMu    sync.Mutex
	kernelCache = map[kernelKey][]float32{}
)

// sharedKernel returns the (immutable, shared) kernel table.
func sharedKernel(k kernelKey) []float32 {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if t, ok := kernelCache[k]; ok {
		return t
	}
	t := makeKernel(k.rows, k.exact, k.den, k.half, k.fc)
	if len(kernelCache) >= maxCachedTables {
		for old := range kernelCache {
			delete(kernelCache, old)
			break
		}
	}
	kernelCache[k] = t
	return t
}

// Resampler converts one stream. Not safe for concurrent use.
type Resampler struct {
	channels    int
	inRate      int
	outRate     int
	step        int // M: input advance per output sample, in units of 1/L
	den         int // L
	half        int // taps per side
	taps        int // 2*half
	exact       bool
	phases      int       // rows in kernel (den when exact, tablePhases+1 otherwise)
	kernel      []float32 // phases*taps coefficients
	passthrough bool

	// Streaming state: planar history per channel. buf[c][0] is input
	// sample index base-half+1 relative to pos.
	buf  [][]float32
	pos  int // index in buf of the current centre sample
	frac int // phase numerator (0..den-1)
	tmp  []float32
}

// New returns a resampler for interleaved audio with the given channel
// count, converting inRate to outRate. Rates must be in 1..768000 and
// channels in 1..32; otherwise New returns nil.
func New(channels, inRate, outRate int) *Resampler {
	if channels < 1 || channels > 32 || inRate < 1 || outRate < 1 || inRate > maxRate || outRate > maxRate {
		return nil
	}
	g := gcd(inRate, outRate)
	r := &Resampler{
		channels: channels,
		inRate:   inRate,
		outRate:  outRate,
		step:     inRate / g,
		den:      outRate / g,
	}
	if inRate == outRate {
		r.passthrough = true
		return r
	}
	// Cutoff relative to the input rate.
	fc := 0.5 * cutoff
	half := baseHalfTaps
	if outRate < inRate {
		ratio := float64(outRate) / float64(inRate)
		fc *= ratio
		half = int(math.Ceil(float64(baseHalfTaps) / ratio))
		if half > maxHalfTaps {
			half = maxHalfTaps
		}
	}
	r.half = half
	r.taps = 2 * half
	r.exact = r.den <= maxExactPhases
	if r.exact {
		r.phases = r.den
	} else {
		r.phases = tablePhases + 1
	}
	r.kernel = sharedKernel(kernelKey{r.phases, r.den, half, r.exact, fc})
	r.buf = make([][]float32, channels)
	r.Reset()
	return r
}

// makeKernel computes rows of taps for phase offsets p/phases (exact:
// p/den) of a sample. Row p, tap j (0..2h-1) weights input sample
// pos-h+1+j for an output at position pos+p/phases.
func makeKernel(rows int, exact bool, den, half int, fc float64) []float32 {
	taps := 2 * half
	k := make([]float32, rows*taps)
	i0 := besselI0(kaiserBeta)
	for p := 0; p < rows; p++ {
		var off float64
		if exact {
			off = float64(p) / float64(den)
		} else {
			off = float64(p) / float64(rows-1)
		}
		row := k[p*taps : (p+1)*taps]
		var sum float64
		for j := 0; j < taps; j++ {
			x := float64(j-half+1) - off // distance from the output position
			// Kaiser window over |x| <= half.
			t := x / float64(half)
			w := 0.0
			if t > -1 && t < 1 {
				w = besselI0(kaiserBeta*math.Sqrt(1-t*t)) / i0
			}
			v := 2 * fc * sinc(2*fc*x) * w
			row[j] = float32(v)
			sum += v
		}
		// Normalise DC gain to exactly 1 per phase (removes ripple from
		// truncation that would otherwise modulate with the phase).
		if sum != 0 {
			for j := range row {
				row[j] = float32(float64(row[j]) / sum)
			}
		}
	}
	return k
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 64; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
		if term < sum*1e-17 {
			break
		}
	}
	return sum
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Reset discards history (seek). The next output frame aligns with the
// next input frame.
func (r *Resampler) Reset() {
	if r.passthrough {
		return
	}
	for c := range r.buf {
		// half-1 zeros before the first sample: the centre tap of the
		// first output sits on input sample 0.
		b := r.buf[c][:0]
		for i := 0; i < r.half-1; i++ {
			b = append(b, 0)
		}
		r.buf[c] = b
	}
	r.pos = r.half - 1
	r.frac = 0
}

// Rates returns the configured input and output rates.
func (r *Resampler) Rates() (in, out int) { return r.inRate, r.outRate }

// OutputFrames returns an upper bound on the frames Process will produce
// for n more input frames (saturated at math.MaxInt on overflow).
func (r *Resampler) OutputFrames(n int) int {
	if n <= 0 {
		return 0
	}
	if r.passthrough {
		return n
	}
	if int64(n) > math.MaxInt64-int64(r.half)-1 {
		return math.MaxInt
	}
	num := int64(n) + int64(r.half) + 1
	if num > (math.MaxInt64-int64(r.step))/int64(r.den) {
		return math.MaxInt
	}
	out := num*int64(r.den)/int64(r.step) + 1
	if out > math.MaxInt {
		return math.MaxInt
	}
	return int(out)
}

// Process resamples interleaved src (len a multiple of the channel
// count) and appends the interleaved output to dst. Output lags input by
// the filter's half length until Flush.
func (r *Resampler) Process(dst, src []float32) []float32 {
	ch := r.channels
	n := len(src) / ch
	if r.passthrough {
		return append(dst, src[:n*ch]...)
	}
	// Deinterleave into the planar history.
	for c := 0; c < ch; c++ {
		b := r.buf[c]
		for i := 0; i < n; i++ {
			b = append(b, src[i*ch+c])
		}
		r.buf[c] = b
	}
	return r.run(dst)
}

// Flush appends the remaining output (the input is padded with silence)
// and resets the resampler.
func (r *Resampler) Flush(dst []float32) []float32 {
	if r.passthrough {
		return dst
	}
	// Produce output up to the last real input sample's time.
	end := len(r.buf[0]) // first index beyond real input
	for c := range r.buf {
		for i := 0; i < r.half; i++ {
			r.buf[c] = append(r.buf[c], 0)
		}
	}
	dst = r.runUntil(dst, end)
	r.Reset()
	return dst
}

func (r *Resampler) run(dst []float32) []float32 {
	return r.runUntil(dst, -1)
}

// runUntil produces outputs while the kernel fits in the buffer (and,
// when limit >= 0, while the output position is before limit), then
// drops consumed history.
func (r *Resampler) runUntil(dst []float32, limit int) []float32 {
	ch := r.channels
	taps, half := r.taps, r.half
	blen := len(r.buf[0])
	// Count outputs first so dst grows once.
	pos, frac := r.pos, r.frac
	count := 0
	for pos+half < blen && (limit < 0 || pos < limit) {
		count++
		frac += r.step
		pos += frac / r.den
		frac %= r.den
	}
	if count == 0 {
		return dst
	}
	base := len(dst)
	if count > (math.MaxInt-base)/ch {
		return dst
	}
	need := count * ch
	if cap(dst)-base < need {
		extra := need / 4
		if extra > math.MaxInt-base-need {
			extra = 0
		}
		nd := make([]float32, base, base+need+extra)
		copy(nd, dst)
		dst = nd
	}
	dst = dst[:base+need]
	for c := 0; c < ch; c++ {
		b := r.buf[c]
		pos, frac = r.pos, r.frac
		for k := 0; k < count; k++ {
			x := b[pos-half+1 : pos-half+1+taps]
			var v float32
			if r.exact {
				row := r.kernel[frac*taps : frac*taps+taps]
				v = dot(x, row)
			} else {
				// Interpolate between neighbouring table phases.
				fp := float64(frac) * float64(r.phases-1) / float64(r.den)
				i := int(fp)
				a := float32(fp - float64(i))
				r0 := r.kernel[i*taps : i*taps+taps]
				r1 := r.kernel[(i+1)*taps : (i+1)*taps+taps]
				v0, v1 := dot(x, r0), dot(x, r1)
				v = v0 + a*(v1-v0)
			}
			dst[base+k*ch+c] = v
			frac += r.step
			pos += frac / r.den
			frac %= r.den
		}
	}
	r.pos, r.frac = pos, frac
	// Drop history no longer needed: keep from pos-half+1.
	drop := r.pos - half + 1
	if drop > 0 {
		for c := range r.buf {
			b := r.buf[c]
			nb := copy(b, b[drop:])
			r.buf[c] = b[:nb]
		}
		r.pos -= drop
	}
	return dst
}

func dot(x, k []float32) float32 {
	k = k[:len(x)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(x); i += 4 {
		s0 += x[i] * k[i]
		s1 += x[i+1] * k[i+1]
		s2 += x[i+2] * k[i+2]
		s3 += x[i+3] * k[i+3]
	}
	for ; i < len(x); i++ {
		s0 += x[i] * k[i]
	}
	return (s0 + s1) + (s2 + s3)
}

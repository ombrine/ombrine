// Copyright 2022 The Chromium Authors
// Copyright 2020 The Chromium Authors
// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file (Chromium's BSD-3-Clause licence, reproduced
// in the Chromium Blink Web Audio entry of THIRD_PARTY_NOTICES.md).
//
// OscillatorNode rendering and PeriodicWave band-limited tables, ported
// from Blink: modules/webaudio/oscillator_handler.cc,
// modules/webaudio/cpu/x86/oscillator_kernel_sse2.cc and
// modules/webaudio/periodic_wave_handler.cc. The float32/float64 order
// of operations follows Blink on x86-64 so that the rendered samples
// match Chromium's (audio fingerprinting compares them). Each SSE lane
// is computed as the same IEEE operation in scalar code; explicit
// conversions keep the Go compiler from fusing multiply-adds.
//
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine.

package webaudio

import (
	"math"
	"runtime"
	"sync"
	"sync/atomic"
)

// Thresholds on the phase increment (table entries per sample) that
// select linear, 3-point or 5-point Lagrange interpolation.
const (
	interpolate2Point = float32(0.3)
	interpolate3Point = float32(0.16)
)

// Wave table layout (Blink periodic_wave_handler.cc).
const (
	numberOfOctaveBands  = 3
	maxPeriodicWaveSize  = 16384
	centsPerOctave       = float32(1200)
	centsPerRange        = centsPerOctave / numberOfOctaveBands
	periodicWaveSizeLow  = 2048
	periodicWaveSizeMid  = 4096
	maxWaveTableBytes    = 256 << 20 // all custom-wave tables together
	builtinWaveSizeCount = 3
)

// periodicWaveSize picks the table size for a sample rate (shorter FFTs
// at low rates; 4096 around 44.1 kHz as Chromium does).
func periodicWaveSize(rate float32) int {
	switch {
	case rate <= 24000:
		return periodicWaveSizeLow
	case rate <= 88200:
		return periodicWaveSizeMid
	}
	return maxPeriodicWaveSize
}

func sizeClass(size int) int {
	switch size {
	case periodicWaveSizeLow:
		return 0
	case periodicWaveSizeMid:
		return 1
	}
	return 2
}

// numberOfRanges is lround(3 * log2f(size)): 33, 36 or 42.
func numberOfRanges(size int) int {
	return int(math.Round(numberOfOctaveBands * math.Log2(float64(size))))
}

// PeriodicWave is a waveform given by Fourier coefficients. Its
// band-limited tables are built on first use for each table size (one
// table per pitch range, each with the partials that stay below
// Nyquist for fundamentals in that range).
type PeriodicWave struct {
	real, imag []float32 // custom coefficients (nil for built-in types)
	typ        string    // built-in type, "" for custom waves
	normalize  bool

	mu     sync.Mutex
	sets   [builtinWaveSizeCount]*waveSet
	failed [builtinWaveSizeCount]bool // over the table memory budget
}

// waveSet is the table set of one wave at one size.
type waveSet struct {
	size   int
	tables [][]float32
}

// MaxPeriodicWaveCoefficients bounds custom waves.
const MaxPeriodicWaveCoefficients = 8192

// waveTableBytes counts the memory of custom-wave tables alive.
var waveTableBytes atomic.Int64

// NewPeriodicWave creates a custom wave from real and imag coefficients
// (equal lengths, at least 2, at most MaxPeriodicWaveCoefficients).
func NewPeriodicWave(real, imag []float32, disableNormalization bool) (*PeriodicWave, error) {
	if len(real) != len(imag) || len(real) < 2 || len(real) > MaxPeriodicWaveCoefficients {
		return nil, ErrIndexSize
	}
	return &PeriodicWave{
		real:      append([]float32(nil), real...),
		imag:      append([]float32(nil), imag...),
		normalize: !disableNormalization,
	}, nil
}

var (
	builtinMu    sync.Mutex
	builtinWaves = map[string]*PeriodicWave{}
)

// builtinWave returns the shared PeriodicWave of a standard type.
func builtinWave(typ string) *PeriodicWave {
	builtinMu.Lock()
	defer builtinMu.Unlock()
	if w := builtinWaves[typ]; w != nil {
		return w
	}
	w := &PeriodicWave{typ: typ, normalize: true}
	builtinWaves[typ] = w
	return w
}

// basicCoefficients returns the Fourier coefficients of a built-in type
// for a table size (Blink GenerateBasicWaveform, float32 arithmetic).
func basicCoefficients(typ string, size int) (real, imag []float32) {
	half := size / 2
	real = make([]float32, half)
	imag = make([]float32, half)
	pi := float32(math.Pi)
	for n := 1; n < half; n++ {
		piFactor := 2 / float32(float32(n)*pi)
		var b float32
		switch typ {
		case WaveSine:
			if n == 1 {
				b = 1
			}
		case WaveSquare:
			if n&1 == 1 {
				b = 2 * piFactor
			}
		case WaveSawtooth:
			if n&1 == 1 {
				b = piFactor
			} else {
				b = -piFactor
			}
		case WaveTriangle:
			if n&1 == 1 {
				b = 2 * float32(piFactor*piFactor)
				if ((n-1)>>1)&1 == 1 {
					b = -b
				}
			}
		}
		imag[n] = b
	}
	return real, imag
}

// tables returns the table set for size, building it on first use; nil
// when custom-wave tables would exceed their memory budget (the
// oscillator then outputs silence, as Chromium does when allocating the
// tables fails).
func (w *PeriodicWave) tables(size int) *waveSet {
	c := sizeClass(size)
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := w.sets[c]; s != nil {
		return s
	}
	if w.failed[c] {
		return nil
	}
	real, imag := w.real, w.imag
	if w.typ != "" {
		real, imag = basicCoefficients(w.typ, size)
	} else {
		bytes := int64(numberOfRanges(size)) * int64(size) * 4
		if waveTableBytes.Add(bytes) > maxWaveTableBytes {
			waveTableBytes.Add(-bytes)
			w.failed[c] = true
			return nil
		}
		defer func() {
			runtime.AddCleanup(w.sets[c], func(b int64) { waveTableBytes.Add(-b) }, bytes)
		}()
	}
	w.sets[c] = buildWaveSet(real, imag, size, w.normalize)
	return w.sets[c]
}

// buildWaveSet converts the coefficients into time-domain tables, one
// per pitch range, culling more high partials in higher ranges (Blink
// CreateBandLimitedTables). Chromium runs a float32 inverse FFT; here
// each table entry is computed in float64 and rounded once, which agrees
// with Chromium's tables to within its FFT rounding error.
func buildWaveSet(real, imag []float32, size int, normalize bool) *waveSet {
	half := size / 2
	ncomp := min(len(real), half)
	nr := numberOfRanges(size)
	s := &waveSet{size: size, tables: make([][]float32, nr)}
	normalizationScale := float32(0.5)
	re := make([]float64, size)
	im := make([]float64, size)
	tw := tableTwiddles(size)
	for r := 0; r < nr; r++ {
		centsToCull := float32(r) * centsPerRange
		cullingScale := math.Pow(2, float64(-centsToCull/centsPerOctave))
		partials := uint32(cullingScale * float64(half))
		keep := min(ncomp, int(partials)+1)
		clear(re)
		clear(im)
		for k := 1; k < keep; k++ {
			re[k] = float64(real[k])
			im[k] = float64(imag[k])
		}
		// x[n] = 2 * sum_k a_k cos(2 pi k n/N) + b_k sin(2 pi k n/N)
		//      = 2 * Re(FFT(a + j b)[n]) with the forward transform.
		tableFFT(re, im, tw)
		t := make([]float32, size)
		for i := range t {
			t[i] = float32(2 * re[i])
		}
		if normalize && r == 0 {
			var peak float32
			for _, v := range t {
				if a := float32(math.Abs(float64(v))); a > peak {
					peak = a
				}
			}
			if peak != 0 {
				normalizationScale = 1 / peak
			}
		}
		for i := range t {
			t[i] *= normalizationScale
		}
		s.tables[r] = t
	}
	return s
}

// tableTwiddles returns e^(-2 pi i k/size) for k < size/2, each from
// its own sin/cos (no recurrence drift).
func tableTwiddles(size int) []complex128 {
	tw := make([]complex128, size/2)
	for k := range tw {
		s, c := math.Sincos(-2 * math.Pi * float64(k) / float64(size))
		tw[k] = complex(c, s)
	}
	return tw
}

// tableFFT is an in-place radix-2 forward complex FFT with precomputed
// twiddles (len(re) a power of two, len(tw) == len(re)/2).
func tableFFT(re, im []float64, tw []complex128) {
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
		step := n / size
		for start := 0; start < n; start += size {
			for k := 0; k < size/2; k++ {
				w := tw[k*step]
				cr, ci := real(w), imag(w)
				a, b := start+k, start+k+size/2
				tr := float64(re[b]*cr) - float64(im[b]*ci)
				ti := float64(re[b]*ci) + float64(im[b]*cr)
				re[b], im[b] = re[a]-tr, im[a]-ti
				re[a], im[a] = re[a]+tr, im[a]+ti
			}
		}
	}
}

// waveView is a table set seen from one context sample rate.
type waveView struct {
	*waveSet
	nr        int
	lowest    float32 // lowest fundamental: rate / size
	rateScale float32 // table entries per second per Hz: size / rate
	mask      uint32
}

func newWaveView(s *waveSet, rate float32) waveView {
	return waveView{
		waveSet:   s,
		nr:        len(s.tables),
		lowest:    rate / float32(s.size),
		rateScale: float32(s.size) / rate,
		mask:      uint32(s.size - 1),
	}
}

// waveData returns the tables with fewer (lower) and more (higher)
// partials for a fundamental, and the factor to interpolate between
// them (Blink WaveDataForFundamentalFrequency).
func (v *waveView) waveData(f float32) (lower, higher []float32, factor float32) {
	f = float32(math.Abs(float64(f)))
	ratio := float32(0.5)
	if f > 0 {
		ratio = f / v.lowest
	}
	cents := float32(float32(math.Log2(float64(ratio))) * centsPerOctave)
	pitch := 1 + cents/centsPerRange
	// std::clamp
	if pitch < 0 {
		pitch = 0
	} else if hi := float32(v.nr - 1); hi < pitch {
		pitch = hi
	}
	i1 := int(pitch)
	i2 := i1
	if i1 < v.nr-1 {
		i2 = i1 + 1
	}
	return v.tables[i2], v.tables[i1], pitch - float32(i1)
}

// doInterpolation interpolates the tables at a read index: linear for
// large increments, 3- or 5-point Lagrange for small ones (Blink
// DoInterpolation, in float64).
func doInterpolation(vri float64, incr float32, mask uint32, tif float32, lower, higher []float32) float32 {
	var sl, sh float64
	r0 := uint32(vri)
	switch {
	case incr >= interpolate2Point:
		f := float64(float32(vri) - float32(r0))
		r2 := (r0 + 1) & mask
		r0 &= mask
		sh = float64((1-f)*float64(higher[r0])) + float64(f*float64(higher[r2]))
		sl = float64((1-f)*float64(lower[r0])) + float64(f*float64(lower[r2]))
	case incr >= interpolate3Point:
		t := vri - float64(r0)
		a := [3]float64{0.5 * t * (t - 1), 1 - float64(t*t), 0.5 * t * (t + 1)}
		for k := 0; k < 3; k++ {
			i := (r0 + uint32(k) - 1) & mask
			sl += float64(a[k] * float64(lower[i]))
			sh += float64(a[k] * float64(higher[i]))
		}
	default:
		t := vri - float64(r0)
		t2 := float64(t * t)
		a := [5]float64{
			t * (t2 - 1) * (t - 2) / 24,
			-t * (t - 1) * (t2 - 4) / 6,
			(t2 - 1) * (t2 - 4) / 4,
			-t * (t + 1) * (t2 - 4) / 6,
			t * (t2 - 1) * (t + 2) / 24,
		}
		for k := 0; k < 5; k++ {
			i := (r0 + uint32(k) - 2) & mask
			sl += float64(a[k] * float64(lower[i]))
			sh += float64(a[k] * float64(higher[i]))
		}
	}
	tf := float64(tif)
	return float32(float64(float64(1-tif)*sh) + float64(tf*sl))
}

// wrapIndex wraps a read index into [0, size) (floor-based, float64).
func wrapIndex(v, size float64) float64 {
	return v - math.Floor(v*(1/size))*size
}

// wrapLane is the SSE wrap of a float32 read index (truncate, adjust to
// floor, subtract the multiple of size).
func wrapLane(x, size float32) float32 {
	r := x * (1 / size)
	f := int32(r)
	if r < float32(f) {
		f--
	}
	return x - float32(float32(f)*size)
}

// lerpTables interpolates within both tables, then between them, in
// float32 (the vector kernels' formula).
func lerpTables(lower, higher []float32, r0, r1 uint32, fac, tif float32) float32 {
	sh := higher[r0] + float32(fac*(higher[r1]-higher[r0]))
	sl := lower[r0] + float32(fac*(lower[r1]-lower[r0]))
	return sh + float32(tif*(sl-sh))
}

// processKRate renders n frames at a constant frequency (Blink
// ProcessKRate with the SSE2 kernel: four float32 read indices stepping
// by 4*incr, then the scalar kernel for a remainder).
func (o *oscillator) processKRate(v *waveView, dst []float32, frequency float32) {
	n := len(dst)
	size := float64(v.size)
	lower, higher, tif := v.waveData(frequency)
	incr := float32(frequency * v.rateScale)
	vri := o.vri
	if incr >= interpolate2Point {
		k := 0
		vIndex := vri
		if n >= 4 {
			ws := float32(v.size)
			var lane [4]float32
			for m := 0; m < 4; m++ {
				lane[m] = wrapLane(float32(vri+float64(float32(float32(m)*incr))), ws)
			}
			step := 4 * incr
			for ; k+4 <= n; k += 4 {
				for m := 0; m < 4; m++ {
					x := lane[m]
					r0 := uint32(int32(x)) & v.mask
					r1 := (r0 + 1) & v.mask
					dst[k+m] = lerpTables(lower, higher, r0, r1, x-float32(r0), tif)
					lane[m] = wrapLane(x+step, ws)
				}
			}
			vIndex += float64(float32(float32(k) * incr))
			vIndex = wrapIndex(vIndex, size)
		}
		for ; k < n; k++ { // scalar kernel (float64 index)
			r0 := uint32(vIndex)
			fac := float32(vIndex) - float32(r0)
			r0 &= v.mask
			dst[k] = lerpTables(lower, higher, r0, (r0+1)&v.mask, fac, tif)
			vIndex += float64(incr)
			vIndex = wrapIndex(vIndex, size)
		}
		vri += float64(float32(float32(n) * incr))
		o.vri = wrapIndex(vri, size)
		return
	}
	ai := float32(math.Abs(float64(incr)))
	for k := 0; k < n; k++ {
		dst[k] = doInterpolation(vri, ai, v.mask, tif, lower, higher)
		vri += float64(incr)
		vri = wrapIndex(vri, size)
	}
	o.vri = vri
}

// processARate renders n frames with per-frame increments (Blink
// ProcessARate: the SSE2 kernel with float64 indices on groups of four,
// Lagrange interpolation when some increment is small, the scalar path
// for the remainder). incrs is indexed from the start of the quantum,
// as in Blink, even when dst starts later.
func (o *oscillator) processARate(v *waveView, dst []float32, incrs []float32) {
	n := len(dst)
	size := float64(v.size)
	invRateScale := 1 / v.rateScale
	vri := o.vri
	k := 0
	for ; k+4 <= n; k += 4 {
		big := true
		var lower, higher [4][]float32
		var tif [4]float32
		for m := 0; m < 4; m++ {
			pi := incrs[k+m]
			big = big && float32(math.Abs(float64(pi))) >= interpolate2Point
			lower[m], higher[m], tif[m] = v.waveData(float32(invRateScale * pi))
		}
		if big {
			var sum [4]float64
			sum[0] = float64(incrs[k])
			for m := 1; m < 4; m++ {
				sum[m] = sum[m-1] + float64(incrs[k+m])
			}
			for m := 0; m < 4; m++ {
				x := vri
				if m > 0 {
					x += sum[m-1]
				}
				r := x * (1 / size)
				f := int32(r)
				if r < float64(f) {
					f--
				}
				x -= float64(f) * size
				ri := int32(x)
				fac := float32(x) - float32(ri)
				r0 := uint32(ri) & v.mask
				r1 := uint32(ri+1) & v.mask
				dst[k+m] = lerpTables(lower[m], higher[m], r0, r1, fac, tif[m])
			}
			vri += sum[3]
			vri = wrapIndex(vri, size)
			continue
		}
		for m := 0; m < 4; m++ {
			pi := incrs[k+m]
			dst[k+m] = doInterpolation(vri, float32(math.Abs(float64(pi))), v.mask, tif[m], lower[m], higher[m])
			vri += float64(pi)
			vri = wrapIndex(vri, size)
		}
	}
	for ; k < n; k++ {
		pi := incrs[k]
		lower, higher, tif := v.waveData(float32(invRateScale * pi))
		dst[k] = doInterpolation(vri, float32(math.Abs(float64(pi))), v.mask, tif, lower, higher)
		vri += float64(pi)
		vri = wrapIndex(vri, size)
	}
	o.vri = vri
}

// clampFrequency limits f to [-nyquist, nyquist]; NaN becomes nyquist.
func clampFrequency(f, nyquist float32) float32 {
	if f != f {
		return nyquist
	}
	return clampTo(f, -nyquist, nyquist)
}

func exp2f(x float32) float32 { return float32(math.Exp2(float64(x))) }

// phaseIncrements fills o.incr when frequency or detune change within
// the quantum and reports whether they do (Blink
// CalculateSampleAccuratePhaseIncrements); otherwise the k-rate path
// uses the constant frequency.
func (o *oscillator) phaseIncrements(frame int64, rateScale, nyquist float32) bool {
	finalScale := rateScale
	accurate, freqChanges := false, false
	if o.freq.Rate == ARate && o.freq.sampleAccurate(frame) {
		accurate, freqChanges = true, true
		copy(o.incr[:], o.freq.values[:])
	} else {
		finalScale *= o.freq.values[0]
	}
	if o.detune.Rate == ARate && o.detune.sampleAccurate(frame) {
		accurate = true
		dv := o.incr[:]
		if freqChanges {
			dv = o.detuneBuf[:]
		}
		copy(dv, o.detune.values[:])
		k := float32(1.0 / 1200)
		for i := range dv {
			dv[i] = exp2f(dv[i] * k)
		}
		if freqChanges {
			for i := range dv {
				o.incr[i] = dv[i] * o.incr[i]
			}
		}
	} else {
		finalScale *= exp2f(o.detune.values[0] / 1200)
	}
	if accurate {
		for i := range o.incr {
			o.incr[i] = clampFrequency(o.incr[i], nyquist) * finalScale
		}
	}
	return accurate
}

func (o *oscillator) process(n *Node, _, out []*Bus, frame int64) {
	first := !o.begun
	a, b, ok := o.span(frame)
	ob := out[0]
	ob.zero(1)
	if !ok || o.wave == nil {
		return
	}
	rate := float32(n.ctx.rate)
	s := o.wave.tables(periodicWaveSize(rate))
	if s == nil {
		return
	}
	o.begun = true
	ob.silent = false
	v := newWaveView(s, rate)
	nyquist := rate / 2
	accurate := o.phaseIncrements(frame, v.rateScale, nyquist)
	var frequency float32
	if !accurate {
		frequency = o.freq.values[0] * exp2f(o.detune.values[0]/1200)
		frequency = clampFrequency(frequency, nyquist)
	}
	// Blink renders from the start frame to the end of the quantum and
	// zeroes the frames after a stop afterwards.
	d := ob.ch[0][:]
	start := a
	if first {
		// Sub-sample start: offset the phase by the fraction of a frame.
		sfo := o.startTime*n.ctx.rate - float64(o.startFrame)
		if sfo > 0 {
			start++
			o.vri += float64(float64(1-sfo) * float64(frequency) * float64(v.rateScale))
		} else if sfo < 0 {
			o.vri = -sfo * float64(frequency) * float64(v.rateScale)
		}
	}
	if start < Quantum {
		if accurate {
			o.processARate(&v, d[start:], o.incr[:])
		} else {
			o.processKRate(&v, d[start:], frequency)
		}
	}
	for i := b; i < Quantum; i++ {
		d[i] = 0
	}
}

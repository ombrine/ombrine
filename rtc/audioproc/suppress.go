package audioproc

import "math"

// Spectral post-processing: residual echo suppression, noise suppression,
// comfort noise and voice activity, in one short-time Fourier transform.
//
// Window: sqrt-Hann of one frame (10 ms), hop of half a frame, so analysis
// and synthesis windows overlap-add to one and the added latency is 5 ms.
//
// Residual echo. Two per-band estimates, each the regression slope of
// error-power fluctuations on a reference-power fluctuation (near-end speech
// is uncorrelated with the far end, so it does not bias the slope):
//   - on the linear filter's echo estimate |Y|^2 (what the filter got
//     right predicts what it got wrong in proportion, the "leakage");
//   - on a reverberant render power (|X|^2 with an exponential tail), which
//     covers an unconverged filter, an echo path change and the speaker's
//     non-linear distortion within a band.
// The larger of the two, held with a reverberation decay, is suppressed by
// spectral subtraction with over-subtraction, down to a deep floor.
//
// Noise. A minima-controlled recursive averaging tracker (speech presence
// from the ratio of the smoothed power to its running minimum) estimates
// the noise power per bin; the gain is a Wiener gain on the decision-directed
// a-priori SNR, floored at the noise suppression depth.
//
// Comfort noise fills bins that echo suppression pushed below the noise
// floor the listener would otherwise hear, so the background does not pump
// with the far-end voice.

const (
	nsFloorDB   = -18 // noise suppression depth
	echoFloorDB = -45
	revDecay    = 0.75 // per hop (5 ms): about 0.3 s reverberation time
	ddBeta      = 0.96
	mcraWindow  = 160 // hops per minimum-tracking half window (0.8 s)
)

var echoOver = 3.0 // over-subtraction of the residual echo estimate

// xsDecay is the memory of the render power regressor, per hop: the
// residual echo of a partly converged filter is a smear of the render over
// the filter's whole span, not just the last few milliseconds.
var xsDecay = 0.95

// capHeadroom is how much more residual echo than "echo / held ERLE" the
// suppressor may assume once the filter is trusted.
var capHeadroom = 8.0

var bandEdgesHz = [...]float64{0, 200, 400, 600, 800, 1000, 1250, 1500, 1750, 2000, 2500, 3000,
	3500, 4000, 5000, 6000, 7000, 8000, 10000, 12000, 16000, 20000, 24001}

type suppressor struct {
	n, hop, nb int
	fft        *rfft
	win        []float64

	inE, inY, inX []float64 // analysis buffers (n samples)
	tbuf          []float64
	E, Y, X       []complex128
	ov            []float64 // synthesis overlap (hop samples)
	out           []float64 // output of the current frame (n samples)

	band  []int // band of each bin
	nband int

	// residual echo model per band
	bme, bmy, bmx, bcey, bvy, bcex, bvx []float64
	bse, bsy, bsx                       []float64 // smoothed band powers
	leakB, gainB                        []float64
	xs                                  []float64 // reverberant render power per bin
	res                                 []float64 // residual echo power per bin (held)
	ps                                  []float64 // smoothed |E|^2

	// noise model per bin
	smooth, smin, stmp, spp, noise []float64
	mcraCount                      int
	prevClean                      []float64 // |G E|^2 of the previous hop
	hops                           int
	gain                           []float64

	rand rng

	nsFloor, echoFloor float64

	// per-frame outputs
	voiceProb     float64
	noisePow      float64 // time-domain noise variance estimate (input to the gains)
	echoPresent   float64 // fraction of hops in this frame with suppressed echo
	resEchoLikely float64
	hgain         []float64 // linear filter path gain per bin (set by the caller each frame)
	hcapB         []float64 // per band cap of gainB derived from hgain
	capOn         bool
	erleHold      float64 // the linear filter's held ERLE (linear), set with hgain
	fast          int     // hops left in fast re-estimation after an echo path change
	speechLo      int
	speechHi      int
}

func newSuppressor(n, rate int) *suppressor {
	s := &suppressor{n: n, hop: n / 2, nb: n/2 + 1, fft: newRFFT(n)}
	s.win = make([]float64, n)
	for i := range s.win {
		s.win[i] = math.Sqrt(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
	}
	s.inE = make([]float64, n)
	s.inY = make([]float64, n)
	s.inX = make([]float64, n)
	s.tbuf = make([]float64, n)
	s.E = make([]complex128, s.nb)
	s.Y = make([]complex128, s.nb)
	s.X = make([]complex128, s.nb)
	s.ov = make([]float64, s.hop)
	s.out = make([]float64, n)
	s.band = make([]int, s.nb)
	binHz := float64(rate) / float64(n)
	b := 0
	for k := 0; k < s.nb; k++ {
		f := float64(k) * binHz
		for b+1 < len(bandEdgesHz)-1 && f >= bandEdgesHz[b+1] {
			b++
		}
		s.band[k] = b
	}
	s.nband = s.band[s.nb-1] + 1
	mk := func(m int) []float64 { return make([]float64, m) }
	s.bme, s.bmy, s.bmx = mk(s.nband), mk(s.nband), mk(s.nband)
	s.bcey, s.bvy, s.bcex, s.bvx = mk(s.nband), mk(s.nband), mk(s.nband), mk(s.nband)
	s.leakB, s.gainB = mk(s.nband), mk(s.nband)
	s.bse, s.bsy, s.bsx = mk(s.nband), mk(s.nband), mk(s.nband)
	s.hgain, s.hcapB = mk(s.nb), mk(s.nband)
	s.erleHold = 1
	s.xs, s.res, s.ps = mk(s.nb), mk(s.nb), mk(s.nb)
	s.smooth, s.smin, s.stmp, s.spp, s.noise = mk(s.nb), mk(s.nb), mk(s.nb), mk(s.nb), mk(s.nb)
	s.prevClean, s.gain = mk(s.nb), mk(s.nb)
	s.rand.s = 0x9E3779B97F4A7C15
	s.nsFloor = math.Pow(10, nsFloorDB/20.0)
	s.echoFloor = math.Pow(10, echoFloorDB/20.0)
	s.speechLo = int(300 / binHz)
	s.speechHi = int(math.Min(3400/binHz, float64(s.nb-1)))
	s.reset()
	return s
}

func (s *suppressor) reset() {
	for _, v := range [][]float64{s.inE, s.inY, s.inX, s.ov, s.bme, s.bmy, s.bmx, s.bcey, s.bvy,
		s.bcex, s.bvx, s.leakB, s.gainB, s.bse, s.bsy, s.bsx, s.xs, s.res, s.ps, s.smooth, s.spp, s.noise, s.prevClean} {
		clear(v)
	}
	for k := range s.smin {
		s.smin[k], s.stmp[k] = math.Inf(1), math.Inf(1)
		s.gain[k] = 1
	}
	s.mcraCount, s.hops, s.fast = 0, 0, 0
}

// process filters one frame. e is the echo-cancelled capture, y the linear
// echo estimate and x the render aligned to the echo (all n samples; y and x
// are ignored when aec is false). The result is in s.out, delayed by one hop.
func (s *suppressor) process(e, y, x []float64, aec, ns bool) {
	h := s.hop
	var vp, ep, rl float64
	var np float64
	for j := 0; j < 2; j++ {
		copy(s.inE, s.inE[h:])
		copy(s.inE[h:], e[j*h:(j+1)*h])
		if aec {
			copy(s.inY, s.inY[h:])
			copy(s.inY[h:], y[j*h:(j+1)*h])
			copy(s.inX, s.inX[h:])
			copy(s.inX[h:], x[j*h:(j+1)*h])
		}
		v, ec, r, nz := s.hopProcess(aec, ns)
		vp += v
		ep += ec
		rl = math.Max(rl, r)
		np += nz
		// Synthesis: first half completes the overlap.
		for i := 0; i < h; i++ {
			s.out[j*h+i] = s.ov[i] + s.tbuf[i]*s.win[i]
			s.ov[i] = s.tbuf[h+i] * s.win[h+i]
		}
	}
	s.voiceProb = vp / 2
	s.echoPresent = ep / 2
	s.resEchoLikely = rl
	s.noisePow = np / 2
}

func (s *suppressor) analyze(in []float64, dst []complex128) {
	for i, v := range in {
		s.tbuf[i] = v * s.win[i]
	}
	s.fft.forward(s.tbuf, dst)
}

func pow2(c complex128) float64 { return real(c)*real(c) + imag(c)*imag(c) }

// hopProcess computes the gains for one hop and leaves the synthesized
// (unwindowed) time block in s.tbuf. It returns the hop's voice
// probability, whether echo was being suppressed, a residual-echo
// likelihood and the noise variance estimate.
func (s *suppressor) hopProcess(aec, ns bool) (voice, echo, resLikely, noiseVar float64) {
	nb := s.nb
	s.hops++
	s.analyze(s.inE, s.E)
	if aec {
		s.analyze(s.inY, s.Y)
		s.analyze(s.inX, s.X)
		s.updateEchoModel()
	} else {
		clear(s.res)
	}
	// Smoothed error power and echo gain.
	var eTot, rTot float64
	for k := 0; k < nb; k++ {
		e2 := pow2(s.E[k])
		s.ps[k] = 0.5*s.ps[k] + 0.5*e2
		eTot += e2
		rTot += s.res[k]
	}
	// Noise tracking on the echo-free part of the error.
	s.updateNoise()

	var sppSum float64
	var cleanSpeech, noiseSpeech float64
	for k := 0; k < nb; k++ {
		e2 := pow2(s.E[k])
		ge := 1.0
		if aec && s.res[k] > 0 {
			ps := math.Max(s.ps[k], e2)
			ge = 1 - echoOver*s.res[k]/(ps+1e-20)
			if ge < s.echoFloor {
				ge = s.echoFloor
			}
		}
		gn := 1.0
		nk := s.noise[k]
		if ns && nk > 0 {
			gamma := e2 / nk
			if gamma > 1e6 {
				gamma = 1e6
			}
			xi := ddBeta*s.prevClean[k]/nk + (1-ddBeta)*math.Max(gamma-1, 0)
			if xi < 1e-3 {
				xi = 1e-3
			}
			gn = xi / (1 + xi)
			if gn < s.nsFloor {
				gn = s.nsFloor
			}
		}
		g := ge * gn
		// Gentle temporal smoothing of the gain's rise (falls are immediate)
		// against musical noise.
		if g > s.gain[k] {
			g = 0.5*s.gain[k] + 0.5*g
		}
		s.gain[k] = g
		s.prevClean[k] = g * g * e2
		// Comfort noise up to the level the noise gain alone would leave.
		bg := 1.0
		if ns {
			bg = s.nsFloor
		}
		out := s.E[k] * complex(g, 0)
		if aec && nk > 0 && g < bg {
			cn := (bg*bg - g*g) * nk
			if cn > 0 {
				a := math.Sqrt(cn)
				sn, cs := math.Sincos(2 * math.Pi * s.rand.unit())
				out += complex(a*cs, a*sn)
			}
		}
		s.E[k] = out
		if k >= s.speechLo && k <= s.speechHi {
			sppSum += s.spp[k]
			cleanSpeech += s.prevClean[k]
			noiseSpeech += nk
		}
	}
	// DC and Nyquist must stay real for the inverse real FFT.
	s.E[0] = complex(real(s.E[0]), 0)
	s.E[nb-1] = complex(real(s.E[nb-1]), 0)
	s.fft.inverse(s.E, s.tbuf)

	cnt := float64(s.speechHi - s.speechLo + 1)
	p := sppSum / cnt
	snr := cleanSpeech / (noiseSpeech + 1e-20)
	if snr > 3 {
		voice = p
	}
	if eTot > 0 && rTot > 0.05*eTot {
		echo = 1
	}
	if eTot > 0 {
		resLikely = math.Min(1, rTot/eTot)
	}
	var ntot float64
	for k := 0; k < nb; k++ {
		ntot += s.noise[k]
	}
	noiseVar = 4 * ntot / float64(s.n*s.n)
	return
}

// updateEchoModel updates the per-band regressions and the residual echo
// estimate s.res.
func (s *suppressor) updateEchoModel() {
	nb := s.nb
	// Reverberant render power.
	for k := 0; k < nb; k++ {
		s.xs[k] = pow2(s.X[k]) + xsDecay*s.xs[k]
	}
	if s.capOn {
		var cnt [len(bandEdgesHz)]float64
		clear(s.hcapB)
		for k := 0; k < nb; k++ {
			s.hcapB[s.band[k]] += s.hgain[k]
			cnt[s.band[k]]++
		}
		// xs holds about 1/(1-xsDecay) hops of render power; the residual
		// is the echo the path gain predicts, reduced by the ERLE the
		// filter has shown, with 6 dB of headroom.
		// The band's gain is floored at the mean over bands: loudspeaker
		// distortion moves energy into bands where the far end (and so the
		// learned path) has little.
		var mean float64
		for b := 0; b < s.nband; b++ {
			s.hcapB[b] /= math.Max(cnt[b], 1)
			mean += s.hcapB[b]
		}
		mean /= float64(s.nband)
		for b := 0; b < s.nband; b++ {
			s.hcapB[b] = capHeadroom * (1 - xsDecay) * math.Max(s.hcapB[b], mean) / s.erleHold
		}
	}
	// Band powers.
	var be, by, bx [len(bandEdgesHz)]float64
	for k := 0; k < nb; k++ {
		b := s.band[k]
		be[b] += pow2(s.E[k])
		by[b] += pow2(s.Y[k])
		bx[b] += s.xs[k]
	}
	a := 0.995 // about 1 s
	if s.fast > 0 {
		a = 0.97
		s.fast--
	}
	for b := 0; b < s.nband; b++ {
		// Smooth the band powers a little (the same linear smoothing on both
		// sides keeps them proportional but cuts the estimation noise that
		// biases a regression slope low).
		s.bse[b] = 0.5*s.bse[b] + 0.5*be[b]
		s.bsy[b] = 0.5*s.bsy[b] + 0.5*by[b]
		s.bsx[b] = 0.5*s.bsx[b] + 0.5*bx[b]
		if bx[b] < 1e-9*float64(s.n) { // render silent in this band: no information
			continue
		}
		de, dy, dx := s.bse[b]-s.bme[b], s.bsy[b]-s.bmy[b], s.bsx[b]-s.bmx[b]
		s.bme[b] = 0.98*s.bme[b] + 0.02*s.bse[b]
		s.bmy[b] = 0.98*s.bmy[b] + 0.02*s.bsy[b]
		s.bmx[b] = 0.98*s.bmx[b] + 0.02*s.bsx[b]
		s.bcey[b] = a*s.bcey[b] + (1-a)*de*dy
		s.bvy[b] = a*s.bvy[b] + (1-a)*dy*dy
		s.bcex[b] = a*s.bcex[b] + (1-a)*de*dx
		s.bvx[b] = a*s.bvx[b] + (1-a)*dx*dx
		l := 0.0
		if s.bvy[b] > 1e-30 {
			l = clamp(s.bcey[b]/s.bvy[b], 0, 1)
		}
		g := 0.0
		if s.bvx[b] > 1e-30 {
			g = clamp(s.bcex[b]/s.bvx[b], 0, 100)
		}
		// Without fast mode, the render regression may not claim more
		// residual than the linear filter's own echo path gain allows (with
		// headroom): it keeps chance correlation between the two talkers'
		// syllable rhythms from suppressing the near end when there is
		// little or no echo.
		if s.capOn && s.fast == 0 {
			g = math.Min(g, s.hcapB[b])
			l = math.Min(l, capHeadroom/s.erleHold)
		}
		if s.fast > 0 && s.bmx[b] > 0 {
			// After an echo path change, until the regressions have caught
			// up: the plain power ratio (which near-end speech inflates, so
			// this errs on the side of suppression).
			g = math.Max(g, clamp(s.bme[b]/s.bmx[b], 0, 100))
		}
		s.leakB[b], s.gainB[b] = l, g
	}
	for k := 0; k < nb; k++ {
		b := s.band[k]
		r := math.Max(s.leakB[b]*pow2(s.Y[k]), s.gainB[b]*s.xs[k])
		held := revDecay * s.res[k]
		if held > r {
			r = held
		}
		s.res[k] = r
	}
}

// pathChanged makes the residual echo model re-learn quickly.
func (s *suppressor) pathChanged() { s.fast = 200 }

// updateNoise runs the minima-controlled noise tracker on |E|^2 minus the
// residual echo estimate.
func (s *suppressor) updateNoise() {
	nb := s.nb
	first := s.hops <= 1
	s.mcraCount++
	restart := s.mcraCount >= mcraWindow
	if restart {
		s.mcraCount = 0
	}
	for k := 0; k < nb; k++ {
		e2 := pow2(s.E[k])
		p := e2 - echoOver*s.res[k]
		if p < 0.01*e2 {
			p = 0.01 * e2
		}
		// Frequency smoothing over three bins.
		ps := p
		if k > 0 && k < nb-1 {
			ps = 0.25*(pow2(s.E[k-1])+pow2(s.E[k+1])) + 0.5*e2
			ps = math.Min(ps, 2*p)
		}
		if first {
			s.smooth[k] = ps
			s.noise[k] = p
		} else {
			s.smooth[k] = 0.7*s.smooth[k] + 0.3*ps
		}
		if s.smooth[k] < s.smin[k] {
			s.smin[k] = s.smooth[k]
		}
		if s.smooth[k] < s.stmp[k] {
			s.stmp[k] = s.smooth[k]
		}
		if restart {
			s.smin[k] = math.Min(s.stmp[k], s.smooth[k])
			s.stmp[k] = s.smooth[k]
		}
		ind := 0.0
		if s.smooth[k] > 5*s.smin[k] {
			ind = 1
		}
		s.spp[k] = 0.8*s.spp[k] + 0.2*ind
		ad := 0.95 + 0.05*s.spp[k]
		if s.hops < 40 { // converge quickly at start
			ad = 0.8 + 0.2*s.spp[k]
		}
		s.noise[k] = ad*s.noise[k] + (1-ad)*p
		// Cap at a multiple of the running minimum: an estimate inflated by
		// speech at start-up comes down within a window.
		if lim := 3 * s.smin[k]; s.hops > mcraWindow && s.noise[k] > lim {
			s.noise[k] = lim
		}
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

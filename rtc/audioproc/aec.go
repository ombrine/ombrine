package audioproc

import "math"

// Linear echo canceller: a partitioned-block frequency-domain adaptive filter
// (overlap-save, block = one 10 ms frame, FFT of two blocks) in a two-filter
// arrangement.
//
//   - The background filter adapts every frame with a normalized step size.
//     Until it has adapted, the step is fixed; afterwards it is the
//     estimated ratio of residual echo to error power per bin
//     (leak * |Y|^2 / |E|^2), which is the optimal NLMS step under
//     double talk: when the near end talks, |E|^2 grows, the ratio falls and
//     the filter stops learning from the near-end voice. The leakage factor
//     is the regression slope of error-power fluctuations on echo-estimate
//     fluctuations, which near-end speech (uncorrelated with the far end)
//     does not bias.
//   - The foreground filter produces the output and never adapts: it is
//     replaced by the background filter when that one has been clearly
//     better for a few frames, and the background filter is reset to the
//     foreground when it diverges. Switching cross-fades over one frame.
//
// Each frame, two partitions are re-constrained (the time-domain tail of
// the partition is zeroed) round-robin, which keeps the cost at a few FFTs
// per frame instead of two per partition.
type echoCanceller struct {
	n, p int
	fft  *rfft // size 2n

	xh   [][]complex128 // render spectra, xh[(head+i)%p] is i blocks old
	head int
	sx   []float64 // sum over partitions of |X_i|^2

	wf, wb [][]complex128

	tbuf    []float64
	yfs     []complex128 // foreground echo spectrum
	ybs     []complex128 // background echo spectrum
	es      []complex128 // background error spectrum
	yf, yb  []float64
	ef, eb  []float64
	avgE    []float64
	avgY    []float64
	mu      []float64
	oldPow  []float64 // power of the oldest render spectrum (replaced next frame)
	pey     float64
	pyy     float64
	leak    float64
	rr      int // round-robin constraint index
	frames  int
	active  int // frames with render activity since (re)start
	adapted bool

	sffS, seeS, sddS float64
	good, bad        int
	fgBad            int
	pathChanged      bool    // set when the foreground was found wrong; cleared by the owner
	fixedMu          float64 // > 0: always adapt with this step (delay estimator)
	switched         bool
	erleLin          float64 // smoothed foreground ERLE, linear power ratio
	bgErle           float64 // smoothed background ERLE during far-end activity
	erleHold         float64 // peak-held erleLin
	mdd, mff         float64 // capture and output power, ~100 ms, far-end active frames
	seeL, sffL, sddL float64 // ~100 ms powers for the foreground decision
	divergences      int
}

func newEchoCanceller(n, partitions int) *echoCanceller {
	a := &echoCanceller{n: n, p: partitions, fft: newRFFT(2 * n)}
	nb := n + 1
	mk := func() [][]complex128 {
		m := make([][]complex128, partitions)
		back := make([]complex128, partitions*nb)
		for i := range m {
			m[i] = back[i*nb : (i+1)*nb : (i+1)*nb]
		}
		return m
	}
	a.xh, a.wf, a.wb = mk(), mk(), mk()
	a.sx = make([]float64, nb)
	a.tbuf = make([]float64, 2*n)
	a.yfs = make([]complex128, nb)
	a.ybs = make([]complex128, nb)
	a.es = make([]complex128, nb)
	a.yf = make([]float64, n)
	a.yb = make([]float64, n)
	a.ef = make([]float64, n)
	a.eb = make([]float64, n)
	a.avgE = make([]float64, nb)
	a.avgY = make([]float64, nb)
	a.mu = make([]float64, nb)
	a.oldPow = make([]float64, nb)
	a.resetAdaptation()
	return a
}

func (a *echoCanceller) resetAdaptation() {
	a.pey, a.pyy, a.leak = 1, 1, 1
	a.active, a.adapted = 0, false
	a.good, a.bad, a.fgBad = 0, 0, 0
	a.sffS, a.seeS, a.sddS = 0, 0, 0
	a.erleLin, a.bgErle, a.erleHold = 1, 1, 1
	a.mdd, a.mff = 0, 0
	a.seeL, a.sffL, a.sddL = 0, 0, 0
	for i := range a.avgE {
		a.avgE[i], a.avgY[i] = 0, 0
	}
}

// reset zeroes both filters and the render history.
func (a *echoCanceller) reset() {
	for i := range a.wf {
		clear(a.wf[i])
		clear(a.wb[i])
		clear(a.xh[i])
	}
	clear(a.sx)
	clear(a.oldPow)
	a.resetAdaptation()
}

// pathGain writes, for every other bin (the suppressor's resolution), the
// foreground filter's echo path power gain sum_i |W_i(k)|^2.
func (a *echoCanceller) pathGain(dst []float64) {
	clear(dst)
	for _, w := range a.wf {
		for j := range dst {
			v := w[2*j]
			dst[j] += real(v)*real(v) + imag(v)*imag(v)
		}
	}
}

// erleMid is the foreground ERLE over about the last 100 ms of far-end
// activity (linear power ratio).
func (a *echoCanceller) erleMid() float64 {
	if a.mff <= 0 {
		return 1
	}
	return a.mdd / a.mff
}

// shift moves both filters by k partitions (k > 0: the echo moved k blocks
// later) after the render alignment changed by k*n samples. The render
// history must be rebuilt by the caller with setHistory.
func (a *echoCanceller) shift(k int) {
	if k == 0 {
		return
	}
	if k >= a.p || -k >= a.p {
		a.adapted, a.bgErle = false, 1
	}
	for _, w := range [][][]complex128{a.wf, a.wb} {
		if k >= a.p || -k >= a.p {
			for i := range w {
				clear(w[i])
			}
			continue
		}
		if k > 0 {
			for i := a.p - 1; i >= k; i-- {
				copy(w[i], w[i-k])
			}
			for i := 0; i < k; i++ {
				clear(w[i])
			}
		} else {
			m := -k
			for i := 0; i+m < a.p; i++ {
				copy(w[i], w[i+m])
			}
			for i := a.p - m; i < a.p; i++ {
				clear(w[i])
			}
		}
	}
}

// setHistory replaces the render spectrum of partition i (i blocks old) from
// a 2n-sample time block.
func (a *echoCanceller) setHistory(i int, block []float64) {
	a.fft.forward(block, a.xh[(a.head+i)%a.p])
}

func (a *echoCanceller) recomputeSx() {
	clear(a.sx)
	for _, x := range a.xh {
		for k, v := range x {
			a.sx[k] += real(v)*real(v) + imag(v)*imag(v)
		}
	}
	a.saveOldPow()
}

func (a *echoCanceller) saveOldPow() {
	last := a.xh[(a.head+a.p-1)%a.p]
	for k, v := range last {
		a.oldPow[k] = real(v)*real(v) + imag(v)*imag(v)
	}
}

// filter computes y = last n samples of IFFT(sum W_i X_i).
func (a *echoCanceller) filter(w [][]complex128, ys []complex128, y []float64) {
	clear(ys)
	for i := 0; i < a.p; i++ {
		x := a.xh[(a.head+i)%a.p]
		wi := w[i]
		_ = x[len(ys)-1]
		_ = wi[len(ys)-1]
		for k := range ys {
			ys[k] += wi[k] * x[k]
		}
	}
	a.fft.inverse(ys, a.tbuf)
	copy(y, a.tbuf[a.n:])
}

// process runs one block. d is the capture block (n samples), xblock the
// aligned render (2n samples: previous and current block). renderActive
// gates adaptation; freeze stops it (saturated capture). On return, a.ef is
// the echo-cancelled output and a.yf the echo estimate.
func (a *echoCanceller) process(d, xblock []float64, renderActive, freeze bool) {
	n, nb := a.n, a.n+1
	a.frames++
	// New render spectrum replaces the oldest.
	a.head = (a.head + a.p - 1) % a.p
	old := a.xh[a.head]
	a.fft.forward(xblock, old) // overwrite in place; sx corrected below
	if a.frames%64 == 0 {
		a.recomputeSx()
	} else {
		// sx is a running sum: subtract the overwritten spectrum's power
		// and add the new one's.
		for k := 0; k < nb; k++ {
			v := old[k]
			a.sx[k] += real(v)*real(v) + imag(v)*imag(v) - a.oldPow[k]
			if a.sx[k] < 0 {
				a.sx[k] = 0
			}
		}
	}
	a.filter(a.wf, a.yfs, a.yf)
	a.filter(a.wb, a.ybs, a.yb)
	var sff, see, sdd, sey, syy float64
	for i := 0; i < n; i++ {
		a.ef[i] = d[i] - a.yf[i]
		a.eb[i] = d[i] - a.yb[i]
		sff += a.ef[i] * a.ef[i]
		see += a.eb[i] * a.eb[i]
		sdd += d[i] * d[i]
		sey += a.eb[i] * a.yb[i]
		syy += a.yb[i] * a.yb[i]
	}
	// Error spectrum of the background filter.
	clear(a.tbuf[:n])
	copy(a.tbuf[n:], a.eb)
	a.fft.forward(a.tbuf, a.es)

	a.sffS = 0.7*a.sffS + 0.3*sff
	a.seeS = 0.7*a.seeS + 0.3*see
	a.sddS = 0.7*a.sddS + 0.3*sdd
	a.switched = false

	if renderActive && !freeze {
		a.active++
		a.bgErle = 0.97*a.bgErle + 0.03*sdd/(see+1e-12)
		a.adapt(see, sey, syy)
		a.control(sff, see, sdd)
	}
	if renderActive && a.sffS > 0 {
		r := a.sddS / (a.sffS + 1e-12)
		a.erleLin = 0.98*a.erleLin + 0.02*r
		// Best recent ERLE, released at 1.5 dB/s: what the filter has shown
		// it can do, which double talk (lowering the measured ERLE) does
		// not change.
		a.erleHold = math.Max(a.erleLin, a.erleHold*erleRelease)
		a.mdd = 0.9*a.mdd + 0.1*sdd
		a.mff = 0.9*a.mff + 0.1*sff
	}
	a.saveOldPow()
}

var aecMu0 = 0.8 // fixed step before the filter has adapted

var aecConstrainPerFrame = 2

var erleRelease = 0.99655 // per far-end-active frame: 1.5 dB/s

const (
	aecMuMax   = 0.7  // cap of the optimal step
	aecMuMin   = 0.03 // floor of the frame part of the optimal step
	aecMinLeak = 0.005
	aecSpecAvg = 0.02 // averaging of the power spectra the leakage regression works on (0.5 s)
)

func (a *echoCanceller) adapt(see, sey, syyT float64) {
	n, nb := a.n, a.n+1
	// Leakage estimate (power-fluctuation regression) on the background.
	var syy, sEh, sYh float64
	for k := 0; k < nb; k++ {
		e2 := real(a.es[k])*real(a.es[k]) + imag(a.es[k])*imag(a.es[k])
		y2 := real(a.ybs[k])*real(a.ybs[k]) + imag(a.ybs[k])*imag(a.ybs[k])
		syy += y2
		eh := e2 - a.avgE[k]
		yh := y2 - a.avgY[k]
		sEh += eh * yh
		sYh += yh * yh
		a.avgE[k] = (1-aecSpecAvg)*a.avgE[k] + aecSpecAvg*e2
		a.avgY[k] = (1-aecSpecAvg)*a.avgY[k] + aecSpecAvg*y2
	}
	seeF := see * float64(n) // time-domain energy to one-sided spectral scale (Parseval, unnormalized FFT of 2n)
	beta := 0.02
	if seeF > 0 {
		beta = math.Min(0.02, 0.02*syy/seeF)
	}
	if beta < 1e-4 {
		beta = 1e-4
	}
	a.pey = (1-beta)*a.pey + beta*sEh
	a.pyy = (1-beta)*a.pyy + beta*sYh
	if a.pyy < 1e-20 {
		a.pyy = 1e-20
	}
	if a.pey < aecMinLeak*a.pyy {
		a.pey = aecMinLeak * a.pyy
	}
	if a.pey > a.pyy {
		a.pey = a.pyy
	}
	a.leak = a.pey / a.pyy
	// The filter counts as adapted once the background removes 10 dB.
	if !a.adapted && a.active > 50 && a.bgErle > 10 {
		a.adapted = true
	}

	// Per-bin step.
	reg := float64(a.p) * float64(2*n) * 1e-7
	if a.adapted && a.fixedMu == 0 {
		// Frame residual-to-error ratio, bounded below by the squared
		// correlation of the error with the echo estimate (what is left of
		// the echo still looks like the estimate while the filter is short of
		// convergence or after the path changed).
		rer := 0.0
		if seeF > 0 {
			rer = a.leak * syy / seeF
		}
		if see > 0 && syyT > 0 {
			if rho := sey * sey / (see * syyT); rho > rer {
				rer = rho
			}
		}
		// A small floor keeps a filter that lost the echo (and so predicts
		// no residual) from never learning again.
		rer = clamp(rer, aecMuMin, aecMuMax)
		for k := 0; k < nb; k++ {
			e2 := real(a.es[k])*real(a.es[k]) + imag(a.es[k])*imag(a.es[k])
			y2 := real(a.ybs[k])*real(a.ybs[k]) + imag(a.ybs[k])*imag(a.ybs[k])
			r := a.leak * y2 / (e2 + 1e-12)
			if r > aecMuMax {
				r = aecMuMax
			}
			r = 0.5*r + 0.5*rer
			a.mu[k] = r / (a.sx[k] + reg)
		}
	} else {
		m := aecMu0
		if a.fixedMu > 0 {
			m = a.fixedMu
		}
		for k := 0; k < nb; k++ {
			a.mu[k] = m / (a.sx[k] + reg)
		}
	}
	// Gradient step on every partition.
	for i := 0; i < a.p; i++ {
		x := a.xh[(a.head+i)%a.p]
		w := a.wb[i]
		_ = x[nb-1]
		_ = w[nb-1]
		for k := 0; k < nb; k++ {
			g := complex(a.mu[k], 0) * a.es[k]
			xv := x[k]
			w[k] += complex(real(xv)*real(g)+imag(xv)*imag(g), real(xv)*imag(g)-imag(xv)*real(g))
		}
	}
	// Constrain two partitions.
	for j := 0; j < aecConstrainPerFrame && j < a.p; j++ {
		i := a.rr % a.p
		a.rr++
		a.constrain(a.wb[i])
	}
}

func (a *echoCanceller) constrain(w []complex128) {
	a.fft.inverse(w, a.tbuf)
	clear(a.tbuf[a.n:])
	a.fft.forward(a.tbuf, w)
}

func (a *echoCanceller) copyFilter(dst, src [][]complex128) {
	for i := range dst {
		copy(dst[i], src[i])
	}
}

// control is the foreground/background logic.
func (a *echoCanceller) control(sff, see, sdd float64) {
	const tiny = 1e-9
	// Background clearly better: promote it.
	// The test runs on two time scales (30 ms and 100 ms) and must hold
	// for several frames: a filter adapting on near-end speech can briefly
	// "cancel" some of it by chance, which must not reach the output.
	a.seeL = 0.9*a.seeL + 0.1*see
	a.sffL = 0.9*a.sffL + 0.1*sff
	a.sddL = 0.9*a.sddL + 0.1*sdd
	if a.seeS < 0.7*a.sffS && see < sff && a.seeL < 0.8*a.sffL && a.seeL < 0.8*a.sddL {
		a.good++
	} else {
		a.good = 0
	}
	if a.good >= 4 {
		// Cross-fade from the old foreground output to the background's.
		n := a.n
		for i := 0; i < n; i++ {
			w := 0.5 - 0.5*math.Cos(math.Pi*float64(i)/float64(n))
			a.ef[i] = (1-w)*a.ef[i] + w*a.eb[i]
			a.yf[i] = (1-w)*a.yf[i] + w*a.yb[i]
		}
		copy(a.yfs, a.ybs)
		a.copyFilter(a.wf, a.wb)
		a.sffS, a.sffL = a.seeS, a.seeL
		a.good = 0
		a.switched = true
	}
	// Background diverged (far worse than foreground, or adding energy):
	// restart it from the foreground.
	if a.seeS > 4*a.sffS+tiny || a.seeS > 4*a.sddS+tiny {
		a.bad++
	} else {
		a.bad = 0
	}
	if a.bad >= 15 {
		a.copyFilter(a.wb, a.wf)
		a.bgErle = a.erleLin
		a.seeS = a.sffS
		a.bad = 0
		a.pey, a.pyy, a.leak = 1, 1, 1
		a.divergences++
	}
	// Foreground adds energy for a while: the echo path changed under it
	// (a right filter can only remove energy, double talk or not). Take the
	// background if it is any better, else start from zero.
	if a.sffS > 1.25*a.sddS+tiny {
		a.fgBad++
	} else {
		a.fgBad = 0
	}
	if a.fgBad >= 15 {
		// The background must re-learn: back to the fixed step (the
		// optimal step of a filter that knows nothing is zero).
		a.adapted, a.bgErle, a.erleHold = false, 1, 1
		if a.seeS < a.sffS {
			a.copyFilter(a.wf, a.wb)
			a.sffS = a.seeS
		} else {
			for i := range a.wf {
				clear(a.wf[i])
			}
			a.sffS = a.sddS
		}
		a.fgBad = 0
		a.divergences++
		// Only a filter that was removing echo can have lost it; without
		// echo (a headset) the filter just wandered on the noise.
		a.pathChanged = a.erleLin > 2
	}
}

// sanitize zeroes non-finite filter state (defence in depth: inputs are
// sanitized before they get here, so this should never trigger).
func (a *echoCanceller) sanitize() bool {
	bad := !finite(a.pey) || !finite(a.pyy)
	for _, w := range [][][]complex128{a.wf, a.wb} {
		for i := range w {
			for _, v := range w[i] {
				if !finite(real(v)) || !finite(imag(v)) {
					bad = true
					break
				}
			}
		}
	}
	if bad {
		a.reset()
	}
	return bad
}

package audioproc

import "math"

// Delay estimation between the render reference and the capture signal.
//
// Both signals are band-limited (150 Hz - 1.5 kHz) and decimated to 4 kHz,
// where a long, cheap adaptive filter (the same partitioned-block
// frequency-domain canceller as the main one: 10 ms blocks of 40 samples,
// 64 partitions = 640 ms) models the whole echo path. The delay is the
// position of the largest tap of its foreground filter. An adaptive filter
// deconvolves the render signal, so unlike a cross-correlation its peak does
// not land on a pitch period of voiced speech or on a strong reflection; and
// the foreground filter only changes when a better one has been found, so
// double talk does not move the estimate.

const (
	decRate     = 4000
	dlyBlock    = decRate / 100 // 40 samples per 10 ms frame
	dlyParts    = 64            // 640 ms
	dlyMaxLag   = dlyBlock * dlyParts
	dlyEvery    = 4  // frames between peak searches
	dlyPeakConf = 30 // peak tap energy over mean tap energy
)

type delayEstimator struct {
	q        int // decimation factor
	phase    int
	rf, cf   [3]biquad // render / capture band-pass (HP + 2x LP)
	rdec     []float64 // 2*dlyBlock: previous and current decimated render block
	cdec     []float64 // current decimated capture block
	fill     int
	frames   int
	f        *echoCanceller
	ir       []float64 // impulse response scratch (2*dlyBlock)
	taps     []float64 // tap energies (dlyMaxLag)
	cand     int
	candN    int
	est      int // accepted lag in decimated samples, -1 none
	conf     float64
	lastPeak int
}

func newDelayEstimator(rate int) *delayEstimator {
	d := &delayEstimator{q: rate / decRate, cand: -1, est: -1}
	fr := float64(rate)
	for _, f := range []*[3]biquad{&d.rf, &d.cf} {
		f[0] = highPassBiquad(150, fr, math.Sqrt2/2)
		f[1] = lowPassBiquad(1500, fr, bwQ1)
		f[2] = lowPassBiquad(1500, fr, bwQ2)
	}
	d.rdec = make([]float64, 2*dlyBlock)
	d.cdec = make([]float64, dlyBlock)
	d.f = newEchoCanceller(dlyBlock, dlyParts)
	d.f.fixedMu = 0.5 // speed over misadjustment: only the peak matters
	d.ir = make([]float64, 2*dlyBlock)
	d.taps = make([]float64, dlyMaxLag)
	return d
}

func (d *delayEstimator) reset() {
	for i := range d.rf {
		d.rf[i].reset()
		d.cf[i].reset()
	}
	clear(d.rdec)
	d.f.reset()
	d.fill, d.phase, d.cand, d.candN, d.est, d.conf = 0, 0, -1, 0, -1, 0
}

// soften forgets the current candidate (the canceller saw the echo path
// change); the consistency check still applies to the next one.
func (d *delayEstimator) soften() { d.candN = 0; d.cand = -1 }

// push adds one frame of render (already aligned to the estimator's stream)
// and capture samples. It returns true when the estimate changed.
func (d *delayEstimator) push(render, capture []float64) bool {
	for i := range render {
		r := render[i]
		c := capture[i]
		for k := range d.rf {
			r = d.rf[k].step(r)
			c = d.cf[k].step(c)
		}
		d.phase++
		if d.phase >= d.q {
			d.phase = 0
			if d.fill < dlyBlock {
				d.rdec[dlyBlock+d.fill] = r
				d.cdec[d.fill] = c
				d.fill++
			}
		}
	}
	for k := range d.rf {
		d.rf[k].flush()
		d.cf[k].flush()
	}
	if d.fill < dlyBlock { // only on odd frame sizes; never with the supported rates
		return false
	}
	d.fill = 0
	var xe float64
	for _, v := range d.rdec[dlyBlock:] {
		xe += v * v
	}
	d.f.process(d.cdec, d.rdec, xe > float64(dlyBlock)*1e-8, false)
	copy(d.rdec, d.rdec[dlyBlock:])
	d.frames++
	if d.frames%dlyEvery != 0 {
		return false
	}
	return d.search()
}

// search finds the direct path in the foreground filter: the earliest tap
// with at least 40% of the largest tap's energy (a reflection can be
// stronger than the direct sound in the band the estimator sees, and the
// canceller must start before the direct sound).
func (d *delayEstimator) search() bool {
	f := d.f
	if f.erleLin < 2 || f.erleMid() < 2 { // the filter does not explain the echo (now)
		return false
	}
	best, bi := 0.0, -1
	var sum float64
	for p := 0; p < f.p; p++ {
		f.fft.inverse(f.wf[p], d.ir)
		for i := 0; i < dlyBlock; i++ {
			e := d.ir[i] * d.ir[i]
			d.taps[p*dlyBlock+i] = e
			sum += e
			if e > best {
				best, bi = e, p*dlyBlock+i
			}
		}
	}
	if bi < 0 || sum <= 0 || !finite(sum) {
		return false
	}
	d.conf = best / (sum / float64(f.p*dlyBlock))
	if d.conf < dlyPeakConf {
		return false
	}
	for i := 0; i < bi; i++ {
		if d.taps[i] >= 0.4*best {
			bi = i
			break
		}
	}
	if d.cand >= 0 && absInt(bi-d.cand) <= 2 {
		d.candN++
	} else {
		d.cand, d.candN = bi, 1
	}
	if d.candN >= 3 && (d.est < 0 || absInt(bi-d.est) > 2) {
		d.est = bi
		return true
	}
	return false
}

// pathChanged restarts the estimator's background filter so the new path
// shows up without first unlearning the old one.
func (d *delayEstimator) pathChanged() {
	for i := range d.f.wb {
		clear(d.f.wb[i])
	}
	d.f.pey, d.f.pyy, d.f.leak = 1, 1, 1
	d.soften()
}

// estimate returns the accepted delay in input-rate samples, or -1.
func (d *delayEstimator) estimate() int {
	if d.est < 0 {
		return -1
	}
	return d.est * d.q
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

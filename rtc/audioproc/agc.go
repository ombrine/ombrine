package audioproc

import "math"

// Automatic gain control: an adaptive digital gain that brings the speech
// level (measured on frames the voice detector marks as speech) to a target,
// changing at a bounded rate and never lifting the noise floor above a
// ceiling, followed by a limiter that keeps peaks under -1 dBFS without
// look-ahead beyond the current frame.

const (
	agcTargetDBFS    = -20.0 // speech RMS target
	agcMaxGainDB     = 30.0
	agcMinGainDB     = -10.0
	agcRateDBps      = 6.0 // maximum gain change, dB per second (upwards)
	agcDownDBps      = 12.0
	agcMaxNoiseDBF   = -50.0       // the gain never lifts the noise above this
	agcMinSpeechDBFS = -60.0       // quieter frames never count as speech
	limCeiling       = 0.891250938 // -1 dBFS
	limSubblocks     = 10
	limReleaseDBps   = 60.0 // limiter gain recovery
)

type agc struct {
	n        int
	gainDB   float64 // applied gain at the end of the last frame
	levelDB  float64 // speech level estimate
	haveLvl  bool
	speechN  int
	limGain  float64 // limiter gain at the end of the last frame
	relStep  float64 // limiter release factor per sub-block
	frameSec float64
}

func newAGC(n, rate int) *agc {
	g := &agc{n: n, limGain: 1, levelDB: -40}
	g.frameSec = float64(n) / float64(rate)
	sub := g.frameSec / limSubblocks
	g.relStep = math.Pow(10, limReleaseDBps*sub/20)
	return g
}

func (g *agc) reset() {
	g.gainDB, g.levelDB, g.haveLvl, g.speechN, g.limGain = 0, -40, false, 0, 1
}

func dbToLin(db float64) float64 { return math.Pow(10, db/20) }

// process applies gain control in place. voice is the detector's
// probability for this frame and noiseVar the output noise variance. When
// echo is true (the far end is talking and some of it may be left in the
// signal) the level estimate is not updated and the gain may only fall:
// residual echo taken for near-end speech would otherwise be amplified,
// and in a call between two rooms that closes a loop that howls.
func (g *agc) process(y []float64, voice, noiseVar float64, adaptive, echo bool) {
	if adaptive {
		var e float64
		for _, v := range y {
			e += v * v
		}
		lvl := 10 * math.Log10(e/float64(len(y))+1e-12)
		// Speech frames must also stand well above the noise floor and an
		// absolute floor, so a detector fooled by noise cannot run the gain
		// up to its maximum.
		ndb := -150.0
		if noiseVar > 0 {
			ndb = 10 * math.Log10(noiseVar)
		}
		if voice > 0.6 && lvl > agcMinSpeechDBFS && lvl > ndb+10 && !echo {
			g.speechN++
			a := 0.05 // ~0.2 s of speech
			if g.speechN > 100 {
				a = 0.02 // ~0.5 s once settled
			}
			if !g.haveLvl {
				g.levelDB, g.haveLvl = lvl, true
			} else {
				// Level relative to the pre-gain signal: y has not been gained yet.
				g.levelDB += a * (lvl - g.levelDB)
			}
		}
		want := g.gainDB
		if g.haveLvl {
			want = clamp(agcTargetDBFS-g.levelDB, agcMinGainDB, agcMaxGainDB)
		}
		if noiseVar > 0 {
			ndb := 10 * math.Log10(noiseVar+1e-15)
			if lim := agcMaxNoiseDBF - ndb; want > lim {
				want = math.Max(lim, math.Min(0, want))
			}
		}
		up, down := agcRateDBps*g.frameSec, agcDownDBps*g.frameSec
		next := g.gainDB
		if want > next {
			if echo {
				up = 0
			}
			next = math.Min(want, next+up)
		} else {
			next = math.Max(want, next-down)
		}
		g0, g1 := dbToLin(g.gainDB), dbToLin(next)
		inv := 1 / float64(len(y))
		for i := range y {
			t := float64(i+1) * inv
			y[i] *= g0 + (g1-g0)*t
		}
		g.gainDB = next
	}
	g.limit(y)
}

// limit keeps |y| <= limCeiling. Each sub-block's gain is at most what its
// peak allows; gains between sub-block boundaries are interpolated
// linearly, and a boundary takes the smaller of its two neighbours' gains,
// so every sample is scaled by at most its own sub-block's allowed gain.
func (g *agc) limit(y []float64) {
	n := len(y)
	sb := n / limSubblocks
	if sb == 0 {
		sb = n
	}
	nsb := (n + sb - 1) / sb
	var want [limSubblocks + 1]float64
	if nsb > limSubblocks {
		nsb = limSubblocks
		sb = (n + nsb - 1) / nsb
	}
	for i := 0; i < nsb; i++ {
		peak := 0.0
		end := min((i+1)*sb, n)
		for _, v := range y[i*sb : end] {
			if a := math.Abs(v); a > peak {
				peak = a
			}
		}
		want[i] = 1
		if peak > limCeiling {
			want[i] = limCeiling / peak
		}
	}
	// Boundary gains.
	var bnd [limSubblocks + 1]float64
	bnd[0] = math.Min(g.limGain, want[0])
	for i := 1; i <= nsb; i++ {
		b := bnd[i-1] * g.relStep
		if b > 1 {
			b = 1
		}
		b = math.Min(b, want[i-1])
		if i < nsb {
			b = math.Min(b, want[i])
		}
		bnd[i] = b
	}
	for i := 0; i < nsb; i++ {
		start := i * sb
		end := min(start+sb, n)
		g0, g1 := bnd[i], bnd[i+1]
		l := float64(end - start)
		for j := start; j < end; j++ {
			t := float64(j-start+1) / l
			y[j] *= g0 + (g1-g0)*t
		}
	}
	g.limGain = bnd[nsb]
	for i, v := range y { // exact safety net
		if v > limCeiling {
			y[i] = limCeiling
		} else if v < -limCeiling {
			y[i] = -limCeiling
		}
	}
}

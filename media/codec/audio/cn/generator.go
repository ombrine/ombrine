package cn

import (
	"math"
	"math/rand/v2"
)

// smoothTau is the time constant with which the Generator glides from
// the current noise parameters to the latest update.
const smoothTau = 0.02 // seconds

// Generator synthesizes comfort noise: Gaussian white excitation through
// an all-pole lattice filter built directly on the reflection
// coefficients (stable for any |k| < 1, also while they glide). The
// excitation is scaled so the output RMS equals the CN level:
// sigma_e = rms * sqrt(prod(1 - k_i^2)).
type Generator struct {
	rate  int
	block int     // samples between parameter steps (1 ms)
	alpha float64 // per-block smoothing factor
	rng   *rand.Rand

	init         bool
	curK, tgtK   [MaxOrder]float64
	curG, tgtG   float64 // target output RMS
	order        int     // highest stage in use (max of current/target)
	b            [MaxOrder + 1]float64
	pos          int // samples into the current block
	excitationSd float64
}

// NewGenerator returns a silent generator for sampleRate (clamped to
// 8000..96000; 8000, 16000 and 48000 are the usual rates). seed fixes the
// noise sequence.
func NewGenerator(sampleRate int, seed uint64) *Generator {
	sampleRate = max(8000, min(96000, sampleRate))
	blk := sampleRate / 1000
	return &Generator{
		rate:  sampleRate,
		block: blk,
		alpha: 1 - math.Exp(-0.001/smoothTau),
		rng:   rand.New(rand.NewPCG(seed, 0x636e)), // "cn"
	}
}

// SampleRate reports the output rate.
func (g *Generator) SampleRate() int { return g.rate }

// Update sets new target parameters. The first update applies at once;
// later ones are reached smoothly (time constant 20 ms).
func (g *Generator) Update(p Params) {
	g.tgtK = [MaxOrder]float64{}
	n := min(len(p.K), MaxOrder)
	for i := 0; i < n; i++ {
		k := p.K[i]
		if !(k > -0.9999) || !(k < 0.9999) {
			k = max(-0.9999, min(0.9999, k))
			if k != k {
				k = 0
			}
		}
		g.tgtK[i] = k
	}
	g.tgtG = RMSFromLevel(p.Level)
	g.order = max(g.order, n)
	if !g.init {
		g.init = true
		g.curK, g.curG = g.tgtK, g.tgtG
		g.order = n
	}
	g.step(false)
}

// Reset silences the generator and forgets its parameters and state.
func (g *Generator) Reset() {
	*g = Generator{rate: g.rate, block: g.block, alpha: g.alpha, rng: g.rng}
}

// step advances the smoothed parameters by one block (when glide) and
// recomputes the excitation level.
func (g *Generator) step(glide bool) {
	if glide {
		for i := 0; i < g.order; i++ {
			g.curK[i] += g.alpha * (g.tgtK[i] - g.curK[i])
		}
		g.curG += g.alpha * (g.tgtG - g.curG)
	}
	prod := 1.0
	for i := 0; i < g.order; i++ {
		prod *= 1 - g.curK[i]*g.curK[i]
	}
	g.excitationSd = g.curG * math.Sqrt(prod)
}

// Generate fills dst with noise (silence before the first Update).
func (g *Generator) Generate(dst []float32) {
	if !g.init {
		clear(dst)
		return
	}
	m := g.order
	for i := range dst {
		if g.pos == g.block {
			g.pos = 0
			g.step(true)
		}
		g.pos++
		f := g.excitationSd * g.rng.NormFloat64()
		// All-pole lattice: f_{m-1} = f_m - k_m b_{m-1}[n-1];
		// b_m[n] = b_{m-1}[n-1] + k_m f_{m-1}; output y = f_0 = b_0[n].
		for s := m; s >= 1; s-- {
			f -= g.curK[s-1] * g.b[s-1]
			g.b[s] = g.b[s-1] + g.curK[s-1]*f
		}
		g.b[0] = f
		if !(f > -1e6 && f < 1e6) { // never reached for |k| < 1; guard state
			g.b = [MaxOrder + 1]float64{}
			f = 0
		}
		dst[i] = float32(max(-1, min(1, f)))
	}
}

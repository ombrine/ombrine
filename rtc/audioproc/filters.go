package audioproc

import "math"

// biquad is a direct form II transposed second-order section.
type biquad struct {
	b0, b1, b2, a1, a2 float64
	z1, z2             float64
}

// highPassBiquad designs a Butterworth-style high-pass (RBJ cookbook) with
// quality factor q.
func highPassBiquad(fc, rate, q float64) biquad {
	w := 2 * math.Pi * fc / rate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / (2 * q)
	a0 := 1 + alpha
	return biquad{
		b0: (1 + cw) / 2 / a0, b1: -(1 + cw) / a0, b2: (1 + cw) / 2 / a0,
		a1: -2 * cw / a0, a2: (1 - alpha) / a0,
	}
}

// lowPassBiquad designs an RBJ low-pass with quality factor q.
func lowPassBiquad(fc, rate, q float64) biquad {
	w := 2 * math.Pi * fc / rate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / (2 * q)
	a0 := 1 + alpha
	return biquad{
		b0: (1 - cw) / 2 / a0, b1: (1 - cw) / a0, b2: (1 - cw) / 2 / a0,
		a1: -2 * cw / a0, a2: (1 - alpha) / a0,
	}
}

func (f *biquad) step(x float64) float64 {
	y := f.b0*x + f.z1
	f.z1 = f.b1*x - f.a1*y + f.z2
	f.z2 = f.b2*x - f.a2*y
	return y
}

// flush clears the state if it went non-finite or denormal-small, so a
// burst of hostile input cannot poison the filter forever.
func (f *biquad) flush() {
	if !finite(f.z1) || !finite(f.z2) || math.Abs(f.z1) < 1e-30 && math.Abs(f.z2) < 1e-30 {
		f.z1, f.z2 = 0, 0
	}
}

func (f *biquad) reset() { f.z1, f.z2 = 0, 0 }

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Butterworth Q values for a 4th-order filter made of two sections.
const (
	bwQ1 = 0.54119610014619698
	bwQ2 = 1.3065629648763766
)

// rng is a small xorshift generator for comfort-noise phases (deterministic,
// allocation-free; not for anything security-relevant).
type rng struct{ s uint64 }

func (r *rng) next() uint64 {
	r.s ^= r.s << 13
	r.s ^= r.s >> 7
	r.s ^= r.s << 17
	return r.s
}

// unit returns a uniform value in [0, 1).
func (r *rng) unit() float64 { return float64(r.next()>>11) / (1 << 53) }

// Package cn implements RFC 3389 comfort noise: the CN payload (a noise
// level in -dBov plus quantized reflection coefficients of an all-pole
// spectral model), its analysis from a PCM frame, and a Generator that
// synthesizes matching noise with smooth transitions between updates.
//
// Conventions:
//   - PCM is float32 in [-1, 1]; 0 dBov is a full-scale square wave, i.e.
//     an RMS of 1.0 (RFC 3389 section 3.1).
//   - Reflection coefficients k_m are those of the prediction-error filter
//     A(z) = 1 + a_1 z^-1 + ... + a_M z^-M, k_m = a_m of the order-m
//     solution of the Levinson-Durbin recursion: lowpass (positively
//     correlated) noise has k_1 < 0. This is the sign the WebRTC CNG
//     codec uses (Schur recursion of its signal processing library).
//   - Coefficients describe the spectrum at the sender's sample rate;
//     generating at another rate scales the spectrum with the rate.
package cn

import (
	"errors"
	"math"
)

// MaxOrder bounds the model order accepted by Parse and produced by
// Analyze. RFC 3389 leaves the order open; WebRTC sends at most 12.
// Payload bytes past MaxOrder coefficients are ignored.
const MaxOrder = 32

// MinLevel is the quietest level (-127 dBov); silence maps here.
const MinLevel = 127

// ErrPayload is returned for an empty CN payload.
var ErrPayload = errors.New("cn: empty payload")

// Params is a decoded or analysed CN frame.
type Params struct {
	Level int       // noise level in -dBov, 0..127
	K     []float64 // reflection coefficients k_1..k_M, |k| < 1
}

// LevelFromRMS converts an RMS amplitude (1.0 = 0 dBov) to the level
// byte value, rounding to the nearest dB and clamping to 0..127.
func LevelFromRMS(rms float64) int {
	if !(rms > 0) {
		return MinLevel
	}
	l := math.Round(-20 * math.Log10(rms))
	if !(l < MinLevel) { // also catches NaN
		return MinLevel
	}
	if l < 0 {
		return 0
	}
	return int(l)
}

// RMSFromLevel is the inverse of LevelFromRMS (level is clamped).
func RMSFromLevel(level int) float64 {
	level = max(0, min(MinLevel, level))
	return math.Pow(10, -float64(level)/20)
}

// QuantizeK maps a reflection coefficient to its RFC 3389 index:
// k = 258 (N - 127) / 32768, N in 0..254 (255 is reserved).
func QuantizeK(k float64) byte {
	if k != k {
		return 127
	}
	n := math.Round(k*32768/258) + 127
	return byte(max(0, min(254, n)))
}

// DequantizeK maps an index to its reflection coefficient. The reserved
// index 255 yields 0 (no spectral shaping at that stage).
func DequantizeK(n byte) float64 {
	if n == 255 {
		return 0
	}
	return 258 * (float64(n) - 127) / 32768
}

// AppendPayload appends the RFC 3389 payload for p to dst: the level
// byte then one index byte per coefficient (at most MaxOrder).
func (p Params) AppendPayload(dst []byte) []byte {
	dst = append(dst, byte(max(0, min(MinLevel, p.Level))))
	for i, k := range p.K {
		if i == MaxOrder {
			break
		}
		dst = append(dst, QuantizeK(k))
	}
	return dst
}

// Parse decodes a CN payload. The unused level MSB is ignored, as are
// coefficient bytes past MaxOrder; only an empty payload is an error.
func Parse(payload []byte) (Params, error) {
	if len(payload) == 0 {
		return Params{}, ErrPayload
	}
	n := min(len(payload)-1, MaxOrder)
	p := Params{Level: int(payload[0] & 0x7f)}
	if n > 0 {
		p.K = make([]float64, n)
		for i := range p.K {
			p.K[i] = DequantizeK(payload[1+i])
		}
	}
	return p, nil
}

// sanitize maps a sample to [-1, 1] with NaN as 0.
func sanitize(x float32) float64 {
	if !(x >= -1) {
		if x != x {
			return 0
		}
		return -1
	}
	if x > 1 {
		return 1
	}
	return float64(x)
}

// Analyze computes CN parameters of order (clamped to 0..MaxOrder) from
// one frame of mono PCM at sampleRate: the level from the frame's RMS,
// the reflection coefficients by Levinson-Durbin on the Hann-windowed,
// lag-windowed (60 Hz Gaussian) and white-noise-corrected (-40 dB)
// autocorrelation. Orders that the frame cannot support (silence, too
// few samples, ill-conditioned) get trailing zero coefficients.
func Analyze(pcm []float32, sampleRate, order int) Params {
	order = max(0, min(MaxOrder, order))
	var energy float64
	for _, v := range pcm {
		x := sanitize(v)
		energy += x * x
	}
	p := Params{Level: MinLevel}
	if len(pcm) > 0 {
		p.Level = LevelFromRMS(math.Sqrt(energy / float64(len(pcm))))
	}
	if order == 0 {
		return p
	}
	p.K = make([]float64, order)
	n := len(pcm)
	if n <= order || energy == 0 {
		return p
	}
	w := make([]float64, n)
	for i, v := range pcm {
		w[i] = sanitize(v) * (0.5 - 0.5*math.Cos(2*math.Pi*(float64(i)+0.5)/float64(n)))
	}
	var r [MaxOrder + 1]float64
	for lag := 0; lag <= order; lag++ {
		var s float64
		for i := lag; i < n; i++ {
			s += w[i] * w[i-lag]
		}
		r[lag] = s
	}
	if r[0] <= 0 {
		return p
	}
	r[0] *= 1.0001
	if sampleRate <= 0 {
		sampleRate = 8000
	}
	f0 := 2 * math.Pi * 60 / float64(sampleRate)
	for lag := 1; lag <= order; lag++ {
		r[lag] *= math.Exp(-0.5 * (f0 * float64(lag)) * (f0 * float64(lag)))
	}
	levinson(r[:order+1], p.K)
	return p
}

// levinson solves for the reflection coefficients of autocorrelation r
// into k (len(k) == len(r)-1); it stops (leaving zeros) when the
// prediction error vanishes or a coefficient reaches |k| >= 1.
func levinson(r []float64, k []float64) {
	var a, prev [MaxOrder + 1]float64
	e := r[0]
	for m := 1; m < len(r); m++ {
		acc := r[m]
		for i := 1; i < m; i++ {
			acc += a[i] * r[m-i]
		}
		km := -acc / e
		if !(math.Abs(km) < 0.9999) {
			return
		}
		prev = a
		for i := 1; i < m; i++ {
			a[i] = prev[i] + km*prev[m-i]
		}
		a[m] = km
		k[m-1] = km
		e *= 1 - km*km
		if !(e > 1e-12*r[0]) {
			return
		}
	}
}

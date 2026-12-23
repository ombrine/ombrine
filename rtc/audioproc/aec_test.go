package audioproc

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"
)

// TestEchoCancellerConverges checks the linear filter alone on white noise
// through a short synthetic echo path.
func TestEchoCancellerConverges(t *testing.T) {
	const n = 160
	a := newEchoCanceller(n, 8)
	rnd := rand.New(rand.NewSource(3))
	h := make([]float64, 600)
	h[50] = 0.5
	for i := 51; i < len(h); i++ {
		h[i] = 0.1 * rnd.NormFloat64() * math.Exp(-float64(i-50)/100)
	}
	total := 300 * n
	x := make([]float64, total+n)
	for i := range x {
		x[i] = 0.1 * rnd.NormFloat64()
	}
	d := make([]float64, total)
	for i := range d {
		for j, hv := range h {
			if i-j >= 0 {
				d[i] += hv * x[i-j+n]
			}
		}
	}
	var sd, se float64
	for f := 0; f < total/n; f++ {
		// xblock: previous and current block, aligned with d.
		xb := x[f*n : f*n+2*n]
		a.process(d[f*n:(f+1)*n], xb, true, false)
		if f >= 200 {
			for i := 0; i < n; i++ {
				sd += d[f*n+i] * d[f*n+i]
				se += a.ef[i] * a.ef[i]
			}
		}
	}
	erle := 10 * math.Log10(sd/se)
	t.Logf("ERLE %.1f dB, leak %.4f adapted %v", erle, a.leak, a.adapted)
	if erle < 30 {
		t.Errorf("ERLE %.1f dB < 30", erle)
	}
}

func TestEchoCancellerSpeech(t *testing.T) {
	const n = 160
	a := newEchoCanceller(n, 22)
	sp := speech(16000, 14, talker{f0: 120, seed: 12, levelDB: -20}, 0.8)
	h := rir(16000, 0.3, 0.01, -6, 24)
	x := make([]float32, len(sp)+n)
	copy(x[n:], sp)
	echo := convolve(x, h)
	total := len(sp) / n * n
	xf := make([]float64, len(x))
	for i, v := range x {
		xf[i] = float64(v)
	}
	var sd, se float64
	for f := 0; f < total/n-1; f++ {
		d := echo[f*n+n : f*n+2*n]
		a.process(d, xf[f*n:f*n+2*n], true, false)
		for i := 0; i < n; i++ {
			sd += d[i] * d[i]
			se += a.ef[i] * a.ef[i]
		}
		if f%100 == 99 {
			t.Logf("t=%2ds ERLE %5.1f leak %.4f adapted %v", (f+1)/100, 10*math.Log10(sd/se), a.leak, a.adapted)
			sd, se = 0, 0
		}
	}
}

func TestEchoCancellerSpeechMu(t *testing.T) {
	if os.Getenv("AUDIOPROC_DIAG") == "" {
		t.Skip()
	}
	for _, cfg := range [][2]float64{{0.3, 2}, {0.5, 2}, {0.8, 2}, {1, 2}} {
		mu := cfg[0]
		aecMu0 = mu
		aecConstrainPerFrame = int(cfg[1])
		const n = 160
		a := newEchoCanceller(n, 22)
		sp := speech(16000, 6, talker{f0: 120, seed: 12, levelDB: -20}, 0.8)
		h := rir(16000, 0.3, 0.01, -6, 24)
		x := make([]float32, len(sp)+n)
		copy(x[n:], sp)
		echo := convolve(x, h)
		xf := make([]float64, len(x))
		for i, v := range x {
			xf[i] = float64(v)
		}
		var sd, se float64
		line := ""
		for f := 0; f < len(sp)/n-1; f++ {
			d := echo[f*n+n : f*n+2*n]
			a.process(d, xf[f*n:f*n+2*n], true, false)
			for i := 0; i < n; i++ {
				sd += d[i] * d[i]
				se += a.ef[i] * a.ef[i]
			}
			if f%50 == 49 {
				line += fmt.Sprintf(" %5.1f", 10*math.Log10(sd/se))
				sd, se = 0, 0
			}
		}
		t.Logf("mu %.1f constr %d:%s", mu, aecConstrainPerFrame, line)
	}
	aecMu0 = 0.8
	aecConstrainPerFrame = 2
}

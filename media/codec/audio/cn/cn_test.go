package cn

import (
	"math"
	"math/rand/v2"
	"testing"
)

func rms(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(len(x)))
}

// rho1 is the normalized lag-1 autocorrelation (spectral tilt).
func rho1(x []float32) float64 {
	var r0, r1 float64
	for i := range x {
		r0 += float64(x[i]) * float64(x[i])
		if i > 0 {
			r1 += float64(x[i]) * float64(x[i-1])
		}
	}
	return r1 / r0
}

// arNoise is Gaussian noise through y = e + c1 y[-1] + c2 y[-2].
func arNoise(n int, c1, c2, amp float64, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 1))
	x := make([]float32, n)
	var y1, y2 float64
	for i := range x {
		y := r.NormFloat64() + c1*y1 + c2*y2
		y2, y1 = y1, y
		x[i] = float32(y)
	}
	g := amp / rms(x)
	for i := range x {
		x[i] *= float32(g)
	}
	return x
}

func TestLevel(t *testing.T) {
	for db := 0.0; db <= 127; db += 0.25 {
		r := math.Pow(10, -db/20)
		l := LevelFromRMS(r)
		if math.Abs(float64(l)-db) > 0.5+1e-9 {
			t.Fatalf("%.2f dB -> level %d", db, l)
		}
		if got := -20 * math.Log10(RMSFromLevel(l)); math.Abs(got-db) > 0.5+1e-9 {
			t.Fatalf("level %d -> %.2f dB (from %.2f)", l, got, db)
		}
	}
	if LevelFromRMS(0) != 127 || LevelFromRMS(math.NaN()) != 127 || LevelFromRMS(2) != 0 || LevelFromRMS(1e-9) != 127 {
		t.Error("level edge cases")
	}
	// Square wave at full scale is 0 dBov; a -20 dBFS sine is about 23.
	if p := Analyze([]float32{1, -1, 1, -1}, 8000, 0); p.Level != 0 {
		t.Errorf("full-scale square: level %d", p.Level)
	}
	sine := make([]float32, 800)
	for i := range sine {
		sine[i] = float32(0.1 * math.Sin(2*math.Pi*float64(i)/40))
	}
	if p := Analyze(sine, 8000, 0); p.Level != 23 {
		t.Errorf("0.1 sine: level %d, want 23", p.Level)
	}
}

func TestReflectionQuantization(t *testing.T) {
	const step = 258.0 / 32768
	for k := -0.9999; k < 0.9999; k += 0.0003 {
		q := DequantizeK(QuantizeK(k))
		lim := step / 2
		if math.Abs(k) > 127*step { // beyond the last index, clamped
			lim = math.Abs(k) - 127*step + step/2
		}
		if math.Abs(q-k) > lim+1e-12 {
			t.Fatalf("k=%.4f -> %.4f", k, q)
		}
	}
	for n := 0; n < 255; n++ {
		if QuantizeK(DequantizeK(byte(n))) != byte(n) {
			t.Fatalf("index %d does not round-trip", n)
		}
	}
	if DequantizeK(255) != 0 || QuantizeK(math.NaN()) != 127 || QuantizeK(5) != 254 || QuantizeK(-5) != 0 {
		t.Error("edge cases")
	}
}

func TestPayloadRoundTrip(t *testing.T) {
	x := arNoise(1600, 1.2, -0.5, 0.05, 1)
	p := Analyze(x, 8000, 10)
	b := p.AppendPayload(nil)
	if len(b) != 11 {
		t.Fatalf("payload %d bytes", len(b))
	}
	q, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if q.Level != p.Level || len(q.K) != 10 {
		t.Fatalf("parsed %+v", q)
	}
	for i := range q.K {
		if math.Abs(q.K[i]-p.K[i]) > 129.0/32768 {
			t.Errorf("k%d: %.4f vs %.4f", i+1, q.K[i], p.K[i])
		}
	}
	// AR(2) with poles at 0.6 +- 0.37j (k1 = -c1/(1-c2) = -0.8, k2 = -c2 = 0.5).
	if math.Abs(p.K[0]+0.8) > 0.05 || math.Abs(p.K[1]-0.5) > 0.05 {
		t.Errorf("AR(2) k1=%.3f k2=%.3f, want -0.8, 0.5", p.K[0], p.K[1])
	}
	if _, err := Parse(nil); err == nil {
		t.Error("empty payload accepted")
	}
	long := make([]byte, 1000)
	if q, _ := Parse(long); len(q.K) != MaxOrder {
		t.Errorf("long payload: order %d", len(q.K))
	}
}

func TestGeneratorLevelAndShape(t *testing.T) {
	for _, tc := range []struct {
		name   string
		c1, c2 float64
	}{
		{"lowpass", 1.2, -0.5},
		{"highpass", -1.2, -0.5},
		{"white", 0, 0},
	} {
		for _, rate := range []int{8000, 16000, 48000} {
			for _, amp := range []float64{0.1, 0.003} {
				x := arNoise(rate/50, tc.c1, tc.c2, amp, 7)
				p, err := Parse(Analyze(x, rate, 12).AppendPayload(nil))
				if err != nil {
					t.Fatal(err)
				}
				g := NewGenerator(rate, 3)
				g.Update(p)
				y := make([]float32, rate)
				g.Generate(y)
				target := -20 * math.Log10(amp)
				got := -20 * math.Log10(rms(y))
				if math.Abs(got-target) > 1.5 {
					t.Errorf("%s %d Hz amp %v: level %.2f dB, want %.2f +- 1.5", tc.name, rate, amp, got, target)
				}
				if d := math.Abs(rho1(y) - rho1(x)); d > 0.12 {
					t.Errorf("%s %d Hz: rho1 %.3f vs source %.3f", tc.name, rate, rho1(y), rho1(x))
				}
			}
		}
	}
}

func TestGeneratorSmoothing(t *testing.T) {
	g := NewGenerator(16000, 1)
	y := make([]float32, 160)
	g.Generate(y)
	if rms(y) != 0 {
		t.Fatal("noise before the first update")
	}
	g.Update(Params{Level: 60})
	g.Generate(make([]float32, 16000))
	g.Update(Params{Level: 30, K: []float64{-0.9}})
	// Over the first 10 ms the level has moved only part way (time
	// constant 20 ms, linear amplitude); after 150 ms it has arrived.
	y = make([]float32, 3200)
	g.Generate(y)
	early := -20 * math.Log10(rms(y[:160]))
	late := -20 * math.Log10(rms(y[2400:]))
	if early < 35 || math.Abs(late-30) > 1.5 {
		t.Errorf("smoothing: early %.1f dB, late %.1f dB", early, late)
	}
	if rho1(y[2400:]) < 0.8 {
		t.Errorf("lowpass shape not reached: rho1 %.2f", rho1(y[2400:]))
	}
}

func TestAnalyzeHostile(t *testing.T) {
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))
	for _, x := range [][]float32{nil, {0, 0, 0}, {nan, inf, -inf, nan, 1, 0}, make([]float32, 5)} {
		p := Analyze(x, 8000, 40)
		for _, k := range p.K {
			if !(math.Abs(k) < 1) {
				t.Fatalf("k %v from %v", k, x)
			}
		}
	}
	// DC: ill-conditioned, must stay stable.
	dc := make([]float32, 400)
	for i := range dc {
		dc[i] = 0.5
	}
	p := Analyze(dc, 8000, 12)
	g := NewGenerator(8000, 1)
	g.Update(p)
	y := make([]float32, 8000)
	g.Generate(y)
	for _, v := range y {
		if !(v >= -1 && v <= 1) {
			t.Fatal("unstable")
		}
	}
}

func BenchmarkGenerate48k(b *testing.B) {
	g := NewGenerator(48000, 1)
	g.Update(Analyze(arNoise(960, 1.2, -0.5, 0.01, 1), 48000, 12))
	y := make([]float32, 960)
	b.SetBytes(960 * 4)
	for b.Loop() {
		g.Generate(y)
	}
}

func BenchmarkAnalyze(b *testing.B) {
	x := arNoise(160, 1.2, -0.5, 0.01, 1)
	for b.Loop() {
		Analyze(x, 8000, 12)
	}
}

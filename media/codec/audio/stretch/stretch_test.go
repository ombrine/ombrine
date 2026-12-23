package stretch

import (
	"math"
	"math/rand"
	"testing"
)

func tone(n, rate int, f float64, ch int) []float32 {
	s := make([]float32, n*ch)
	for i := 0; i < n; i++ {
		v := float32(0.5 * math.Sin(2*math.Pi*f*float64(i)/float64(rate)))
		for c := 0; c < ch; c++ {
			s[i*ch+c] = v
		}
	}
	return s
}

// freq estimates the frequency of channel 0 from upward zero crossings.
func freq(x []float32, ch, rate int) float64 {
	n := len(x) / ch
	first, last, count := -1, -1, 0
	for i := 1; i < n; i++ {
		if x[(i-1)*ch] < 0 && x[i*ch] >= 0 {
			if first < 0 {
				first = i
			} else {
				count++
			}
			last = i
		}
	}
	if count == 0 {
		return 0
	}
	return float64(count) * float64(rate) / float64(last-first)
}

func rms(x []float32, ch int) float64 {
	var e float64
	for i := 0; i < len(x); i += ch {
		e += float64(x[i]) * float64(x[i])
	}
	return math.Sqrt(e / float64(len(x)/ch))
}

func TestPitchPreserved(t *testing.T) {
	const rate = 48000
	in := tone(rate*2, rate, 440, 2)
	for _, r := range []float64{0.5, 0.75, 1, 1.25, 1.5, 2, 3, 4} {
		s := New(2, rate)
		s.SetRate(r)
		out := s.Flush(s.Process(nil, in))
		frames := len(out) / 2
		want := float64(rate*2) / r
		if math.Abs(float64(frames)-want) > want*0.02+2000 {
			t.Errorf("rate %v: %d frames, want ~%.0f", r, frames, want)
		}
		mid := out[2*rate/10 : len(out)-2*rate/10] // skip edges
		if f := freq(mid, 2, rate); math.Abs(f-440) > 4 {
			t.Errorf("rate %v: frequency %.1f Hz, want 440", r, f)
		}
		if a := rms(mid, 2); math.Abs(a-0.5/math.Sqrt2) > 0.03 {
			t.Errorf("rate %v: rms %.3f, want %.3f", r, a, 0.5/math.Sqrt2)
		}
	}
}

func TestRateOneIsIdentity(t *testing.T) {
	const rate = 16000
	rng := rand.New(rand.NewSource(3))
	in := make([]float32, rate)
	for i := range in {
		in[i] = float32(math.Sin(float64(i)*0.05)) + 0.1*(rng.Float32()-0.5)
	}
	s := New(1, rate)
	out := s.Flush(s.Process(nil, in))
	hop := s.hop
	for i := hop; i < len(in)-2*hop; i++ {
		if math.Abs(float64(out[i]-in[i])) > 1e-5 {
			t.Fatalf("rate 1: sample %d = %v, want %v", i, out[i], in[i])
		}
	}
}

func TestMutedOutsideRange(t *testing.T) {
	s := New(2, 48000)
	s.SetRate(8)
	out := s.Process(nil, tone(48000, 48000, 440, 2))
	if len(out) != 2*6000 {
		t.Errorf("rate 8: %d samples, want %d", len(out), 2*6000)
	}
	for _, v := range out {
		if v != 0 {
			t.Fatal("rate 8 not muted")
		}
	}
	s.SetRate(0.25)
	if out := s.Process(nil, make([]float32, 2*1000)); len(out) != 2*4000 {
		t.Errorf("rate 0.25: %d samples", len(out))
	}
}

func TestStreamingMatchesOneShot(t *testing.T) {
	const rate = 44100
	in := tone(rate, rate, 300, 2)
	for _, r := range []float64{0.7, 1.6} {
		a := New(2, rate)
		a.SetRate(r)
		ref := a.Flush(a.Process(nil, in))
		b := New(2, rate)
		b.SetRate(r)
		rng := rand.New(rand.NewSource(1))
		var out []float32
		for off := 0; off < len(in)/2; {
			n := min(1+rng.Intn(3000), len(in)/2-off)
			out = b.Process(out, in[2*off:2*(off+n)])
			off += n
		}
		out = b.Flush(out)
		if len(out) != len(ref) {
			t.Fatalf("rate %v: streaming %d, one-shot %d", r, len(out), len(ref))
		}
		for i := range out {
			if out[i] != ref[i] {
				t.Fatalf("rate %v: sample %d differs", r, i)
			}
		}
	}
}

func BenchmarkStretch15Stereo48k(b *testing.B) {
	in := tone(48000, 48000, 440, 2)
	s := New(2, 48000)
	s.SetRate(1.5)
	var out []float32
	for i := 0; i < b.N; i++ {
		out = s.Process(out[:0], in)
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

// FuzzStretch: arbitrary rates, rate changes, chunk sizes and samples
// must not panic, and the output length must track input/rate.
func FuzzStretch(f *testing.F) {
	f.Add([]byte{2, 10, 128, 3, 200, 7, 9})
	f.Fuzz(func(t *testing.T, p []byte) {
		if len(p) < 2 {
			return
		}
		ch := 1 + int(p[0])%4
		s := New(ch, 8000+int(p[1])*100)
		var out []float32
		in := 0
		for i := 2; i+1 < len(p); i += 2 {
			s.SetRate(float64(p[i]) / 32) // 0 (ignored) .. 8 (muted)
			n := int(p[i+1]) * 8
			src := make([]float32, n*ch)
			for j := range src {
				src[j] = float32(int8(p[(i+j)%len(p)])) / 64
			}
			out = s.Process(out[:0], src)
			in += n
			// Muted rates emit silence for the stretched duration (up to
			// 32x here); earlier buffered input may come out now too.
			if len(out)%ch != 0 || len(out)/ch > int(float64(n)/s.Rate())+4*(s.win+s.search)+1 {
				t.Fatalf("output %d frames for %d input frames", len(out)/ch, n)
			}
		}
		s.Flush(nil)
	})
}

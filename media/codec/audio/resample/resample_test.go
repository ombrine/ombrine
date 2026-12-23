package resample

import (
	"math"
	"math/rand"
	"testing"
)

func sine(n, rate int, freq, amp float64, channels int) []float32 {
	s := make([]float32, n*channels)
	for i := 0; i < n; i++ {
		v := float32(amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		for c := 0; c < channels; c++ {
			s[i*channels+c] = v * float32(c+1) / float32(channels)
		}
	}
	return s
}

// snr compares channel c of got against an ideal sine, skipping edges.
func snr(got []float32, channels, c, rate int, freq, amp float64, skip int) float64 {
	var sig, noise float64
	n := len(got) / channels
	for i := skip; i < n-skip; i++ {
		want := amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)) * float64(c+1) / float64(channels)
		d := float64(got[i*channels+c]) - want
		sig += want * want
		noise += d * d
	}
	return 10 * math.Log10(sig/noise)
}

func resampleAll(r *Resampler, in []float32) []float32 {
	out := r.Process(nil, in)
	return r.Flush(out)
}

func TestSineQuality(t *testing.T) {
	cases := []struct {
		in, out int
		freq    float64
		minSNR  float64
	}{
		{44100, 48000, 1000, 90},
		{48000, 44100, 1000, 90},
		{22050, 48000, 5000, 90},
		{8000, 48000, 3000, 85},
		{96000, 48000, 15000, 88},
		{48000, 16000, 6000, 85},
		{44100, 48001, 1000, 85}, // interpolated phase table
		{48000, 44100, 19000, 80},
	}
	for _, tc := range cases {
		const secs = 1
		in := sine(tc.in*secs, tc.in, tc.freq, 0.5, 2)
		r := New(2, tc.in, tc.out)
		out := resampleAll(r, in)
		wantN := int(math.Ceil(float64(tc.in*secs) * float64(tc.out) / float64(tc.in)))
		if len(out)/2 != wantN {
			t.Errorf("%d->%d: %d output frames, want %d", tc.in, tc.out, len(out)/2, wantN)
		}
		for c := 0; c < 2; c++ {
			s := snr(out, 2, c, tc.out, tc.freq, 0.5, tc.out/50)
			if s < tc.minSNR {
				t.Errorf("%d->%d %g Hz ch%d: SNR %.1f dB < %.0f", tc.in, tc.out, tc.freq, c, s, tc.minSNR)
			}
		}
	}
}

func TestStopband(t *testing.T) {
	// A 23 kHz tone is above the 22.05 kHz output Nyquist: it must vanish.
	in := sine(48000, 48000, 23000, 0.9, 1)
	out := resampleAll(New(1, 48000, 44100), in)
	var e float64
	for _, v := range out[2000 : len(out)-2000] {
		e += float64(v) * float64(v)
	}
	rms := math.Sqrt(e / float64(len(out)-4000))
	if db := 20 * math.Log10(rms/(0.9/math.Sqrt2)); db > -80 {
		t.Errorf("23 kHz tone attenuated only %.1f dB", db)
	}
}

func TestStreamingMatchesOneShot(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	in := make([]float32, 3*20000)
	for i := range in {
		in[i] = rng.Float32()*2 - 1
	}
	for _, rates := range [][2]int{{44100, 48000}, {48000, 44100}, {44100, 48001}, {48000, 48000}} {
		ref := resampleAll(New(3, rates[0], rates[1]), in)
		r := New(3, rates[0], rates[1])
		var out []float32
		for off := 0; off < len(in)/3; {
			n := min(rng.Intn(700), len(in)/3-off)
			out = r.Process(out, in[off*3:(off+n)*3])
			off += n
		}
		out = r.Flush(out)
		if len(out) != len(ref) {
			t.Fatalf("%v: streaming %d samples, one-shot %d", rates, len(out), len(ref))
		}
		for i := range out {
			if out[i] != ref[i] {
				t.Fatalf("%v: sample %d differs: %v vs %v", rates, i, out[i], ref[i])
			}
		}
	}
}

func TestNewBounds(t *testing.T) {
	if New(0, 1, 1) != nil || New(1, 0, 1) != nil || New(1, 1, 1<<30) != nil || New(33, 1, 1) != nil {
		t.Error("New accepted invalid parameters")
	}
	r := New(1, 1, 768000) // extreme upsampling still works
	if out := resampleAll(r, []float32{1}); len(out) != 768000 {
		t.Errorf("1 -> 768000: %d frames", len(out))
	}
}

func BenchmarkResample44to48Stereo(b *testing.B) {
	in := sine(44100, 44100, 1000, 0.5, 2)
	r := New(2, 44100, 48000)
	out := make([]float32, 0, 2*49000)
	b.SetBytes(int64(len(in) * 4))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out = r.Process(out[:0], in)
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

// FuzzResample: arbitrary rate pairs and chunking must not panic and must
// produce the frame count OutputFrames predicts overall.
func FuzzResample(f *testing.F) {
	f.Add(uint32(44100), uint32(48000), uint8(2), []byte{1, 2, 3, 200, 17})
	f.Fuzz(func(t *testing.T, in, out uint32, ch uint8, chunks []byte) {
		in, out = 1+in%200000, 1+out%200000
		c := 1 + int(ch)%8
		r := New(c, int(in), int(out))
		if r == nil {
			return
		}
		var dst []float32
		total, got := 0, 0
		for _, k := range chunks {
			n := int(k) * 4
			src := make([]float32, n*c)
			for i := range src {
				src[i] = float32(i%7) - 3
			}
			dst = r.Process(dst[:0], src)
			got += len(dst) / c
			total += n
		}
		dst = r.Flush(dst[:0])
		got += len(dst) / c
		want := int(int64(total) * int64(out) / int64(in))
		if got < want-1 || got > want+2 {
			t.Fatalf("%d->%d: %d frames in, %d out, want ~%d", in, out, total, got, want)
		}
	})
}

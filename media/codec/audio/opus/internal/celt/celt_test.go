package celt

import (
	"math"
	"math/rand"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// TestIMDCT checks the FFT-based inverse MDCT against a direct O(N^2)
// evaluation of the same transform (before windowing/TDAC).
func TestIMDCT(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var buf [480]cpx
	for shift := 0; shift <= maxLM; shift++ {
		n := 1920 >> shift // MDCT size (2x the number of coefficients)
		n2 := n / 2
		in := make([]float32, n2)
		for i := range in {
			in[i] = float32(rng.NormFloat64())
		}
		out := make([]float32, n2+overlap)
		imdct(in, out, shift, 1, buf[:])
		// The FFT part writes out[overlap/2 : overlap/2+n2] and the TDAC
		// mirror only touches out[0:overlap]; beyond that the output is the
		// plain IMDCT y[k] = sum_j x[j] cos(pi/n2 (k + 1/2 + n2 - overlap/2)(j + 1/2)).
		for k := overlap; k < n2+overlap/2; k++ {
			var s float64
			for j := 0; j < n2; j++ {
				s += float64(in[j]) * math.Cos(math.Pi/float64(n2)*(float64(k)+0.5+float64(n2)-overlap/2)*(float64(j)+0.5))
			}
			if d := math.Abs(s - float64(out[k])); d > 2e-3*math.Sqrt(float64(n2)) {
				t.Fatalf("shift %d: out[%d] = %g, want %g", shift, k, out[k], s)
			}
		}
	}
}

// TestCWRS decodes every codeword index for small (N, K) and checks the
// vectors are distinct, have K pulses and the returned norm.
func TestCWRS(t *testing.T) {
	y := make([]int, 16)
	for n := 2; n <= 6; n++ {
		for k := 1; k <= 6; k++ {
			v := pvqV(n, k)
			seen := map[[16]int]bool{}
			for i := uint32(0); i < v; i++ {
				yy := cwrsi(n, k, i, y)
				var key [16]int
				sum, sq := 0, 0
				for j := 0; j < n; j++ {
					key[j] = y[j]
					if y[j] < 0 {
						sum -= y[j]
					} else {
						sum += y[j]
					}
					sq += y[j] * y[j]
				}
				if sum != k || float32(sq) != yy || seen[key] {
					t.Fatalf("N=%d K=%d i=%d: y=%v yy=%g", n, k, i, y[:n], yy)
				}
				seen[key] = true
			}
		}
	}
}

// TestPulseCacheBounds walks every (band, LM, K) the pulse cache can
// select and decodes the first/last codeword, so the ragged PVQ table is
// never indexed out of range.
func TestPulseCacheBounds(t *testing.T) {
	y := make([]int, maxBandN)
	for lm := -1; lm <= maxLM; lm++ {
		for band := 0; band < nbEBands; band++ {
			n := int(eBands[band+1]-eBands[band]) << max(lm, 0)
			if lm < 0 {
				n = int(eBands[band+1]-eBands[band]) >> 1
			}
			if n < 2 {
				continue
			}
			cache := pulseCache(band, lm)
			for q := 1; q <= int(cache[0]); q++ {
				k := getPulses(q)
				v := pvqV(n, k)
				cwrsi(n, k, 0, y)
				cwrsi(n, k, v-1, y)
			}
		}
	}
}

// TestDecodeGarbage feeds random frames through every configuration.
func TestDecodeGarbage(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	out := make([]float32, 960*2)
	buf := make([]byte, 1275)
	for _, fs := range []int{48000, 24000, 16000, 12000, 8000} {
		for ch := 1; ch <= 2; ch++ {
			d, err := New(fs, ch)
			if err != nil {
				t.Fatal(err)
			}
			for iter := 0; iter < 300; iter++ {
				d.SetStreamChannels(1 + rng.Intn(2))
				if rng.Intn(4) == 0 {
					d.SetStartBand(17)
				} else {
					d.SetStartBand(0)
				}
				d.SetEndBand([]int{13, 17, 19, 21}[rng.Intn(4)])
				lm := rng.Intn(4)
				frame := (120 << lm) * fs / 48000
				n := rng.Intn(len(buf))
				if rng.Intn(8) == 0 {
					n = rng.Intn(4)
				}
				rng.Read(buf[:n])
				var data []byte
				if rng.Intn(10) != 0 {
					data = buf[:n]
				}
				var rd *ec.Decoder
				if data != nil && rng.Intn(2) == 0 {
					rd = new(ec.Decoder)
					rd.Init(data)
					rd.Uint(uint32(1 + rng.Intn(1000))) // as if SILK had read some
				}
				got, _ := d.Decode(data, rd, out, frame, false)
				if got != 0 && got != frame {
					t.Fatalf("returned %d, want %d", got, frame)
				}
				for _, v := range out[:frame*ch] {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite output")
					}
				}
				if rng.Intn(50) == 0 {
					d.Reset()
				}
			}
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{0x80, 0x12, 0x34, 0x56, 0x78}, uint8(3), uint8(0x0f))
	f.Add(make([]byte, 160), uint8(2), uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, cfg, flags uint8) {
		fs := []int{48000, 24000, 16000, 12000, 8000}[int(cfg>>2)%5]
		ch := 1 + int(flags&1)
		d, err := New(fs, ch)
		if err != nil {
			t.Fatal(err)
		}
		d.SetStreamChannels(1 + int(flags>>1&1))
		if flags&4 != 0 {
			d.SetStartBand(17)
		}
		d.SetEndBand([]int{13, 17, 19, 21}[int(flags>>3)&3])
		frame := (120 << (cfg & 3)) * fs / 48000
		out := make([]float32, frame*ch)
		// Decode the input as a run of frames, with a concealed frame in
		// between, so inter-frame state is exercised too.
		for len(data) > 0 {
			n := min(len(data), 1+int(data[0])*5)
			d.Decode(data[:n], nil, out, frame, false)
			if flags&0x40 != 0 {
				d.Decode(nil, nil, out, frame, false)
			}
			data = data[n:]
		}
		for _, v := range out {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatalf("non-finite output")
			}
		}
	})
}

// BenchmarkDecodeRandom decodes random 20 ms stereo frames of 320 bytes
// (128 kbit/s); random data exercises the full PVQ path. Reports the
// real-time factor.
func BenchmarkDecodeRandom(b *testing.B) {
	rng := rand.New(rand.NewSource(3))
	frames := make([][]byte, 64)
	for i := range frames {
		frames[i] = make([]byte, 320)
		rng.Read(frames[i])
	}
	d, _ := New(48000, 2)
	out := make([]float32, 960*2)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.Decode(frames[i&63], nil, out, 960, false)
	}
	b.ReportMetric(float64(b.N)*0.02/b.Elapsed().Seconds(), "x-realtime")
}

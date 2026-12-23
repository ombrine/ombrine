package g722

import (
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// readWords loads a G.722 Appendix II test sequence (16-bit little-endian
// words, the "g722-ts-le" distribution).
func readWords(t *testing.T, dir, name string) []uint16 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(b)%2 != 0 || len(b) > 1<<20 {
		t.Fatalf("%s: bad size %d", name, len(b))
	}
	w := make([]uint16, len(b)/2)
	for i := range w {
		w[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return w
}

// TestITUVectors runs the Appendix II digital test sequences
// (Configuration 1: encoder; Configuration 2: decoder, modes 1-3, QMF
// by-passed). Set G722_VECTORS to the directory holding bt1c1.xmt etc.
func TestITUVectors(t *testing.T) {
	dir := os.Getenv("G722_VECTORS")
	if dir == "" {
		t.Skip("G722_VECTORS not set")
	}
	// Configuration 1 (INFA/INFB).
	for _, p := range [][2]string{{"bt1c1.xmt", "bt2r1.cod"}, {"bt1c2.xmt", "bt2r2.cod"}} {
		in, want := readWords(t, dir, p[0]), readWords(t, dir, p[1])
		if len(in) != len(want) {
			t.Fatalf("%s: length mismatch", p[0])
		}
		var e adpcmEnc
		e.reset()
		bad := 0
		for i, x := range in {
			rs := int(x & 1)
			var out uint16
			if rs == 1 {
				e.reset()
				out = 1
			} else {
				xl := int(int16(x)) >> 1
				il := e.encodeLow(xl)
				ih := e.encodeHigh(xl)
				out = uint16((ih<<6|il)<<8) | 0
			}
			if out != want[i] {
				if bad < 5 {
					t.Errorf("%s word %d: got %#04x, want %#04x", p[0], i, out, want[i])
				}
				bad++
			}
		}
		if bad > 0 {
			t.Errorf("%s: %d/%d words differ", p[0], bad, len(in))
		} else {
			t.Logf("%s -> %s: %d words bit-exact", p[0], p[1], len(in))
		}
	}
	// Configuration 2 (INFC/INFD).
	for _, c := range []struct{ cod, l, h string }{
		{"bt2r1.cod", "bt3l1", "bt3h1.rc0"},
		{"bt2r2.cod", "bt3l2", "bt3h2.rc0"},
		{"bt1d3.cod", "bt3l3", "bt3h3.rc0"},
	} {
		in := readWords(t, dir, c.cod)
		wantH := readWords(t, dir, c.h)
		for mode := Mode1; mode <= Mode3; mode++ {
			name := c.l + ".rc" + string(rune('0'+mode))
			wantL := readWords(t, dir, name)
			if len(wantL) != len(in) || len(wantH) != len(in) {
				t.Fatalf("%s: length mismatch", name)
			}
			var d adpcmDec
			d.reset()
			bad := 0
			for i, x := range in {
				var gl, gh uint16
				if x&1 == 1 {
					d.reset()
					gl, gh = 1, 1
				} else {
					gl = uint16(d.decodeLow(int(x>>8)&63, mode) << 1)
					gh = uint16(d.decodeHigh(int(x>>14)) << 1)
				}
				if gl != wantL[i] || (mode == Mode1 && gh != wantH[i]) {
					if bad < 5 {
						t.Errorf("%s word %d: RL %#04x want %#04x, RH %#04x want %#04x", name, i, gl, wantL[i], gh, wantH[i])
					}
					bad++
				}
			}
			if bad > 0 {
				t.Errorf("%s: %d/%d words differ", name, bad, len(in))
			} else {
				t.Logf("%s -> %s (+%s): %d words bit-exact", c.cod, name, c.h, len(in))
			}
		}
	}
}

func sine(n int, f, amp float64) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(amp * math.Sin(2*math.Pi*f*float64(i)/16000))
	}
	return s
}

// snrDelayed measures the SNR of y against x delayed by the codec delay,
// searching delays 0..63 (the two QMFs add 22 samples).
func snrDelayed(x, y []int16) (float64, int) {
	best, bestD := math.Inf(-1), 0
	for d := 0; d < 64; d++ {
		var se, ss float64
		for i := 400; i+d < len(y) && i < len(x); i++ {
			e := float64(y[i+d]) - float64(x[i])
			se += e * e
			ss += float64(x[i]) * float64(x[i])
		}
		if snr := 10 * math.Log10(ss/se); snr > best {
			best, bestD = snr, d
		}
	}
	return best, bestD
}

func roundTrip(x []int16, mode Mode) []int16 {
	enc := NewEncoder()
	dec := NewDecoder(mode)
	code := make([]byte, len(x)/2)
	enc.Encode(code, x)
	y := make([]int16, len(x))
	dec.Decode(y, code)
	return y
}

func TestRoundTripSine(t *testing.T) {
	for _, tc := range []struct {
		f    float64
		mode Mode
		min  float64
	}{
		{300, Mode1, 30}, {1000, Mode1, 30}, {3000, Mode1, 25}, {5000, Mode1, 12}, {6500, Mode1, 8},
		{1000, Mode2, 25}, {1000, Mode3, 18},
	} {
		x := sine(16000, tc.f, 10000)
		y := roundTrip(x, tc.mode)
		snr, d := snrDelayed(x, y)
		t.Logf("%5.0f Hz mode %d: SNR %.1f dB at delay %d", tc.f, tc.mode, snr, d)
		if snr < tc.min {
			t.Errorf("%v Hz mode %d: SNR %.1f dB < %v", tc.f, tc.mode, snr, tc.min)
		}
		_ = d // sines are periodic: the delay search may alias
	}
	// Speech-band noise: the delay is unambiguous (2 x 11 taps).
	r := rand.New(rand.NewSource(2))
	x := make([]int16, 16000)
	var lp float64
	for i := range x {
		lp = 0.7*lp + 0.3*(r.Float64()*2-1)
		x[i] = int16(12000 * lp)
	}
	snr, d := snrDelayed(x, roundTrip(x, Mode1))
	t.Logf("lowpass noise mode 1: SNR %.1f dB at delay %d", snr, d)
	if snr < 15 || d != 22 {
		t.Errorf("noise: SNR %.1f dB delay %d (want >= 15 dB, 22)", snr, d)
	}
}

// TestQMFPerfect checks the QMF pair alone (no ADPCM): near-perfect
// reconstruction of white noise.
func TestQMFPerfect(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	x := make([]int16, 8000)
	for i := range x {
		x[i] = int16(r.Intn(16000) - 8000)
	}
	e := NewEncoder()
	d := NewDecoder(Mode1)
	y := make([]int16, len(x))
	for i := 0; i+1 < len(x); i += 2 {
		// Run the analysis filter by hand, then the synthesis filter.
		copy(e.x[:22], e.x[2:])
		e.x[22], e.x[23] = int(x[i])>>1, int(x[i+1])>>1
		var xa, xb int
		for k := 0; k < 12; k++ {
			xa += e.x[23-2*k] * qmfH[2*k]
			xb += e.x[22-2*k] * qmfH[2*k+1]
		}
		rl, rh := limit15((xa+xb)>>13), limit15((xa-xb)>>13)
		copy(d.xd[1:], d.xd[:11])
		copy(d.xs[1:], d.xs[:11])
		d.xd[0], d.xs[0] = rl-rh, rl+rh
		var w1, w2 int
		for k := 0; k < 12; k++ {
			w1 += d.xd[k] * qmfH[2*k]
			w2 += d.xs[k] * qmfH[2*k+1]
		}
		y[i], y[i+1] = int16(limit15(w1>>12)<<1), int16(limit15(w2>>12)<<1)
	}
	snr, dl := snrDelayed(x, y)
	t.Logf("QMF alone: SNR %.1f dB, delay %d", snr, dl)
	if snr < 50 || dl != 22 {
		t.Errorf("QMF: SNR %.1f dB delay %d", snr, dl)
	}
}

func TestFloatAPI(t *testing.T) {
	x := sine(3200, 800, 12000)
	f := make([]float32, len(x))
	for i, v := range x {
		f[i] = float32(v) / 32768
	}
	e1, e2 := NewEncoder(), NewEncoder()
	c1, c2 := make([]byte, 1600), make([]byte, 1600)
	e1.Encode(c1, x)
	// Odd-sized chunks exercise the pending-sample path.
	n := 0
	for i := 0; i < len(f); i += 7 {
		n += e2.EncodeFloat(c2[n:], f[i:min(i+7, len(f))])
	}
	if n != 1600 || string(c1) != string(c2) {
		t.Fatalf("float/int encoders differ (n=%d)", n)
	}
	nan := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 4}
	e2.EncodeFloat(c2, nan)
	d := NewDecoder(Mode(9))
	out := make([]float32, 3200)
	if d.DecodeFloat(out, c1) != 3200 {
		t.Fatal("DecodeFloat count")
	}
	for _, v := range out {
		if v < -1 || v > 1 || v != v {
			t.Fatal("out of range")
		}
	}
}

func BenchmarkEncode20ms(b *testing.B) {
	x := sine(320, 1000, 8000)
	e := NewEncoder()
	c := make([]byte, 160)
	b.SetBytes(640)
	for b.Loop() {
		e.Encode(c, x)
	}
}

func BenchmarkDecode20ms(b *testing.B) {
	x := sine(320, 1000, 8000)
	c := make([]byte, 160)
	NewEncoder().Encode(c, x)
	d := NewDecoder(Mode1)
	y := make([]int16, 320)
	b.SetBytes(160)
	for b.Loop() {
		d.Decode(y, c)
	}
}

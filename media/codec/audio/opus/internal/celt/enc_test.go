package celt

import (
	"math"
	"math/rand"
	"testing"
)

// testSignal is a deterministic mix of tones, a chirp and noise bursts.
func testSignal(n, channels int, seed int64) []float32 {
	r := rand.New(rand.NewSource(seed))
	out := make([]float32, n*channels)
	for i := 0; i < n; i++ {
		t := float64(i) / 48000
		v := 0.3*math.Sin(2*math.Pi*440*t) + 0.15*math.Sin(2*math.Pi*1300*t+0.5) +
			0.1*math.Sin(2*math.Pi*(200+3000*t)*t)
		if (i/4800)%3 == 2 {
			v += 0.05 * r.NormFloat64()
		}
		// Clicks for transients.
		if i%9600 == 100 {
			v += 0.7
		}
		for c := 0; c < channels; c++ {
			out[i*channels+c] = float32(v * (1 - 0.3*float64(c)))
		}
	}
	return out
}

func snrDB(ref, got []float32, delay, channels int) float64 {
	var sig, noise float64
	for i := delay * channels; i < len(got); i++ {
		r := float64(ref[i-delay*channels])
		d := float64(got[i]) - r
		sig += r * r
		noise += d * d
	}
	return 10 * math.Log10(sig/(noise+1e-20))
}

// TestEncoderRoundTrip encodes CELT frames, decodes them with our decoder
// and checks the final ranges agree and the output resembles the input.
func TestEncoderRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		channels, frame, bitrate, complexity int
		vbr                                  bool
	}{
		{1, 960, 64000, 10, true},
		{1, 960, 32000, 5, false},
		{2, 960, 96000, 10, true},
		{2, 480, 64000, 8, false},
		{1, 240, 48000, 2, true},
		{1, 120, 64000, 0, false},
		{2, 120, 128000, 9, true},
	} {
		enc, err := NewEncoder(48000, tc.channels)
		if err != nil {
			t.Fatal(err)
		}
		enc.SetBitrate(int32(tc.bitrate))
		enc.SetVBR(tc.vbr)
		enc.SetComplexity(tc.complexity)
		dec, _ := New(48000, tc.channels)
		const total = 48000
		pcm := testSignal(total, tc.channels, 1)
		out := make([]float32, total*tc.channels)
		buf := make([]byte, 1275)
		maxBytes := tc.bitrate * tc.frame / 48000 / 8 * 2
		nbytes := 0
		for pos := 0; pos+tc.frame <= total; pos += tc.frame {
			in := pcm[pos*tc.channels : (pos+tc.frame)*tc.channels]
			n, err := enc.Encode(in, tc.frame, buf, min(1275, maxBytes), nil)
			if err != nil {
				t.Fatalf("%+v: encode at %d: %v", tc, pos, err)
			}
			nbytes += n
			if _, err := dec.Decode(buf[:n], nil, out[pos*tc.channels:], tc.frame, false); err != nil {
				t.Fatalf("%+v: decode at %d: %v", tc, pos, err)
			}
			if dec.FinalRange() != enc.FinalRange() {
				t.Fatalf("%+v: frame at %d: final range %08x, encoder %08x", tc, pos, dec.FinalRange(), enc.FinalRange())
			}
		}
		snr := snrDB(pcm, out, overlap, tc.channels)
		rate := float64(nbytes*8) / (float64(total/tc.frame*tc.frame) / 48000)
		t.Logf("%+v: SNR %.1f dB, %.0f b/s", tc, snr, rate)
		if snr < 8 {
			t.Errorf("%+v: SNR %.1f dB too low", tc, snr)
		}
	}
}

package mix

import (
	"encoding/binary"
	"math"
	"testing"

	"browser/media/codec/audio"
)

// FuzzMixDeep exercises channel layout construction, all Mix fast paths
// (identity, remap, 2->1, general), discrete fallback, and differential
// equivalence against Coefficient(o, i).
func FuzzMixDeep(f *testing.F) {
	f.Add(int8(2), uint32(audio.LayoutStereo), int8(1), uint32(audio.LayoutMono), uint8(3), []byte{0, 0, 128, 63, 0, 0, 0, 191, 0, 0, 64, 64, 0, 0, 128, 191})
	f.Add(int8(6), uint32(audio.Layout5_1), int8(2), uint32(audio.LayoutStereo), uint8(0), make([]byte, 48))
	f.Add(int8(8), uint32(audio.Layout7_1), int8(6), uint32(audio.Layout5_1Back), uint8(5), make([]byte, 64))
	f.Add(int8(1), uint32(audio.LayoutMono), int8(6), uint32(audio.Layout5_1), uint8(1), make([]byte, 16))
	f.Add(int8(6), uint32(audio.Layout5_1), int8(6), uint32(audio.Layout5_1Back), uint8(2), make([]byte, 48))
	f.Add(int8(32), uint32(0), int8(32), uint32(0), uint8(0), make([]byte, 256))
	f.Add(int8(0), uint32(0), int8(2), uint32(0), uint8(0), []byte{1, 2, 3, 4})
	f.Add(int8(33), uint32(0), int8(2), uint32(0), uint8(0), []byte{1, 2, 3, 4})

	f.Fuzz(func(t *testing.T, inCh8 int8, inMask uint32, outCh8 int8, outMask uint32, dstPrefix uint8, raw []byte) {
		inCh, outCh := int(inCh8), int(outCh8)
		m := New(inCh, audio.Layout(inMask), outCh, audio.Layout(outMask))
		if inCh < 1 || outCh < 1 || inCh > 32 || outCh > 32 {
			if m != nil {
				t.Fatalf("New(%d, %#x, %d, %#x) returned non-nil for out-of-range channels", inCh, inMask, outCh, outMask)
			}
			return
		}
		if m == nil {
			t.Fatalf("New(%d, %#x, %d, %#x) returned nil for valid channels", inCh, inMask, outCh, outMask)
		}
		gotIn, gotOut := m.Channels()
		if gotIn != inCh || gotOut != outCh {
			t.Fatalf("Channels() = (%d,%d), want (%d,%d)", gotIn, gotOut, inCh, outCh)
		}
		// Check all matrix coefficients are finite and bounded.
		for o := 0; o < outCh; o++ {
			for i := 0; i < inCh; i++ {
				c := m.Coefficient(o, i)
				if math.IsNaN(float64(c)) || math.IsInf(float64(c), 0) || c < 0 || c > 8 {
					t.Fatalf("bad coefficient [%d][%d] = %v", o, i, c)
				}
			}
		}

		// Build finite float32 input samples (bounded to avoid float32 overflow).
		nSamp := len(raw) / 4
		if nSamp > 4096 {
			nSamp = 4096
		}
		src := make([]float32, nSamp)
		for i := 0; i < nSamp; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				v = 0
			} else if v > 1e6 {
				v = 1e6
			} else if v < -1e6 {
				v = -1e6
			}
			src[i] = v
		}

		prefLen := int(dstPrefix) % 17
		dst := make([]float32, prefLen)
		for i := range dst {
			dst[i] = float32(i) + 0.25
		}
		out := m.Mix(dst, src)

		frames := len(src) / inCh
		wantLen := prefLen + frames*outCh
		if len(out) != wantLen {
			t.Fatalf("len(out) = %d, want %d (frames=%d, in=%d, out=%d)", len(out), wantLen, frames, inCh, outCh)
		}
		// Prefix must be untouched.
		for i := 0; i < prefLen; i++ {
			if out[i] != float32(i)+0.25 {
				t.Fatalf("prefix[%d] clobbered: got %v", i, out[i])
			}
		}
		// Differential check against explicit matrix multiplication using Coefficient.
		mixed := out[prefLen:]
		for f := 0; f < frames; f++ {
			s := src[f*inCh : f*inCh+inCh]
			d := mixed[f*outCh : f*outCh+outCh]
			for o := 0; o < outCh; o++ {
				if math.IsNaN(float64(d[o])) || math.IsInf(float64(d[o]), 0) {
					t.Fatalf("non-finite output %v at frame %d ch %d", d[o], f, o)
				}
				var ref float32
				for i := 0; i < inCh; i++ {
					ref += m.Coefficient(o, i) * s[i]
				}
				diff := math.Abs(float64(d[o] - ref))
				tol := 1e-5*math.Max(1, math.Abs(float64(ref))) + 1e-6
				if diff > tol {
					t.Fatalf("frame %d ch %d: Mix=%v != ref=%v (in=%d/%#x out=%d/%#x)",
						f, o, d[o], ref, inCh, inMask, outCh, outMask)
				}
			}
		}
	})
}

package check

import (
	"encoding/binary"
	"image"
	"math"
	"testing"

	"browser/internal/fuzzcheck"
)

// FuzzFrameMarker decodes arbitrary planes and images with arbitrary
// geometry and layouts (never panics), and checks that a marker encoded
// into any frame it fits is decoded back.
func FuzzFrameMarker(f *testing.F) {
	f.Add([]byte{64, 0, 16, 0, 64, 0, 4, 0, 0, 0, 0, 1, 0x12, 0x34})
	f.Add([]byte{200, 0, 120, 0, 210, 0, 0, 0, 0, 0, 1, 1, 0xff, 0xff})
	f.Add([]byte{7, 0, 3, 0, 5, 0, 255, 255, 255, 255, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzMarker(t, data) }, data)
	})
}

func fuzzMarker(t *testing.T, data []byte) {
	u16 := func(i int) int {
		if i+2 > len(data) {
			return 0
		}
		return int(binary.LittleEndian.Uint16(data[i:]))
	}
	w, h, stride := u16(0)%700, u16(2)%400, u16(4)%800-20
	l := Layout{Block: float64(u16(6)) / 16, X0: float64(u16(8) % 64), Y0: float64(u16(10) % 64)}
	if len(data) > 10 {
		l.Sync = data[10]&1 == 1
	}
	if len(data) > 11 && data[11]&1 == 1 {
		l = PageLayout(w)
	}
	n := uint16(u16(12))
	plane := data
	if len(data) > 14 {
		plane = data[14:]
	}
	DecodeY(plane, stride, w, h, l)
	DecodeY(plane, stride, w, h, FakeLayout())
	if w > 0 && h > 0 && stride >= w {
		g := &image.Gray{Pix: plane, Stride: stride, Rect: image.Rect(0, 0, w, h)}
		if stride*(h-1)+w <= len(plane) {
			Decode(g)
			DecodeLayout(g, l)
		}
	}
	// Round trip on a fresh frame.
	if w == 0 || h == 0 {
		return
	}
	y := make([]byte, w*h)
	if EncodeY(y, w, w, h, n, l) {
		if l.Block >= 4 {
			if v, ok := DecodeY(y, w, w, h, l); !ok || v != n {
				t.Fatalf("EncodeY/DecodeY %+v %dx%d: %d -> %d %v", l, w, h, n, v, ok)
			}
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if Encode(img, n, l) && l.Block >= 4 {
		if v, ok := DecodeLayout(img, l); !ok || v != n {
			t.Fatalf("Encode/Decode %+v %dx%d: %d -> %d %v", l, w, h, n, v, ok)
		}
	}
}

// FuzzTone runs the tone analysis on arbitrary PCM (float32 bits, so NaN,
// infinities and denormals included) at arbitrary rates and options.
func FuzzTone(f *testing.F) {
	// Small seeds keep input minimisation fast (it costs one run per
	// byte removed): 0.3 s at 8 kHz with a 50 ms burst.
	seed := make([]byte, 8, 8+4*2400)
	binary.LittleEndian.PutUint32(seed, 8000)
	binary.LittleEndian.PutUint16(seed[4:], 440)
	binary.LittleEndian.PutUint16(seed[6:], 1000)
	for i := 0; i < 2400; i++ {
		v := 0.25 * math.Sin(2*math.Pi*440*float64(i)/8000)
		if i >= 800 && i < 1200 {
			v += 0.5 * math.Sin(2*math.Pi*1000*float64(i)/8000)
		}
		seed = binary.LittleEndian.AppendUint32(seed, math.Float32bits(float32(v)))
	}
	f.Add(seed)
	f.Add([]byte{0x40, 0x1f, 0, 0, 0, 0, 0, 0, 0, 0, 0xc0, 0x7f, 0, 0, 0x80, 0x7f})
	f.Add([]byte{0x80, 0xbb, 0, 0, 1, 0, 2, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzTone(t, data) }, data)
	})
}

func fuzzTone(t *testing.T, data []byte) {
	if len(data) < 8 {
		return
	}
	rate := int(binary.LittleEndian.Uint32(data))
	tone := float64(binary.LittleEndian.Uint16(data[4:]))
	burst := float64(binary.LittleEndian.Uint16(data[6:]))
	body := data[8:]
	pcm := make([]float32, len(body)/4)
	for i := range pcm {
		pcm[i] = math.Float32frombits(binary.LittleEndian.Uint32(body[4*i:]))
	}
	rep, err := AnalyzeTone(pcm, rate, ToneOptions{ToneHz: tone, BurstHz: burst})
	if err == nil {
		if len(rep.BurstOnsets) > MaxBursts || len(rep.GlitchTimes) > MaxGlitchTimes || len(rep.BurstOnsets) != len(rep.BurstDurations) {
			t.Fatalf("unbounded report: %d onsets %d glitch times", len(rep.BurstOnsets), len(rep.GlitchTimes))
		}
		if math.IsNaN(rep.DominantHz) || math.IsNaN(rep.RMS) || math.IsNaN(rep.ToneLevel) {
			t.Fatalf("NaN in report %+v", rep)
		}
		MatchOnsets(rep.BurstOnsets, rep.BurstOnsets, rep.BurstPeriod)
	}
	DominantFrequency(pcm, rate)
	Goertzel(pcm, rate, tone)
	// Raw bytes as int8 PCM too: denser real-valued signals.
	pcm8 := make([]float32, len(body))
	for i, b := range body {
		pcm8[i] = float32(int8(b)) / 128
	}
	AnalyzeTone(pcm8, 8000+rate%40000, ToneOptions{})
}

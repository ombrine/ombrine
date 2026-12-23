package check

import (
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"
	"time"
)

// pageFrame draws a frame like common.js: background, moving bar, marker.
func pageFrame(w, h int, n uint16) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{0x20, 0x40, 0x60, 255}
	bar := color.RGBA{0xe0, 0xa0, 0x20, 255}
	x0 := int(n) * 4 % w
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg
			if x >= x0 && x < x0+w/8 && y >= h/3 && y < 2*h/3 {
				c = bar
			}
			img.SetRGBA(x, y, c)
		}
	}
	if !Encode(img, n, PageLayout(w)) {
		panic("encode failed")
	}
	return img
}

// halve box-filters img to half size (what a scaled <video> shows).
func halve(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx()/2, b.Dy()/2))
	for y := 0; y < b.Dy()/2; y++ {
		for x := 0; x < b.Dx()/2; x++ {
			var s [4]int
			for _, p := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				c := src.RGBAAt(2*x+p[0], 2*y+p[1])
				s[0] += int(c.R)
				s[1] += int(c.G)
				s[2] += int(c.B)
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(s[0] / 4), uint8(s[1] / 4), uint8(s[2] / 4), 255})
		}
	}
	return dst
}

func TestMarkerRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, n := range []uint16{0, 1, 0x8000, 0xffff, 0x5555, 0xaaaa, 12345} {
		img := pageFrame(640, 360, n)
		if v, ok := Decode(img); !ok || v != n {
			t.Fatalf("Decode(%d) = %d, %v", n, v, ok)
		}
		small := halve(img)
		if v, ok := Decode(small); !ok || v != n {
			t.Fatalf("Decode(halved %d) = %d, %v", n, v, ok)
		}
		// Noise of +-40 levels (lossy coding).
		for i := range small.Pix {
			if i%4 != 3 {
				small.Pix[i] = uint8(max(0, min(255, int(small.Pix[i])+rng.Intn(81)-40)))
			}
		}
		if v, ok := Decode(small); !ok || v != n {
			t.Fatalf("Decode(noisy %d) = %d, %v", n, v, ok)
		}
		// Sub-image: the marker is relative to Bounds().Min.
		big := image.NewRGBA(image.Rect(0, 0, 700, 400))
		for y := 0; y < 360; y++ {
			copy(big.Pix[big.PixOffset(30, 20+y):big.PixOffset(30+640, 20+y)], img.Pix[img.PixOffset(0, y):img.PixOffset(640, y)])
		}
		sub := big.SubImage(image.Rect(30, 20, 670, 380))
		if v, ok := Decode(sub); !ok || v != n {
			t.Fatalf("Decode(sub %d) = %d, %v", n, v, ok)
		}
	}
}

func TestMarkerAbsent(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for i := range img.Pix {
		img.Pix[i] = 0x60
	}
	if _, ok := Decode(img); ok {
		t.Fatal("decoded a marker from a flat frame")
	}
	if _, ok := Decode(image.NewRGBA(image.Rect(0, 0, 40, 2))); ok {
		t.Fatal("decoded a marker from a tiny frame")
	}
	if _, ok := Decode(nil); ok {
		t.Fatal("nil image")
	}
	// Inverted sync row: no marker.
	img = pageFrame(320, 180, 77)
	inv := image.NewRGBA(img.Bounds())
	for i := range img.Pix {
		inv.Pix[i] = 255 - img.Pix[i]
		if i%4 == 3 {
			inv.Pix[i] = 255
		}
	}
	if _, ok := Decode(inv); ok {
		t.Fatal("decoded an inverted marker")
	}
}

func TestMarkerY(t *testing.T) {
	for _, tc := range []struct {
		w, h, stride int
		l            Layout
	}{
		{640, 360, 672, PageLayout(640)},
		{176, 144, 176, PageLayout(176)},
		{128, 8, 130, FakeLayout()},
		{320, 240, 320, FakeLayout()},
	} {
		y := make([]byte, tc.stride*tc.h)
		for i := range y {
			y[i] = 90
		}
		for _, n := range []uint16{0, 0xffff, 0x1234, 0xfedc} {
			if !EncodeY(y, tc.stride, tc.w, tc.h, n, tc.l) {
				t.Fatalf("EncodeY %+v failed", tc)
			}
			if v, ok := DecodeY(y, tc.stride, tc.w, tc.h, tc.l); !ok || v != n {
				t.Fatalf("DecodeY %+v n=%d: %d %v", tc, n, v, ok)
			}
		}
	}
	// Inconsistent arguments.
	y := make([]byte, 100)
	for _, a := range [][3]int{{10, 9, 10}, {-1, 10, 10}, {10, 10, 11}, {200, 200, 1}} {
		if _, ok := DecodeY(y, a[0], a[1], a[2], FakeLayout()); ok {
			t.Fatalf("DecodeY%v ok", a)
		}
	}
	if EncodeY(y, 10, 10, 10, 1, Layout{Block: math.NaN()}) {
		t.Fatal("NaN layout encoded")
	}
}

func TestSequence(t *testing.T) {
	var s Sequence
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	at := 0
	add := func(v uint16, dt int) { at += dt; s.Add(v, ms(at)) }
	add(65533, 0)
	add(65534, 33)
	add(65535, 33)
	add(0, 33) // wrap
	add(1, 33)
	add(3, 33)    // counter 2 missing
	add(2, 10)    // late: reordered, takes back the miss
	add(3, 23)    // repeat? no: last is still 3 -> repeated
	add(7, 300)   // 4,5,6 missing; freeze of 333 ms
	add(7, 33)    // repeated
	add(9000, 33) // reset
	add(9001, 33)
	s.AddInvalid(ms(at + 33))
	r := s.Report()
	want := SequenceReport{Frames: 13, Valid: 12, Invalid: 1, Missing: 3, Reordered: 1, Repeated: 2, Resets: 1, Freezes: 1, Last: 9001}
	if r.Frames != want.Frames || r.Valid != want.Valid || r.Invalid != want.Invalid || r.Missing != want.Missing ||
		r.Reordered != want.Reordered || r.Repeated != want.Repeated || r.Resets != want.Resets || r.Freezes != want.Freezes || r.Last != want.Last {
		t.Fatalf("report %+v, want %+v", r, want)
	}
	if r.MaxFreeze != ms(333) {
		t.Fatalf("max freeze %v", r.MaxFreeze)
	}
	if r.Loss <= 0 || r.Loss >= 0.5 {
		t.Fatalf("loss %v", r.Loss)
	}
}

// pageTone is common.js's audio: 0.25 * 440 Hz plus 0.5 * 1 kHz during the
// first 50 ms of every second, shifted by off seconds.
func pageTone(rate int, secs, off float64) []float32 {
	n := int(secs * float64(rate))
	pcm := make([]float32, n)
	for i := range pcm {
		t := float64(i) / float64(rate)
		v := 0.25 * math.Sin(2*math.Pi*440*t+0.3)
		ph := t - off
		if ph >= 0 && ph-math.Floor(ph) < 0.05 {
			v += 0.5 * math.Sin(2*math.Pi*1000*t)
		}
		pcm[i] = float32(v)
	}
	return pcm
}

// fakeTone is internal/rtctest/fake's audio: the burst replaces the tone.
func fakeTone(rate int, secs float64) []float32 {
	n := int(secs * float64(rate))
	pcm := make([]float32, n)
	for i := range pcm {
		t := float64(i) / float64(rate)
		if i%rate < rate/20 {
			pcm[i] = float32(0.25 * math.Sin(2*math.Pi*1000*t))
		} else {
			pcm[i] = float32(0.25 * math.Sin(2*math.Pi*440*t))
		}
	}
	return pcm
}

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

func TestTonePage(t *testing.T) {
	rep, err := AnalyzeTone(pageTone(48000, 3.5, 0.3), 48000, ToneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !near(rep.DominantHz, 440, 0.5) || !near(rep.ToneLevel, 0.25, 0.01) {
		t.Fatalf("tone %v Hz level %v", rep.DominantHz, rep.ToneLevel)
	}
	if len(rep.BurstOnsets) != 4 {
		t.Fatalf("onsets %v", rep.BurstOnsets)
	}
	for i, o := range rep.BurstOnsets {
		if !near(o, 0.3+float64(i), 0.0015) || !near(rep.BurstDurations[i], 0.05, 0.003) {
			t.Fatalf("burst %d at %v len %v", i, o, rep.BurstDurations[i])
		}
	}
	if !near(rep.BurstPeriod, 1, 0.002) || !near(rep.BurstLevel, 0.5, 0.03) {
		t.Fatalf("period %v level %v", rep.BurstPeriod, rep.BurstLevel)
	}
	if rep.Glitches != 0 {
		t.Fatalf("glitches %d at %v", rep.Glitches, rep.GlitchTimes)
	}
}

func TestToneFake(t *testing.T) {
	rep, err := AnalyzeTone(fakeTone(44100, 3.2), 44100, ToneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !near(rep.DominantHz, 440, 0.5) {
		t.Fatalf("tone %v", rep.DominantHz)
	}
	// The burst at 0 runs from the first sample: no onset for it.
	if len(rep.BurstOnsets) != 3 {
		t.Fatalf("onsets %v", rep.BurstOnsets)
	}
	for i, o := range rep.BurstOnsets {
		if !near(o, float64(i+1), 0.0015) {
			t.Fatalf("onset %d = %v", i, o)
		}
	}
	if rep.Glitches != 0 {
		t.Fatalf("glitches %d at %v", rep.Glitches, rep.GlitchTimes)
	}
}

func TestToneGlitches(t *testing.T) {
	pcm := pageTone(48000, 3.5, 0.3)
	// Drop 30 samples at 1.7 s, insert 10 ms of silence at 2.6 s.
	cut := int(1.7 * 48000)
	pcm = append(pcm[:cut:cut], pcm[cut+30:]...)
	ins := int(2.6 * 48000)
	out := append([]float32(nil), pcm[:ins]...)
	out = append(out, make([]float32, 480)...)
	out = append(out, pcm[ins:]...)
	rep, err := AnalyzeTone(out, 48000, ToneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Glitches != 2 {
		t.Fatalf("glitches %d at %v", rep.Glitches, rep.GlitchTimes)
	}
	if !near(rep.GlitchTimes[0], 1.7, 0.03) || !near(rep.GlitchTimes[1], 2.6, 0.03) {
		t.Fatalf("glitch times %v", rep.GlitchTimes)
	}
}

func TestToneEdges(t *testing.T) {
	if _, err := AnalyzeTone(nil, 100, ToneOptions{}); err != ErrRate {
		t.Fatalf("rate error %v", err)
	}
	rep, _ := AnalyzeTone(make([]float32, 48000), 48000, ToneOptions{})
	if !rep.Silent {
		t.Fatal("silence not detected")
	}
	bad := pageTone(16000, 1.2, 0.1)
	for i := range bad {
		if i%97 == 0 {
			bad[i] = float32(math.NaN())
		}
		if i%101 == 0 {
			bad[i] = float32(math.Inf(1))
		}
	}
	if _, err := AnalyzeTone(bad, 16000, ToneOptions{ToneHz: math.NaN(), BurstHz: -1}); err != nil {
		t.Fatal(err)
	}
	if a := Goertzel(pageTone(48000, 0.5, 10), 48000, 440); !near(a, 0.25, 0.01) {
		t.Fatalf("goertzel %v", a)
	}
	if hz, _ := DominantFrequency(pageTone(48000, 4096.0/48000, 10), 48000); !near(hz, 440, 2) {
		t.Fatalf("short dominant %v", hz)
	}
	d := MatchOnsets([]float64{0.3, 1.3, 2.3, math.NaN()}, []float64{0.1, 0.38, 1.38, 2.39, 5}, 1)
	if len(d) != 3 || !near(d[0], 0.08, 1e-9) || !near(d[2], 0.09, 1e-9) {
		t.Fatalf("delays %v", d)
	}
}

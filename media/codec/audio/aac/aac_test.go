package aac

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// bitWriter builds test bitstreams MSB first.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) put(v uint32, bits int) {
	for i := bits - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 0x80 >> uint(w.n%8)
		}
		w.n++
	}
}

func readTestdata(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseConfig(t *testing.T) {
	var bc bitWriter // LC 22050 mono + 0x2b7 SBR 44100 + 0x548 PS
	bc.put(2, 5)
	bc.put(7, 4)
	bc.put(1, 4)
	bc.put(0, 3)
	bc.put(0x2b7, 11)
	bc.put(5, 5)
	bc.put(1, 1)
	bc.put(4, 4)
	bc.put(0x548, 11)
	bc.put(1, 1)

	var aot5, aot29 bitWriter // explicit hierarchical signalling
	for _, w := range []*bitWriter{&aot5, &aot29} {
		ch := uint32(2)
		if w == &aot29 {
			w.put(29, 5)
			ch = 1
		} else {
			w.put(5, 5)
		}
		w.put(7, 4)
		w.put(ch, 4)
		w.put(4, 4)
		w.put(2, 5)
		w.put(0, 3)
	}

	var pce bitWriter // chcfg 0 + PCE describing 5.1
	pce.put(2, 5)
	pce.put(3, 4)
	pce.put(0, 4)
	pce.put(0, 3)
	pce.put(4, 4) // element_instance_tag
	pce.put(1, 2) // object type LC
	pce.put(3, 4) // 48000
	pce.put(2, 4) // front
	pce.put(0, 4) // side
	pce.put(1, 4) // back
	pce.put(1, 2) // lfe
	pce.put(0, 3) // assoc data
	pce.put(0, 4) // cc
	pce.put(0, 3) // mixdowns
	pce.put(0, 1) // front: SCE 0
	pce.put(0, 4)
	pce.put(1, 1) // front: CPE 0
	pce.put(0, 4)
	pce.put(1, 1) // back: CPE 1
	pce.put(1, 4)
	pce.put(0, 4) // lfe 0
	for pce.n%8 != 0 {
		pce.put(0, 1)
	}
	pce.put(0, 8) // comment

	for _, tc := range []struct {
		name               string
		asc                []byte
		rate, ch, sbr, ps  int
		ext, frame, layout int
	}{
		{"lc", []byte{0x12, 0x10}, 44100, 2, -1, -1, 0, 1024, int(audio.LayoutStereo)},
		{"aot5", aot5.b, 22050, 2, 1, -1, 44100, 1024, int(audio.LayoutStereo)},
		{"aot29", aot29.b, 22050, 1, 1, 1, 44100, 1024, int(audio.LayoutMono)},
		{"sync ext", bc.b, 22050, 1, 1, 1, 44100, 1024, int(audio.LayoutMono)},
		{"960", []byte{0x11, 0x94}, 48000, 2, -1, -1, 0, 960, int(audio.LayoutStereo)},
		{"pce", pce.b, 48000, 6, -1, -1, 0, 1024, int(audio.Layout5_1Back)},
	} {
		c, err := ParseConfig(tc.asc)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		lay, err := c.layout()
		if err != nil {
			t.Errorf("%s: layout: %v", tc.name, err)
			continue
		}
		if c.SampleRate != tc.rate || lay.channels != tc.ch || c.SBR != tc.sbr || c.PS != tc.ps ||
			c.ExtSampleRate != tc.ext || c.FrameLength != tc.frame || int(lay.layout) != tc.layout {
			t.Errorf("%s: got %v channels %d layout %#x", tc.name, c, lay.channels, lay.layout)
		}
	}
	for _, bad := range [][]byte{nil, {0x12}, {0x0a, 0x10}, {0x17, 0x90}, {0xf8, 0, 0, 0}, {0x2b, 0x92}} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("%x: no error", bad)
		}
	}
}

func TestLayouts(t *testing.T) {
	want := map[int]struct {
		ch  int
		lay audio.Layout
	}{
		1: {1, audio.LayoutMono}, 2: {2, audio.LayoutStereo}, 3: {3, audio.LayoutSurround},
		4: {4, audio.LayoutSurround | audio.BackCenter},
		5: {5, audio.LayoutSurround | audio.BackLeft | audio.BackRight},
		6: {6, audio.Layout5_1Back}, 7: {8, audio.Layout7_1},
	}
	for cfg, w := range want {
		c := &Config{ObjectType: AOTLC, SampleRate: 48000, ChannelConfig: cfg, FrameLength: 1024}
		lay, err := c.layout()
		if err != nil {
			t.Fatalf("config %d: %v", cfg, err)
		}
		if lay.channels != w.ch || lay.layout != w.lay {
			t.Errorf("config %d: %d channels layout %#x, want %d %#x", cfg, lay.channels, lay.layout, w.ch, w.lay)
		}
	}
}

// Reference samples from FFmpeg's decode of the testdata files.
var testdataRefs = []struct {
	name   string
	rate   int
	ch     int
	frames int
	pts    []int
	vals   [][]float32
}{
	{"sine_44k_st.aac", 44100, 2, 23552, []int{2653, 10615, 21231},
		[][]float32{{0.478548, 0.3084472}, {-0.4568446, -0.0424554}, {-0.3222381, 0.1981621}}},
	{"sine_8k_mono.aac", 8000, 1, 5120, []int{605, 1817, 4847},
		[][]float32{{0.0068779}, {-0.5266289}, {0.3726538}}},
	{"sine_48k_51.aac", 48000, 6, 16384, []int{1857, 9287},
		[][]float32{{0.0600726, 0.2923411, -0.1011675, -0.2221917, -0.2682293, 0.1851927},
			{0.1650292, -0.1794788, -0.259578, -0.1864562, 0.2447087, 0.3145229}}},
	{"sine_48k_3ch_pce.aac", 48000, 3, 16384, []int{1857, 14859},
		[][]float32{{0.0681813, 0.2688712, -0.2222216}, {-0.2332913, 0.140056, 0.1589685}}},
}

func TestDecodeTestdata(t *testing.T) {
	for _, tc := range testdataRefs {
		data := readTestdata(t, tc.name)
		pcm, rate, ch, _ := decodeADTSFile(t, data)
		if rate != tc.rate || ch != tc.ch || len(pcm) != tc.frames*tc.ch {
			t.Errorf("%s: %d Hz %d ch %d frames", tc.name, rate, ch, len(pcm)/max(ch, 1))
			continue
		}
		for i, p := range tc.pts {
			for c, v := range tc.vals[i] {
				if got := pcm[p*ch+c]; math.Abs(float64(got-v)) > 2e-5 {
					t.Errorf("%s: sample %d ch %d = %v, want %v", tc.name, p, c, got, v)
				}
			}
		}
	}
}

// TestRawWithASC feeds header-less raw_data_blocks with the equivalent
// AudioSpecificConfig, and ADTS frames to a configured decoder.
func TestRawWithASC(t *testing.T) {
	data := readTestdata(t, "sine_44k_st.aac")
	ref, _, _, _ := decodeADTSFile(t, data)
	frames := splitADTS(data)
	var h ADTSHeader
	if err := h.Parse(frames[0]); err != nil {
		t.Fatal(err)
	}
	for _, strip := range []bool{true, false} {
		d := NewDecoder()
		if err := d.Configure(h.AudioSpecificConfig(), 44100, 2); err != nil {
			t.Fatal(err)
		}
		var pcm []float32
		for i, f := range frames {
			var fh ADTSHeader
			fh.Parse(f)
			if strip {
				f = f[fh.HeaderLength:]
			}
			b, err := d.Decode(media.Sample{Data: f, PTS: time.Duration(i) * 1024 * time.Second / 44100})
			if err != nil {
				t.Fatal(err)
			}
			if b != nil {
				if b.Layout != audio.LayoutStereo {
					t.Fatalf("layout %#x", b.Layout)
				}
				pcm = append(pcm, b.Data...)
			}
		}
		if len(pcm) != len(ref) {
			t.Fatalf("strip=%v: %d samples, want %d", strip, len(pcm), len(ref))
		}
		for i := range pcm {
			if pcm[i] != ref[i] {
				t.Fatalf("strip=%v: sample %d differs", strip, i)
			}
		}
	}
}

// TestTrimming checks codec delay, discard padding and PTS adjustment.
func TestTrimming(t *testing.T) {
	data := readTestdata(t, "sine_44k_st.aac")
	frames := splitADTS(data)
	d := NewDecoder()
	d.Configure(nil, 0, 0)
	d.SetCodecDelay(2048 * time.Second / 44100)
	total := 0
	for i, f := range frames {
		s := media.Sample{Data: f, PTS: time.Duration(i) * 1024 * time.Second / 44100}
		if i == len(frames)-1 {
			s.DiscardPadding = 1000 * time.Second / 44100
		}
		b, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if b != nil {
				t.Fatalf("frame %d: output during codec delay", i)
			}
			continue
		}
		if b == nil {
			t.Fatalf("frame %d: no output", i)
		}
		if i == 2 && b.PTS != s.PTS {
			t.Errorf("PTS %v, want %v", b.PTS, s.PTS)
		}
		total += b.Frames()
	}
	if want := (len(frames)-2)*1024 - 1000; total != want {
		t.Errorf("%d frames, want %d", total, want)
	}
}

// TestCorrupt feeds damaged frames: errors, no panics, and the decoder
// keeps working afterwards.
func TestCorrupt(t *testing.T) {
	data := readTestdata(t, "sine_48k_51.aac")
	frames := splitADTS(data)
	rng := rand.New(rand.NewSource(1))
	d := NewDecoder()
	d.noGuard = true
	d.Configure(nil, 0, 0)
	for i, f := range frames {
		g := append([]byte(nil), f...)
		if i%2 == 1 {
			for k := 0; k < 8; k++ {
				p := 7 + rng.Intn(len(g)-7)
				g[p] ^= byte(1 << rng.Intn(8))
			}
		}
		if i%5 == 3 {
			g = g[:len(g)/2]
		}
		d.Decode(media.Sample{Data: g})
	}
	d.Flush()
	ok := 0
	for _, f := range frames {
		if b, err := d.Decode(media.Sample{Data: f}); err == nil && b != nil {
			ok++
		}
	}
	if ok != len(frames) {
		t.Errorf("%d of %d frames decoded after corruption", ok, len(frames))
	}
	if _, err := d.Decode(media.Sample{Data: frames[0][:20]}); err == nil {
		t.Error("truncated frame: no error")
	}
}

func TestNotConfigured(t *testing.T) {
	d := NewDecoder()
	d.Configure(nil, 0, 0)
	if _, err := d.Decode(media.Sample{Data: []byte{1, 2, 3}}); err == nil {
		t.Error("raw data without config: no error")
	}
}

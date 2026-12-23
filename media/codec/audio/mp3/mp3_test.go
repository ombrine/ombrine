package mp3_test

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/mp3"
	mp3c "browser/media/container/mp3"
)

// The testdata files were encoded (LAME via FFmpeg, and FFmpeg's mp2
// encoder) from sine: channel 0 is 0.5*sin(2*pi*1000*t), channel 1
// 0.25*sin(2*pi*2500*t), 16-bit, 0.5 s (the mp2 file 0.3 s).
func sine(n, rate, ch int) []float32 {
	out := make([]float32, n*ch)
	for i := 0; i < n; i++ {
		for c := 0; c < ch; c++ {
			f, a := 1000.0, 0.5
			if c == 1 {
				f, a = 2500, 0.25
			}
			out[i*ch+c] = float32(math.Round(a*math.Sin(2*math.Pi*f*float64(i)/float64(rate))*32767) / 32768)
		}
	}
	return out
}

func testdata(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// snr in dB of got against want, from sample skip on, at lag (got is
// delayed by lag samples per channel), after removing the best-fit gain
// (the encoders used scale the signal slightly, by about 0.95). It also
// returns that gain.
func snr(got, want []float32, ch, lag, skip int) (db, gain float64) {
	var gw, ww float64
	for i := skip * ch; i < len(want); i++ {
		if j := i + lag*ch; j >= 0 && j < len(got) {
			gw += float64(got[j]) * float64(want[i])
			ww += float64(want[i]) * float64(want[i])
		}
	}
	if ww == 0 {
		return 0, 0
	}
	gain = gw / ww
	var sig, noise float64
	for i := skip * ch; i < len(want); i++ {
		if j := i + lag*ch; j >= 0 && j < len(got) {
			w := gain * float64(want[i])
			d := float64(got[j]) - w
			sig += w * w
			noise += d * d
		}
	}
	return 10 * math.Log10(sig/max(noise, 1e-30)), gain
}

// TestGaplessSine decodes LAME streams with the container's gapless
// information: the output must have exactly the source length and be
// time-aligned with the source (no lag search).
func TestGaplessSine(t *testing.T) {
	for _, c := range []struct {
		file        string
		n, rate, ch int
		minSNR      float64
		wantVersion int
	}{
		{"sine_44k_st.mp3", 22050, 44100, 2, 40, 1},
		{"sine_22k_mono.mp3", 11025, 22050, 1, 30, 2},
		{"sine_8k_mono.mp3", 8000, 8000, 1, 20, 25},
	} {
		t.Run(c.file, func(t *testing.T) {
			data := testdata(t, c.file)
			got, rate, ch := decodeFile(t, data, true)
			if rate != c.rate || ch != c.ch {
				t.Fatalf("%d Hz %d ch", rate, ch)
			}
			if len(got) != c.n*c.ch {
				t.Errorf("gapless length %d, want %d", len(got)/c.ch, c.n)
			}
			want := sine(c.n, c.rate, c.ch)
			s, g := snr(got, want, c.ch, 0, 0)
			t.Logf("%s: SNR %.1f dB, gain %.3f", c.file, s, g)
			if g < 0.9 || g > 1.05 {
				t.Errorf("gain %.3f", g)
			}
			// No lag search: a misalignment by one sample would cost
			// more than 10 dB at these frequencies.
			if s < c.minSNR {
				t.Errorf("SNR %.1f dB < %.0f", s, c.minSNR)
			}
			h, ok := mp3.ParseHeader(data[firstSync(data):])
			if !ok || h.Version != c.wantVersion || h.Layer != 3 {
				t.Errorf("header %+v", h)
			}
		})
	}
}

func firstSync(b []byte) int {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == 0xFF && b[i+1]&0xE0 == 0xE0 {
			if _, ok := mp3.ParseHeader(b[i:]); ok {
				return i
			}
		}
	}
	return 0
}

func TestLayer2Sine(t *testing.T) {
	data := testdata(t, "sine_44k_st.mp2")
	got, rate, ch := decodeFile(t, data, false)
	if rate != 44100 || ch != 2 {
		t.Fatalf("%d Hz %d ch", rate, ch)
	}
	want := sine(13230, 44100, 2)
	best, lag := -100.0, 0
	for l := 0; l < 1200; l++ {
		if s, _ := snr(got, want[:2*4000], 2, l, 0); s > best {
			best, lag = s, l
		}
	}
	t.Logf("layer II: SNR %.1f dB at lag %d", best, lag)
	// FFmpeg's mp2 encoder is coarse (about 20 dB here); bit-accuracy is
	// checked against FFmpeg's decoder by TestVectors. The lag must be
	// the 481-sample Layer II codec delay.
	if best < 18 || lag != 481 {
		t.Errorf("SNR %.1f dB", best)
	}
}

func TestHeaders(t *testing.T) {
	for _, c := range []struct {
		hdr  [4]byte
		want mp3.Header
		ok   bool
	}{
		{[4]byte{0xFF, 0xFB, 0x90, 0x64}, mp3.Header{Version: 1, Layer: 3, Bitrate: 128000, SampleRate: 44100, Channels: 2, Mode: 1, ModeExt: 2, FrameSize: 417, Samples: 1152}, true},
		{[4]byte{0xFF, 0xFB, 0x92, 0x64}, mp3.Header{Version: 1, Layer: 3, Bitrate: 128000, SampleRate: 44100, Channels: 2, Mode: 1, ModeExt: 2, Padding: true, FrameSize: 418, Samples: 1152}, true},
		{[4]byte{0xFF, 0xF3, 0x40, 0xC4}, mp3.Header{Version: 2, Layer: 3, Bitrate: 32000, SampleRate: 22050, Channels: 1, Mode: 3, FrameSize: 104, Samples: 576}, true},
		{[4]byte{0xFF, 0xE3, 0x18, 0xC4}, mp3.Header{Version: 25, Layer: 3, Bitrate: 8000, SampleRate: 8000, Channels: 1, Mode: 3, FrameSize: 72, Samples: 576}, true},
		{[4]byte{0xFF, 0xFD, 0x94, 0x04}, mp3.Header{Version: 1, Layer: 2, Bitrate: 160000, SampleRate: 48000, Channels: 2, FrameSize: 480, Samples: 1152}, true},
		{[4]byte{0xFF, 0xFE, 0x90, 0x00}, mp3.Header{Version: 1, Layer: 1, Bitrate: 288000, SampleRate: 44100, Channels: 2, CRC: true, FrameSize: 312, Samples: 384}, true},
		{[4]byte{0xFF, 0xFB, 0xF0, 0x64}, mp3.Header{}, false}, // bitrate 15
		{[4]byte{0xFF, 0xFB, 0x9C, 0x64}, mp3.Header{}, false}, // rate 3
		{[4]byte{0xFF, 0xF9, 0x90, 0x64}, mp3.Header{}, false}, // layer 0
		{[4]byte{0xFF, 0xEB, 0x90, 0x64}, mp3.Header{}, false}, // version 01 reserved
		{[4]byte{0xFE, 0xFB, 0x90, 0x64}, mp3.Header{}, false},
	} {
		h, ok := mp3.ParseHeader(c.hdr[:])
		if ok != c.ok || (ok && h != c.want) {
			t.Errorf("%x: %+v %v, want %+v", c.hdr, h, ok, c.want)
		}
	}
	if _, ok := mp3.ParseHeader([]byte{0xFF, 0xFB}); ok {
		t.Error("short header accepted")
	}
}

func TestCorruptAndRecovery(t *testing.T) {
	data := testdata(t, "sine_44k_st.mp3")
	dmx, err := mp3c.Open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	var smp []media.Sample
	for {
		s, err := dmx.ReadSample()
		if err != nil {
			break
		}
		smp = append(smp, s)
	}
	dec := mp3.NewDecoder()
	dec.Configure(nil, 44100, 2)
	// Random damage must never panic; errors must wrap ErrCorrupt.
	x := uint32(1)
	for round := 0; round < 200; round++ {
		s := smp[round%len(smp)]
		b := append([]byte(nil), s.Data...)
		for k := 0; k < 1+round%8; k++ {
			x = x*1664525 + 1013904223
			b[4+int(x>>8)%(len(b)-4)] ^= byte(x >> 24)
		}
		if round%5 == 0 {
			b = b[:int(x>>4)%len(b)]
		}
		if out, err := dec.Decode(media.Sample{Data: b}); err != nil {
			if !errors.Is(err, audio.ErrCorrupt) {
				t.Fatalf("error %v does not wrap ErrCorrupt", err)
			}
		} else if out != nil {
			for _, v := range out.Data {
				if v != v {
					t.Fatal("NaN output")
				}
			}
		}
	}
	// Recovery: after a Flush the clean stream decodes as before.
	dec.Flush()
	ref := mp3.NewDecoder()
	ref.Configure(nil, 44100, 2)
	for _, s := range smp {
		a, err1 := dec.Decode(s)
		b, err2 := ref.Decode(s)
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		if len(a.Data) != len(b.Data) {
			t.Fatal("length mismatch after recovery")
		}
		for i := range a.Data {
			if a.Data[i] != b.Data[i] {
				t.Fatalf("output differs after Flush at %d", i)
			}
		}
	}
	if _, err := mp3.NewDecoder().Decode(smp[0]); !errors.Is(err, audio.ErrNotConfigured) {
		t.Errorf("unconfigured: %v", err)
	}
	if _, err := dec.Decode(media.Sample{Data: []byte{0, 1, 2, 3, 4}}); !errors.Is(err, audio.ErrCorrupt) {
		t.Errorf("garbage: %v", err)
	}
}

func TestChannelPolicy(t *testing.T) {
	mono := testdata(t, "sine_22k_mono.mp3")
	dmx, _ := mp3c.Open(memSource(mono))
	s, _ := dmx.ReadSample()
	dec := mp3.NewDecoder()
	dec.Configure(nil, 0, 2) // container said stereo: upmix
	b, err := dec.Decode(s)
	if err != nil || b.Channels != 2 || b.Frames() != 576 {
		t.Fatalf("upmix: %v %+v", err, b)
	}
	for i := 0; i < b.Frames(); i++ {
		if b.Data[2*i] != b.Data[2*i+1] {
			t.Fatal("upmixed channels differ")
		}
	}
	if b.PTS != s.PTS {
		t.Errorf("PTS %v != %v", b.PTS, s.PTS)
	}
}

func TestSilenceAfterSeekFrame(t *testing.T) {
	// A frame decoded without its reservoir (as after a seek) yields a
	// full-length buffer.
	data := testdata(t, "sine_44k_st.mp3")
	dmx, _ := mp3c.Open(memSource(data))
	var last media.Sample
	for i := 0; i < 8; i++ {
		last, _ = dmx.ReadSample()
	}
	dec := mp3.NewDecoder()
	dec.Configure(nil, 44100, 2)
	pcm, info, err := dec.DecodeFrame(last.Data)
	if err != nil || len(pcm) != 2304 {
		t.Fatalf("%v %d", err, len(pcm))
	}
	t.Logf("frame without reservoir: ok=%v", info.OK)
}

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"sine_44k_st.mp3", "sine_22k_mono.mp3", "sine_8k_mono.mp3", "sine_44k_st.mp2"} {
		data := testdata(f, name)
		dmx, err := mp3c.Open(memSource(data))
		if err != nil {
			f.Fatal(err)
		}
		var frames []byte
		for i := 0; i < 6; i++ {
			s, err := dmx.ReadSample()
			if err != nil {
				break
			}
			if i >= 3 {
				frames = append(frames, s.Data...)
			}
			f.Add(s.Data)
		}
		f.Add(frames)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		dec := mp3.NewDecoder()
		dec.Configure(nil, 0, 0)
		// The input as one frame, then split into frames by header.
		if _, err := dec.Decode(media.Sample{Data: b}); guardHit(err) {
			t.Fatal(err)
		}
		for p := 0; p+4 <= len(b); {
			h, ok := mp3.ParseHeader(b[p:])
			n := h.FrameSize
			if !ok || n == 0 {
				p++
				continue
			}
			out, err := dec.Decode(media.Sample{Data: b[p:min(len(b), p+n)], DiscardPadding: time.Millisecond})
			if guardHit(err) {
				t.Fatal(err)
			}
			if err == nil && out != nil && (out.Channels < 1 || out.Channels > 2 || len(out.Data)%out.Channels != 0) {
				t.Fatalf("bad buffer %+v", out)
			}
			p += n
		}
	})
}

// guardHit reports whether err came from audio.Guard recovering a panic:
// the fuzzers treat that as a crash.
func guardHit(err error) bool {
	return err != nil && strings.Contains(err.Error(), "internal error")
}

// BenchmarkDecode decodes 128 kbit/s stereo 44.1 kHz (the 8 s LAME vector
// when BROWSERGO_AUDIO_VECTORS is set, else the 0.5 s testdata file).
func BenchmarkDecode(b *testing.B) {
	data := []byte(nil)
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		data, _ = os.ReadFile(filepath.Join(dir, "mp3", "cbr128_44k_st.mp3"))
	}
	if data == nil {
		data = testdata(b, "sine_44k_st.mp3")
	}
	dmx, err := mp3c.Open(memSource(data))
	if err != nil {
		b.Fatal(err)
	}
	var smp []media.Sample
	for {
		s, err := dmx.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			b.Fatal(err)
		}
		smp = append(smp, s)
	}
	audioSec := float64(len(smp)*1152) / 44100
	dec := mp3.NewDecoder()
	dec.Configure(nil, 44100, 2)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dec.Flush()
		for _, s := range smp {
			if _, err := dec.Decode(s); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(audioSec*float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

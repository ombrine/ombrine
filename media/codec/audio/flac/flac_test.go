package flac_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/flac"
	flacc "browser/media/container/flac"
)

// testSignal regenerates the integer PCM the testdata files were encoded
// from (FFmpeg's FLAC encoder on pc-side dev scripts):
//
//	flac16_ms.flac:  testSignal(5000, 2, 16), 44.1 kHz, mid/side forced
//	flac24_6ch.flac: testSignal(1100, 6, 24), 48 kHz, 5.1, level 12
func testSignal(n, ch, bits int) []int32 {
	out := make([]int32, n*ch)
	x := uint32(12345)
	amp := int32(1) << uint(bits-3)
	for i := 0; i < n; i++ {
		for c := 0; c < ch; c++ {
			x = x*1664525 + 1013904223
			noise := int32(x>>30) - 2
			p := int32((i*(c+1))%200) - 100
			out[i*ch+c] = p*amp/100 + noise
		}
	}
	return out
}

func readTestdata(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// frames returns the container's samples of a file.
func frames(t testing.TB, data []byte) (media.Track, []media.Sample) {
	dmx, err := flacc.Open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	var out []media.Sample
	for {
		s, err := dmx.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return dmx.Tracks()[0], out
}

func TestTestdataBitExact(t *testing.T) {
	for _, c := range []struct {
		file         string
		n, ch, bits  int
		rate         int
		layout       audio.Layout
		minFrames    int
		channelAssgn bool
	}{
		{"flac16_ms.flac", 5000, 2, 16, 44100, audio.LayoutStereo, 2, true},
		{"flac24_6ch.flac", 1100, 6, 24, 48000, audio.Layout5_1Back, 1, false},
	} {
		t.Run(c.file, func(t *testing.T) {
			data := readTestdata(t, c.file)
			got, ch, bits := decodeInts(t, data)
			if ch != c.ch || bits != c.bits {
				t.Fatalf("%d ch %d bits", ch, bits)
			}
			want := testSignal(c.n, c.ch, c.bits)
			for i := range want {
				want[i] <<= uint(32 - c.bits)
			}
			checkEqual(t, "source", got, want, ch)

			// Float path through the audio.Decoder interface.
			tr, smp := frames(t, data)
			if len(smp) < c.minFrames {
				t.Fatalf("%d frames", len(smp))
			}
			dec := audio.New(media.CodecFLAC)
			if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
				t.Fatal(err)
			}
			var pcm []float32
			for _, s := range smp {
				b, err := dec.Decode(s)
				if err != nil {
					t.Fatal(err)
				}
				if b.SampleRate != c.rate || b.Channels != c.ch || b.LayoutOf() != c.layout {
					t.Fatalf("buffer format %d Hz %d ch layout %#x", b.SampleRate, b.Channels, b.LayoutOf())
				}
				if b.PTS != s.PTS {
					t.Fatalf("PTS %v != %v", b.PTS, s.PTS)
				}
				pcm = append(pcm, b.Data...)
			}
			if len(pcm) != len(want) {
				t.Fatalf("%d float samples", len(pcm))
			}
			for i, v := range pcm {
				if w := float32(float64(want[i]) / (1 << 31)); v != w {
					t.Fatalf("float sample %d = %v, want %v", i, v, w)
				}
			}
		})
	}
}

func TestConfigForms(t *testing.T) {
	data := readTestdata(t, "flac16_ms.flac")
	tr, _ := frames(t, data)
	si := tr.Config
	if len(si) != flac.StreamInfoSize {
		t.Fatalf("track config is %d bytes", len(si))
	}
	block := append([]byte{0x80, 0, 0, 34}, si...)
	forms := map[string][]byte{
		"streaminfo":    si,
		"fLaC+blocks":   append([]byte("fLaC"), block...),
		"blocks":        block,
		"dfLa":          append([]byte{0, 0, 0, 0}, block...),
		"padding first": append(append([]byte("fLaC"), 0x01, 0, 0, 2, 0, 0), block...),
	}
	for name, cfg := range forms {
		got, err := flac.ParseConfig(cfg)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.SampleRate != 44100 || got.Channels != 2 || got.BitsPerSample != 16 || got.TotalSamples != 5000 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	for _, bad := range [][]byte{nil, {1, 2, 3}, []byte("fLaC"), append([]byte{0x80, 0, 0, 40}, si...)} {
		if _, err := flac.ParseConfig(bad); err == nil {
			t.Errorf("config %x accepted", bad)
		}
	}
	// Round trip of the encoder used for synthesized STREAMINFO.
	p, _ := flac.ParseStreamInfo(si)
	if q, _ := flac.ParseStreamInfo(p.Bytes()); q != p {
		t.Errorf("Bytes round trip: %+v != %+v", q, p)
	}
}

func TestCorruptFrames(t *testing.T) {
	tr, smp := frames(t, readTestdata(t, "flac16_ms.flac"))
	dec := flac.NewDecoder()
	if err := dec.Configure(tr.Config, 0, 0); err != nil {
		t.Fatal(err)
	}
	good := smp[1]
	for i := 0; i < len(good.Data); i += 7 {
		bad := append([]byte(nil), good.Data...)
		bad[i] ^= 0x5a
		if _, err := dec.Decode(media.Sample{Data: bad}); err == nil {
			t.Fatalf("flipped byte %d accepted", i)
		} else if !errors.Is(err, audio.ErrCorrupt) {
			t.Fatalf("error %v does not wrap ErrCorrupt", err)
		}
	}
	for _, n := range []int{1, 5, 10, len(good.Data) / 2, len(good.Data) - 1} {
		if _, err := dec.Decode(media.Sample{Data: good.Data[:n]}); err == nil {
			t.Fatalf("truncated frame (%d bytes) accepted", n)
		}
	}
	// Still usable.
	if b, err := dec.Decode(good); err != nil || b == nil {
		t.Fatalf("decoder unusable after errors: %v", err)
	}
	if _, err := flac.NewDecoder().Decode(good); !errors.Is(err, audio.ErrNotConfigured) {
		t.Errorf("unconfigured decode: %v", err)
	}
}

func TestTrimming(t *testing.T) {
	tr, smp := frames(t, readTestdata(t, "flac16_ms.flac"))
	if len(smp) != 2 {
		t.Fatalf("%d frames", len(smp))
	}
	dec := flac.NewDecoder()
	dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
	dec.SetCodecDelay(time.Duration(100) * time.Second / 44100)
	b, err := dec.Decode(smp[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Frames(); got != 4608-100 {
		t.Errorf("first frame after delay: %d frames", got)
	}
	if want := time.Duration(100) * time.Second / 44100; b.PTS < want-time.Microsecond || b.PTS > want+time.Microsecond {
		t.Errorf("PTS after trim %v", b.PTS)
	}
	s := smp[1]
	s.DiscardPadding = time.Duration(50) * time.Second / 44100
	if b, _ = dec.Decode(s); b.Frames() != 392-50 {
		t.Errorf("discard padding: %d frames", b.Frames())
	}
	s.DiscardPadding = time.Hour
	if b, err := dec.Decode(s); b != nil || err != nil {
		t.Errorf("all discarded: %v %v", b, err)
	}
	dec.Flush()
	if b, _ := dec.Decode(smp[0]); b.Frames() != 4608-100 {
		t.Errorf("delay not re-applied after Flush")
	}
}

func FuzzDecodeFrame(f *testing.F) {
	for _, name := range []string{"flac16_ms.flac", "flac24_6ch.flac"} {
		tr, smp := frames(f, readTestdata(f, name))
		for _, s := range smp {
			f.Add(tr.Config, s.Data)
		}
	}
	f.Fuzz(func(t *testing.T, cfg, frame []byte) {
		dec := flac.NewDecoder()
		if dec.Configure(cfg, 44100, 2) != nil {
			dec.Configure(nil, 44100, 2)
		}
		b, err := dec.Decode(media.Sample{Data: frame})
		if guardHit(err) {
			t.Fatal(err)
		}
		if err == nil && b != nil {
			if b.Channels <= 0 || len(b.Data)%b.Channels != 0 {
				t.Fatalf("bad buffer %d ch %d samples", b.Channels, len(b.Data))
			}
		}
		if _, err := dec.Decode(media.Sample{Data: frame, DiscardPadding: time.Second}); guardHit(err) {
			t.Fatal(err)
		}
	})
}

// guardHit reports whether err came from audio.Guard recovering a panic:
// the fuzzers treat that as a crash.
func guardHit(err error) bool {
	return err != nil && strings.Contains(err.Error(), "internal error")
}

// benchFile returns a vector if available, else the testdata file.
func benchData(b *testing.B, vector, fallback string) []byte {
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		if d, err := os.ReadFile(filepath.Join(dir, "flac", vector)); err == nil {
			return d
		}
	}
	return readTestdata(b, fallback)
}

func benchDecode(b *testing.B, data []byte) {
	tr, smp := frames(b, data)
	dec := flac.NewDecoder()
	dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
	var samples int
	for _, s := range smp {
		f, err := dec.DecodeFrame(s.Data)
		if err != nil {
			b.Fatal(err)
		}
		samples += f.Header.BlockSize
	}
	audioSec := float64(samples) / float64(tr.SampleRate)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, s := range smp {
			if _, err := dec.Decode(s); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(audioSec*float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

// BenchmarkDecode16 decodes 16-bit stereo 44.1 kHz (FFmpeg level 5).
func BenchmarkDecode16(b *testing.B) {
	benchDecode(b, benchData(b, "l5_44k_16.flac", "flac16_ms.flac"))
}

// BenchmarkDecode24 decodes 24-bit stereo 96 kHz (FFmpeg level 8).
func BenchmarkDecode24(b *testing.B) {
	benchDecode(b, benchData(b, "l8_96k_24.flac", "flac24_6ch.flac"))
}

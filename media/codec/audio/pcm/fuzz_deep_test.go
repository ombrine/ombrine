package pcm

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// FuzzPCMDeep tests structure-aware Format configs across all 14 encodings,
// Format.Encode/ParseConfig round-trip, Convert vs Decode differential check,
// extreme CodecDelay and DiscardPadding values (testing int64 overflow),
// finite output on hostile NaN/Inf/extreme float bits, and bounded allocations.
func FuzzPCMDeep(f *testing.F) {
	f.Add(uint8(S16LE), uint8(2), uint32(0), uint32(44100), int64(0), int64(time.Hour), []byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(uint8(F32LE), uint8(2), uint32(audio.LayoutStereo), uint32(48000), int64(0), int64(time.Millisecond), []byte{0, 0, 0xc0, 0x7f, 0, 0, 0x80, 0x7f, 0, 0, 0x80, 0xff, 0xff, 0xff, 0x7f, 0x7f})
	f.Add(uint8(F64BE), uint8(1), uint32(audio.LayoutMono), uint32(96000), int64(time.Millisecond), int64(time.Millisecond), []byte{0x7f, 0xf8, 0, 0, 0, 0, 0, 0, 0x7f, 0xf0, 0, 0, 0, 0, 0, 0})
	f.Add(uint8(S24BE), uint8(6), uint32(audio.Layout5_1), uint32(48000), int64(-100), int64(time.Second), make([]byte, 72))
	f.Add(uint8(ALaw), uint8(1), uint32(0), uint32(8000), int64(time.Millisecond), int64(time.Millisecond), []byte{0, 0x55, 0xaa, 0xff, 0x7f, 0x80})
	f.Add(uint8(MuLaw), uint8(8), uint32(audio.Layout7_1), uint32(768000), int64(0), int64(time.Hour), make([]byte, 64))

	f.Fuzz(func(t *testing.T, enc8, ch8 uint8, layMask uint32, rate32 uint32, delayNS, discardNS int64, data []byte) {
		if len(data) > 65536 {
			data = data[:65536]
		}
		enc := Encoding(enc8 % byte(encodingCount+2))
		ch := int(ch8 % 12)
		rate := int(rate32 % (media.MaxSampleRate + 1000))
		format := Format{Encoding: enc, Channels: ch, Layout: audio.Layout(layMask)}

		cfg := format.Encode()
		parsed, perr := ParseConfig(cfg)
		if enc > EncodingInvalid && enc < encodingCount && ch <= media.MaxChannels {
			if perr != nil {
				t.Fatalf("ParseConfig(Format.Encode()) failed for valid %+v: %v", format, perr)
			}
			if parsed != format {
				t.Fatalf("round-trip mismatch: got %+v, want %+v", parsed, format)
			}
		}

		// Also test arbitrary raw cfg bytes.
		_, _ = ParseConfig(data)

		t0 := time.Now()
		d := NewDecoder()
		err := d.Configure(cfg, rate, max(1, ch))
		if err != nil {
			// Also try nil config (default S16LE) with fuzzed rate/ch.
			if d.Configure(nil, rate, ch) != nil {
				return
			}
		}

		// Differential check: untrimmed Decode must match Convert.
		f0 := d.Format()
		bps := f0.Encoding.BytesPerSample()
		frames := len(data) / (bps * f0.Channels)
		b0, err0 := d.Decode(media.Sample{Data: data})
		if err0 != nil && strings.Contains(err0.Error(), "internal error") {
			t.Fatalf("Guard recovered panic: %v", err0)
		}
		if frames > 0 {
			if err0 != nil || b0 == nil {
				t.Fatalf("Decode failed on %d valid frames (%v): %v", frames, f0, err0)
			}
			ref := make([]float32, frames*f0.Channels)
			Convert(ref, data[:frames*f0.Channels*bps], f0.Encoding)
			if len(b0.Data) != len(ref) {
				t.Fatalf("len(b0.Data)=%d != %d", len(b0.Data), len(ref))
			}
			for i, v := range b0.Data {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite output %v at %d (enc=%v)", v, i, f0.Encoding)
				}
				if v != ref[i] {
					t.Fatalf("Decode[%d]=%v != Convert[%d]=%v", i, v, i, ref[i])
				}
			}
		}

		// Now exercise SetCodecDelay, DiscardPadding (including huge values), Flush.
		d.SetCodecDelay(time.Duration(delayNS))
		for pass := 0; pass < 2; pass++ {
			b, err := d.Decode(media.Sample{
				PTS:            time.Second,
				Data:           data,
				DiscardPadding: time.Duration(discardNS),
			})
			if err != nil && strings.Contains(err.Error(), "internal error") {
				t.Fatalf("Guard recovered panic with delay=%d discard=%d: %v", delayNS, discardNS, err)
			}
			if err == nil && b != nil {
				if b.Channels != f0.Channels || b.SampleRate <= 0 || len(b.Data)%b.Channels != 0 {
					t.Fatalf("invalid buffer: %+v", b)
				}
				if b.Frames() > frames {
					t.Fatalf("trimmed frames %d > raw frames %d", b.Frames(), frames)
				}
				for i, v := range b.Data {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite trimmed sample %v at %d", v, i)
					}
				}
			}
			d.Flush()
		}
		d.Close()

		if elapsed := time.Since(t0); elapsed > 2*time.Second {
			t.Fatalf("PCM decode took %v on %d bytes", elapsed, len(data))
		}
		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap live alloc: %d MB on %d bytes", ms.Alloc>>20, len(data))
			}
		}
	})
}

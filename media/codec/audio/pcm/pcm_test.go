package pcm

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func TestConvert(t *testing.T) {
	f32be := make([]byte, 4)
	binary.BigEndian.PutUint32(f32be, math.Float32bits(-0.75))
	f64be := make([]byte, 8)
	binary.BigEndian.PutUint64(f64be, math.Float64bits(0.375))
	for _, c := range []struct {
		e    Encoding
		in   []byte
		want []float32
	}{
		{U8, []byte{0, 128, 192}, []float32{-1, 0, 0.5}},
		{S8, []byte{0x80, 0, 0x40}, []float32{-1, 0, 0.5}},
		{S16LE, []byte{0x00, 0x80, 0x00, 0x40}, []float32{-1, 0.5}},
		{S16BE, []byte{0x80, 0x00, 0xC0, 0x00}, []float32{-1, -0.5}},
		{S24LE, []byte{0, 0, 0x80, 0, 0, 0x40}, []float32{-1, 0.5}},
		{S24BE, []byte{0x80, 0, 0, 0x20, 0, 0}, []float32{-1, 0.25}},
		{S32LE, []byte{0, 0, 0, 0x80, 0, 0, 0, 0x40}, []float32{-1, 0.5}},
		{S32BE, []byte{0x80, 0, 0, 0, 0x40, 0, 0, 0}, []float32{-1, 0.5}},
		{F32LE, []byte{0, 0, 0xC0, 0x7F}, []float32{0}}, // NaN -> 0
		{F32BE, f32be, []float32{-0.75}},
		{F64LE, []byte{0, 0, 0, 0, 0, 0, 0xF0, 0xFF}, []float32{0}}, // -Inf -> 0
		{F64BE, f64be, []float32{0.375}},
		{ALaw, []byte{0xD5, 0x55, 0xAA, 0x2A, 0x80}, []float32{8. / 32768, -8. / 32768, 32256. / 32768, -32256. / 32768, 5504. / 32768}},
		{MuLaw, []byte{0xFF, 0x7F, 0x80, 0x00, 0xEF}, []float32{0, 0, 32124. / 32768, -32124. / 32768, 132. / 32768}},
	} {
		got := make([]float32, len(c.want))
		Convert(got, c.in, c.e)
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%v: sample %d = %v, want %v", c.e, i, got[i], c.want[i])
			}
		}
	}
}

func TestEncodingHelpers(t *testing.T) {
	for _, c := range []struct {
		got, want Encoding
	}{
		{IntEncoding(8, false, true), U8},
		{IntEncoding(8, true, false), S8},
		{IntEncoding(16, false, true), S16BE},
		{IntEncoding(24, false, false), S24LE},
		{IntEncoding(32, false, true), S32BE},
		{IntEncoding(12, false, false), EncodingInvalid},
		{FloatEncoding(32, false), F32LE},
		{FloatEncoding(64, true), F64BE},
		{FloatEncoding(16, false), EncodingInvalid},
	} {
		if c.got != c.want {
			t.Errorf("got %v, want %v", c.got, c.want)
		}
	}
	for e := U8; e < encodingCount; e++ {
		if e.BytesPerSample() <= 0 || e.String() == "invalid" {
			t.Errorf("%d: %d bytes, %q", e, e.BytesPerSample(), e)
		}
	}
}

func TestConfigRoundTrip(t *testing.T) {
	f := Format{Encoding: F64BE, Channels: 6, Layout: audio.Layout5_1}
	b := f.Encode()
	if len(b) != ConfigSize {
		t.Fatalf("%d bytes", len(b))
	}
	g, err := ParseConfig(b)
	if err != nil || g != f {
		t.Fatalf("round trip: %+v %v", g, err)
	}
	for _, bad := range [][]byte{
		nil,
		b[:11],
		append([]byte("PCM\x02"), b[4:]...),
		{'P', 'C', 'M', 1, 0, 2, 0, 0, 0, 0, 0, 0},  // invalid encoding
		{'P', 'C', 'M', 1, 99, 2, 0, 0, 0, 0, 0, 0}, // unknown encoding
		{'P', 'C', 'M', 1, 3, 200, 0, 0, 0, 0, 0, 0},
	} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("%x accepted", bad)
		}
	}
}

func TestDecoder(t *testing.T) {
	d := audio.New(media.CodecPCM)
	if d == nil {
		t.Fatal("not registered")
	}
	if _, err := d.Decode(media.Sample{Data: []byte{1, 2}}); !errors.Is(err, audio.ErrNotConfigured) {
		t.Errorf("unconfigured: %v", err)
	}
	// Empty config = s16le, channels from Configure.
	if err := d.Configure(nil, 8000, 2); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4*800) // 800 stereo frames = 100 ms
	b, err := d.Decode(media.Sample{Data: append(data, 9), PTS: time.Second})
	if err != nil || b.Frames() != 800 || b.Channels != 2 || b.Layout != audio.LayoutStereo || b.PTS != time.Second || b.SampleRate != 8000 {
		t.Fatalf("decode: %v %+v", err, b)
	}
	if _, err := d.Decode(media.Sample{Data: []byte{1, 2, 3}}); !errors.Is(err, audio.ErrCorrupt) {
		t.Errorf("partial frame: %v", err)
	}
	if b, err := d.Decode(media.Sample{}); b != nil || err != nil {
		t.Errorf("empty sample: %v %v", b, err)
	}

	// Codec delay of 25 ms (200 frames) spans two samples, DiscardPadding
	// trims the end, Flush re-arms the delay.
	pd := NewDecoder()
	pd.Configure(Format{Encoding: U8, Channels: 1}.Encode(), 8000, 0)
	pd.SetCodecDelay(25 * time.Millisecond)
	small := make([]byte, 150)
	if b, err := pd.Decode(media.Sample{Data: small}); b != nil || err != nil {
		t.Errorf("fully trimmed: %v %v", b, err)
	}
	b, _ = pd.Decode(media.Sample{Data: small, PTS: 150 * time.Second / 8000})
	if b.Frames() != 100 || b.PTS != 25*time.Millisecond {
		t.Errorf("second sample: %d frames at %v", b.Frames(), b.PTS)
	}
	b, _ = pd.Decode(media.Sample{Data: small, DiscardPadding: 10 * time.Millisecond})
	if b.Frames() != 70 {
		t.Errorf("discard: %d frames", b.Frames())
	}
	pd.Flush()
	if b, _ := pd.Decode(media.Sample{Data: make([]byte, 300)}); b.Frames() != 100 {
		t.Errorf("after Flush: %d frames", b.Frames())
	}

	// Configuration errors.
	for _, c := range []struct {
		cfg      []byte
		rate, ch int
	}{
		{nil, 8000, 0},
		{nil, 0, 2},
		{nil, 8000, 9},
		{[]byte{1, 2, 3}, 8000, 2},
	} {
		if err := NewDecoder().Configure(c.cfg, c.rate, c.ch); !errors.Is(err, audio.ErrUnsupported) {
			t.Errorf("configure %x %d %d: %v", c.cfg, c.rate, c.ch, err)
		}
	}
	// A layout that does not match the channel count falls back.
	ld := NewDecoder()
	ld.Configure(Format{Encoding: S16LE, Channels: 2, Layout: audio.Layout5_1}.Encode(), 8000, 0)
	if b, _ := ld.Decode(media.Sample{Data: make([]byte, 4)}); b.Layout != audio.LayoutStereo {
		t.Errorf("layout %#x", b.Layout)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(Format{Encoding: S24BE, Channels: 3}.Encode(), []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, int64(0))
	f.Add([]byte(nil), []byte{1, 2, 3, 4}, int64(time.Millisecond))
	f.Add(Format{Encoding: F64LE, Channels: 1}.Encode(), make([]byte, 64), int64(time.Second))
	f.Fuzz(func(t *testing.T, cfg, data []byte, discard int64) {
		d := NewDecoder()
		if d.Configure(cfg, 44100, 2) != nil {
			return
		}
		d.SetCodecDelay(time.Duration(discard))
		for i := 0; i < 3; i++ {
			b, err := d.Decode(media.Sample{Data: data, DiscardPadding: time.Duration(discard)})
			if err != nil && strings.Contains(err.Error(), "internal error") {
				t.Fatal(err)
			}
			if err != nil || b == nil {
				continue
			}
			for _, v := range b.Data {
				// Float input may hold any finite value; NaN and Inf
				// must have been replaced.
				if v != v || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite sample %v", v)
				}
			}
			if len(b.Data)%b.Channels != 0 || b.Layout.Count() != b.Channels && b.Layout != 0 {
				t.Fatalf("bad buffer")
			}
		}
	})
}

func BenchmarkDecode(b *testing.B) {
	// 1 s of stereo s16 at 44.1 kHz in 1024-frame packets.
	d := NewDecoder()
	d.Configure(nil, 44100, 2)
	pkt := make([]byte, 4096)
	for i := range pkt {
		pkt[i] = byte(i * 7)
	}
	const packets = 44100 / 1024
	b.SetBytes(packets * 4096)
	for i := 0; i < b.N; i++ {
		for k := 0; k < packets; k++ {
			if _, err := d.Decode(media.Sample{Data: pkt}); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(packets*1024)/44100*float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

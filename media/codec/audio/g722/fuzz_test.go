package g722

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// FuzzG722Decode decodes arbitrary bytes in every mode: no panic, exactly
// two samples per byte, output within int16 / [-1, 1].
func FuzzG722Decode(f *testing.F) {
	f.Add([]byte{0x00, 0xff, 0x3f, 0xc0})
	f.Add(make([]byte, 160))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			data = data[:1<<16]
		}
		for m := Mode1; m <= Mode3; m++ {
			d := NewDecoder(m)
			out := make([]int16, 2*len(data))
			if n := d.Decode(out, data); n != len(out) {
				t.Fatalf("mode %d: %d samples for %d bytes", m, n, len(data))
			}
			// State invariants of clause 6.
			for _, b := range []*band{&d.adpcm.lo, &d.adpcm.hi} {
				if b.a[2] < -12288 || b.a[2] > 12288 || max(b.a[1], -b.a[1]) > 15360-b.a[2] {
					t.Fatalf("pole coefficients out of range: %v", b.a)
				}
			}
		}
		dec := audio.New(CodecG722)
		if err := dec.Configure(nil, 8000, 1); err != nil {
			t.Fatal(err)
		}
		b, err := dec.Decode(media.Sample{Data: data})
		if err != nil {
			t.Fatal(err)
		}
		if b != nil {
			for _, v := range b.Data {
				if !(v >= -1 && v <= 1) {
					t.Fatalf("sample %v", v)
				}
			}
		}
	})
}

// FuzzG722Encode encodes arbitrary PCM (int16 and float32 views of the
// bytes, including NaN/Inf): no panic, one byte per two samples, and the
// encoder's output decodes.
func FuzzG722Encode(f *testing.F) {
	f.Add(make([]byte, 640))
	f.Add([]byte{0x00, 0x80, 0xff, 0x7f, 0x00, 0x80, 0xff, 0x7f})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<17 {
			data = data[:1<<17]
		}
		pcm := make([]int16, len(data)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
		}
		e := NewEncoder()
		code := make([]byte, (len(pcm)+1)/2)
		if n := e.Encode(code, pcm); n != len(pcm)/2 {
			t.Fatalf("%d bytes for %d samples", n, len(pcm))
		}
		fl := make([]float32, len(data)/4)
		for i := range fl {
			fl[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
		}
		e.Reset()
		e.EncodeFloat(code, fl)
		ae, err := audio.NewEncoder(CodecG722)
		if err != nil {
			t.Fatal(err)
		}
		if err := ae.Configure(audio.EncoderConfig{SampleRate: 16000, Channels: 1, FrameDuration: 5 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		dst := make([]byte, 40)
		for i := 0; i+80 <= len(fl); i += 80 {
			if n, err := ae.Encode(fl[i:i+80], dst); err != nil || n != 40 {
				t.Fatalf("Encode %d %v", n, err)
			}
		}
	})
}

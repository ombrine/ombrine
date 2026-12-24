package recorder

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"browser/media/codec/video/h264"
	"browser/media/mstream"
)

// FuzzAudioPath feeds the audio input arbitrary chunks (rates, channel
// counts, lengths, sample values, capture times) and runs the encoder
// stage on the calling goroutine.
func FuzzAudioPath(f *testing.F) {
	f.Add([]byte{0x80, 0xbb, 2, 0, 0x10, 0x00, 1, 2, 3, 4})
	f.Add([]byte{0x44, 0xac, 1, 1, 0x01, 0x00, 0xff, 0xff, 0x7f, 0x7f})
	f.Fuzz(func(t *testing.T, in []byte) {
		if len(in) > 20000 {
			return
		}
		for _, pcm := range []bool{false, true} {
			r := &Recorder{start: time.Now(), cfg: Config{AudioBitrate: 32000}}
			if pcm {
				r.cfg.Format.Audio = "pcm"
			}
			ch := 1 + int(len(in)&1)
			a, err := newAudioIn(r, mstream.NewTrack(&fakeSource{kind: mstream.Audio, ch: ch}), 0)
			if err != nil {
				t.Fatal(err)
			}
			for p := in; len(p) >= 6; {
				rate := int(binary.LittleEndian.Uint16(p)) * 8
				chans := int(p[2] % 12)
				n := int(binary.LittleEndian.Uint16(p[4:]))
				p = p[6:]
				data := make([]float32, n%5000)
				for i := range data {
					if len(p) > 0 {
						switch p[0] {
						case 0xff:
							data[i] = float32(math.NaN())
						case 0xfe:
							data[i] = float32(math.Inf(-1))
						default:
							data[i] = float32(int8(p[0])) / 64
						}
						p = p[1:]
					}
				}
				captured := time.Now().Add(time.Duration(int8(n)) * 100 * time.Millisecond)
				a.OnAudio(&mstream.AudioChunk{Data: data, SampleRate: rate, Channels: chans, Captured: captured})
				if n&3 == 0 {
					if err := a.process(false); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := a.process(true); err != nil {
				t.Fatal(err)
			}
			for _, pk := range a.packetQueue.q {
				if pk.ts < 0 || len(pk.data) == 0 {
					t.Fatalf("bad packet %+v", pk.ts)
				}
			}
			if a.enc != nil {
				a.enc.Close()
			}
		}
	})
}

// FuzzH264Convert checks the Annex B to AVCC conversion on arbitrary
// encoder output.
func FuzzH264Convert(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x0d, 0xd9, 0, 0, 1, 0x68, 0xcb, 0x83, 0, 0, 1, 0x65, 0x88, 0x84})
	f.Add([]byte{0, 0, 1, 9, 0xf0, 0, 0, 1, 0x41, 1, 2})
	f.Fuzz(func(t *testing.T, in []byte) {
		var c h264Converter
		sample, avcC := c.convert(in)
		if sample != nil {
			if _, err := h264.SplitNALs(nil, sample, h264.AVCC4, 4096, 16<<20); err != nil {
				t.Fatalf("converted sample does not parse: %v", err)
			}
		}
		if avcC != nil {
			if len(avcC) < 7 || avcC[0] != 1 {
				t.Fatalf("avcC %x", avcC)
			}
		}
	})
}

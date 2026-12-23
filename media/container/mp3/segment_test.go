package mp3

import (
	"bytes"
	"testing"
	"time"

	"browser/media"
)

type segHandler struct {
	inits   int
	tracks  []media.Track
	samples []media.Sample
}

func (h *segHandler) InitSegment(tr []media.Track, _ time.Duration) error {
	h.inits++
	h.tracks = tr
	return nil
}

func (h *segHandler) Samples(s []media.Sample) error {
	h.samples = append(h.samples, s...)
	return nil
}

func TestSegmentParser(t *testing.T) {
	a := testdata(t, "sine_44k_st.mp3")
	b := testdata(t, "sine_8k_mono.mp3")
	tag := append([]byte("TAG"), make([]byte, 125)...)
	stream := append(append(append(id3v2(40, true), a...), tag...), b...)
	want := len(frames(t, a)) + len(frames(t, b))
	for _, chunk := range []int{1, 7, 100, 4096, len(stream)} {
		p := NewSegmentParser()
		h := &segHandler{}
		for i := 0; i < len(stream); i += chunk {
			if err := p.Append(stream[i:min(len(stream), i+chunk)], h); err != nil {
				t.Fatal(err)
			}
		}
		if h.inits != 2 || h.tracks[0].SampleRate != 8000 || h.tracks[0].Channels != 1 || h.tracks[0].Codec != media.CodecMP3 {
			t.Errorf("chunk %d: %d init segments, last %+v", chunk, h.inits, h.tracks)
		}
		if len(h.samples) != want {
			t.Errorf("chunk %d: %d samples, want %d", chunk, len(h.samples), want)
		}
	}
	p := NewSegmentParser()
	if err := p.Append(bytes.Repeat([]byte{0, 0xff}, maxPending), &segHandler{}); err != nil || len(p.buf) > 16 {
		t.Errorf("garbage: %v, %d bytes kept", err, len(p.buf))
	}
}

func FuzzSegmentParser(f *testing.F) {
	f.Add(testdata(f, "sine_8k_mono.mp3")[:1500], uint8(13))
	f.Add(append(id3v2(20, false), testdata(f, "sine_22k_mono.mp3")[:1000]...), uint8(1))
	f.Fuzz(func(t *testing.T, b []byte, chunk uint8) {
		p := NewSegmentParser()
		h := &segHandler{}
		c := int(chunk) + 1
		for i := 0; i < len(b); i += c {
			if err := p.Append(b[i:min(len(b), i+c)], h); err != nil {
				return
			}
		}
	})
}

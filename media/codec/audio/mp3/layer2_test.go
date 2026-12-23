package mp3_test

import (
	"testing"

	"browser/media"
	"browser/media/codec/audio/mp3"
)

// TestLayer2Frames checks that each Layer II frame yields 1152 samples
// per channel and that Layer II frames go through the audio.Decoder path.
func TestLayer2Frames(t *testing.T) {
	data := testdata(t, "sine_44k_st.mp2")
	dec := mp3.NewDecoder()
	if err := dec.Configure(nil, 44100, 2); err != nil {
		t.Fatal(err)
	}
	n := 0
	for p := firstSync(data); p+4 <= len(data); n++ {
		h, ok := mp3.ParseHeader(data[p:])
		if !ok || h.Layer != 2 {
			t.Fatalf("frame %d at %d: bad header", n, p)
		}
		b, err := dec.Decode(media.Sample{Data: data[p:min(len(data), p+h.FrameSize)]})
		if err != nil {
			t.Fatal(err)
		}
		if b.Frames() != 1152 || b.Channels != 2 {
			t.Fatalf("frame %d: %d x %d", n, b.Frames(), b.Channels)
		}
		p += h.FrameSize
	}
	if n < 10 {
		t.Fatalf("%d frames", n)
	}
}

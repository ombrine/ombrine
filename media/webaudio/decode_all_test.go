package webaudio

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	_ "browser/media/all"
)

// TestDecodeAudioDataAllFormats runs decodeAudioData on the codec
// packages' sample files: every container/codec pair registered by
// media/all decodes, resampled to the context rate, without silence.
func TestDecodeAudioDataAllFormats(t *testing.T) {
	files := []struct {
		path string
		ch   int
	}{
		{"../codec/audio/aac/testdata/sine_44k_st.aac", 2},
		{"../codec/audio/aac/testdata/sine_8k_mono.aac", 1},
		{"../codec/audio/aac/testdata/sine_48k_51.aac", 6},
		{"../codec/audio/mp3/testdata/sine_44k_st.mp3", 2},
		{"../codec/audio/mp3/testdata/sine_8k_mono.mp3", 1},
		{"../codec/audio/mp3/testdata/sine_44k_st.mp2", 2},
		{"../codec/audio/flac/testdata/flac16_ms.flac", 2},
		{"../codec/audio/flac/testdata/flac24_6ch.flac", 6},
		{"../codec/audio/opus/testdata/celt_stereo.opus", 2},
		{"../codec/audio/opus/testdata/silk_nb_mono.opus", 1},
		{"../codec/audio/opus/testdata/surround51.opus", 6},
		{"../codec/audio/vorbis/testdata/st44q5.ogg", 2},
		{"../codec/audio/vorbis/testdata/ch6q-1.ogg", 6},
		{"../container/ogg/testdata/flac_tiny.ogg", 0},
	}
	for _, f := range files {
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Errorf("%s: %v", f.path, err)
			continue
		}
		b, err := DecodeAudioData(data, 44100)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(f.path), err)
			continue
		}
		var e float64
		for _, c := range b.Data {
			for _, v := range c {
				e += float64(v) * float64(v)
			}
		}
		rms := math.Sqrt(e / float64(b.Length*b.Channels()))
		t.Logf("%-22s %d ch, %6d frames (%.3f s), rms %.3f", filepath.Base(f.path), b.Channels(), b.Length, float64(b.Length)/b.Rate, rms)
		if b.Rate != 44100 || (f.ch > 0 && b.Channels() != f.ch) || b.Length < 1000 || !(rms > 0.01 && rms < 1.5) {
			t.Errorf("%s: %d ch at %v Hz, %d frames, rms %v", filepath.Base(f.path), b.Channels(), b.Rate, b.Length, rms)
		}
	}
}

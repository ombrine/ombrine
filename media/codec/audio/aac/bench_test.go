package aac

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media"
)

// BenchmarkDecode reports the real-time factor (decode time / audio
// duration) for LC and, with $BROWSERGO_AUDIO_VECTORS, HE-AAC v1/v2
// streams.
func BenchmarkDecode(b *testing.B) {
	type stream struct{ name, path string }
	streams := []stream{{"LC_44k_stereo_96k_testdata", filepath.Join("testdata", "sine_44k_st.aac")}}
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		streams = append(streams,
			stream{"LC_44k_stereo_128k", filepath.Join(dir, "aac", "lc_44k_st_128.aac")},
			stream{"HEv1_44k_stereo_64k", filepath.Join(dir, "aac-files", "somafm_groovesalad-64-aac.aac")},
			stream{"HEv2_44k_32k", filepath.Join(dir, "aac-files", "radioparadise_aac-32.aac")},
		)
	}
	for _, st := range streams {
		data, err := os.ReadFile(st.path)
		if err != nil {
			continue
		}
		frames := splitADTS(data)
		if len(frames) > 400 {
			frames = frames[:400]
		}
		b.Run(st.name, func(b *testing.B) {
			d := NewDecoder()
			var audioDur time.Duration
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d.Configure(nil, 0, 0)
				audioDur = 0
				for _, f := range frames {
					buf, err := d.Decode(media.Sample{Data: f})
					if err != nil {
						b.Fatal(err)
					}
					if buf != nil {
						audioDur += time.Duration(int64(buf.Frames()) * int64(time.Second) / int64(buf.SampleRate))
					}
				}
			}
			per := b.Elapsed() / time.Duration(b.N)
			if audioDur > 0 {
				b.ReportMetric(float64(per)/float64(audioDur), "rtf")
			}
		})
	}
}

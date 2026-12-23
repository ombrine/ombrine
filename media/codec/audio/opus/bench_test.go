package opus

import (
	"os"
	"path/filepath"
	"testing"

	"browser/media"
)

// BenchmarkDecode reports the real-time factor (rtf: seconds of audio per
// second of CPU) for the testdata streams and, when BROWSERGO_AUDIO_VECTORS
// is set, the opus-bench streams (48 kHz stereo CELT 128 kbps, SILK WB 20
// kbps, hybrid FB 32 kbps).
func BenchmarkDecode(b *testing.B) {
	files := []string{"testdata/celt_stereo.opus", "testdata/hybrid_stereo.opus", "testdata/silk_nb_mono.opus", "testdata/surround51.opus"}
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		more, _ := filepath.Glob(filepath.Join(dir, "opus-bench", "*.opus"))
		files = append(more, files...)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			b.Fatal(err)
		}
		pk, _, err := oggPackets(raw)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(filepath.Base(f), func(b *testing.B) {
			d := NewDecoder()
			if err := d.Configure(pk[0], 48000, 0); err != nil {
				b.Fatal(err)
			}
			samples := 0
			for _, p := range pk[2:] {
				n, _ := PacketSamples(p, 48000)
				samples += n
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d.Flush()
				for _, p := range pk[2:] {
					if _, err := d.Decode(media.Sample{Data: p}); err != nil {
						b.Fatal(err)
					}
				}
			}
			audioSec := float64(samples) / 48000 * float64(b.N)
			b.ReportMetric(audioSec/b.Elapsed().Seconds(), "rtf")
		})
	}
}

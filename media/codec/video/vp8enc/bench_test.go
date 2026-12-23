package vp8enc

import (
	"fmt"
	"testing"

	"browser/media/codec/video"
)

// BenchmarkEncode encodes synthetic moving pictures (rate-controlled,
// fixed speed). Real clips: see quality_test.go.
func BenchmarkEncode(b *testing.B) {
	for _, c := range []struct {
		w, h, kbps, threads, speed int
	}{
		{640, 360, 600, 1, 1}, {640, 360, 600, 1, 3}, {1280, 720, 1500, 1, 1}, {1280, 720, 1500, 4, 1},
	} {
		b.Run(fmt.Sprintf("%dx%d-T%d-S%d", c.w, c.h, c.threads, c.speed), func(b *testing.B) {
			frames := make([]*video.Frame, 30)
			for i := range frames {
				frames[i] = synthFrame(c.w, c.h, i)
			}
			e := New()
			e.SetSpeed(c.speed)
			if err := e.Configure(video.EncoderConfig{Width: c.w, Height: c.h, FPS: 30, StartBitrate: c.kbps * 1000, Threads: c.threads}); err != nil {
				b.Fatal(err)
			}
			e.Encode(frames[0], false)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := e.Encode(frames[1+i%29], false); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "fps")
		})
	}
}

package vp8enc

import (
	"fmt"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp8"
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

// BenchmarkCall720p is one side of a 720p software VP8 call per frame:
// encode a moving synthetic picture as rtc/pc configures the encoder
// (one thread, automatic speed, 1.5 Mb/s) and decode it with
// media/codec/video/vp8 as the receiver does. It reports
// encode and decode milliseconds per frame.
func BenchmarkCall720p(b *testing.B) {
	const w, h = 1280, 720
	frames := make([]*video.Frame, 60)
	for i := range frames {
		frames[i] = synthFrame(w, h, i)
	}
	e := New()
	if err := e.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30, StartBitrate: 1_500_000, TemporalLayers: 1}); err != nil {
		b.Fatal(err)
	}
	d := vp8.New(video.Options{LowLatency: true}) // as rtc/pc's receiver
	defer d.Close()
	var encT, decT time.Duration
	step := func(i int) {
		t0 := time.Now()
		ef, err := e.Encode(frames[i%len(frames)], i == 0)
		if err != nil {
			b.Fatal(err)
		}
		t1 := time.Now()
		encT += t1.Sub(t0)
		if ef == nil || len(ef.Data) == 0 {
			return // dropped by rate control
		}
		out, err := d.Decode(media.Sample{Data: ef.Data, Key: ef.Key})
		if err != nil {
			b.Fatal(err)
		}
		for _, f := range out {
			f.Release()
		}
		decT += time.Since(t1)
	}
	for i := 0; i < 30; i++ { // settle rate control and the automatic speed
		step(i)
	}
	encT, decT = 0, 0
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		step(30 + i)
	}
	b.ReportMetric(float64(encT.Microseconds())/1000/float64(b.N), "enc-ms/frame")
	b.ReportMetric(float64(decT.Microseconds())/1000/float64(b.N), "dec-ms/frame")
}

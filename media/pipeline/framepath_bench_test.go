package pipeline_test

import (
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/pipeline"
)

// BenchmarkFramePath plays the checked-in 720p60 clips (testdata/clips)
// through the real player as fast as frames come: demux and decode on
// the player's workers, then per frame Update (frame selection) and the
// conversion to RGBA the painter asks for, at the clip's size and at
// YouTube's default player size (854x480 CSS px, the frame scaled down
// in the same pass). The clock jumps to the next frame as soon as it is
// decoded and the shown one converted, so ns/op is the cost of the whole
// 120-frame clip;
// frames/s is the rate the path sustains on this machine. H.264 needs a
// hardware/OS decoder (VA-API, Media Foundation, VideoToolbox) and is
// skipped without one.
func BenchmarkFramePath(b *testing.B) {
	for _, c := range []struct {
		name, file, mime, codec string
	}{
		{"h264", "testdata/clips/h264-720p60.mp4", "video/mp4", media.CodecH264},
		{"vp9", "testdata/clips/vp9-720p60.webm", "video/webm", media.CodecVP9},
	} {
		for _, out := range []struct {
			name string
			w, h int
		}{{"1280x720", 0, 0}, {"854x480", 854, 480}} {
			b.Run(c.name+"/"+out.name, func(b *testing.B) {
				if !video.Supported(c.codec) {
					b.Skipf("no %s decoder", c.codec)
				}
				data, err := os.ReadFile(c.file)
				if err != nil {
					b.Fatal(err)
				}
				frames := 0
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					frames += playClip(b, data, c.mime, out.w, out.h)
				}
				b.ReportMetric(float64(frames)/b.Elapsed().Seconds(), "frames/s")
			})
		}
	}
}

// playClip plays data to its end, converting every shown frame at w x h
// (0: the frame's size), and returns the frames shown.
func playClip(b *testing.B, data []byte, mime string, w, h int) int {
	clk := &clock{t: time.Unix(1000, 0)}
	wake := make(chan struct{}, 1)
	p := pipeline.New(pipeline.Config{Now: clk.Now, Notify: func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(data), mime)
	p.Play()
	var gen uint64
	shown, moved := 0, time.Duration(-1)
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := p.Update()
		if st.Err != nil {
			b.Fatalf("playback error: %v", st.Err)
		}
		if st.Ended {
			return shown
		}
		if st.FrameGen != gen {
			gen = st.FrameGen
			shown++
			if w > 0 {
				p.CurrentFrameScaled(w, h)
			} else if f := p.CurrentFrame(); f == nil || f.Img == nil {
				b.Fatal("no frame image")
			}
			continue
		}
		if time.Now().After(deadline) {
			b.Fatalf("stuck: %+v", st)
		}
		if st.Ready == pipeline.HaveEnoughData && !st.Waiting && st.NextWake > 0 && st.NextWake < time.Second && st.Position != moved {
			// the clock runs and the next frame is not due: move it
			// (once per position: a stopped clock does not follow)
			moved = st.Position
			clk.Add(st.NextWake)
			continue
		}
		select {
		case <-wake:
		case <-time.After(5 * time.Millisecond):
		}
	}
}

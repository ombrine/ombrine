package pipeline_test

import (
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"browser/media"
	_ "browser/media/all"
	"browser/media/mse"
	"browser/media/pipeline"
	"browser/media/support"
)

type fuzzClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fuzzClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fuzzClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// FuzzPipelineProgressiveDemux exercises the media pipeline's progressive
// probe + demuxReader + video/audio worker loop across all registered container
// formats (MP4, WebM, Ogg, ADTS, FLAC, WAV, MP3), checking for panics, hangs,
// and worker teardown/goroutine leaks on Close.
func FuzzPipelineProgressiveDemux(f *testing.F) {
	seeds := []struct {
		mime byte
		path string
	}{
		{0, "../container/mp4/testdata/frag_sidx.mp4"},
		{0, "../container/mp4/testdata/vp9_opus.mp4"},
		{1, "../container/webm/testdata/vp9_opus.webm"},
		{1, "../container/webm/testdata/vp9_live.webm"},
		{2, "../container/ogg/testdata/opus_short.ogg"},
		{2, "../container/ogg/testdata/flac_tiny.ogg"},
		{3, "../codec/audio/aac/testdata/sine_8k_mono.aac"},
		{4, "../codec/audio/flac/testdata/flac16_ms.flac"},
		{5, "../codec/audio/mp3/testdata/sine_8k_mono.mp3"},
	}
	for _, s := range seeds {
		if b, err := os.ReadFile(s.path); err == nil && len(b) > 0 {
			f.Add(s.mime, byte(0), b[:min(len(b), 16<<10)])
			f.Add(s.mime, byte(3), b[:min(len(b), 4<<10)])
		}
	}
	// Partial/incomplete header seed (exercises Close-while-probing!)
	f.Add(byte(0), byte(2), []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0, 'i', 's', 'o', 'm'})

	f.Fuzz(func(t *testing.T, mimeSel byte, mode byte, data []byte) {
		if len(data) == 0 || len(data) > 128<<10 {
			return
		}
		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("pipeline FuzzPipelineProgressiveDemux hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		mimes := []string{"video/mp4", "video/webm", "audio/ogg", "audio/aac", "audio/flac", "audio/mpeg", "audio/wav", ""}
		mime := mimes[int(mimeSel)%len(mimes)]

		if mode%4 == 2 {
			// Incomplete progressive source closed while probing: must not leak goroutines!
			before := runtime.NumGoroutine()
			for i := 0; i < 6; i++ {
				clk := &fuzzClock{t: time.Unix(1000, 0)}
				p := pipeline.New(pipeline.Config{
					Now:            clk.Now,
					VideoQueue:     2,
					AudioAhead:     100 * time.Millisecond,
					DecoderThreads: 1,
					MaxPixels:      256 * 256,
				})
				src := pipeline.NewByteSource(int64(len(data)) * 2)
				p.OpenProgressive(src, mime)
				_ = src.Append(data[:min(len(data), 32)])
				runtime.Gosched()
				_ = p.Update()
				p.Close()
			}
			// (closed players wind down asynchronously: poll, so a loaded
			// machine does not look like a leak)
			for wait := time.Now().Add(2 * time.Second); runtime.NumGoroutine()-before >= 8 && time.Now().Before(wait); {
				time.Sleep(5 * time.Millisecond)
			}
			if leaked := runtime.NumGoroutine() - before; leaked >= 8 {
				t.Fatalf("goroutine leak after Close during OpenProgressive probe: +%d goroutines still alive (before=%d now=%d)",
					leaked, before, runtime.NumGoroutine())
			}
			return
		}

		notifyCh := make(chan struct{}, 1)
		clk := &fuzzClock{t: time.Unix(1000, 0)}
		p := pipeline.New(pipeline.Config{
			Notify: func() {
				select {
				case notifyCh <- struct{}{}:
				default:
				}
			},
			Now:            clk.Now,
			VideoQueue:     2,
			AudioAhead:     150 * time.Millisecond,
			DecoderThreads: 1,
			MaxPixels:      256 * 256,
		})

		switch mode % 4 {
		case 0: // Complete source
			p.OpenProgressive(pipeline.NewCompleteSource(data), mime)
		case 1: // Chunked progressive source, finished
			src := pipeline.NewByteSource(int64(len(data)))
			p.OpenProgressive(src, mime)
			step := max(1, len(data)/4)
			for off := 0; off < len(data); off += step {
				_ = src.Append(data[off:min(len(data), off+step)])
				_ = p.Update()
			}
			src.Finish(nil)
		case 3: // Complete with seeks
			p.OpenProgressive(pipeline.NewCompleteSource(data), mime)
		}

		p.Play()
		deadline := time.Now().Add(20 * time.Millisecond)
		for step := 0; step < 12 && time.Now().Before(deadline); step++ {
			st := p.Update()
			if st.Err != nil || st.Ended {
				break
			}
			if step == 3 && st.Metadata {
				p.Seek(100 * time.Millisecond)
			}
			if step == 7 && st.Metadata {
				p.Seek(0)
			}
			clk.Add(80 * time.Millisecond)
			select {
			case <-notifyCh:
			case <-time.After(2 * time.Millisecond):
			}
		}
		p.Pause()
		p.Close()
	})
}

// FuzzPipelineMSEDemux attaches real MSE SourceBuffers (MP4/WebM/ADTS) to
// pipeline.Player and runs concurrent Appends, Removes, Seeks, and Updates.
func FuzzPipelineMSEDemux(f *testing.F) {
	if b, err := os.ReadFile("../container/mp4/testdata/frag_sidx.mp4"); err == nil && len(b) > 0 {
		f.Add(byte(0), b[:min(len(b), 16<<10)])
	}
	if b, err := os.ReadFile("../container/webm/testdata/vp9_opus.webm"); err == nil && len(b) > 0 {
		f.Add(byte(1), b[:min(len(b), 16<<10)])
	}
	if b, err := os.ReadFile("../codec/audio/aac/testdata/sine_8k_mono.aac"); err == nil && len(b) > 0 {
		f.Add(byte(2), b[:min(len(b), 8<<10)])
	}

	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		if len(data) == 0 || len(data) > 128<<10 {
			return
		}
		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("pipeline FuzzPipelineMSEDemux hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		mimes := []string{"video/mp4", "video/webm", "audio/aac"}
		cf, essence, codecs := support.MSEContainer(mimes[int(mode)%len(mimes)])
		if cf == nil {
			return
		}
		notifyCh := make(chan struct{}, 1)
		clk := &fuzzClock{t: time.Unix(1000, 0)}
		p := pipeline.New(pipeline.Config{
			Notify: func() {
				select {
				case notifyCh <- struct{}{}:
				default:
				}
			},
			Now:            clk.Now,
			VideoQueue:     2,
			AudioAhead:     150 * time.Millisecond,
			DecoderThreads: 1,
			MaxPixels:      256 * 256,
		})
		defer p.Close()

		sb := mse.New(essence, codecs, cf)
		sb.Quota = 1 << 20
		attached := false
		sb.OnInit = func(first bool, tracks []*media.Track, dur time.Duration) {
			if !first || attached {
				return
			}
			attached = true
			var vr, ar pipeline.Reader
			var vc, ac *media.Track
			for _, tb := range sb.TrackBuffers() {
				if tb.Kind() == media.KindVideo && vr == nil {
					vr, vc = tb.NewReader(), tb.Config()
				}
				if tb.Kind() == media.KindAudio && ar == nil {
					ar, ac = tb.NewReader(), tb.Config()
				}
			}
			if dur <= 0 {
				dur = pipeline.DurationInf
			}
			p.Attach(vr, vc, ar, ac, dur)
		}

		mid := len(data) / 2
		_ = sb.Append(data[:mid])
		p.Play()
		_ = p.Update()
		_ = sb.Append(data[mid:])
		sb.SetEOS(true)

		deadline := time.Now().Add(20 * time.Millisecond)
		for step := 0; step < 10 && time.Now().Before(deadline); step++ {
			st := p.Update()
			if st.Err != nil || st.Ended {
				break
			}
			if step == 4 {
				p.Seek(50 * time.Millisecond)
			}
			clk.Add(80 * time.Millisecond)
			select {
			case <-notifyCh:
			case <-time.After(2 * time.Millisecond):
			}
		}
		sb.Remove(0, time.Second)
		_ = p.Update()
	})
}

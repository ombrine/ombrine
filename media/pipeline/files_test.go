package pipeline_test

// TestRealFiles plays media files from $BROWSERGO_MEDIA_DIR (generated
// test vectors kept outside the repository) through the real containers
// and codecs; it is skipped when the variable is unset.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media"
	_ "browser/media/all"
	"browser/media/pipeline"
	"browser/media/support"
	"browser/platform"
	"browser/platform/headless"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

var extMIME = map[string]string{
	".webm": "video/webm", ".mp4": "video/mp4", ".m4a": "audio/mp4", ".mp3": "audio/mpeg",
	".ogg": "audio/ogg", ".flac": "audio/flac", ".wav": "audio/wav",
}

func TestRealFiles(t *testing.T) {
	dir := os.Getenv("BROWSERGO_MEDIA_DIR")
	if dir == "" {
		t.Skip("BROWSERGO_MEDIA_DIR not set")
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*"))
	sort.Strings(names)
	for _, name := range names {
		mime := extMIME[filepath.Ext(name)]
		if mime == "" {
			continue
		}
		t.Run(filepath.Base(name), func(t *testing.T) {
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if f := media.SniffContainer(b); f != nil {
				if d, err := f.Open(pipeline.NewCompleteSource(b)); err == nil {
					for _, tr := range d.Tracks() {
						t.Logf("track %d %v %s %q playable=%v", tr.ID, tr.Kind, tr.Codec, tr.CodecString, support.TrackPlayable(&tr))
					}
				}
			}
			clk := &clock{t: time.Unix(1000, 0)}
			p := pipeline.New(pipeline.Config{Now: clk.Now})
			defer p.Close()
			start := time.Now()
			if os.Getenv("BROWSERGO_MEDIA_STREAM") != "" {
				// streamed in chunks, size unknown until the end
				src := pipeline.NewByteSource(-1)
				p.OpenProgressive(src, mime)
				go func() {
					for i := 0; i < len(b); i += 1000 {
						src.Append(b[i:min(i+1000, len(b))])
						time.Sleep(time.Millisecond)
					}
					src.Finish(nil)
				}()
			} else {
				p.OpenProgressive(pipeline.NewCompleteSource(b), mime)
			}
			wait := func(what string, cond func(pipeline.State) bool) pipeline.State {
				deadline := time.Now().Add(20 * time.Second)
				for {
					st := p.Update()
					if cond(st) || st.Err != nil {
						return st
					}
					if time.Now().After(deadline) {
						t.Fatalf("timeout waiting for %s: %+v", what, st)
					}
					time.Sleep(time.Millisecond)
				}
			}
			st := wait("metadata", func(s pipeline.State) bool { return s.Metadata })
			if st.Err != nil {
				t.Fatalf("error %v (canPlayType %q)", st.Err, support.CanPlayType(mime))
			}
			st = wait("enough", func(s pipeline.State) bool { return s.Ready == pipeline.HaveEnoughData })
			if st.Err != nil {
				t.Fatalf("error %v", st.Err)
			}
			meta := time.Since(start)
			p.Play()
			for i := 0; i < 400 && !st.Ended && st.Err == nil; i++ {
				clk.Add(50 * time.Millisecond)
				st = wait("advance", func(s pipeline.State) bool { return s.Ended || s.Ready == pipeline.HaveEnoughData && !s.Waiting })
			}
			if !st.Ended && st.Err == nil {
				// the clock is at the end; the workers may still be
				// reading the last packets
				st = wait("ended", func(s pipeline.State) bool { return s.Ended })
			}
			if st.Err != nil {
				t.Fatalf("playback error at %v: %v", st.Position, st.Err)
			}
			var kinds []string
			if st.HasVideo {
				kinds = append(kinds, "video")
			}
			if st.HasAudio {
				kinds = append(kinds, "audio")
			}
			t.Logf("%s: %s duration %v size %dx%d ended=%v pos %v decoded %d dropped %d ready-in %v total %v",
				mime, strings.Join(kinds, "+"), st.Duration, st.Width, st.Height, st.Ended, st.Position, st.Decoded, st.Dropped, meta, time.Since(start))
			if !st.Ended {
				t.Errorf("did not end: %+v", st)
			}
		})
	}
}

// recStream is an audio device that plays everything written at once
// and keeps the samples.
type recStream struct {
	mu   sync.Mutex
	data []float32
}

func (s *recStream) Write(p []float32) (int, error) {
	s.mu.Lock()
	s.data = append(s.data, p...)
	s.mu.Unlock()
	return len(p), nil
}
func (s *recStream) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.data)), time.Time{}
}
func (s *recStream) Pause() error  { return nil }
func (s *recStream) Resume() error { return nil }
func (s *recStream) Flush() error  { return nil }
func (s *recStream) Close() error  { return nil }

// TestAudioOutputComplete plays the repository's Opus test file and
// checks that every decoded sample reaches the device in order (decoders
// may reuse their output buffers: a queue of aliases once lost most of
// the audio).
func TestAudioOutputComplete(t *testing.T) {
	b, err := os.ReadFile("../../testdata/oracle/media/tone.webm")
	if err != nil {
		t.Skip(err)
	}
	var mu sync.Mutex
	var rs *recStream
	p := pipeline.New(pipeline.Config{OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
		mu.Lock()
		defer mu.Unlock()
		rs = &recStream{}
		return rs, nil
	}})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(b), "audio/webm")
	deadline := time.Now().Add(10 * time.Second)
	for p.Update().Ready != pipeline.HaveEnoughData {
		if time.Now().After(deadline) {
			t.Fatal("not ready")
		}
		time.Sleep(time.Millisecond)
	}
	p.Play()
	for !p.Update().Ended {
		if time.Now().After(deadline) {
			t.Fatal("did not end")
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if rs == nil {
		t.Fatal("no audio output")
	}
	// 1 s of 48 kHz mono minus the 6.5 ms pre-skip trimmed at the start,
	// then the trailing silence written at the end of the stream
	for len(rs.data) > 0 && rs.data[len(rs.data)-1] == 0 {
		rs.data = rs.data[:len(rs.data)-1]
	}
	if n := len(rs.data); n < 47000 || n > 48100 {
		t.Fatalf("device got %d samples, want ~48000", n)
	}
	// a 440 Hz-ish tone: consecutive 10 ms windows must not repeat
	// exactly (aliasing repeated the last buffer)
	same := 0
	for i := 960; i+960 <= len(rs.data); i += 960 {
		eq := true
		for j := 0; j < 960; j++ {
			if rs.data[i+j] != rs.data[i-960+j] {
				eq = false
				break
			}
		}
		if eq {
			same++
		}
	}
	if same > 2 {
		t.Fatalf("%d repeated 20 ms windows", same)
	}
}

// TestReplayAfterEndClock: play to the end on a real-time device, seek
// back to 0 and play again: the clock restarts near 0 (stale output
// segments of the old position once made it jump to the end, with
// waiting events and frames dropped as late).
func TestReplayAfterEndClock(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	b, err := os.ReadFile("../../testdata/oracle/media/tone.webm")
	if err != nil {
		t.Skip(err)
	}
	p := pipeline.New(pipeline.Config{OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
		return headless.NewAudioStream(platform.AudioConfig{SampleRate: rate, Channels: ch})
	}})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(b), "audio/webm")
	deadline := time.Now().Add(10 * time.Second)
	wait := func(what string, cond func(pipeline.State) bool) pipeline.State {
		for {
			st := p.Update()
			if cond(st) {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s: %+v", what, st)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	wait("ready", func(st pipeline.State) bool { return st.Ready == pipeline.HaveEnoughData })
	p.Play()
	wait("end", func(st pipeline.State) bool { return st.Ended })
	p.Pause()
	gen := p.Seek(0)
	wait("seek", func(st pipeline.State) bool { return st.SeekDone >= gen && st.Ready == pipeline.HaveEnoughData })
	p.Play()
	start := time.Now()
	for time.Since(start) < 150*time.Millisecond {
		if st := p.Update(); st.Position > time.Since(start)+150*time.Millisecond {
			t.Fatalf("position %v %v after replaying from 0", st.Position, time.Since(start))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

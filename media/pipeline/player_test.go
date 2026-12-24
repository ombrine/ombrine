package pipeline

import (
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/internal/fakemedia"
)

type vclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *vclock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *vclock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestPlayer(t *testing.T) (*Player, *vclock) {
	fakemedia.Register()
	clk := &vclock{t: time.Unix(1000, 0)}
	p := New(Config{Now: clk.Now})
	t.Cleanup(p.Close)
	return p, clk
}

// waitState polls Update (real time passes for the workers; the virtual
// clock does not move) until cond holds.
func waitState(t *testing.T, p *Player, what string, cond func(State) bool) State {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := p.Update()
		if cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s; state %+v", what, st)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestProgressivePlayback(t *testing.T) {
	p, clk := newTestPlayer(t)
	spec := fakemedia.Spec{Video: true, Audio: true, W: 16, H: 8, FPS: 10, Duration: 2 * time.Second}
	p.OpenProgressive(NewCompleteSource(fakemedia.File(spec)), "video/x-fake")
	st := waitState(t, p, "metadata", func(s State) bool { return s.Metadata })
	if st.Duration != 2*time.Second || !st.HasVideo || !st.HasAudio || st.Width != 16 || st.Height != 8 {
		t.Fatalf("metadata %+v", st)
	}
	st = waitState(t, p, "enough data", func(s State) bool { return s.Ready == HaveEnoughData })
	if f := p.CurrentFrame(); f == nil || f.PTS != 0 {
		t.Fatalf("first frame %+v", f)
	}
	p.Play()
	for i := 0; i < 100; i++ {
		clk.Add(100 * time.Millisecond)
		// the virtual clock outruns the workers: a stall (waiting)
		// recovers when they catch up
		st = waitState(t, p, "advance", func(s State) bool { return s.Ended || s.Ready == HaveEnoughData && !s.Waiting })
		if st.Ended {
			break
		}
		if f := p.CurrentFrame(); f == nil || f.PTS > st.Position || st.Position-f.PTS > 100*time.Millisecond+time.Millisecond {
			t.Fatalf("at %v frame %+v", st.Position, f)
		}
	}
	if !st.Ended || st.Position != 2*time.Second {
		t.Fatalf("not ended: %+v", st)
	}
	// seek back into the middle
	gen := p.Seek(1250 * time.Millisecond)
	st = waitState(t, p, "seeked", func(s State) bool { return s.SeekDone == gen && s.Ready >= HaveCurrentData })
	f := p.CurrentFrame()
	if f == nil || f.PTS != 1200*time.Millisecond {
		t.Fatalf("frame after seek %+v", f)
	}
	if st.Ended || st.Position != 1250*time.Millisecond {
		t.Fatalf("state after seek %+v", st)
	}
}

func TestProgressiveStreaming(t *testing.T) {
	p, clk := newTestPlayer(t)
	spec := fakemedia.Spec{Video: true, W: 8, H: 8, FPS: 10, Duration: 2 * time.Second}
	file := fakemedia.File(spec)
	src := NewByteSource(int64(len(file)))
	p.OpenProgressive(src, "")
	// header only: no metadata yet
	src.Append(file[:20])
	time.Sleep(10 * time.Millisecond)
	if st := p.Update(); st.Metadata {
		t.Fatal("metadata from a partial header")
	}
	half := len(file) / 2
	src.Append(file[20:half])
	waitState(t, p, "enough", func(s State) bool { return s.Ready == HaveEnoughData })
	p.Play()
	// play until the data runs out: waiting
	var st State
	for i := 0; i < 30; i++ {
		clk.Add(100 * time.Millisecond)
		st = p.Update()
		time.Sleep(2 * time.Millisecond)
		if st.Waiting {
			break
		}
	}
	if !st.Waiting || st.Ready != HaveCurrentData {
		t.Fatalf("expected underflow, got %+v", st)
	}
	stalled := st.Position
	clk.Add(time.Second)
	if st = p.Update(); st.Position != stalled {
		t.Fatalf("clock moved while waiting: %v -> %v", stalled, st.Position)
	}
	src.Append(file[half:])
	src.Finish(nil)
	waitState(t, p, "resume", func(s State) bool { return !s.Waiting && s.Ready == HaveEnoughData })
	for i := 0; i < 40; i++ {
		clk.Add(100 * time.Millisecond)
		st = waitState(t, p, "progress", func(s State) bool { return true })
		time.Sleep(time.Millisecond)
		if st.Ended {
			break
		}
	}
	if !st.Ended {
		t.Fatalf("not ended %+v", st)
	}
}

func TestUnsupported(t *testing.T) {
	p, _ := newTestPlayer(t)
	p.OpenProgressive(NewCompleteSource([]byte("this is not a media file at all, definitely not one, no no no.")), "video/mp4")
	st := waitState(t, p, "error", func(s State) bool { return s.Err != nil })
	if st.Err.Code != ErrSrcUnsupported {
		t.Fatalf("code %d", st.Err.Code)
	}
}

func TestDroppedFrames(t *testing.T) {
	p, clk := newTestPlayer(t)
	spec := fakemedia.Spec{Video: true, W: 8, H: 8, FPS: 30, Duration: 3 * time.Second}
	p.OpenProgressive(NewCompleteSource(fakemedia.File(spec)), "")
	waitState(t, p, "enough", func(s State) bool { return s.Ready == HaveEnoughData })
	p.Play()
	p.Update()
	// a long stall of the loop: frames due in between are dropped
	clk.Add(150 * time.Millisecond)
	st := p.Update()
	if st.Dropped == 0 {
		t.Fatalf("no dropped frames: %+v", st)
	}
	if f := p.CurrentFrame(); f == nil || st.Position-f.PTS >= time.Second/30 {
		t.Fatalf("frame %+v at %v", f, st.Position)
	}
}

var _ = media.KindVideo

// TestEndsAtDurationWithLateLastFrame: the clock stops at the duration,
// so a last frame reaching past it (H.264 with B-frames whose PTS start
// one frame late, as ffmpeg muxes them without an edit list) must not
// keep the video from ending.
func TestEndsAtDurationWithLateLastFrame(t *testing.T) {
	p, clk := newTestPlayer(t)
	spec := fakemedia.Spec{Video: true, W: 16, H: 8, FPS: 10, Start: 50 * time.Millisecond, Duration: time.Second}
	p.OpenProgressive(NewCompleteSource(fakemedia.File(spec)), "video/x-fake")
	waitState(t, p, "enough data", func(s State) bool { return s.Ready == HaveEnoughData })
	p.Play()
	var st State
	for i := 0; i < 40 && !st.Ended; i++ {
		clk.Add(50 * time.Millisecond)
		st = waitState(t, p, "advance", func(s State) bool { return s.Ended || s.Ready == HaveEnoughData && !s.Waiting })
	}
	if !st.Ended || st.Position != time.Second {
		t.Fatalf("not ended at the duration: %+v", st)
	}
}

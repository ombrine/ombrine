package pipeline

import (
	"math"
	"sync"
	"testing"
	"time"

	"browser/media/codec/video"
)

type captureOut struct {
	mu     sync.Mutex
	data   []float32
	block  chan struct{} // non-nil: Write waits on it
	closed bool
}

func (o *captureOut) Write(p []float32) (int, error) {
	if o.block != nil {
		<-o.block
	}
	o.mu.Lock()
	o.data = append(o.data, p...)
	o.mu.Unlock()
	return len(p) / 2, nil
}
func (o *captureOut) Position() (int64, time.Time) { return 0, time.Now() }
func (o *captureOut) Pause() error                 { return nil }
func (o *captureOut) Resume() error                { return nil }
func (o *captureOut) Flush() error                 { return nil }
func (o *captureOut) Close() error {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	return nil
}
func (o *captureOut) samples() []float32 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]float32(nil), o.data...)
}

func grey(w, h int, y byte) *video.Frame {
	f := video.NewI420(w, h)
	for i := range f.Y {
		f.Y[i] = y
	}
	for i := range f.U {
		f.U[i], f.V[i] = 128, 128
	}
	return f
}

func TestLiveVideoNewestWins(t *testing.T) {
	var notes int
	clock := time.Unix(100, 0)
	l := NewLive(LiveConfig{Notify: func() { notes++ }, Now: func() time.Time { return clock }})
	defer l.Close()
	if l.CurrentFrame() != nil || l.Update().HasFrame {
		t.Fatal("frame before any push")
	}
	l.SetPlaying(true)
	l.PushVideo(grey(64, 48, 16), clock)
	l.PushVideo(grey(32, 24, 235), clock)
	st := l.Update()
	if !st.HasFrame || st.Width != 32 || st.Height != 24 || st.FrameGen != 2 || st.Dropped != 1 {
		t.Fatalf("state %+v", st)
	}
	img := l.CurrentFrame()
	if img == nil || img.Rect.Dx() != 32 || img.Pix[0] < 200 {
		t.Fatalf("frame %v", img.Rect)
	}
	// paused: the shown frame stays
	l.SetPlaying(false)
	l.PushVideo(grey(32, 24, 16), clock)
	if img2 := l.CurrentFrame(); img2.Pix[0] < 200 {
		t.Fatal("paused frame changed")
	}
	l.SetPlaying(true)
	if img3 := l.CurrentFrame(); img3.Pix[0] > 50 {
		t.Fatal("frame not updated after resume")
	}
	// position runs only while playing
	clock = clock.Add(2 * time.Second)
	l.SetPlaying(false)
	clock = clock.Add(5 * time.Second)
	if p := l.Position(); p != 2*time.Second {
		t.Fatalf("position %v", p)
	}
	if notes == 0 {
		t.Fatal("no notifications")
	}
	l.PushVideo(&video.Frame{Width: 1 << 20, Height: 1}, clock) // rejected
	if l.Update().Width != 32 {
		t.Fatal("oversized frame accepted")
	}
}

func TestLiveAudioMixAndResample(t *testing.T) {
	out := &captureOut{}
	l := NewLive(LiveConfig{OpenAudio: func(rate, ch int) (AudioStream, error) {
		if rate != LiveSampleRate || ch != LiveChannels {
			t.Errorf("open %d/%d", rate, ch)
		}
		return out, nil
	}})
	l.SetPlaying(true)
	a, b := l.AudioInput(), l.AudioInput()
	// a: 48 kHz mono 0.25, b: 16 kHz stereo (0.5, -0.5)
	mono := make([]float32, 480)
	for i := range mono {
		mono[i] = 0.25
	}
	st := make([]float32, 160*2)
	for i := 0; i < len(st); i += 2 {
		st[i], st[i+1] = 0.5, -0.5
	}
	for k := 0; k < 10; k++ {
		a.Push(mono, 48000, 1)
		b.Push(st, 16000, 2)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(out.samples()) < 8*liveChunk*2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s := out.samples()
	if len(s) < 8*liveChunk*2 {
		t.Fatalf("only %d samples written", len(s))
	}
	// past the resampler's first frame both inputs are constant
	l0, r0 := s[2*liveChunk], s[2*liveChunk+1]
	if math.Abs(float64(l0-0.75)) > 1e-4 || math.Abs(float64(r0+0.25)) > 1e-4 {
		t.Fatalf("mix L %v R %v", l0, r0)
	}
	l.SetVolume(0.5, false)
	l.SetVolume(1, true)
	a.Remove()
	b.Remove()
	l.Close()
	deadline = time.Now().Add(2 * time.Second)
	isClosed := func() bool { out.mu.Lock(); defer out.mu.Unlock(); return out.closed }
	for !isClosed() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !isClosed() {
		t.Fatal("output not closed")
	}
}

func TestLiveAudioNeverBlocks(t *testing.T) {
	out := &captureOut{block: make(chan struct{})}
	l := NewLive(LiveConfig{OpenAudio: func(int, int) (AudioStream, error) { return out, nil }})
	l.SetPlaying(true)
	in := l.AudioInput()
	chunk := make([]float32, 480*2)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ { // 10 s of audio against a stuck device
			in.Push(chunk, 48000, 2)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Push blocked on a stuck output")
	}
	l.mu.Lock()
	n := len(in.buf) / 2
	l.mu.Unlock()
	if max := int(MaxLiveAudioQueue.Seconds() * LiveSampleRate); n > max {
		t.Fatalf("queue %d frames > %d", n, max)
	}
	close(out.block)
	l.Close()
}

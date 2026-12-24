package pipeline

import (
	"sync"
	"testing"
	"time"

	"browser/media/internal/fakemedia"
)

// stuckStream is an output whose buffer is full and does not drain (a
// paused output): Write blocks until Close, as the AudioStream contract
// says of a paused stream.
type stuckStream struct {
	once    sync.Once
	closed  chan struct{}
	writing chan struct{} // closed at the first Write
	wonce   sync.Once
}

func newStuckStream() *stuckStream {
	return &stuckStream{closed: make(chan struct{}), writing: make(chan struct{})}
}

func (s *stuckStream) Write(p []float32) (int, error) {
	s.wonce.Do(func() { close(s.writing) })
	<-s.closed
	return 0, errStuckClosed
}
func (s *stuckStream) Position() (int64, time.Time) { return 0, time.Now() }
func (s *stuckStream) Pause() error                 { return nil }
func (s *stuckStream) Resume() error                { return nil }
func (s *stuckStream) Flush() error                 { return nil }
func (s *stuckStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

type stuckErr struct{}

func (stuckErr) Error() string { return "stream closed" }

var errStuckClosed error = stuckErr{}

// Closing a player whose audio output is stuck in Write (paused with a
// full buffer: the element was paused, or its page hidden, while the
// output worker was writing) ends its workers. Close used to wait for
// the workers before closing the output, so the wait never ended and
// kept the player and the page that owned it (soak harness: closed
// video tabs stayed in memory).
func TestCloseUnblocksStuckAudioOutput(t *testing.T) {
	fakemedia.Register()
	clk := &vclock{t: time.Unix(1000, 0)}
	out := newStuckStream()
	p := New(Config{Now: clk.Now, OpenAudio: func(int, int) (AudioStream, error) { return out, nil }})
	spec := fakemedia.Spec{Audio: true, Duration: 2 * time.Second}
	p.OpenProgressive(NewCompleteSource(fakemedia.File(spec)), "video/x-fake")
	waitState(t, p, "enough data", func(s State) bool { return s.Ready == HaveEnoughData })
	p.Play()
	select {
	case <-out.writing:
	case <-time.After(5 * time.Second):
		p.Close()
		t.Fatal("the audio output was never written")
	}
	p.Pause()
	p.Close()
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		out.Close() // let the workers go
		t.Fatal("Close left the audio output worker blocked in Write")
	}
}

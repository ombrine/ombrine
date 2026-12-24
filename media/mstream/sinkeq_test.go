package mstream

import (
	"testing"
	"time"

	"browser/media/codec/video"
)

// funcSink is an uncomparable sink: == on two of them panics.
type funcSink func()

func (f funcSink) OnFrame(*video.Frame, time.Time) {}
func (f funcSink) OnAudio(*AudioChunk)             {}

// TestUncomparableSinkNoDeadlock: adding and removing a sink of an
// uncomparable type neither panics nor leaves the track's lock held.
// RemoveAudioSink panicked under t.mu, and the page's capture shutdown
// then blocked in Track.Stop forever (go test ./engine timed out).
func TestUncomparableSinkNoDeadlock(t *testing.T) {
	src := &selSource{kind: Audio}
	tr := NewTrack(src)
	ok := &leakSink{}
	tr.AddAudioSink(ok)
	f := funcSink(func() {})
	tr.AddAudioSink(f)
	tr.AddAudioSink(f)
	tr.RemoveAudioSink(f)
	src.AddAudioSink(f)
	src.RemoveAudioSink(f)
	vsrc := &selSource{kind: Video}
	vtr := NewTrack(vsrc)
	vtr.AddVideoSink(f)
	vtr.RemoveVideoSink(f)
	vsrc.AddVideoSink(f, Wants{})
	vsrc.RemoveVideoSink(f)
	tr.RemoveAudioSink(ok)
	done := make(chan struct{})
	go func() {
		tr.Stop()
		vtr.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Track.Stop blocked after an uncomparable sink")
	}
	if !sameSink(ok, ok) || sameSink(f, f) || sameSink(ok, f) || sameSink(nil, ok) {
		t.Fatal("sameSink")
	}
}

package mstream

import (
	"fmt"
	"runtime"
	"testing"
	"time"
	"weak"

	"browser/media/codec/video"
)

// leakSink is a sink with a payload, so a retained one is visible.
type leakSink struct{ pad [64]byte }

func (*leakSink) OnFrame(*video.Frame, time.Time) {}
func (*leakSink) OnAudio(*AudioChunk)             {}

// TestRemovedConsumersCollectable: whatever is removed from a track, a
// source or a stream (first, middle, last or only entry) becomes garbage
// while the holder lives on. append(s[:i:i], s[i+1:]...) kept the old
// backing array, and with it the removed sink, reachable: a long-lived
// camera track pinned every closed peer connection's send pipeline.
func TestRemovedConsumersCollectable(t *testing.T) {
	type consumer struct {
		name   string
		add    func(s *leakSink, tr *Track) // adds s (and a filler for tr)
		remove func(s *leakSink, tr *Track)
	}
	newSrc := func(k Kind) *selSource { return &selSource{kind: k} }
	vsrc, asrc := newSrc(Video), newSrc(Audio)
	vtrack, atrack := NewTrack(newSrc(Video)), NewTrack(newSrc(Audio))
	stream := NewStream()
	consumers := []consumer{
		{"Track.VideoSink", func(s *leakSink, _ *Track) { vtrack.AddVideoSink(s) }, func(s *leakSink, _ *Track) { vtrack.RemoveVideoSink(s) }},
		{"Track.AudioSink", func(s *leakSink, _ *Track) { atrack.AddAudioSink(s) }, func(s *leakSink, _ *Track) { atrack.RemoveAudioSink(s) }},
		{"SourceBase.VideoSink", func(s *leakSink, _ *Track) { vsrc.AddVideoSink(s, Wants{}) }, func(s *leakSink, _ *Track) { vsrc.RemoveVideoSink(s) }},
		{"SourceBase.AudioSink", func(s *leakSink, _ *Track) { asrc.AddAudioSink(s) }, func(s *leakSink, _ *Track) { asrc.RemoveAudioSink(s) }},
		{"Stream.Track", func(_ *leakSink, tr *Track) { stream.AddTrack(tr) }, func(_ *leakSink, tr *Track) { stream.RemoveTrack(tr); tr.Stop() }},
	}
	for _, c := range consumers {
		for _, pos := range []string{"only", "first", "middle", "last"} {
			t.Run(fmt.Sprintf("%s/%s", c.name, pos), func(t *testing.T) {
				// fillers stay attached around the target
				var fill []*leakSink
				var fillT []*Track
				addFill := func() {
					s, tr := &leakSink{}, NewTrack(newSrc(Audio))
					fill, fillT = append(fill, s), append(fillT, tr)
					c.add(s, tr)
				}
				var wk weak.Pointer[leakSink]
				var wt weak.Pointer[Track]
				func() {
					target, tr := &leakSink{}, NewTrack(newSrc(Audio))
					wk, wt = weak.Make(target), weak.Make(tr)
					switch pos {
					case "first":
						c.add(target, tr)
						addFill()
						addFill()
					case "middle":
						addFill()
						c.add(target, tr)
						addFill()
					case "last":
						addFill()
						addFill()
						c.add(target, tr)
					default:
						c.add(target, tr)
					}
					c.remove(target, tr)
				}()
				for i := 0; i < 3; i++ {
					runtime.GC()
				}
				if c.name == "Stream.Track" {
					if wt.Value() != nil {
						t.Error("removed track still reachable")
					}
				} else if wk.Value() != nil {
					t.Error("removed sink still reachable")
				}
				for i := range fill {
					c.remove(fill[i], fillT[i])
				}
				runtime.KeepAlive(fill)
				runtime.KeepAlive(fillT)
			})
		}
	}
	runtime.KeepAlive(vsrc)
	runtime.KeepAlive(asrc)
	runtime.KeepAlive(vtrack)
	runtime.KeepAlive(atrack)
	runtime.KeepAlive(stream)
}

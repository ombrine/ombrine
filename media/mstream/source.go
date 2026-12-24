package mstream

import (
	"sync"
	"sync/atomic"
	"time"

	"browser/media/codec/video"
)

// SourceBase implements the sink bookkeeping, ended and muted parts of
// Source for concrete sources (capture devices, canvas capture, Web Audio
// destinations, remote receivers). Embed it and implement Kind, Label,
// Remote, Capabilities, Settings, Apply and Stop (calling End).
//
// Delivery (DeliverVideo, DeliverAudio) takes no lock and allocates
// nothing: the sink lists are copy-on-write snapshots.
type SourceBase struct {
	mu      sync.Mutex
	vsinks  []vsinkEntry
	asinks  []AudioSink
	ended   bool
	muted   bool
	onEnded []func()
	onMuted []func(bool)
	onWants func(Wants)

	vsnap atomic.Pointer[[]VideoSink]
	asnap atomic.Pointer[[]AudioSink]
}

type vsinkEntry struct {
	s VideoSink
	w Wants
}

// AddVideoSink implements Source (re-adding a sink updates its Wants).
func (b *SourceBase) AddVideoSink(s VideoSink, w Wants) {
	if !comparableSink(s) {
		return
	}
	b.mu.Lock()
	found := false
	for i := range b.vsinks {
		if sameSink(b.vsinks[i].s, s) {
			b.vsinks[i].w, found = w, true
		}
	}
	if !found {
		b.vsinks = append(b.vsinks, vsinkEntry{s, w})
	}
	b.publishVideoLocked()
	fn, wants := b.onWants, b.wantsLocked()
	b.mu.Unlock()
	if fn != nil {
		fn(wants)
	}
}

// RemoveVideoSink implements Source.
func (b *SourceBase) RemoveVideoSink(s VideoSink) {
	b.mu.Lock()
	for i := range b.vsinks {
		if sameSink(b.vsinks[i].s, s) {
			b.vsinks = removeAt(b.vsinks, i)
			break
		}
	}
	b.publishVideoLocked()
	fn, wants := b.onWants, b.wantsLocked()
	b.mu.Unlock()
	if fn != nil {
		fn(wants)
	}
}

func (b *SourceBase) publishVideoLocked() {
	l := make([]VideoSink, len(b.vsinks))
	for i, e := range b.vsinks {
		l[i] = e.s
	}
	b.vsnap.Store(&l)
}

// wantsLocked is the maximum over the sinks (0 fields: unbounded).
func (b *SourceBase) wantsLocked() Wants {
	var w Wants
	unboundedW, unboundedH, unboundedF := false, false, false
	for _, e := range b.vsinks {
		if e.w.MaxWidth <= 0 {
			unboundedW = true
		}
		if e.w.MaxHeight <= 0 {
			unboundedH = true
		}
		if e.w.MaxFPS <= 0 {
			unboundedF = true
		}
		w.MaxWidth = max(w.MaxWidth, e.w.MaxWidth)
		w.MaxHeight = max(w.MaxHeight, e.w.MaxHeight)
		w.MaxFPS = max(w.MaxFPS, e.w.MaxFPS)
	}
	if unboundedW {
		w.MaxWidth = 0
	}
	if unboundedH {
		w.MaxHeight = 0
	}
	if unboundedF {
		w.MaxFPS = 0
	}
	return w
}

// Wants returns the maximum of what the video sinks want.
func (b *SourceBase) Wants() Wants {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.wantsLocked()
}

// OnWants registers fn (one) to be called after the video sinks or their
// wants changed (sources that can lower their capture size use it).
func (b *SourceBase) OnWants(fn func(Wants)) {
	b.mu.Lock()
	b.onWants = fn
	b.mu.Unlock()
}

// AddAudioSink implements Source.
func (b *SourceBase) AddAudioSink(s AudioSink) {
	if !comparableSink(s) {
		return
	}
	b.mu.Lock()
	for _, x := range b.asinks {
		if sameSink(x, s) {
			b.mu.Unlock()
			return
		}
	}
	b.asinks = append(b.asinks, s)
	l := append([]AudioSink(nil), b.asinks...)
	b.asnap.Store(&l)
	b.mu.Unlock()
}

// RemoveAudioSink implements Source.
func (b *SourceBase) RemoveAudioSink(s AudioSink) {
	b.mu.Lock()
	for i, x := range b.asinks {
		if sameSink(x, s) {
			b.asinks = removeAt(b.asinks, i)
			break
		}
	}
	l := append([]AudioSink(nil), b.asinks...)
	b.asnap.Store(&l)
	b.mu.Unlock()
}

// HasSinks reports whether any sink is attached (sources skip work
// nobody consumes).
func (b *SourceBase) HasSinks() bool {
	v, a := b.vsnap.Load(), b.asnap.Load()
	return v != nil && len(*v) > 0 || a != nil && len(*a) > 0
}

// DeliverVideo hands f to every video sink (on the caller's goroutine).
func (b *SourceBase) DeliverVideo(f *video.Frame, captured time.Time) {
	if p := b.vsnap.Load(); p != nil {
		for _, s := range *p {
			s.OnFrame(f, captured)
		}
	}
}

// DeliverAudio hands c to every audio sink.
func (b *SourceBase) DeliverAudio(c *AudioChunk) {
	if p := b.asnap.Load(); p != nil {
		for _, s := range *p {
			s.OnAudio(c)
		}
	}
}

// OnEnded implements Source: fn runs once when the source ends (at once
// if it already has).
func (b *SourceBase) OnEnded(fn func()) {
	b.mu.Lock()
	if b.ended {
		b.mu.Unlock()
		fn()
		return
	}
	b.onEnded = append(b.onEnded, fn)
	b.mu.Unlock()
}

// OnMuted implements Source.
func (b *SourceBase) OnMuted(fn func(bool)) {
	b.mu.Lock()
	b.onMuted = append(b.onMuted, fn)
	m := b.muted
	b.mu.Unlock()
	if m {
		fn(true)
	}
}

// Ended reports whether End ran.
func (b *SourceBase) Ended() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ended
}

// End marks the source ended (device lost, stopped) and runs the OnEnded
// callbacks once; it reports whether this call ended it.
func (b *SourceBase) End() bool {
	b.mu.Lock()
	if b.ended {
		b.mu.Unlock()
		return false
	}
	b.ended = true
	fns := b.onEnded
	b.onEnded, b.onMuted = nil, nil
	b.vsinks, b.asinks = nil, nil
	b.vsnap.Store(nil)
	b.asnap.Store(nil)
	b.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
	return true
}

// SetMuted reports that the source stopped (true) or resumed delivering
// media.
func (b *SourceBase) SetMuted(m bool) {
	b.mu.Lock()
	if b.muted == m || b.ended {
		b.mu.Unlock()
		return
	}
	b.muted = m
	fns := append([]func(bool){}, b.onMuted...)
	b.mu.Unlock()
	for _, fn := range fns {
		fn(m)
	}
}

// removeAt returns a new slice without element i (copy on write: readers
// may hold the old one). It never shares the old backing array, which
// still holds the removed element: append(s[:i:i], s[i+1:]...) keeps it
// alive (a zero-capacity slice still points at the array, and a removed
// last element stays in the array beyond the new length), so a removed
// sink and everything it references (a closed peer connection's
// pipeline) stayed reachable from a live track.
func removeAt[T any](s []T, i int) []T {
	if len(s) <= 1 {
		return nil
	}
	out := make([]T, 0, len(s)-1)
	out = append(out, s[:i]...)
	return append(out, s[i+1:]...)
}

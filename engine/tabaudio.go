package engine

import (
	"sync"
	"sync/atomic"
	"time"

	"browser/media/codec/audio/resample"
	"browser/media/mstream"
	"browser/platform"
)

// Tab audio for getDisplayMedia({audio: true}) of "this tab" (owner:
// PERM-UI). Every audio output stream a page opens (webHost.OpenAudio:
// media elements and Web Audio) goes through a tabAudioTap; while a tab
// audio source exists, what the page writes is converted to 48 kHz
// stereo into a bounded per-stream FIFO, and the source's clock mixes the
// FIFOs into 10 ms chunks. Without a source the tap only counts.

const (
	tabAudioRate     = 48000
	tabAudioChannels = 2
	tabAudioChunk    = tabAudioRate / 100                  // frames per 10 ms chunk
	tabAudioMaxFIFO  = tabAudioRate * 1                    // frames buffered per stream (1 s)
	tabAudioMaxTaps  = 64                                  // output streams followed per page
	tabAudioTick     = 10 * time.Millisecond               // mixing interval
	tabAudioMaxCatch = 20                                  // chunks mixed at most per tick (after a stall)
	tabAudioScratch  = tabAudioRate * 2 * tabAudioChannels // bound of one conversion
)

// tabAudioHub is a page's taps and tab audio sources. Goroutine-safe.
type tabAudioHub struct {
	active atomic.Int32 // live sources: taps convert only while > 0

	mu   sync.Mutex
	taps []*tabAudioTap
	srcs []*tabAudioSource
}

// tabAudioTap wraps one page output stream.
type tabAudioTap struct {
	platform.AudioStream
	hub      *tabAudioHub
	rate, ch int

	mu   sync.Mutex // fifo, rs, conv
	fifo []float32  // 48 kHz stereo, interleaved
	rs   *resample.Resampler
	conv []float32
	out  []float32
}

// tapAudio returns s with the page's tab audio tap (engine/media.go
// OpenAudio).
func (p *Page) tapAudio(s platform.AudioStream, rate, ch int) platform.AudioStream {
	if rate <= 0 || ch <= 0 {
		return s
	}
	h := &p.capt.tabAudio
	t := &tabAudioTap{AudioStream: s, hub: h, rate: rate, ch: ch}
	h.mu.Lock()
	if len(h.taps) >= tabAudioMaxTaps {
		h.mu.Unlock()
		return s
	}
	h.taps = append(h.taps, t)
	h.mu.Unlock()
	return t
}

func (t *tabAudioTap) Write(p []float32) (int, error) {
	if t.hub.active.Load() > 0 {
		t.push(p)
	}
	return t.AudioStream.Write(p)
}

func (t *tabAudioTap) Close() error {
	h := t.hub
	h.mu.Lock()
	for i, x := range h.taps {
		if x == t {
			h.taps = append(h.taps[:i:i], h.taps[i+1:]...)
			break
		}
	}
	h.mu.Unlock()
	return t.AudioStream.Close()
}

// push converts p (interleaved, t.rate x t.ch) to 48 kHz stereo into the
// FIFO, dropping the oldest frames past tabAudioMaxFIFO.
func (t *tabAudioTap) push(p []float32) {
	frames := len(p) / t.ch
	if frames <= 0 {
		return
	}
	if frames*tabAudioChannels > tabAudioScratch {
		frames = tabAudioScratch / tabAudioChannels
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cap(t.conv) < frames*tabAudioChannels {
		t.conv = make([]float32, frames*tabAudioChannels)
	}
	st := t.conv[:frames*tabAudioChannels]
	for i := 0; i < frames; i++ {
		l := p[i*t.ch]
		r := l
		if t.ch > 1 {
			r = p[i*t.ch+1]
		}
		st[2*i], st[2*i+1] = l, r
	}
	if t.rate != tabAudioRate {
		if t.rs == nil {
			t.rs = resample.New(tabAudioChannels, t.rate, tabAudioRate)
		}
		t.out = t.rs.Process(t.out[:0], st)
		st = t.out
	}
	t.fifo = append(t.fifo, st...)
	if over := len(t.fifo) - tabAudioMaxFIFO*tabAudioChannels; over > 0 {
		n := copy(t.fifo, t.fifo[over:])
		t.fifo = t.fifo[:n]
	}
}

// pull adds up to one chunk of the FIFO into dst (48 kHz stereo).
func (t *tabAudioTap) pull(dst []float32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := min(len(dst), len(t.fifo))
	for i := 0; i < n; i++ {
		dst[i] += t.fifo[i]
	}
	m := copy(t.fifo, t.fifo[n:])
	t.fifo = t.fifo[:m]
}

func (t *tabAudioTap) reset() {
	t.mu.Lock()
	t.fifo = t.fifo[:0]
	t.mu.Unlock()
}

// tabAudioSource is the audio track source of a tab capture.
type tabAudioSource struct {
	srcBase
	hub  *tabAudioHub
	stop chan struct{}
	once sync.Once
}

// newTabAudioSource starts mixing p's output into a source labelled
// label (the tab capture's).
func newTabAudioSource(p *Page, label string) *tabAudioSource {
	h := &p.capt.tabAudio
	s := &tabAudioSource{hub: h, stop: make(chan struct{})}
	s.kind = mstream.Audio
	s.label = label
	s.set = mstream.Settings{DeviceID: label, SampleRate: tabAudioRate, ChannelCount: tabAudioChannels,
		SampleSize: mstream.DefaultSampleSize, Latency: mstream.DefaultAudioLatency}
	h.mu.Lock()
	h.srcs = append(h.srcs, s)
	if h.active.Add(1) == 1 {
		for _, t := range h.taps {
			t.reset() // nothing older than the capture
		}
	}
	h.mu.Unlock()
	go s.run()
	return s
}

func (s *tabAudioSource) Stop() {
	s.once.Do(func() {
		close(s.stop)
		h := s.hub
		h.mu.Lock()
		for i, x := range h.srcs {
			if x == s {
				h.srcs = append(h.srcs[:i:i], h.srcs[i+1:]...)
				h.active.Add(-1)
				break
			}
		}
		h.mu.Unlock()
	})
	s.end()
}

// run mixes and delivers a 10 ms chunk per tick (catching up a little
// after a stall, never more than tabAudioMaxCatch chunks at once).
func (s *tabAudioSource) run() {
	tk := time.NewTicker(tabAudioTick)
	defer tk.Stop()
	buf := make([]float32, tabAudioChunk*tabAudioChannels)
	start := time.Now()
	var sent int64
	for {
		select {
		case <-s.stop:
			return
		case now := <-tk.C:
			due := int64(now.Sub(start) / tabAudioTick)
			if due-sent > tabAudioMaxCatch {
				sent = due - tabAudioMaxCatch
			}
			for ; sent < due; sent++ {
				clear(buf)
				s.hub.mu.Lock()
				taps := append([]*tabAudioTap(nil), s.hub.taps...)
				s.hub.mu.Unlock()
				for _, t := range taps {
					t.pull(buf)
				}
				at := start.Add(time.Duration(sent) * tabAudioTick)
				s.deliverAudio(&mstream.AudioChunk{Data: buf, SampleRate: tabAudioRate, Channels: tabAudioChannels, Captured: at})
			}
		}
	}
}

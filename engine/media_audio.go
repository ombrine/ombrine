package engine

// Page audio output: every stream a document opens (media elements and
// Web Audio contexts, through webHost.OpenAudio) is wrapped to watch for
// sound (Config.OnAudible, Chromium's "audible" tab state) and to apply
// the tab mute (Page.SetAudioMuted) without the page noticing: playback,
// clocks, muted and volume stay as they are; the samples written become
// silence.

import (
	"sync"
	"sync/atomic"
	"time"

	"browser/platform"
)

const (
	// audibleThreshold is the sample peak above which output counts as
	// sound (about -72 dBFS, Chromium's AudioStreamMonitor threshold).
	audibleThreshold = 2.5e-4
	// audibleHoldOff is how long output must stay silent before the page
	// is reported not audible (Chromium: 2 s).
	audibleHoldOff = 2 * time.Second
	audibleCheck   = 250 * time.Millisecond
)

type pageAudio struct {
	muted    atomic.Bool
	lastLoud atomic.Int64 // UnixNano of the last non-silent write
	audible  atomic.Bool

	mu      sync.Mutex
	timer   *time.Timer
	stopped bool
}

// SetAudioMuted mutes (or unmutes) all of the page's audio output,
// frames included, without pausing playback or changing muted/volume as
// script sees them (Chromium tab mute). Safe from any goroutine.
func (p *Page) SetAudioMuted(muted bool) { p.audio.muted.Store(muted) }

// AudioMuted reports the tab mute state.
func (p *Page) AudioMuted() bool { return p.audio.muted.Load() }

// Audible reports whether the page currently produces sound.
func (p *Page) Audible() bool { return p.audio.audible.Load() }

// noteLoud records non-silent output; the first one after a silence
// reports audible and starts the hold-off check.
func (pa *pageAudio) noteLoud(report func(bool)) {
	pa.lastLoud.Store(time.Now().UnixNano())
	if pa.audible.Load() {
		return
	}
	pa.mu.Lock()
	if pa.stopped || pa.audible.Load() {
		pa.mu.Unlock()
		return
	}
	pa.audible.Store(true)
	var check func()
	check = func() {
		pa.mu.Lock()
		if pa.stopped || !pa.audible.Load() {
			pa.mu.Unlock()
			return
		}
		if time.Since(time.Unix(0, pa.lastLoud.Load())) < audibleHoldOff {
			pa.timer = time.AfterFunc(audibleCheck, check)
			pa.mu.Unlock()
			return
		}
		pa.audible.Store(false)
		pa.mu.Unlock()
		if report != nil {
			report(false)
		}
	}
	pa.timer = time.AfterFunc(audibleCheck, check)
	pa.mu.Unlock()
	if report != nil {
		report(true)
	}
}

// stop ends the monitoring (page closed), reporting not audible.
func (pa *pageAudio) stop(report func(bool)) {
	pa.mu.Lock()
	pa.stopped = true
	if pa.timer != nil {
		pa.timer.Stop()
	}
	was := pa.audible.Swap(false)
	pa.mu.Unlock()
	if was && report != nil {
		report(false)
	}
}

// pageStream wraps one output stream of the page.
type pageStream struct {
	platform.AudioStream
	pa     *pageAudio
	report func(bool)
	quiet  []float32 // silence written while the tab is muted
}

func (p *Page) wrapAudio(s platform.AudioStream) platform.AudioStream {
	return &pageStream{AudioStream: s, pa: &p.audio, report: p.cfg.OnAudible}
}

func (s *pageStream) Write(p []float32) (int, error) {
	for _, v := range p {
		if v > audibleThreshold || v < -audibleThreshold {
			s.pa.noteLoud(s.report)
			break
		}
	}
	if s.pa.muted.Load() {
		if cap(s.quiet) < len(p) {
			s.quiet = make([]float32, len(p))
		}
		q := s.quiet[:len(p)]
		clear(q)
		return s.AudioStream.Write(q)
	}
	return s.AudioStream.Write(p)
}

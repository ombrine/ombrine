package engine

import (
	"strings"
	"sync"
	"testing"

	"browser/media/pipeline"
	"browser/platform"
	"browser/platform/headless"
)

// TestOpenAudioOffLoop: webapi calls MediaHost.OpenAudio from media
// goroutines (the pipeline's audio worker, an AudioContext's render
// goroutine), never from the page loop. The "no audio output device"
// warning touches loop-owned state (Page.audioWarned, the console
// counters of the top document), so it must reach the loop as a task.
// Under -race this failed when OpenAudio wrote those fields itself (race
// sweep 2026-12-24, found by TestSec3AutoplayCrossOriginFrameActivation:
// a <video> and an AudioContext opening outputs at once on a host
// without an audio device).
func TestOpenAudioOffLoop(t *testing.T) {
	old := openNormalAudio
	openNormalAudio = func(c platform.AudioConfig) (platform.AudioStream, error, error) {
		s, err := headless.NewAudioStream(c)
		return s, platform.ErrNoAudio, err
	}
	t.Cleanup(func() { openNormalAudio = old })

	tp := newTestPage(t, false)
	tp.load("data:text/html,<p>audio")
	var h *host
	tp.do(func(d *Doc) { h = d.ds.h })

	const n = 4
	var wg sync.WaitGroup
	streams := make([]pipeline.AudioStream, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := webHost{h}.OpenAudio(48000, 2)
			if err != nil {
				t.Error(err)
				return
			}
			streams[i] = s
		}()
	}
	// the loop logs meanwhile (console counters of the same document)
	for range 20 {
		tp.do(func(d *Doc) { h.Console("log", "tick") })
	}
	wg.Wait()
	for _, s := range streams {
		if s != nil {
			s.Close()
		}
	}
	count := func() int {
		c := 0
		for _, l := range tp.logs.get("warn ") {
			if strings.HasPrefix(l, "no audio output device") {
				c++
			}
		}
		return c
	}
	tp.waitFor("audio warning", func(*Doc) bool { return count() > 0 })
	tp.do(func(*Doc) {}) // let any further posted warning tasks run
	if c := count(); c != 1 {
		t.Errorf("%d \"no audio output device\" warnings, want 1", c)
	}
}

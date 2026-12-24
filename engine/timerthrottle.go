package engine

import (
	"time"

	"browser/webapi"
)

// Background timer throttling: the policy is webapi's (timerthrottle.go,
// Chromium's basic, CPU budget and intensive stages for hidden pages);
// the engine supplies what only it knows: the page's visibility for new
// documents (newWebWindow: Options.Hidden/HiddenSince), its own pages
// (Options.TimerThrottleExempt) and the page-wide activity that exempts
// a hidden page (webapi.ThrottleHost below).

// throttleRecentAudio mirrors webapi's kRecentAudioDelay: a page that
// made sound this recently is not throttled.
const throttleRecentAudio = 30 * time.Second

// lastAudible is when the page last produced sound (zero: never; now
// while it is audible). Goroutine-safe.
func (p *Page) lastAudible() time.Time {
	if p.audio.audible.Load() {
		return time.Now()
	}
	if ns := p.audio.lastLoud.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// throttleOptOut reports whether the page opted out of aggressive
// throttling: a document holds a live WebRTC connection
// (webapi.Window.ThrottleOptOut) or the page captures the camera, the
// microphone or the screen. Loop goroutine.
func (p *Page) throttleOptOut() bool {
	if st := p.CaptureState(); st.Camera || st.Microphone || st.Screen {
		return true
	}
	for _, ds := range p.allDocs() {
		if ds.unloaded {
			continue
		}
		if o, ok := ds.win.(interface{ ThrottleOptOut() bool }); ok && o.ThrottleOptOut() {
			return true
		}
	}
	return false
}

// realtimeActive reports whether the page does real-time work that
// background measures must not starve: it made sound in the last 30 s,
// holds a live WebRTC connection or captures media. Loop goroutine.
func (p *Page) realtimeActive() bool {
	if a := p.lastAudible(); !a.IsZero() && time.Since(a) < throttleRecentAudio {
		return true
	}
	return p.throttleOptOut()
}

// ThrottleActivity implements webapi.ThrottleHost.
func (h webHost) ThrottleActivity() (time.Time, bool) {
	ds := h.ds
	if ds == nil || ds.p == nil {
		return time.Time{}, false
	}
	return ds.p.lastAudible(), ds.p.throttleOptOut()
}

var _ webapi.ThrottleHost = webHost{}

// throttleOptions fills the timer throttling fields of a new document's
// window options: hidden from the start in a background tab, exempt
// for internal pages and the documents nested in them.
func (ds *docState) throttleOptions(o *webapi.Options) {
	p := ds.p
	o.Hidden = p.hidden
	if p.hidden {
		o.HiddenSince = p.hiddenSince()
	}
	o.TimerThrottleExempt = agentInternal(ds)
}

// hiddenSince is when the page was hidden (hiddentrim.go; zero:
// unknown, webapi then takes the window's creation time).
func (p *Page) hiddenSince() time.Time { return p.hidAt }

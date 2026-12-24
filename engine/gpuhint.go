package engine

import (
	"slices"
	"sync"
	"time"

	"browser/profile"
)

// The slow-3D hint: when a page's software WebGL is clearly struggling,
// the browser UI may offer to use the GPU for the site
// (Config.OnGPUHint; ui/gpuinfobar.go draws a dismissible bar). It is
// computed by the engine from its own rendering steps and never exposed
// to pages:
//
//   - A sample is taken at each rendering step (light or full) in which
//     a document of the page has animation frame callbacks to run and a
//     live software WebGL context (webapi Window.WebGLSoftwareLive),
//     that document being on the top-level document's site (a cross-site
//     frame would stay in software anyway, gpupolicy.go). The interval
//     between samples is the time the page takes to produce a WebGL
//     frame.
//   - The hint fires when the samples cover gpuHintWindow (4 s) and their
//     median interval is over gpuHintSlow (50 ms, under 20 frames per
//     second). A pause longer than gpuHintGap (no animation frame for
//     2 s), the tab going to the background or another top-level
//     document starts the window over.
//   - Never: in text mode, without a hook (headless, tools, text mode),
//     before the top-level document's load event, for a site that is
//     not an http(s) registrable domain, when the global setting is not
//     "Ask per site" (or BROWSER_GPU forces a mode), when the site has a
//     stored decision (allowed already, or "don't ask again"), when the
//     GPU helper is not available (GPUHelperAvailable), or more than once
//     per site per browser session (gpuHinted, whatever the answer).

const (
	gpuHintWindow     = 4 * time.Second
	gpuHintSlow       = 50 * time.Millisecond
	gpuHintGap        = 2 * time.Second
	gpuHintMaxSamples = 512
	maxGPUHintedSites = 4096
)

// GPUHint is the slow-3D hint for the UI (Config.OnGPUHint).
type GPUHint struct {
	// Site is the top-level document's registrable domain (a
	// profile.SiteKey) the permission would be stored for.
	Site string
}

// frameWindow holds the times of recent WebGL frames.
type frameWindow struct {
	ts []time.Time
}

func (f *frameWindow) reset() { f.ts = f.ts[:0] }

// add records a frame at t and reports whether the frames cover the
// window with a median interval over the threshold.
func (f *frameWindow) add(t time.Time) bool {
	if n := len(f.ts); n > 0 && (t.Sub(f.ts[n-1]) > gpuHintGap || t.Before(f.ts[n-1])) {
		f.reset() // a pause: start over
	}
	f.ts = append(f.ts, t)
	// keep one frame at or before the window's start, so the window is
	// covered exactly when the oldest kept frame is gpuHintWindow old
	drop := 0
	for drop+1 < len(f.ts) && t.Sub(f.ts[drop+1]) >= gpuHintWindow {
		drop++
	}
	if over := len(f.ts) - drop - gpuHintMaxSamples; over > 0 {
		drop += over
	}
	if drop > 0 {
		f.ts = append(f.ts[:0], f.ts[drop:]...)
	}
	if len(f.ts) < 2 || t.Sub(f.ts[0]) < gpuHintWindow {
		return false
	}
	// a median over the threshold needs more than half of the intervals
	// to be longer than it: impossible with this many frames
	if n := len(f.ts) - 1; time.Duration(n)*gpuHintSlow > 2*t.Sub(f.ts[0]) {
		return false
	}
	iv := make([]time.Duration, len(f.ts)-1)
	for i := range iv {
		iv[i] = f.ts[i+1].Sub(f.ts[i])
	}
	slices.Sort(iv)
	var med time.Duration
	if n := len(iv); n%2 == 1 {
		med = iv[n/2]
	} else {
		med = (iv[n/2-1] + iv[n/2]) / 2
	}
	return med > gpuHintSlow
}

// gpuHintState is a page's hint tracking (loop goroutine).
type gpuHintState struct {
	frames frameWindow
	top    *docState // the top-level document the frames belong to
}

// gpuHinted are the sites hinted in this browser session.
var gpuHinted struct {
	mu sync.Mutex
	m  map[string]bool
}

func gpuWasHinted(site string) bool {
	gpuHinted.mu.Lock()
	defer gpuHinted.mu.Unlock()
	return gpuHinted.m[site]
}

// gpuHintNow is the clock of the hint (tests).
var gpuHintNow = time.Now

// webglSoftware is implemented by script windows that report a live
// software WebGL context (webapi Window.WebGLSoftwareLive).
type webglSoftware interface{ WebGLSoftwareLive() bool }

// gpuHintFrame takes a sample before a rendering step (maybeRender).
func (p *Page) gpuHintFrame() {
	if p.cfg.OnGPUHint == nil || p.cfg.TextMode {
		return
	}
	h := &p.gpu.hint
	top := p.cur
	if top == nil || p.hidden {
		h.frames.reset()
		h.top = nil
		return
	}
	if h.top != top {
		h.frames.reset()
		h.top = top
	}
	if !gpuSiteOK(top.jsSite) || gpuWasHinted(top.jsSite) {
		return
	}
	presenting := func(d *docState) bool {
		if d.unloaded || d.jsSite != top.jsSite || !d.win.HasAnimationFrameCallbacks() {
			return false
		}
		w, ok := d.win.(webglSoftware)
		return ok && w.WebGLSoftwareLive()
	}
	found := presenting(top)
	if !found && len(top.frames) > 0 { // frames: allDocs allocates, so only then
		for _, d := range p.allDocs()[1:] {
			if presenting(d) {
				found = true
				break
			}
		}
	}
	if !found || !h.frames.add(gpuHintNow()) {
		return
	}
	h.frames.reset()
	p.gpuMaybeHint(top)
}

// gpuHintWanted reports whether the hint may be offered for site now,
// before the once-per-session rule.
func (p *Page) gpuHintWanted(site string) bool {
	if !gpuSiteOK(site) || EffectiveGPUMode(p.gpuGlobalPrefs()) != GPUModeAsk {
		return false
	}
	if GPUPermission(p.prefStore(), site) != profile.ToggleDefault {
		return false
	}
	if f := GPUHelperAvailable; f != nil && !f() {
		return false
	}
	return true
}

// gpuMaybeHint offers the hint for top's site.
func (p *Page) gpuMaybeHint(top *docState) {
	site := top.jsSite
	if !top.loadFired || !p.gpuHintWanted(site) {
		return
	}
	gpuHinted.mu.Lock()
	if gpuHinted.m[site] || len(gpuHinted.m) >= maxGPUHintedSites {
		gpuHinted.mu.Unlock()
		return
	}
	if gpuHinted.m == nil {
		gpuHinted.m = map[string]bool{}
	}
	gpuHinted.m[site] = true
	gpuHinted.mu.Unlock()
	fn := p.cfg.OnGPUHint
	p.safely("gpu hint", func() { fn(GPUHint{Site: site}) })
}

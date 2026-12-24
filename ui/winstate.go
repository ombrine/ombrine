package ui

import (
	"image"

	"browser/platform"
	"browser/profile"
)

// Window placement across restarts, as in Chromium: every window of the
// saved session records its normal (restored) bounds, whether it was
// maximized and the monitor it was on (profile.WindowGeometry), and
// opens with them again; with no session to restore, the first window
// opens like the window that last wrote the session
// (SessionState.LastWindow). Minimized windows come back normal, a
// fullscreen window comes back maximized or normal, whichever it was
// before. The backend (platform.OpenWith) fits the bounds into the work
// area of a monitor that still exists. Private windows write nothing; an
// explicit -w/-h (Config.RestoreGeometry false) wins over the saved
// size and state.
//
// The placement is read from the window (platform.Placer) when the
// session is written (every sessionSaveEvery and when the window
// closes), never per resize.

// minRestoreW, minRestoreH: a restored window's content is at least this
// big (UI px).
const (
	minRestoreW = platform.MinRestoreW
	minRestoreH = platform.MinRestoreH
)

// placementGeometry records the window's placement in sw: read from the
// window with read (session writes), else the last one read. False when
// the window does not report its placement.
func (b *Browser) placementGeometry(sw *profile.SessionWindow, read bool) bool {
	pl, ok := b.win.(platform.Placer)
	if !ok {
		return false
	}
	if read || !b.set.placeOK {
		p, ok := pl.Placement()
		if !ok {
			return b.set.placeOK && b.applyPlacement(sw, b.set.place)
		}
		b.set.place, b.set.placeOK = p, true
	}
	return b.applyPlacement(sw, b.set.place)
}

// applyPlacement converts a window placement for the session file.
func (b *Browser) applyPlacement(sw *profile.SessionWindow, p platform.Placement) bool {
	g, ok := geometryFromPlacement(p, int(chromeH))
	if ok {
		sw.SetGeometry(g)
	}
	return ok
}

// geometryFromPlacement converts p (sizes in the units of Open, the
// height with the chrome) to session geometry (content size).
func geometryFromPlacement(p platform.Placement, chrome int) (profile.WindowGeometry, bool) {
	h := p.H - chrome
	if p.W <= 0 || h <= 0 || p.W > 1<<14 || h > 1<<14 {
		return profile.WindowGeometry{}, false
	}
	g := profile.WindowGeometry{Width: p.W, Height: h}
	if p.HasPos && abs(p.X) <= 1<<16 && abs(p.Y) <= 1<<16 {
		g.X, g.Y, g.HasPos = p.X, p.Y, true
	}
	// a minimized window comes back normal; a fullscreen one as it was
	// before (Placement.Maximized)
	g.Maximized = p.Maximized && !p.Minimized
	if d := p.Display; !d.Empty() && d.Dx() <= 1<<16 && d.Dy() <= 1<<16 && abs(d.Min.X) <= 1<<16 && abs(d.Min.Y) <= 1<<16 {
		g.Display = profile.SessionRect{X: d.Min.X, Y: d.Min.Y, W: d.Dx(), H: d.Dy()}
	}
	return g, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// openPlacement returns the size and open options of a window opening
// with saved geometry g (w, h: the size without it). Sizes are bounded
// (the profile already dropped out-of-range values); the backend fits
// the bounds to a monitor.
func openPlacement(g profile.WindowGeometry, w, h int) (int, int, platform.OpenOptions) {
	var o platform.OpenOptions
	if g.Width > 0 && g.Height > 0 {
		w, h = g.Width, g.Height
	}
	w = max(minRestoreW, min(w, 1<<14))
	h = max(minRestoreH, min(h, 1<<14))
	if g.HasPos && abs(g.X) <= 1<<16 && abs(g.Y) <= 1<<16 {
		o.X, o.Y, o.HasPos = g.X, g.Y, true
	}
	o.Maximized = g.Maximized
	if d := g.Display; d.W > 0 && d.H > 0 && d.W <= 1<<16 && d.H <= 1<<16 && abs(d.X) <= 1<<16 && abs(d.Y) <= 1<<16 {
		o.Display = image.Rect(d.X, d.Y, d.X+d.W, d.Y+d.H)
	}
	return w, h, o
}

// startupPlacement returns the size and open options of the first window
// of a run: the saved session's first window when the session will be
// restored (startup mode "restore", or always on phones), else the
// window that last wrote the session; w, h and no options without a
// saved placement (or in a private profile).
func startupPlacement(p *profile.Profile, w, h int) (int, int, platform.OpenOptions) {
	if p == nil || p.InMemory() {
		return w, h, platform.OpenOptions{}
	}
	st := p.LoadSessionState()
	if p.Prefs().Get().StartupMode == profile.StartupRestore || mobileRestore() {
		for _, sw := range st.Windows {
			if len(sw.Tabs) > 0 {
				if g := sw.Geometry(); g.Width > 0 && g.Height > 0 {
					return openPlacement(g, w, h)
				}
				break
			}
		}
	}
	if g := st.LastWindow; g.Width > 0 && g.Height > 0 {
		return openPlacement(g, w, h)
	}
	return w, h, platform.OpenOptions{}
}

// cascadeStep is the offset of a new window from the window it was
// opened from (Chromium's window tiling), in the backend's screen units.
const cascadeStep = 20

// cascadeGeometry returns the placement of a window opened from b during
// a run (Ctrl+N, a private window, a tab moved to a new window), as
// Chromium does: maximized on the same monitor when b is maximized, else
// b's normal size, cascadeStep down and right of b, back to the top left
// of the monitor when it would leave it. The backend then fits it into
// the work area. False when b does not report its placement (the
// default size and position are used).
func (b *Browser) cascadeGeometry() (profile.WindowGeometry, bool) {
	pl, ok := b.win.(platform.Placer)
	if !ok {
		return profile.WindowGeometry{}, false
	}
	p, ok := pl.Placement()
	if !ok {
		return profile.WindowGeometry{}, false
	}
	if p.Fullscreen {
		p.Fullscreen = false // the new window takes the state b had before
	}
	p.Minimized = false
	p.X, p.Y = cascadePos(p, cascadeStep)
	return geometryFromPlacement(p, int(chromeH))
}

// cascadePos returns the position of a window cascaded from p: step down
// and right, back to the monitor's top left (plus one step) when the
// window would cross the monitor's right or bottom edge. A maximized
// window keeps its normal position (it opens maximized on the same
// monitor).
func cascadePos(p platform.Placement, step int) (int, int) {
	if !p.HasPos || p.Maximized {
		return p.X, p.Y
	}
	x, y := p.X+step, p.Y+step
	if d := p.Display; !d.Empty() && (x+p.W > d.Max.X || y+p.H > d.Max.Y || x < d.Min.X || y < d.Min.Y) {
		x, y = d.Min.X+step, d.Min.Y+step
	}
	return x, y
}

// openWin opens a platform window for a new window of the run, at o when
// the platform can (newWinAt).
func (a *app) openWin(title string, w, h int, o platform.OpenOptions) (platform.Window, error) {
	if a.newWinAt != nil {
		return a.newWinAt(title, w, h, o)
	}
	return a.newWin(title, w, h)
}

// noteLastWindow records g as the placement a new window opens with
// when no session is restored (a.mu held).
func (a *app) noteLastWindow(g profile.WindowGeometry) {
	if g.Width > 0 && g.Height > 0 {
		a.lastWin = g
	}
}

// setWindowHidden follows a minimized (or fully hidden) window, as
// Chromium does: its current tab is hidden like a background tab (timer
// throttling, no painting, visibilityState "hidden") until the window is
// shown again. The tab switcher keeps its tab hidden either way.
func (b *Browser) setWindowHidden(hidden bool) {
	if b.winHidden == hidden {
		return
	}
	b.winHidden = hidden
	t := b.cur()
	if t == nil || t.page == nil || b.ph.sw.open {
		return
	}
	if hidden {
		b.snapTab(t) // framemem.go: before the engine frees its frame
	}
	t.page.SetVisible(!hidden)
	if !hidden {
		b.dirtyCh, b.dirtyPg = true, true
	}
}

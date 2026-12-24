package ui

import (
	"browser/platform"
)

// Screen geometry for the pages (engine.Config.Screen): the window's
// monitor, work area and outer frame in device pixels, read from the
// platform window (platform.ScreenInfoer) on the UI goroutine at start-up
// and after resize, scale, focus and screen events, and published in an
// atomic snapshot that page loops read.

// refreshScreen re-reads the window's screen geometry. When the monitor
// or its work area changed, every tab is told (media queries, the Screen
// "change" event); frame-only changes (window moves) are just published,
// since outerWidth and screenX are read live.
func (b *Browser) refreshScreen() {
	si, ok := platform.ScreenInfo{}, false
	if s, isS := b.win.(platform.ScreenInfoer); isS {
		si, ok = s.ScreenInfo()
	}
	if !ok || si.Monitor.Empty() {
		if b.screen.Load() != nil {
			b.screen.Store(nil)
			b.screenChangedTabs()
		}
		return
	}
	old := b.screen.Load()
	b.screen.Store(&si)
	if old == nil || old.Monitor != si.Monitor || old.Work != si.Work {
		b.screenChangedTabs()
	}
}

func (b *Browser) screenChangedTabs() {
	for _, t := range b.tabs {
		if t.page != nil {
			t.page.ScreenChanged()
		}
	}
}

// screenOf is engine.Config.Screen for tab t: the geometry of the window
// that currently owns it (a tab can move between windows). Goroutine-safe.
func screenOf(t *tab) func() (platform.ScreenInfo, bool) {
	return func() (platform.ScreenInfo, bool) {
		b := t.x.host.Load()
		if b == nil {
			return platform.ScreenInfo{}, false
		}
		si := b.screen.Load()
		if si == nil {
			return platform.ScreenInfo{}, false
		}
		return *si, true
	}
}

package ui

import (
	"browser/internal/androidenv"
	"browser/internal/iosenv"
	"browser/platform"
)

// Mobile viewport (engine/viewport.go): on a touch screen, pages get the
// mobile browser layout: <meta name="viewport">, a 980 CSS px layout
// viewport for pages without one, pinch zoom. Desktop windows keep
// the desktop layout.

// mobileViewport reports whether the window's pages get a mobile
// viewport (engine.Config.MobileViewport).
func (b *Browser) mobileViewport() bool {
	if androidenv.Active() || iosenv.Active() {
		return true
	}
	_, touch := b.win.(platform.TouchEventer)
	return touch
}

// The phone menu's "Desktop site" row (phone_layout.go): the tab's page
// ignores its meta viewport and uses the desktop User-Agent, then
// reloads.
func init() {
	phoneDesktopSite = func(b *Browser, t *tab) bool { return t.page != nil && t.page.DesktopSite() }
	phoneSetDesktopSite = func(b *Browser, t *tab, on bool) {
		if t.page == nil || t.page.DesktopSite() == on {
			return
		}
		t.page.SetDesktopSite(on)
		b.userAction(t).Reload()
	}
}

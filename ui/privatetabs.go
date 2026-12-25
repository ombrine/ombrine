package ui

import (
	"net/url"

	"browser/download"
	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Private tabs inside a regular window on single-window platforms
// (Android, phone_layout.go). Desktop platforms open separate private
// windows (windows.go); Android has one Activity and one Browser window,
// so private tabs live alongside regular tabs with the same privacy
// guarantees:
//
//   - all open private tabs share one in-memory private profile and
//     network loader (app.acquirePrivate), with regular bookmarks and
//     settings linked via profile.LinkRegular;
//   - when the last private tab closes, app.releasePrivate drops the
//     in-memory profile, clears network state and closes the private
//     download list;
//   - private tabs are never written to session.json, never recorded in
//     recently closed tabs, never store favicons, site zoom, site toggles
//     or element-picker rules in the regular profile, never snapshot for
//     thumbnails, and set FLAG_SECURE (platform.WindowSecurer) while
//     visible.

// privTabsState holds per-window state for private tabs.
type privTabsState struct {
	next   bool              // newTabWith creates a private tab when true
	prof   *profile.Profile  // non-nil while this window holds >= 1 private tab
	count  int               // number of open private tabs in this window
	dl     *download.Manager // in-memory download manager for private tabs
	secure bool              // last value sent to WindowSecurer
}

// canOpenPrivateTabs reports whether this window can open in-window
// private tabs (single-window platforms in a regular profile).
func (b *Browser) canOpenPrivateTabs() bool {
	return singleWindowPlatform() && !b.cfg.Private && !b.privateWindow() && b.app != nil
}

// isTabPrivate reports whether tab t runs in a private browsing session
// (either in a private window or as a private tab in a regular window).
func (b *Browser) isTabPrivate(t *tab) bool {
	return b.cfg.Private || b.privateWindow() || (t != nil && t.priv)
}

// curPrivate reports whether the currently active tab is private.
func (b *Browser) curPrivate() bool {
	return b.isTabPrivate(b.cur())
}

// hasPrivateTabs reports whether any open tab in b is an in-window
// private tab.
func (b *Browser) hasPrivateTabs() bool {
	return b.privTabs.count > 0
}

// privateTabProfile returns the shared in-memory profile and network
// loader for private tabs when one is active.
func (b *Browser) privateTabProfile() (*profile.Profile, *netload.Loader, bool) {
	if b.privTabs.prof == nil || b.app == nil {
		return nil, nil, false
	}
	b.app.mu.Lock()
	ps := b.app.priv
	b.app.mu.Unlock()
	if ps == nil || ps.prof != b.privTabs.prof {
		return nil, nil, false
	}
	return ps.prof, ps.loader, true
}

// acquirePrivateTab acquires a reference to the run's shared private
// profile for a newly opened private tab.
func (b *Browser) acquirePrivateTab() bool {
	if b.app == nil {
		return false
	}
	p := b.app.acquirePrivate()
	b.privTabs.prof = p
	b.privTabs.count++
	return true
}

// releasePrivateTab releases one private tab's reference. When the last
// private tab of the window closes, the private download manager closes
// and app.releasePrivate drops the in-memory profile once no private
// window or tab holds it.
func (b *Browser) releasePrivateTab() {
	if b.privTabs.count <= 0 {
		return
	}
	b.privTabs.count--
	p := b.privTabs.prof
	if b.privTabs.count == 0 {
		if b.privTabs.dl != nil {
			b.privTabs.dl.Close()
			b.privTabs.dl = nil
		}
		b.privTabs.prof = nil
	}
	if b.app != nil && p != nil {
		b.app.releasePrivate(p)
	}
}

// releaseAllPrivateTabs releases every private tab reference when the
// window exits (windowDone).
func (b *Browser) releaseAllPrivateTabs() {
	for b.privTabs.count > 0 {
		b.releasePrivateTab()
	}
}

// privateTabDownloads returns the in-memory download manager for private
// tabs, creating it on first use. Downloaded files stay on disk, while
// the download history stays memory-only and is dropped when the last
// private tab closes.
func (b *Browser) privateTabDownloads() *download.Manager {
	if b.privTabs.dl != nil {
		return b.privTabs.dl
	}
	p, l, ok := b.privateTabProfile()
	if !ok {
		return nil
	}
	var protected []string
	if b.prof != nil {
		if d := b.prof.Dir(); d != "" {
			protected = append(protected, d)
		}
	}
	m := newDownloadManager(download.Config{
		Loader:        l,
		Dir:           func() string { return p.Prefs().Get().DownloadDir },
		Store:         p.DownloadHistory(),
		ProtectedDirs: protected,
		Private:       true,
	})
	publishDownloads(m)
	b.privTabs.dl = m
	return m
}

// tabDownloads returns the download manager for tab t (the in-memory
// private download manager for private tabs, else the window's manager).
func (b *Browser) tabDownloads(t *tab) *download.Manager {
	if t != nil && t.priv {
		if pm := b.privateTabDownloads(); pm != nil {
			return pm
		}
	}
	return b.dl.m
}

// withPrivateTab runs fn so that tabs opened inside it are private tabs.
func (b *Browser) withPrivateTab(fn func()) {
	saved := b.privTabs.next
	b.privTabs.next = true
	defer func() { b.privTabs.next = saved }()
	fn()
}

// newPrivateTab opens a private tab navigating to u (empty for blank).
func (b *Browser) newPrivateTab(u string) *tab {
	if !b.canOpenPrivateTabs() {
		return b.newTab(u)
	}
	var t *tab
	b.withPrivateTab(func() { t = b.newTab(u) })
	return t
}

// openNewPrivateTab opens a new private tab on about:newtab and focuses
// the address bar.
func (b *Browser) openNewPrivateTab() *tab {
	t := b.newPrivateTab("")
	if t == nil {
		return nil
	}
	b.loadNewTabPage(t)
	b.focusAddress()
	return t
}

// openLinkInPrivateTab opens an http(s) link in a new private tab with
// no initiator (no referrer, no opener's site for cookies).
func (b *Browser) openLinkInPrivateTab(link string) {
	if !b.canOpenPrivateTabs() {
		return
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return
	}
	b.withPrivateTab(func() {
		b.openTabFromPage(engine.NewTabRequest{URL: link})
	})
}

// closePrivateTabs closes all in-window private tabs. If every open tab
// was private, a fresh regular new tab page replaces them so the app
// stays open.
func (b *Browser) closePrivateTabs() {
	if !b.hasPrivateTabs() {
		return
	}
	if b.privTabs.count == len(b.tabs) {
		nt := b.newTab("")
		if nt != nil {
			b.loadNewTabPage(nt)
			if b.ph.sw.open {
				nt.page.SetVisible(false)
			}
		}
	}
	for _, t := range append([]*tab(nil), b.tabs...) {
		if !t.priv {
			continue
		}
		if i := b.tabIndex(t); i >= 0 {
			b.closeTab(i)
		}
		delete(b.ph.sw.thumbs, t)
	}
	if b.ph.sw.open {
		if c := b.cur(); c != nil {
			c.page.SetVisible(false)
		}
		L := b.swLayout()
		b.ph.sw.scroll = min(b.ph.sw.scroll, b.swMaxScroll(L))
		b.ph.sw.dirty = true
	}
	b.syncSecureWindow()
	b.dirtyCh = true
}

// syncSecureWindow updates FLAG_SECURE (platform.WindowSecurer) whenever
// private content enters or leaves the screen: active private tab, or
// tab switcher open while any private tab exists.
func (b *Browser) syncSecureWindow() {
	ws, ok := b.win.(platform.WindowSecurer)
	if !ok {
		return
	}
	on := b.curPrivate() || (b.tabSwitcherOpen() && b.hasPrivateTabs())
	if on == b.privTabs.secure {
		return
	}
	b.privTabs.secure = on
	ws.SetSecure(on)
}

// paintPrivateGlyph draws the hat-and-glasses private browsing glyph
// centred at (cx, cy).
func paintPrivateGlyph(p *painter, cx, cy float64, col gfx.Solid) {
	p.round(geom.RectXYWH(cx-7, cy-4, 14, 1.6), 0.8, col)
	p.round(geom.RectXYWH(cx-4.5, cy-8, 9, 4.5), 1.5, col)
	p.strokeRound(geom.RectXYWH(cx-7, cy+0.5, 5.5, 5.5), 2.75, 1.4, col)
	p.strokeRound(geom.RectXYWH(cx+1.5, cy+0.5, 5.5, 5.5), 2.75, 1.4, col)
	p.line(cx-1.5, cy+3, cx+1.5, cy+3, 1.2, col)
}

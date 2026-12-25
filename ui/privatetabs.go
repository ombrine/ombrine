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
	"browser/spell"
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
	next       bool                     // newTabWith creates a private tab when true
	prof       *profile.Profile         // non-nil while this window holds >= 1 private tab
	count      int                      // number of open private tabs in this window
	dl         *download.Manager        // in-memory download manager for private tabs
	dlStop     func()                   // stops publishDownloads goroutine for dl
	dlSession  map[int64]bool           // private downloads started in this private session
	dlStates   map[int64]download.State // last seen states of private downloads
	dlUnseen   bool                     // a private download finished since the bubble was open
	muted      map[string]bool          // in-memory muted sites for private tabs
	spell      *spell.Manager           // in-memory spell manager for private tabs
	spellUnsub func()                   // unsubscribes from spell
	lastFind   string                   // last find-in-page query for private tabs
	as         *assistWin               // isolated assistant panel state for private tabs
	secure     bool                     // last value sent to WindowSecurer
}

// syncAssistSession points b.as at the assistant panel state for the
// active tab's privacy mode so private and regular tabs never share
// live chats, conversations, confirmations or draft input.
func (b *Browser) syncAssistSession() {
	if b.as == nil {
		b.as = &b.asReg
	}
	want := &b.asReg
	if !b.cfg.Private && !b.privateWindow() && b.curPrivate() {
		if b.privTabs.as == nil {
			b.privTabs.as = &assistWin{}
		}
		want = b.privTabs.as
	}
	if b.as == want {
		return
	}
	b.as = want
	if b.as.confirm != nil && !b.as.open {
		b.as.open = true
	}
	b.as.dirty = true
	b.as.lay = nil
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
		if b.privTabs.dlStop != nil {
			b.privTabs.dlStop()
			b.privTabs.dlStop = nil
		}
		if b.privTabs.dl != nil {
			b.privTabs.dl.Close()
			b.privTabs.dl = nil
		}
		b.privTabs.dlSession = nil
		b.privTabs.dlStates = nil
		b.privTabs.dlUnseen = false
		b.privTabs.muted = nil
		b.privTabs.lastFind = ""
		if b.privTabs.spellUnsub != nil {
			b.privTabs.spellUnsub()
			b.privTabs.spellUnsub = nil
		}
		if b.privTabs.spell != nil {
			b.privTabs.spell = nil
			releaseSpell(p)
		}
		if b.privTabs.as != nil {
			b.stopAssistWin(b.privTabs.as)
			if b.as == b.privTabs.as {
				b.as = &b.asReg
				b.as.dirty = true
				b.as.lay = nil
			}
			b.privTabs.as = nil
		}
		b.privTabs.prof = nil
		if b.dl.lastPriv {
			b.closeDownloadsBubble()
			b.refreshDownloads()
		}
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
	if d, err := profile.DefaultDir(); err == nil {
		protected = append(protected, d)
	}
	if d, err := profile.DefaultCacheDir(); err == nil {
		protected = append(protected, d)
	}
	m := newDownloadManager(download.Config{
		Loader:         l,
		Dir:            func() string { return p.Prefs().Get().DownloadDir },
		AskWhereToSave: func() bool { return p.Prefs().Get().AskWhereToSave },
		AskSave: func(r download.SaveRequest) {
			if b.dl.s != nil && b.dl.s.window() != nil {
				b.postUser(func() { b.queueSaveDialog(r) })
			} else {
				r.Reply("", false)
			}
		},
		AskTabPermission: func(page any, origin string, decide func(allow, user bool)) {
			pg, _ := page.(*engine.Page)
			if pg == nil || b.dl.s == nil || b.dl.s.window() == nil {
				decide(false, false)
				return
			}
			b.postUser(func() {
				if t := b.tabOfPage(pg); t != nil {
					b.addTabDownloadPrompt(t, origin, decide)
				} else {
					decide(false, false)
				}
			})
		},
		Permissions: p.PermissionPrefs(),
		OneFreeDownload: func() bool {
			ps := p.Prefs()
			if b.prof != nil {
				ps = b.prof.Prefs()
			}
			return download.OneFreeDownload(ps)
		},
		Store:         p.DownloadHistory(),
		ProtectedDirs: protected,
		Private:       true,
		OnStart: func(it download.Item) {
			b.postUser(func() { b.privateDownloadStarted(it) })
		},
	})
	m.Subscribe(func() { b.post(func() { b.downloadsChanged(true) }) })
	b.privTabs.dlStop = publishDownloads(m)
	b.privTabs.dl = m
	return m
}

// tabDownloads returns the download manager for tab t (the in-memory
// private download manager for private tabs, else the window's manager).
// A private tab never falls back to the regular download manager.
func (b *Browser) tabDownloads(t *tab) *download.Manager {
	if t != nil && t.priv {
		return b.privateTabDownloads()
	}
	return b.dl.m
}

// existingTabDownloads returns the download manager for tab t without
// lazily creating the private download manager.
func (b *Browser) existingTabDownloads(t *tab) *download.Manager {
	if t != nil && t.priv {
		return b.privTabs.dl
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
// stays open (closing all but the last private tab first when at maxTabs).
func (b *Browser) closePrivateTabs() {
	if !b.hasPrivateTabs() {
		return
	}
	allPrivate := b.privTabs.count == len(b.tabs)
	var privs []*tab
	for _, t := range b.tabs {
		if t.priv {
			privs = append(privs, t)
		}
	}
	if allPrivate && len(privs) > 0 {
		for _, t := range privs[:len(privs)-1] {
			if i := b.tabIndex(t); i >= 0 {
				b.closeTab(i)
			}
			delete(b.ph.sw.thumbs, t)
		}
		if nt := b.newTab(""); nt != nil {
			b.loadNewTabPage(nt)
			if b.ph.sw.open {
				nt.page.SetVisible(false)
			}
		}
		last := privs[len(privs)-1]
		if i := b.tabIndex(last); i >= 0 {
			b.closeTab(i)
		}
		delete(b.ph.sw.thumbs, last)
	} else {
		for _, t := range privs {
			if i := b.tabIndex(t); i >= 0 {
				b.closeTab(i)
			}
			delete(b.ph.sw.thumbs, t)
		}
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
// private content enters or leaves the screen: active private tab, tab
// switcher open while any private tab exists, or tablet layout where
// inactive private tab titles remain visible in the tab strip.
func (b *Browser) syncSecureWindow() {
	ws, ok := b.win.(platform.WindowSecurer)
	if !ok {
		return
	}
	on := b.curPrivate() || (b.hasPrivateTabs() && (b.tabSwitcherOpen() || (singleWindowPlatform() && !b.phoneLayout())))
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

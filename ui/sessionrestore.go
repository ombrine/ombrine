package ui

import (
	"cmp"
	"slices"
	"time"

	"browser/profile"
)

// Session restore at startup (Prefs.StartupMode "restore"), crash
// recovery and reopening closed windows.
//
//   - Every window of the saved session opens again with its size, tab
//     groups and pinned tabs (when windows cannot be opened, as in tests
//     with a given platform window, the tabs of the other windows join
//     the first one).
//   - Only the active tab of each window loads. The other tabs start
//     discarded (discard.go) with their saved title and the favicon
//     stored for their site, and load, with their back/forward list and
//     without a new history visit, when first activated.
//   - When the session file is still marked running, the last session
//     ended uncleanly: in "restore" mode the windows come back with no
//     tab loaded (each window shows a new tab page in front of its
//     restored tabs) and an infobar offers to show the last active tab;
//     in the other modes the infobar offers to restore the session.
//   - The recently closed tabs (per window) and windows come back in
//     every mode.

// windowRestore is a window of a saved session for a new window
// (Config.restore).
type windowRestore struct {
	sw      profile.SessionWindow
	crashed bool
}

// loadSessionState reads the saved state (none in a private profile).
func (b *Browser) loadSessionState() profile.SessionState {
	if b.prof == nil || b.prof.InMemory() {
		return profile.SessionState{}
	}
	return b.prof.LoadSessionState()
}

// restoreStartup runs the session part of openStartupTabs: it reports
// whether it opened tabs (restore mode with a saved session).
func (b *Browser) restoreStartup(restoreMode bool) bool {
	st := b.loadSessionState()
	if a := b.app; a != nil {
		a.mu.Lock()
		a.closedWins = append([]profile.ClosedWindow(nil), st.ClosedWindows...)
		a.noteLastWindow(st.LastWindow) // winstate.go
		a.mu.Unlock()
	}
	var ws []profile.SessionWindow // the windows that had tabs
	var closed []profile.ClosedTab // the closed tabs of the others
	for _, w := range st.Windows {
		if len(w.Tabs) > 0 {
			ws = append(ws, w)
		} else {
			closed = append(closed, w.Closed...)
		}
	}
	crashed := st.Running && len(ws) > 0
	if mobileRestore() { // mobile.go: the system kills apps routinely
		restoreMode, crashed = true, false
	}
	if !restoreMode || len(ws) == 0 {
		// the recently closed tabs of every window come back in this one
		for _, w := range ws {
			closed = append(closed, w.Closed...)
		}
		b.setClosedTabs(closed)
		if crashed {
			st.Windows = ws
			b.showSessionBar(sessionBarOffer, st, nil) // sessionbar.go: "Restore tabs"
		}
		return false
	}
	b.restoreWindows(ws, crashed)
	if len(b.fx.closed) == 0 {
		b.setClosedTabs(closed)
	}
	return true
}

// restoreWindows opens ws: the first in b, the others in new windows (or
// in b when no window can be opened).
func (b *Browser) restoreWindows(ws []profile.SessionWindow, crashed bool) {
	for i, sw := range ws {
		if i == 0 {
			b.restoreWindowTabs(sw, crashed)
			continue
		}
		if b.canOpenWindows() {
			if _, err := b.openWindowWith(nil, nil, false, &windowRestore{sw: sw, crashed: crashed}); err == nil {
				continue
			}
		}
		b.restoreTabsInto(sw)
		b.fixTabOrder() // tabs_state.go: pinned tabs first, groups together
	}
}

// restoreWindowTabs opens the tabs of sw in b (a window being set up, or
// one that already has tabs) and its recently closed tabs. The active
// tab loads, unless crashed: then a new tab page is shown in front with
// the crash infobar.
func (b *Browser) restoreWindowTabs(sw profile.SessionWindow, crashed bool) {
	active := b.restoreTabsInto(sw)
	b.setClosedTabs(sw.Closed)
	switch {
	case active == nil:
		if len(b.tabs) == 0 {
			b.openNewTab()
		}
	case crashed:
		if t := b.openNewTab(); t != nil { // newtab.go
			b.showSessionBar(sessionBarCrash, profile.SessionState{}, active)
		}
	default:
		if i := b.tabIndex(active); i >= 0 {
			b.switchTab(i)
		}
	}
	b.finishRestore() // tabsession.go: pinned tabs first, groups together
}

// restoreTabsInto adds the tabs of sw to b, discarded, with their
// groups and pinned state, and returns the one that was active (nil if
// none was added).
func (b *Browser) restoreTabsInto(sw profile.SessionWindow) *tab {
	made := map[int]*tabGroup{}
	var active *tab
	for i, st := range sw.Tabs {
		t := b.newRestoredTab(st)
		if t == nil {
			break
		}
		b.restoreTabState(t, st, sw.Groups, made) // tabsession.go: pinned, group
		if i == sw.Active || active == nil {
			active = t
		}
	}
	return active
}

// newRestoredTab adds a discarded tab for a saved tab: its title, the
// favicon stored for its site, its URL and back/forward list; its page
// loads when the tab is first activated (restoreDiscarded). The tab is
// not activated. Nil when the window has maxTabs tabs.
func (b *Browser) newRestoredTab(st profile.SessionTab) *tab {
	if len(b.tabs) >= maxTabs {
		return nil
	}
	t := &tab{zoom: b.defaultZoom(), title: "New Tab"} // i18n:ignore: stored placeholder, translated when shown (tabTitle)
	t.x.host.Store(b)
	t.ctr.id = b.validContainer(st.Container) // containers.go
	if st.Title != "" {
		t.title = clipRunes(st.Title, maxTitleDisplay)
	}
	t.url = st.URL
	t.icon = b.iconFor(st.URL) // bookmarkbar.go: the favicon store
	t.x.sess, t.x.sessIdx = sessionToEngine(st)
	t.x.disc = &discardState{url: st.URL, title: t.title, at: time.Now(), restored: true}
	t.page = b.placeholderPage(t) // discard.go
	b.tabs = append(b.tabs, t)
	if len(b.tabs) == 1 {
		b.active = 0
	}
	return t
}

// setClosedTabs replaces the window's recently closed tabs by saved ones
// (sorted newest first).
func (b *Browser) setClosedTabs(cs []profile.ClosedTab) {
	if len(cs) == 0 {
		return
	}
	cs = slices.Clone(cs)
	slices.SortStableFunc(cs, func(x, y profile.ClosedTab) int { return cmp.Compare(y.ClosedAt, x.ClosedAt) })
	var out []closedTab
	for _, c := range cs {
		if len(out) >= maxClosedTabs {
			break
		}
		es, idx := sessionToEngine(c.SessionTab)
		out = append(out, closedTab{url: c.URL, title: clipRunes(c.Title, maxTitleDisplay), icon: b.iconFor(c.URL), index: c.Pos,
			sess: es, sessIdx: idx, at: time.UnixMilli(c.ClosedAt)})
	}
	b.fx.closed = out
}

// closedTabsSession returns the window's recently closed tabs for the
// session file.
func (b *Browser) closedTabsSession() []profile.ClosedTab {
	var out []profile.ClosedTab
	for _, c := range b.fx.closed {
		h, idx := sessionEntries(c.sess, c.sessIdx, c.url, c.title)
		out = append(out, profile.ClosedTab{SessionTab: profile.SessionTab{URL: c.url, Title: c.title, History: h, Index: idx},
			Pos: c.index, ClosedAt: c.at.UnixMilli()})
	}
	return out
}

// lastClosedWindow returns when the most recently closed window was
// closed (zero if none).
func (b *Browser) lastClosedWindow() time.Time {
	a := b.app
	if a == nil {
		return time.Time{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.closedWins) == 0 {
		return time.Time{}
	}
	return time.UnixMilli(a.closedWins[0].ClosedAt)
}

// closedWindows returns the recently closed windows, newest first.
func (b *Browser) closedWindows() []profile.ClosedWindow {
	a := b.app
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]profile.ClosedWindow(nil), a.closedWins...)
}

// reopenClosedWindow reopens entry i of the recently closed windows: in
// a new window, or in this one when no window can be opened.
func (b *Browser) reopenClosedWindow(i int) {
	a := b.app
	if a == nil {
		return
	}
	a.mu.Lock()
	if i < 0 || i >= len(a.closedWins) {
		a.mu.Unlock()
		return
	}
	cw := a.closedWins[i]
	a.closedWins = append(a.closedWins[:i:i], a.closedWins[i+1:]...)
	a.mu.Unlock()
	if b.canOpenWindows() {
		if _, err := b.openWindowWith(nil, nil, false, &windowRestore{sw: cw.SessionWindow}); err == nil {
			return
		}
	}
	if active := b.restoreTabsInto(cw.SessionWindow); active != nil {
		b.switchTab(b.tabIndex(active))
		b.finishRestore()
	}
}

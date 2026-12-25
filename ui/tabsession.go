package ui

import (
	"math"
	"slices"
	"sync/atomic"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// Session state of the windows: each tab's entry (pinned state, group,
// back/forward list), every window's part of the session, and the
// recently closed windows. The session is written by settings.go and
// restored by sessionrestore.go.

// sessionTab returns the session entry of t, adding t's group to
// s.Groups; idx maps the groups already added to their 1-based index.
func (b *Browser) sessionTab(s *profile.Session, idx map[*tabGroup]int, t *tab) profile.SessionTab {
	st := profile.SessionTab{URL: t.url, Title: t.title, Pinned: t.x.pinned, Container: t.ctr.id}
	if t.x.disc != nil {
		st.URL, st.Title = t.x.disc.url, t.x.disc.title
	}
	st.History, st.Index = sessionEntries(t.x.sess, t.x.sessIdx, st.URL, st.Title)
	if g := t.x.group; g != nil && !t.x.pinned {
		n, ok := idx[g]
		if !ok && len(s.Groups) < profile.MaxSessionGroups {
			s.Groups = append(s.Groups, profile.SessionGroup{Title: g.title, Color: groupColors[max(0, min(g.color, len(groupColors)-1))].name, Collapsed: g.collapsed})
			n, ok = len(s.Groups), true
			idx[g] = n
		}
		if ok {
			st.Group = n
		}
	}
	return st
}

// restoreTabState gives a restored tab its pinned state and group; made
// maps session group numbers to the groups created so far. Call
// fixTabOrder once all tabs are restored.
func (b *Browser) restoreTabState(t *tab, st profile.SessionTab, groups []profile.SessionGroup, made map[int]*tabGroup) {
	if st.Pinned {
		t.x.pinned = true
		return
	}
	if st.Group <= 0 || st.Group > len(groups) {
		return
	}
	g := made[st.Group]
	if g == nil {
		sg := groups[st.Group-1]
		g = &tabGroup{title: string(appendTitleRunes(nil, sg.Title)), color: groupColorIndex(sg.Color), collapsed: sg.Collapsed}
		made[st.Group] = g
	}
	t.x.group = g
}

// finishRestore restores the order invariants after a session restore;
// a collapsed group holding the active tab opens.
func (b *Browser) finishRestore() {
	b.fixTabOrder()
	if t := b.cur(); t != nil && t.x.group != nil {
		t.x.group.collapsed = false
	}
	b.tx.follow = true
}

// windowSession records sw as this window's part of the session and
// returns the state of every window of the run (in the order they
// opened) with the recently closed windows, marked running.
func (b *Browser) windowSession(sw profile.SessionWindow) profile.SessionState {
	a := b.app
	if a == nil {
		return profile.SessionState{Windows: []profile.SessionWindow{sw}, Running: true}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions == nil {
		a.sessions = map[*Browser]profile.SessionWindow{}
	}
	if !slices.Contains(a.sessOrder, b) {
		a.sessOrder = append(a.sessOrder, b) // (newApp adds every window)
	}
	a.sessions[b] = sw
	a.noteLastWindow(sw.Geometry()) // winstate.go
	out := profile.SessionState{Running: true, ClosedWindows: append([]profile.ClosedWindow(nil), a.closedWins...), LastWindow: a.lastWin}
	for _, w := range a.sessOrder {
		if ws, ok := a.sessions[w]; ok {
			out.Windows = append(out.Windows, ws)
		}
	}
	return out
}

// dropWindowSession removes a closed window's tabs from the session and,
// when it was closed with tabs open (not by closing or moving out its
// last tab), records it as recently closed (a.mu held; b's goroutine).
func (a *app) dropWindowSession(b *Browser) {
	if sw, ok := a.sessions[b]; ok && len(sw.Tabs) > 0 && len(b.tabs) > 0 {
		sw.Closed = nil
		a.closedWins = append([]profile.ClosedWindow{{SessionWindow: sw, ClosedAt: time.Now().UnixMilli()}}, a.closedWins...)
		if len(a.closedWins) > profile.MaxClosedWindows {
			a.closedWins = a.closedWins[:profile.MaxClosedWindows]
		}
	}
	delete(a.sessions, b)
	for i, w := range a.sessOrder {
		if w == b {
			a.sessOrder = slices.Delete(a.sessOrder, i, i+1) // (clears the vacated slot)
			break
		}
	}
}

// saveCleanExit writes the session once the last window has closed, as
// left by the windows' final writes but no longer marked running: the
// next start sees a clean exit. (Each window's final write cannot tell
// whether another window is closing at the same time.)
func (a *app) saveCleanExit() { a.saveExit(false) }

// saveExit writes the final session state for all windows still tracked
// in a.sessions; running=true marks an unclean exit (e.g. a fatal window
// backend error) so the next launch offers crash recovery.
func (a *app) saveExit(running bool) {
	if a.prof == nil || a.prof.InMemory() {
		return
	}
	a.mu.Lock()
	if a.sessions == nil {
		a.mu.Unlock()
		return // no window wrote a session
	}
	st := profile.SessionState{Running: running, ClosedWindows: append([]profile.ClosedWindow(nil), a.closedWins...), LastWindow: a.lastWin}
	for _, w := range a.sessOrder {
		if ws, ok := a.sessions[w]; ok {
			st.Windows = append(st.Windows, ws)
		}
	}
	a.mu.Unlock()
	_ = a.prof.SaveSessionState(st)
}

// windowGeometry records the window's content size in sw, in the units
// of Config.Width/Height, and, with pos, its screen position when the
// window system reports it. A window reporting its placement records
// that (winstate.go: normal bounds, maximized, monitor), read again with
// pos (session writes).
func (b *Browser) windowGeometry(sw *profile.SessionWindow, pos bool) {
	if b.placementGeometry(sw, pos) {
		return
	}
	r := b.set.openRatio
	if r == 0 {
		// the window was opened at Config.Width: its size tells whether
		// that was device or logical px
		r = 1
		if w := float64(b.cfg.Width); w > 0 && b.scale > 0 && math.Abs(float64(b.w)-w*b.scale) < math.Abs(float64(b.w)-w) {
			r = b.scale
		}
		b.set.openRatio = r
	}
	if b.w > 0 && b.h > 0 {
		sw.Width = int(math.Round(float64(b.w) / r))
		sw.Height = int(math.Round(float64(b.h)/r - chromeH))
		if sw.Height <= 0 {
			sw.Width, sw.Height = 0, 0
		}
	}
	if sp, ok := b.win.(platform.ScreenPositioner); ok && pos {
		sw.X, sw.Y, sw.HasPos = sp.ScreenPosition()
	}
}

// sessWatch keeps tab.sess up to date for one engine page: every URL or
// back/forward change asks the page for its session history; requests
// are coalesced (one outstanding, one more if something changed
// meanwhile), so a page calling pushState in a loop costs little.
type sessWatch struct {
	t           *tab
	gen         uint64 // tab.x.pageGen of the page
	page        atomic.Pointer[engine.Page]
	busy, dirty atomic.Bool
}

// changed runs on the page's event loop (engine callbacks).
func (w *sessWatch) changed() {
	p := w.page.Load()
	if p == nil || !w.busy.CompareAndSwap(false, true) {
		w.dirty.Store(true)
		return
	}
	p.SessionHistory(func(es []engine.SessionEntry, cur int) {
		w.t.postUser(func(b *Browser) {
			if w.t.x.pageGen.Load() == w.gen {
				w.t.x.sess, w.t.x.sessIdx = es, cur
			}
		})
		w.busy.Store(false)
		if w.dirty.Swap(false) {
			w.changed()
		}
	})
}

// sessionEntries converts a tab's session history for the session file:
// nothing unless the current entry is the tab's URL; POST results other
// than the current entry are left out (they cannot be reloaded without
// their body).
func sessionEntries(es []engine.SessionEntry, cur int, u, title string) ([]profile.SessionEntry, int) {
	if len(es) < 2 || cur < 0 || cur >= len(es) || es[cur].URL != u {
		return nil, 0
	}
	lo := max(0, min(cur-profile.MaxSessionHistory/2, len(es)-profile.MaxSessionHistory))
	hi := min(len(es), lo+profile.MaxSessionHistory)
	out := make([]profile.SessionEntry, 0, hi-lo)
	idx := 0
	for i := lo; i < hi; i++ {
		e := es[i]
		if i == cur {
			idx = len(out)
			out = append(out, profile.SessionEntry{URL: e.URL, Title: title})
			continue
		}
		if e.Post || e.URL == "" || e.URL == "about:blank" {
			continue
		}
		out = append(out, profile.SessionEntry{URL: e.URL, Title: e.Title})
	}
	if len(out) < 2 {
		return nil, 0
	}
	return out, idx
}

// sessionToEngine returns the engine session history of a saved tab
// (its back/forward entries, or only its URL).
func sessionToEngine(st profile.SessionTab) ([]engine.SessionEntry, int) {
	if len(st.History) > 1 && st.Index >= 0 && st.Index < len(st.History) && st.History[st.Index].URL == st.URL {
		es := make([]engine.SessionEntry, 0, len(st.History))
		for _, e := range st.History {
			es = append(es, engine.SessionEntry{URL: e.URL, Title: e.Title})
		}
		return es, st.Index
	}
	return []engine.SessionEntry{{URL: st.URL, Title: st.Title}}, 0
}

// restoreSavedHistory reloads t's page at u from the session history the
// tab had (a discarded, reopened or restored tab), as a history
// traversal that adds no visit: false if that history does not end at u.
// Entries other than the current one that were POST results are left
// out, and the current one is loaded with a GET: a restore never sends a
// form again (engine.Page.RestoreHistory keeps no request bodies).
func (b *Browser) restoreSavedHistory(t *tab, es []engine.SessionEntry, cur int, u string) bool {
	if len(es) == 0 || cur < 0 || cur >= len(es) || es[cur].URL != u {
		return false
	}
	out := make([]engine.SessionEntry, 0, len(es))
	idx := 0
	for i, e := range es {
		if i == cur {
			idx = len(out)
		} else if e.Post {
			continue
		}
		out = append(out, e)
	}
	t.x.sess, t.x.sessIdx = out, idx
	t.page.RestoreHistory(out, idx)
	return true
}

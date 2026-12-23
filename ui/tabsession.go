package ui

import (
	"sync/atomic"

	"browser/engine"
	"browser/profile"
)

// Session restore of pinned tabs and tab groups (the session itself is
// written and read by settings.go).

// sessionTab returns the session entry of t, adding t's group to
// s.Groups; idx maps the groups already added to their 1-based index.
func (b *Browser) sessionTab(s *profile.Session, idx map[*tabGroup]int, t *tab) profile.SessionTab {
	st := profile.SessionTab{URL: t.url, Title: t.title, Pinned: t.x.pinned}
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

// windowSession records s as this window's part of the session and
// returns the session of every window of the run, this window's active
// tab active. (A session holds one window: the tabs of all windows are
// restored into one.)
func (b *Browser) windowSession(s profile.Session) profile.Session {
	a := b.app
	if a == nil {
		return s
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions == nil {
		a.sessions = map[*Browser]profile.Session{}
	}
	if _, ok := a.sessions[b]; !ok {
		a.sessOrder = append(a.sessOrder, b)
	}
	a.sessions[b] = s
	if len(a.sessions) == 1 {
		return s
	}
	var out profile.Session
	for _, w := range a.sessOrder {
		ws, ok := a.sessions[w]
		if !ok {
			continue
		}
		toff, goff := len(out.Tabs), len(out.Groups)
		out.Groups = append(out.Groups, ws.Groups...)
		for _, st := range ws.Tabs {
			if st.Group > 0 {
				st.Group += goff
			}
			out.Tabs = append(out.Tabs, st)
		}
		if w == b {
			out.Active = toff + ws.Active
		}
	}
	return out
}

// dropWindowSession removes a closed window's tabs from the session
// (a.mu held).
func (a *app) dropWindowSession(b *Browser) {
	delete(a.sessions, b)
	for i, w := range a.sessOrder {
		if w == b {
			a.sessOrder = append(a.sessOrder[:i], a.sessOrder[i+1:]...)
			break
		}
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

// restoreTabHistory loads a restored tab (session restore) with its
// back/forward entries, as a history traversal: the restore adds no
// visits to the history (so entries the user deleted stay deleted).
func (b *Browser) restoreTabHistory(t *tab, st profile.SessionTab) {
	es := []engine.SessionEntry{{URL: st.URL, Title: st.Title}}
	idx := 0
	if len(st.History) > 1 && st.Index >= 0 && st.Index < len(st.History) && st.History[st.Index].URL == st.URL {
		es = es[:0]
		for _, e := range st.History {
			es = append(es, engine.SessionEntry{URL: e.URL, Title: e.Title})
		}
		idx = st.Index
	}
	t.x.sess, t.x.sessIdx = es, idx
	t.page.RestoreHistory(es, idx)
}

// restoreSavedHistory reloads t's page at u from the session history the
// tab had (a discarded or reopened tab): false if that history does not
// end at u.
func (b *Browser) restoreSavedHistory(t *tab, es []engine.SessionEntry, cur int, u string) bool {
	if len(es) == 0 || cur < 0 || cur >= len(es) || es[cur].URL != u {
		return false
	}
	t.x.sess, t.x.sessIdx = es, cur
	t.page.RestoreHistory(es, cur)
	return true
}

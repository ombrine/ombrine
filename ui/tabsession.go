package ui

import "browser/profile"

// Session restore of pinned tabs and tab groups (the session itself is
// written and read by settings.go).

// sessionTab returns the session entry of t, adding t's group to
// s.Groups; idx maps the groups already added to their 1-based index.
func (b *Browser) sessionTab(s *profile.Session, idx map[*tabGroup]int, t *tab) profile.SessionTab {
	st := profile.SessionTab{URL: t.url, Title: t.title, Pinned: t.x.pinned}
	if t.x.disc != nil {
		st.URL, st.Title = t.x.disc.url, t.x.disc.title
	}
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

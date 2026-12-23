package profile

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// Session restore: the open tabs of the last session (URLs, titles and
// each tab's back/forward entries; no form data, scroll positions or
// POST bodies), written on exit and read back on start when
// Prefs.StartupMode is StartupRestore. Private profiles keep nothing.

// Session limits.
const (
	MaxSessionTabs  = 500
	maxSessionURL   = 8 << 10
	maxSessionTitle = 1 << 10
	// MaxSessionHistory bounds the back/forward entries kept per tab
	// (around the current one); maxSessionHistBytes bounds the URLs and
	// titles of all tabs' entries, so the file stays well below what
	// LoadSession reads.
	MaxSessionHistory   = 25
	maxSessionHistBytes = 1 << 20
)

// SessionTab is one tab of a saved session.
type SessionTab struct {
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
	Group  int    `json:"group,omitempty"` // 1-based index into Session.Groups; 0: none
	// History is the tab's session history, oldest first, and Index the
	// current entry (whose URL is URL); empty: only URL.
	History []SessionEntry `json:"history,omitempty"`
	Index   int            `json:"index,omitempty"`
}

// SessionEntry is one back/forward entry of a saved tab.
type SessionEntry struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// SessionGroup is a tab group of a saved session (ui/tabgroups.go).
type SessionGroup struct {
	Title     string `json:"title,omitempty"`
	Color     string `json:"color,omitempty"` // colour name ("blue", "red", ...)
	Collapsed bool   `json:"collapsed,omitempty"`
}

// Session is a saved window.
type Session struct {
	Tabs   []SessionTab   `json:"tabs"`
	Active int            `json:"active"` // index into Tabs
	Groups []SessionGroup `json:"groups,omitempty"`
}

// Session group limits.
const (
	MaxSessionGroups    = 64
	maxSessionGroupName = 64
)

// cleanGroupColor keeps a colour name of lowercase letters only.
func cleanGroupColor(c string) string {
	if len(c) > 16 {
		return ""
	}
	for i := 0; i < len(c); i++ {
		if c[i] < 'a' || c[i] > 'z' {
			return ""
		}
	}
	return c
}

type sessionFile struct {
	Version int `json:"version"`
	Session
}

func (p *Profile) sessionPath() string { return filepath.Join(p.dir, "session.json") }

// sessionURLOK reports whether u is worth restoring: http(s), file and
// about: pages; never javascript:, data: or blob: URLs (state-carrying or
// script URLs are not reopened).
func sessionURLOK(u string) bool {
	if u == "" || len(u) > maxSessionURL {
		return false
	}
	for j := 0; j < len(u); j++ {
		if u[j] < 0x20 || u[j] == 0x7f {
			return false // control characters (NUL, CR, LF) never belong in a URL
		}
	}
	i := strings.IndexByte(u, ':')
	if i <= 0 {
		return false
	}
	switch strings.ToLower(u[:i]) {
	case "http", "https", "file", "about":
		return true
	}
	return false
}

func cleanSession(s Session) Session {
	out := Session{Tabs: make([]SessionTab, 0, min(len(s.Tabs), MaxSessionTabs))}
	histBudget := maxSessionHistBytes
	for i, g := range s.Groups {
		if i >= MaxSessionGroups {
			break
		}
		out.Groups = append(out.Groups, SessionGroup{Title: truncPref(g.Title, maxSessionGroupName), Color: cleanGroupColor(g.Color), Collapsed: g.Collapsed})
	}
	active := -1 // the active tab's index in out.Tabs
	for i, t := range s.Tabs {
		if len(out.Tabs) >= MaxSessionTabs {
			break
		}
		if !sessionURLOK(t.URL) {
			continue
		}
		if active < 0 && i >= s.Active {
			active = len(out.Tabs) // (the next one if the active tab was dropped)
		}
		group := t.Group
		if group < 0 || group > len(out.Groups) || t.Pinned {
			group = 0
		}
		st := SessionTab{URL: t.URL, Title: truncPref(t.Title, maxSessionTitle), Pinned: t.Pinned, Group: group}
		st.History, st.Index = cleanSessionHistory(t, &histBudget)
		out.Tabs = append(out.Tabs, st)
	}
	switch {
	case active >= 0:
		out.Active = active
	case s.Active >= 0 && len(out.Tabs) > 0:
		out.Active = len(out.Tabs) - 1
	}
	return out
}

// cleanSessionHistory returns the restorable back/forward entries of t
// (at most MaxSessionHistory around the current one) and the index of
// the current entry; none when the current entry is not t.URL, when
// only the current entry is left, or when budget (bytes of URLs and
// titles, shared by the tabs of a session) is used up.
func cleanSessionHistory(t SessionTab, budget *int) ([]SessionEntry, int) {
	h, idx := t.History, t.Index
	if len(h) < 2 || idx < 0 || idx >= len(h) || h[idx].URL != t.URL {
		return nil, 0
	}
	lo := max(0, min(idx-MaxSessionHistory/2, len(h)-MaxSessionHistory))
	hi := min(len(h), lo+MaxSessionHistory)
	var out []SessionEntry
	cur, size := 0, 0
	for i := lo; i < hi; i++ {
		e := h[i]
		if !sessionURLOK(e.URL) {
			if i == idx {
				return nil, 0
			}
			continue
		}
		e.Title = truncPref(e.Title, maxSessionTitle)
		size += len(e.URL) + len(e.Title) + 32
		if i == idx {
			cur = len(out)
		}
		out = append(out, e)
	}
	if len(out) < 2 || size > *budget {
		return nil, 0
	}
	*budget -= size
	return out, cur
}

// SaveSession records the open tabs (no-op in private profiles). An
// empty session clears the saved one.
func (p *Profile) SaveSession(s Session) error {
	if p.dir == "" {
		return nil
	}
	b, err := json.Marshal(sessionFile{Version: formatVersion, Session: cleanSession(s)})
	if err != nil {
		return err
	}
	p.sessionMu.Lock()
	defer p.sessionMu.Unlock()
	if p.closed {
		return nil // nothing is written after Close
	}
	return writeFileAtomic(p.sessionPath(), b)
}

// LoadSession returns the saved session (empty if none, unreadable or in
// a private profile).
func (p *Profile) LoadSession() Session {
	if p.dir == "" {
		return Session{}
	}
	b, err := readFileLimited(p.sessionPath(), 4<<20)
	if err != nil || b == nil {
		return Session{}
	}
	var f sessionFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		return Session{}
	}
	return cleanSession(f.Session)
}

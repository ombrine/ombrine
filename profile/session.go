package profile

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// Session restore: the open tabs of the last session (URLs and titles
// only; no form data, scroll positions or history), written on exit and
// read back on start when Prefs.StartupMode is StartupRestore. Private
// profiles keep nothing.

// Session limits.
const (
	MaxSessionTabs  = 500
	maxSessionURL   = 8 << 10
	maxSessionTitle = 1 << 10
)

// SessionTab is one tab of a saved session.
type SessionTab struct {
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
	Group  int    `json:"group,omitempty"` // 1-based index into Session.Groups; 0: none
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
	for i, g := range s.Groups {
		if i >= MaxSessionGroups {
			break
		}
		out.Groups = append(out.Groups, SessionGroup{Title: truncPref(g.Title, maxSessionGroupName), Color: cleanGroupColor(g.Color), Collapsed: g.Collapsed})
	}
	for i, t := range s.Tabs {
		if len(out.Tabs) >= MaxSessionTabs {
			break
		}
		if !sessionURLOK(t.URL) {
			if i < s.Active {
				s.Active--
			}
			continue
		}
		group := t.Group
		if group < 0 || group > len(out.Groups) || t.Pinned {
			group = 0
		}
		out.Tabs = append(out.Tabs, SessionTab{URL: t.URL, Title: truncPref(t.Title, maxSessionTitle), Pinned: t.Pinned, Group: group})
	}
	if s.Active >= 0 && s.Active < len(out.Tabs) {
		out.Active = s.Active
	}
	return out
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

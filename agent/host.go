// Package agent exposes the browser to AI agents through the Model
// Context Protocol (package mcp): tool definitions over engine pages
// (navigation, accessibility snapshots with element refs, screenshots,
// interaction, console/network/performance inspection, storage,
// emulation, PDF), agent sessions with permission scopes, the audit log,
// untrusted-content wrapping, and the headless browser that
// `browser -mcp` drives. The GUI's attached mode (package ui) implements
// Host for its own tabs.
//
// Security model: engine/SECURITY.md, "Agent control (MCP)". In short:
// everything a page produces is wrapped as untrusted data, tools never
// reach internal pages, every call is scoped, rate limited, bounded and
// audited, and attached sessions need the user's approval.
package agent

import (
	"context"
	"sort"
	"strings"

	"browser/download"
	"browser/engine"
	"browser/profile"
)

// Scope is a permission an agent session holds.
type Scope string

const (
	ScopeInspect      Scope = "inspect"       // read-only page inspection
	ScopeInteract     Scope = "interact"      // navigation, tabs, input, dialogs, emulation
	ScopeEval         Scope = "eval"          // JavaScript evaluation in pages
	ScopeStorage      Scope = "storage"       // read cookies and site storage
	ScopeStorageWrite Scope = "storage.write" // change cookies and site storage
	ScopeUpload       Scope = "upload"        // upload files from the allowed directory
	ScopeBrowserData  Scope = "browser_data"  // history, bookmarks, downloads
	ScopeAllTabs      Scope = "all_tabs"      // tabs the agent did not open (attached mode)
)

// AllScopes lists every scope in display order.
var AllScopes = []Scope{ScopeInspect, ScopeInteract, ScopeEval, ScopeStorage, ScopeStorageWrite, ScopeUpload, ScopeBrowserData, ScopeAllTabs}

// ScopeDescription is the user-facing text of a scope (approval dialogs).
func ScopeDescription(s Scope) string {
	switch s {
	case ScopeInspect:
		return "Read pages (snapshots, screenshots, console, network)"
	case ScopeInteract:
		return "Navigate, click, type and manage tabs"
	case ScopeEval:
		return "Run JavaScript in pages"
	case ScopeStorage:
		return "Read cookies and site storage"
	case ScopeStorageWrite:
		return "Change cookies and site storage"
	case ScopeUpload:
		return "Upload files from the allowed folder"
	case ScopeBrowserData:
		return "Search history, bookmarks and downloads"
	case ScopeAllTabs:
		return "Access all open tabs, not only tabs the agent opens"
	}
	return string(s)
}

// Scopes is a set of scopes.
type Scopes map[Scope]bool

// DefaultIsolatedScopes are the default scopes of a stdio session: read
// pages, navigate and interact. JavaScript evaluation (eval) and changing
// cookies and storage (storage.write) are opt-in (-mcp-eval,
// -mcp-storage-write or -mcp-scopes), and so is reading cookies and
// storage (storage), which cmd/browser adds on a temporary profile.
func DefaultIsolatedScopes() Scopes {
	return Scopes{ScopeInspect: true, ScopeInteract: true}
}

// ParseScopes parses a comma-separated scope list. "default" expands to
// DefaultIsolatedScopes, "all" to every scope; "-x" removes x. Unknown
// names are reported in bad.
func ParseScopes(list string) (s Scopes, bad []string) {
	s = Scopes{}
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		del := strings.HasPrefix(f, "-")
		f = strings.TrimPrefix(strings.TrimPrefix(f, "-"), "+")
		var set []Scope
		switch f {
		case "default":
			for k := range DefaultIsolatedScopes() {
				set = append(set, k)
			}
		case "all":
			set = AllScopes
		default:
			ok := false
			for _, k := range AllScopes {
				if string(k) == f {
					set, ok = []Scope{k}, true
				}
			}
			if !ok {
				bad = append(bad, f)
			}
		}
		for _, k := range set {
			if del {
				delete(s, k)
			} else {
				s[k] = true
			}
		}
	}
	return s, bad
}

// String lists the scopes, sorted, comma-separated.
func (s Scopes) String() string {
	var out []string
	for k, v := range s {
		if v {
			out = append(out, string(k))
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// Clone copies s.
func (s Scopes) Clone() Scopes {
	c := Scopes{}
	for k, v := range s {
		if v {
			c[k] = true
		}
	}
	return c
}

// Tab is one browsing context the tools may act on.
type Tab struct {
	ID         string // stable per tab ("t1", ...)
	Page       *engine.Page
	Rec        *Recorder // console/network/dialog capture; never nil
	Title, URL string
	Active     bool // the selected tab of its window
	AgentOwned bool // opened by an agent session
}

// Host is the browser the tools act on: the headless browser of
// `browser -mcp` (NewHeadless) or the GUI (package ui). Methods are
// called from MCP request goroutines and must be goroutine-safe.
type Host interface {
	// Tabs lists every tab, in display order.
	Tabs() []Tab
	// NewTab opens an agent-owned tab, makes it active and starts
	// loading url ("" = about:blank).
	NewTab(ctx context.Context, url string) (Tab, error)
	SelectTab(id string) error
	CloseTab(id string) error
	Profile() *profile.Profile
	// Downloads is the download manager (nil if downloads are off).
	Downloads() *download.Manager
	// SetViewport resizes tab id's viewport (CSS px). The GUI may refuse.
	SetViewport(id string, w, h int) error
	// SetUserAgent changes the user agent of tab id (reloading it). It may
	// refuse.
	SetUserAgent(id string, ua string) error
}

// Mode tells the controller whose browser it drives.
type Mode int

const (
	// Isolated: a browser the agent launched (stdio), normally with a
	// fresh temporary profile.
	Isolated Mode = iota
	// Attached: the user's running GUI browser and profile.
	Attached
)

func (m Mode) String() string {
	if m == Attached {
		return "attached"
	}
	return "isolated"
}

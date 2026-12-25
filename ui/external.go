package ui

import (
	"net/url"
	"strings"
	"sync"
	"weak"
)

// Requests from outside the windows, for cmd/browser: a quit asked for
// by a signal (SIGTERM, SIGINT, SIGHUP), and the URLs another launch of
// the browser on the same profile hands over (single instance, as
// Chromium: the second process exits). Both reach the run started last
// in the process.

// runningApp is the app of the latest Run (newApp), held weakly: an
// ended run's windows and tabs stay collectable (runleak_test.go).
var runningApp weakApp

type weakApp struct {
	mu sync.Mutex
	p  weak.Pointer[app]
}

func (w *weakApp) Store(a *app) {
	w.mu.Lock()
	w.p = weak.Make(a)
	w.mu.Unlock()
}

func (w *weakApp) Load() *app {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.p.Value()
}

// QuitAll closes every window of the running browser as Ctrl+Q does:
// pages get pagehide, visibilitychange and unload, the session is
// written, and Run returns. It reports whether a browser was running.
func QuitAll() bool {
	a := runningApp.Load()
	if a == nil || a.count() == 0 {
		return false
	}
	a.quitAll()
	return true
}

// OpenExternal opens URLs handed over by another launch: in new tabs of
// the most recently opened window, or, with none, a new window (Chromium
// on a second launch). Only http, https and file URLs open as addresses;
// any other text becomes a search, as typed into the address bar (the
// list comes from another process of the same user; still untrusted).
// It reports whether a browser was running to take them.
func OpenExternal(urls []string) bool {
	a := runningApp.Load()
	if a == nil {
		return false
	}
	wins := a.windows()
	if len(wins) == 0 {
		return false
	}
	w := wins[len(wins)-1]
	urls = append([]string(nil), urls...)
	w.postUser(func() {
		if len(urls) == 0 {
			w.openWindow(nil, nil)
			return
		}
		for _, u := range urls {
			w.openHandedOff(u)
		}
	})
	return true
}

// safeHandedOffFile reports whether p is a local file: URL (no remote
// authority and no UNC/backslash network share path that could trigger
// SMB/NTLM traffic on Windows).
func safeHandedOffFile(raw string, p *url.URL) bool {
	if p == nil || p.Path == "" {
		return false
	}
	if p.Host != "" && !strings.EqualFold(p.Host, "localhost") {
		return false
	}
	if strings.HasPrefix(p.Path, "//") || strings.Contains(p.Path, `\`) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(low, "file:////") || strings.Contains(low, `\`) {
		return false
	}
	return true
}

// openHandedOff opens one handed-over URL or text in a new tab (UI
// goroutine).
func (b *Browser) openHandedOff(text string) {
	u := ""
	if p, err := url.Parse(text); err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != "" {
		u = p.String()
	} else if err == nil && strings.EqualFold(p.Scheme, "file") {
		if !safeHandedOffFile(text, p) {
			return
		}
		u = p.String()
	} else {
		c := ClassifyInput(text)
		if c.Kind == InputURL || c.Kind == InputAmbiguous {
			u = webURL(c.URL)
		}
		if u == "" {
			u = b.searchFor(text)
		}
	}
	if u == "" {
		return
	}
	if t := b.newTab(u); t == nil { // the tab limit: use a regular tab if one exists
		t = b.cur()
		if t != nil && t.priv {
			for _, x := range b.tabs {
				if !x.priv {
					t = x
					break
				}
			}
		}
		if t != nil {
			b.navigateInput(t, u)
		}
	}
	b.dirtyCh = true
}

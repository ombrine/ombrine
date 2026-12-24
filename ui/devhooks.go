package ui

import (
	"context"
	"errors"
	"image"
	"sync"
	"time"
	"weak"

	"browser/engine"
	"browser/netload"
	"browser/platform"
)

// DevHooks let a developer tool drive a run like a person would and
// observe it: the long-session harness (cmd/soak) runs the real browser
// in headless windows, sends it keyboard and mouse input, and samples
// its tabs. The browser itself never sets them.
type DevHooks struct {
	// NewWindow opens the platform window of every window after the
	// first (Ctrl+N), as Config.Window is the first one's.
	NewWindow func(title string, w, h int) (platform.Window, error)
	// Loader is called with the run's network loader before any page
	// uses it (e.g. to route requests to a replay server).
	Loader func(*netload.Loader)
	// Started is called once, before the first window opens its tabs.
	Started func(*DevHandle)
}

// DevHandle observes a run (DevHooks.Started).
type DevHandle struct {
	a *app

	mu   sync.Mutex
	ids  map[weak.Pointer[tab]]uint64
	next uint64
}

// tabID returns a stable id for t (DevTab.ID).
func (h *DevHandle) tabID(t *tab) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil {
		h.ids = map[weak.Pointer[tab]]uint64{}
	}
	k := weak.Make(t)
	if id, ok := h.ids[k]; ok {
		return id
	}
	if len(h.ids) >= 1024 {
		for k := range h.ids {
			if k.Value() == nil {
				delete(h.ids, k)
			}
		}
	}
	h.next++
	h.ids[k] = h.next
	return h.next
}

// DevTab describes one tab.
type DevTab struct {
	ID            uint64 // stable for the tab's lifetime (it survives discards and moves)
	Window, Index int
	Active        bool // the active tab of its window
	Discarded     bool // discarded by the memory saver (placeholder page)
	Loading       bool
	URL, Title    string
	// Weight is engine.Page.MemoryWeight: what the memory governor
	// sees (DOM, decoded images and fonts, JS heaps).
	Weight     int64
	LastActive time.Time
	Page       *engine.Page
	// PageOrigin is the top-left corner of the page area in its
	// window (device px): below the chrome, right of vertical tabs.
	PageOrigin image.Point
}

// DevSnapshot is the state of every window's tabs.
type DevSnapshot struct {
	Windows int // windows that answered
	// Wins are the platform windows; DevTab.Window indexes them (nil: a
	// window that did not answer in time).
	Wins []platform.Window
	Tabs []DevTab
	// GovernorStops counts the tabs the memory governor stopped
	// (memgovernor.go) in the process.
	GovernorStops int
}

// Snapshot reads every window's tabs on their UI goroutines (at most
// agentUIWait per window). Windows that do not answer are skipped.
func (h *DevHandle) Snapshot(ctx context.Context) DevSnapshot {
	var s DevSnapshot
	for wi, w := range h.a.windows() {
		var tabs []DevTab
		var pw platform.Window
		if onWindow(ctx, w, func() {
			pw = w.win
			o := w.pageOrigin()
			for i, t := range w.tabs {
				tabs = append(tabs, DevTab{ID: h.tabID(t), Window: wi, Index: i, Active: i == w.active,
					Discarded: t.x.disc != nil, Loading: t.loading, URL: t.url, Title: t.title,
					LastActive: t.x.lastActive, Page: t.page, PageOrigin: o})
			}
		}) != nil {
			s.Wins = append(s.Wins, nil)
			continue
		}
		s.Wins = append(s.Wins, pw)
		s.Windows++
		for i := range tabs {
			tabs[i].Weight = tabs[i].Page.MemoryWeight()
		}
		s.Tabs = append(s.Tabs, tabs...)
	}
	gov.mu.Lock()
	s.GovernorStops = gov.stops
	gov.mu.Unlock()
	return s
}

var errDevTab = errors.New("ui: no such window or tab")

// onTab runs fn with window wi (index in Snapshot) on its UI goroutine.
func (h *DevHandle) onTab(ctx context.Context, wi, ti int, fn func(w *Browser)) error {
	ws := h.a.windows()
	if wi < 0 || wi >= len(ws) {
		return errDevTab
	}
	w := ws[wi]
	var bad bool
	if err := onWindow(ctx, w, func() {
		if bad = ti < 0 || ti >= len(w.tabs); !bad {
			fn(w)
		}
	}); err != nil {
		return err
	}
	if bad {
		return errDevTab
	}
	return nil
}

// Activate makes tab ti of window wi active, as a click on it in the
// tab strip does.
func (h *DevHandle) Activate(ctx context.Context, wi, ti int) error {
	return h.onTab(ctx, wi, ti, func(w *Browser) { w.switchTab(ti) })
}

// CloseTab closes tab ti of window wi, as its close button does (the
// page's beforeunload prompt included).
func (h *DevHandle) CloseTab(ctx context.Context, wi, ti int) error {
	return h.onTab(ctx, wi, ti, func(w *Browser) { w.closeTabAsk(ti) })
}

// devStart applies the run's DevHooks (first window only; run).
func (b *Browser) devStart() {
	d := b.cfg.Dev
	if d == nil || b.cfg.app != nil {
		return
	}
	if d.Loader != nil {
		d.Loader(b.loader)
	}
	if d.Started != nil {
		d.Started(&DevHandle{a: b.app})
	}
}

package ui

import (
	"context"
	"errors"
	"time"

	"browser/agent"
	"browser/download"
	"browser/profile"
)

// uiHost is the GUI's agent.Host: the tabs of the run's regular windows
// (private windows are never shown to agents). Methods run on MCP
// request goroutines; window state is read and changed on the window's
// UI goroutine (onWindow), with a timeout.
type uiHost struct{ aa *agentApp }

var _ agent.Host = (*uiHost)(nil)

var errAgentWindow = errors.New("the browser window is not responding")

// onWindow runs fn on w's UI goroutine and waits (at most agentUIWait or
// until ctx ends). fn must only write state the caller reads after a nil
// error.
func onWindow(ctx context.Context, w *Browser, fn func()) error {
	done := make(chan struct{})
	w.postUser(func() {
		defer close(done)
		fn()
	})
	t := time.NewTimer(agentUIWait)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		return errAgentWindow
	case <-ctx.Done():
		return ctx.Err()
	}
}

// windows returns the regular windows agents may use, the window the user
// used last first.
func (h *uiHost) windows() []*Browser {
	aa := h.aa
	all := aa.a.windows()
	aa.mu.Lock()
	last := aa.lastWin
	var out []*Browser
	for _, w := range all {
		if aa.closing[w] || w.privateWindow() {
			continue
		}
		if w == last {
			out = append([]*Browser{w}, out...)
		} else {
			out = append(out, w)
		}
	}
	aa.mu.Unlock()
	return out
}

// tabInfo describes t of window w (UI goroutine of w).
func (h *uiHost) tabInfo(w *Browser, t *tab, active bool) agent.Tab {
	aa := h.aa
	aa.mu.Lock()
	at := aa.tabForLocked(t)
	if at.page != t.page {
		at.page = t.page
	}
	aa.attachLocked(at)
	owned := at.owned
	aa.mu.Unlock()
	return agent.Tab{ID: at.id, Page: t.page, Rec: at.rec, Title: t.title, URL: t.url, Active: active, AgentOwned: owned}
}

// Tabs lists the tabs of every regular window (display order, the last
// used window first). In-window private tabs are excluded.
func (h *uiHost) Tabs() []agent.Tab {
	var out []agent.Tab
	for _, w := range h.windows() {
		w := w
		var ts []agent.Tab
		if onWindow(context.Background(), w, func() {
			for i, t := range w.tabs {
				if w.isTabPrivate(t) {
					continue
				}
				ts = append(ts, h.tabInfo(w, t, i == w.active))
			}
		}) == nil {
			out = append(out, ts...)
		}
	}
	return out
}

// NewTab opens an agent-owned tab in the window the user used last.
func (h *uiHost) NewTab(ctx context.Context, u string) (agent.Tab, error) {
	ws := h.windows()
	if len(ws) == 0 {
		return agent.Tab{}, errors.New("no browser window is open")
	}
	w := ws[0]
	var res agent.Tab
	var err error
	if e := onWindow(ctx, w, func() {
		t := w.newTab("")
		if t == nil {
			err = errors.New("too many tabs are open")
			return
		}
		aa := h.aa
		aa.mu.Lock()
		at := aa.tabForLocked(t)
		at.owned = true
		at.page = t.page
		aa.attachLocked(at)
		if at.att != nil {
			at.rec.SetDriven(true)
		}
		aa.mu.Unlock()
		if u != "" && u != "about:blank" {
			w.setAddrOptimistic(t, displayURL(u))
			w.userAction(t).Navigate(u)
		}
		res = h.tabInfo(w, t, true)
		w.dirtyCh = true
	}); e != nil {
		return agent.Tab{}, e
	}
	return res, err
}

// findTab runs fn on the UI goroutine of the window holding tab id.
func (h *uiHost) findTab(id string, fn func(w *Browser, i int)) error {
	h.aa.mu.Lock()
	var target *tab
	for t, at := range h.aa.tabs {
		if at.id == id {
			target = t
			break
		}
	}
	h.aa.mu.Unlock()
	if target == nil {
		return errors.New("no tab " + id)
	}
	for _, w := range h.windows() {
		w := w
		found := false
		if err := onWindow(context.Background(), w, func() {
			if i := w.tabIndex(target); i >= 0 && !w.isTabPrivate(target) {
				found = true
				fn(w, i)
			}
		}); err != nil {
			return err
		}
		if found {
			return nil
		}
	}
	return errors.New("no tab " + id)
}

// SelectTab makes tab id the active tab of its window.
func (h *uiHost) SelectTab(id string) error {
	return h.findTab(id, func(w *Browser, i int) {
		if i != w.active {
			w.switchTab(i)
		}
	})
}

// CloseTab closes tab id. The last tab of the last window is not closed
// (that would quit the browser): it is navigated to a blank page.
func (h *uiHost) CloseTab(id string) error {
	var err error
	if e := h.findTab(id, func(w *Browser, i int) {
		if len(w.tabs) == 1 && len(h.windows()) <= 1 {
			err = errors.New("the last tab of the browser cannot be closed")
			return
		}
		w.closeTab(i)
	}); e != nil {
		return e
	}
	return err
}

// Profile is the run's regular profile.
func (h *uiHost) Profile() *profile.Profile { return h.aa.prof }

// Downloads is the regular profile's download manager.
func (h *uiHost) Downloads() *download.Manager {
	for _, w := range h.windows() {
		w := w
		var m *download.Manager
		if onWindow(context.Background(), w, func() { m = w.dl.m }) == nil && m != nil {
			return m
		}
	}
	return nil
}

// SetViewport is refused: the GUI page area follows the window size.
func (h *uiHost) SetViewport(id string, w, hh int) error {
	return errors.New("the viewport of the browser window follows the window size; resize the window instead (viewport emulation is available in the isolated browser: browser -mcp)")
}

// SetUserAgent is refused in the GUI.
func (h *uiHost) SetUserAgent(id string, ua string) error {
	return errors.New("changing the user agent is not supported in the browser window")
}

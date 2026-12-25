package ui

import (
	"context"
	"errors"

	"browser/agent"
	"browser/download"
	"browser/profile"
)

// assistHost is the agent.Host of a window's assistant: only that
// window's tabs in the session's privacy mode (a regular assistant never
// sees private windows or in-window private tabs, and a private
// assistant never sees regular tabs). It reuses the agent control's tab
// registry (stable ids, recorders) and its UI-goroutine plumbing
// (agent_host.go).
type assistHost struct {
	w       *Browser
	uh      *uiHost
	private bool
}

var _ agent.Host = (*assistHost)(nil)

func newAssistHost(w *Browser) *assistHost {
	aa := w.ag.aa
	if aa == nil {
		return nil
	}
	return &assistHost{w: w, uh: aa.host, private: w.curPrivate()}
}

func (h *assistHost) Tabs() []agent.Tab {
	var ts []agent.Tab
	w := h.w
	if onWindow(context.Background(), w, func() {
		for i, t := range w.tabs {
			if w.isTabPrivate(t) != h.private {
				continue
			}
			ts = append(ts, h.uh.tabInfo(w, t, i == w.active))
		}
	}) != nil {
		return nil
	}
	return ts
}

// NewTab opens a tab in the window; it is marked as opened by the
// assistant (agent-owned) while the assistant acts.
func (h *assistHost) NewTab(ctx context.Context, u string) (agent.Tab, error) {
	w := h.w
	var res agent.Tab
	var err error
	if e := onWindow(ctx, w, func() {
		var t *tab
		switch {
		case h.private && (w.privateWindow() || w.cfg.Private):
			t = w.newTab("")
		case h.private:
			if !w.canOpenPrivateTabs() {
				err = errors.New("private tabs are not available in this window")
				return
			}
			w.withPrivateTab(func() { t = w.newTab("") })
		case w.privateWindow() || w.cfg.Private:
			err = errors.New("regular tabs are not available in a private window")
			return
		default:
			t = w.newTab("")
		}
		if t == nil {
			err = errors.New("too many tabs are open")
			return
		}
		if w.isTabPrivate(t) != h.private {
			if i := w.tabIndex(t); i >= 0 && len(w.tabs) > 1 {
				w.closeTab(i)
			}
			err = errors.New("tab privacy mode mismatch")
			return
		}
		aa := h.uh.aa
		aa.mu.Lock()
		at := aa.tabForLocked(t)
		at.owned = true
		at.page = t.page
		aa.attachLocked(at)
		aa.mu.Unlock()
		if u != "" && u != "about:blank" {
			w.setAddrOptimistic(t, displayURL(u))
			w.userAction(t).Navigate(u)
		}
		res = h.uh.tabInfo(w, t, true)
		w.dirtyCh = true
	}); e != nil {
		return agent.Tab{}, e
	}
	return res, err
}

// inWindow runs fn on the window's UI goroutine with the index of tab id.
func (h *assistHost) inWindow(id string, fn func(i int)) error {
	aa := h.uh.aa
	aa.mu.Lock()
	var target *tab
	for t, at := range aa.tabs {
		if at.id == id {
			target = t
			break
		}
	}
	aa.mu.Unlock()
	if target == nil {
		return errors.New("no tab " + id)
	}
	found := false
	if err := onWindow(context.Background(), h.w, func() {
		if i := h.w.tabIndex(target); i >= 0 && h.w.isTabPrivate(target) == h.private {
			found = true
			fn(i)
		}
	}); err != nil {
		return err
	}
	if !found {
		return errors.New("no tab " + id + " in this window")
	}
	return nil
}

func (h *assistHost) SelectTab(id string) error {
	return h.inWindow(id, func(i int) {
		if i != h.w.active {
			h.w.switchTab(i)
		}
	})
}

func (h *assistHost) CloseTab(id string) error {
	var err error
	if e := h.inWindow(id, func(i int) {
		if len(h.w.tabs) == 1 {
			err = errors.New("the last tab of the window cannot be closed")
			return
		}
		h.w.closeTab(i)
	}); e != nil {
		return e
	}
	return err
}

func (h *assistHost) Profile() *profile.Profile {
	if !h.private {
		if h.w.privateWindow() || h.w.cfg.Private {
			return nil
		}
		return h.w.prof
	}
	var p *profile.Profile
	if onWindow(context.Background(), h.w, func() {
		if h.w.privateWindow() || h.w.cfg.Private {
			p = h.w.prof
			return
		}
		if pp, _, ok := h.w.privateTabProfile(); ok {
			p = pp
		}
	}) == nil {
		return p
	}
	return nil
}

func (h *assistHost) Downloads() *download.Manager {
	var m *download.Manager
	if onWindow(context.Background(), h.w, func() {
		if h.private {
			if h.w.privateWindow() || h.w.cfg.Private {
				m = h.w.dl.m
			} else {
				m = h.w.privateTabDownloads()
			}
			return
		}
		if !h.w.privateWindow() && !h.w.cfg.Private {
			m = h.w.dl.m
		}
	}) == nil {
		return m
	}
	return nil
}

func (h *assistHost) SetViewport(id string, w, hh int) error {
	return errors.New("the viewport follows the window size")
}

func (h *assistHost) SetUserAgent(id string, ua string) error {
	return errors.New("changing the user agent is not supported")
}

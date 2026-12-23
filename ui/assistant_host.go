package ui

import (
	"context"
	"errors"

	"browser/agent"
	"browser/download"
	"browser/profile"
)

// assistHost is the agent.Host of a window's assistant: only that
// window's tabs (a private window's assistant never sees regular tabs
// and the other way round). It reuses the agent control's tab registry
// (stable ids, recorders) and its UI-goroutine plumbing (agent_host.go).
type assistHost struct {
	w  *Browser
	uh *uiHost
}

var _ agent.Host = (*assistHost)(nil)

func newAssistHost(w *Browser) *assistHost {
	aa := w.ag.aa
	if aa == nil {
		return nil
	}
	return &assistHost{w: w, uh: aa.host}
}

func (h *assistHost) Tabs() []agent.Tab {
	var ts []agent.Tab
	w := h.w
	if onWindow(context.Background(), w, func() {
		for i, t := range w.tabs {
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
		t := w.newTab("")
		if t == nil {
			err = errors.New("too many tabs are open")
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
		if i := h.w.tabIndex(target); i >= 0 {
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

func (h *assistHost) Profile() *profile.Profile { return h.w.prof }

func (h *assistHost) Downloads() *download.Manager {
	var m *download.Manager
	if onWindow(context.Background(), h.w, func() { m = h.w.dl.m }) == nil {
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

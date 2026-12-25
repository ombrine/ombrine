package engine

import (
	"strings"

	"browser/netload"
	"browser/webapi"
)

// OpenWindow implements webapi.WindowOpener (window.open). An existing
// browsing context of this page (_self, _parent, _top, a frame name) is
// navigated like a link with that target (navigation authority,
// javascript: rules) and returned; an empty URL does not navigate it.
// "_blank" and unknown names open a new tab through openTab (pop-ups site
// setting, sandbox popup rules, popup blocking) and return its context
// (popup.go), unless noopener; a name this page already opened a popup
// with reuses (navigates) that popup.
func (h webHost) OpenWindow(rawURL, target string, noopener bool) webapi.OpenedWindow {
	ds := h.ds
	emptyURL := strings.TrimSpace(rawURL) == ""
	if emptyURL {
		rawURL = "about:blank"
	}
	if strings.TrimSpace(target) == "" {
		target = "_blank"
	}
	t, newTab := ds.chooseTarget(target)
	if !newTab {
		if !emptyURL {
			ds.navigateNamed(target, navRequest{url: rawURL})
		}
		if noopener || t == nil || !allowedToNavigate(ds, t) {
			return webapi.OpenedWindow{}
		}
		if w, ok := t.win.(*webWindow); ok {
			return webapi.OpenedWindow{Local: w.Window}
		}
		return webapi.OpenedWindow{}
	}
	name := strings.TrimSpace(target)
	if !noopener && !strings.EqualFold(name, "_blank") {
		if r, ok := ds.p.relNamed(ds, name); ok {
			if !emptyURL {
				if u, err := netload.Resolve(ds.baseURL(), rawURL); err == nil && u != nil {
					r.Navigate(h, u.String(), false)
				}
			}
			r.Focus(h) // shown again (only with user activation)
			return webapi.OpenedWindow{Remote: r}
		}
	}
	if ds.windowOpenBlocked(rawURL) {
		return webapi.OpenedWindow{} // the site's pop-ups setting (popups.go)
	}
	isJS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "javascript:")
	if isJS || !ds.p.canOpenTabs() {
		ds.navigateNamed(target, navRequest{url: rawURL})
		return webapi.OpenedWindow{}
	}
	p := ds.p
	s := p.newPopupSnap(ds, noopener)
	p.rel.pending = s
	ds.openTab(rawURL) // takes p.rel.pending when it opens the tab
	taken := p.rel.pending == nil
	p.rel.pending = nil
	if !taken || noopener {
		return webapi.OpenedWindow{}
	}
	r := bcRef{s: s}
	p.relOpened(ds, name, r)
	return webapi.OpenedWindow{Remote: r}
}

// Opener implements webapi.OpenerHost: the opener of the page's top-level
// document (frames have none); null once it closed or was severed.
func (h webHost) Opener() webapi.RemoteWindow {
	ds := h.ds
	if ds.parent != nil {
		return nil
	}
	s := ds.p.rel.snap.Load()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	op, page := s.opener, s.page
	s.mu.Unlock()
	if op == nil || page != ds.p || op.Closed() {
		return nil
	}
	return *op
}

// Self implements webapi.OpenerHost.
func (h webHost) Self() webapi.RemoteWindow { return h.ds.p.relSelf(h.ds) }

// CloseSelf implements webapi.OpenerHost (window.close()): a top-level
// browsing context created by window.open closes (Config.OnScriptClose);
// any other is left open, as in Chromium.
func (h webHost) CloseSelf() {
	ds := h.ds
	if ds.parent != nil {
		return
	}
	s := ds.p.rel.snap.Load()
	if s == nil {
		ds.p.console("warn", "Scripts may close only the windows that were opened by them.")
		return
	}
	s.mu.Lock()
	ok, epoch := s.scriptOpened && s.page == ds.p, s.epoch
	s.mu.Unlock()
	if !ok {
		ds.p.console("warn", "Scripts may close only the windows that were opened by them.")
		return
	}
	s.requestClose(epoch)
}

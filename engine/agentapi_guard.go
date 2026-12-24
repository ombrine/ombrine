package engine

import (
	"net/url"
	"sync"
	"sync/atomic"
)

// Side-effect guard for automation (the AI assistant's consent at the
// browser's own boundary). A confirmation shown before an agent action
// cannot predict what the page's event handlers do once the input
// arrives (an href rewritten on mousedown, a script that submits a form,
// a link whose response is an attachment), so while an agent action
// runs the agent package arms a guard on the tab's page and the engine
// asks it right before such an effect starts:
//
//   - a page-initiated top-level navigation (link, location, refresh,
//     history traversal by script): AgentEffectNavigate;
//   - a form submission, any target (top level, frame, new tab):
//     AgentEffectSubmit;
//   - a new tab opened by the page (target=_blank, window.open):
//     AgentEffectNewTab;
//   - a download, page- or browser-initiated (a[download], an attachment
//     or unrenderable response, also in a frame): AgentEffectDownload.
//
// The guard runs on the page loop and may block it (a prompt), like
// AgentObserver.AgentDialog. Refused effects do not happen and leave a
// console error. Without a guard the cost is one atomic load.

// AgentEffectKind is the kind of a guarded side effect.
type AgentEffectKind string

const (
	AgentEffectNavigate AgentEffectKind = "navigate"
	AgentEffectSubmit   AgentEffectKind = "submit"
	AgentEffectNewTab   AgentEffectKind = "new-tab"
	AgentEffectDownload AgentEffectKind = "download"
)

// AgentEffect is a side effect a page is about to cause.
type AgentEffect struct {
	Kind   AgentEffectKind
	URL    string // absolute destination
	Method string // "GET" or "POST"
	Frame  bool   // in a subframe
}

type agentGuards struct {
	n   atomic.Int32
	mu  sync.Mutex
	seq int
	fns []agentGuardFn
}

type agentGuardFn struct {
	id int
	fn func(AgentEffect) bool
}

// AddAgentGuard arms fn until remove is called: every guarded effect of
// the page needs every armed guard to allow it. fn runs on the page
// loop goroutine. Goroutine-safe.
func (p *Page) AddAgentGuard(fn func(AgentEffect) bool) (remove func()) {
	g := &p.agent.guards
	g.mu.Lock()
	g.seq++
	id := g.seq
	g.fns = append(g.fns, agentGuardFn{id: id, fn: fn})
	g.n.Store(int32(len(g.fns)))
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			for i, f := range g.fns {
				if f.id == id {
					g.fns = append(g.fns[:i:i], g.fns[i+1:]...)
					break
				}
			}
			g.n.Store(int32(len(g.fns)))
			g.mu.Unlock()
		})
	}
}

// agentAllowEffect asks the armed guards (loop goroutine). A panicking
// guard refuses.
func (p *Page) agentAllowEffect(e AgentEffect) bool {
	g := &p.agent.guards
	if g.n.Load() == 0 {
		return true
	}
	g.mu.Lock()
	fns := append([]agentGuardFn(nil), g.fns...)
	g.mu.Unlock()
	if e.Method == "" {
		e.Method = "GET"
	}
	for _, f := range fns {
		if !agentGuardCall(f.fn, e) {
			what := map[AgentEffectKind]string{AgentEffectNavigate: "navigation", AgentEffectSubmit: "form submission",
				AgentEffectNewTab: "new tab", AgentEffectDownload: "download"}[e.Kind]
			shown := e.URL
			if u, err := url.Parse(e.URL); err == nil {
				shown = redactURL(u)
			}
			p.console("error", "The "+what+" to "+shown+" was blocked: the user did not allow it for the AI assistant's action")
			return false
		}
	}
	return true
}

func agentGuardCall(fn func(AgentEffect) bool, e AgentEffect) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return fn(e)
}

// agentAllowNav is the Page.navigate hook: page-initiated top-level
// navigations (form submissions are asked in navigateNamed, the first
// navigation of a page-opened tab in openTabRef).
func (p *Page) agentAllowNav(req *navRequest, u *url.URL) bool {
	if req.browserInitiated() || req.openerTab || req.formSubmit || u == nil {
		return true
	}
	return p.agentAllowEffect(AgentEffect{Kind: AgentEffectNavigate, URL: u.String(), Method: req.method})
}

// agentAllowSubmit is the navigateNamed hook for form submissions.
func (ds *docState) agentAllowSubmit(req *navRequest) bool {
	if !req.formSubmit || ds.p.agent.guards.n.Load() == 0 {
		return true
	}
	s := req.url
	if u, err := url.Parse(req.url); err == nil {
		if b := ds.baseURL(); b != nil {
			s = b.ResolveReference(u).String()
		}
	}
	return ds.p.agentAllowEffect(AgentEffect{Kind: AgentEffectSubmit, URL: s, Method: req.method, Frame: ds.parent != nil})
}

// agentDownloadRefused is the download hook (downloads.go): true when a
// guard refuses the download of u.
func (p *Page) agentDownloadRefused(u *url.URL, method string, frame bool) bool {
	if u == nil || p.agent.guards.n.Load() == 0 {
		return false
	}
	return !p.agentAllowEffect(AgentEffect{Kind: AgentEffectDownload, URL: u.String(), Method: method, Frame: frame})
}

package engine

import (
	"net/url"
	"time"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
)

// Content blocking, continued: which URL and page flags a document is
// filtered with (frames inherit their page's and their embedders'
// $elemhide / $generichide / $specifichide; about:blank, srcdoc, data:
// and blob: frames at any depth are filtered as their nearest ancestor
// with a web URL), and procedural cosmetic filters
// (contentblock/procedural.go): evaluated against the document after
// it changes, at most every cbProcInterval, within a node and text
// budget per pass; the elements a rule selects are hidden by the browser
// (cbHiddenProc: display none after the cascade, no DOM change) and shown
// again when the rule stops selecting them.

// cbProcState is a document's procedural filtering state (docCB.proc).
type cbProcState struct {
	procs     []*contentblock.Procedural
	hidden    map[*dom.Node]bool // elements hidden by procedural rules
	dirty     bool               // the document changed since the last pass
	scheduled bool               // a pass is queued
	last      time.Time          // when the last pass ran
	passes    int                // passes run (tests)
	truncated bool               // the last pass ran out of budget
}

const (
	cbProcInterval   = 250 * time.Millisecond
	cbProcFirstDelay = 30 * time.Millisecond
)

// cbOpaqueScheme reports URLs a document is not filtered by itself
// (about:blank, about:srcdoc, data:, blob:).
func cbOpaqueScheme(u *url.URL) bool {
	if u == nil {
		return true
	}
	switch u.Scheme {
	case "about", "data", "blob":
		return true
	}
	return false
}

// cbCosmetic computes the document's cosmetic filter state (and its page
// flags, ds.cb.flags, for its own frames). parent is the embedding
// document (nil for the top level).
func (ds *docState) cbCosmetic(parent *docState) *contentblock.Cosmetic {
	if ds.cb.page == nil {
		return nil
	}
	u, anc := ds.url, parent
	for cbOpaqueScheme(u) && anc != nil {
		u, anc = anc.url, anc.parent
	}
	if cbOpaqueScheme(u) {
		ds.cb.flags = contentblock.PageFlags{}
		return nil
	}
	var pu *url.URL
	var inh contentblock.PageFlags
	if anc != nil {
		pu, inh = anc.url, anc.cb.flags
	}
	c, fl := ds.cb.page.CosmeticFor(u, pu, inh)
	ds.cb.flags = fl
	return c
}

// cbProcInit takes the procedural rules of the document's cosmetic state
// (after cbInit or cbRefresh): elements hidden by the previous rules are
// shown again and a first pass is scheduled.
func (ds *docState) cbProcInit() {
	st := &ds.cb.proc
	for n := range st.hidden {
		ds.cbHide(n, cbHiddenProc, false)
	}
	st.hidden = nil
	st.procs = ds.cb.cosm.Procedurals()
	if len(st.procs) > 0 {
		st.dirty = true
		ds.cbProcSchedule()
	}
}

// cbProcMutation notes a change of the document.
func (ds *docState) cbProcMutation() {
	st := &ds.cb.proc
	if len(st.procs) == 0 {
		return
	}
	st.dirty = true
	ds.cbProcSchedule()
}

func (ds *docState) cbProcSchedule() {
	st := &ds.cb.proc
	if st.scheduled {
		return
	}
	st.scheduled = true
	d := cbProcFirstDelay
	if !st.last.IsZero() {
		if w := time.Until(st.last.Add(cbProcInterval)); w > d {
			d = w
		}
	}
	p := ds.p
	time.AfterFunc(d, func() {
		if !p.post("contentblock", ds.cbProcRun) {
			p.post("contentblock", func() { ds.cb.proc.scheduled = false })
		}
	})
}

// cbProcRun is one pass of the document's procedural rules.
func (ds *docState) cbProcRun() {
	st := &ds.cb.proc
	st.scheduled = false
	if ds.unloaded || ds.doc == nil || len(st.procs) == 0 || !st.dirty {
		return
	}
	st.dirty = false
	st.last = time.Now()
	st.passes++
	budget := contentblock.NewProcBudget()
	env := &contentblock.ProcEnv{Budget: budget}
	if ds.res != nil {
		env.Style = func(n *dom.Node) *css.ComputedStyle { return ds.res.Style(n) }
	}
	sel := map[*dom.Node]bool{}
	for _, pr := range st.procs {
		for _, n := range pr.Select(&ds.doc.Node, env) {
			sel[n] = true
		}
		if budget.Exhausted() {
			break
		}
	}
	st.truncated = budget.Exhausted()
	for n := range st.hidden {
		if !sel[n] || !n.IsConnected() {
			ds.cbHide(n, cbHiddenProc, false)
			delete(st.hidden, n)
		}
	}
	for n := range sel {
		if st.hidden[n] {
			continue
		}
		ds.cbHide(n, cbHiddenProc, true)
		if ds.cb.hidden[n]&cbHiddenProc != 0 {
			if st.hidden == nil {
				st.hidden = map[*dom.Node]bool{}
			}
			st.hidden[n] = true
		}
	}
}

// cbDestroy tells the blocker a top-level document is gone (requests
// without a Page are no longer counted for it).
func (ds *docState) cbDestroy() {
	if ds.parent == nil && ds.cb.page != nil {
		ds.cb.page.Close()
	}
}

// cbRelational restyles what a change at element t may (un)match through
// injected selectors that look beyond t's subtree: its following
// siblings ("##.marker + div") and, for :has() rules, its ancestors.
func (ds *docState) cbRelational(t *dom.Node) {
	sib, has := ds.cb.cosm.Relational()
	var nodes []*dom.Node
	if sib {
		n := 0
		for x := t.NextSibling; x != nil && n < 256; x = x.NextSibling {
			if x.Type == dom.ElementNode {
				nodes = append(nodes, x)
				n++
			}
		}
	}
	if has {
		for a, n := t.Parent, 0; a != nil && a.Type == dom.ElementNode && n < 64; a, n = a.Parent, n+1 {
			nodes = append(nodes, a)
		}
	}
	if len(nodes) > 0 {
		ds.res.InvalidateElements(nodes)
		ds.resGen++
		ds.p.dirty = true
	}
}

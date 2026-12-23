package engine

import (
	"browser/dom"
	"browser/layout"
)

// Doc gives Page.Do callbacks access to the current document. It is only
// valid inside the callback (on the loop goroutine).
type Doc struct{ ds *docState }

// Document returns the DOM (nil if none).
func (d *Doc) Document() *dom.Document {
	if d.ds == nil {
		return nil
	}
	return d.ds.doc
}

// URL returns the document URL.
func (d *Doc) URL() string {
	if d.ds == nil {
		return ""
	}
	return d.ds.urlString()
}

// Layout returns an up-to-date layout tree.
func (d *Doc) Layout() *layout.Tree {
	if d.ds == nil {
		return nil
	}
	return d.ds.layoutTree()
}

// Loaded reports whether the load event fired.
func (d *Doc) Loaded() bool { return d.ds != nil && d.ds.loadFired }

// Scroll returns the viewport scroll offset.
func (d *Doc) Scroll() (x, y float64) {
	if d.ds == nil {
		return 0, 0
	}
	return d.ds.scrollX, d.ds.scrollY
}

// Focus focuses n (as script focus() would).
func (d *Doc) Focus(n *dom.Node) {
	if d.ds != nil {
		d.ds.focus(n, false)
	}
}

// HistoryLen returns the session history length and current index.
func (d *Doc) HistoryLen() (n, idx int) {
	if d.ds == nil {
		return 0, -1
	}
	return len(d.ds.p.hist), d.ds.p.histIdx
}

// DebugState describes the loading state (diagnostics).
func (d *Doc) DebugState() string {
	ds := d.ds
	if ds == nil {
		return "no document"
	}
	pending := 0
	for _, e := range ds.images {
		if e.state == imgLoading {
			pending++
		}
	}
	sheets := 0
	for _, s := range ds.sheets {
		if !s.applied {
			sheets++
		}
	}
	return "url=" + ds.url.String() + " ready=" + ds.doc.ReadyState + " parseDone=" + boolStr(ds.parseDone) +
		" dcl=" + boolStr(ds.dclFired) + " load=" + boolStr(ds.loadFired) + " blockers=" + itoa(ds.loadBlockers) +
		" async=" + itoa(ds.asyncCount) + " deferred=" + itoa(len(ds.deferred)) + " imgPending=" + itoa(pending) +
		" sheetsPending=" + itoa(sheets) + " inflight=" + itoa(int(ds.p.fetch.inflight.Load()))
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

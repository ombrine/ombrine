package engine

import (
	"browser/dom"
	"browser/layout"
)

// Autofocus (HTML "autofocus candidates" / "flush autofocus candidates"):
// elements with the autofocus attribute inserted into the top-level
// document are candidates; the first rendering step that finds a
// focusable, rendered candidate focuses it, once per document. Nothing is
// focused when the user or a script already focused something, or when
// the URL fragment targets an element. Frames do not autofocus.

const maxAutofocusCandidates = 64

// noteAutofocus records n as an autofocus candidate (nodeInserted).
func (ds *docState) noteAutofocus(n *dom.Node) {
	if ds.autofocusDone || ds.parent != nil || len(ds.autofocus) >= maxAutofocusCandidates {
		return
	}
	if n.Namespace != dom.NamespaceHTML && n.Namespace != dom.NamespaceSVG && n.Namespace != dom.NamespaceMathML {
		return
	}
	if !n.HasAttribute("autofocus") {
		return
	}
	ds.autofocus = append(ds.autofocus, n)
}

// flushAutofocus runs in the rendering step, after layout.
func (ds *docState) flushAutofocus(tree *layout.Tree) {
	if ds.autofocusDone || len(ds.autofocus) == 0 || tree == nil || ds.unloaded {
		return
	}
	if f := ds.doc.Focused(); f != nil && f != ds.doc.Body() && f != ds.doc.DocumentElement() {
		ds.autofocus, ds.autofocusDone = nil, true // something has focus already
		return
	}
	if ds.url.Fragment != "" && ds.fragmentTarget() != nil {
		ds.autofocus, ds.autofocusDone = nil, true
		return
	}
	for len(ds.autofocus) > 0 {
		n := ds.autofocus[0]
		ds.autofocus = ds.autofocus[1:]
		if !n.IsConnected() || n.OwnerDocument != ds.doc || !n.IsFocusable() {
			continue
		}
		if _, ok := tree.BorderBox(n); !ok {
			continue // not being rendered
		}
		ds.autofocus, ds.autofocusDone = nil, true
		ds.focus(n, false)
		return
	}
}

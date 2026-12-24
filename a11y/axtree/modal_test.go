package axtree

import (
	"strings"
	"testing"

	"browser/a11y"
	"browser/dom"
)

// While a modal dialog is open only its subtree is exposed (Chromium
// ignores the inert rest of the page); closing it exposes the page again.
func TestModalDialogHidesPage(t *testing.T) {
	p := load(t, `<!DOCTYPE html><body><main><h1>Title</h1><button>Behind</button>
<div><dialog id=d><button>Inside</button></dialog></div></main></body>`)
	tr := New(Options{})
	p.doc.AddObserver(func(r dom.MutationRecord) { tr.NoteMutation(r) })
	p.doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) { tr.NoteState(n, c) })
	tr.Update(p.env())
	if s := dump(tr); !strings.Contains(s, "Behind") || strings.Contains(s, "Inside") {
		t.Fatalf("before:\n%s", s)
	}
	d := p.doc.GetElementByID("d")
	d.SetAttribute("open", "")
	d.SetModal(true)
	p.relayout()
	tr.Update(p.env())
	s := dump(tr)
	if strings.Contains(s, "Behind") || strings.Contains(s, "Title") || strings.Contains(s, "main") || !strings.Contains(s, `button "Inside"`) || !strings.Contains(s, "dialog") {
		t.Errorf("modal:\n%s", s)
	}
	modal := false
	tr.Walk(func(n *a11y.Node, dn *dom.Node, depth int) bool {
		if dn == d && n.States.Has(a11y.StateModal) {
			modal = true
		}
		return true
	})
	if !modal {
		t.Error("modal dialog lacks StateModal")
	}
	d.RemoveAttribute("open")
	p.relayout()
	tr.Update(p.env())
	if s := dump(tr); !strings.Contains(s, "Behind") || strings.Contains(s, "Inside") {
		t.Errorf("after close:\n%s", s)
	}
}

package layout

import (
	"testing"

	"browser/html"
	"browser/resource"
	"browser/style"
)

// TestFileInputLabel: a file input shows the label stored under
// FileLabelKey after a selection (also through Relayout's subtree
// reuse), and keeps its size.
func TestFileInputLabel(t *testing.T) {
	doc := html.ParseString(`<!doctype html><body style="font:16px sans-serif"><div><p>card</p><input type=file id=f></div>`, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	n := doc.GetElementByID("f")
	b := tr.boxOf[n]
	if b == nil || b.repl == nil || b.repl.label != noFileLabel {
		t.Fatalf("initial label: %+v", b)
	}
	before, _ := tr.BorderBox(n)
	n.SetUserData(FileLabelKey, "a very long file name that is wider than the control.txt")
	doc.BumpVersion()
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	b = tr.boxOf[n]
	if b == nil || b.repl == nil || b.repl.label != "a very long file name that is wider than the control.txt" {
		t.Fatalf("label after a selection: %+v", b)
	}
	if after, _ := tr.BorderBox(n); after != before {
		t.Errorf("box moved from %v to %v", before, after)
	}
	n.SetUserData(FileLabelKey, nil)
	doc.BumpVersion()
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if b := tr.boxOf[n]; b == nil || b.repl == nil || b.repl.label != noFileLabel {
		t.Fatalf("label after clearing: %+v", b)
	}
}

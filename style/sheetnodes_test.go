package style

import (
	"testing"

	"browser/html"
)

// SheetNodes is cached across mutations that cannot change the list and
// recomputed after those that can, however deep the sheet node is.
func TestSheetNodesCache(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><head><style>p{}</style><link rel=stylesheet href=a.css></head><body><div id=d><p id=p>x</p></div></body>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	doc.GetElementByID("p").SetAttribute("title", "t") // records start flowing
	check := func(step string, wantCached bool) {
		t.Helper()
		before := r.sheetNodeList
		got := r.SheetNodes()
		want := StyleSheetNodes(doc)
		if len(got) != len(want) {
			t.Fatalf("%s: %d sheet nodes, want %d", step, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: node %d differs", step, i)
			}
		}
		cached := len(before) > 0 && len(got) > 0 && &before[0] == &got[0]
		if wantCached && !cached {
			t.Errorf("%s: list recomputed, want the cached one", step)
		}
	}
	check("first", false)
	check("again", true)
	d, p := doc.GetElementByID("d"), doc.GetElementByID("p")
	p.SetAttribute("class", "x")
	d.AppendChild(doc.CreateElement("span"))
	styleAll(doc, r)
	check("unrelated mutations", true)

	wrap := doc.CreateElement("section")
	inner := doc.CreateElement("div")
	inner.AppendChild(doc.CreateElement("style"))
	wrap.AppendChild(inner)
	d.AppendChild(wrap)
	check("deep <style> inserted", false)
	link := doc.CreateElement("link")
	link.SetAttribute("href", "b.css")
	d.AppendChild(link)
	check("plain link", false)
	check("plain link again", true)
	link.SetAttribute("rel", "stylesheet")
	check("rel=stylesheet set", false)
	link.SetAttribute("rel", "alternate stylesheet")
	check("rel=alternate", false)
	d.RemoveChild(wrap)
	check("subtree removed", false)
	check("after removal", true)

	// an untracked resolver never caches
	u := NewResolver(doc)
	a, b := u.SheetNodes(), u.SheetNodes()
	if len(a) == 0 || &a[0] == &b[0] {
		t.Errorf("untracked resolver cached its sheet nodes")
	}
}

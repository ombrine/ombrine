package layout

import (
	"fmt"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// A row built detached (innerHTML on a fresh element) and appended to a
// list in a lang="en" document must not mark the tree's language dirty:
// the detached target's language ("") differs from the document's, but it
// has no boxes. Before, every such append disabled all reuse, so each
// scroll step of github's blame view laid out its 15k elements from
// scratch (dogfood round 2, restyle-large-dom-small-mutation).
func TestDetachedBuildKeepsReuse(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><html lang="en"><style>.row{display:flex}.row>span{padding:0 6px}</style><div id=list>`)
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, `<div class=row><span>%d</span><span>author</span><time>5 years ago</time></div>`, i)
	}
	sb.WriteString(`</div>`)
	vp := Viewport{W: 800, H: 600, DPR: 1}
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	list := doc.GetElementByID("list")
	for step := 0; step < 3; step++ {
		row := doc.CreateElement("div")
		row.SetAttribute("class", "row")
		s := doc.CreateElement("span")
		s.AppendChild(doc.CreateTextNode("+"))
		row.AppendChild(s) // a record on the detached row
		list.AppendChild(row)
		if cur.langDirty {
			t.Fatalf("step %d: appending a detached-built row marked the language dirty", step)
		}
		g := cur.guess()
		tr = Relayout(cur, doc, r, res, vp)
		cur = tr
		if tr.carried < 100 {
			t.Errorf("step %d: only %d subtrees carried", step, tr.carried)
		}
		if d := treeDiff(tr, layoutWith(doc, r, res, vp, nil, g, true)); d != "" {
			t.Fatalf("step %d: stale relayout: %s", step, d)
		}
	}
	// fresh nodes inserted where the language differs (a lang="fr"
	// element, a shadow root, whose content Lang() sees as "") have no
	// boxes to carry: still clean
	fr := doc.CreateElement("div")
	fr.SetAttribute("lang", "fr")
	fr.AppendChild(doc.CreateTextNode("é"))
	list.AppendChild(fr)
	host := doc.CreateElement("span")
	list.AppendChild(host)
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	sr.AppendChild(doc.CreateTextNode("5 years ago"))
	if cur.langDirty {
		t.Fatalf("fresh nodes marked the language dirty")
	}
	g := cur.guess()
	tr = Relayout(cur, doc, r, res, vp)
	cur = tr
	if d := treeDiff(tr, layoutWith(doc, r, res, vp, nil, g, true)); d != "" {
		t.Fatalf("fresh lang/shadow nodes: stale relayout: %s", d)
	}
	// moving a laid-out row into the French region does (its text was
	// shaped for "en")
	fr.AppendChild(list.FirstElementChild())
	if !cur.langDirty {
		t.Errorf("moving a row into a lang=fr element did not mark the language dirty")
	}
	g = cur.guess()
	tr = Relayout(cur, doc, r, res, vp)
	if d := treeDiff(tr, layoutWith(doc, r, res, vp, nil, g, true)); d != "" {
		t.Fatalf("moved row: stale relayout: %s", d)
	}
}

package style

import (
	"runtime"
	"testing"
	"weak"

	"browser/dom"
	"browser/html"
)

// The change log reports changed subtrees: a mutated element and its
// ancestors, a moved subtree (removed, then inserted elsewhere), and
// nothing for untouched siblings.
func TestChangeLogSubtrees(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><body><div id=a><p id=p><b id=b>x</b></p></div><div id=c><i id=i>y</i></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	id := doc.GetElementByID
	id("c").SetAttribute("lang", "en") // the first record starts tracking
	styleAll(doc, r)
	e := r.ChangeEpoch()
	id("b").SetAttribute("title", "t")
	for _, n := range []string{"b", "p", "a"} {
		if !r.SubtreeChangedSince(id(n), e) {
			t.Errorf("#%s not reported after a change below it", n)
		}
	}
	if r.SubtreeChangedSince(id("c"), e) || r.SubtreeChangedSince(id("i"), e) {
		t.Errorf("untouched subtree reported")
	}
	styleAll(doc, r)
	e = r.ChangeEpoch()
	p := id("p")
	p.Remove()
	id("c").AppendChild(p)
	if !r.SubtreeChangedSince(p, e) || !r.SubtreeChangedSince(id("b"), e) {
		t.Errorf("moved subtree not reported")
	}
	if !r.SubtreeChangedSince(id("a"), e) {
		t.Errorf("old parent not reported")
	}
}

// Removed and never-inserted elements are not kept alive by the change
// log (it pinned up to 2^17 detached subtrees, external review
// 2026-12-23), also across many epochs without a full reset.
func TestChangeLogReleasesDetached(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>.x b { color: red }</style><body><div id=box></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	box := doc.GetElementByID("box")
	const rounds, perRound = 8, 25
	var refs []weak.Pointer[dom.Node]
	for round := 0; round < rounds; round++ {
		r.ChangeEpoch()
		var added []*dom.Node
		for i := 0; i < perRound; i++ {
			d := doc.CreateElement("div")
			d.AppendChild(doc.CreateElement("b"))
			box.AppendChild(d)
			added = append(added, d)
			// a never-inserted element that script changes
			x := doc.CreateElement("span")
			x.SetAttribute("class", "x")
			x.AppendChild(doc.CreateElement("b"))
			x.FirstChild.SetAttribute("title", "t")
			refs = append(refs, weak.Make(d), weak.Make(x))
		}
		styleAll(doc, r)
		r.ChangeEpoch()
		for _, d := range added {
			d.SetAttribute("class", "x")
		}
		styleAll(doc, r)
		for _, d := range added {
			d.Remove()
		}
		styleAll(doc, r)
	}
	live := 0
	for try := 0; try < 5; try++ {
		runtime.GC()
		runtime.GC()
		live = 0
		for _, w := range refs {
			if w.Value() != nil {
				live++
			}
		}
		if live == 0 {
			break
		}
	}
	runtime.KeepAlive(r)
	runtime.KeepAlive(doc)
	if live > 0 {
		t.Fatalf("%d of %d removed or never-inserted elements still reachable after GC", live, len(refs))
	}
}

// The log stays bounded across epochs: entries older than the previous
// epoch are pruned, and queries for pruned epochs report a change.
func TestChangeLogPruned(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><body><div id=box></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	box := doc.GetElementByID("box")
	box.SetAttribute("lang", "en") // the first record starts tracking
	styleAll(doc, r)
	before := r.ChangeEpoch()
	var kids []*dom.Node
	for i := 0; i < 3000; i++ {
		d := doc.CreateElement("div")
		box.AppendChild(d)
		kids = append(kids, d)
	}
	styleAll(doc, r)
	old := r.ChangeEpoch()
	for i := 0; i < 4; i++ {
		kids[i].SetAttribute("title", "t")
		r.ChangeEpoch()
	}
	if n := len(r.changes.sub); n > minPruneLog {
		t.Errorf("change log holds %d entries after pruning", n)
	}
	if r.SubtreeChangedSince(kids[2000], old) {
		t.Errorf("element unchanged since %d reported", old)
	}
	if !r.SubtreeChangedSince(kids[2000], before) {
		t.Errorf("query for a pruned epoch must report a change")
	}
	e := r.ChangeEpoch()
	if r.SubtreeChangedSince(kids[2000], e) {
		t.Errorf("unchanged element reported for the latest epoch")
	}
}

// Child list records of a shadow root target the root, whose StyleParent is
// nil: the change log must still tag the host and its ancestors, or layout
// reuses the host's stale boxes.
func TestChangeLogShadowRootChildren(t *testing.T) {
	doc := html.ParseString(`<!doctype html><body><div id=wrap><div id=host></div></div><p id=other>o</p>`, html.ParseOptions{})
	host := doc.GetElementByID("host")
	wrap := doc.GetElementByID("wrap")
	other := doc.GetElementByID("other")
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(tag, txt string) *dom.Node {
		e := doc.CreateElement(tag)
		e.SetTextContent(txt)
		return e
	}
	a, b, c := mk("span", "a"), mk("b", "b"), mk("i", "c")
	sr.AppendChild(a)
	sr.AppendChild(b)
	sr.AppendChild(c)
	sr.AppendChild(doc.CreateTextNode("tail"))
	r := newFullyTracked(doc)
	styleAll(doc, r)
	other.SetAttribute("title", "t") // incremental tracking from here on
	check := func(what string, f func()) {
		t.Helper()
		sr.Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode {
				r.Style(n)
			}
			return true
		})
		styleAll(doc, r)
		ep := r.ChangeEpoch()
		f()
		if !r.SubtreeChangedSince(host, ep) || !r.SubtreeChangedSince(wrap, ep) || !r.SubtreeChangedSince(doc.Body(), ep) {
			t.Errorf("%s: host/wrap/body changed = %v/%v/%v, want all true", what,
				r.SubtreeChangedSince(host, ep), r.SubtreeChangedSince(wrap, ep), r.SubtreeChangedSince(doc.Body(), ep))
		}
		if r.SubtreeChangedSince(other, ep) {
			t.Errorf("%s: unrelated #other reported changed", what)
		}
	}
	check("remove middle element", func() { b.Remove() })
	check("remove last element", func() { c.Remove() })
	check("remove text", func() { sr.LastChild.Remove() })
	check("insert text", func() { sr.AppendChild(doc.CreateTextNode("new")) })
	check("change text", func() { sr.LastChild.SetData("changed") })
	check("insert element", func() { sr.AppendChild(mk("u", "u")) })
	check("clear", func() {
		for sr.FirstChild != nil {
			sr.FirstChild.Remove()
		}
	})
}

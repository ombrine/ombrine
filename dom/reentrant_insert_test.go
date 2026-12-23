package dom

import (
	"testing"
	"time"
)

// Script can run from the mutation record of the removal half of a move
// (the embedder runs a not-yet-run inline script, or a removed frame's
// unload handlers, from that record). These tests stand in for that script
// with a document observer and check that the insertion is re-validated
// (as Chromium's RecheckNodeInsertionStructuralPrereq does) instead of
// linking a node twice: that made the sibling list cyclic and every later
// tree walk endless.

// checkTree verifies the parent/sibling links of the subtree rooted at
// root, with a bound on the number of nodes so that a cycle fails the test
// instead of hanging it.
func checkTree(t *testing.T, root *Node) {
	t.Helper()
	budget := 100000
	var walk func(p *Node)
	walk = func(p *Node) {
		var prev *Node
		for c := p.FirstChild; c != nil; c = c.NextSibling {
			if budget--; budget < 0 {
				t.Fatalf("tree walk did not end: cyclic sibling list under %s", p.NodeName())
			}
			if c.Parent != p {
				t.Fatalf("%s: child %s has parent %v", p.NodeName(), c.NodeName(), c.Parent)
			}
			if c.PrevSibling != prev {
				t.Fatalf("%s: child %s has a wrong previous sibling", p.NodeName(), c.NodeName())
			}
			for x, k := p, 0; x != nil; x, k = x.Parent, k+1 {
				if x == c || k > 10000 {
					t.Fatalf("%s is its own ancestor", c.NodeName())
				}
			}
			walk(c)
			prev = c
		}
		if p.LastChild != prev {
			t.Fatalf("%s: LastChild is wrong", p.NodeName())
		}
	}
	walk(root)
}

type reentryFixture struct {
	d              *Document
	body, src, dst *Node
	ref, c         *Node
}

func newReentryFixture() *reentryFixture {
	d := NewDocument()
	d.IsHTML = true
	html := d.CreateElement("html")
	d.AppendChild(html)
	body := d.CreateElement("body")
	html.AppendChild(body)
	f := &reentryFixture{d: d, body: body}
	f.src = d.CreateElement("div")
	f.dst = d.CreateElement("div")
	f.ref = d.CreateElement("span")
	f.c = d.CreateElement("p")
	body.AppendChild(f.src)
	body.AppendChild(f.dst)
	f.dst.AppendChild(f.ref)
	f.src.AppendChild(f.c)
	return f
}

// onRemoval runs fn once, from the first childList record that removes x.
func (f *reentryFixture) onRemoval(x *Node, fn func()) {
	armed := true
	f.d.AddObserver(func(rec MutationRecord) {
		if !armed || rec.Type != MutationChildList {
			return
		}
		for _, r := range rec.RemovedNodes {
			if r == x {
				armed = false
				fn()
				return
			}
		}
	})
}

func TestReentrantMoveReinsertsSameNode(t *testing.T) {
	f := newReentryFixture()
	var inner error
	f.onRemoval(f.c, func() { inner = f.dst.InsertBefore(f.c, f.ref) })
	if err := f.dst.InsertBefore(f.c, f.ref); err != nil {
		t.Fatalf("outer insertBefore: %v (Chromium does not throw)", err)
	}
	if inner != nil {
		t.Fatalf("inner insertBefore: %v", inner)
	}
	checkTree(t, &f.d.Node)
	if f.c.Parent != f.dst || f.c.NextSibling != f.ref || f.dst.ChildCount() != 2 {
		t.Fatalf("c should be in dst once, before ref (children=%d)", f.dst.ChildCount())
	}
}

func TestReentrantMoveToOtherParent(t *testing.T) {
	f := newReentryFixture()
	f.onRemoval(f.c, func() { f.body.AppendChild(f.c) })
	if err := f.dst.AppendChild(f.c); err != nil {
		t.Fatalf("appendChild: %v", err)
	}
	checkTree(t, &f.d.Node)
	if f.c.Parent != f.body || f.dst.ChildCount() != 1 {
		t.Fatalf("c should stay where the script put it")
	}
}

func TestReentrantMoveReferenceChildMoved(t *testing.T) {
	f := newReentryFixture()
	f.onRemoval(f.c, func() { f.body.AppendChild(f.ref) })
	err := f.dst.InsertBefore(f.c, f.ref)
	if ExceptionName(err) != "NotFoundError" {
		t.Fatalf("got %v, want NotFoundError", err)
	}
	checkTree(t, &f.d.Node)
	if f.c.Parent != nil || f.ref.Parent != f.body {
		t.Fatalf("c should be detached, ref in body")
	}
}

func TestReentrantMoveParentIntoNode(t *testing.T) {
	f := newReentryFixture()
	// the script makes dst a descendant of the node being inserted into it
	f.onRemoval(f.c, func() { f.c.AppendChild(f.dst) })
	err := f.dst.AppendChild(f.c)
	if ExceptionName(err) != "HierarchyRequestError" {
		t.Fatalf("got %v, want HierarchyRequestError", err)
	}
	checkTree(t, &f.d.Node)
	checkTree(t, f.c)
	if f.dst.Parent != f.c || f.c.Parent != nil {
		t.Fatalf("unexpected final state")
	}
}

func TestReentrantFragmentInsert(t *testing.T) {
	f := newReentryFixture()
	frag := f.d.CreateDocumentFragment()
	a, b := f.d.CreateElement("a"), f.d.CreateElement("b")
	frag.AppendChild(a)
	frag.AppendChild(b)
	armed := true
	f.d.AddObserver(func(rec MutationRecord) {
		if armed && rec.Type == MutationChildList && rec.Target == frag && len(rec.RemovedNodes) == 2 {
			armed = false
			f.dst.InsertBefore(b, f.ref) // b gets a parent before the outer insert links it
		}
	})
	if err := f.dst.InsertBefore(frag, f.ref); err != nil {
		t.Fatalf("insertBefore(fragment): %v", err)
	}
	checkTree(t, &f.d.Node)
	if b.Parent != f.dst || a.Parent != nil || f.dst.ChildCount() != 2 {
		t.Fatalf("expected only the script's insertion of b to stand (a.parent=%v)", a.Parent)
	}
}

func TestReentrantReplaceChild(t *testing.T) {
	f := newReentryFixture()
	f.onRemoval(f.c, func() { f.dst.AppendChild(f.c) })
	if err := f.dst.ReplaceChild(f.c, f.ref); err != nil {
		t.Fatalf("replaceChild: %v", err)
	}
	checkTree(t, &f.d.Node)
	if f.ref.Parent != nil || f.c.Parent != f.dst || f.dst.ChildCount() != 1 {
		t.Fatalf("unexpected final state")
	}
}

func TestReentrantReplaceChildren(t *testing.T) {
	f := newReentryFixture()
	f.onRemoval(f.c, func() { f.dst.AppendChild(f.c) })
	if err := f.dst.ReplaceChildren(f.c); err != nil {
		t.Fatalf("replaceChildren: %v", err)
	}
	checkTree(t, &f.d.Node)
	if f.c.Parent != f.dst || f.dst.ChildCount() != 1 {
		t.Fatalf("unexpected final state")
	}
}

func TestReentrantAdoptNode(t *testing.T) {
	f := newReentryFixture()
	other := NewDocument()
	f.onRemoval(f.c, func() { f.body.AppendChild(f.c) })
	if _, err := other.AdoptNode(f.c); ExceptionName(err) != "HierarchyRequestError" {
		t.Fatalf("adoptNode: got %v, want HierarchyRequestError", err)
	}
	checkTree(t, &f.d.Node)
	if f.c.OwnerDocument != f.d || f.c.Parent != f.body {
		t.Fatalf("node should stay in its document where the script put it")
	}
}

func TestReentrantInsertIntoDocument(t *testing.T) {
	d := NewDocument()
	holder := NewDocument()
	hb := holder.CreateElement("div")
	holder.AppendChild(hb)
	root := holder.CreateElement("html")
	hb.AppendChild(root)
	armed := true
	holder.AddObserver(func(rec MutationRecord) {
		if armed && rec.Type == MutationChildList && len(rec.RemovedNodes) == 1 && rec.RemovedNodes[0] == root {
			armed = false
			d.AppendChild(d.CreateElement("other")) // the document gets its element child
		}
	})
	if err := d.AppendChild(root); ExceptionName(err) != "HierarchyRequestError" {
		t.Fatalf("got %v, want HierarchyRequestError", err)
	}
	checkTree(t, &d.Node)
	if d.ChildCount() != 1 || root.Parent != nil {
		t.Fatalf("document must keep a single element child")
	}
}

// The ranges shifted by an insertion that is then abandoned stay within
// the parent's length.
func TestReentrantMoveRangeOffsets(t *testing.T) {
	f := newReentryFixture()
	r := f.d.CreateRange()
	if err := r.SetStart(f.dst, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnd(f.dst, 1); err != nil {
		t.Fatal(err)
	}
	f.onRemoval(f.c, func() { f.body.AppendChild(f.ref) })
	f.dst.InsertBefore(f.c, f.ref)
	if r.StartOffset() > f.dst.Length() || r.EndOffset() > f.dst.Length() {
		t.Fatalf("range offsets %d,%d beyond length %d", r.StartOffset(), r.EndOffset(), f.dst.Length())
	}
}

func timeAfter(sec int) <-chan time.Time { return time.After(time.Duration(sec) * time.Second) }

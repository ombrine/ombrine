package dom

import (
	"math/rand"
	"strconv"
	"testing"
)

// bruteFirstID is the reference getElementById: a tree-order walk.
func bruteFirstID(d *Document, id string) *Node {
	var f *Node
	d.Descendants(func(n *Node) bool {
		if n.Type == ElementNode {
			if v, ok := n.getAttrNoNS("id"); ok && v == id {
				f = n
				return false
			}
		}
		return true
	})
	return f
}

// TestIDIndexRandomMutations checks the incrementally maintained ID index
// against a tree walk after every step of random DOM mutations.
func TestIDIndexRandomMutations(t *testing.T) {
	usable, steps := 0, 0
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		d := NewDocument()
		d.IsHTML = true
		html := d.CreateElement("html")
		d.AppendChild(html)
		body := d.CreateElement("body")
		html.AppendChild(body)
		ids := []string{"a", "b", "c", "d", "e"}
		var pool []*Node // elements, attached or not
		for i := 0; i < 12; i++ {
			e := d.CreateElement([]string{"div", "span", "p"}[r.Intn(3)])
			if r.Intn(2) == 0 {
				e.SetAttribute("id", ids[r.Intn(len(ids))])
			}
			pool = append(pool, e)
		}
		other := NewDocument()
		pick := func() *Node { return pool[r.Intn(len(pool))] }
		parentFor := func(e *Node) *Node {
			for k := 0; k < 8; k++ {
				p := pick()
				if p != e && !e.IsInclusiveAncestorOf(p) {
					return p
				}
			}
			return body
		}
		for step := 0; step < 300; step++ {
			e := pick()
			switch r.Intn(10) {
			case 0, 1:
				parentFor(e).AppendChild(e)
			case 2:
				body.AppendChild(e)
			case 3:
				p := parentFor(e)
				if c := p.FirstChild; c != nil && c != e {
					p.InsertBefore(e, c)
				}
			case 4:
				e.Remove()
			case 5:
				e.SetAttribute("id", ids[r.Intn(len(ids))])
			case 6:
				e.RemoveAttribute("id")
			case 7:
				f := d.CreateDocumentFragment()
				f.AppendChild(e)
				x := d.CreateElement("i")
				x.SetAttribute("id", ids[r.Intn(len(ids))])
				f.AppendChild(x)
				parentFor(e).AppendChild(f)
			case 8:
				if p := e.Parent; p != nil && p.Type == ElementNode {
					p.ReplaceChildren(e)
				}
			case 9:
				if r.Intn(4) == 0 {
					other.AppendChild(e) // adopt into another document
					other.RemoveChild(e)
				} else {
					e.SetAttribute("id", "")
				}
			}
			steps++
			if d.ids.usable(d) {
				usable++
			}
			for _, id := range ids {
				if got, want := d.GetElementByID(id), bruteFirstID(d, id); got != want {
					t.Fatalf("seed %d step %d: GetElementByID(%q) = %p, want %p", seed, step, id, got, want)
				}
				if n, ok := d.ids.unique(d, id); ok && n != bruteFirstID(d, id) {
					t.Fatalf("seed %d step %d: unique(%q) wrong", seed, step, id)
				}
			}
		}
	}
	if usable < steps*9/10 {
		t.Errorf("index usable at only %d of %d steps (rebuilt instead of updated)", usable, steps)
	}
}

// TestIDIndexAppendLookupLinear: alternating insertions and lookups must
// not rebuild the index each time (was quadratic, dom/TODO.md).
func TestIDIndexAppendLookupLinear(t *testing.T) {
	d := NewDocument()
	body := d.CreateElement("body")
	d.AppendChild(body)
	for i := 0; i < 20000; i++ {
		e := d.CreateElement("div")
		id := "x" + strconv.Itoa(i)
		e.SetAttribute("id", id)
		body.AppendChild(e)
		if d.GetElementByID(id) != e {
			t.Fatalf("lookup %d failed", i)
		}
	}
	if len(d.ids.dirty) != 0 || !d.ids.usable(d) {
		t.Fatalf("index not maintained incrementally")
	}
}

// TestIDIndexSameIDBatchLinear: one insertion of many siblings carrying the
// same id (innerHTML of N "<i id=a>"), and many single insertions right
// after the first holder, keep the index up to date in linear time (both
// were quadratic in one native call: every duplicate was compared with the
// first holder by a walk over the following siblings).
func TestIDIndexSameIDBatchLinear(t *testing.T) {
	const n = 60000
	d := NewDocument()
	d.IsHTML = true
	html := d.CreateElement("html")
	d.AppendChild(html)
	body := d.CreateElement("body")
	html.AppendChild(body)
	host := d.CreateElement("div")
	body.AppendChild(host)
	host.SetAttribute("id", "host")
	if d.GetElementByID("host") != host { // builds the index
		t.Fatal("lookup")
	}
	frag := d.CreateDocumentFragment()
	for i := 0; i < n; i++ {
		e := d.CreateElement("i")
		e.SetAttribute("id", "a")
		frag.link(e, nil) // no records: build the fragment cheaply
	}
	first := frag.FirstChild
	done := make(chan struct{})
	go func() {
		defer close(done)
		host.ReplaceChildren(frag)
		for i := 0; i < n; i++ {
			e := d.CreateElement("b")
			e.SetAttribute("id", "a")
			host.InsertBefore(e, first.NextSibling)
		}
	}()
	select {
	case <-done:
	case <-timeAfter(20):
		t.Fatal("same-id insertions did not finish in 20s (quadratic)")
	}
	if !d.ids.usable(d) || d.ids.dirty["a"] {
		t.Fatalf("index not maintained incrementally")
	}
	if got := d.GetElementByID("a"); got != first {
		t.Fatalf("GetElementByID = %v, want the first inserted element", got)
	}
	if _, ok := d.ids.unique(d, "a"); ok {
		t.Fatalf("id a not marked duplicate")
	}
}

// TestIDIndexBatchOrder checks first-in-tree-order across batches inserted
// before and after the current holder, including ids nested in subtrees.
func TestIDIndexBatchOrder(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for round := 0; round < 200; round++ {
		d := NewDocument()
		body := d.CreateElement("body")
		d.AppendChild(body)
		for i := 0; i < 6; i++ {
			e := d.CreateElement("div")
			if r.Intn(2) == 0 {
				e.SetAttribute("id", []string{"a", "b"}[r.Intn(2)])
			}
			body.AppendChild(e)
		}
		d.GetElementByID("a")
		for step := 0; step < 6; step++ {
			frag := d.CreateDocumentFragment()
			for k := r.Intn(5); k >= 0; k-- {
				e := d.CreateElement("p")
				if r.Intn(3) > 0 {
					e.SetAttribute("id", []string{"a", "b"}[r.Intn(2)])
				}
				if r.Intn(2) == 0 {
					in := d.CreateElement("i")
					in.SetAttribute("id", []string{"a", "b"}[r.Intn(2)])
					e.AppendChild(in)
				}
				frag.AppendChild(e)
			}
			kids := body.ChildNodes()
			body.InsertBefore(frag, kids[r.Intn(len(kids))])
			for _, id := range []string{"a", "b"} {
				if got, want := d.GetElementByID(id), bruteFirstID(d, id); got != want {
					t.Fatalf("round %d step %d: GetElementByID(%q) wrong", round, step, id)
				}
			}
		}
	}
}

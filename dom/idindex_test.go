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

package dom

import (
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

// FuzzMutations interprets ops as a sequence of DOM operations (the ones
// untrusted script reaches through webapi: tree mutation, shadow roots,
// slots, ranges, character data, cloning, adoption) on a small pool of
// nodes, then checks the tree invariants. Errors from invalid operations are
// expected; panics, cycles and broken links are not.
func FuzzMutations(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}, "a\x00b\x00class\x00x y")
	f.Add([]byte{1, 3, 0, 0, 4, 1, 2, 2, 5, 9, 1, 30, 31, 32, 33, 2, 1, 0, 40, 41, 42}, "slot\x00name\x00s1")
	f.Add([]byte{6, 6, 6, 7, 7, 1, 2, 3, 22, 23, 24, 25, 26, 27, 1, 2, 3, 4}, "\x00\x00text")
	f.Fuzz(func(t *testing.T, ops []byte, strs string) {
		if len(ops) > 2048 || len(strs) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() { runMutations(t, ops, strs) }, ops, strs)
	})
}

var fuzzNames = []string{"div", "span", "template", "slot", "p", "table", "tr", "td", "select", "option", "input", "body", "html", "head", "my-el", "svg", "textarea", "form", "button", "iframe"}

func runMutations(t *testing.T, ops []byte, strs string) {
	pieces := strings.Split(strs, "\x00")
	pi := 0
	str := func() string { s := pieces[pi%len(pieces)]; pi++; return s }
	i := 0
	b := func() int {
		if i >= len(ops) {
			return 0
		}
		v := ops[i]
		i++
		return int(v)
	}
	doc := NewDocument()
	doc2 := NewDocument()
	html := doc.CreateElement("html")
	body := doc.CreateElement("body")
	_ = doc.AppendChild(html)
	_ = html.AppendChild(body)
	pool := []*Node{&doc.Node, html, body, doc.CreateTextNode("t"), doc.CreateElement("div"), &doc2.Node}
	var ranges []*Range
	add := func(n *Node) {
		if n != nil && len(pool) < 64 {
			pool = append(pool, n)
		}
	}
	pick := func() *Node { return pool[b()%len(pool)] }
	for steps := 0; i < len(ops) && steps < 512; steps++ {
		for _, r := range ranges {
			// live range invariant: both boundaries in the same tree
			if r.StartContainer().Root() != r.EndContainer().Root() {
				t.Fatalf("step %d: range spans two trees (%s / %s)", steps, r.StartContainer().NodeName(), r.EndContainer().NodeName())
			}
		}
		switch b() % 40 {
		case 0:
			add(doc.CreateElement(fuzzNames[b()%len(fuzzNames)]))
		case 1:
			_ = pick().AppendChild(pick())
		case 2:
			_ = pick().InsertBefore(pick(), pick())
		case 3:
			p := pick()
			_ = p.RemoveChild(pick())
		case 4:
			_ = pick().ReplaceChild(pick(), pick())
		case 5:
			pick().Remove()
		case 6:
			add(doc.CreateTextNode(str()))
		case 7:
			add(doc.CreateComment(str()))
		case 8:
			add(doc.CreateDocumentFragment())
		case 9:
			n := pick()
			if c, err := n.CloneNode(b()&1 == 1); err == nil {
				add(c)
			}
		case 10:
			if sr, err := pick().AttachShadow(ShadowRootInit{Mode: ShadowRootMode(b() % 2), SlotAssignment: SlotAssignmentMode(b() % 2), Clonable: b()&1 == 1}); err == nil {
				add(sr)
			}
		case 11:
			pick().SetAttribute(str(), str())
		case 12:
			pick().RemoveAttribute(str())
		case 13:
			_ = pick().SetAttributeNS(str(), str(), str())
		case 14:
			n := pick()
			_ = n.ReplaceData(b()-8, b()-8, str())
		case 15:
			if n, err := pick().SplitText(b() - 4); err == nil {
				add(n)
			}
		case 16:
			pick().Normalize()
		case 17:
			pick().SetTextContent(str())
		case 18:
			if n, err := doc2.AdoptNode(pick()); err == nil {
				add(n)
			}
		case 19:
			if n, err := doc.ImportNode(pick(), b()&1 == 1); err == nil {
				add(n)
			}
		case 20:
			_ = pick().Append(pick(), str())
		case 21:
			_ = pick().Prepend(str(), pick())
		case 22:
			_ = pick().Before(pick())
		case 23:
			_ = pick().After(pick(), pick())
		case 24:
			_ = pick().ReplaceWith(pick())
		case 25:
			_ = pick().ReplaceChildren(pick(), pick())
		case 26:
			_, _ = pick().InsertAdjacent([]string{"beforebegin", "afterbegin", "beforeend", "afterend", "x"}[b()%5], pick())
		case 27:
			if len(ranges) < 8 {
				ranges = append(ranges, doc.CreateRange())
			}
		case 28, 29, 30, 31, 32, 33:
			if len(ranges) == 0 {
				continue
			}
			r := ranges[b()%len(ranges)]
			switch b() % 12 {
			case 0:
				_ = r.SetStart(pick(), b()-2)
			case 1:
				_ = r.SetEnd(pick(), b()-2)
			case 2:
				_ = r.SelectNode(pick())
			case 3:
				_ = r.SelectNodeContents(pick())
			case 4:
				_ = r.DeleteContents()
			case 5:
				if fr, err := r.ExtractContents(); err == nil {
					add(fr)
				}
			case 6:
				if fr, err := r.CloneContents(); err == nil {
					add(fr)
				}
			case 7:
				_ = r.InsertNode(pick())
			case 8:
				_ = r.SurroundContents(pick())
			case 9:
				_ = r.String()
				r.CommonAncestorContainer()
			case 10:
				_, _ = r.CompareBoundaryPoints(b()%5, ranges[b()%len(ranges)])
				_, _ = r.ComparePoint(pick(), b()-2)
				r.IntersectsNode(pick())
			case 11:
				r.Collapse(b()&1 == 1)
			}
		case 34:
			n := pick()
			var slots []*Node
			for k := b() % 4; k > 0; k-- {
				slots = append(slots, pick())
			}
			if n.IsSlot() {
				n.AssignSlot(slots)
			}
		case 35:
			n := pick()
			n.AssignedNodes()
			n.FlattenedAssignedNodes()
			n.AssignedSlot()
			for c := range FlatTreeChildren(n) {
				_ = c
			}
			n.FlatTreeParent()
		case 36:
			a, c := pick(), pick()
			a.CompareDocumentPosition(c)
			a.IsEqualNode(c)
			a.GetRootNode(b()&1 == 1)
			a.IsShadowIncludingInclusiveAncestorOf(c)
			Retarget(a, c)
		case 37:
			_ = pick().TextContent()
		case 38:
			if n, err := doc.CreateElementNS(str(), str()); err == nil {
				add(n)
			}
		case 39:
			n := pick()
			n.ClassList()
			n.ID()
			doc.GetElementByID(str())
		}
	}
	for _, n := range pool {
		checkLinks(t, n)
	}
}

// checkLinks walks the shadow-including tree containing n and verifies the
// parent/sibling links (bounded, so a cycle fails instead of hanging).
func checkLinks(t *testing.T, n *Node) {
	root := n
	for k := 0; root.Parent != nil; k++ {
		if k > 100000 {
			t.Fatalf("parent chain cycle")
		}
		root = root.Parent
	}
	budget := 200000
	var walk func(p *Node, depth int)
	walk = func(p *Node, depth int) {
		if depth > 2000 {
			t.Fatalf("tree too deep (cycle?)")
		}
		var prev *Node
		for c := p.FirstChild; c != nil; c = c.NextSibling {
			if budget--; budget < 0 {
				t.Fatalf("too many nodes (cycle?)")
			}
			if c.Parent != p || c.PrevSibling != prev {
				t.Fatalf("broken links under %s at %s", p.NodeName(), c.NodeName())
			}
			if c == p {
				t.Fatalf("node is its own child")
			}
			walk(c, depth+1)
			prev = c
		}
		if p.LastChild != prev {
			t.Fatalf("broken LastChild of %s", p.NodeName())
		}
		if sr := p.ShadowRoot(); sr != nil {
			walk(sr, depth+1)
		}
		if p.TemplateContent != nil {
			walk(p.TemplateContent, depth+1)
		}
	}
	walk(root, 0)
}

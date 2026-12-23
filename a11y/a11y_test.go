package a11y

import (
	"strings"
	"testing"
)

func TestMirrorMalformedUpdates(t *testing.T) {
	h := NewHub()
	m := h.NewTree()
	// dangling children, a parent cycle, an oversized name, id 0
	m.Apply(&Update{Root: 1, Nodes: []Node{
		{ID: 1, Role: RoleRootWebArea, Children: []NodeID{2, 99}},
		{ID: 2, Parent: 3, Role: RoleGeneric, Children: []NodeID{3}},
		{ID: 3, Parent: 2, Role: RoleGeneric, Children: []NodeID{2}},
		{ID: 0, Role: RoleButton},
		{ID: 4, Role: RoleStaticText, Name: strings.Repeat("x", MaxTextBytes+10)},
	}})
	if got := m.Children(1); len(got) != 1 || got[0] != 2 {
		t.Errorf("children %v", got)
	}
	if n, _ := m.Node(4); len(n.Name) != MaxTextBytes {
		t.Errorf("name not truncated: %d", len(n.Name))
	}
	// removing a cycle terminates
	m.Apply(&Update{Removed: []NodeID{2}})
	if m.Has(2) || m.Has(3) {
		t.Error("cycle not removed")
	}
	m.Apply(nil)
	m.Apply(&Update{Reset: true, Root: 7, Nodes: []Node{{ID: 7, Role: RoleRootWebArea}}})
	if m.Len() != 1 || m.Doc().Root != 7 {
		t.Errorf("reset: len %d root %d", m.Len(), m.Doc().Root)
	}
}

func TestGraftAndEvents(t *testing.T) {
	h := NewHub()
	chrome, page := h.NewTree(), h.NewTree()
	h.SetRoot(chrome)
	var got []Event
	h.Subscribe(func(_ TreeID, evs []Event) { got = append(got, evs...) })
	chrome.Apply(&Update{Root: 1, Nodes: []Node{{ID: 1, Role: RoleWindow, ChildTree: page.ID()}},
		Events: []Event{{Kind: EventFocus, Node: 1}}})
	if hst := h.Host(page.ID()); hst.Tree != chrome.ID() || hst.Node != 1 {
		t.Errorf("host %+v", hst)
	}
	if len(got) != 1 || got[0].Kind != EventFocus {
		t.Errorf("events %v", got)
	}
	chrome.Apply(&Update{Root: 1, Nodes: []Node{{ID: 1, Role: RoleWindow}}})
	if hst := h.Host(page.ID()); hst.Tree != 0 {
		t.Errorf("not ungrafted: %+v", hst)
	}
	on := 0
	h.OnActive(func(b bool) {
		if b {
			on++
		}
	})
	h.SetActive(true)
	h.SetActive(true)
	if !h.Active() || on != 1 {
		t.Errorf("active %v, notified %d", h.Active(), on)
	}
}

func TestHypertextAndBoundaries(t *testing.T) {
	h := NewHub()
	m := h.NewTree()
	m.Apply(&Update{Root: 1, Nodes: []Node{
		{ID: 1, Role: RoleParagraph, Children: []NodeID{2, 3, 4}},
		{ID: 2, Parent: 1, Role: RoleStaticText, Name: "Hello "},
		{ID: 3, Parent: 1, Role: RoleLink, Name: "you"},
		{ID: 4, Parent: 1, Role: RoleStaticText, Name: ". Bye now."},
		{ID: 5, Role: RoleTextField, Value: "abc", Children: []NodeID{6}},
		{ID: 6, Parent: 5, Role: RoleStaticText, Name: "abc"},
	}})
	m.Read(func(v View) {
		txt, segs := v.Hypertext(v.Node(1))
		if string(txt) != "Hello \uFFFC. Bye now." || len(segs) != 3 || !segs[1].Embedded {
			t.Errorf("hypertext %q %v", string(txt), segs)
		}
		if id, off := v.ExposedObject(Position{Node: 4, Offset: 2}); id != 1 || off != 9 {
			t.Errorf("exposed %d %d", id, off)
		}
		if id, off := v.ExposedObject(Position{Node: 6, Offset: 9}); id != 5 || off != 3 {
			t.Errorf("field caret %d %d", id, off)
		}
		if p := v.LeafAt(v.Node(1), 8); p.Node != 4 || p.Offset != 1 {
			t.Errorf("leaf %+v", p)
		}
		if p := v.LeafAt(v.Node(1), 6); p.Node != 2 || p.Offset != 6 { // end of the text before the link
			t.Errorf("leaf at embed %+v", p)
		}
		if p := v.LeafAt(v.Node(1), 7); p.Node != 4 || p.Offset != 0 {
			t.Errorf("leaf after embed %+v", p)
		}
		// boundaries never go out of range, whatever the offset
		for _, b := range []Boundary{BoundaryChar, BoundaryWordStart, BoundarySentenceStart, BoundaryLineStart, BoundaryParagraph} {
			for _, off := range []int{-5, 0, 3, len(txt), len(txt) + 9} {
				s, e := TextAt(txt, off, b)
				if s < 0 || e > len(txt) || s > e {
					t.Errorf("TextAt(%d, %d) = %d, %d", off, b, s, e)
				}
			}
		}
		if s, e := TextAt(txt, 1, BoundaryWordStart); string(txt[s:e]) != "Hello " {
			t.Errorf("word %q", string(txt[s:e]))
		}
		if s, e := TextAt(txt, 12, BoundarySentenceStart); string(txt[s:e]) != "Bye now." {
			t.Errorf("sentence %q", string(txt[s:e]))
		}
	})
}

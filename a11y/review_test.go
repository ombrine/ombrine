package a11y

// Regression tests from an external accessibility review (mirror text
// truncation, reset root, child tree regrafting, word boundaries at
// embedded objects).

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Probe 1: Mirror.Apply slices Name/Value at MaxTextBytes without UTF-8 boundary check,
// producing invalid UTF-8 strings that break D-Bus marshaling.
func TestReviewMirrorTruncatesMidRune(t *testing.T) {
	h := NewHub()
	m := h.NewTree()
	// 3-byte UTF-8 rune '中' (0xE4 0xB8 0xAD); MaxTextBytes = 1<<20 = 1048576 (1048576 % 3 == 1).
	s := strings.Repeat("中", MaxTextBytes/3+10)
	m.Apply(&Update{Root: 1, Nodes: []Node{
		{ID: 1, Role: RoleRootWebArea, Name: s, Value: s},
	}})
	n, ok := m.Node(1)
	if !ok {
		t.Fatal("missing node 1")
	}
	if !utf8.ValidString(n.Name) {
		t.Errorf("Mirror.Apply produced invalid UTF-8 in Name (len=%d, tail=%x)", len(n.Name), []byte(n.Name[len(n.Name)-4:]))
	}
	if !utf8.ValidString(n.Value) {
		t.Errorf("Mirror.Apply produced invalid UTF-8 in Value (len=%d, tail=%x)", len(n.Value), []byte(n.Value[len(n.Value)-4:]))
	}
}

// Probe 2: Mirror.Apply Reset with Root==0 leaves stale doc.Root.
func TestReviewMirrorResetStaleRoot(t *testing.T) {
	h := NewHub()
	m := h.NewTree()
	m.Apply(&Update{Root: 42, Nodes: []Node{{ID: 42, Role: RoleRootWebArea}}})
	m.Apply(&Update{Reset: true})
	if m.Doc().Root != 0 {
		t.Errorf("Reset with Root=0 kept stale Doc().Root=%d", m.Doc().Root)
	}
}

// Probe 3: Hub.setHost unconditionally deletes host entry when a ChildTree moves between nodes
// in the same update (if new host appears before old host in u.Nodes).
func TestReviewHubRegraftLost(t *testing.T) {
	h := NewHub()
	chrome := h.NewTree()
	page := h.NewTree()
	chrome.Apply(&Update{Root: 1, Nodes: []Node{
		{ID: 1, Role: RoleWindow, Children: []NodeID{2, 3}},
		{ID: 2, Parent: 1, Role: RoleWebView, ChildTree: page.ID()},
		{ID: 3, Parent: 1, Role: RoleWebView},
	}})
	if host := h.Host(page.ID()); host != (NodeRef{chrome.ID(), 2}) {
		t.Fatalf("initial host = %+v", host)
	}
	// Move ChildTree from node 2 to node 3, with node 3 listed before node 2 in u.Nodes.
	chrome.Apply(&Update{Root: 1, Nodes: []Node{
		{ID: 3, Parent: 1, Role: RoleWebView, ChildTree: page.ID()},
		{ID: 2, Parent: 1, Role: RoleWebView, ChildTree: 0},
	}})
	if host := h.Host(page.ID()); host != (NodeRef{chrome.ID(), 3}) {
		t.Errorf("regrafting ChildTree lost host: got %+v, want {Tree:%d Node:3}", host, chrome.ID())
	}
}

// Probe 4: TextAt(BoundaryWordStart) gets stuck at EmbeddedChar (U+FFFC), causing
// forward word iteration to loop infinitely.
func TestReviewTextAtWordStuckAtEmbedded(t *testing.T) {
	txt := []rune("Hello \uFFFCworld")
	s0, e0 := TextAt(txt, 0, BoundaryWordStart)
	if s0 != 0 || e0 != 6 {
		t.Fatalf("initial word: [%d,%d) %q", s0, e0, string(txt[s0:e0]))
	}
	// Next word starting at e0 (=6, which is U+FFFC):
	s1, e1 := TextAt(txt, e0, BoundaryWordStart)
	if e1 <= e0 {
		t.Errorf("TextAt(%q, %d, WordStart) returned [%d,%d) %q — did not advance past EmbeddedChar (infinite loop)",
			string(txt), e0, s1, e1, string(txt[s1:e1]))
	}
	// Also test without space before EmbeddedChar: "a\uFFFCb"
	txt2 := []rune("a\uFFFCb")
	s2, e2 := TextAt(txt2, 1, BoundaryWordStart)
	if e2 <= 1 {
		t.Errorf("TextAt(%q, 1, WordStart) returned [%d,%d) %q — does not even contain offset 1",
			string(txt2), s2, e2, string(txt2[s2:e2]))
	}
}

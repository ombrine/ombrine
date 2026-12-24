package darwin

import (
	"testing"

	"browser/a11y"
	"browser/internal/geom"
)

// testHub builds: chrome tree (window > toolbar > button "Back"; window
// > web view grafting the page tree) and a page tree (web area > div >
// heading > text, link, br).
func testHub(t *testing.T) (*a11y.Hub, *a11y.Mirror, *a11y.Mirror) {
	t.Helper()
	h := a11y.NewHub()
	chrome := h.NewTree()
	page := h.NewTree()
	h.SetRoot(chrome)
	page.Apply(&a11y.Update{Reset: true, Root: 1, Focus: 5, Scale: 2, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Name: "Doc", Children: []a11y.NodeID{2, 5, 6}, Bounds: geom.Rect{Max: geom.Pt(400, 300)}},
		{ID: 2, Parent: 1, Role: a11y.RoleGeneric, Children: []a11y.NodeID{3}, Bounds: geom.RectXYWH(0, 0, 400, 50)},
		{ID: 3, Parent: 2, Role: a11y.RoleHeading, Level: 2, Name: "Hi", Children: []a11y.NodeID{4}, Bounds: geom.RectXYWH(10, 10, 100, 20)},
		{ID: 4, Parent: 3, Role: a11y.RoleStaticText, Name: "Hi", Bounds: geom.RectXYWH(10, 10, 30, 20)},
		{ID: 5, Parent: 1, Role: a11y.RoleLink, Name: "Go", URL: "https://x/", Actions: a11y.ActDefault, States: a11y.StateFocusable | a11y.StateFocused, Bounds: geom.RectXYWH(10, 100, 50, 20)},
		{ID: 6, Parent: 1, Role: a11y.RoleLineBreak, Name: "\n"},
	}})
	page.SetOrigin(0, 80, geom.Rect{})
	chrome.Apply(&a11y.Update{Reset: true, Root: 1, Focus: 4, Scale: 1, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleWindow, Name: "Browser", Children: []a11y.NodeID{2, 4}, Bounds: geom.RectXYWH(0, 0, 800, 680)},
		{ID: 2, Parent: 1, Role: a11y.RoleToolbar, Children: []a11y.NodeID{3}, Bounds: geom.RectXYWH(0, 0, 800, 80)},
		{ID: 3, Parent: 2, Role: a11y.RoleButton, Name: "Back", Actions: a11y.ActDefault, Bounds: geom.RectXYWH(0, 0, 40, 40)},
		{ID: 4, Parent: 1, Role: a11y.RoleWebView, ChildTree: page.ID(), Bounds: geom.RectXYWH(0, 80, 800, 600)},
	}})
	return h, chrome, page
}

func TestAXStructure(t *testing.T) {
	h, chrome, page := testHub(t)
	ref := func(m *a11y.Mirror, id a11y.NodeID) a11y.NodeRef { return a11y.NodeRef{Tree: m.ID(), Node: id} }
	roots := axRoots(h)
	want := []a11y.NodeRef{ref(chrome, 2), ref(page, 1)}
	if len(roots) != 2 || roots[0] != want[0] || roots[1] != want[1] {
		t.Fatalf("roots = %v, want %v", roots, want)
	}
	kids := axChildren(h, ref(page, 1))
	if len(kids) != 2 || kids[0] != ref(page, 3) || kids[1] != ref(page, 5) {
		t.Fatalf("web area children = %v (generic flattened, br skipped)", kids)
	}
	if p, ok := axParent(h, ref(page, 3)); !ok || p != ref(page, 1) {
		t.Fatalf("heading parent = %v %v", p, ok)
	}
	// the web area's parent is the flattened web view, then the window:
	// both flattened, so the content view
	if _, ok := axParent(h, ref(page, 1)); ok {
		t.Fatalf("web area should be a top element")
	}
	if p, ok := axParent(h, ref(chrome, 3)); !ok || p != ref(chrome, 2) {
		t.Fatalf("button parent = %v", p)
	}
	if f, ok := axFocus(h); !ok || f != ref(page, 5) {
		t.Fatalf("focus = %v %v, want the link inside the page", f, ok)
	}
	// hit test: page origin y=80 device px, scale 2: heading text at
	// (10..40, 10..30) CSS -> (20..80, 100..140) device px
	if r, ok := axHitTest(h, 30, 110); !ok || r != ref(page, 4) {
		t.Fatalf("hit = %v %v, want the heading text", r, ok)
	}
	if r, ok := axHitTest(h, 10, 10); !ok || r != ref(chrome, 3) {
		t.Fatalf("hit = %v %v, want the Back button", r, ok)
	}
	// removed node: gone from children, focus resolution survives
	page.Apply(&a11y.Update{Root: 1, Removed: []a11y.NodeID{2}, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Children: []a11y.NodeID{2, 5}},
	}})
	if kids := axChildren(h, ref(page, 1)); len(kids) != 1 || kids[0] != ref(page, 5) {
		t.Fatalf("children after removal = %v", kids)
	}
}

func TestAXDeepTreeBounded(t *testing.T) {
	h := a11y.NewHub()
	m := h.NewTree()
	h.SetRoot(m)
	const depth = 5000
	nodes := make([]a11y.Node, depth)
	for i := range nodes {
		id := a11y.NodeID(i + 1)
		nodes[i] = a11y.Node{ID: id, Parent: id - 1, Role: a11y.RoleGeneric, Bounds: geom.RectXYWH(0, 0, 10, 10)}
		if i+1 < depth {
			nodes[i].Children = []a11y.NodeID{id + 1}
		}
	}
	m.Apply(&a11y.Update{Reset: true, Root: 1, Nodes: nodes})
	_ = axRoots(h)
	_, _ = axHitTest(h, 5, 5)
	_, _ = axParent(h, a11y.NodeRef{Tree: m.ID(), Node: depth})
	// cycle in hostile data: parent loop must terminate
	m.Apply(&a11y.Update{Nodes: []a11y.Node{{ID: 1, Parent: 2, Role: a11y.RoleGeneric, Children: []a11y.NodeID{2}}}})
	_, _ = axParent(h, a11y.NodeRef{Tree: m.ID(), Node: 3})
}

func TestAXRolesValues(t *testing.T) {
	cases := []struct {
		n             a11y.Node
		role, subrole string
	}{
		{a11y.Node{Role: a11y.RoleRootWebArea}, "AXWebArea", ""},
		{a11y.Node{Role: a11y.RoleHeading, Level: 3}, "AXHeading", ""},
		{a11y.Node{Role: a11y.RoleTextField, States: a11y.StateProtected}, "AXTextField", "AXSecureTextField"},
		{a11y.Node{Role: a11y.RoleTextField, States: a11y.StateMultiline}, "AXTextArea", ""},
		{a11y.Node{Role: a11y.RoleSearchBox}, "AXTextField", "AXSearchField"},
		{a11y.Node{Role: a11y.RoleComboBox}, "AXPopUpButton", ""},
		{a11y.Node{Role: a11y.RoleButton, States: a11y.StatePressable}, "AXCheckBox", "AXToggle"},
		{a11y.Node{Role: a11y.RoleTab}, "AXRadioButton", "AXTabButton"},
		{a11y.Node{Role: a11y.RoleNavigation}, "AXGroup", "AXLandmarkNavigation"},
		{a11y.Node{Role: a11y.RoleTreeItem}, "AXRow", "AXOutlineRow"},
	}
	for _, c := range cases {
		r, s := axRole(&c.n, true)
		if r != c.role || s != c.subrole {
			t.Errorf("%v: got %s/%s, want %s/%s", c.n.Role, r, s, c.role, c.subrole)
		}
	}
	if d := axRoleDescription(&a11y.Node{Role: a11y.RoleHeading}, "AXHeading", ""); d != "heading" {
		t.Errorf("heading description %q", d)
	}
	if v := axValueOf(&a11y.Node{Role: a11y.RoleCheckBox, States: a11y.StateChecked | a11y.StateMixed}); v.Kind != axValueInt || v.I != 2 {
		t.Errorf("mixed checkbox value %+v", v)
	}
	if v := axValueOf(&a11y.Node{Role: a11y.RoleStaticText, Name: "abc"}); v.S != "abc" {
		t.Errorf("text value %+v", v)
	}
	if v := axValueOf(&a11y.Node{Role: a11y.RoleSlider, HasRange: true, ValueNow: 4.5}); v.Kind != axValueFloat || v.F != 4.5 {
		t.Errorf("slider value %+v", v)
	}
	if v := axValueOf(&a11y.Node{Role: a11y.RoleTextField}); v.Kind != axValueString {
		t.Errorf("empty text field must have a string value: %+v", v)
	}
	if axLabel(&a11y.Node{Role: a11y.RoleStaticText, Name: "x"}) != "" {
		t.Errorf("static text label must be empty")
	}
	link := a11y.Node{Role: a11y.RoleLink, Actions: a11y.ActDefault}
	if !axSelectorAllowed(&link, "accessibilityPerformPress") || axSelectorAllowed(&link, "accessibilityPerformIncrement") ||
		axSelectorAllowed(&link, "setAccessibilityValue:") {
		t.Errorf("link selectors")
	}
}

func TestAXText(t *testing.T) {
	s := "a😀b\ncd"
	if axUTF16Len(s) != 7 {
		t.Fatalf("utf16 len %d", axUTF16Len(s))
	}
	if axRunesToUTF16(s, 2) != 3 || axUTF16ToRunes(s, 3) != 2 || axUTF16ToRunes(s, 2) != 2 || axUTF16ToRunes(s, 99) != 6 {
		t.Fatalf("offset conversion")
	}
	if got := axSubstringUTF16(s, 1, 3); got != "😀b" {
		t.Fatalf("substring %q", got)
	}
	if got := axSubstringUTF16(s, 100, 3); got != "" {
		t.Fatalf("out of range substring %q", got)
	}
	if got := axSubstringUTF16(s, 5, 1<<62); got != "cd" {
		t.Fatalf("huge length substring %q", got)
	}
	if axLineOf(s, 5) != 1 || axLineOf(s, 0) != 0 {
		t.Fatalf("line numbers")
	}
	n := a11y.Node{ID: 7, Role: a11y.RoleTextField, Value: "hello", SelStart: 1, SelEnd: 3}
	if st, l := axSelection(&n, a11y.DocState{}); st != 1 || l != 2 {
		t.Fatalf("selection %d %d", st, l)
	}
	n.SelStart, n.SelEnd = -1, -1
	if st, l := axSelection(&n, a11y.DocState{Caret: a11y.Position{Node: 7, Offset: 4}}); st != 4 || l != 0 {
		t.Fatalf("caret %d %d", st, l)
	}
}

func TestAXNotes(t *testing.T) {
	notes := axNotes([]a11y.Event{
		{Kind: a11y.EventFocus, Node: 3},
		{Kind: a11y.EventChildrenChanged, Node: 1},
		{Kind: a11y.EventChildrenChanged, Node: 2},
		{Kind: a11y.EventLiveRegionChanged, Node: 4, Text: "Saved", Str: "assertive"},
		{Kind: a11y.EventStateChanged, Node: 5, State: a11y.StateChecked, On: true},
	})
	var names []string
	layouts := 0
	for _, n := range notes {
		names = append(names, n.Name)
		if n.Name == axNoteLayout {
			layouts++
		}
		if n.Name == axNoteAnnouncement && (n.Announcement != "Saved" || n.Priority != 90) {
			t.Errorf("announcement %+v", n)
		}
	}
	if layouts != 1 {
		t.Errorf("layout changes not coalesced: %v", names)
	}
	if names[0] != axNoteFocus {
		t.Errorf("first note %v", names)
	}
}

// TestAXExpandedOnlyWhenExpandable: VoiceOver says "collapsed" for every
// element that answers isAccessibilityExpanded (dogfood F-6), so the
// attribute exists only on nodes with an expanded/collapsed state.
func TestAXExpandedOnlyWhenExpandable(t *testing.T) {
	for _, n := range []a11y.Node{
		{Role: a11y.RoleHeading},
		{Role: a11y.RoleLink, Actions: a11y.ActDefault},
		{Role: a11y.RoleButton, Actions: a11y.ActDefault},
		{Role: a11y.RoleTextField, States: a11y.StateEditable | a11y.StateFocusable},
		{Role: a11y.RoleRootWebArea},
	} {
		if axSelectorAllowed(&n, "isAccessibilityExpanded") {
			t.Errorf("%v: isAccessibilityExpanded must not be offered", n.Role)
		}
		if axSelectorAllowed(&n, "isAccessibilitySelected") || axSelectorAllowed(&n, "isAccessibilityRequired") {
			t.Errorf("%v: selected/required offered without the state", n.Role)
		}
	}
	for _, st := range []a11y.State{a11y.StateExpanded, a11y.StateCollapsed} {
		n := a11y.Node{Role: a11y.RoleButton, States: st | a11y.StateHasPopup}
		if !axSelectorAllowed(&n, "isAccessibilityExpanded") {
			t.Errorf("state %v: isAccessibilityExpanded must be offered", st)
		}
	}
	opt := a11y.Node{Role: a11y.RoleOption, States: a11y.StateSelectable}
	if !axSelectorAllowed(&opt, "isAccessibilitySelected") {
		t.Error("selectable option must offer isAccessibilitySelected")
	}
	req := a11y.Node{Role: a11y.RoleTextField, States: a11y.StateRequired}
	if !axSelectorAllowed(&req, "isAccessibilityRequired") {
		t.Error("required field must offer isAccessibilityRequired")
	}
}

// TestAXLeafControls: buttons, tabs and collapsed pop-ups are exposed
// without their text content (VoiceOver said "button, group"), keep
// interactive children (a tab's Close button), and an expanded pop-up
// shows its options. Focus or a hit inside a control lands on it.
func TestAXLeafControls(t *testing.T) {
	h := a11y.NewHub()
	page := h.NewTree()
	h.SetRoot(page)
	page.Apply(&a11y.Update{Reset: true, Root: 1, Focus: 3, Scale: 1, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Children: []a11y.NodeID{2, 4, 7, 10}, Bounds: geom.RectXYWH(0, 0, 400, 300)},
		{ID: 2, Parent: 1, Role: a11y.RoleButton, Name: "Save", Actions: a11y.ActDefault, Children: []a11y.NodeID{3}, Bounds: geom.RectXYWH(0, 0, 100, 20)},
		{ID: 3, Parent: 2, Role: a11y.RoleStaticText, Name: "Save", Bounds: geom.RectXYWH(5, 2, 40, 16)},
		{ID: 4, Parent: 1, Role: a11y.RoleTab, Name: "Tab", Actions: a11y.ActDefault, Children: []a11y.NodeID{5, 6}, Bounds: geom.RectXYWH(0, 30, 100, 20)},
		{ID: 5, Parent: 4, Role: a11y.RoleStaticText, Name: "Tab", Bounds: geom.RectXYWH(0, 30, 50, 20)},
		{ID: 6, Parent: 4, Role: a11y.RoleButton, Name: "Close", Actions: a11y.ActDefault, Bounds: geom.RectXYWH(80, 30, 20, 20)},
		{ID: 7, Parent: 1, Role: a11y.RoleComboBox, Name: "Color", States: a11y.StateCollapsed | a11y.StateFocusable, Children: []a11y.NodeID{8}, Bounds: geom.RectXYWH(0, 60, 100, 20)},
		{ID: 8, Parent: 7, Role: a11y.RoleListBox, Children: []a11y.NodeID{9}, Bounds: geom.RectXYWH(0, 80, 100, 40)},
		{ID: 9, Parent: 8, Role: a11y.RoleOption, Name: "Red", Actions: a11y.ActSelect, Bounds: geom.RectXYWH(0, 80, 100, 20)},
		{ID: 10, Parent: 1, Role: a11y.RoleHeading, Level: 2, Children: []a11y.NodeID{11}, Bounds: geom.RectXYWH(0, 200, 100, 20)},
		{ID: 11, Parent: 10, Role: a11y.RoleStaticText, Name: "Hi", Bounds: geom.RectXYWH(0, 200, 20, 20)},
	}})
	ref := func(id a11y.NodeID) a11y.NodeRef { return a11y.NodeRef{Tree: page.ID(), Node: id} }
	if k := axChildren(h, ref(2)); len(k) != 0 {
		t.Errorf("button children %v, want none", k)
	}
	if k := axChildren(h, ref(4)); len(k) != 1 || k[0] != ref(6) {
		t.Errorf("tab children %v, want the Close button", k)
	}
	if k := axChildren(h, ref(7)); len(k) != 0 {
		t.Errorf("collapsed select children %v, want none", k)
	}
	if k := axChildren(h, ref(10)); len(k) != 1 || k[0] != ref(11) {
		t.Errorf("heading children %v, want its text", k)
	}
	if f, ok := axFocus(h); !ok || f != ref(2) {
		t.Errorf("focus inside the button = %v, want the button", f)
	}
	if r, ok := axHitTest(h, 10, 10); !ok || r != ref(2) {
		t.Errorf("hit on the button's text = %v, want the button", r)
	}
	if r, ok := axHitTest(h, 90, 40); !ok || r != ref(6) {
		t.Errorf("hit on the Close button = %v", r)
	}
	n, _ := page.Node(7)
	n.States = a11y.StateExpanded | a11y.StateFocusable
	page.Apply(&a11y.Update{Nodes: []a11y.Node{n}})
	if k := axChildren(h, ref(7)); len(k) != 1 || k[0] != ref(8) {
		t.Errorf("expanded select children %v, want the list box", k)
	}
}

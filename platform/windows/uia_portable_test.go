package windows

import (
	"testing"

	"browser/a11y"
	"browser/internal/geom"
)

// testHub builds a chrome tree (window > toolbar > button, web view
// grafting the page tree) and a page tree (document > heading, link >
// text).
func testHub(t *testing.T) (*a11y.Hub, *a11y.Mirror, *a11y.Mirror) {
	t.Helper()
	h := a11y.NewHub()
	chrome := h.NewTree()
	page := h.NewTree()
	h.SetRoot(chrome)
	page.Apply(&a11y.Update{Reset: true, Root: 1, Focus: 3, Scale: 2, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Children: []a11y.NodeID{2, 3}, Bounds: geom.RectXYWH(0, 0, 400, 300)},
		{ID: 2, Parent: 1, Role: a11y.RoleHeading, Name: "Title", Level: 1, Bounds: geom.RectXYWH(10, 10, 200, 20)},
		{ID: 3, Parent: 1, Role: a11y.RoleLink, Name: "Go", URL: "https://x/", Children: []a11y.NodeID{4},
			Bounds: geom.RectXYWH(10, 50, 40, 20), Actions: a11y.ActDefault | a11y.ActFocus},
		{ID: 4, Parent: 3, Role: a11y.RoleStaticText, Name: "Go", Bounds: geom.RectXYWH(10, 50, 40, 20)},
	}})
	page.SetOrigin(0, 100, geom.RectXYWH(0, 100, 800, 600))
	chrome.Apply(&a11y.Update{Reset: true, Root: 1, Focus: 4, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleWindow, Name: "Browser", Children: []a11y.NodeID{2, 4}, Bounds: geom.RectXYWH(0, 0, 800, 700)},
		{ID: 2, Parent: 1, Role: a11y.RoleToolbar, Children: []a11y.NodeID{3}, Bounds: geom.RectXYWH(0, 0, 800, 100)},
		{ID: 3, Parent: 2, Role: a11y.RoleButton, Name: "Back", Bounds: geom.RectXYWH(0, 0, 40, 40), Actions: a11y.ActDefault},
		{ID: 4, Parent: 1, Role: a11y.RoleWebView, ChildTree: page.ID(), Bounds: geom.RectXYWH(0, 100, 800, 600)},
	}})
	return h, chrome, page
}

func TestUIANavigation(t *testing.T) {
	h, chrome, page := testHub(t)
	nav := uiaNav{h}
	root := nav.root()
	if root != (a11y.NodeRef{Tree: chrome.ID(), Node: 1}) {
		t.Fatalf("root = %v", root)
	}
	kids := nav.children(root)
	if len(kids) != 2 || kids[1].Node != 4 {
		t.Fatalf("root children = %v", kids)
	}
	wv := kids[1]
	wk := nav.children(wv)
	pageRoot := a11y.NodeRef{Tree: page.ID(), Node: 1}
	if len(wk) != 1 || wk[0] != pageRoot {
		t.Fatalf("web view children = %v, want page root", wk)
	}
	if p := nav.parent(pageRoot); p != wv {
		t.Errorf("parent of page root = %v, want web view %v", p, wv)
	}
	if p := nav.parent(root); p.Tree != 0 {
		t.Errorf("fragment root has parent %v", p)
	}
	link := a11y.NodeRef{Tree: page.ID(), Node: 3}
	head := a11y.NodeRef{Tree: page.ID(), Node: 2}
	if s := nav.sibling(head, 1); s != link {
		t.Errorf("next sibling of heading = %v", s)
	}
	if s := nav.sibling(head, -1); s.Tree != 0 {
		t.Errorf("previous sibling of first child = %v", s)
	}
	if s := nav.sibling(pageRoot, 1); s.Tree != 0 {
		t.Errorf("grafted root has a sibling: %v", s)
	}
	// focus follows the focused web view into the page
	if f := nav.focus(); f != link {
		t.Errorf("focus = %v, want link", f)
	}
	if !nav.connected(link) {
		t.Error("link not connected")
	}
	// hit test: page at origin (0,100), scale 2; link at (10,50)-(50,70) css
	if hit := nav.hitTest(30*2, 100+60*2); hit != (a11y.NodeRef{Tree: page.ID(), Node: 4}) {
		t.Errorf("hit = %v, want link text", hit)
	}
	if hit := nav.hitTest(20, 20); hit != (a11y.NodeRef{Tree: chrome.ID(), Node: 3}) {
		t.Errorf("hit = %v, want back button", hit)
	}
	// outside the page's clip: chrome's web view or root
	if hit := nav.hitTest(5, 750); hit.Tree != chrome.ID() {
		t.Errorf("hit below page = %v", hit)
	}
	// a removed tree leaves no dangling child
	h.RemoveTree(page)
	if wk := nav.children(wv); len(wk) != 0 {
		t.Errorf("children after tree removal = %v", wk)
	}
	if f := nav.focus(); f != wv {
		t.Errorf("focus after tree removal = %v", f)
	}
}

func TestUIAMapping(t *testing.T) {
	cases := []struct {
		r    a11y.Role
		want int32
	}{
		{a11y.RoleButton, uiaButton}, {a11y.RoleLink, uiaHyperlink}, {a11y.RoleTextField, uiaEdit},
		{a11y.RoleCheckBox, uiaCheckBox}, {a11y.RoleRootWebArea, uiaDocument}, {a11y.RoleHeading, uiaText},
		{a11y.RoleTab, uiaTabItem}, {a11y.RoleTabList, uiaTab}, {a11y.RoleGeneric, uiaGroup},
		{a11y.RoleSlider, uiaSlider}, {a11y.RoleComboBox, uiaComboBox}, {a11y.RoleOption, uiaListItem},
	}
	for _, c := range cases {
		if got := uiaControlType(c.r); got != c.want {
			t.Errorf("control type of %v = %d, want %d", c.r, got, c.want)
		}
	}
	// every role maps to something
	for r := a11y.Role(0); r < 200; r++ {
		if uiaControlType(r) == 0 {
			t.Errorf("role %d unmapped", r)
		}
	}
	cb := &a11y.Node{Role: a11y.RoleCheckBox, States: a11y.StateCheckable | a11y.StateChecked | a11y.StateRequired, Actions: a11y.ActDefault}
	if st, ok := uiaToggleState(cb); !ok || st != toggleOn {
		t.Errorf("toggle = %d %v", st, ok)
	}
	if uiaHasPattern(cb, patInvoke) || !uiaHasPattern(cb, patToggle) {
		t.Error("checkbox must offer Toggle, not Invoke")
	}
	if got := uiaAriaProperties(cb); got != "checked=true;required=true" {
		t.Errorf("aria properties = %q", got)
	}
	mixed := &a11y.Node{Role: a11y.RoleButton, States: a11y.StatePressable | a11y.StateMixed}
	if st, _ := uiaToggleState(mixed); st != toggleIndeterminate {
		t.Errorf("mixed pressed = %d", st)
	}
	radio := &a11y.Node{Role: a11y.RoleRadio, States: a11y.StateCheckable}
	if _, ok := uiaToggleState(radio); ok || !uiaHasPattern(radio, patSelectionItem) {
		t.Error("radio must use SelectionItem")
	}
	btn := &a11y.Node{Role: a11y.RoleButton, Actions: a11y.ActDefault, HasPopup: "menu"}
	if !uiaHasPattern(btn, patInvoke) || !uiaHasPattern(btn, patExpandCollapse) {
		t.Error("menu button: Invoke + ExpandCollapse")
	}
	tf := &a11y.Node{Role: a11y.RoleTextField, Value: "abc", Actions: a11y.ActSetValue}
	if !uiaHasPattern(tf, patValue) || uiaValueReadOnly(tf) || uiaHasPattern(tf, patInvoke) {
		t.Error("text field: writable Value, no Invoke")
	}
	ro := &a11y.Node{Role: a11y.RoleTextField, States: a11y.StateReadOnly, Actions: a11y.ActSetValue}
	if !uiaValueReadOnly(ro) {
		t.Error("readonly field writable")
	}
	link := &a11y.Node{Role: a11y.RoleLink, URL: "https://e/"}
	if uiaValue(link) != "https://e/" {
		t.Error("link value is its URL")
	}
	sl := &a11y.Node{Role: a11y.RoleSlider, HasRange: true, ValueMax: 10, ValueNow: 3}
	if !uiaHasPattern(sl, patRangeValue) || uiaHasPattern(sl, patValue) {
		t.Error("slider: RangeValue only")
	}
	if rangeStep(sl, false) != 0.1 || rangeStep(sl, true) != 1 {
		t.Errorf("steps %v %v", rangeStep(sl, false), rangeStep(sl, true))
	}
	h := &a11y.Node{Role: a11y.RoleHeading, Level: 3}
	if uiaHeadingLevel(h) != headingLevel1+2 || uiaHeadingLevel(&a11y.Node{Role: a11y.RoleHeading}) != headingLevel1+1 {
		t.Error("heading level")
	}
	if uiaHeadingLevel(btn) != headingLevelNone {
		t.Error("non-heading level")
	}
	if id, l := uiaLandmark(a11y.RoleBanner); id != landmarkCustom || l != "banner" {
		t.Error("banner landmark")
	}
	esc := uiaAriaProperties(&a11y.Node{Role: a11y.RoleButton, HasPopup: "a;b=c"})
	if esc != `haspopup=a\;b\=c` {
		t.Errorf("escaping: %q", esc)
	}
	if !uiaIsControl(&a11y.Node{Role: a11y.RoleButton}) || uiaIsControl(&a11y.Node{Role: a11y.RoleGeneric}) {
		t.Error("IsControlElement")
	}
}

func TestUIASlotsAndStrings(t *testing.T) {
	for _, id := range []uint32{1, 77, 1<<(32-uiaIfaceBits) - 1} {
		for i := 0; i < 11; i++ {
			gid, gi := unpackSlotKey(packSlotKey(id, i))
			if gid != id || gi != i {
				t.Fatalf("slot key %d/%d -> %d/%d", id, i, gid, gi)
			}
		}
	}
	if got := clipUIAString("a\x00b"); got != "ab" {
		t.Errorf("NUL not dropped: %q", got)
	}
	long := make([]byte, maxUIAString+10)
	for i := range long {
		long[i] = 'x'
	}
	long[maxUIAString-1] = 0xC3 // start of a 2-byte sequence cut by the limit
	if got := clipUIAString(string(long)); len(got) != maxUIAString-1 {
		t.Errorf("clipped length %d", len(got))
	}
	rid := uiaRuntimeID(a11y.NodeRef{Tree: 2, Node: 1<<33 | 5})
	if len(rid) != 4 || rid[0] != uiaAppendRuntimeID || rid[1] != 2 || rid[2] != 5 || rid[3] != 2 {
		t.Errorf("runtime id %v", rid)
	}
}

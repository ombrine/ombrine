package atspi

// Regression tests from an external accessibility review: strings sent
// over D-Bus are valid UTF-8 without NUL (clipped at rune boundaries),
// word navigation advances past embedded objects, reversed text ranges
// are empty.

import (
	"fmt"
	"strings"
	"testing"

	"browser/a11y"
	"browser/platform/internal/dbus"
)

// NUL bytes and long multi-byte strings never make a reply unencodable.
func TestReviewUTF8AndNulPoisoning(t *testing.T) {
	_, peer, _, page, _ := startTest(t)
	pid := page.ID()
	path := func(n int) dbus.ObjectPath { return dbus.ObjectPath(fmt.Sprintf("%s/%d_%d", pathPrefix, pid, n)) }

	longCJK := strings.Repeat("中", 200) // > 16 bytes for AccessKey, 3 bytes per rune
	page.Apply(&a11y.Update{Root: 1, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Name: "Doc\x00Title", Children: []a11y.NodeID{60, 61}},
		{ID: 60, Parent: 1, Role: a11y.RoleParagraph, Name: "Has\x00Nul", Children: []a11y.NodeID{62}},
		{ID: 62, Parent: 60, Role: a11y.RoleStaticText, Name: "Hello\x00World"},
		{ID: 61, Parent: 1, Role: a11y.RoleButton, Name: "OK", AccessKey: longCJK, Actions: a11y.ActDefault},
	}})

	// 1. NUL byte in Name breaks Properties.Get and GetAll
	if m := call(t, peer, path(60), ifProps, "Get", "ss", ifAccessible, "Name"); m.Type == dbus.TypeError {
		t.Errorf("NUL byte in Name broke Properties.Get: %s %v", m.ErrorName, m.Body)
	}
	if m := call(t, peer, path(60), ifProps, "GetAll", "s", ifAccessible); m.Type == dbus.TypeError {
		t.Errorf("NUL byte in Name broke Properties.GetAll: %s %v", m.ErrorName, m.Body)
	}
	// 2. NUL byte in StaticText breaks Text.GetText
	if m := call(t, peer, path(60), ifText, "GetText", "ii", int32(0), int32(-1)); m.Type == dbus.TypeError {
		t.Errorf("NUL byte in text broke Text.GetText: %s %v", m.ErrorName, m.Body)
	}
	// 3. Multi-byte UTF-8 clipped mid-rune by clip(AccessKey, 16) breaks Action.GetKeyBinding
	if m := call(t, peer, path(61), ifAction, "GetKeyBinding", "i", int32(0)); m.Type == dbus.TypeError {
		t.Errorf("clip(AccessKey, 16) split UTF-8 rune and broke GetKeyBinding: %s %v", m.ErrorName, m.Body)
	}
}


// Word navigation via GetTextAfterOffset / GetTextAtOffset loops infinitely at U+FFFC.
func TestReviewWordNavStuckAtEmbedded(t *testing.T) {
	_, peer, _, page, _ := startTest(t)
	p := dbus.ObjectPath(fmt.Sprintf("%s/%d_20", pathPrefix, page.ID())) // "Hello \uFFFC. The end of it."

	r0 := call(t, peer, p, ifText, "GetTextAtOffset", "iu", int32(0), uint32(tbWordStart))
	s0, st0, en0 := r0.Body[0].(string), r0.Body[1].(int32), r0.Body[2].(int32)
	r1 := call(t, peer, p, ifText, "GetTextAfterOffset", "iu", int32(0), uint32(tbWordStart))
	s1, st1, en1 := r1.Body[0].(string), r1.Body[1].(int32), r1.Body[2].(int32)
	if st1 == st0 && en1 == en0 {
		t.Errorf("GetTextAfterOffset(0, WORD_START) returned identical span (%q, %d, %d) as GetTextAtOffset(0) (%q, %d, %d) — stuck at U+FFFC",
			s1, st1, en1, s0, st0, en0)
	}
}

// Reversed ranges in GetText / DeleteText silently swap start and end.
func TestReviewReversedRangeSwaps(t *testing.T) {
	_, peer, _, page, h := startTest(t)
	p := dbus.ObjectPath(fmt.Sprintf("%s/%d_30", pathPrefix, page.ID())) // Value="abcdef"
	r := call(t, peer, p, ifText, "GetText", "ii", int32(5), int32(2))
	if got := r.Body[0].(string); got != "" {
		t.Errorf("GetText(5, 2) returned %q instead of empty string", got)
	}
	call(t, peer, p, ifEditableText, "DeleteText", "ii", int32(5), int32(2))
	if a := h.last(); a.Kind == a11y.DoReplaceText && a.Start == 2 && a.End == 5 {
		t.Errorf("DeleteText(5, 2) sent DoReplaceText[2:5] deleting valid text on reversed range")
	}
}


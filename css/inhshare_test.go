package css

import "testing"

// TestInheritedGroupShared: a style whose inherited values equal its
// parent's points at the parent's group; one that changes an inherited
// property gets its own; writes through the setters and clones never
// reach a shared group.
func TestInheritedGroupShared(t *testing.T) {
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
		body { color: rgb(1, 2, 3); font-size: 20px }
		.box { margin: 4px; display: flex }
		.red { color: red }
		.same { color: rgb(1, 2, 3) }
		@keyframes k { from { color: blue } }
	`, "", OriginAuthor)})
	body := E("body", "")
	root := E("html", "", body)
	box, red, same := E("div", "class=box"), E("span", "class=red"), E("span", "class=same")
	for _, k := range []*tElem{box, red, same} {
		k.parent = body
		body.kids = append(body.kids, k)
	}
	hcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, hcs, PseudoNone)
	xcs := eng.Compute(box, nil, bcs, PseudoNone)
	rcs := eng.Compute(red, nil, bcs, PseudoNone)
	scs := eng.Compute(same, nil, bcs, PseudoNone)
	if bcs.InheritedStyle == hcs.InheritedStyle {
		t.Fatal("body changed color and font-size but shares the root's group")
	}
	if xcs.InheritedStyle != bcs.InheritedStyle {
		t.Error("a box setting only reset properties does not share its parent's group")
	}
	if scs.InheritedStyle != bcs.InheritedStyle {
		t.Error("a color equal to the parent's does not share the group")
	}
	if rcs.InheritedStyle == bcs.InheritedStyle || rcs.Color == bcs.Color {
		t.Error("a changed color shares the parent's group")
	}
	if xcs.Display != DisplayFlex || xcs.MarginTop.Value != 4 || xcs.FontSize != 20 {
		t.Errorf("box: display %v margin %v font-size %v", xcs.Display, xcs.MarginTop, xcs.FontSize)
	}
	want := bcs.Color
	// a keyframe applied to the sharing style (a Clone) and a setter
	// writing a CloneSharedRare copy leave the shared group alone
	kf := eng.ApplyKeyframe(xcs, bcs, &Keyframe{parsed: compileDecls(ParseDeclarations("color: blue"))})
	if kf.Color == want || bcs.Color != want || xcs.Color != want {
		t.Errorf("keyframe: %v, parent %v, base %v", kf.Color, bcs.Color, xcs.Color)
	}
	c := xcs.CloneSharedRare()
	if c.InheritedStyle != xcs.InheritedStyle {
		t.Error("CloneSharedRare copied the inherited group")
	}
	CopyProperty("color", rcs, c)
	if c.Color != rcs.Color || bcs.Color != want || xcs.Color != want {
		t.Errorf("CopyProperty wrote the shared group: copy %v, parent %v", c.Color, bcs.Color)
	}
	if d := xcs.Clone(); d.InheritedStyle == xcs.InheritedStyle {
		t.Error("Clone shares the inherited group")
	}
}

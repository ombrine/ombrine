package css

import (
	"reflect"
	"testing"
)

// TestResetGroupsShared: a style that keeps a reset sub-group's initial
// values points at the initial style's group; one that sets a property
// of the group gets its own; writes through the setters, keyframes and
// clones never reach a shared group.
func TestResetGroupsShared(t *testing.T) {
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
		body { color: rgb(1, 2, 3) }
		.box { width: 50px; display: flex }
		.pad { padding: 3px; background: currentcolor }
		.zero { margin: 0; border: 0 none; background-color: transparent }
	`, "", OriginAuthor)})
	body := E("body", "")
	root := E("html", "", body)
	box, pad, zero := E("div", "class=box"), E("div", "class=pad"), E("span", "class=zero")
	for _, k := range []*tElem{box, pad, zero} {
		k.parent = body
		body.kids = append(body.kids, k)
	}
	hcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, hcs, PseudoNone)
	xcs := eng.Compute(box, nil, bcs, PseudoNone)
	pcs := eng.Compute(pad, nil, bcs, PseudoNone)
	zcs := eng.Compute(zero, nil, bcs, PseudoNone)
	ini := initialGroups
	if xcs.BoxResetStyle == &ini.box || xcs.Width != Px(50) {
		t.Errorf("box: width %v, shares the initial box group %v", xcs.Width, xcs.BoxResetStyle == &ini.box)
	}
	if xcs.SpacingResetStyle != &ini.spacing || xcs.BackgroundResetStyle != &ini.background || xcs.resShared&resSpacing == 0 {
		t.Error("box: does not share the initial spacing and background groups")
	}
	if pcs.SpacingResetStyle == &ini.spacing || pcs.PaddingLeft != Px(3) || pcs.BackgroundColor.A != 255 {
		t.Errorf("pad: padding %v background %v", pcs.PaddingLeft, pcs.BackgroundColor)
	}
	if pcs.BackgroundResetStyle == &ini.background {
		t.Error("pad: a currentcolor background shares the initial group")
	}
	if zcs.SpacingResetStyle != &ini.spacing || zcs.BorderResetStyle != &ini.border || zcs.BackgroundResetStyle != &ini.background {
		t.Error("zero: declarations equal to the initial values do not share the initial groups")
	}
	if xcs.Display != DisplayFlex || zcs.Display.IsNone() {
		t.Errorf("display: %v %v", xcs.Display, zcs.Display)
	}

	// a keyframe (on a Clone) and setters writing a CloneSharedRare copy
	// leave the shared groups alone
	kf := eng.ApplyKeyframe(zcs, bcs, &Keyframe{parsed: compileDecls(ParseDeclarations("margin-left: 7px; width: 9px"))})
	if kf.MarginLeft != Px(7) || kf.Width != Px(9) || zcs.MarginLeft != Px(0) || ini.spacing.MarginLeft != Px(0) || ini.box.Width != LengthAuto {
		t.Errorf("keyframe: %v %v, base %v, initial %v %v", kf.MarginLeft, kf.Width, zcs.MarginLeft, ini.spacing.MarginLeft, ini.box.Width)
	}
	c := zcs.CloneSharedRare()
	if c.SpacingResetStyle != zcs.SpacingResetStyle || c.resShared != resAll {
		t.Error("CloneSharedRare copied a reset group")
	}
	CopyProperty("padding-left", pcs, c)
	InterpolateProperty("width", xcs, zcs, c, 0)
	if c.PaddingLeft != Px(3) || c.Width != Px(50) || ini.spacing.PaddingLeft != Px(0) || ini.box.Width != LengthAuto {
		t.Errorf("setters: copy %v %v, initial %v %v", c.PaddingLeft, c.Width, ini.spacing.PaddingLeft, ini.box.Width)
	}
	if c.SpacingResetStyle == zcs.SpacingResetStyle || c.BoxResetStyle == zcs.BoxResetStyle || c.BorderResetStyle != zcs.BorderResetStyle {
		t.Error("setters: written groups still shared, or an unwritten one copied")
	}
	CompositeProperty("margin-top", pcs, xcs, c, CompositeAdd)
	if !SameStyle(zcs.CloneSharedRare(), zcs.Clone()) {
		t.Fatal("SameStyle must ignore reset group sharing")
	}
	d := zcs.Clone()
	if d.BoxResetStyle == zcs.BoxResetStyle || d.MiscResetStyle == zcs.MiscResetStyle || d.resShared != 0 {
		t.Fatal("Clone shares a reset group")
	}
	d.Width, d.MarginTop, d.BackgroundColor, d.FlexGrow, d.ZIndex = Px(1), Px(2), Black, 3, ZIndex{Value: 4}
	d.BorderTopWidth = 5
	if DiffStyles(zcs, d) == 0 || DiffStyles(zcs, zcs.Clone()) != 0 {
		t.Error("DiffStyles over the groups")
	}
	checkInitialGroups(t)
}

// checkInitialGroups fails when the initial style's reset sub-groups no
// longer hold the initial values.
func checkInitialGroups(t *testing.T) {
	t.Helper()
	ensureInit()
	_, fresh := newInitialStyle()
	if !reflect.DeepEqual(*fresh, *initialGroups) {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(resetGroups{})) {
			if len(f.Index) == 1 {
				a := reflect.ValueOf(*fresh).FieldByIndex(f.Index).Interface()
				b := reflect.ValueOf(*initialGroups).FieldByIndex(f.Index).Interface()
				if !reflect.DeepEqual(a, b) {
					t.Errorf("initial %s group changed:\n got %+v\nwant %+v", f.Name, b, a)
				}
			}
		}
		t.Fatal("initial reset groups were written")
	}
	if initialStyle.BoxResetStyle != &initialGroups.box || initialStyle.MiscResetStyle != &initialGroups.misc {
		t.Fatal("the initial style does not hold the initial groups")
	}
}

// TestResetGroupsNeverWritten: the initial reset sub-groups keep their
// values through a cascade that sets, inherits and resets every property
// on many elements, and through animation setters on the results.
func TestResetGroupsNeverWritten(t *testing.T) {
	eng := NewEngine(DefaultUAStylesheet())
	var css string
	var props []string
	for _, d := range propTable[1:] {
		if d.isShorthand() || d.ignored || d.stored {
			continue
		}
		props = append(props, d.name)
	}
	vals := []string{"inherit", "initial", "unset", "revert", "1px", "50%", "auto", "none", "red", "currentcolor", "0"}
	for i, p := range props {
		css += ".c" + itoa(i%17) + " { " + p + ": " + vals[i%len(vals)] + " }\n"
		css += ".d" + itoa(i%13) + " > * { " + p + ": " + vals[(i+3)%len(vals)] + " }\n"
	}
	css += "* { margin: 0; padding: 0; border: 0 none; background: none; transition: none; content: normal }\n"
	css += ".p::before { content: 'x'; width: 3px }\n"
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
	var kids []*tElem
	for i := 0; i < 40; i++ {
		kids = append(kids, E("div", "class=c"+itoa(i%17)+".d"+itoa(i%13)+".p", E("span", "class=c"+itoa((i+5)%17))))
	}
	body := E("body", "", kids...)
	root := E("html", "", body)
	hcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, hcs, PseudoNone)
	var styles []*ComputedStyle
	for _, k := range kids {
		cs := eng.Compute(k, nil, bcs, PseudoNone)
		styles = append(styles, cs, eng.Compute(k.kids[0], nil, cs, PseudoNone), eng.Compute(k, nil, cs, PseudoBefore))
	}
	ini := InitialStyle()
	for i, cs := range styles {
		if cs == nil {
			continue
		}
		o := styles[(i+1)%len(styles)]
		if o == nil {
			continue
		}
		for _, p := range props {
			out := cs.CloneSharedRare()
			InterpolateProperty(p, cs, o, out, 0.3)
			CopyProperty(p, o, out)
			CompositeProperty(p, cs, o, out, CompositeAdd)
			out2 := ini.CloneSharedRare()
			CopyProperty(p, o, out2)
		}
	}
	checkInitialGroups(t)
}

// TestGroupSharingSiblings: siblings built from the same rules share
// their non-initial reset sub-groups, and children of one parent group
// that differ from it the same way share one inherited group; every
// holder of a shared group (the parent too) copies before a write.
func TestGroupSharingSiblings(t *testing.T) {
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
		.x { color: red; margin: 5px; background: rgb(1, 2, 3) }
		.y { font-size: 30px; margin: 2em }
	`, "", OriginAuthor)})
	var lis []*tElem
	for i := 0; i < 5; i++ {
		lis = append(lis, E("li", "class=x"), E("li", "class=y"))
	}
	plain := E("span", "")
	ul := E("ul", "", append(lis, plain)...)
	body := E("body", "", ul)
	root := E("html", "", body)
	hcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, hcs, PseudoNone)
	ucs := eng.Compute(ul, nil, bcs, PseudoNone)
	var xs, ys []*ComputedStyle
	for i, li := range lis {
		cs := eng.Compute(li, nil, ucs, PseudoNone)
		if i%2 == 0 {
			xs = append(xs, cs)
		} else {
			ys = append(ys, cs)
		}
	}
	for _, cs := range xs[1:] {
		if cs.InheritedStyle != xs[0].InheritedStyle || cs.SpacingResetStyle != xs[0].SpacingResetStyle || cs.BackgroundResetStyle != xs[0].BackgroundResetStyle {
			t.Fatal("equal siblings do not share their groups")
		}
	}
	for _, cs := range ys[1:] {
		if cs.InheritedStyle != ys[0].InheritedStyle || cs.SpacingResetStyle != ys[0].SpacingResetStyle {
			t.Fatal("equal siblings (em margins) do not share their groups")
		}
	}
	if xs[0].InheritedStyle == ys[0].InheritedStyle || xs[0].SpacingResetStyle == ys[0].SpacingResetStyle || ys[0].MarginTop != Px(60) {
		t.Fatalf("different siblings share a group (margin %v)", ys[0].MarginTop)
	}
	if !xs[0].inhShared || xs[0].resShared != resAll {
		t.Error("the first holder of a shared group is not marked shared")
	}
	pcs := eng.Compute(plain, nil, ucs, PseudoNone)
	if pcs.InheritedStyle != ucs.InheritedStyle || !ucs.inhShared {
		t.Error("a child sharing its parent's group does not mark the parent")
	}
	// a write through any holder copies first
	CopyProperty("color", hcs, xs[0])
	CopyProperty("margin-top", hcs, xs[0])
	if xs[1].Color != xs[2].Color || xs[1].MarginTop != Px(5) || xs[0].MarginTop != hcs.MarginTop {
		t.Errorf("a write reached a shared group: %v %v", xs[1].Color, xs[1].MarginTop)
	}
	CopyProperty("color", xs[1], ucs)
	if pcs.Color == xs[1].Color {
		t.Error("a write through the parent reached its child's group")
	}
	// CloneSharedRare marks the original too
	base := ys[0]
	c := base.CloneSharedRare()
	if !base.inhShared || base.resShared != resAll || c.SpacingResetStyle != base.SpacingResetStyle {
		t.Error("CloneSharedRare does not mark both sides")
	}
	// a group that is the initial one is copied whatever the bits say
	z := InitialStyle()
	z.BoxResetStyle, z.resShared = &initialGroups.box, 0
	CopyProperty("width", xs[0].Clone(), z)
	InterpolateProperty("width", base, base, z, 0)
	checkInitialGroups(t)
	if err := CheckInitialStyle(); err != nil {
		t.Fatal(err)
	}
}

package css

import "testing"

// TestCloneSharedRare: a CloneSharedRare copy shares the rare group until
// a property setter writes a rare property; the original never changes.
func TestCloneSharedRare(t *testing.T) {
	base := InitialStyle()
	base.ownRare()
	base.ScrollMarginTop = Px(5)

	out := base.CloneSharedRare()
	if out.RareResetStyle != base.RareResetStyle {
		t.Fatal("clone should share the rare group")
	}
	half := InitialStyle()
	half.Opacity = 0.5
	CopyProperty("opacity", half, out) // not rare: still shared
	if out.RareResetStyle != base.RareResetStyle || out.Opacity != 0.5 || base.Opacity != 1 {
		t.Fatalf("opacity write: shared=%v out=%v base=%v", out.RareResetStyle == base.RareResetStyle, out.Opacity, base.Opacity)
	}

	src := InitialStyle()
	src.ownRare()
	src.ScrollMarginTop = Px(9)
	CopyProperty("scroll-margin-top", src, out)
	if base.ScrollMarginTop != Px(5) {
		t.Fatalf("base changed: %v", base.ScrollMarginTop)
	}
	if out.ScrollMarginTop != Px(9) || out.RareResetStyle == base.RareResetStyle {
		t.Fatalf("out = %v, shared %v", out.ScrollMarginTop, out.RareResetStyle == base.RareResetStyle)
	}

	// interpolation and compositing write through the same guard
	out2 := base.CloneSharedRare()
	InterpolateProperty("scroll-margin-top", base, src, out2, 0.5)
	if base.ScrollMarginTop != Px(5) || out2.ScrollMarginTop != Px(7) {
		t.Fatalf("interpolate: base %v out %v", base.ScrollMarginTop, out2.ScrollMarginTop)
	}
	out3 := base.CloneSharedRare()
	CompositeProperty("scroll-margin-top", base, src, out3, CompositeAdd)
	if base.ScrollMarginTop != Px(5) || out3.ScrollMarginTop != Px(14) {
		t.Fatalf("composite: base %v out %v", base.ScrollMarginTop, out3.ScrollMarginTop)
	}

	// a plain Clone of a shared copy owns its group
	c := base.CloneSharedRare().Clone()
	if c.RareResetStyle == base.RareResetStyle || c.rareShared {
		t.Fatal("Clone must copy the rare group")
	}
	if !SameStyle(base.CloneSharedRare(), base.Clone()) {
		t.Fatal("SameStyle must ignore rare sharing")
	}
	// the initial group is never written either
	ini := InitialStyle()
	ini2 := ini.CloneSharedRare()
	CopyProperty("scroll-margin-top", src, ini2)
	if InitialStyle().ScrollMarginTop == Px(9) || ini.ScrollMarginTop == Px(9) {
		t.Fatal("initial rare group written")
	}
}

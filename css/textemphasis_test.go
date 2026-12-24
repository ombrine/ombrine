package css

import "testing"

// Expected values from Chromium 156 (getComputedStyle and
// style.getPropertyValue).
func TestTextEmphasisComputed(t *testing.T) {
	tree := func() *tElem {
		return E("html", "id=html", E("body", "id=body", E("div", "id=d", E("span", "id=s"))))
	}
	tests := []struct {
		css, id, prop, want string
	}{
		// initial values
		{"", "d", "text-emphasis-style", "none"},
		{"", "d", "text-emphasis-color", "rgb(0, 0, 0)"},
		{"", "d", "text-emphasis-position", "over"},
		{"", "d", "text-emphasis", "none rgb(0, 0, 0)"},
		// style
		{"#d { text-emphasis-style: filled }", "d", "text-emphasis-style", "dot"},
		{"#d { text-emphasis-style: open }", "d", "text-emphasis-style", "open dot"},
		{"#d { text-emphasis-style: dot filled }", "d", "text-emphasis-style", "dot"},
		{"#d { text-emphasis-style: sesame open }", "d", "text-emphasis-style", "open sesame"},
		{"#d { text-emphasis-style: double-circle }", "d", "text-emphasis-style", "double-circle"},
		{"#d { text-emphasis-style: triangle }", "d", "text-emphasis-style", "triangle"},
		{"#d { text-emphasis-style: 'ab' }", "d", "text-emphasis-style", `"ab"`},
		{"#d { text-emphasis-style: filled; writing-mode: vertical-rl }", "d", "text-emphasis-style", "sesame"},
		{"#d { text-emphasis-style: open; writing-mode: vertical-lr }", "d", "text-emphasis-style", "open sesame"},
		// invalid values leave the initial value
		{"#d { text-emphasis-style: filled open }", "d", "text-emphasis-style", "none"},
		{"#d { text-emphasis-style: dot circle }", "d", "text-emphasis-style", "none"},
		{"#d { text-emphasis-style: filled 'x' }", "d", "text-emphasis-style", "none"},
		{"#d { text-emphasis-style: none dot }", "d", "text-emphasis-style", "none"},
		{"#d { text-emphasis-position: left }", "d", "text-emphasis-position", "over"},
		{"#d { text-emphasis-position: auto }", "d", "text-emphasis-position", "over"},
		{"#d { text-emphasis-position: over under }", "d", "text-emphasis-position", "over"},
		{"#d { text-emphasis: red red }", "d", "text-emphasis-color", "rgb(0, 0, 0)"},
		// position
		{"#d { text-emphasis-position: under }", "d", "text-emphasis-position", "under"},
		{"#d { text-emphasis-position: right over }", "d", "text-emphasis-position", "over"},
		{"#d { text-emphasis-position: left under }", "d", "text-emphasis-position", "under left"},
		// color
		{"#d { text-emphasis-color: rgb(1 2 3 / 50%) }", "d", "text-emphasis-color", "rgba(1, 2, 3, 0.5)"},
		{"#d { color: blue; text-emphasis-color: currentcolor }", "d", "text-emphasis-color", "rgb(0, 0, 255)"},
		// shorthand and aliases
		{"#d { text-emphasis: filled dot red }", "d", "text-emphasis", "dot rgb(255, 0, 0)"},
		{"#d { text-emphasis: red sesame }", "d", "text-emphasis-style", "sesame"},
		{"#d { text-emphasis: 'x' blue }", "d", "text-emphasis", `"x" rgb(0, 0, 255)`},
		{"#d { text-emphasis: open }", "d", "text-emphasis-style", "open dot"},
		{"#d { -webkit-text-emphasis: circle green }", "d", "-webkit-text-emphasis", "circle rgb(0, 128, 0)"},
		{"#d { -webkit-text-emphasis-style: open dot }", "d", "text-emphasis-style", "open dot"},
		{"#d { -webkit-text-emphasis-position: under left }", "d", "text-emphasis-position", "under left"},
		{"#d { -webkit-text-emphasis-color: blue }", "d", "text-emphasis-color", "rgb(0, 0, 255)"},
		// inheritance: the computed value is inherited; currentcolor
		// stays currentcolor (the child's color)
		{"#d { text-emphasis: open circle green; text-emphasis-position: under left }", "s", "text-emphasis-style", "open circle"},
		{"#d { text-emphasis: open circle green }", "s", "text-emphasis-color", "rgb(0, 128, 0)"},
		{"#d { text-emphasis-position: under left }", "s", "text-emphasis-position", "under left"},
		{"#d { text-emphasis-style: filled } #s { writing-mode: vertical-rl }", "s", "text-emphasis-style", "dot"},
		{"#d { color: red; text-emphasis: dot } #s { color: blue }", "s", "text-emphasis-color", "rgb(0, 0, 255)"},
	}
	for _, tc := range tests {
		if got := gp(t, tc.css, tree(), tc.id, tc.prop); got != tc.want {
			t.Errorf("%q: %s of #%s = %q, want %q", tc.css, tc.prop, tc.id, got, tc.want)
		}
	}
}

func TestTextEmphasisSpecified(t *testing.T) {
	tests := []struct{ prop, in, prop2, want string }{
		{"text-emphasis-style", "filled", "", "filled"},
		{"text-emphasis-style", "dot filled", "", "filled dot"},
		{"text-emphasis-style", "sesame open", "", "open sesame"},
		{"text-emphasis-style", "'x'", "", `"x"`},
		{"text-emphasis-style", "''", "", `""`},
		{"text-emphasis-style", "bogus", "", ""},
		{"text-emphasis-style", "filled 'x'", "", ""},
		{"text-emphasis-position", "over right", "", "over right"},
		{"text-emphasis-position", "right over", "", "over right"},
		{"text-emphasis-position", "left under", "", "under left"},
		{"text-emphasis-position", "over", "", "over"},
		{"text-emphasis-position", "right", "", ""},
		{"text-emphasis-position", "over left right", "", ""},
		{"text-emphasis", "filled dot red", "", "filled dot red"},
		{"text-emphasis", "red sesame", "", "sesame red"},
		{"text-emphasis", "red", "", "red"},
		{"text-emphasis", "dot", "", "dot"},
		{"text-emphasis", "red red", "", ""},
		{"text-emphasis", "dot red", "text-emphasis-style", "dot"},
		{"text-emphasis", "dot red", "text-emphasis-color", "red"},
		{"-webkit-text-emphasis", "open red", "text-emphasis", "open red"},
	}
	for _, c := range tests {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		p := c.prop2
		if p == "" {
			p = c.prop
		}
		if got := b.GetPropertyValue(p); got != c.want {
			t.Errorf("%s: %q: %s = %q, want %q", c.prop, c.in, p, got, c.want)
		}
	}
	if !IsKnownProperty("-webkit-text-emphasis") || !IsShorthand("-webkit-text-emphasis") || !IsInherited("text-emphasis-color") {
		t.Error("text-emphasis aliases / inheritance")
	}
}

func TestTextEmphasisMark(t *testing.T) {
	for _, c := range []struct {
		s    TextEmphasisStyle
		mark string
	}{
		{TextEmphasisStyle{}, ""},
		{TextEmphasisStyle{Shape: TextEmphasisDot}, "\u2022"},
		{TextEmphasisStyle{Shape: TextEmphasisDot, Fill: TextEmphasisOpen}, "\u25E6"},
		{TextEmphasisStyle{Shape: TextEmphasisCircle}, "\u25CF"},
		{TextEmphasisStyle{Shape: TextEmphasisSesame}, "\uFE45"},
		{TextEmphasisStyle{Shape: TextEmphasisString, Str: "xy"}, "xy"},
	} {
		if got := c.s.Mark(); got != c.mark {
			t.Errorf("%v: mark %q, want %q", c.s, got, c.mark)
		}
	}
	cs := &ComputedStyle{InheritedStyle: &InheritedStyle{}}
	for _, c := range []struct {
		wm   WritingMode
		pos  TextEmphasisPosition
		over bool
	}{
		{WritingModeHorizontalTb, 0, true},
		{WritingModeHorizontalTb, TextEmphasisUnder | TextEmphasisLeft, false},
		{WritingModeVerticalRl, TextEmphasisUnder, true},
		{WritingModeVerticalRl, TextEmphasisLeft, false},
		{WritingModeVerticalLr, 0, true},
		{WritingModeSidewaysLr, 0, false},
		{WritingModeSidewaysLr, TextEmphasisLeft, true},
	} {
		cs.WritingMode, cs.TextEmphasisPosition = c.wm, c.pos
		if got := cs.TextEmphasisOver(); got != c.over {
			t.Errorf("%v %v: over = %v", c.wm, c.pos, got)
		}
	}
}

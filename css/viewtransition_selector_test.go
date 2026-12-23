package css

import "testing"

// view-transition pseudo-elements: valid (and reported supported by
// CSS.supports(selector())), argument grammar and allowed pseudo-classes.
func TestViewTransitionPseudoSelectors(t *testing.T) {
	valid := []string{
		"::view-transition", ":root::view-transition", "div ::view-transition",
		"::view-transition-group(*)", `::view-transition-group(\*)`, "::view-transition-old(root)",
		"::view-transition-new(dashed-ident):only-child", ".a::view-transition-image-pair(*.class.class)",
		"::view-transition-group(foo.bar.baz)", "::view-transition-old(.cls)",
	}
	for _, s := range valid {
		if _, err := ParseSelector(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
		if c, ok := ParseSupportsCondition("selector(" + s + ")"); !ok || !c.Eval() {
			t.Errorf("%q: not supported", s)
		}
	}
	invalid := []string{
		"::view-transition:only-child", "::view-transition(*)", "::view-transition.a", "::view-transition div",
		"::view-transition-group(*):hover", "::view-transition-group", "::view-transition-group()",
		"::view-transition-group(unset)", "::view-transition-group(default)", "::view-transition-group(foo, bar)",
		"::view-transition-group(foo bar)", "::view-transition-group(#bar)", "::view-transition-group(*.*)",
		"::view-transition-group(*. cls)", "::view-transition-group(*.cls>cls)", "::view-transition-new(*):first-child",
		":not(::view-transition)", ":has(::view-transition-old(*))",
	}
	for _, s := range invalid {
		if _, err := ParseSelector(s); err == nil {
			t.Errorf("%q: accepted", s)
		}
	}
}

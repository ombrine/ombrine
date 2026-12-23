package css

import "testing"

// scroll-margin-* / scroll-padding-* are real longhands now (they were
// ignored, so fragment navigation could not honour them: MDN anchors
// landed under the sticky header).
func TestScrollMarginPaddingComputed(t *testing.T) {
	tests := []struct{ css, prop, want string }{
		{"#p { scroll-margin-top: 4em }", "scroll-margin-top", "64px"},
		{"#p { scroll-margin: 1px 2px 3px }", "scroll-margin-left", "2px"},
		{"#p { scroll-margin: 1px 2px 3px }", "scroll-margin-bottom", "3px"},
		{"#p { scroll-margin-top: -5px }", "scroll-margin-top", "-5px"},
		{"#p { scroll-margin-top: 10% }", "scroll-margin-top", "0px"}, // invalid: no percentages
		{"#p { scroll-margin-block-start: 2em }", "scroll-margin-top", "32px"},
		{"#p { scroll-margin-inline: 3px 4px }", "scroll-margin-right", "4px"},
		{"#p { scroll-padding: 10% auto }", "scroll-padding-top", "10%"},
		{"#p { scroll-padding: 10% auto }", "scroll-padding-left", "auto"},
		{"#p { scroll-padding-top: -1px }", "scroll-padding-top", "auto"}, // invalid: negative
		{"#p { scroll-padding-block: 5px }", "scroll-padding-bottom", "5px"},
		{"#p { }", "scroll-padding-top", "auto"},
		{"#p { }", "scroll-margin-top", "0px"},
	}
	for _, tc := range tests {
		if got := gp(t, tc.css, simpleTree(), "p", tc.prop); got != tc.want {
			t.Errorf("%s: %s = %q, want %q", tc.css, tc.prop, got, tc.want)
		}
	}
	cs := styleOf(t, "#p { scroll-margin-top: 2em; scroll-padding-bottom: 25% }", simpleTree(), "p")
	if cs.ScrollMarginTop.ResolvePx(0) != 32 || cs.ScrollPaddingBottom.ResolvePx(200) != 50 {
		t.Errorf("ScrollMarginTop %v, ScrollPaddingBottom %v", cs.ScrollMarginTop, cs.ScrollPaddingBottom)
	}
}

package css

import "testing"

// Every longhand has a parseable initial value that serializes to
// something non-empty, and every property accepts CSS-wide keywords.
func TestPropertyTable(t *testing.T) {
	ensureInit()
	cs := InitialStyle()
	for _, d := range propTable[1:] {
		if !d.isShorthand() && !d.ignored {
			if got := cs.GetPropertyValue(d.name); got == "" {
				t.Errorf("%s: empty initial serialization", d.name)
			}
		}
		for _, kw := range []string{"inherit", "initial", "unset", "revert", "revert-layer"} {
			if internalProps[d.name] {
				continue // not exposed (mask-position-x/y)
			}
			if d.unimplemented {
				// accepted by the parser, reported unsupported
				if SupportsDeclarationText(d.name, kw) || len(ParseDeclarations(d.name+":"+kw)) != 1 {
					t.Errorf("%s (unimplemented): %s", d.name, kw)
				}
				continue
			}
			if !SupportsDeclarationText(d.name, kw) {
				t.Errorf("%s: %s rejected", d.name, kw)
			}
		}
	}
	if !IsKnownProperty("margin") || !IsShorthand("margin") || IsShorthand("color") || !IsInherited("color") || IsInherited("width") {
		t.Errorf("property predicates")
	}
	if !IsKnownProperty("-webkit-box-shadow") || IsKnownProperty("not-a-property") {
		t.Errorf("aliases")
	}
	if len(Longhands("border")) < 12 || len(AllProperties()) < 250 {
		t.Errorf("Longhands(border)=%d AllProperties=%d", len(Longhands("border")), len(AllProperties()))
	}
	if PropertyName(PropertyID("color")) != "color" {
		t.Errorf("PropertyName/ID")
	}
}

func TestComputedShorthandSerialization(t *testing.T) {
	root := E("div", "id=d")
	tests := []struct{ css, prop, want string }{
		{"#d { margin: 1px 2px 3px 4px }", "margin", "1px 2px 3px 4px"},
		{"#d { padding: 5px }", "padding", "5px"},
		{"#d { border: 2px solid red }", "border", "2px solid rgb(255, 0, 0)"},
		{"#d { border-radius: 5px }", "border-radius", "5px"},
		{"#d { flex: 1 }", "flex", "1 1 0%"},
		{"#d { gap: 3px }", "gap", "3px"},
		{"#d { overflow: hidden }", "overflow", "hidden"},
		{"#d { font: italic 700 20px/2 serif }", "font", "italic 700 20px / 40px serif"},
		{"#d { grid-area: 1 / 2 }", "grid-area", "1 / 2"},
		{"#d { list-style: none }", "list-style", "outside none none"},
	}
	for _, tt := range tests {
		if got := gp(t, tt.css, root, "d", tt.prop); got != tt.want {
			t.Errorf("%s: %s = %q want %q", tt.css, tt.prop, got, tt.want)
		}
	}
}

// Properties that parse but have no effect must not be claimed by
// @supports / CSS.supports() (ars technica used anchor positioning behind
// @supports and got neither the anchored nor the fallback layout).
func TestSupportsUnimplemented(t *testing.T) {
	no := []string{
		"(scrollbar-gutter: stable)", "(animation-timeline: scroll())", "(scroll-snap-type: x mandatory)",
		"(initial-letter: 2)", "(field-sizing: content)", "(view-transition-name: x)",
		"(scroll-timeline: --t)",
		"(display: flex) and (scrollbar-gutter: stable)",
	}
	yes := []string{
		"(display: grid)", "(container-type: inline-size)", "(-webkit-font-smoothing: antialiased)",
		"(text-size-adjust: 100%)", "not (scrollbar-gutter: stable)", "(display: flex) or (scrollbar-gutter: stable)",
		// anchor positioning is implemented (anchor.go, layout/anchor.go)
		"(anchor-name: --a)", "(position-anchor: --a)", "(position-area: top)", "(position-try: flip-block)",
		"(--x: 1)", "(scroll-margin: 4px)", "(scroll-padding-block: 10%)",
	}
	for _, c := range no {
		sc, ok := ParseSupportsCondition(c)
		if ok && sc.Eval() {
			t.Errorf("@supports %s = true, want false", c)
		}
	}
	for _, c := range yes {
		sc, ok := ParseSupportsCondition(c)
		if !ok || !sc.Eval() {
			t.Errorf("@supports %s = false, want true", c)
		}
	}
	if SupportsDeclarationText("field-sizing", "content") || SupportsDeclarationText("Scrollbar-Gutter", "stable") {
		t.Errorf("CSS.supports() claims an unimplemented property")
	}
	// still parsed: CSSOM keeps the declaration
	if d := ParseDeclarations("field-sizing: content; scrollbar-gutter: stable"); len(d) != 2 {
		t.Errorf("unimplemented properties must still parse, got %d", len(d))
	}
	// and a sheet rule guarded by them is dropped
	root := E("div", "id=d")
	if got := gp(t, "@supports (scrollbar-gutter: stable) { #d { width: 5px } }", root, "d", "width"); got != "auto" {
		t.Errorf("@supports rule applied: width %s", got)
	}
}

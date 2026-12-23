package css

import "testing"

// Canonical specified serializations matched against Chromium (WPT
// css/*/parsing).
func TestSpecifiedCanonicalForms(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"mask", "repeat no-repeat", "repeat-x"},
		{"mask-repeat", "no-repeat repeat, round round", "repeat-y, round"},
		{"mask", "intersect no-clip space round 1px 2px / contain stroke-box linear-gradient(to left bottom, red, blue) luminance",
			"linear-gradient(to left bottom, red, blue) 1px 2px / contain space round stroke-box no-clip intersect luminance"},
		{"mask-position", "center left 1px", ""},
		{"box-shadow", "-4px 4px 0 green", "green -4px 4px 0px"},
		{"clip-path", "inset(0 1px)", "inset(0px 1px)"},
		{"text-decoration-line", "blink underline", "underline blink"},
		{"text-underline-position", "right under", "under right"},
		{"text-underline-position", "auto under", ""},
		{"content", "counter(a, DECIMAL)", "counter(a)"},
		{"content", `counters(a, ".", decimal) / "alt"`, `counters(a, ".") / "alt"`},
		{"content", "open-quote / no-close-quote", ""},
		{"content", "counter(a, symbols())", ""},
		{"content", `counter(a, symbols(numeric "a"))`, ""},
		{"border-top-left-radius", "10px", "10px"},
	}
	for _, c := range cases {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != c.want {
			t.Errorf("%s: %q = %q, want %q", c.prop, c.in, got, c.want)
		}
	}
	b := ParseDeclarationBlock("border-radius: 10px")
	if got := b.GetPropertyValue("border-top-left-radius"); got != "10px" {
		t.Errorf("border-radius: 10px -> border-top-left-radius = %q", got)
	}
}

func TestNthSelectorText(t *testing.T) {
	cases := map[string]string{
		":nth-child(1n+0)":            ":nth-child(n)",
		":nth-child( +n + 7 )":        ":nth-child(n+7)",
		":nth-last-of-type(  N- 123)": ":nth-last-of-type(n-123)",
		":nth-child(odd)":             ":nth-child(2n+1)",
		":nth-child(0n+5)":            ":nth-child(5)",
		":is(:nth-child(-n+0)) a":     ":is(:nth-child(-n)) a",
		":nth-child(2n of .a, .b)":    ":nth-child(2n of .a, .b)",
	}
	for in, want := range cases {
		sh := ParseStylesheet(in+" {}", "", OriginAuthor)
		if len(sh.Rules) != 1 {
			t.Errorf("%q: %d rules", in, len(sh.Rules))
			continue
		}
		if got := sh.Rules[0].(*StyleRule).SelectorText; got != want {
			t.Errorf("%q: selectorText %q, want %q", in, got, want)
		}
	}
}

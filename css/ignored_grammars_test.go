package css

import "testing"

func TestIgnoredPropertyGrammars(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"scrollbar-gutter", "both-edges stable", "stable both-edges"},
		{"scrollbar-gutter", "auto both", ""},
		{"scroll-snap-type", "inline proximity", "inline"},
		{"scroll-snap-type", "y mandatory", "y mandatory"},
		{"scroll-snap-type", "mandatory x", ""},
		{"scroll-snap-align", "start start", "start"},
		{"scroll-snap-align", "start end center", ""},
		{"field-sizing", "normal", ""},
		{"ruby-position", "over under", ""},
		{"text-size-adjust", "-100%", ""},
		{"text-size-adjust", "10px", ""},
		{"text-size-adjust", "200%", "200%"},
		{"hyphenate-character", `"-" "="`, ""},
		{"view-transition-name", "foo foo", ""},
		{"view-transition-name", "match-element", "match-element"},
		{"view-transition-class", "foo none", ""},
		{"view-transition-class", "foo bar", "foo bar"},
		{"anchor-scope", "--a --b", ""},
		{"anchor-scope", "--a, --b", "--a, --b"},
		{"position-visibility", "no-overflow anchors-valid", "anchors-valid no-overflow"},
		{"position-visibility", "always no-overflow", ""},
		{"text-autospace", "insert punctuation ideograph-alpha", "ideograph-alpha punctuation insert"},
		{"text-spacing-trim", "auto space-all", ""},
		{"font-language-override", `"ENG "`, `"ENG"`},
		{"font-language-override", `"turkish"`, ""},
		{"text-emphasis-position", "right under", "under right"},
		{"text-emphasis-position", "left over right", ""},
		{"page", "auto", "auto"},
		{"overflow-anchor", "auto none", ""},
	}
	for _, c := range cases {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != c.want {
			t.Errorf("%s: %q = %q, want %q", c.prop, c.in, got, c.want)
		}
	}
}

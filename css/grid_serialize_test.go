package css

import "testing"

// TestGridSerialization checks canonical specified-value serialization
// of grid properties (WPT css-grid/parsing, matching Blink).
func TestGridSerialization(t *testing.T) {
	tests := []struct{ decl, prop, want string }{
		{"grid-row: az 2", "grid-row-start", "2 az"},
		{"grid-column-start: 2 i span", "grid-column-start", "span 2 i"},
		{"grid-column-start: span 1 i", "grid-column-start", "span i"},
		{"grid-column-end: AuTo", "grid-column-end", "auto"},
		{"grid-area: 2 / 2", "grid-area", "2 / 2"},
		{"grid-auto-flow: row dense", "grid-auto-flow", "dense"},
		{"grid-auto-flow: dense column", "grid-auto-flow", "column dense"},
		{`grid-template-areas: "  a  	  b  "`, "grid-template-areas", `"a b"`},
		{`grid-template-areas: "first ..."`, "grid-template-areas", `"first ."`},
		{"grid-template-columns: [] 150px [] 1fr []", "grid-template-columns", "150px 1fr"},
		{"grid-template-columns: repeat(1, [] 10px [])", "grid-template-columns", "repeat(1, 10px)"},
		{"grid-template-rows: subgrid [] [a]", "grid-template-rows", "subgrid [] [a]"},
		{`grid-template: "a" [a] [b] "b"`, "grid-template", `"a" [a b] "b"`},
		{`grid-template: "a" [] [] "b"`, "grid-template", `"a" "b"`},
		{`grid-template: "a" / 0`, "grid-template", `"a" / 0px`},
		{`grid: [] "a" 10px`, "grid", `"a" 10px`},
	}
	for _, tt := range tests {
		b := ParseDeclarationBlock(tt.decl)
		if got := b.GetPropertyValue(tt.prop); got != tt.want {
			t.Errorf("%q: %s = %q, want %q", tt.decl, tt.prop, got, tt.want)
		}
	}
}

func TestGridInvalid(t *testing.T) {
	for _, d := range []string{
		"grid-template-columns: [one] 10px [two] [three]",
		"grid-template-columns: [auto] 1px",
		"grid-template-columns: auto repeat(auto-fill, 10px)",
		"grid-template-columns: repeat(auto-fill, auto)",
		"grid-template-columns: 10px repeat(auto-fill, fit-content(20px))",
		"grid-template-columns: repeat(auto-fill, 10px) repeat(auto-fit, 10px)",
		"grid-column: first span 1 / last",
		"grid-row: 5 nav / last span 7",
		`grid-template: "a" none`,
		`grid-template: "a" / none`,
		`grid: [] [] "a"`,
	} {
		if b := ParseDeclarationBlock(d); b.Length() != 0 {
			t.Errorf("%q: accepted (%q)", d, b.CssText())
		}
	}
	for _, d := range []string{
		"grid-template-columns: 10px repeat(auto-fill, minmax(10px, 1fr)) 20%",
		"grid-template-columns: repeat(auto-fit, minmax(min-content, 10px))",
		"grid-column: span 2 first / 3 last",
	} {
		if b := ParseDeclarationBlock(d); b.Length() == 0 {
			t.Errorf("%q: rejected", d)
		}
	}
}

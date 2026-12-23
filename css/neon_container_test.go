package css

import "testing"

// Independent review (Neon) M9: relative lengths in @container size queries
// resolve against the query container's font (css-contain-3 6.1), not a
// parse-time 16px / zero viewport; media queries use the initial font and
// the viewport. L2: a bare trailing "important" in a style() query is part
// of the value.
func TestNeonContainerRelativeUnitsAndStyleImportant(t *testing.T) {
	tree := func() *tElem {
		return E("html", "", E("body", "id=body",
			E("div", "id=c class=c", E("p", "id=p")),
		))
	}
	base := ".c { container-type: inline-size; font-size: 20px; line-height: 30px } html { font-size: 10px } "
	sizes := map[string][2]float64{"c": {350, 100}}
	tests := []struct {
		css, want string
	}{
		{"@container (min-width: 20em) { #p { width: 1px } }", "auto"},           // 20em = 400px > 350px
		{"@container (min-width: 17em) { #p { width: 1px } }", "1px"},            // 340px
		{"@container (min-width: 30rem) { #p { width: 1px } }", "1px"},           // 300px (root 10px)
		{"@container (min-width: 40rem) { #p { width: 1px } }", "auto"},          // 400px
		{"@container (width > 11lh) { #p { width: 1px } }", "1px"},               // 330px
		{"@container (width > 12lh) { #p { width: 1px } }", "auto"},              // 360px
		{"@container (width < 35vw) { #p { width: 1px } }", "1px"},               // 358.4px (viewport 1024)
		{"@container (width < 30vw) { #p { width: 1px } }", "auto"},              // 307.2px
		{"@container (width < calc(10em + 200px)) { #p { width: 1px } }", "1px"}, // 400px
		{".c { --x: foo important } @container style(--x: foo important) { #p { width: 3px } }", "3px"},
		{".c { --x: foo } @container style(--x: foo !important) { #p { width: 3px } }", "auto"},
	}
	for _, tt := range tests {
		cs := cqStyle(t, base+tt.css, tree(), "p", sizes)
		if got := cs.GetPropertyValue("width"); got != tt.want {
			t.Errorf("%s\n  width = %q want %q", tt.css, got, tt.want)
		}
	}
	// media queries: em is the initial font size, vw the viewport
	env := &MediaEnv{Width: 1000, Height: 500, DPR: 1}
	for q, want := range map[string]bool{
		"(min-width: 62em)":               true, // 992px
		"(min-width: 63em)":               false,
		"(min-width: 50vw)":               true,
		"(max-width: 50vw)":               false,
		"(min-height: 100vh)":             true,
		"(min-width: calc(50vw + 400px))": true,
		"(min-width: calc(50vw + 600px))": false,
	} {
		if got := ParseMediaQueryList(q).Matches(env); got != want {
			t.Errorf("@media %s = %v want %v", q, got, want)
		}
	}
}

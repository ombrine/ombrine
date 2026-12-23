package css

import "testing"

func TestMediaQueries(t *testing.T) {
	env := &MediaEnv{Width: 800, Height: 600, DPR: 2, ColorGamut: "srgb"}
	tests := []struct {
		q    string
		want bool
	}{
		{"", true},
		{"all", true},
		{"screen", true},
		{"print", false},
		{"not print", true},
		{"only screen", true},
		{"tv", false},
		{"not tv", true},
		{"screen, print", true},
		{"print, tv", false},
		{"(min-width: 800px)", true},
		{"(min-width: 801px)", false},
		{"(max-width: 50em)", true},
		{"(width: 800px)", true},
		{"(width > 799px)", true},
		{"(width >= 800px)", true},
		{"(width < 800px)", false},
		{"(400px < width <= 800px)", true},
		{"(400px < width < 800px)", false},
		{"(800px >= width)", true},
		{"(width)", true},
		{"(height: 600px) and (orientation: landscape)", true},
		{"(orientation: portrait)", false},
		{"(aspect-ratio: 4/3)", true},
		{"(min-aspect-ratio: 1/1)", true},
		{"(max-aspect-ratio: 1/1)", false},
		{"(resolution: 2dppx)", true},
		{"(min-resolution: 192dpi)", true},
		{"(-webkit-min-device-pixel-ratio: 2)", true},
		{"(min-resolution: 3x)", false},
		{"(prefers-color-scheme: dark)", false},
		{"(prefers-color-scheme: light)", true},
		{"(prefers-reduced-motion: reduce)", false},
		{"(prefers-reduced-motion: no-preference)", true},
		{"(hover: hover)", true},
		{"(pointer: fine)", true},
		{"(any-pointer: coarse)", false},
		{"(color)", true},
		{"(min-color: 8)", true},
		{"(monochrome)", false},
		{"(color-gamut: srgb)", true},
		{"(color-gamut: p3)", false},
		{"(scripting: enabled)", true},
		{"(display-mode: browser)", true},
		{"(forced-colors: none)", true},
		{"(grid)", false},
		{"(update: fast)", true},
		{"not (width < 100px)", true},
		{"(width > 100px) and (not (height > 1000px))", true},
		{"(width < 100px) or (height > 100px)", true},
		{"screen and (min-width: 100px) and (max-width: 1000px)", true},
		{"(unknown-feature: 1)", false},
		{"not (unknown-feature: 1)", false},
		{"(min-width: calc(100px + 100px))", true},
		{"(min-width: 10)", false},
		{"(width: 0)", false},
		{"garbage here", false},
		{"screen and", false},
		{"(min-width: 100px), print", true},
		{"(min-width: 100px) and print", false},
		{"(min-width: 1px) or (max-width: 2px) and (color)", false},
		{"(width >= 800px) and (width <= 800px)", true},
		{"(device-width: 800px)", true},
	}
	for _, tt := range tests {
		l := ParseMediaQueryList(tt.q)
		if got := l.Matches(env); got != tt.want {
			t.Errorf("%q = %v want %v (parsed %q)", tt.q, got, tt.want, l.String())
		}
	}
	printEnv := &MediaEnv{Width: 800, Height: 600, Print: true, PrefersDark: true}
	if !ParseMediaQueryList("print and (prefers-color-scheme: dark)").Matches(printEnv) {
		t.Errorf("print env")
	}
	// printing with shrink-to-fit: the size features see the page area
	shrunk := &MediaEnv{Width: 1000, Height: 1320, PageWidth: 740, PageHeight: 980, Print: true}
	for q, want := range map[string]bool{"(min-width: 768px)": false, "(max-width: 740px)": true,
		"(min-height: 1000px)": false, "(orientation: portrait)": true, "(max-width: 50em)": true} {
		if got := ParseMediaQueryList(q).Matches(shrunk); got != want {
			t.Errorf("page area: %q = %v want %v", q, got, want)
		}
	}
}

func TestMediaQuerySerialization(t *testing.T) {
	tests := []struct{ in, want string }{
		{"SCREEN", "screen"},
		{"screen and (min-width:100px)", "screen and (min-width: 100px)"},
		{"not print, (color)", "not print, (color)"},
		{"(width>=100px)", "(width >= 100px)"},
	}
	for _, tt := range tests {
		if got := ParseMediaQueryList(tt.in).String(); got != tt.want {
			t.Errorf("%q serializes %q want %q", tt.in, got, tt.want)
		}
	}
}

func TestMediaRulesInEngine(t *testing.T) {
	sheet := ParseStylesheet(`
		a { color: red }
		@media (min-width: 1000px) { a { color: blue } }
		@media (max-width: 999px) { a { width: 5px } }
	`, "", OriginAuthor)
	el := E("a", "")
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{sheet})
	eng.SetMedia(MediaEnv{Width: 500, Height: 500})
	cs := eng.Compute(el, nil, nil, PseudoNone)
	if cs.Color.R != 255 || cs.Width != Px(5) {
		t.Errorf("narrow: %v %v", cs.Color, cs.Width)
	}
	eng.SetMedia(MediaEnv{Width: 1200, Height: 500})
	cs = eng.Compute(el, nil, nil, PseudoNone)
	if cs.Color.B != 255 || !cs.Width.IsAuto() {
		t.Errorf("wide: %v %v", cs.Color, cs.Width)
	}
}

func TestSupports(t *testing.T) {
	tests := []struct {
		c    string
		want bool
	}{
		{"(display: grid)", true},
		{"(display: foo)", false},
		{"not (display: foo)", true},
		{"(display: grid) and (color: red)", true},
		{"(display: grid) and (color: bogus)", false},
		{"(display: foo) or (color: red)", true},
		{"((display: grid))", true},
		{"(--custom: anything)", true},
		{"(color: red !important)", true},
		{"(unknown-prop: 1)", false},
		{"(margin: 1px 2px 3px 4px)", true},
		{"(margin: 1px 2px 3px 4px 5px)", false},
		{"selector(a > b)", true},
		{"selector(:has(a))", true},
		{"selector(:foo)", false},
		{"font-format(woff)", true},
		{"font-format(woff2)", true},
		{"font-format(embedded-opentype)", false},
		{"font-tech(color-COLRv1)", false},
		{"(gap: 1px)", true},
		{"(color: color-mix(in srgb, red, blue))", true},
		{"(width: calc(1px + 2%))", true},
		{"(aspect-ratio: 16 / 9)", true},
		{"(-webkit-appearance: none)", true},
		{"(backdrop-filter: blur(2px))", true},
		{"(inset: 0)", true},
		{"func(x)", false},
		{"(display: grid) or", false},
	}
	for _, tt := range tests {
		c, ok := ParseSupportsCondition(tt.c)
		got := ok && c.Eval()
		if got != tt.want {
			t.Errorf("@supports %s = %v want %v", tt.c, got, tt.want)
		}
	}
	if !SupportsDeclarationText("display", "flex") || SupportsDeclarationText("display", "flexx") {
		t.Errorf("SupportsDeclarationText")
	}
}

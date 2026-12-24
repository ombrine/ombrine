package css

import (
	"strings"
	"testing"
)

func ruleTexts(rules []Rule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.CSSText())
	}
	return out
}

func TestParseStylesheetBasic(t *testing.T) {
	s := ParseStylesheet(`
		@charset "utf-8";
		a { color: red; background: blue !important }
		b, c > d { margin: 0 }
	`, "", OriginAuthor)
	if len(s.Rules) != 2 {
		t.Fatalf("rules = %d: %v", len(s.Rules), ruleTexts(s.Rules))
	}
	r := s.Rules[0].(*StyleRule)
	if r.SelectorText != "a" || len(r.Declarations()) != 2 || !r.Declarations()[1].Important || r.Declarations()[0].Important {
		t.Errorf("rule 0: %+v", r)
	}
	if got := r.CSSText(); got != "a { color: red; background: blue !important; }" {
		t.Errorf("CSSText = %q", got)
	}
	if len(s.Rules[1].(*StyleRule).Selectors) != 2 {
		t.Errorf("selector list")
	}
}

// Error recovery per CSS Syntax 3.
func TestParserRecovery(t *testing.T) {
	tests := []struct {
		src   string
		rules int
		check func(t *testing.T, s *Stylesheet)
	}{
		{"a { color: red; ; ; color: ; width: 10px }", 1, func(t *testing.T, s *Stylesheet) {
			r := s.Rules[0].(*StyleRule)
			if len(r.Declarations()) != 3 {
				t.Errorf("decls: %v", r.CSSText())
			}
		}},
		{"a { color red; width: 1px }", 1, func(t *testing.T, s *Stylesheet) {
			r := s.Rules[0].(*StyleRule)
			if len(r.Declarations()) != 1 || r.Declarations()[0].Name != "width" {
				t.Errorf("decls: %v", r.CSSText())
			}
		}},
		{"a{color:red} }} b{color:blue}", 1, nil}, // stray "}}" makes "}} b" one bad selector
		{"a{color:red} @foo bar; b{color:blue}", 3, nil},
		{"a{color:red} @foo { x { y } } b{color:blue}", 3, nil},
		{"a{color:red} b{color:blue", 2, nil},    // unclosed block at EOF
		{"a{color:red} (b{c:d}) e{f:g}", 1, nil}, // "(b{c:d}) e" is one (invalid) prelude
		{"a{color:red} [b{c:d}] e{f:g}", 1, nil},
		{"a{x: ( ; } ) ; y: 1} b{}", 2, func(t *testing.T, s *Stylesheet) {
			r := s.Rules[0].(*StyleRule)
			if len(r.Declarations()) != 2 {
				t.Errorf("decls: %v", r.CSSText())
			}
		}},
		{"a{color:red}<!-- b{color:blue} -->", 2, nil},
		{"a{color:\"unterminated\n; width: 1px}", 1, func(t *testing.T, s *Stylesheet) {
			r := s.Rules[0].(*StyleRule)
			if p := r.compiledDecls(); len(p) != 1 || p[0].id != PropertyID("width") {
				t.Errorf("decls: %v", r.CSSText())
			}
		}},
		{"a:hover:: { color: red } b {}", 1, nil},
		// a top-level group rule's body is a rule list (Chromium 156):
		// "garbage; b" is one invalid prelude
		{"@media screen { a { color: red } garbage; b { color: blue } }", 1, func(t *testing.T, s *Stylesheet) {
			m := s.Rules[0].(*MediaRule)
			if len(m.Rules) != 1 {
				t.Errorf("media rules: %v", ruleTexts(m.Rules))
			}
		}},
		{"a { color: red !important !important }", 1, func(t *testing.T, s *Stylesheet) {
			if len(s.Rules[0].(*StyleRule).compiledDecls()) != 0 {
				t.Errorf("double !important should be invalid")
			}
		}},
		{"a { color: red ! important }", 1, func(t *testing.T, s *Stylesheet) {
			r := s.Rules[0].(*StyleRule)
			if !r.Declarations()[0].Important {
				t.Errorf("'! important' should be important")
			}
		}},
	}
	for _, tt := range tests {
		s := ParseStylesheet(tt.src, "", OriginAuthor)
		if len(s.Rules) != tt.rules {
			t.Errorf("%q: got %d rules %v", tt.src, len(s.Rules), ruleTexts(s.Rules))
			continue
		}
		if tt.check != nil {
			tt.check(t, s)
		}
	}
}

func TestParseAtRules(t *testing.T) {
	s := ParseStylesheet(`
		@import url("a.css") screen;
		@import "b.css" layer(base) supports(display: grid) print;
		@namespace svg url(http://www.w3.org/2000/svg);
		@media (min-width: 100px) and (max-width: 200px) { a { color: red } }
		@supports (display: grid) and (not (display: foo)) { b { color: blue } }
		@font-face { font-family: "My Font"; src: local(Foo), url(f.woff2) format("woff2"), url(f.ttf); font-weight: 100 900; unicode-range: U+0-7F, U+100-17F; font-display: swap }
		@keyframes spin { from { transform: rotate(0deg) } 50%, 75% { opacity: .5 } to { transform: rotate(360deg) } }
		@layer a, b.c;
		@layer d { e { color: green } }
		@page :first { margin: 1in }
		@property --x { syntax: '<length>'; inherits: false; initial-value: 4px }
		@container card (min-width: 400px) { f { color: red } }
		@scope (.card) to (.content) { img { border: 1px solid } }
		@starting-style { g { opacity: 0 } }
		@unknown-thing foo { bar }
	`, "http://example.com/css/main.css", OriginAuthor)
	types := map[RuleType]int{}
	for _, r := range s.Rules {
		types[r.Type()]++
	}
	imp := s.Rules[0].(*ImportRule)
	if imp.URL != "http://example.com/css/a.css" || imp.Media.String() != "screen" {
		t.Errorf("import 0: %+v (%s)", imp, imp.Media.String())
	}
	imp2 := s.Rules[1].(*ImportRule)
	if !imp2.HasLayer || strings.Join(imp2.Layer, ".") != "base" || imp2.Supports == nil || imp2.Media.String() != "print" {
		t.Errorf("import 1: %+v", imp2)
	}
	if len(s.Imports) != 2 {
		t.Errorf("Imports = %d", len(s.Imports))
	}
	if s.Namespaces["svg"] != NamespaceSVG {
		t.Errorf("namespaces: %v", s.Namespaces)
	}
	var ff *FontFaceRule
	var kf *KeyframesRule
	var pr *PropertyRule
	for _, r := range s.Rules {
		switch x := r.(type) {
		case *FontFaceRule:
			ff = x
		case *KeyframesRule:
			kf = x
		case *PropertyRule:
			pr = x
		}
	}
	if ff == nil || ff.Family != "My Font" || len(ff.Sources) != 3 || ff.Sources[0].Local != "Foo" ||
		ff.Sources[1].URL != "http://example.com/css/f.woff2" || ff.Sources[1].Format != "woff2" ||
		ff.WeightMin != 100 || ff.WeightMax != 900 || len(ff.UnicodeRange) != 2 || ff.Display != "swap" {
		t.Errorf("font-face: %+v", ff)
	}
	if ff != nil && (!ff.Covers('A') || ff.Covers(0x4E00)) {
		t.Errorf("Covers wrong")
	}
	if kf == nil || kf.Name != "spin" || len(kf.Keyframes) != 3 || len(kf.Keyframes[1].Offsets) != 2 || kf.Keyframes[2].Offsets[0] != 1 {
		t.Errorf("keyframes: %+v", kf)
	} else if sorted := kf.Sorted(); len(sorted) != 4 || sorted[1].Offset != 0.5 {
		t.Errorf("sorted keyframes: %+v", sorted)
	}
	if pr == nil || pr.Name != "--x" || pr.Inherits || !pr.HasInitial {
		t.Errorf("property: %+v", pr)
	}
	for _, want := range []RuleType{MediaRuleType, SupportsRuleType, LayerStatementRuleType, LayerBlockRuleType, PageRuleType, ContainerRuleType, ScopeRuleType, StartingStyleRuleType} {
		if types[want] != 1 {
			t.Errorf("rule type %v count = %d", want, types[want])
		}
	}
}

func TestImportAfterRuleIgnored(t *testing.T) {
	s := ParseStylesheet(`a{} @import "x.css"; @namespace foo url(bar);`, "", OriginAuthor)
	if len(s.Rules) != 1 || len(s.Imports) != 0 {
		t.Errorf("late @import/@namespace must be ignored: %v", ruleTexts(s.Rules))
	}
}

func TestNesting(t *testing.T) {
	s := ParseStylesheet(`
		.a {
			color: red;
			.b { color: blue }
			&:hover { color: green }
			> .c { color: yellow }
			.d & { color: pink }
			@media (min-width: 1px) { color: purple }
			width: 1px;
		}`, "", OriginAuthor)
	r := s.Rules[0].(*StyleRule)
	if len(r.Rules) != 6 {
		t.Fatalf("nested rules = %d: %v", len(r.Rules), ruleTexts(r.Rules))
	}
	b := E("div", "class=a", E("div", "id=b class=b.c"))
	inner := b.kids[0]
	check := func(i int, el Element, want bool) {
		sr, ok := r.Rules[i].(*StyleRule)
		if !ok {
			t.Errorf("rule %d is %T", i, r.Rules[i])
			return
		}
		if got := sr.Selectors.Matches(el); got != want {
			t.Errorf("nested rule %d (%s) match = %v", i, sr.SelectorText, got)
		}
	}
	check(0, inner, true)
	check(1, b, false)
	b.states[StateHover] = true
	check(1, b, true)
	check(2, inner, true)
	check(3, inner, false)
	// computed: nested declarations after rules still apply
	b.states[StateHover] = false
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{s})
	cs := eng.Compute(b, nil, nil, PseudoNone)
	if cs.Width != Px(1) || cs.Color != (Color{R: 128, G: 0, B: 128, A: 255}) {
		t.Errorf("nested decls: width=%v color=%v", cs.Width, cs.Color)
	}
}

func TestDeepNestingNoPanic(t *testing.T) {
	src := strings.Repeat("a{", 10000) + strings.Repeat("}", 10000)
	ParseStylesheet(src, "", OriginAuthor)
	src = "a{b:" + strings.Repeat("(", 100000) + "}"
	ParseStylesheet(src, "", OriginAuthor)
	src = strings.Repeat("@media screen{", 5000)
	ParseStylesheet(src, "", OriginAuthor)
	ParseSelector(strings.Repeat(":is(", 10000) + "a" + strings.Repeat(")", 10000))
	ParseSelector(strings.Repeat(":not(", 10000))
}

func TestParseDeclarations(t *testing.T) {
	d := ParseDeclarations("color: red; bogus: 1; width: 10px !important; margin: 1px 2px; --x: {a}")
	var names []string
	for _, x := range d {
		names = append(names, x.Name)
	}
	if strings.Join(names, ",") != "color,width,margin,--x" {
		t.Errorf("names = %v", names)
	}
	if !d[1].Important {
		t.Errorf("important lost")
	}
}

func TestSerializeValue(t *testing.T) {
	tests := []struct{ in, want string }{
		{"1px  solid   red", "1px solid red"},
		{"calc( 1px + 2% )", "calc(1px + 2%)"},
		{`url(a.png) "str"`, `url(a.png) "str"`},
		{"a/**/b", "a/**/b"},
		{"1px -2px", "1px -2px"},
		{"rgb(0,0,0)", "rgb(0,0,0)"},
	}
	for _, tt := range tests {
		if got := SerializeValue(trimWS(ParseComponentValues(tt.in))); got != tt.want {
			t.Errorf("SerializeValue(%q) = %q want %q", tt.in, got, tt.want)
		}
	}
}

func TestParseRule(t *testing.T) {
	r, ok := ParseRule("a { color: red }", nil)
	if !ok || r.Type() != StyleRuleType {
		t.Fatalf("ParseRule failed")
	}
	if _, ok := ParseRule("a {} b {}", nil); ok {
		t.Errorf("two rules should fail")
	}
	if _, ok := ParseRule("@media print { a {} }", nil); !ok {
		t.Errorf("@media rule failed")
	}
}

func TestStylesheetCSSTextRoundTrip(t *testing.T) {
	src := `@media screen and (min-width: 100px) { a { color: red; } }`
	s := ParseStylesheet(src, "", OriginAuthor)
	again := ParseStylesheet(s.CSSText(), "", OriginAuthor)
	if s.CSSText() != again.CSSText() {
		t.Errorf("round trip:\n%s\n%s", s.CSSText(), again.CSSText())
	}
}

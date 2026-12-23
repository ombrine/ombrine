package css

import (
	"strings"
	"testing"
)

// substTree is html > body > div#d > span#s; attrs are set on #s.
func substTree(attrs map[string]string) *tElem {
	s := E("span", "id=s")
	for k, v := range attrs {
		s.attrs[k] = v
	}
	return E("html", "id=html", E("body", "id=body", E("div", "id=d", s)))
}

func TestAttrFunction(t *testing.T) {
	tests := []struct {
		attrs     map[string]string
		css, prop string
		want      string
	}{
		{map[string]string{"data-w": "10"}, "#s { width: attr(data-w px) }", "width", "10px"},
		{map[string]string{"data-w": "10"}, "#s { width: calc(attr(data-w px) + 1px) }", "width", "11px"},
		{map[string]string{"data-w": "10px"}, "#s { width: attr(data-w px, 3px) }", "width", "3px"},
		{map[string]string{"data-w": "10px"}, "#s { width: attr(data-w type(<length>)) }", "width", "10px"},
		{map[string]string{"data-w": "10"}, "#s { width: attr(data-w type(<length>), 4px) }", "width", "4px"},
		{map[string]string{"data-w": "abc"}, "#s { --x: attr(data-w) }", "--x", `"abc"`},
		{map[string]string{"data-w": "abc"}, "#s { --x: attr(data-w raw-string) }", "--x", `"abc"`},
		{nil, "#s { --x: attr(data-w, fb) }", "--x", "fb"},
		{nil, "#s { --x: attr(data-w) }", "--x", `""`},
		{map[string]string{"data-c": "green"}, "#s { color: attr(data-c type(<color>)) }", "color", "rgb(0, 128, 0)"},
		{map[string]string{"data-c": "lighter"}, "#s { font-weight: attr(data-c type(<number> | lighter | bold), bold) }", "font-weight", "100"},
		{map[string]string{"data-c": "10"}, "#s { --x: attr(data-c type(<number>)) 11 }", "--x", "10 11"},
		{map[string]string{"data-c": `"a" "b"`}, "#s { --x: attr(data-c type(<string>+)) }", "--x", `"a" "b"`},
		{map[string]string{"data-c": "var(--y)"}, "#s { --y: 3; --x: attr(data-c type(*)) }", "--x", "3"},
		// attr() cycles: the outermost expansion of the repeated name takes its fallback
		{map[string]string{"data-c": "attr(data-c type(<length>), 3px)"}, "#s { --x: attr(data-c type(<length>), 11px) }", "--x", "11px"},
		{map[string]string{"data-c": "attr(data-b type(*), 2px)", "data-b": "attr(data-c type(*), 4px)"},
			"#s { --x: attr(data-c type(*), 1px) }", "--x", "1px"},
		// a var() cycle through an attribute invalidates the property
		{map[string]string{"data-c": "var(--x)"}, "#s { --x: attr(data-c type(*), 3px) }", "--x", ""},
		// unused fallbacks add no dependency
		{map[string]string{"data-c": "3"}, "#s { --x: attr(data-c type(*), var(--x)) }", "--x", "3"},
		// CSS-wide keywords from attr()
		{map[string]string{"data-c": "inherit"}, "#d { --x: 4px } #s { --x: 3px; --x: attr(data-c type(*)) }", "--x", "4px"},
		{map[string]string{"data-c": "inherit"}, "#d { color: blue } #s { color: red; color: attr(data-c type(*)) }", "color", "rgb(0, 0, 255)"},
		// substitution in the name/type part
		{map[string]string{"data-c": "10"}, "#s { --t: data-c type(<number>); font-weight: attr(var(--t)) }", "font-weight", "10"},
		{map[string]string{"data-c": "10"}, "#s { --t: data-c type(<number>), 7; font-weight: attr(var(--t)) }", "font-weight", "400"},
		{map[string]string{"data-c": "3EM"}, "#s { --x: attr(data-c type(<length>)) }", "--x", "3em"},
		// legacy content: attr() computes to a string
		{map[string]string{"data-c": "hi"}, "#s { content: attr(data-c) }", "content", `"hi"`},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, substTree(tt.attrs), "s", tt.prop)
		if got != tt.want {
			t.Errorf("%v %s\n  %s = %q want %q", tt.attrs, tt.css, tt.prop, got, tt.want)
		}
	}
}

func TestAttrSecurity(t *testing.T) {
	const url = "https://example.test/a.png"
	tests := []struct {
		attr, css, prop, want string
	}{
		{url, "#s { --x: image-set(attr(data-u)) }", "--x", `image-set("` + url + `")`},
		{url, "#s { background-image: image-set(attr(data-u)) }", "background-image", "none"},
		{url, "#s { --x: attr(data-u); background-image: image-set(var(--x)) }", "background-image", "none"},
		{"url(" + url + ")", "#s { background-image: attr(data-u type(*)) }", "background-image", "none"},
		{"image/png", "#s { background-image: image-set(url(" + url + ") 1x type(attr(data-u))) }", "background-image", "none"},
		{"red", "#s { background-image: image-set(linear-gradient(attr(data-u type(<color>)), black) 1x) }", "background-image",
			"image-set(linear-gradient(rgb(255, 0, 0), rgb(0, 0, 0)) 1"},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, substTree(map[string]string{"data-u": tt.attr}), "s", tt.prop)
		if got != tt.want && !(strings.HasSuffix(tt.want, " 1") && strings.HasPrefix(got, tt.want)) {
			t.Errorf("%s\n  %s = %q want %q", tt.css, tt.prop, got, tt.want)
		}
	}
}

func TestIfFunction(t *testing.T) {
	const reg = "@property --len { syntax: '<length>'; inherits: false; initial-value: 3px } " +
		"@property --col { syntax: '<color>'; inherits: true; initial-value: blue } "
	tests := []struct {
		css, prop, want string
	}{
		{"#s { --x: 3; --p: if(style(--x: 3): yes) }", "--p", "yes"},
		{"#s { --x: 3; --p: if(style(--x: 0): yes; else: no) }", "--p", "no"},
		{"#s { --x: 3; --p: if(style(--x): yes; else: no) }", "--p", "yes"},
		{"#s { --p: if(style(--x): yes; else: no) }", "--p", "no"},
		{"#s { --p: if(style(--x: 0): yes) }", "--p", ""},
		{"#s { --p: if(style(--x: 0): yes); --q: var(--p, fb) }", "--q", "fb"},
		{"#s { --x: 3; --p: if(style(--x: 1): a; style(--x: 3): b; else: c) }", "--p", "b"},
		{"#s { --x: 3; --y: 3; --p: if(style(--x: 3) and style(--y: 3): t; else: f) }", "--p", "t"},
		{"#s { --x: 3; --p: if(style(--x: 0) or style(--x: 3): t; else: f) }", "--p", "t"},
		{"#s { --x: 3; --p: if(not style(--x: 0): t; else: f) }", "--p", "t"},
		{"#s { --x: 3; --p: if(style((--x: 3) and (not (--y))): t; else: f) }", "--p", "t"},
		{"#s { --x: 3; --p: if(style(--x) and invalid: t; else: f) }", "--p", "f"},
		{"#s { --x: 3; --p: if(!style(--x): t; else: f) }", "--p", ""},
		{"#s { --x: 3; --p: if(style(--x: 3) t) }", "--p", ""},
		{"#s { --x: 3; --p: if() }", "--p", ""},
		{"#d { --i: a } #s { --i: a; --p: if(style(--i: inherit): t; else: f) }", "--p", "t"},
		{"#s { --x: initial; --p: if(style(--x: initial): t; else: f) }", "--p", "t"},
		{"#s { --e: else; --p: if(var(--e): t; else: f) }", "--p", "t"},
		// ranges
		{"#s { --p: if(style(5 > 3): t; else: f) }", "--p", "t"},
		{"#s { --p: if(style(0 = 0px): t; else: f) }", "--p", "t"},
		{"#s { --p: if(style(0 = 0%): t; else: f) }", "--p", "f"},
		{"#s { --p: if(style(3px > 3): t; else: f) }", "--p", "f"},
		{"#s { --p: if(style(3turn > 3deg): t; else: f) }", "--p", "t"},
		{"#s { --x: 5; --p: if(style(3 < --x <= 5): t; else: f) }", "--p", "t"},
		{"#s { --x: 1s; --p: if(style(--x <= 1000ms): t; else: f) }", "--p", "t"},
		{"#s { font-size: 10px; --p: if(style(1em > 1px): t; else: f) }", "--p", "t"},
		// registered properties compare computed values
		{reg + "#s { --len: 3px; --p: if(style(--len: calc(1px + 2px)): t; else: f) }", "--p", "t"},
		{reg + "#s { --p: if(style(--len: initial): t; else: f) }", "--p", "t"},
		{reg + "#s { --col: green; --p: if(style(--col: rgb(0, 128, 0)): t; else: f) }", "--p", "t"},
		// media() and supports()
		{"#s { --p: if(media(min-width: 1px): t; else: f) }", "--p", "t"},
		{"#s { --p: if(media(max-width: 1px): t; else: f) }", "--p", "f"},
		{"#s { --p: if(supports(display: block): t; else: f) }", "--p", "t"},
		{"#s { --p: if(supports(display: nonsense): t; else: f) }", "--p", "f"},
		{"#s { --p: if(supports(display): t; else: f) }", "--p", "f"},
		// cycles
		{"#s { --p: if(style(--p): a; else: b) }", "--p", ""},
		{"#s { --x: 3; --p: if(style(--x: 3): var(--p); else: v) }", "--p", ""},
		{"#s { --x: 3; --p: if(style(--x: 0): var(--p); else: v) }", "--p", "v"},
		{"#s { --x: 0; --p: if(style(--x: 0): a; style(--p): b) }", "--p", "a"},
		{"#s { --y: var(--y); --p: if(style(--y): t; else: f) }", "--p", "f"},
		{"#s { --x: 11; --y: var(--y); --p: if(style(not (--x: var(--y))): t; else: f) }", "--p", "t"},
		{"#s { --x: 1s; --p: if(style(var(--x) <= 1000ms): t; else: f) }", "--p", "t"},
		{"#s { --x: 1s; --p: if(style(var(--x)): t; else: f) }", "--p", "f"},
		// non-custom properties
		{"#s { --x: 3; width: if(style(--x: 3): 10px; else: 20px) }", "width", "10px"},
		{"#s { --x: 1; width: if(style(--x: 3): 10px; else: 20px) }", "width", "20px"},
		{"#s { width: 5px; width: if(style(--x: 3): 10px) }", "width", "auto"},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, substTree(nil), "s", tt.prop)
		if got != tt.want {
			t.Errorf("%s\n  %s = %q want %q", tt.css, tt.prop, got, tt.want)
		}
	}
}

// Element-dependent values must not be shared between elements through the
// custom-property caches.
func TestAttrNotShared(t *testing.T) {
	a := E("span", "id=a data-c=green")
	b := E("span", "id=b data-c=red")
	root := E("html", "id=html", E("body", "id=body", a, b))
	css := "span { --c: attr(data-c type(<color>)); color: var(--c) } span { width: attr(data-c type(*)) }"
	if got := gp(t, css, root, "a", "color"); got != "rgb(0, 128, 0)" {
		t.Errorf("a color %q", got)
	}
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
	ca := computeChain(eng, a)
	cb := computeChain(eng, b)
	if ca.GetPropertyValue("color") != "rgb(0, 128, 0)" || cb.GetPropertyValue("color") != "rgb(255, 0, 0)" {
		t.Errorf("shared: a %q b %q", ca.GetPropertyValue("color"), cb.GetPropertyValue("color"))
	}
}

// Hostile inputs stay bounded.
func TestSubstFuncsBounded(t *testing.T) {
	// attribute values that expand attr() of other attributes exponentially
	attrs := map[string]string{}
	for i := 0; i < 30; i++ {
		attrs["data-a"+itoa(i)] = strings.Repeat("attr(data-a"+itoa(i+1)+" type(*), x) ", 4)
	}
	attrs["data-a30"] = "lol"
	got := gp(t, "#s { --x: attr(data-a0 type(*)) }", substTree(attrs), "s", "--x")
	if len(got) > 1<<20 {
		t.Errorf("unbounded expansion: %d bytes", len(got))
	}
	// deeply nested if()
	v := "x"
	for i := 0; i < 200; i++ {
		v = "if(style(--a): " + v + "; else: y)"
	}
	_ = gp(t, "#s { --a: 1; --p: "+v+" }", substTree(nil), "s", "--p")
	// deeply nested boolean groups
	c := "style(--a)"
	for i := 0; i < 500; i++ {
		c = "(" + c + ")"
	}
	_ = gp(t, "#s { --a: 1; --p: if("+c+": t) }", substTree(nil), "s", "--p")
}

func TestIfMediaViewport(t *testing.T) {
	css := "#s { --p: if(media((height < 100px) or ((height >= 200px) and (height < 300px))): t; else: f;) }"
	for _, tc := range []struct {
		h    float64
		want string
	}{{50, "t"}, {100, "f"}, {200, "t"}, {300, "f"}} {
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetMedia(MediaEnv{Width: 50, Height: tc.h})
		eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
		root := substTree(nil)
		if got := computeChain(eng, root.find("s")).GetPropertyValue("--p"); got != tc.want {
			t.Errorf("height %v: --p = %q want %q", tc.h, got, tc.want)
		}
	}
}

func TestContainerStyleQuerySubst(t *testing.T) {
	root := E("html", "id=html", E("body", "id=body", E("div", "id=c data-foo=bar", E("div", "id=t"))))
	css := "#c { --foo: bar; --y: bar } @container style(--foo: attr(data-foo type(<custom-ident>))) { #t { color: green } } " +
		"@container style(--y: var(--foo)) { #t { width: 5px } }"
	cs := cqStyle(t, css, root, "t", nil)
	if got := cs.GetPropertyValue("color"); got != "rgb(0, 128, 0)" {
		t.Errorf("attr() in style query: color %q", got)
	}
	if got := cs.GetPropertyValue("width"); got != "5px" {
		t.Errorf("var() in style query: width %q", got)
	}
}

func TestAttrParseTime(t *testing.T) {
	for _, tt := range []struct {
		decl string
		ok   bool
	}{
		{"content: attr()", false},
		{"color: attr(", false},
		{"content: attr() / \"alt\"", false},
		{"color: attr(data-x type(<color>), {rgb(1, 2, 3)})", true},
		{"color: attr(data-x type(<color>), {rgb(1, 2, 3)} red)", false},
		{"width: attr(data-foo xx, 3px)", true},
		{"width: attr(var(--n))", true},
	} {
		ds := ParseDeclarations(tt.decl)
		ok := len(ds) == 1
		if ok {
			ds[0].compile()
			ok = ds[0].valid > 0
		}
		if ok != tt.ok {
			t.Errorf("%q accepted=%v want %v", tt.decl, ok, tt.ok)
		}
	}
}

// FuzzSubstFuncs substitutes fuzzed values using attr() / if() against a
// fuzzed attribute value: no panics, no hangs.
func FuzzSubstFuncs(f *testing.F) {
	for _, s := range [][2]string{
		{"attr(data-x type(*), fb) if(style(--a: 1): a; else: b)", "attr(data-x type(*))"},
		{"if(style((--a) and (not (--b: 2))): attr(data-x px); media(width > 1px): x)", "12"},
		{"attr(data-x type(<length> | <percentage>#), {1px, 2px})", "var(--a) attr(data-y)"},
		{"if(style(--a >= calc(1px + 2px) > 0): var(--p); else: if(supports(display: grid): y))", "1px"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, value, attr string) {
		if len(value)+len(attr) > 1<<12 {
			return
		}
		s := E("span", "id=s")
		s.attrs["data-x"] = attr
		s.attrs["data-y"] = "attr(data-x type(*), " + attr + ")"
		_ = E("html", "id=html", E("body", "id=body", E("div", "id=d", s)))
		eng := NewEngine(nil)
		css := "#s { --a: 1; --b: attr(data-y type(*)); --p: " + value + "; width: " + value + "; background-image: " + value + " }"
		eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
		cs := computeChain(eng, s)
		_ = cs.GetPropertyValue("--p")
		_ = cs.GetPropertyValue("width")
		_ = cs.GetPropertyValue("background-image")
	})
}

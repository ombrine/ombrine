package css

import (
	"fmt"
	"testing"
)

func TestSelectorParseValidity(t *testing.T) {
	valid := []string{
		"*", "a", "A", "a.b#c", "a > b + c ~ d e", "[href]", "[href='x' i]", `[data-x="y" s]`,
		"[a^=b][a$=b][a*=b][a~=b][a|=b]", "a:hover", "::before", ":before", "a::after",
		":not(a, .b)", ":is(a, b) c", ":where(.x)", ":has(> img)", ":has(+ a, ~ b, c d)",
		":nth-child(2n+1)", ":nth-child(odd)", ":nth-child(even of .x)", ":nth-last-child(-n+3)",
		":nth-of-type(3)", ":nth-last-of-type(n)", ":first-child:last-child:only-child",
		":first-of-type:last-of-type:only-of-type", ":empty", ":root", ":lang(en, \"fr-*\")",
		":dir(rtl)", ":scope", ":defined", ":checked", ":focus-visible", ":focus-within",
		":placeholder-shown", ":any-link", ":link:visited", "a:not(:hover)::before",
		"*|*", "|a", "input::placeholder", "::marker", "::selection",
		"::-webkit-scrollbar", "::-moz-selection", ":-webkit-any(a,b)", ":is()",
		"a:is(:not(b))", ":nth-child( 2n + 1 )", ":nth-child(-n+ 2)", ":nth-child(+5)",
		"::part(foo)", ":host", ":state(x)", "::slotted(a)",
	}
	for _, s := range valid {
		if _, err := ParseSelector(s); err != nil {
			t.Errorf("ParseSelector(%q) failed: %v", s, err)
		}
	}
	invalid := []string{
		"", "a >", "> a", "a,,b", ".", "#", "[", "[a=]", "a::before b", "::before::after",
		":nth-child(2n+)", ":nth-child(n-)", ":nth-child(+ 5)", ":unknown-pseudo", "::unknown",
		"a:not()", ":has()", ":has(:has(a))", "a!b", "[a='b' x]", "a|b", "1a", ":not(::before)",
		"::before:hover:not(a)", ":nth-child(2 n)", ":lang()", ":dir()", "svg|rect",
	}
	for _, s := range invalid {
		if _, err := ParseSelector(s); err == nil {
			t.Errorf("ParseSelector(%q) should fail", s)
		}
	}
}

func TestSpecificity(t *testing.T) {
	tests := []struct {
		sel     string
		a, b, c int
	}{
		{"*", 0, 0, 0},
		{"a", 0, 0, 1},
		{"a b", 0, 0, 2},
		{".x", 0, 1, 0},
		{"#x", 1, 0, 0},
		{"a.x#y:hover::before", 1, 2, 2},
		{"[href]", 0, 1, 0},
		{":not(#a, .b)", 1, 0, 0},
		{":is(a, .b, #c)", 1, 0, 0},
		{":where(#a, .b)", 0, 0, 0},
		{":has(> #a)", 1, 0, 0},
		{":nth-child(2n of .x, #y)", 1, 1, 0},
		{":nth-child(2n)", 0, 1, 0},
		{"::before", 0, 0, 1},
		{":before", 0, 0, 1},
		{"li:first-line", 0, 0, 2},
		{"ul ol+li", 0, 0, 3},
		{"h1 + *[rel=up]", 0, 1, 1},
		{"ul ol li.red", 0, 1, 3},
		{"li.red.level", 0, 2, 1},
		{"#x34y", 1, 0, 0},
		{"#s12:not(FOO)", 1, 0, 1},
		{".foo :is(.bar, #baz)", 1, 1, 0},
	}
	for _, tt := range tests {
		l, err := ParseSelector(tt.sel)
		if err != nil {
			t.Errorf("%q: %v", tt.sel, err)
			continue
		}
		a, b, c := l[0].Specificity.Parts()
		if a != tt.a || b != tt.b || c != tt.c {
			t.Errorf("specificity(%q) = (%d,%d,%d) want (%d,%d,%d)", tt.sel, a, b, c, tt.a, tt.b, tt.c)
		}
	}
	if MakeSpecificity(0, 1, 0) <= MakeSpecificity(0, 0, 1000) {
		t.Errorf("specificity ordering")
	}
}

func testTree() *tElem {
	return E("html", "lang=en",
		E("head", ""),
		E("body", "id=body class=main",
			E("div", "id=d1 class=box.first title=hello data-x=a-b",
				E("p", "id=p1 class=text"),
				E("p", "id=p2 class=text.special"),
				E("span", "id=s1"),
				E("p", "id=p3"),
			),
			E("div", "id=d2 class=box dir=rtl lang=fr-CA",
				E("img", "id=img1"),
				E("a", "id=a1 href=http://x.com/foo.pdf"),
				E("ul", "id=ul1",
					E("li", "id=li1"), E("li", "id=li2 class=x"), E("li", "id=li3"), E("li", "id=li4 class=x"), E("li", "id=li5"),
				),
			),
			E("section", "id=sec", E("div", "id=inner", E("em", "id=em1"))),
		),
	)
}

func TestSelectorMatching(t *testing.T) {
	root := testTree()
	tests := []struct {
		sel  string
		id   string
		want bool
	}{
		{"p", "p1", true},
		{"P", "p1", true},
		{"div p", "p1", true},
		{"body > p", "p1", false},
		{"div > p", "p1", true},
		{"html p", "p1", true},
		{"#p1 + p", "p2", true},
		{"#p1 + p", "p3", false},
		{"#p1 ~ p", "p3", true},
		{"#p2 ~ #p1", "p1", false},
		{".text.special", "p2", true},
		{".text.special", "p1", false},
		{"[title]", "d1", true},
		{"[title=hello]", "d1", true},
		{"[title=HELLO]", "d1", false},
		{"[title=HELLO i]", "d1", true},
		{"[title^=hel]", "d1", true},
		{"[title$=llo]", "d1", true},
		{"[title*=ell]", "d1", true},
		{"[title~=hello]", "d1", true},
		{"[data-x|=a]", "d1", true},
		{"[data-x|=a-b]", "d1", true},
		{"[data-x|=b]", "d1", false},
		{"[class~=first]", "d1", true},
		{"[title^='']", "d1", false},
		{"a[href$='.pdf']", "a1", true},
		{":root", "body", false},
		{"html:root", "", true},
		{"p:first-child", "p1", true},
		{"p:first-child", "p2", false},
		{"p:last-child", "p3", true},
		{"p:first-of-type", "p1", true},
		{"span:only-of-type", "s1", true},
		{"p:only-of-type", "p1", false},
		{"img:empty", "img1", true},
		{"ul:empty", "ul1", false},
		{"li:nth-child(2n+1)", "li3", true},
		{"li:nth-child(odd)", "li2", false},
		{"li:nth-child(even)", "li4", true},
		{"li:nth-child(-n+2)", "li2", true},
		{"li:nth-child(-n+2)", "li3", false},
		{"li:nth-last-child(1)", "li5", true},
		{"li:nth-child(2 of .x)", "li4", true},
		{"li:nth-child(1 of .x)", "li2", true},
		{"li:nth-child(1 of .x)", "li1", false},
		{"li:nth-last-child(1 of .x)", "li4", true},
		{"p:nth-of-type(2)", "p2", true},
		{"p:nth-last-of-type(1)", "p3", true},
		{":not(p)", "s1", true},
		{":not(p, span)", "s1", false},
		{":not(.text)", "p3", true},
		{":is(span, p).special", "p2", true},
		{":where(#d1) p", "p1", true},
		{"div:has(> img)", "d2", true},
		{"div:has(> img)", "d1", false},
		{"div:has(.special)", "d1", true},
		{"body:has(em)", "body", true},
		{"div:has(+ div)", "d1", true},
		{"div:has(~ section)", "d2", true},
		{"p:has(+ span)", "p2", true},
		{":has(> li.x) > li:not(.x)", "li3", true},
		{"section:not(:has(p))", "sec", true},
		{":lang(en)", "p1", true},
		{":lang(fr)", "img1", true},
		{":lang(\"*-CA\")", "img1", true},
		{":lang(de, en)", "p1", true},
		{":lang(en-US)", "p1", false},
		{":dir(rtl)", "img1", true},
		{":dir(ltr)", "p1", true},
		{"div p, section em", "em1", true},
		{"body div em", "em1", true},
		{"body > div em", "em1", false},
		{"section > div > em", "em1", true},
		{".main .box p.text", "p1", true},
		{"*", "p1", true},
		{"*|p", "p1", true},
		{"|p", "p1", false},
		{"#P1", "p1", false},
		{"div:has(p) p:not(:first-child)", "p2", true},
	}
	for _, tt := range tests {
		l, err := ParseSelector(tt.sel)
		if err != nil {
			t.Errorf("ParseSelector(%q): %v", tt.sel, err)
			continue
		}
		var el Element = root
		if tt.id != "" {
			el = root.find(tt.id)
		}
		if got := l.Matches(el); got != tt.want {
			t.Errorf("%q matches #%s = %v want %v", tt.sel, tt.id, got, tt.want)
		}
	}
}

func TestSelectorStates(t *testing.T) {
	root := testTree()
	a := root.find("a1")
	a.states[StateLink] = true
	a.states[StateHover] = true
	for sel, want := range map[string]bool{
		":link": true, ":visited": false, ":any-link": true, "a:hover": true, ":focus": false,
		"a:link:hover": true, ":not(:hover)": false, "#d2:hover": false,
	} {
		l, err := ParseSelector(sel)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Matches(a); got != want {
			t.Errorf("%s = %v", sel, got)
		}
	}
}

func TestSelectorNamespaceAndCase(t *testing.T) {
	svg := SVG("svg", "", SVG("foreignObject", "id=fo"), SVG("rect", "id=r viewBox=x"))
	E("div", "", svg)
	fo := svg.kids[0]
	r := svg.kids[1]
	m := func(sel string, el Element) bool {
		l, err := ParseSelector(sel)
		if err != nil {
			t.Fatalf("%s: %v", sel, err)
		}
		return l.Matches(el)
	}
	if !m("foreignObject", fo) {
		t.Errorf("SVG type selector should match camelCase")
	}
	if m("foreignobject", fo) {
		t.Errorf("SVG type selectors are case-sensitive")
	}
	if !m("rect", r) || !m("svg rect", r) {
		t.Errorf("rect")
	}
	sheet := ParseStylesheet(`@namespace svg url(http://www.w3.org/2000/svg); @namespace url(http://www.w3.org/1999/xhtml); svg|rect {} rect {} div svg|svg {}`, "", OriginAuthor)
	if len(sheet.Rules) != 5 {
		t.Fatalf("rules: %v", ruleTexts(sheet.Rules))
	}
	sel := func(i int) SelectorList { return sheet.Rules[i].(*StyleRule).Selectors }
	if !sel(2).Matches(r) {
		t.Errorf("svg|rect should match")
	}
	if sel(3).Matches(r) {
		t.Errorf("default namespace html: rect should not match svg rect")
	}
	if !sel(4).Matches(svg) {
		t.Errorf("div svg|svg")
	}
}

func TestQuirksClassMatching(t *testing.T) {
	el := E("div", "id=Foo class=Bar")
	l, _ := ParseSelector(".bar#foo")
	if l.Matches(el) {
		t.Errorf("standards mode is case-sensitive")
	}
	if !l.MatchesContext(el, &MatchContext{Quirks: true}) {
		t.Errorf("quirks mode class/id are case-insensitive")
	}
}

func TestScopeMatching(t *testing.T) {
	root := testTree()
	d1 := root.find("d1")
	l, _ := ParseSelector(":scope > p")
	if !l.MatchesContext(root.find("p1"), &MatchContext{Scope: d1}) {
		t.Errorf(":scope > p with scope")
	}
	if l.MatchesContext(root.find("em1"), &MatchContext{Scope: d1}) {
		t.Errorf(":scope > p wrong")
	}
	l2, _ := ParseSelector(":scope")
	if !l2.Matches(root) {
		t.Errorf(":scope without scope element matches root")
	}
}

func TestPseudoElementParse(t *testing.T) {
	tests := map[string]PseudoElement{
		"a::before": PseudoBefore, "a:after": PseudoAfter, "p::first-line": PseudoFirstLine,
		"p:first-letter": PseudoFirstLetter, "li::marker": PseudoMarker, "input::placeholder": PseudoPlaceholder,
		"::selection": PseudoSelection, "dialog::backdrop": PseudoBackdrop, "::file-selector-button": PseudoFileSelectorButton,
		"::-webkit-scrollbar": PseudoScrollbar, "::-webkit-scrollbar-button": PseudoUnsupported, "a": PseudoNone,
	}
	for s, want := range tests {
		l, err := ParseSelector(s)
		if err != nil {
			t.Errorf("%s: %v", s, err)
			continue
		}
		if l[0].PseudoElement != want {
			t.Errorf("%s: pseudo %v want %v", s, l[0].PseudoElement, want)
		}
	}
}

// Pathological selectors must finish quickly.
func TestSelectorMatchingBudget(t *testing.T) {
	// deep tree
	var leaf *tElem
	cur := E("div", "")
	root := cur
	for i := 0; i < 2000; i++ {
		n := E("div", "")
		n.parent = cur
		cur.kids = append(cur.kids, n)
		cur = n
	}
	leaf = cur
	_ = root
	sel := ""
	for i := 0; i < 30; i++ {
		sel += "div "
	}
	sel += "span"
	l, err := ParseSelector(sel)
	if err != nil {
		t.Fatal(err)
	}
	l.Matches(leaf)
	l2, _ := ParseSelector(":has(:is(div div div div div div div div p))")
	l2.Matches(root)
	l3, _ := ParseSelector(fmt.Sprintf("%s", ":nth-child(n of :has(div div div span))"))
	l3.Matches(leaf)
}

// Regression (fuzz campaign): String put each combinator after the wrong
// compound ("a > b ~ e" printed as "a ~ b > e"-like garbage).
func TestSelectorStringCombinators(t *testing.T) {
	for _, s := range []string{"a > b ~ e", "a b + c", ".a .b > .c ~ .d + .e", ":has(> a ~ b) c", ":has(a) b"} {
		l, err := ParseSelector(s)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if got := l.String(); got != s {
			t.Errorf("String(%q) = %q", s, got)
		}
	}
}

func TestSelectorListTestsAttr(t *testing.T) {
	yes := []string{
		`[value]`,
		`input[VALUE^="H"]`,
		`input[\76 alue="x"]`,
		`input[|value^="H"]`,
		`input[*|value^="H"]`,
		`input:not(:lang('"'))[value^="H"]`,
		`input:not(:lang("\""))[value^="H"]`,
		`input:not([a\"])[value^="H"]`,
		`a\", input[value^="H"]`,
		`input:not(:state(\"))[value^="H"]`,
		`div::part(a\"), input[value^="H"]`,
		`div::part(foo):not([value^="H"])`,
		`::slotted([value^="H"])`,
		`input:nth-child(1 of [value^="H"])`,
		`input:nth-last-child(1 of [value^="H"])`,
		`form:has(input[value*="a"])`,
		`input:is(invalid, [value="a"])`,
		`input:where(invalid, [value="a"])`,
		`:host([value="a"])`,
		`:host-context([value="a"])`,
	}
	for _, sel := range yes {
		l, err := ParseSelector(sel)
		if err != nil {
			t.Fatalf("ParseSelector(%q): %v", sel, err)
		}
		if !l.TestsAttr("value") {
			t.Errorf("TestsAttr(%q, \"value\") = false, want true", sel)
		}
		if !l.TestsAttr("VALUE") {
			t.Errorf("TestsAttr(%q, \"VALUE\") = false, want true", sel)
		}
	}

	no := []string{
		`input[type="password"]`,
		`div[data-value="x"]`,
		`.foo[name="value"]`,
		`input:not(:lang("value"))`,
		`input:not(:state(value))`,
		`div::part(value)`,
		`::slotted(.value)`,
		`#value.value`,
	}
	for _, sel := range no {
		l, err := ParseSelector(sel)
		if err != nil {
			t.Fatalf("ParseSelector(%q): %v", sel, err)
		}
		if l.TestsAttr("value") {
			t.Errorf("TestsAttr(%q, \"value\") = true, want false", sel)
		}
	}
}

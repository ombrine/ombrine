package css

import (
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// Regression tests for the independent review (Neon) of css/ (see TODO.md).

// within fails the test if f does not return within d (a hang guard: the
// goroutine is leaked on failure, the process exits soon after).
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

// H2: "&,&{&,&{...}}" shares the parent list by pointer, a DAG whose
// expansion doubles per level. Matching memoizes nesting lists, and a
// nested list whose expansion exceeds maxSelectorCost is invalid.
func TestNeonH2NestingDAG(t *testing.T) {
	kids := make([]*tElem, 200)
	for i := range kids {
		kids[i] = E("div", "class=a")
	}
	E("html", "", E("body", "", kids...))
	// 14 levels: 2^14 paths, under the cost cap: must still match
	src := ".a{" + strings.Repeat("&,&{", 14) + "color:red" + strings.Repeat("}", 15)
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(src, "", OriginAuthor)})
	within(t, 5*time.Second, "nesting DAG match", func() {
		for _, k := range kids {
			if cs := computeChain(eng, k); cs.Color.R != 255 {
				t.Errorf("14-level & DAG did not match: %v", cs.Color)
				return
			}
		}
	})
	// 30 levels (2^30 paths) with descendant combinators and a rule that
	// does not match: bounded
	src = ".never{" + strings.Repeat("& &,& &{", 30) + "color:red" + strings.Repeat("}", 31)
	eng = NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(src, "", OriginAuthor)})
	within(t, 5*time.Second, "deep nesting DAG", func() {
		for _, k := range kids {
			computeChain(eng, k)
		}
	})
	// expansion past the cap: the nested rule is dropped, its parent kept
	src = ".a{color:blue;" + strings.Repeat("&,&{", 20) + "color:red" + strings.Repeat("}", 21)
	sh := ParseStylesheet(src, "", OriginAuthor)
	eng = NewEngine(nil)
	eng.SetSheets([]*Stylesheet{sh})
	if cs := computeChain(eng, kids[0]); cs.Color.B != 255 {
		t.Errorf("over-cap nested rule should be dropped, parent kept: %v", cs.Color)
	}
	// memoized results must not leak across contexts: & under :has()
	root2 := E("html", "", E("body", "", E("div", "id=p class=a", E("span", "class=b")), E("div", "id=q class=a")))
	src = ".a{" + strings.Repeat("&.a,&.a{", 8) + "&:has(.b){color:red}}" + strings.Repeat("}", 8)
	if cs := styleOf(t, src, root2, "p"); cs.Color.R != 255 {
		t.Errorf("#p should match: %v", cs.Color)
	}
	if cs := styleOf(t, src, root2, "q"); cs.Color.R == 255 {
		t.Errorf("#q should not match: %v", cs.Color)
	}
}

// H2: per-rule step resets kept the interrupt poll from ever firing when
// each rule did fewer than 4096 steps.
func TestNeonH2InterruptAcrossRules(t *testing.T) {
	var kids []*tElem
	for i := 0; i < 64; i++ {
		kids = append(kids, E("span", ""))
	}
	host := E("div", "id=d", kids...)
	root := E("html", "", E("body", "", host))
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		sb.WriteString("div:has(.x" + strings.Repeat("0", i%7) + "){color:red}\n")
	}
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(sb.String(), "", OriginAuthor)})
	polls := 0
	eng.Interrupt = func() bool { polls++; return true }
	computeChain(eng, root.find("d"))
	if polls == 0 {
		t.Errorf("Interrupt never polled over 400 rules x 64 children")
	}
}

// H3: a shared or cyclic @import graph is walked once per sheet.
func TestNeonH3ImportDAG(t *testing.T) {
	const depth = 30 // within the 32-level rule depth cap of FontFaces
	sheets := make([]*Stylesheet, depth+1)
	sheets[depth] = ParseStylesheet(`@font-face{font-family:f;src:url(a)} p{color:red}`, "", OriginAuthor)
	for i := depth - 1; i >= 0; i-- {
		s := ParseStylesheet(`@import "a"; @import "b";`, "", OriginAuthor)
		s.Imports[0].Sheet = sheets[i+1]
		s.Imports[1].Sheet = sheets[i+1]
		sheets[i] = s
	}
	// and a cycle back to the top
	sheets[depth].Imports = nil
	cyc := ParseStylesheet(`@import "self"; @import "self"; p{font-weight:700}`, "", OriginAuthor)
	cyc.Imports[0].Sheet = cyc
	cyc.Imports[1].Sheet = sheets[0]
	root := E("html", "", E("body", "", E("p", "id=p")))
	within(t, 5*time.Second, "import DAG", func() {
		if n := len(sheets[0].FontFaces(nil)); n != 1 {
			t.Errorf("FontFaces = %d, want 1", n)
		}
		if n := len(cyc.FontFaces(nil)); n != 1 {
			t.Errorf("cyclic FontFaces = %d, want 1", n)
		}
		eng := NewEngine(nil)
		eng.SetSheets([]*Stylesheet{cyc})
		cs := computeChain(eng, root.find("p"))
		if cs.Color.R != 255 || cs.FontWeight != 700 {
			t.Errorf("import DAG rules: color %v weight %v", cs.Color, cs.FontWeight)
		}
		if n := len(eng.FontFaces()); n != 1 {
			t.Errorf("engine FontFaces = %d, want 1", n)
		}
	})
}

// M6: ":has(+ .a + .b)" tests the second next sibling, not only the first.
func TestNeonM6HasChainedNextSibling(t *testing.T) {
	root := E("html", "", E("body", "", E("div", "id=t"), E("div", "class=a"), E("div", "class=b", E("i", "class=c")), E("div", "class=d")))
	tt := root.find("t")
	for sel, want := range map[string]bool{
		"div:has(+ .a + .b)":       true,
		"div:has(+ .a + .d)":       false,
		"div:has(+ .a + .b + .d)":  true,
		"div:has(+ .b)":            false,
		"div:has(+ .a ~ .d)":       true,
		"div:has(~ .b)":            true,
		"div:has(~ .c)":            false,
		"div:has(+ .a + .b .c)":    true,
		"div:has(+ .a + .b > .c)":  true,
		"div:has(+ .a + .d > .c)":  false,
		"div:has(~ .b + .d)":       true,
		"div:has(+ .a + .b + .zz)": false,
	} {
		l, err := ParseSelector(sel)
		if err != nil {
			t.Fatalf("%s: %v", sel, err)
		}
		if got := l.Matches(tt); got != want {
			t.Errorf("%s = %v, want %v", sel, got, want)
		}
	}
}

// Suspected #5: :has() descendant search recursed once per tree level.
func TestNeonHasSearchDeepTreeIterative(t *testing.T) {
	const depth = 200000
	top := E("div", "id=top")
	cur := top
	for i := 0; i < depth; i++ {
		k := E("div", "")
		k.parent = cur
		cur.kids = []*tElem{k}
		cur = k
	}
	cur.attrs["class"] = "x"
	l, err := ParseSelector("div:has(.x)")
	if err != nil {
		t.Fatal(err)
	}
	// a recursive walk needs far more than 4 MB of stack at this depth;
	// exceeding the limit is a fatal error, not a test failure
	old := debug.SetMaxStack(4 << 20)
	defer debug.SetMaxStack(old)
	if !l.Matches(top) {
		t.Errorf("div:has(.x) on a %d-deep chain = false", depth)
	}
	l, _ = ParseSelector("div:has(.y)")
	if l.Matches(top) {
		t.Errorf("div:has(.y) matched")
	}
}

// L3: the body of a top-level conditional group rule is a rule list (as
// in Chromium 156): "x;" or "--x: 1" make only the next prelude invalid.
func TestNeonL3TopLevelGroupRuleList(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"@media all { --bad: 1\n .real { color: red; } .next { color: blue } }", ".next { color: blue; }"},
		{"@media screen { a { color: red } garbage; b { color: blue } }", "a { color: red; }"},
		{"@supports (color:red) { x; y {color:red} z{color:blue} }", "z { color: blue; }"},
		{"@layer L { x; y {color:red} z{color:blue} }", "z { color: blue; }"},
		{"@container (width > 0px) { --q: 1 .r {color:red} .s {color:blue} }", ".s { color: blue; }"},
		{"@media all { @media all { x; y {color:red} z{} } }", "@media all { z { } }"},
		// @scope bodies are block contents: "x;" is a bad declaration
		{"@scope (.a) { .b { color: blue } x; y {color:red} }", ".b { color: blue; } | y { color: red; }"},
	} {
		sh := ParseStylesheet(c.src, "", OriginAuthor)
		if len(sh.Rules) != 1 {
			t.Errorf("%q: %d top-level rules", c.src, len(sh.Rules))
			continue
		}
		var inner []Rule
		switch r := sh.Rules[0].(type) {
		case *MediaRule:
			inner = r.Rules
		case *SupportsRule:
			inner = r.Rules
		case *LayerBlockRule:
			inner = r.Rules
		case *ContainerRule:
			inner = r.Rules
		case *ScopeRule:
			inner = r.Rules
		}
		var got []string
		for _, r := range inner {
			got = append(got, strings.Join(strings.Fields(r.CSSText()), " "))
		}
		if g := strings.Join(got, " | "); g != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.src, g, c.want)
		}
	}
	// nested group rules keep block-contents parsing
	sh := ParseStylesheet("a { @media all { x; y {color:red} z{} } }", "", OriginAuthor)
	m := sh.Rules[0].(*StyleRule).Rules[0].(*MediaRule)
	if len(m.Rules) != 2 {
		t.Errorf("nested @media rules: %d, want 2 (y and z)", len(m.Rules))
	}
}

// L4: CSS.supports() for custom properties checks <declaration-value>
// (expected values from Chromium 156).
func TestNeonL4SupportsCustomProperty(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"--x", "a; b", false}, {"--x", "}", false}, {"--x", ")", false}, {"--x", "]", false},
		{"--x", "a !important", false}, {"--x", "!", false}, {"--x", "", false}, {"--x", " ", true},
		{"--x", "{a}", true}, {"--x", "a {b}", true}, {"--x", "url(a b)", false}, {"--x", "'abc\n", false},
		{"--x", "(a", true}, {"--x", "foo important", true}, {"--x", "a", true},
	} {
		if got := SupportsDeclarationText(c.name, c.value); got != c.want {
			t.Errorf("CSS.supports(%q, %q) = %v, want %v", c.name, c.value, got, c.want)
		}
	}
	for cond, want := range map[string]bool{"(--x: a)": true, "(--x: )": true, "(--x: a !important)": true, "(--x: {a})": true} {
		sc, ok := ParseSupportsCondition(cond)
		if got := ok && sc.Eval(); got != want {
			t.Errorf("@supports %s = %v, want %v", cond, got, want)
		}
	}
}

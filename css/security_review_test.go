package css

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestSecAttrURLTaintDepthBypass verifies that attr()-tainted URLs cannot
// bypass taintedURL via var() tree-depth amplification beyond maxCVDepth.
func TestSecAttrURLTaintDepthBypass(t *testing.T) {
	// Build a tree deeper than maxCVDepth (128) using light-dark() via var().
	wrap := func(inner string, n int) string {
		s := inner
		for i := 0; i < n; i++ {
			s = "light-dark(" + s + ", none)"
		}
		return s
	}
	var sb strings.Builder
	sb.WriteString("#t {\n")
	sb.WriteString("  --a1: " + wrap("attr(data-secret type(*))", 35) + ";\n")
	sb.WriteString("  --a2: " + wrap("var(--a1)", 35) + ";\n")
	sb.WriteString("  --a3: " + wrap("var(--a2)", 35) + ";\n")
	sb.WriteString("  --a4: " + wrap("var(--a3)", 35) + ";\n")
	sb.WriteString("  background-image: var(--a4);\n")
	sb.WriteString("}\n")

	sheet := ParseStylesheet(sb.String(), "https://example.com/a.css", OriginAuthor)
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{sheet})
	el := E("div", "id=t data-secret=url(https://attacker.example/leak)")
	cs := eng.Compute(el, nil, nil, PseudoNone)
	for _, img := range cs.BackgroundImage {
		if u, ok := img.(*URLImage); ok && strings.Contains(u.URL, "attacker.example") {
			t.Fatalf("attr() URL taint check bypassed at nesting depth > maxCVDepth: got URLImage %q", u.URL)
		}
	}
}

// TestSecVarByteLengthExplosion verifies that var() substitution bounds
// serialized byte size as well as token count (PARSE-01).
func TestSecVarByteLengthExplosion(t *testing.T) {
	big := strings.Repeat("A", 32<<10) // 32 KiB single token
	var sb strings.Builder
	sb.WriteString("#t {\n")
	fmt.Fprintf(&sb, "  --s0: %q;\n", big)
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "  --s%d: var(--s%d) var(--s%d);\n", i, i-1, i-1)
	}
	sb.WriteString("  color: if(style(--s10: a): red; else: blue);\n")
	sb.WriteString("}\n")

	sheet := ParseStylesheet(sb.String(), "", OriginAuthor)
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{sheet})
	el := E("div", "id=t")
	cs := eng.Compute(el, nil, nil, PseudoNone)
	if v, ok := cs.Custom.Get("--s10"); ok {
		got := serializeCustomValue(v)
		if len(got) > 4<<20 {
			t.Fatalf("--s10 expanded to %d bytes (expected bounded <= 4 MiB)", len(got))
		}
	}
}

// TestSecInvalidationNestingExplosion verifies that RuleFeatureSet.addNesting
// bounds quadratic map growth via the feature work budget (PARSE-01).
func TestSecInvalidationNestingExplosion(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 1500; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, ".c%d", i)
	}
	sb.WriteString("{")
	for j := 0; j < 1500; j++ {
		fmt.Fprintf(&sb, "& .y%d{}", j)
	}
	sb.WriteString("}")
	sheet := ParseStylesheet(sb.String(), "", OriginAuthor)
	start := time.Now()
	rf := NewRuleFeatureSet()
	rf.AddSheet(sheet)
	elapsed := time.Since(start)
	if !rf.full && elapsed > 500*time.Millisecond {
		t.Fatalf("RuleFeatureSet.AddSheet took %v without tripping full-invalidation budget", elapsed)
	}
	// Count total class entries stored across invalidation sets.
	total := 0
	for _, set := range rf.classes {
		total += len(set.Desc.classes)
	}
	if total > 500_000 {
		t.Fatalf("addNesting exploded invalidation sets to %d entries (rf.full=%v)", total, rf.full)
	}
}

// TestSecGridTemplateAreasLinear verifies that grid-template-areas parsing
// is linear, not O(N^2), in the number of distinct area names (PARSE-01).
func TestSecGridTemplateAreasLinear(t *testing.T) {
	var row strings.Builder
	for i := 0; i < 2500; i++ {
		if i > 0 {
			row.WriteByte(' ')
		}
		fmt.Fprintf(&row, "a%d", i)
	}
	decl := fmt.Sprintf("grid-template-areas: %q", row.String())
	start := time.Now()
	_ = ParseDeclarations(decl)
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("grid-template-areas with 2500 names took %v (expected < 200ms)", elapsed)
	}

	// Also test within maxGridAreaCols (500 cols x 2 rows) so the rectangle
	// verification loop in parseGridTemplateAreas actually executes.
	var row500 strings.Builder
	for i := 0; i < 500; i++ {
		if i > 0 {
			row500.WriteByte(' ')
		}
		fmt.Fprintf(&row500, "a%d", i)
	}
	r := row500.String()
	decl2 := fmt.Sprintf("grid-template-areas: %q %q", r, r)
	start2 := time.Now()
	ds := ParseDeclarations(decl2)
	if elapsed := time.Since(start2); elapsed > 200*time.Millisecond {
		t.Fatalf("grid-template-areas with 500x2 names took %v (expected < 200ms)", elapsed)
	}
	if len(ds) == 0 {
		t.Fatal("500x2 grid-template-areas unexpectedly rejected")
	}
	eng := NewEngine(nil)
	cs := eng.Compute(E("div", ""), ds, nil, PseudoNone)
	if len(cs.GridTemplateAreas.Areas) != 500 {
		t.Fatalf("500x2 grid-template-areas parsed %d areas, want 500", len(cs.GridTemplateAreas.Areas))
	}
}

// TestSecGridRepeatLineNamesCap verifies that grid repeat() line-name lists
// are bounded to prevent multiplicative memory blowup (PARSE-01).
func TestSecGridRepeatLineNamesCap(t *testing.T) {
	var names strings.Builder
	for i := 0; i < 600; i++ {
		if i > 0 {
			names.WriteByte(' ')
		}
		fmt.Fprintf(&names, "n%d", i)
	}
	decl := fmt.Sprintf("grid-template-columns: repeat(10000, [%s] 1px)", names.String())
	ds := ParseDeclarations(decl)
	if len(ds) > 0 {
		eng := NewEngine(nil)
		cs := eng.Compute(E("div", ""), ds, nil, PseudoNone)
		for _, e := range cs.GridTemplateColumns.Entries {
			for _, ln := range e.LineNames {
				if e.Count > 0 && e.Count*len(ln) > 100_000 {
					t.Fatalf("grid repeat allows %d x %d = %d line-name entries", e.Count, len(ln), e.Count*len(ln))
				}
			}
		}
	}
}

// TestSecPreludeTokenCap verifies that pathological single-rule preludes
// are bounded instead of accumulating unbounded ComponentValues (PARSE-01).
func TestSecPreludeTokenCap(t *testing.T) {
	in := strings.Repeat("a ", 100_000) + "{ color: red; }"
	sheet := ParseStylesheet(in, "", OriginAuthor)
	if len(sheet.Rules) != 0 {
		t.Fatalf("expected oversized 100k-token prelude rule to be rejected, got %d rules", len(sheet.Rules))
	}
}

// TestSecValueListCaps verifies that CSS list-valued properties bound item
// counts (filter, box-shadow, text-shadow, gradient stops, transform,
// gap repeat lists, content, quotes) (PARSE-01).
func TestSecValueListCaps(t *testing.T) {
	eng := NewEngine(nil)
	cases := []struct {
		name string
		decl string
		bad  func(*ComputedStyle) bool
	}{
		{
			"filter",
			"filter: " + strings.Repeat("blur(1px) ", 500),
			func(cs *ComputedStyle) bool { return len(cs.Filter) > 256 },
		},
		{
			"box-shadow",
			"box-shadow: " + strings.Repeat("1px 1px red, ", 500) + "1px 1px red",
			func(cs *ComputedStyle) bool { return len(cs.BoxShadow) > 256 },
		},
		{
			"text-shadow",
			"text-shadow: " + strings.Repeat("1px 1px red, ", 500) + "1px 1px red",
			func(cs *ComputedStyle) bool { return len(cs.TextShadow) > 256 },
		},
		{
			"transform",
			"transform: " + strings.Repeat("translateX(1px) ", 500),
			func(cs *ComputedStyle) bool { return len(cs.Transform) > 256 },
		},
		{
			"content",
			"content: " + strings.Repeat(`"x" `, 500),
			func(cs *ComputedStyle) bool { return len(cs.Content.Items) > 256 },
		},
		{
			"quotes",
			"quotes: " + strings.Repeat(`"a" "b" `, 300),
			func(cs *ComputedStyle) bool { return len(cs.Quotes.Pairs) > 256 },
		},
	}
	for _, tc := range cases {
		ds := ParseDeclarations(tc.decl)
		cs := eng.Compute(E("div", ""), ds, nil, PseudoNone)
		if tc.bad(cs) {
			t.Errorf("%s exceeded list cap", tc.name)
		}
	}

	// parseGapList total items across repeats must be bounded.
	rep := "repeat(10, " + strings.Repeat("red, ", 200) + "red)"
	gapDecl := "column-rule-color: " + strings.Repeat(rep+", ", 50) + rep
	if ds := ParseDeclarations(gapDecl); len(ds) != 0 {
		t.Errorf("parseGapList accepted >10,000 total value items across repeats")
	}
}

// TestSecCSSTextEscapesIdents verifies that Declaration.String() and rule
// CSSText() escape identifiers so reparsing cannot inject rules (PARSE-02).
func TestSecCSSTextEscapesIdents(t *testing.T) {
	// 1. Escaped custom property name containing } and new rule syntax.
	src := `a { --x\}body\{color\:red\}\/\*: 1; }`
	s := ParseStylesheet(src, "", OriginAuthor)
	if len(s.Rules) != 1 {
		t.Fatalf("initial parse rules = %d, want 1", len(s.Rules))
	}
	rt := ParseStylesheet(s.CSSText(), "", OriginAuthor)
	if len(rt.Rules) != 1 {
		t.Fatalf("round-trip CSSText injected rules: got %d rules from %q", len(rt.Rules), s.CSSText())
	}

	// 2. Escaped @layer / @container / @property / @counter-style / @import layer names.
	for _, ruleSrc := range []string{
		`@layer a\}body\{color\:red\}\/\* { p { color: green; } }`,
		`@layer a\;body\{color\:red\}\/\*;`,
		`@container a\{body\{color\:red\}\/\* (min-width: 1px) { p { color: green; } }`,
		`@property --a\{body\{color\:red\}\/\* { syntax: "*"; inherits: false; }`,
		`@counter-style a\{body\{color\:red\}\/\* { system: cyclic; symbols: "*"; }`,
		`@import "x.css" layer(a\)body\{color\:red\}\/\*);`,
	} {
		s1 := ParseStylesheet(ruleSrc, "", OriginAuthor)
		if len(s1.Rules) != 1 {
			t.Fatalf("parse %q: got %d rules", ruleSrc, len(s1.Rules))
		}
		text := s1.Rules[0].CSSText()
		s2 := ParseStylesheet(text, "", OriginAuthor)
		if len(s2.Rules) != 1 {
			t.Fatalf("round-trip %q -> %q injected rules: got %d", ruleSrc, text, len(s2.Rules))
		}
	}
}

// TestSecParseNestedRuleDepthCap verifies that ParseNestedRule enforces
// maxRuleDepth across repeated nested insertions (PARSE-01).
func TestSecParseNestedRuleDepthCap(t *testing.T) {
	sheet := ParseStylesheet("a { color: red; }", "", OriginAuthor)
	cur := sheet.Rules[0].(*StyleRule)
	depth := 1
	for i := 0; i < 64; i++ {
		r, ok := ParseNestedRule("& { color: blue; }", sheet, cur)
		if !ok {
			break
		}
		sr, ok := r.(*StyleRule)
		if !ok {
			break
		}
		cur.Rules = append(cur.Rules, sr)
		cur = sr
		depth++
	}
	if depth > maxRuleDepth+2 {
		t.Fatalf("ParseNestedRule allowed nesting depth %d > maxRuleDepth (%d)", depth, maxRuleDepth)
	}
}

// TestSecParseRuleNoSideEffectOnReject verifies that rejected ParseRule calls
// do not mutate sheet.Imports or sheet.Namespaces.
func TestSecParseRuleNoSideEffectOnReject(t *testing.T) {
	sheet := ParseStylesheet("", "https://example.com/", OriginAuthor)
	if _, ok := ParseRule(`@import url("a.css"); p {}`, sheet); ok {
		t.Fatal("expected ParseRule to reject two rules")
	}
	if len(sheet.Imports) != 0 {
		t.Fatalf("rejected ParseRule mutated sheet.Imports (len=%d)", len(sheet.Imports))
	}
	if _, ok := ParseRule(`@namespace x url("http://example.com"); p {}`, sheet); ok {
		t.Fatal("expected ParseRule to reject two rules")
	}
	if len(sheet.Namespaces) != 0 {
		t.Fatalf("rejected ParseRule mutated sheet.Namespaces (len=%d)", len(sheet.Namespaces))
	}
}

// TestSecHasAndLangMatchingBounds verifies that :has(> .x) and :has(+ .a .b)
// do not scan unbounded subtrees/siblings, and :lang()/:dir() obey Interrupt.
func TestSecHasAndLangMatchingBounds(t *testing.T) {
	// 1. :has(> .nonexistent) on a deep chain of 200 elements must inspect
	// only direct children (O(1) per element, not O(N^2)).
	root := E("div", "")
	cur := root
	for i := 0; i < 200; i++ {
		child := E("div", "")
		child.parent = cur
		cur.kids = []*tElem{child}
		cur = child
	}
	sel, err := ParseSelector(":has(> .nonexistent)")
	if err != nil {
		t.Fatal(err)
	}
	ctx := &MatchContext{}
	sel.MatchesContext(root, ctx)
	if ctx.steps > 20 {
		t.Fatalf(":has(> .nonexistent) took %d steps on 200-deep chain (expected <= 20)", ctx.steps)
	}

	// 2. :has(+ .a .b) on 200 siblings must only search the immediate next sibling.
	parent := E("div", "")
	for i := 0; i < 200; i++ {
		child := E("div", "")
		child.parent = parent
		parent.kids = append(parent.kids, child)
	}
	sel2, err := ParseSelector(":has(+ .a .b)")
	if err != nil {
		t.Fatal(err)
	}
	ctx2 := &MatchContext{}
	sel2.MatchesContext(parent.kids[0], ctx2)
	if ctx2.steps > 20 {
		t.Fatalf(":has(+ .a .b) took %d steps on 200 siblings (expected <= 20)", ctx2.steps)
	}

	// 3. :lang() and :dir() must poll Interrupt while walking deep ancestors.
	sel3, err := ParseSelector(":dir(rtl)")
	if err != nil {
		t.Fatal(err)
	}
	deep := E("div", "dir=rtl")
	dcur := deep
	for i := 0; i < 5000; i++ {
		child := E("div", "")
		child.parent = dcur
		dcur.kids = []*tElem{child}
		dcur = child
	}
	polled := false
	ctx3 := &MatchContext{Interrupt: func() bool { polled = true; return true }}
	if sel3.MatchesContext(dcur, ctx3) {
		t.Fatal(":dir(rtl) matched despite Interrupt returning true")
	}
	if !polled {
		t.Fatal(":dir(rtl) did not poll Interrupt during deep ancestor walk")
	}
}

// TestSecResolveURLWHATWG verifies that css.ResolveURL follows WHATWG URL
// resolution consistently with netload and never leaks raw relative refs on
// parse error, including for opaque bases like data: and blob: (ID-02).
func TestSecResolveURLWHATWG(t *testing.T) {
	base := "https://victim.example/dir/style.css"
	cases := []struct {
		base string
		ref  string
		want string
	}{
		{base, "https:sub/a.css", "https://victim.example/dir/sub/a.css"},
		{base, "\t/api/x", "https://victim.example/api/x"},
		{base, `\\evil.example/x`, "https://evil.example/x"},
		{"data:text/css,body{}", "secret.png", ""},
		{"data:text/css,body{}", "./secret.css", ""},
		{"data:text/css,body{}", "#frag", "data:text/css,body{}#frag"},
		{"data:text/css,body{}", "https://cdn.example/a.png", "https://cdn.example/a.png"},
		{"blob:https://victim.example/1234", "secret.png", ""},
		{"about:srcdoc", "secret.png", ""},
		{"about:blank", "x.svg", "x.svg"},
	}
	for _, tc := range cases {
		if got := ResolveURL(tc.base, tc.ref); got != tc.want {
			t.Errorf("ResolveURL(%q, %q) = %q, want %q", tc.base, tc.ref, got, tc.want)
		}
	}
}

// TestSecColorDepsKeyBounded verifies that huge currentcolor-dependent
// color-mix() expressions are not permanently interned in the global
// colorDeps table and stop serializing early once maxColorDepKey is exceeded.
func TestSecColorDepsKeyBounded(t *testing.T) {
	// Nest color-mix() 10 levels deep -> 2^10 = 1024 leaves (> 4 KiB key).
	expr := "currentcolor"
	for i := 0; i < 10; i++ {
		expr = "color-mix(in srgb, " + expr + ", " + expr + ")"
	}
	sc, ok := parseColorCV(&ParseComponentValues(expr)[0])
	if !ok {
		t.Fatal("failed to parse nested color-mix")
	}
	if idx := internColorDep(sc, false); idx != 0 {
		t.Fatalf("oversized currentcolor color-mix was interned into global colorDeps (idx=%d)", idx)
	}

	// Build a 16-level shared DAG (2^16 = 65536 leaves). Without an early
	// stop inside declared(), internColorDep allocates > 2 MiB only to discard it.
	leaf := &specColor{kind: scCurrent, form: fKeyword, kw: "currentcolor"}
	cur := leaf
	for i := 0; i < 16; i++ {
		cur = &specColor{
			kind: scDeferred,
			form: fMix,
			mix: &colorMix{
				space: csSRGB,
				items: []mixItem{
					{c: cur, pct: 50},
					{c: cur, pct: 50},
				},
			},
		}
	}
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	idx := internColorDep(cur, false)
	runtime.ReadMemStats(&m2)
	if idx != 0 {
		t.Fatalf("16-level color-mix DAG was interned (idx=%d)", idx)
	}
	if delta := m2.TotalAlloc - m1.TotalAlloc; delta > 512<<10 {
		t.Fatalf("internColorDep allocated %d bytes on oversized color-mix DAG (expected <= 512 KiB)", delta)
	}
}

type nsLangElem struct {
	*tElem
	nsAttrs   map[[2]string]string
	langCalls *int
}

func (e *nsLangElem) AttrNS(ns, local string) (string, bool) {
	if e.nsAttrs != nil {
		if v, ok := e.nsAttrs[[2]string{ns, local}]; ok {
			return v, true
		}
	}
	if ns == "" {
		v, ok := e.tElem.Attr(local)
		return v, ok
	}
	return "", false
}

func (e *nsLangElem) Lang() string {
	if e.langCalls != nil {
		*e.langCalls++
	}
	return ""
}

// TestSecElementLangPrecedenceAndInterrupt verifies that :lang() gives
// XML-namespaced lang precedence over HTML/SVG lang, ignores null-namespace
// lang on MathML elements, and never falls back to an uninterruptible e.Lang()
// second ancestor walk.
func TestSecElementLangPrecedenceAndInterrupt(t *testing.T) {
	const xmlNS = "http://www.w3.org/XML/1998/namespace"

	// 1. xml:lang in XML namespace must take precedence over null-namespace lang.
	div := &nsLangElem{
		tElem:   E("div", "lang=en"),
		nsAttrs: map[[2]string]string{{xmlNS, "lang"}: "fr"},
	}
	selFr, err := ParseSelector(":lang(fr)")
	if err != nil {
		t.Fatal(err)
	}
	selEn, err := ParseSelector(":lang(en)")
	if err != nil {
		t.Fatal(err)
	}
	if !selFr.Matches(div) {
		t.Fatal(":lang(fr) failed to match element with xml:lang=fr and lang=en")
	}
	if selEn.Matches(div) {
		t.Fatal(":lang(en) wrongly matched element with xml:lang=fr and lang=en")
	}

	// 2. Non-namespaced lang on MathML must be ignored; xml:lang on MathML must match.
	mathNoNS := &nsLangElem{tElem: E("math", "lang=fr")}
	mathNoNS.ns = NamespaceMathML
	if selFr.Matches(mathNoNS) {
		t.Fatal(":lang(fr) wrongly matched <math lang=fr> (null-namespace lang on MathML)")
	}
	mathXML := &nsLangElem{
		tElem:   E("math", ""),
		nsAttrs: map[[2]string]string{{xmlNS, "lang"}: "fr"},
	}
	mathXML.ns = NamespaceMathML
	if !selFr.Matches(mathXML) {
		t.Fatal(":lang(fr) failed to match <math xml:lang=fr>")
	}

	// 3. No fallback to uninterruptible e.Lang() when no ancestor has lang.
	calls := 0
	root := &nsLangElem{tElem: E("div", ""), langCalls: &calls}
	cur := root.tElem
	for i := 0; i < 5000; i++ {
		child := E("div", "")
		child.parent = cur
		cur.kids = []*tElem{child}
		cur = child
	}
	leaf := &nsLangElem{tElem: cur, langCalls: &calls}
	polled := false
	ctx := &MatchContext{Interrupt: func() bool { polled = true; return true }}
	if selEn.MatchesContext(leaf, ctx) {
		t.Fatal(":lang(en) matched despite no lang and Interrupt=true")
	}
	if !polled {
		t.Fatal(":lang(en) did not poll Interrupt during deep ancestor walk")
	}
	if calls != 0 {
		t.Fatalf(":lang(en) fell back to uninterruptible Element.Lang() (%d calls)", calls)
	}
	// Also without Interrupt on a short chain with no lang: must not call e.Lang().
	short := &nsLangElem{tElem: E("div", ""), langCalls: &calls}
	_ = selEn.Matches(short)
	if calls != 0 {
		t.Fatalf(":lang(en) called Element.Lang() %d times on element without lang", calls)
	}
}

// TestSecImageSetDepthAndItemCap verifies that image-set() propagates nesting
// depth to parseImageDepth and caps its item count at maxCSSListItems.
func TestSecImageSetDepthAndItemCap(t *testing.T) {
	// 1. Item cap: > maxCSSListItems options must be rejected.
	var sb strings.Builder
	sb.WriteString("background-image: image-set(")
	for i := 0; i < maxCSSListItems+50; i++ {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, `"a%d.png" 1x`, i)
	}
	sb.WriteString(")")
	if ds := ParseDeclarations(sb.String()); len(ds) != 0 {
		t.Fatalf("image-set with %d options was accepted (expected rejected > %d)", maxCSSListItems+50, maxCSSListItems)
	}

	// 2. Depth propagation: alternating light-dark() and image-set() must not
	// reset depth to 0 inside parseImageSet.
	cv := ComponentValue{Token: Token{Type: StringToken, Value: "a.png"}}
	for i := 0; i < maxCVDepth+2; i++ {
		if i%2 == 0 {
			cv = ComponentValue{
				Token:    Token{Type: FunctionToken, Value: "image-set"},
				Children: []ComponentValue{cv},
			}
		} else {
			cv = ComponentValue{
				Token:    Token{Type: FunctionToken, Value: "light-dark"},
				Children: []ComponentValue{cv, {Token: Token{Type: CommaToken}}, {Token: Token{Type: IdentToken, Value: "none"}}},
			}
		}
	}
	if _, ok := parseImage(&vcur{v: []ComponentValue{cv}}); ok {
		t.Fatal("parseImage accepted alternating light-dark/image-set deeper than maxCVDepth")
	}
}

package css

import (
	"strings"
	"testing"
	"time"
)

func buildWideTree(n int) (*tElem, []*tElem) {
	body := E("body", "")
	root := E("html", "", body)
	var all []*tElem
	for i := 0; i < n; i++ {
		d := E("div", "class=item.i"+itoa(i%50)+" id=e"+itoa(i), E("span", "class=label"), E("a", "href=x"))
		d.parent = body
		body.kids = append(body.kids, d)
		all = append(all, d, d.kids[0], d.kids[1])
	}
	return root, all
}

func TestPerformanceSanity(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		b.WriteString(".i" + itoa(i%50) + " .label:hover, #e" + itoa(i) + " > a, div.item:nth-child(" + itoa(i%7+1) + "n) span { color: red; margin: " + itoa(i%5) + "px; }\n")
	}
	start := time.Now()
	sheet := ParseStylesheet(b.String(), "", OriginAuthor)
	parse := time.Since(start)
	root, all := buildWideTree(1000)
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{sheet})
	start = time.Now()
	htmlCS := eng.Compute(root, nil, nil, PseudoNone)
	bodyCS := eng.Compute(root.kids[0], nil, htmlCS, PseudoNone)
	for _, el := range all {
		p := bodyCS
		if el.parent != root.kids[0] {
			p = eng.Compute(el.parent, nil, bodyCS, PseudoNone)
		}
		eng.Compute(el, nil, p, PseudoNone)
	}
	compute := time.Since(start)
	t.Logf("parse 3000 rules: %v; compute %d elements: %v", parse, len(all), compute)
	if parse > 5*time.Second || compute > 20*time.Second {
		t.Errorf("too slow")
	}
}

func TestPathologicalHas(t *testing.T) {
	root, _ := buildWideTree(2000)
	start := time.Now()
	l, err := ParseSelector(":has(:has-not-valid), body:has(div:has(span) ~ div a), :is(:is(:is(div div div div)))")
	if err == nil {
		for _, k := range root.kids[0].kids[:200] {
			l.Matches(k)
		}
	}
	l2, _ := ParseSelector("div:nth-last-child(n of :is(div, span) a ~ *)")
	for _, k := range root.kids[0].kids[:300] {
		l2.Matches(k)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("pathological selectors took %v", d)
	}
}

func mediaSheet(n int) string {
	var b strings.Builder
	b.WriteString("@media (min-width: 1px) {\n")
	for i := 0; i < n; i++ {
		b.WriteString(".c" + itoa(i) + " > a:hover, .d" + itoa(i) + "{color:red;margin:" + itoa(i%9) + "px}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// TestGroupRuleParseLinear guards against the O(n^2) declaration-vs-rule
// ambiguity in block contents (every nested rule scanned to the block end).
func TestGroupRuleParseLinear(t *testing.T) {
	src := mediaSheet(10000)
	start := time.Now()
	sheet := ParseStylesheet(src, "", OriginAuthor)
	d := time.Since(start)
	mr, ok := sheet.Rules[0].(*MediaRule)
	if !ok || len(mr.Rules) != 10000 {
		t.Fatalf("got %d rules", len(mr.Rules))
	}
	// nested style rules inside a style rule take the same path
	var b strings.Builder
	b.WriteString(".p{color:blue;")
	for i := 0; i < 10000; i++ {
		b.WriteString(".c" + itoa(i) + "{color:red}")
	}
	b.WriteString("}")
	start = time.Now()
	s2 := ParseStylesheet(b.String(), "", OriginAuthor)
	d2 := time.Since(start)
	if sr := s2.Rules[0].(*StyleRule); len(sr.Rules) != 10000 {
		t.Fatalf("nested: got %d rules", len(sr.Rules))
	}
	// linear: 4x the rules must not take much more than 4x the time
	small := mediaSheet(2500)
	start = time.Now()
	ParseStylesheet(small, "", OriginAuthor)
	ds := time.Since(start)
	t.Logf("10k rules in @media: %v (2.5k: %v); 10k nested rules: %v", d, ds, d2)
	if d > 2*time.Second || d2 > 2*time.Second || d > 10*ds+100*time.Millisecond {
		t.Errorf("group rule parsing too slow (quadratic?): %v (2.5k rules: %v), nested %v", d, ds, d2)
	}
}

// BenchmarkParseMedia10k: 10k simple rules in one @media block (the shape
// of the discord.com sheet that used to take minutes).
func BenchmarkParseMedia10k(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("@media (min-width:1px){")
	for i := 0; i < 10000; i++ {
		sb.WriteString(".r" + itoa(i) + "{color:red;margin:" + itoa(i%9) + "px}")
	}
	sb.WriteString("}")
	src := sb.String()
	b.SetBytes(int64(len(src)))
	for i := 0; i < b.N; i++ {
		ParseStylesheet(src, "", OriginAuthor)
	}
}

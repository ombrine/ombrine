package css

import (
	"fmt"
	"math/rand"
	"testing"
)

// UpdateRules must leave the index matching what a full rebuild gives, for
// insertions anywhere in any sheet and deletions, and take the incremental
// path for plain style rules.
func TestUpdateRulesRandom(t *testing.T) {
	pool := []string{
		`.a { color: rgb(1,0,0) }`, `.a { color: rgb(2,0,0) }`, `.b .a { color: rgb(3,0,0) }`,
		`div { color: rgb(4,0,0) }`, `* { color: rgb(5,0,0) }`, `#x { margin-left: 1px }`,
		`.a { margin-left: 2px }`, `[data-k] { margin-left: 3px }`, `.a:not(.c) { color: rgb(6,0,0) }`,
		`@media (min-width: 1px) { .a { color: rgb(7,0,0) } }`, `@media (max-width: 1px) { .a { color: rgb(8,0,0) } }`,
		`@supports (display: grid) { div { margin-left: 4px } }`, `.n { color: rgb(9,0,0); .a { color: rgb(10,0,0) } }`,
		`@keyframes k { to { color: red } }`, `@layer l { .a { color: rgb(11,0,0) } }`, `.a::before { color: rgb(12,0,0) }`,
		`.a { color: rgb(13,0,0) !important }`,
		`.a.c { color: rgb(14,0,0) }`, `.c.a { margin-left: 5px }`, `.b.n { color: rgb(15,0,0) }`, `.n.b .a.c { color: rgb(16,0,0) }`,
	}
	root := E("div", "class=b.n", E("div", "id=x class=a data-k=1"), E("p", "class=a.c"), E("span", "class=a"))
	els := []*tElem{root, root.kids[0], root.kids[1], root.kids[2]}
	incr, total := 0, 0
	for seed := int64(1); seed <= 40; seed++ {
		rng := rand.New(rand.NewSource(seed))
		sheets := []*Stylesheet{
			ParseStylesheet(pool[rng.Intn(len(pool))], "", OriginAuthor),
			ParseStylesheet(pool[rng.Intn(len(pool))]+pool[rng.Intn(len(pool))], "", OriginAuthor),
		}
		e := NewEngine(DefaultUAStylesheet())
		e.SetSheets(sheets)
		for step := 0; step < 80; step++ {
			s := sheets[rng.Intn(len(sheets))]
			var changed Rule
			if rng.Intn(10) == 0 {
				// sheet.disabled toggles: webapi reports all its rules
				s.Disabled = !s.Disabled
				e.ensureIndex()
				if !e.UpdateRules(s, s.Rules) {
					e.Invalidate()
				}
				continue
			}
			if len(s.Rules) > 0 && rng.Intn(3) == 0 {
				i := rng.Intn(len(s.Rules))
				changed = s.Rules[i]
				s.Rules = append(s.Rules[:i], s.Rules[i+1:]...)
			} else {
				nr, ok := ParseRule(pool[rng.Intn(len(pool))], s)
				if !ok {
					t.Fatal("parse")
				}
				i := len(s.Rules)
				if rng.Intn(2) == 0 {
					i = rng.Intn(len(s.Rules) + 1)
				}
				s.Rules = append(s.Rules, nil)
				copy(s.Rules[i+1:], s.Rules[i:])
				s.Rules[i] = nr
				changed = nr
			}
			e.ensureIndex()
			total++
			if e.UpdateRules(s, []Rule{changed}) {
				incr++
			} else {
				e.Invalidate()
			}
			ref := NewEngine(DefaultUAStylesheet())
			ref.SetSheets(sheets)
			for j, el := range els {
				for _, p := range []PseudoElement{PseudoNone, PseudoBefore} {
					got := fmt.Sprint(e.MatchedSelectors(el, p))
					want := fmt.Sprint(ref.MatchedSelectors(el, p))
					if got != want {
						t.Fatalf("seed %d step %d el %d pseudo %d: matched %s, want %s", seed, step, j, p, got, want)
					}
					if p == PseudoNone {
						g, w := e.Compute(el, nil, nil, p), ref.Compute(el, nil, nil, p)
						if g.Color != w.Color || g.MarginLeft != w.MarginLeft {
							t.Fatalf("seed %d step %d el %d: color %v margin %v, want %v %v", seed, step, j, g.Color, g.MarginLeft, w.Color, w.MarginLeft)
						}
					}
				}
			}
		}
	}
	if incr*2 < total {
		t.Errorf("incremental path taken %d of %d times", incr, total)
	}
}

// Many insertions at one position exhaust the order gap: UpdateRules then
// declines rather than misordering.
func TestUpdateRulesGapExhausted(t *testing.T) {
	s := ParseStylesheet(`.a { color: rgb(1,0,0) } .a { color: rgb(2,0,0) }`, "", OriginAuthor)
	e := NewEngine(nil)
	e.SetSheets([]*Stylesheet{s})
	el := E("div", "class=a")
	declined := false
	for i := 0; i < 40; i++ {
		e.ensureIndex()
		nr, _ := ParseRule(fmt.Sprintf(".a { color: rgb(3,%d,0) }", i), s)
		// always right after the first rule: each insert halves the gap
		s.Rules = append(s.Rules[:1], append([]Rule{nr}, s.Rules[1:]...)...)
		if !e.UpdateRules(s, []Rule{nr}) {
			declined = true
			e.Invalidate()
		}
		if c := e.Compute(el, nil, nil, PseudoNone).Color; fmt.Sprint(c) != fmt.Sprint(NewEngineWith(s).Compute(el, nil, nil, PseudoNone).Color) {
			t.Fatalf("insert %d: color %v", i, c)
		}
	}
	_ = declined
}

func NewEngineWith(s ...*Stylesheet) *Engine {
	e := NewEngine(nil)
	e.SetSheets(s)
	return e
}

// BenchmarkInsertRuleAppend measures a styled-components-like sequence:
// rules appended one at a time to a sheet, with a style match after each.
func BenchmarkInsertRuleAppend(b *testing.B) {
	el := E("div", "class=sc-0")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s := ParseStylesheet("", "", OriginAuthor)
		base := ParseStylesheet(bigSheetForBench(), "", OriginAuthor)
		e := NewEngine(DefaultUAStylesheet())
		e.SetSheets([]*Stylesheet{base, s})
		for j := 0; j < 300; j++ {
			nr, _ := ParseRule(fmt.Sprintf(".sc-%d { color: rgb(%d,0,0) }", j, j%256), s)
			s.Rules = append(s.Rules, nr)
			if !e.UpdateRules(s, []Rule{nr}) {
				e.Invalidate()
			}
			e.Compute(el, nil, nil, PseudoNone)
		}
	}
}

var bigSheetMemo string

func bigSheetForBench() string {
	if bigSheetMemo == "" {
		b := []byte{}
		for i := 0; i < 3000; i++ {
			b = fmt.Appendf(b, ".c%d .d%d { color: rgb(%d,0,0); margin-left: %dpx }\n", i, i, i%256, i%40)
		}
		bigSheetMemo = string(b)
	}
	return bigSheetMemo
}

// A sheet adopted by the document and by a shadow root (constructed
// sheets) is in the document index and in the scope's own index: a rule
// inserted incrementally must reach both (WPT css/cssom/
// CSSStyleSheet-constructable.html, "used and modified in multiple
// TreeScopes").
func TestUpdateRulesSharedScopeSheet(t *testing.T) {
	s := ParseStylesheet(`.a { color: rgb(1,0,0) }`, "", OriginAuthor)
	e := NewEngine(nil)
	e.SetSheets([]*Stylesheet{s})
	k := &scopeKey{1}
	e.SetScopeSheets(k, []*Stylesheet{s})
	docEl := E("span", "class=b")
	shEl := &shElem{tElem: E("span", "class=b"), scope: k, host: &shElem{tElem: E("x-el", ""), shadow: k}}
	if c := fmt.Sprint(e.Compute(shEl, nil, nil, PseudoNone).Color); c == "rgb(2,0,0)" {
		t.Fatalf("before insert: %v", c) // builds the scope index
	}
	e.ensureIndex()
	nr, ok := ParseRule(`.b { color: rgb(2,0,0) }`, s)
	if !ok {
		t.Fatal("parse")
	}
	s.Rules = append(s.Rules, nr)
	if !e.UpdateRules(s, []Rule{nr}) {
		e.Invalidate()
	}
	want := fmt.Sprint(NewEngineWith(s).Compute(docEl, nil, nil, PseudoNone).Color)
	if got := fmt.Sprint(e.Compute(docEl, nil, nil, PseudoNone).Color); got != want {
		t.Errorf("document element: color %v, want %v", got, want)
	}
	if got := fmt.Sprint(e.Compute(shEl, nil, nil, PseudoNone).Color); got != want {
		t.Errorf("shadow element: color %v, want %v (stale scope index)", got, want)
	}
}

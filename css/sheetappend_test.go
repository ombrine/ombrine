package css

import (
	"fmt"
	"math/rand"
	"testing"
)

// Sheets appended after the current ones (SetSheets with the old list as
// a prefix) extend the rule index instead of rebuilding it; the result
// must match a full rebuild, including layer order, @keyframes and
// @font-face lists, interleaved with CSSOM rule insertions and sheets
// toggled in place.
func TestAppendSheetsRandom(t *testing.T) {
	pool := []string{
		`.a { color: rgb(1,0,0) }`, `.b .a { color: rgb(3,0,0) }`, `div { color: rgb(4,0,0) }`,
		`* { margin-left: 1px }`, `#x { margin-left: 2px }`, `[data-k] { margin-left: 3px }`,
		`@media (min-width: 1px) { .a { color: rgb(7,0,0) } }`, `@media (max-width: 1px) { .a { color: rgb(8,0,0) } }`,
		`@layer l { .a { color: rgb(11,0,0) } }`, `@layer m, l;`, `@layer m { .a { color: rgb(12,0,0); margin-left: 4px } }`,
		`@layer { .a { color: rgb(13,0,0) } }`, `@layer l.inner { div { color: rgb(14,0,0) } }`,
		`@keyframes k { to { color: red } }`, `@keyframes k { to { color: blue } }`,
		`@font-face { font-family: f; src: url(a.woff) }`, `.a::before { color: rgb(15,0,0) }`,
		`.a { color: rgb(16,0,0) !important }`, `@layer l { .a { color: rgb(17,0,0) !important } }`,
		`.a.c { color: rgb(18,0,0) }`, `.n.b .a.c { color: rgb(19,0,0) }`,
		`@property --p { syntax: "<length>"; inherits: false; initial-value: 3px }`,
	}
	root := E("div", "class=b.n", E("div", "id=x class=a data-k=1"), E("p", "class=a.c"), E("span", "class=a"))
	els := []*tElem{root, root.kids[0], root.kids[1], root.kids[2]}
	appended, appends := 0, 0
	for seed := int64(1); seed <= 60; seed++ {
		rng := rand.New(rand.NewSource(seed))
		pick := func() string {
			s := pool[rng.Intn(len(pool))]
			for rng.Intn(2) == 0 {
				s += pool[rng.Intn(len(pool))]
			}
			return s
		}
		sheets := []*Stylesheet{ParseStylesheet(pick(), "", OriginAuthor)}
		e := NewEngine(DefaultUAStylesheet())
		e.SetSheets(sheets)
		for step := 0; step < 40; step++ {
			e.ensureIndex()
			switch k := rng.Intn(10); {
			case k < 6:
				s := ParseStylesheet(pick(), "", OriginAuthor)
				if rng.Intn(8) == 0 {
					s.Disabled = true
				}
				if rng.Intn(8) == 0 {
					s.Media = ParseMediaQueryList("(max-width: 1px)")
				}
				if rng.Intn(10) == 0 {
					s = sheets[rng.Intn(len(sheets))] // listed twice
				}
				sheets = append(sheets[:len(sheets):len(sheets)], s)
				gen := e.indexGen
				e.SetSheets(sheets)
				e.ensureIndex()
				appends++
				if e.indexGen == gen {
					appended++
				}
			case k < 8:
				s := sheets[rng.Intn(len(sheets))]
				nr, ok := ParseRule(pool[rng.Intn(len(pool))], s)
				if !ok {
					t.Fatal("parse")
				}
				s.Rules = append(s.Rules, nr)
				if !e.UpdateRules(s, []Rule{nr}) {
					e.Invalidate()
				}
			case k < 9:
				// sheet.disabled toggled; the owner hands the same list again
				s := sheets[rng.Intn(len(sheets))]
				s.Disabled = !s.Disabled
				e.SetSheets(append([]*Stylesheet(nil), sheets...))
			default:
				e.SetSheets(append([]*Stylesheet(nil), sheets...)) // same sheets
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
				}
				g, w := e.Compute(el, nil, nil, PseudoNone), ref.Compute(el, nil, nil, PseudoNone)
				if g.Color != w.Color || g.MarginLeft != w.MarginLeft {
					t.Fatalf("seed %d step %d el %d: color %v margin %v, want %v %v", seed, step, j, g.Color, g.MarginLeft, w.Color, w.MarginLeft)
				}
			}
			if e.Keyframes("k") != ref.Keyframes("k") {
				t.Fatalf("seed %d step %d: @keyframes k differs", seed, step)
			}
			if a, b := e.FontFaces(), ref.FontFaces(); len(a) != len(b) {
				t.Fatalf("seed %d step %d: %d @font-face rules, want %d", seed, step, len(a), len(b))
			}
			if _, ok := e.registered["--p"]; ok != (ref.registered["--p"] != nil) {
				t.Fatalf("seed %d step %d: @property --p registered %v", seed, step, ok)
			}
		}
	}
	if appended*2 < appends {
		t.Errorf("append path taken %d of %d times", appended, appends)
	}
}

// The same sheets again keep the index (no rebuild, same generation).
func TestSetSheetsSameKeepsIndex(t *testing.T) {
	a := ParseStylesheet(`.a { color: rgb(1,0,0) }`, "", OriginAuthor)
	b := ParseStylesheet(`.b { color: rgb(2,0,0) }`, "", OriginAuthor)
	e := NewEngine(DefaultUAStylesheet())
	e.SetSheets([]*Stylesheet{a, b})
	gen := e.IndexGeneration()
	e.SetSheets([]*Stylesheet{a, b})
	if g := e.IndexGeneration(); g != gen {
		t.Fatalf("same sheets: generation %d -> %d", gen, g)
	}
	// a media list replaced in place is a change
	b.Media = ParseMediaQueryList("print")
	e.SetSheets([]*Stylesheet{a, b})
	if g := e.IndexGeneration(); g == gen {
		t.Fatal("media change kept the index")
	}
	for _, sel := range e.MatchedSelectors(E("div", "class=b"), PseudoNone) {
		if sel == ".b" {
			t.Fatal("print sheet matched")
		}
	}
}

// BenchmarkAppendSheet: a small sheet appended to a large author sheet
// set (a page loading its style sheets one at a time), the index brought
// up to date; "rebuild" is the full index build it used to cost.
func BenchmarkAppendSheet(b *testing.B) {
	big := ParseStylesheet(bigSheetForBench(), "", OriginAuthor)
	small := ParseStylesheet(`.new-a { color: red } .new-b .c { margin: 1px } @media (min-width: 1px) { div.k { padding: 2px } }`, "", OriginAuthor)
	for _, mode := range []string{"append", "rebuild"} {
		b.Run(mode, func(b *testing.B) {
			e := NewEngine(DefaultUAStylesheet())
			base := []*Stylesheet{big}
			e.SetSheets(base)
			e.ensureIndex()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				e.SetSheets(base)
				e.ensureIndex()
				e.SetSheets([]*Stylesheet{big, small})
				if mode == "rebuild" {
					e.Invalidate()
				}
				e.ensureIndex()
				b.StopTimer()
				e.Invalidate() // back to the base sheets with a full build
				e.SetSheets(base)
				e.ensureIndex()
				b.StartTimer()
			}
		})
	}
}

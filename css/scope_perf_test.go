package css

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Benchmarks and tests for shadow-scope lookup (scoping.go) and @scope
// matching (cascade.go scopedMatch).

// shElem is a tElem in a shadow tree (ShadowElement).
type shElem struct {
	*tElem
	scope  any     // tree scope key (nil: document)
	host   *shElem // host of the element's shadow tree
	shadow any     // key of the element's own shadow root
}

func (e *shElem) TreeScope() any { return e.scope }
func (e *shElem) ScopeHost() Element {
	if e.host == nil {
		return nil
	}
	return e.host
}
func (e *shElem) ShadowScope() any      { return e.shadow }
func (e *shElem) AssignedSlot() Element { return nil }

// Parent etc. must return shElem wrappers so that matching stays in the
// shadow-aware type; the benchmarks only match compound selectors, so the
// embedded tElem navigation is enough.

type scopeKey struct{ n int }

// buildShadowEngine registers n shadow scopes that share one sheet list (as
// many instances of one custom element do) and returns the engine and one
// element per scope.
func buildShadowEngine(n int, distinct bool) (*Engine, []*shElem) {
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`p{color:red} ::part(x){color:blue}`, "", OriginAuthor)})
	shared := []*Stylesheet{ParseStylesheet(`:host{display:block} .a{color:green} .a::before{content:"x"}`, "", OriginAuthor)}
	var els []*shElem
	for i := 0; i < n; i++ {
		k := &scopeKey{i}
		sheets := shared
		if distinct && i%10 == 0 {
			sheets = []*Stylesheet{ParseStylesheet(fmt.Sprintf(`.a{margin-left:%dpx}`, i), "", OriginAuthor)}
		}
		eng.SetScopeSheets(k, sheets)
		host := &shElem{tElem: E("x-el", ""), shadow: k}
		el := &shElem{tElem: E("span", "class=a"), scope: k, host: host}
		els = append(els, el)
	}
	return eng, els
}

func BenchmarkSheetsKeyShadowRoots(b *testing.B) {
	for _, n := range []int{150, 600} {
		b.Run(fmt.Sprintf("HasPseudoRules/scopes=%d", n), func(b *testing.B) {
			eng, _ := buildShadowEngine(n, true)
			eng.HasPseudoRules(PseudoFirstLine)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// layout asks once per box
				for j := 0; j < n; j++ {
					eng.HasPseudoRules(PseudoFirstLine)
				}
			}
		})
		b.Run(fmt.Sprintf("Compute/scopes=%d", n), func(b *testing.B) {
			eng, els := buildShadowEngine(n, true)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, el := range els {
					eng.Compute(el, nil, nil, PseudoNone)
				}
			}
		})
	}
}

func TestScopeIndexSharedAndRebuilt(t *testing.T) {
	eng, els := buildShadowEngine(30, true)
	for _, el := range els {
		cs := eng.Compute(el, nil, nil, PseudoNone)
		if got := cs.GetPropertyValue("color"); got != "rgb(0, 128, 0)" && got != "rgb(0, 0, 0)" {
			t.Fatalf("color %q", got)
		}
	}
	// identical sheet lists share one index
	a, b := eng.scope(els[1].scope), eng.scope(els[2].scope)
	if a == nil || a != b {
		t.Fatalf("scopes with identical sheets do not share an index")
	}
	if eng.scope(els[0].scope) == a {
		t.Fatalf("distinct sheets share an index")
	}
	if !eng.HasPseudoRules(PseudoBefore) || eng.HasPseudoRules(PseudoFirstLine) {
		t.Fatalf("HasPseudoRules wrong")
	}
	// replacing a scope's sheets rebuilds it and updates the pseudo cache
	eng.SetScopeSheets(els[1].scope, []*Stylesheet{ParseStylesheet(`.a::first-line{color:red}`, "", OriginAuthor)})
	if !eng.HasPseudoRules(PseudoFirstLine) {
		t.Fatalf("HasPseudoRules not updated after SetScopeSheets")
	}
	if eng.scope(els[1].scope) == a {
		t.Fatalf("scope index not rebuilt")
	}
	eng.SetScopeSheets(els[1].scope, nil)
	if eng.HasPseudoRules(PseudoFirstLine) {
		t.Fatalf("HasPseudoRules not updated after removing a scope")
	}
	// a media change rebuilds every index
	shared := eng.scope(els[2].scope)
	eng.SetMedia(MediaEnv{Width: 500, Height: 500, DPR: 1})
	eng.ensureIndex()
	if eng.scope(els[2].scope) == shared {
		t.Fatalf("scope index survived an index rebuild")
	}
	eng.SetScopeSheets(els[3].scope, []*Stylesheet{ParseStylesheet(`.a::first-line{color:red}`, "", OriginAuthor)})
	if !eng.HasPseudoRules(PseudoFirstLine) {
		t.Fatalf("HasPseudoRules after a media change")
	}
	eng.ClearScopes()
	if eng.HasPseudoRules(PseudoFirstLine) {
		t.Fatalf("HasPseudoRules after ClearScopes")
	}
}

// notionTree builds the notion.so pattern: nested "surface" containers
// (every third level), depth levels, leaves holding buttons.
func notionTree(depth, buttons int) (*tElem, []*tElem) {
	var leaves []*tElem
	var build func(d int) *tElem
	build = func(d int) *tElem {
		cls := "class=node"
		if d%3 == 0 {
			cls = "class=surface.surfaceAccent"
		}
		el := E("div", cls)
		if d > 0 {
			kids := 1
			if d > depth-4 {
				kids = 2
			}
			for i := 0; i < kids; i++ {
				c := build(d - 1)
				c.parent = el
				el.kids = append(el.kids, c)
			}
			return el
		}
		for j := 0; j < buttons; j++ {
			b := E("button", "class=box.aa_primary")
			b.parent = el
			el.kids = append(el.kids, b)
			leaves = append(leaves, b)
		}
		return el
	}
	root := E("html", "", E("body", "", build(depth)))
	return root, leaves
}

func notionCSS(limit bool) string { return notionSheet(limit, true) }

// notionSheet is notionCSS; with scoped false the rules are not wrapped in
// @scope (the control).
func notionSheet(limit, scoped bool) string {
	var sb strings.Builder
	for _, pre := range []string{"aa", "bb"} {
		for _, s := range []string{"Neutral", "Base", "Accent", "AccentSoft", "AccentMuted", "Inverse", "Danger", "Success", "Warning"} {
			if scoped {
				fmt.Fprintf(&sb, "@scope(:where(.surface%s,.%s_anchor))", s, pre)
				if limit {
					fmt.Fprintf(&sb, " to (:where(.surface,.%s_anchor):not(:scope))", pre)
				}
			} else {
				sb.WriteString("@media all")
			}
			fmt.Fprintf(&sb, "{.%[1]s_primary.%[1]s_hl:not(:disabled,[aria-disabled=true]:not(a)),.%[1]s_primary:hover:not(:disabled,[aria-disabled=true]:not(a)){background-color:var(--bg-%[2]s-hover)}"+
				".%[1]s_primary:focus-visible:not(:disabled,[aria-disabled=true]:not(a)){background-color:var(--bg-%[2]s-focus)}"+
				".%[1]s_primary:active:not(:disabled,[aria-disabled=true]:not(a)){background-color:var(--bg-%[2]s-active)}"+
				".%[1]s_primary{color:rgb(1,2,3)}}\n", pre, s)
		}
	}
	return sb.String()
}

// computeTree computes every element of root top-down.
func computeTree(eng *Engine, root *tElem) int {
	n := 0
	var walk func(e *tElem, parent *ComputedStyle)
	walk = func(e *tElem, parent *ComputedStyle) {
		cs := eng.Compute(e, nil, parent, PseudoNone)
		n++
		for _, k := range e.kids {
			walk(k, cs)
		}
	}
	walk(root, nil)
	return n
}

func BenchmarkScopeNotion(b *testing.B) {
	for _, limit := range []bool{false, true} {
		b.Run(fmt.Sprintf("limit=%v", limit), func(b *testing.B) {
			root, _ := notionTree(40, 40)
			eng := NewEngine(DefaultUAStylesheet())
			eng.SetSheets([]*Stylesheet{ParseStylesheet(notionCSS(limit), "", OriginAuthor)})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				eng.ResetAncestorCache()
				computeTree(eng, root)
			}
		})
	}
	b.Run("control-no-scope", func(b *testing.B) {
		root, _ := notionTree(40, 40)
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{ParseStylesheet(notionSheet(false, false), "", OriginAuthor)})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			eng.ResetAncestorCache()
			computeTree(eng, root)
		}
	})
}

// nestedScopeSheet is notion.so's theme pattern (2026-12): design tokens in
// @scope blocks nested in @scope(.nds), with universal-ish subjects
// (":scope", "[data-display-mode]") that every element tries.
func nestedScopeSheet() string {
	var sb strings.Builder
	sb.WriteString("@scope(.surface){*,:before,:after{--tw-a:0;--tw-b:0}")
	for _, mode := range []string{"dark", "light", "high", "low"} {
		fmt.Fprintf(&sb, "@scope(:scope[data-mode=%[1]s],[data-mode=%[1]s]) to ([data-mode]){"+
			":where(:scope:where([data-mode=%[1]s])):is(:scope,[data-mode]),:scope,[data-mode]{--c-%[1]s:1}"+
			".aa_primary{--d-%[1]s:1}}", mode)
	}
	sb.WriteString("}")
	return sb.String()
}

func BenchmarkScopeNested(b *testing.B) {
	for _, memo := range []bool{true, false} {
		b.Run(fmt.Sprintf("memo=%v", memo), func(b *testing.B) {
			root, _ := notionTree(40, 40)
			n := 0
			var mark func(e *tElem)
			mark = func(e *tElem) {
				if n++; n%5 == 0 && e.tag == "div" {
					e.attrs["data-mode"] = []string{"dark", "light", "high", "low"}[n/5%4]
				}
				for _, k := range e.kids {
					mark(k)
				}
			}
			mark(root)
			eng := NewEngine(DefaultUAStylesheet())
			eng.noScopeMemo = !memo
			eng.SetSheets([]*Stylesheet{ParseStylesheet(nestedScopeSheet(), "", OriginAuthor)})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				eng.ResetAncestorCache()
				computeTree(eng, root)
			}
		})
	}
}

func TestScopeMemoMatchesWalk(t *testing.T) {
	sheet := `
@scope (.r) to (.l) { .x { --a: 1 } :scope > .x { --b: 1 } :scope { --c: 1 } }
@scope (.r) to (.l:not(:scope)) { .x { --d: 1 } & .x { --e: 1 } }
@scope (.r) to (:scope > .l) { .x { --f: 1 } }
@scope (.r.s) to (:scope .l .l) { .x { --g: 1 } :scope .s .x { --h: 1 } }
@scope { .x { --i: 1 } }
@scope (.r) { :scope .x { --j: 1 } .l + .x { --k: 1 } }
@scope (:not(.l)) to (.r) { .s { --l: 1 } }
@scope (.r) { @scope (.s) to (.l) { .x { --m: 1 } } }
@scope (.r) to (.x) { .x { --n: 1 } :scope.x { --o: 1 } }
@scope (.r) to (.l) { @scope (.s) { .x { --p: 1 } } }
@scope (.r) to (:scope > .l) { @scope (:scope .s) to (.l) { .x { --q: 1 } :scope .x { --r: 1 } } }
@scope (.s) { @scope (:scope > .r, .x) to (:scope .l) { .x { --s: 1 } } }
@scope (.r) { @scope (.s) { @scope (.r) to (.l) { .x { --t: 1 } :scope { --u: 1 } } } }
@scope (.r) to (.l:not(:scope)) { @scope (:scope.s, .s) { .x { --v: 1 } } }
`
	classes := []string{"", "r", "l", "x", "s", "r s", "l x", "r x", "s x", "r l"}
	seen := map[string]bool{}
	for seed := int64(1); seed <= 40; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var all []*tElem
		var build func(d int) *tElem
		build = func(d int) *tElem {
			el := E("div", "")
			if c := classes[rng.Intn(len(classes))]; c != "" {
				el.attrs["class"] = c
			}
			all = append(all, el)
			if d < 9 {
				for i, n := 0, rng.Intn(3); i < n; i++ {
					k := build(d + 1)
					k.parent = el
					el.kids = append(el.kids, k)
				}
			}
			return el
		}
		root := build(0)
		_ = root
		memo := NewEngine(nil)
		walk := NewEngine(nil)
		walk.noScopeMemo = true
		for _, eng := range []*Engine{memo, walk} {
			eng.SetSheets([]*Stylesheet{ParseStylesheet(sheet, "", OriginAuthor)})
		}
		// random visiting order: the memo must fill in ancestors itself
		for _, i := range rng.Perm(len(all)) {
			el := all[i]
			got := strings.Join(memo.MatchedSelectors(el, PseudoNone), "|")
			want := strings.Join(walk.MatchedSelectors(el, PseudoNone), "|")
			if got != want {
				t.Fatalf("seed %d: element %d (class %q): memo %q, walk %q", seed, i, el.attrs["class"], got, want)
			}
			gn := strings.Join(memo.Compute(el, nil, nil, PseudoNone).Custom.Names(), ",")
			wn := strings.Join(walk.Compute(el, nil, nil, PseudoNone).Custom.Names(), ",")
			if gn != wn {
				t.Fatalf("seed %d: element %d (class %q): memo %s, walk %s", seed, i, el.attrs["class"], gn, wn)
			}
			for _, m := range memo.Compute(el, nil, nil, PseudoNone).Custom.Names() {
				seen[m] = true
			}
		}
	}
	// every rule matched somewhere, except --n (its subject is a limit)
	if len(seen) != 21 || seen["--n"] {
		t.Errorf("only %d distinct selectors matched: %v", len(seen), seen)
	}
}

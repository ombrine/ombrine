package style

import (
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

// Matched-properties cache (css/matchcache.go): restyles and full flushes
// reuse an element's old style when its matched rules, inline and hint
// declarations and parent style are unchanged. Styles that read anything
// else about the element (attr(), sibling-index(), container query units,
// font metrics) must be recomputed.

const mpcCSS = `
.a { color: rgb(1,0,0) }
.a .b { margin-left: 2px }
.s { margin-left: calc(sibling-index() * 1px); padding-left: calc(sibling-count() * 1px) }
.n[data-n] { margin-right: attr(data-n px) }
.t { content: attr(title) }
.u { margin-top: if(style(--v: 3px): 7px; else: 1px) }
.q { container-type: inline-size }
.q .w { width: 10cqw; margin-top: 1cqi }
.x { padding-top: 2ex; padding-bottom: 1ch }
.k { --v: 3px }
.k .e { margin-bottom: var(--v) }
.v { --w: calc(sibling-index() * 1px) }
.v > * { margin-left: var(--w) }
.h:hover { color: rgb(9,0,0) }
.h:hover .e { background-color: rgb(10,0,0) }
span { font-size: 1.25em }
.r { font-size: 2rem; line-height: 1.5 }
html.big { font-size: 20px }
.c { color: rgb(0,0,200); border-left: 1px solid currentColor }
.f { flex: 1; display: flex }
.d { display: contents }
.r { margin-bottom: 1vw }
`

// mpcResolver returns a tracked resolver with a font-metrics hook whose
// answer *ratio sets.
func mpcResolver(doc *dom.Document, ratio *float64) *Resolver {
	r := newFullyTracked(doc)
	r.Engine.FontRatios = func(cs *css.ComputedStyle) css.FontRatios {
		return css.FontRatios{Ex: *ratio, Ch: *ratio + 0.1, Cap: 0.7, Ic: 1}
	}
	r.Engine.NoMatchCache = os.Getenv("STYLE_NO_MPC") != "" // (tells cache bugs from invalidation gaps)
	return r
}

// compareMPC compares every element's style (and ::before/::after) with a
// fresh resolver's that sees the same container sizes and fonts.
func compareMPC(t *testing.T, step string, doc *dom.Document, inc *Resolver, sizes map[*dom.Node][2]float64, ratio *float64) {
	t.Helper()
	ref := NewResolver(doc)
	ref.Engine.FontRatios = inc.Engine.FontRatios
	ref.SetContainerSizes(sizes)
	ref.SetMedia(inc.Engine.Media())
	ref.Style(doc.DocumentElement())
	for n, e := range inc.styleCache { // the <style> sheets with their CSSOM edits
		ref.styleCache[n] = e
	}
	ref.sheetsChanged()
	ref.Invalidate()
	bad := 0
	doc.WalkShadowIncluding(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode || bad > 3 {
			return bad <= 3
		}
		a, b := inc.Style(n), ref.Style(n)
		if d := css.DiffStyles(a, b); d != 0 {
			t.Errorf("%s: <%s id=%s class=%q> style differs (%b): %s", step, n.LocalName, n.ID(), n.ClassName(), d, fieldDiff(a, b))
			bad++
			return true
		}
		if ca, cb := a.GetPropertyValue("content"), b.GetPropertyValue("content"); ca != cb {
			t.Errorf("%s: <%s id=%s class=%q> content %q, want %q", step, n.LocalName, n.ID(), n.ClassName(), ca, cb)
			bad++
		}
		for _, p := range []css.PseudoElement{css.PseudoBefore, css.PseudoAfter} {
			pa, pb := inc.PseudoBox(n, p), ref.PseudoBox(n, p)
			if (pa == nil) != (pb == nil) || pa != nil && css.DiffStyles(pa, pb) != 0 {
				t.Errorf("%s: <%s id=%s class=%q> %v differs", step, n.LocalName, n.ID(), n.ClassName(), p)
				bad++
			}
		}
		return true
	})
}

func TestMatchCacheRandom(t *testing.T) {
	tags := []string{"div", "span", "p", "section", "em"}
	classes := []string{"a", "b", "s", "n", "t", "u", "q", "w", "x", "k", "e", "v", "h", "r", "c", "f", "d"}
	hits := uint64(0)
	for _, seed := range styleSeeds(40, 10) {
		rng := rand.New(rand.NewSource(seed))
		doc := html.ParseString(`<!DOCTYPE html><style>`+mpcCSS+`</style><body>`+
			`<div id=i1 class="a q"><p class="b s">t</p><p class="c w">u<span class="e x">v</span></p><section class="d s"><em class="e w">w</em></section></div>`+
			`<div class="h k v"><span class="e n" data-n=3>x</span><span class="b t" title=one>y</span><span class="s u">z</span><span class="d r">q</span></div>`+
			`<table><tr><td bgcolor=red class=s>a</td><td width=20>b</td></tr></table><font size=5 class=e>f</font>`+
			`</body>`, html.ParseOptions{})
		ratio := 0.5
		r := mpcResolver(doc, &ratio)
		sizes := map[*dom.Node][2]float64{}
		var all []*dom.Node
		for step := 0; step < 80; step++ {
			styleAll(doc, r)
			doc.Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					r.PseudoBox(n, css.PseudoBefore)
					r.PseudoBox(n, css.PseudoAfter)
				}
				return true
			})
			all = all[:0]
			doc.DocumentElement().Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					all = append(all, n)
				}
				return true
			})
			target := all[rng.Intn(len(all))]
			body := doc.Body()
			movable := target != body && target != doc.DocumentElement() && target.LocalName != "head" && target.LocalName != "style"
			desc := ""
			op := rng.Intn(18)
			structural := op == 5 || op == 6 || op == 13 || op == 14 || op == 15
			switch op {
			case 0:
				c := classes[rng.Intn(len(classes))]
				target.TokenList("class").Toggle(c, nil)
				desc = "toggle ." + c + " on " + target.LocalName
			case 1:
				target.SetAttribute("data-n", fmt.Sprint(rng.Intn(4)))
				desc = "data-n on " + target.LocalName
			case 2:
				target.SetAttribute("title", []string{"one", "two", ""}[rng.Intn(3)])
				desc = "title on " + target.LocalName
			case 3:
				target.SetAttribute("style", []string{"margin-left:1px", "--v: 3px", "color: rgb(5,5,5)", ""}[rng.Intn(4)])
				desc = "style on " + target.LocalName
			case 4:
				target.SetAttribute("bgcolor", []string{"red", "blue"}[rng.Intn(2)])
				target.SetAttribute("width", fmt.Sprint(10+rng.Intn(3)))
				desc = "hints on " + target.LocalName
			case 5:
				if movable && target.Parent != nil && target.Parent.Type == dom.ElementNode {
					el := doc.CreateElement(tags[rng.Intn(len(tags))])
					el.SetAttribute("class", classes[rng.Intn(len(classes))])
					target.Parent.InsertBefore(el, target)
					desc = "insert before " + target.LocalName
				}
			case 6:
				if movable {
					target.Remove()
					desc = "remove " + target.LocalName
				}
			case 7: // container sizes from a "layout pass"
				next := map[*dom.Node][2]float64{}
				for _, n := range all {
					if n.TokenList("class").Contains("q") {
						next[n] = [2]float64{float64(100 + 50*rng.Intn(3)), 40}
					}
				}
				r.SetContainerSizes(next)
				sizes = next
				desc = "container sizes"
			case 8: // web fonts arrived (engine/webfonts.go)
				ratio = []float64{0.5, 0.45, 0.6}[rng.Intn(3)]
				if r.Engine.FontUnitsUsed() {
					r.InvalidateStyles()
				}
				desc = "font ratios"
			case 9:
				target.SetAttribute("data-x", "on")
				doc.BumpVersion()
				desc = "BumpVersion"
			case 10:
				r.InvalidateStyles()
				desc = "InvalidateStyles"
			case 11:
				doc.SetHover(target)
				desc = "hover " + target.LocalName
			case 12:
				doc.DocumentElement().TokenList("class").Toggle("big", nil)
				desc = "toggle html.big"
			case 13:
				if movable {
					dst := all[rng.Intn(len(all))]
					if dst != doc.DocumentElement() && !target.IsInclusiveAncestorOf(dst) && dst.LocalName != "head" && dst.LocalName != "style" {
						dst.AppendChild(target)
						desc = "move " + target.LocalName + " to " + dst.LocalName
					}
				}
			case 15: // a sheet added or removed elsewhere: the rule index is rebuilt
				if x := doc.GetElementByID("extra"); x != nil {
					x.Remove()
					desc = "remove <style>"
				} else {
					st := doc.CreateElement("style")
					st.SetAttribute("id", "extra")
					st.SetTextContent(".b { padding-top: 1px } .zz { color: red }")
					doc.Head().AppendChild(st)
					desc = "add <style>"
				}
			case 16:
				w := []float64{1000, 1200}[rng.Intn(2)]
				r.SetMedia(css.MediaEnv{Width: w, Height: 700, DPR: 1})
				desc = fmt.Sprint("viewport width ", w)
			case 17: // a CSSOM edit of a rule's declarations (webapi replaces the rule)
				sheet := r.Sheets()[0]
				nr, ok := css.ParseRule(fmt.Sprintf(".a { color: rgb(%d,0,0) }", 1+rng.Intn(3)), sheet)
				if ok && len(sheet.Rules) > 0 {
					old := sheet.Rules[0]
					sheet.Rules[0] = nr
					if !r.NoteRulesChanged(sheet, []css.Rule{old, nr}) {
						doc.BumpVersion()
						r.Invalidate()
					}
					desc = "CSSOM rule edit"
				}
			case 14:
				if movable {
					el := doc.CreateElement(tags[rng.Intn(len(tags))])
					el.SetAttribute("class", classes[rng.Intn(len(classes))]+" "+classes[rng.Intn(len(classes))])
					target.AppendChild(el)
					desc = "append to " + target.LocalName
				}
			}
			if structural {
				// incremental invalidation does not track sibling-index()
				// (css/TODO.md): a full flush, which reuses the kept
				// styles through the cache, must recompute those
				r.InvalidateStyles()
			}
			compareMPC(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r, sizes, &ratio)
			if t.Failed() {
				return
			}
		}
		h, _ := r.Engine.MatchCacheStats()
		hits += h
	}
	if hits == 0 && os.Getenv("STYLE_NO_MPC") == "" {
		t.Error("the matched-properties cache never hit")
	}
}

// Equal restyles reuse the element's old style object without computing
// a new one; changed inputs do not.
func TestMatchCacheReuse(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>p { margin: 1px } .on .t { color: rgb(1,2,3) } .s { margin-left: calc(sibling-index() * 1px) }</style><body><div id=d>`)
	for i := 0; i < 50; i++ {
		sb.WriteString(`<p class=x>a <b>b</b></p>`)
	}
	sb.WriteString(`<p class=t id=t>t</p><p class=s id=s>s</p></div></body>`)
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	ptrs := map[*dom.Node]*css.ComputedStyle{}
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			ptrs[n] = r.Style(n)
		}
		return true
	})
	h0, m0 := r.Engine.MatchCacheStats()
	r.InvalidateStyles()
	styleAll(doc, r)
	h1, m1 := r.Engine.MatchCacheStats()
	if h1-h0 < uint64(len(ptrs))-2 || m1-m0 > 1 {
		t.Errorf("full flush: %d hits, %d misses for %d elements (want all but the sibling-index() one)", h1-h0, m1-m0, len(ptrs))
	}
	for n, cs := range ptrs {
		if r.Style(n) != cs {
			t.Errorf("full flush: <%s id=%s> got a new style pointer", n.LocalName, n.ID())
		}
	}
	// a class change that matches a new rule computes a new style
	doc.GetElementByID("d").SetAttribute("class", "on")
	if c := r.Style(doc.GetElementByID("t")).Color; c != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf(".on .t: color %v", c)
	}
	// a full flush after it reuses again
	r.InvalidateStyles()
	styleAll(doc, r)
	if c := r.Style(doc.GetElementByID("t")).Color; c != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf(".on .t after a flush: color %v", c)
	}
	compareAll(t, "after", doc, r)
}

// Animated styles (the Override hook returns a copy) are never handed back
// by the cache: the copy names another style.
func TestMatchCacheOverrideCopy(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>p { margin: 1px }</style><body><p id=p>x</p></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	p := doc.GetElementByID("p")
	animate := true
	r.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
		if n == p && animate {
			c := cs.Clone()
			c.Opacity = 0.5
			return c
		}
		return cs
	}
	if o := r.Style(p).Opacity; o != 0.5 {
		t.Fatalf("animated opacity %v", o)
	}
	animate = false
	r.InvalidateStyles()
	if o := r.Style(p).Opacity; o != 1 {
		t.Errorf("opacity after the animation %v, want 1", o)
	}
	animate = true
	r.InvalidateStyles()
	if o := r.Style(p).Opacity; o != 0.5 {
		t.Errorf("opacity with the animation again %v, want 0.5", o)
	}
}

// Styles of elements removed by a change no record describes are not kept
// (the kept map would keep the detached subtree alive).
func TestPrevDropsDetached(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><body><div id=d><p id=p><b>x</b></p></div></body>`, html.ParseOptions{})
	r := NewResolver(doc) // untracked: every change is a full flush
	styleAll(doc, r)
	p := doc.GetElementByID("p")
	p.Remove()
	styleAll(doc, r)
	for i := range r.prev {
		for n := range r.prev[i] {
			if !n.IsConnected() {
				t.Errorf("prev[%d] keeps the detached <%s>", i, n.LocalName)
			}
		}
	}
}

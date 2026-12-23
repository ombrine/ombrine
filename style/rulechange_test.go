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

// Rule-level invalidation (rulechange.go): CSSOM rule insertions and
// removals and whole-sheet additions/removals restyle only the subjects of
// the rules involved. Random sequences of sheet edits mixed with DOM and
// state changes are compared with a fresh resolver after every step.

var rulePool = []string{
	`.a { color: rgb(1,0,0) }`,
	`.a .b { margin-left: 2px }`,
	`.b + .c { padding-left: 4px }`,
	`#i1 .e { font-weight: 700 }`,
	`[data-x] .c { margin-bottom: 7px }`,
	`.a:hover { color: rgb(9,0,0) }`,
	`.g:has(.b) { color: rgb(14,0,0) }`,
	`.f::before { content: "x"; color: rgb(21,0,0) }`,
	`.e::after { content: "y" }`,
	`.k { --v: 3px } `,
	`.k .e { margin-bottom: var(--v) }`,
	`:root { --w: 5px }`,
	`.d { margin-top: var(--w, 1px) }`,
	`div { border-top: 1px solid }`,
	`* { outline-width: 1px }`,
	`p:first-child { color: rgb(29,0,0) }`,
	`.e { font-size: 1.5em }`,
	`.c { display: inline-block }`,
	`span { display: block }`,
	`@media (min-width: 1px) { .d { color: rgb(40,0,0) } }`,
	`@media (max-width: 1px) { .d { color: rgb(41,0,0) } }`,
	`@supports (display: grid) { .b { padding-top: 3px } }`,
	`@layer { .c { color: rgb(42,0,0) } }`,
	`@layer base { .c { color: rgb(43,0,0) } }`,
	`@layer base, top;`,
	`@keyframes k { to { color: red } }`,
	`.h { animation-name: k }`,
	`.n { color: rgb(44,0,0); .e { color: rgb(45,0,0) } }`,
	`body > * { margin-right: 1px }`,
	`.a.b { color: rgb(46,0,0) !important }`,
	`@font-face { font-family: f; src: url(f.woff) }`,
	`.a * { padding-bottom: 2px }`,
	`.d > * { color: rgb(47,0,0) }`,
	`.g *::before { content: "z" }`,
	`.k > :hover { margin-left: 4px }`,
	`.c *:focus { outline-style: solid }`,
	`@keyframes k { from { margin-top: 3px } }`,
}

func TestRuleChangeRandom(t *testing.T) {
	tags := []string{"div", "span", "p", "section", "em"}
	classes := []string{"a", "b", "c", "d", "e", "f", "g", "h", "k", "n"}
	seeds := int64(60)
	if s := os.Getenv("STYLE_SEEDS"); s != "" {
		fmt.Sscan(s, &seeds)
	}
	if testing.Short() {
		seeds = 15
	}
	first := int64(1)
	if s := os.Getenv("STYLE_SEED"); s != "" {
		fmt.Sscan(s, &first)
		seeds = first
	}
	incr, total := 0, 0
	for seed := first; seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		pick := func() string { return rulePool[rng.Intn(len(rulePool))] }
		var init []string
		for i := 0; i < 6; i++ {
			init = append(init, pick())
		}
		doc := html.ParseString(`<!DOCTYPE html><style id=s1>`+strings.Join(init, "\n")+`</style><body>`+
			`<div id=i1 class="a g"><p class=b>t</p><p class=c>u<span class=e>v</span></p><section class=d><em class=e>w</em></section></div>`+
			`<div class="h f k"><span class=e>x</span><span class=b>y</span><span class=c>z</span><span class=n><i class=e>q</i></span></div>`+
			`</body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		var links []*dom.Node
		linked := map[*dom.Node]*css.Stylesheet{}
		var extra []*css.Stylesheet
		var roots []*dom.Node
		adopted := map[*dom.Node][]*css.Stylesheet{}
		setup := func(ref *Resolver) {
			ref.shadowText = r.shadowText
			ref.adopted = map[*dom.Node][]*css.Stylesheet{}
			for root, l := range adopted {
				ref.adopted[root] = l
			}
			// the <style> sheets themselves (with their CSSOM edits),
			// not sheets parsed afresh from the elements' text
			for n, e := range r.styleCache {
				ref.styleCache[n] = e
			}
			for _, l := range links {
				ref.SetLinkedSheet(l, linked[l])
			}
			ref.extra = extra // (SetExtraSheets bumps Doc.Version)
		}
		// cssom applies a rule-list edit the way webapi does
		cssom := func(sheet *css.Stylesheet, rules ...css.Rule) bool {
			if r.NoteRulesChanged(sheet, rules) {
				return true
			}
			doc.BumpVersion()
			r.Invalidate()
			return false
		}
		sheets := func() []*css.Stylesheet {
			var out []*css.Stylesheet
			for _, s := range r.Sheets() {
				if s != nil {
					out = append(out, s)
				}
			}
			for _, root := range roots {
				if root.IsConnected() {
					out = append(out, r.ScopeSheets(root)...)
				}
			}
			return out
		}
		for step := 0; step < 60; step++ {
			styleAll(doc, r)
			for _, p := range []css.PseudoElement{css.PseudoBefore, css.PseudoAfter} {
				doc.Walk(func(n *dom.Node) bool {
					if n.Type == dom.ElementNode {
						r.PseudoBox(n, p)
					}
					return true
				})
			}
			var all []*dom.Node
			doc.Body().Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					all = append(all, n)
				}
				return true
			})
			target := all[rng.Intn(len(all))]
			desc := ""
			before := r.Doc.UnrecordedVersion()
			switch rng.Intn(16) {
			case 0, 1, 2: // insertRule
				ss := sheets()
				if len(ss) == 0 {
					break
				}
				s := ss[rng.Intn(len(ss))]
				src := pick()
				nr, ok := css.ParseRule(src, s)
				if !ok {
					break
				}
				i := rng.Intn(len(s.Rules) + 1)
				s.Rules = append(s.Rules, nil)
				copy(s.Rules[i+1:], s.Rules[i:])
				s.Rules[i] = nr
				desc = fmt.Sprintf("insertRule(%q, %d)", src, i)
				if cssom(s, nr) {
					incr++
				}
				total++
			case 3, 4: // deleteRule
				ss := sheets()
				if len(ss) == 0 {
					break
				}
				s := ss[rng.Intn(len(ss))]
				if len(s.Rules) == 0 {
					break
				}
				i := rng.Intn(len(s.Rules))
				old := s.Rules[i]
				s.Rules = append(s.Rules[:i], s.Rules[i+1:]...)
				desc = fmt.Sprintf("deleteRule(%d) %s", i, old.CSSText())
				if cssom(s, old) {
					incr++
				}
				total++
			case 5: // insertRule into a group rule
				ss := sheets()
				if len(ss) == 0 {
					break
				}
				s := ss[rng.Intn(len(ss))]
				for _, x := range s.Rules {
					if m, ok := x.(*css.MediaRule); ok {
						nr, ok := css.ParseRule(`.b { padding-right: 9px }`, s)
						if ok {
							m.Rules = append(m.Rules, nr)
							desc = "insertRule into @media"
							cssom(s, nr)
						}
						break
					}
				}
			case 6: // add a <style>
				st := doc.CreateElement("style")
				st.SetTextContent(pick() + "\n" + pick())
				if rng.Intn(3) == 0 {
					st.SetAttribute("media", "(max-width: 1px)")
				}
				head := doc.Head()
				if rng.Intn(2) == 0 {
					head.AppendChild(st)
				} else {
					doc.Body().AppendChild(st)
				}
				desc = "add <style> " + st.TextContent()
			case 7: // remove or edit a <style>
				nodes := StyleSheetNodes(doc)
				var st []*dom.Node
				for _, n := range nodes {
					if n.LocalName == "style" {
						st = append(st, n)
					}
				}
				if len(st) == 0 {
					break
				}
				n := st[rng.Intn(len(st))]
				switch rng.Intn(3) {
				case 0:
					n.Remove()
					desc = "remove <style>"
				case 1:
					n.SetTextContent(pick())
					desc = "set <style> text " + n.TextContent()
				default:
					if _, ok := n.GetAttribute("media"); ok {
						n.RemoveAttribute("media")
					} else {
						n.SetAttribute("media", "(max-width: 1px)")
					}
					desc = "toggle <style> media"
				}
			case 8: // a <link> sheet arrives or goes away
				if len(links) > 0 && rng.Intn(2) == 0 {
					l := links[rng.Intn(len(links))]
					if rng.Intn(2) == 0 {
						linked[l] = nil
						r.SetLinkedSheet(l, nil)
						desc = "link sheet dropped"
					} else if s := linked[l]; s != nil {
						if s.Media == nil {
							s.Media = css.ParseMediaQueryList("(max-width: 1px)")
						} else {
							s.Media = nil
						}
						r.SetLinkedSheet(l, s)
						desc = "link media changed"
					}
					break
				}
				l := doc.CreateElement("link")
				l.SetAttribute("rel", "stylesheet")
				doc.Head().AppendChild(l)
				s := css.ParseStylesheet(pick()+"\n"+pick(), "", css.OriginAuthor)
				links = append(links, l)
				linked[l] = s
				r.SetLinkedSheet(l, s)
				desc = "link sheet loaded"
			case 9: // adopted (extra) sheets
				if len(extra) > 0 && rng.Intn(2) == 0 {
					extra = extra[:len(extra)-1]
				} else {
					extra = append(extra, css.ParseStylesheet(pick(), "", css.OriginAuthor))
				}
				r.SetExtraSheets(append([]*css.Stylesheet(nil), extra...))
				desc = "adopted sheets"
			case 10: // class
				c := classes[rng.Intn(len(classes))]
				target.TokenList("class").Toggle(c, nil)
				desc = "toggle ." + c
			case 11: // hover
				doc.SetHover(target)
				desc = "hover"
			case 12: // append
				el := doc.CreateElement(tags[rng.Intn(len(tags))])
				el.SetAttribute("class", classes[rng.Intn(len(classes))])
				target.AppendChild(el)
				desc = "append"
			case 13: // remove
				if target != doc.Body() {
					target.Remove()
					desc = "remove"
				}
			case 14: // a shadow tree with its own sheet
				if len(roots) < 3 && (target.LocalName == "div" || target.LocalName == "section") && target.ShadowRoot() == nil {
					sr, err := target.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
					if err != nil {
						break
					}
					st := doc.CreateElement("style")
					st.SetTextContent(":host { color: rgb(50,0,0) } .e { margin-left: 3px } " + pick())
					sr.AppendChild(st)
					in := doc.CreateElement("span")
					in.SetAttribute("class", "e b")
					sr.AppendChild(in)
					roots = append(roots, sr)
					desc = "attach shadow"
				}
			case 15: // shadow sheets change
				if len(roots) == 0 {
					break
				}
				root := roots[rng.Intn(len(roots))]
				switch rng.Intn(3) {
				case 0:
					st := doc.CreateElement("style")
					st.SetTextContent(pick())
					root.AppendChild(st)
					desc = "shadow: add <style> " + st.TextContent()
				case 1:
					for c := root.FirstChild; c != nil; c = c.NextSibling {
						if c.LocalName == "style" {
							c.Remove()
							desc = "shadow: remove <style>"
							break
						}
					}
				default:
					if len(adopted[root]) > 0 && rng.Intn(2) == 0 {
						delete(adopted, root)
					} else {
						adopted[root] = append(adopted[root], css.ParseStylesheet(pick(), "", css.OriginAuthor))
					}
					r.SetAdoptedSheets(root, append([]*css.Stylesheet(nil), adopted[root]...))
					desc = "shadow: adopted sheets"
				}
			}
			_ = before
			compareWith(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r, setup)
			if t.Failed() {
				return
			}
		}
	}
	if total > 20 && incr*4 < total {
		t.Errorf("only %d of %d rule edits were incremental", incr, total)
	}
}

// compareWith is compareAll with a reference resolver configured by setup.
func compareWith(t *testing.T, step string, doc *dom.Document, inc *Resolver, setup func(*Resolver)) {
	t.Helper()
	ref := NewResolver(doc)
	setup(ref)
	bad := 0
	doc.WalkShadowIncluding(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode || bad > 3 {
			return bad <= 3
		}
		a, b := inc.Style(n), ref.Style(n)
		if d := css.DiffStyles(a, b); d != 0 {
			t.Errorf("%s: <%s id=%s class=%q> style differs (%b): %s",
				step, n.LocalName, n.ID(), n.ClassName(), d, fieldDiff(a, b))
			bad++
			return true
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

// Inserting a rule whose subjects are not in the document restyles
// nothing and keeps every style pointer; a rule for one element restyles
// only that element.
func TestRuleChangeScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>p { margin: 1px }</style><body>`)
	for i := 0; i < 300; i++ {
		if i == 100 {
			b.WriteString(`<p class=t>t</p>`)
		} else {
			b.WriteString(`<p>x</p>`)
		}
	}
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	doc.Body().SetAttribute("data-t", "") // the resolver now follows the records
	styleAll(doc, r)
	sheet := r.Sheets()[0]
	snap := func() map[*dom.Node]*css.ComputedStyle {
		m := map[*dom.Node]*css.ComputedStyle{}
		for n, cs := range r.cache {
			m[n] = cs
		}
		return m
	}
	insert := func(src string) {
		t.Helper()
		nr, ok := css.ParseRule(src, sheet)
		if !ok {
			t.Fatal("parse", src)
		}
		sheet.Rules = append(sheet.Rules, nr)
		if !r.NoteRulesChanged(sheet, []css.Rule{nr}) {
			t.Fatalf("%s: not incremental", src)
		}
	}
	before := snap()
	lg, pg := r.Settle()
	insert(`.absent { color: red }`)
	styleAll(doc, r)
	for n, cs := range r.cache {
		if before[n] != cs {
			t.Fatalf("%s restyled by a rule for an absent class", n.LocalName)
		}
	}
	if l, p := r.Settle(); l != lg || p != pg {
		t.Errorf("generations moved: %d/%d -> %d/%d", lg, pg, l, p)
	}
	insert(`.t { color: rgb(1,2,3) }`)
	styleAll(doc, r)
	changed := 0
	for n, cs := range r.cache {
		if before[n] != cs {
			changed++
			if n.ClassName() != "t" {
				t.Errorf("unexpected restyle of <%s class=%q>", n.LocalName, n.ClassName())
			}
		}
	}
	if changed != 1 {
		t.Errorf("%d styles changed, want 1", changed)
	}
	if l, _ := r.Settle(); l != lg {
		t.Errorf("a color change reported a layout change")
	}
	if len(r.PaintChanges()) != 1 {
		t.Errorf("paint changes %v", r.PaintChanges())
	}
	// a layer statement can reorder existing rules: full path
	nr, _ := css.ParseRule(`@layer x, y;`, sheet)
	if r.NoteRulesChanged(sheet, []css.Rule{nr}) {
		t.Error("@layer statement taken incrementally")
	}
}

// Adding a <style> element restyles only what its rules reach.
func TestStyleElementAddScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>p { margin: 1px }</style><body>`)
	for i := 0; i < 300; i++ {
		b.WriteString(`<p>x</p>`)
	}
	b.WriteString(`<div class=t>t</div>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	before := map[*dom.Node]*css.ComputedStyle{}
	for n, cs := range r.cache {
		before[n] = cs
	}
	st := doc.CreateElement("style")
	st.SetTextContent(`.t { color: rgb(1,2,3) } .nothing { color: blue }`)
	doc.Head().AppendChild(st)
	styleAll(doc, r)
	for n, cs := range r.cache {
		if before[n] != cs && n.ClassName() != "t" && n != st {
			t.Errorf("unexpected restyle of <%s>", n.LocalName)
		}
	}
	if r.Style(doc.Body().LastChild).Color == (css.Color{}) {
		t.Error("no style")
	}
}

package style

import (
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

// Invalidation sets (css.RuleFeatureSet): class, id, attribute and state
// changes restyle only what their features reach; :has() anchors are
// found by walking ancestors and siblings. Every path is checked against
// a fresh resolver after random mutation sequences.

// fieldDiff lists the exported fields that differ between two styles.
func fieldDiff(a, b *css.ComputedStyle) string {
	var out []string
	for _, pair := range [][2]reflect.Value{
		{reflect.ValueOf(a.InheritedStyle), reflect.ValueOf(b.InheritedStyle)},
		{reflect.ValueOf(a.ResetStyle), reflect.ValueOf(b.ResetStyle)},
	} {
		for i := 0; i < pair[0].NumField(); i++ {
			f := pair[0].Type().Field(i)
			if !f.IsExported() {
				continue
			}
			x, y := pair[0].Field(i).Interface(), pair[1].Field(i).Interface()
			if !reflect.DeepEqual(x, y) {
				out = append(out, fmt.Sprintf("%s: %v / %v", f.Name, x, y))
			}
		}
	}
	return strings.Join(out, "; ")
}

func newFullyTracked(doc *dom.Document) *Resolver {
	r := NewResolver(doc)
	doc.AddObserver(r.NoteMutation)
	doc.AddStateObserver(r.NoteState)
	return r
}

// compareAll compares every element's full computed style (and its
// ::before/::after styles) with a fresh resolver's.
func compareAll(t *testing.T, step string, doc *dom.Document, inc *Resolver) {
	t.Helper()
	ref := NewResolver(doc)
	bad := 0
	doc.WalkShadowIncluding(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if bad > 3 {
			return false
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

const setsCSS = `
.a { color: rgb(1,0,0) }
.a .b { margin-left: 2px }
.a > .c { margin-right: 3px }
.b + .c { padding-left: 4px }
.b ~ .d { padding-right: 5px }
.c + .d .e { border-left: 1px solid }
#i1 .b { font-weight: 700 }
#i2 + * { margin-top: 6px }
[data-x] .c { margin-bottom: 7px }
[data-x=on] { color: rgb(8,0,0) }
[title] > * { opacity: .5 }
.a:hover { color: rgb(9,0,0) }
.d:hover .e { background-color: rgb(10,0,0) }
.b:hover + .c { color: rgb(11,0,0) }
:focus { outline: 2px solid }
.f:focus-within { margin-left: 12px }
.e:active ~ .b { color: rgb(13,0,0) }
:focus-visible { text-decoration-line: underline }
.g:has(.b) { color: rgb(14,0,0) }
.g:has(> .c) .e { margin-right: 15px }
.d:has(+ .e) { padding-top: 16px }
section:has(:hover) { background-color: rgb(17,0,0) }
.h:has(.e:first-child) { padding-bottom: 18px }
:is(.a .d, .g) .f { margin-top: 19px }
.c:not(.a .c) { border-right: 2px solid }
.d { & .b { padding-left: 20px } }
.f::before { content: "x"; color: rgb(21,0,0) }
.a .f:hover::after { content: "y" }
.e { border-left-style: inherit; font-size: 1.5em }
.b { display: flex }
.k { --v: 3px }
.k .e { margin-bottom: var(--v) }
:root.on .e { color: rgb(22,0,0) }
:target { margin-left: 23px }
.g:target-within .c { color: rgb(24,0,0) }
:target + .d { padding-left: 25px }
span:last-child { color: rgb(26,0,0) }
.b:nth-last-child(2) { margin-top: 27px }
p:nth-child(odd) .e { padding-left: 28px }
.c:first-child { color: rgb(29,0,0) }
div:last-of-type > .e { border-top: 1px solid }
.d:only-child { color: rgb(30,0,0) }
em:first-of-type { margin-right: 31px }
:nth-last-of-type(2) .b { color: rgb(32,0,0) }
.g:only-of-type { padding-right: 33px }
:is(.a, .k):last-child span { margin-left: 34px }
.d { &:nth-child(2) { color: rgb(35,0,0) } }
`

func TestInvalidationSetsRandom(t *testing.T) {
	tags := []string{"div", "span", "p", "section", "em"}
	classes := []string{"a", "b", "c", "d", "e", "f", "g", "h", "k"}
	seeds := int64(40)
	if s := os.Getenv("STYLE_SEEDS"); s != "" {
		fmt.Sscan(s, &seeds)
	}
	if testing.Short() {
		seeds = 10
	}
	first := int64(1)
	if s := os.Getenv("STYLE_SEED"); s != "" {
		fmt.Sscan(s, &first)
		seeds = first
	}
	for seed := first; seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		sheet := setsCSS
		if seed%3 != 0 {
			// a random subset of the rules: other feature combinations
			// (no sibling combinators, no :has(), ...)
			var kept []string
			for _, l := range strings.Split(setsCSS, "\n") {
				if rng.Intn(5) < 3 {
					kept = append(kept, l)
				}
			}
			sheet = strings.Join(kept, "\n")
		}
		doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body>`+
			`<div id=i1 class="a g"><p class=b>t</p><p class=c>u<span class=e>v</span></p><section class=d><em class=e>w</em></section></div>`+
			`<div class="h f" tabindex=0><span class=e>x</span><span class=b>y</span><span class=c>z</span><span class=d>q</span></div>`+
			`</body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		var all []*dom.Node
		for step := 0; step < 80; step++ {
			styleAll(doc, r)
			for _, p := range []css.PseudoElement{css.PseudoBefore, css.PseudoAfter} {
				doc.Walk(func(n *dom.Node) bool {
					if n.Type == dom.ElementNode {
						r.PseudoBox(n, p)
					}
					return true
				})
			}
			all = all[:0]
			doc.DocumentElement().Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					all = append(all, n)
				}
				return true
			})
			target := all[rng.Intn(len(all))]
			body := doc.Body()
			desc := ""
			switch rng.Intn(16) {
			case 0: // toggle one class
				c := classes[rng.Intn(len(classes))]
				l := target.TokenList("class")
				if l.Contains(c) {
					l.Remove(c)
				} else {
					l.Add(c)
				}
				desc = "toggle ." + c + " on " + target.LocalName
			case 1: // replace the class attribute
				v := classes[rng.Intn(len(classes))] + " " + classes[rng.Intn(len(classes))]
				target.SetAttribute("class", v)
				desc = "class=" + v + " on " + target.LocalName
			case 2: // id
				ids := []string{"i1", "i2", ""}
				id := ids[rng.Intn(len(ids))]
				if id == "" {
					target.RemoveAttribute("id")
				} else {
					target.SetAttribute("id", id)
				}
				desc = "id=" + id + " on " + target.LocalName
			case 3: // attributes
				switch rng.Intn(4) {
				case 0:
					target.SetAttribute("data-x", []string{"on", "off"}[rng.Intn(2)])
				case 1:
					target.RemoveAttribute("data-x")
				case 2:
					target.SetAttribute("title", "t")
				default:
					target.SetAttribute("style", fmt.Sprintf("margin-left:%dpx", rng.Intn(3)))
				}
				desc = "attr on " + target.LocalName
			case 4: // hover
				if rng.Intn(4) == 0 {
					doc.SetHover(nil)
				} else {
					doc.SetHover(target)
				}
				desc = "hover " + target.LocalName
			case 5: // focus
				if rng.Intn(4) == 0 {
					doc.SetFocus(nil, false)
				} else {
					doc.SetFocus(target, rng.Intn(2) == 0)
				}
				desc = "focus " + target.LocalName
			case 6: // active
				if rng.Intn(3) == 0 {
					doc.SetActive(nil)
				} else {
					doc.SetActive(target)
				}
				desc = "active " + target.LocalName
			case 7: // append
				if target == doc.DocumentElement() {
					target = body
				}
				el := doc.CreateElement(tags[rng.Intn(len(tags))])
				el.SetAttribute("class", classes[rng.Intn(len(classes))])
				target.AppendChild(el)
				desc = "append to " + target.LocalName
			case 8: // insert before
				if target.Parent != nil && target != body && target != doc.DocumentElement() && target.Parent.Type == dom.ElementNode && target.Parent != doc.DocumentElement() {
					el := doc.CreateElement(tags[rng.Intn(len(tags))])
					el.SetAttribute("class", classes[rng.Intn(len(classes))])
					target.Parent.InsertBefore(el, target)
					desc = "insert before " + target.LocalName
				}
			case 9: // remove
				if target != body && target != doc.DocumentElement() && target.LocalName != "head" && target.LocalName != "style" {
					target.Remove()
					desc = "remove " + target.LocalName
				}
			case 10: // root class (":root.on .e")
				doc.DocumentElement().TokenList("class").Toggle("on", nil)
				desc = "toggle root .on"
			case 12: // :target
				if rng.Intn(3) == 0 {
					doc.SetTarget(nil)
				} else {
					doc.SetTarget(target)
				}
				desc = "target " + target.LocalName
			case 13: // replaceChildren (several version bumps, records)
				if target != doc.DocumentElement() && target.LocalName != "head" && target.LocalName != "style" {
					a := doc.CreateElement(tags[rng.Intn(len(tags))])
					a.SetAttribute("class", classes[rng.Intn(len(classes))])
					b := doc.CreateElement(tags[rng.Intn(len(tags))])
					b.SetAttribute("class", classes[rng.Intn(len(classes))])
					if err := target.ReplaceChildren(a, b); err == nil {
						desc = "replaceChildren of " + target.LocalName
					}
				}
			case 14: // textContent
				if target != body && target != doc.DocumentElement() && target.LocalName != "head" && target.LocalName != "style" && target.LocalName != "html" {
					target.SetTextContent("t")
					desc = "textContent of " + target.LocalName
				}
			case 15: // an unrecorded change (falls back to a full flush)
				target.SetAttribute("data-x", "on")
				doc.BumpVersion()
				desc = "BumpVersion"
			case 11: // move
				if target != body && target != doc.DocumentElement() && target.LocalName != "head" && target.LocalName != "style" {
					dst := all[rng.Intn(len(all))]
					if dst != doc.DocumentElement() && !target.IsInclusiveAncestorOf(dst) && dst.LocalName != "head" && dst.LocalName != "style" {
						dst.AppendChild(target)
						desc = "move " + target.LocalName + " to " + dst.LocalName
					}
				}
			}
			compareAll(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r)
			if t.Failed() {
				return
			}
		}
	}
}

// A class toggle on <body> restyles only the elements the selectors
// reach; the rest keep their (pointer-identical) styles.
func TestClassToggleScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>.on .t { color: rgb(1,2,3) } p { margin: 1px }</style><body>`)
	for i := 0; i < 200; i++ {
		if i%50 == 0 {
			b.WriteString(`<p class=t>t</p>`)
		} else {
			b.WriteString(`<p>x</p>`)
		}
	}
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	before := map[*dom.Node]*css.ComputedStyle{}
	for n, cs := range r.cache {
		before[n] = cs
	}
	lg, _ := r.Settle()
	doc.Body().SetAttribute("class", "on")
	styleAll(doc, r)
	changed := 0
	for n, cs := range r.cache {
		if before[n] != cs {
			changed++
			if !n.HasClass("t") {
				t.Errorf("<%s class=%q> restyled", n.LocalName, n.ClassName())
			}
		}
	}
	if changed != 4 {
		t.Errorf("%d styles changed, want the 4 .t elements", changed)
	}
	if lg2, _ := r.Settle(); lg2 == lg {
		t.Errorf("attribute change did not bump the layout generation")
	}
	compareAll(t, "toggle", doc, r)
}

// Hovering an element no :hover rule reaches changes no style and keeps
// both generations; a paint-only :hover change bumps only the paint
// generation and lists the element.
func TestHoverPaintOnly(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>a:hover { color: rgb(200,0,0) } .big:hover { width: 50px }</style>`+
		`<body><p id=p>text <a id=a href=#>link</a> <span id=s class=big>s</span></p></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	lg, pg := r.Settle()
	doc.SetHover(doc.GetElementByID("p"))
	if l, p := r.Settle(); l != lg || p != pg {
		t.Errorf("hover without rules: gens %d,%d -> %d,%d", lg, pg, l, p)
	}
	a := doc.GetElementByID("a")
	doc.SetHover(a)
	l, p := r.Settle()
	if l != lg {
		t.Errorf("paint-only hover bumped the layout generation")
	}
	if p == pg {
		t.Errorf("paint-only hover did not bump the paint generation")
	}
	if ch := r.PaintChanges(); len(ch) != 1 || ch[0] != a {
		t.Errorf("PaintChanges = %v, want [a]", ch)
	}
	if c := r.Style(a).Color; c != (css.Color{R: 200, A: 255}) {
		t.Errorf("hover color not applied: %v", c)
	}
	doc.SetHover(doc.GetElementByID("s"))
	if l2, _ := r.Settle(); l2 == l {
		t.Errorf("width change on hover did not bump the layout generation")
	}
	compareAll(t, "hover", doc, r)
}

// One unmatched :has() rule must not make every mutation flush the
// whole cache.
func TestHasRuleScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>.menu:has(.open) { color: red } p { margin: 1px }</style><body><div id=c>`)
	for i := 0; i < 300; i++ {
		b.WriteString(`<p>x</p>`)
	}
	b.WriteString(`</div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	first := doc.GetElementByID("c").FirstChild
	before := r.Style(first)
	ps := doc.GetElementByID("c").Children()
	ps[150].SetAttribute("style", "margin-left: 3px")
	ps[151].SetAttribute("class", "open")
	doc.GetElementByID("c").AppendChild(doc.CreateElement("p"))
	if r.Style(first) != before {
		t.Errorf("mutations with an unrelated :has() rule flushed the cache")
	}
	compareAll(t, "has", doc, r)
}

func TestHasInvalidationCases(t *testing.T) {
	cases := []struct {
		name, css, body string
		mut             func(doc *dom.Document)
	}{
		{"descendant class", `.x:has(.k){color:rgb(7,7,7)}`, `<div class=x id=d><p><span id=s></span></p></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("class", "k") }},
		{"child insert", `.x:has(> img){color:rgb(7,7,7)}`, `<div class=x id=d><p id=s></p></div>`,
			func(doc *dom.Document) { doc.GetElementByID("d").AppendChild(doc.CreateElement("img")) }},
		{"child remove", `.x:has(> p){color:rgb(7,7,7)}`, `<div class=x id=d><p id=s></p></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").Remove() }},
		{"sibling", `.x:has(+ .k){color:rgb(7,7,7)}`, `<div class=x id=d></div><div id=s></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("class", "k") }},
		{"sibling descendant", `.x:has(~ div .k){color:rgb(7,7,7)}`, `<div class=x id=d></div><p></p><div><b id=s></b></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("class", "k") }},
		{"anchor in ancestor position", `.x:has(.k) .y{color:rgb(7,7,7)}`, `<div class=x><span id=s></span><b class=y id=d></b></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("class", "k") }},
		{"hover inside", `.x:has(.k:hover){color:rgb(7,7,7)}`, `<div class=x id=d><span class=k id=s></span></div>`,
			func(doc *dom.Document) { doc.SetHover(doc.GetElementByID("s")) }},
		{"structural inside", `.x:has(span:empty){color:rgb(7,7,7)}`, `<div class=x id=d><span id=s>t</span></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").FirstChild.Remove() }},
		{"text inside", `.x:has(span:empty){color:rgb(7,7,7)}`, `<div class=x id=d><span id=s>t</span></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").FirstChild.SetData("") }},
		{"attribute", `.x:has([data-k]){color:rgb(7,7,7)}`, `<div class=x id=d><span id=s></span></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("data-k", "") }},
		{"not", `.x:not(:has(.k)){color:rgb(7,7,7)}`, `<div class=x id=d><span id=s class=k></span></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").RemoveAttribute("class") }},
		{"nested rule", `.x{&:has(.k){color:rgb(7,7,7)}}`, `<div class=x id=d><span id=s></span></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").SetAttribute("class", "k") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := html.ParseString(`<!DOCTYPE html><style>`+c.css+`</style><body>`+c.body+`</body>`, html.ParseOptions{})
			r := newFullyTracked(doc)
			styleAll(doc, r)
			before := r.Style(doc.GetElementByID("d")).Color
			c.mut(doc)
			if col := r.Style(doc.GetElementByID("d")).Color; col == before {
				t.Errorf(":has() not re-evaluated: %v", col)
			}
			compareAll(t, c.name, doc, r)
		})
	}
}

// Shadow DOM: :host(.x) and :host-context() follow host class changes;
// state changes inside the shadow tree.
func TestInvalidationSetsShadow(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>.dark x-c { color: rgb(1,1,1) }</style><body><div id=w><x-c id=h></x-c></div></body>`, html.ParseOptions{})
	h := doc.GetElementByID("h")
	sr, err := h.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	st := doc.CreateElement("style")
	st.SetTextContent(`:host(.on) p { color: rgb(2,2,2) } :host-context(.dark) b { color: rgb(3,3,3) } p:hover { color: rgb(4,4,4) } .q + b { margin-left: 5px }`)
	sr.AppendChild(st)
	p := doc.CreateElement("p")
	sr.AppendChild(p)
	bb := doc.CreateElement("b")
	sr.AppendChild(bb)
	r := newFullyTracked(doc)
	steps := []func(){
		func() { h.SetAttribute("class", "on") },
		func() { doc.GetElementByID("w").SetAttribute("class", "dark") },
		func() { doc.SetHover(p) },
		func() { p.SetAttribute("class", "q") },
		func() { h.RemoveAttribute("class") },
		func() { doc.SetHover(nil) },
	}
	for i, f := range steps {
		styleAll(doc, r)
		r.Style(p)
		r.Style(bb)
		f()
		compareAll(t, fmt.Sprintf("shadow step %d", i), doc, r)
	}
}

// Body class toggle with N=5k elements (news sites: a class on <body>
// that only a few selectors use).
//
//	go test ./style -run '^$' -bench 'ClassToggleBody|HoverToggle'
func BenchmarkClassToggleBody(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>p{margin:1em} .on .t{color:red} .x span{color:blue} .menu:has(.open){color:green} li:hover{color:red} a:hover span{text-decoration:underline}</style><body>`)
	for i := 0; i < 5000; i++ {
		if i%500 == 0 {
			sb.WriteString(`<p class=t>t</p>`)
		} else {
			sb.WriteString(`<p>text <span>s</span></p>`)
		}
	}
	sb.WriteString("</body>")
	for _, mode := range []string{"untracked", "tracked"} {
		b.Run(mode, func(b *testing.B) {
			doc := html.ParseString(sb.String(), html.ParseOptions{})
			r := NewResolver(doc)
			if mode == "tracked" {
				doc.AddObserver(r.NoteMutation)
				doc.AddStateObserver(r.NoteState)
			}
			styleAll(doc, r)
			body := doc.Body()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				body.TokenList("class").Toggle("on", nil)
				styleAll(doc, r)
			}
		})
	}
}

// Hover on/off over a 5k-element page with a few :hover rules.
func BenchmarkHoverToggle(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>p{margin:1em} li:hover{color:red} a:hover span{text-decoration:underline} .card:hover .t{color:blue}</style><body>`)
	for i := 0; i < 5000; i++ {
		sb.WriteString(`<p class=card>text <a href=#><span id=s` + fmt.Sprint(i) + `>s</span></a></p>`)
	}
	sb.WriteString("</body>")
	for _, mode := range []string{"untracked", "tracked"} {
		b.Run(mode, func(b *testing.B) {
			doc := html.ParseString(sb.String(), html.ParseOptions{})
			r := NewResolver(doc)
			if mode == "tracked" {
				doc.AddObserver(r.NoteMutation)
				doc.AddStateObserver(r.NoteState)
			}
			styleAll(doc, r)
			target := doc.GetElementByID("s2500")
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%2 == 0 {
					doc.SetHover(target)
				} else {
					doc.SetHover(nil)
				}
				styleAll(doc, r)
			}
		})
	}
}

// Feature sets are cached per sheet; CSSOM-style edits (rules inserted,
// replaced or removed in place, then BumpVersion + Invalidate, as
// webapi does) must be picked up. (A fresh resolver would re-parse the
// unchanged <style> text, so the expected values are checked directly.)
func TestFeatureCacheCSSOMEdit(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style id=s>p { margin: 1px }</style><body><div id=d><p id=p>x</p></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	sheet := r.Sheets()[0]
	edit := func(f func()) {
		f()
		doc.BumpVersion()
		r.Invalidate()
		styleAll(doc, r)
	}
	rule, ok := css.ParseRule(`.on p { color: rgb(1,2,3) }`, sheet)
	if !ok {
		t.Fatal("ParseRule")
	}
	edit(func() { sheet.Rules = append(sheet.Rules, rule) })
	doc.GetElementByID("d").SetAttribute("class", "on")
	if c := r.Style(doc.GetElementByID("p")).Color; c != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf("inserted rule not applied after a class change: %v", c)
	}
	rule2, _ := css.ParseRule(`.off + p, .two p { color: rgb(4,5,6) }`, sheet)
	edit(func() { sheet.Rules[len(sheet.Rules)-1] = rule2 })
	doc.GetElementByID("d").SetAttribute("class", "two")
	if c := r.Style(doc.GetElementByID("p")).Color; c != (css.Color{R: 4, G: 5, B: 6, A: 255}) {
		t.Errorf("replaced rule not applied after a class change: %v", c)
	}
}

// Changes no mutation record describes (checkedness, shadow attachment,
// BumpVersion) must still reach the cache (dom.UnrecordedVersion).
func TestUnrecordedChanges(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>input:checked + p { color: rgb(1,2,3) } p { margin: 1px } #h { color: rgb(9,9,9) }</style><body><input type=checkbox><p id=p>x</p><div id=h><span>y</span></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	in := doc.Body().FirstChild
	for in.Type != dom.ElementNode {
		in = in.NextSibling
	}
	in.SetChecked(true)
	compareAll(t, "checked", doc, r)
	if c := r.Style(doc.GetElementByID("p")).Color; c != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf(":checked not applied: %v", c)
	}
	in.SetChecked(false)
	compareAll(t, "unchecked", doc, r)
	if _, err := doc.GetElementByID("h").AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen}); err != nil {
		t.Fatal(err)
	}
	compareAll(t, "attachShadow", doc, r)
}

// A container size change drops only the styles below that container;
// the result matches a fresh resolver given the same sizes.
func TestContainerSizesScoped(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>
.c { container-type: inline-size }
p { color: rgb(0,0,1) }
@container (min-width: 300px) { p { color: rgb(9,0,0) } .c::before { content: "x" } }
.c::before { content: "y" }
</style><body><div class=c id=c1><p id=p1>a</p><div class=c id=c2><p id=p2>b</p></div></div><p id=out>c</p></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	c1, c2 := doc.GetElementByID("c1"), doc.GetElementByID("c2")
	sizes := map[*dom.Node][2]float64{c1: {200, 50}, c2: {200, 20}}
	styleAll(doc, r)
	r.SetContainerSizes(sizes)
	styleAll(doc, r)
	outBefore := r.Style(doc.GetElementByID("out"))
	for i, s := range []map[*dom.Node][2]float64{
		{c1: {400, 50}, c2: {200, 20}},
		{c1: {400, 50}, c2: {400, 20}},
		{c1: {100, 50}},
		{},
	} {
		if !r.SetContainerSizes(s) {
			t.Fatalf("step %d: change not reported", i)
		}
		styleAll(doc, r)
		ref := NewResolver(doc)
		ref.SetContainerSizes(s)
		doc.Walk(func(n *dom.Node) bool {
			if n.Type != dom.ElementNode {
				return true
			}
			if d := css.DiffStyles(r.Style(n), ref.Style(n)); d != 0 {
				t.Errorf("step %d: <%s id=%s> differs from a fresh resolver (%d)", i, n.LocalName, n.ID(), d)
			}
			for _, p := range []css.PseudoElement{css.PseudoBefore, css.PseudoAfter} {
				a, b := r.PseudoStyle(n, p), ref.PseudoStyle(n, p)
				if (a == nil) != (b == nil) || a != nil && css.DiffStyles(a, b) != 0 {
					t.Errorf("step %d: <%s id=%s> pseudo %v differs", i, n.LocalName, n.ID(), p)
				}
			}
			return true
		})
		got := r.Style(doc.GetElementByID("p2")).Color
		want := css.Color{B: 1, A: 255}
		if w, ok := s[c2]; ok && w[0] >= 300 {
			want = css.Color{R: 9, A: 255}
		}
		if got != want {
			t.Errorf("step %d: p2 color %v, want %v", i, got, want)
		}
		if r.Style(doc.GetElementByID("out")) != outBefore {
			t.Errorf("step %d: style outside the containers was recomputed", i)
		}
	}
}

// Slotted light children are flat-tree descendants of a container inside
// the shadow tree: its size change must reach them.
func TestContainerSizesSlotted(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>
p { color: rgb(0,0,1) }
@container (min-width: 300px) { p { color: rgb(9,0,0) } }
</style><body><div id=host><template shadowrootmode=open><style>.c { container-type: inline-size }</style><div class=c id=c><slot></slot></div></template><p id=p>a</p></div><p id=out>b</p></body>`, html.ParseOptions{})
	host := doc.GetElementByID("host")
	sr := host.ShadowRoot()
	if sr == nil {
		t.Skip("declarative shadow DOM not parsed")
	}
	var c *dom.Node
	sr.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.ID() == "c" {
			c = n
		}
		return c == nil
	})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	r.SetContainerSizes(map[*dom.Node][2]float64{c: {200, 10}})
	styleAll(doc, r)
	out := r.Style(doc.GetElementByID("out"))
	if !r.SetContainerSizes(map[*dom.Node][2]float64{c: {400, 10}}) {
		t.Fatal("change not reported")
	}
	if got := r.Style(doc.GetElementByID("p")).Color; got != (css.Color{R: 9, A: 255}) {
		t.Errorf("slotted <p> color %v after the container grew", got)
	}
	if r.Style(doc.GetElementByID("out")) != out {
		t.Error("style outside the container was recomputed")
	}
}

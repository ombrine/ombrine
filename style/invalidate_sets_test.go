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

// styleSeeds returns the seeds a randomized test runs: 1..def (short with
// -short), then the regression seeds (past failures) outside that range.
// STYLE_SEEDS=N runs 1..N and STYLE_SEEDS=A-B runs A..B (sweeps split
// across processes), each with the regression seeds; STYLE_SEED=N runs
// seed N alone.
func styleSeeds(def, short int64, regress ...int64) []int64 {
	if s := os.Getenv("STYLE_SEED"); s != "" {
		var one int64
		fmt.Sscan(s, &one)
		return []int64{one}
	}
	lo, hi := int64(1), def
	if testing.Short() {
		hi = short
	}
	if s := os.Getenv("STYLE_SEEDS"); s != "" {
		if _, err := fmt.Sscanf(s, "%d-%d", &lo, &hi); err != nil {
			lo = 1
			fmt.Sscan(s, &hi)
		}
	}
	var out []int64
	for seed := lo; seed <= hi; seed++ {
		out = append(out, seed)
	}
	for _, seed := range regress {
		if seed < lo || seed > hi {
			out = append(out, seed)
		}
	}
	return out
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
.h:has(.k) * { padding-right: 36px }
.f:has(> [data-x]) + .d { color: rgb(37,0,0) }
.d:has(.c:hover) .e { margin-left: 38px }
.a:has(~ .k .b) { padding-top: 39px }
:is(.a:not(:has(.c)) .e) { padding-bottom: 40px }
.d:not(:has(> .b)) span { margin-top: 41px }
:is(.g .d) .e { padding-left: 42px }
:not(.h .c) > em { margin-right: 43px }
:where(.k:not(:has(.e)) .b) { color: rgb(44,0,0) }
:is(:has(.f) .e) { border-bottom: 1px solid }
:has(> .c) .b { margin-bottom: 45px }
:is(.a, :has(.k)) :is(.b .e, .d) { padding-top: 46px }
`

func TestInvalidationSetsRandom(t *testing.T) {
	tags := []string{"div", "span", "p", "section", "em"}
	classes := []string{"a", "b", "c", "d", "e", "f", "g", "h", "k"}
	// regression seeds: 330 (an element declaring a custom property with
	// the value it inherited shares its parent's set and must not take
	// the parent's next set in place, reinherit.go)
	for _, seed := range styleSeeds(40, 10, 330) {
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

// A change concerning one :has() argument applies only that argument's
// invalidation: an unrelated :has() rule whose flip restyles whole
// subtrees (".ad:has(.slot) *") must not restyle the anchor's
// descendants when another argument's feature changes (amazon search
// results: hundreds of :has() rules in one sheet).
func TestHasRulePerArgument(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>.wrap:has(.slot) * { color: rgb(1,2,3) } .wrap:has(.focus) > .title { color: rgb(9,9,9) }</style>` +
		`<body><div class=wrap id=w><p class=title id=t>t</p><div id=c>`)
	for i := 0; i < 200; i++ {
		b.WriteString(`<p>x <b>y</b></p>`)
	}
	b.WriteString(`</div></div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	before := map[*dom.Node]*css.ComputedStyle{}
	for n, cs := range r.cache {
		before[n] = cs
	}
	doc.GetElementByID("c").Children()[100].SetAttribute("class", "focus")
	styleAll(doc, r)
	changed := 0
	for n, cs := range r.cache {
		if before[n] != cs && n.ID() != "t" && n.ID() != "w" {
			changed++
		}
	}
	if changed > 2 {
		t.Errorf("%d styles recomputed for a change concerning one :has() argument", changed)
	}
	if c := r.Style(doc.GetElementByID("t")).Color; c != (css.Color{R: 9, G: 9, B: 9, A: 255}) {
		t.Errorf("title color %v", c)
	}
	compareAll(t, "per-argument", doc, r)
	doc.GetElementByID("c").Children()[5].SetAttribute("class", "slot")
	compareAll(t, "other argument", doc, r)
}

// A :has() inside an :is()/:not() argument takes its anchors from the
// enclosing compound, and the elements it restyles from the argument's
// subject: inserting elements its argument mentions must not restyle the
// whole document (amazon: ":is(.a-container:not(:has(... > .celwidget))
// .ape-wrapper[data-slot-name=x])" made every inserted div drop every
// cached style). The groups of one :has() argument keep their anchors
// apart (".card:has(.x) :has(.x)": any element is an anchor of the
// second, whose flip restyles the anchor alone; only .card anchors
// restyle their subtrees). A featureless anchor restyles the selected
// descendants once, not once per ancestor.
func TestHasInArgumentScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>:is(.box:not(:has(div > .w)) .ad[data-s=x]) { color: rgb(1,2,3) }` +
		` :has(> .w) .ad2 { color: rgb(3,2,1) } .card:has(.w2) :has(.w2) { margin-left: 1px } p { margin: 1px }</style><body><div id=c>`)
	for i := 0; i < 300; i++ {
		b.WriteString(`<p>x <b>y</b></p>`)
	}
	b.WriteString(`</div><div class=box><span class=ad data-s=x id=ad></span></div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	before := map[*dom.Node]*css.ComputedStyle{}
	for n, cs := range r.cache {
		before[n] = cs
	}
	ps := doc.GetElementByID("c").Children()
	for _, i := range []int{10, 100, 200} {
		d := doc.CreateElement("div")
		w := doc.CreateElement("span")
		w.SetAttribute("class", "w w2")
		d.AppendChild(w)
		ps[i].AppendChild(d)
	}
	styleAll(doc, r)
	changed := 0
	for n, cs := range r.cache {
		if old, ok := before[n]; ok && old != cs {
			changed++
		}
	}
	if changed > 12 {
		t.Errorf("%d cached styles recomputed after inserting elements a nested :has() mentions", changed)
	}
	compareAll(t, "nested :has()", doc, r)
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
		{"not has in is argument", `:is(.x:not(:has(.k)) .y){color:rgb(7,7,7)}`, `<div class=x><span id=s class=k></span><b class=y id=d></b></div>`,
			func(doc *dom.Document) { doc.GetElementByID("s").RemoveAttribute("class") }},
		{"has in where argument", `:where(.x:has(> .k) > .y){color:rgb(7,7,7)}`, `<div class=x id=p><b class=y id=d></b></div>`,
			func(doc *dom.Document) {
				k := doc.CreateElement("i")
				k.SetAttribute("class", "k")
				doc.GetElementByID("p").AppendChild(k)
			}},
		{"featureless anchor", `:has(> .k) .y{color:rgb(7,7,7)}`, `<div><p id=p><b class=y id=d></b></p></div>`,
			func(doc *dom.Document) {
				k := doc.CreateElement("i")
				k.SetAttribute("class", "k")
				doc.GetElementByID("p").AppendChild(k)
			}},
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

// RestyleElements (animated values moving without a record) recomputes
// only the given elements: a paint-level change keeps the layout
// generation and the descendants' styles, a layout-level one moves it.
func TestRestyleElementsAnimated(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><body><div id=a><p id=p>x <b>y</b></p></div><div id=o>z</div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	a := doc.GetElementByID("a")
	opacity, width := 1.0, false
	r.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
		if n != a {
			return cs
		}
		out := cs.Clone()
		out.Opacity = opacity
		if width {
			out.MarginLeft = css.Length{Value: 7, Unit: css.UnitPx}
		}
		return out
	}
	doc.GetElementByID("o").SetAttribute("title", "t") // records: incremental mode
	styleAll(doc, r)
	lg, pg := r.Settle()
	p, o := r.Style(doc.GetElementByID("p")), r.Style(doc.GetElementByID("o"))
	opacity = 0.5
	r.RestyleElements([]*dom.Node{a})
	l, pp := r.Settle()
	if l != lg || pp == pg {
		t.Errorf("paint-only animated change: layout gen %d -> %d, paint gen %d -> %d", lg, l, pg, pp)
	}
	if ch := r.PaintChanges(); len(ch) != 1 || ch[0] != a {
		t.Errorf("PaintChanges = %v", ch)
	}
	if got := r.Style(a).Opacity; got != 0.5 {
		t.Errorf("opacity %v", got)
	}
	if r.Style(doc.GetElementByID("p")) != p || r.Style(doc.GetElementByID("o")) != o {
		t.Errorf("unrelated styles recomputed")
	}
	width = true
	r.RestyleElements([]*dom.Node{a})
	if l2, _ := r.Settle(); l2 == l {
		t.Errorf("layout-level animated change kept the layout generation")
	}
	if got := r.Style(a).MarginLeft; got.Value != 7 {
		t.Errorf("margin %v", got)
	}
}

// Sheets with form-state pseudo-classes: attribute changes on form
// controls behind those states flush everything, others (class, data-*)
// take the targeted path; both must match a fresh resolver.
func TestFormStateAttributesRandom(t *testing.T) {
	const sheet = `form:valid .ok { color: rgb(1,0,0) } form:invalid .ok { color: rgb(2,0,0) }
input:required + span { margin-left: 3px } .k input:checked ~ span { padding-left: 4px }
input.a:placeholder-shown { margin-top: 5px } button:default { color: rgb(6,0,0) }
input:in-range + span { margin-right: 7px } [data-x] + span { padding-top: 8px }
fieldset:invalid > legend { color: rgb(9,0,0) } .a ~ .ok { margin-bottom: 10px }`
	attrs := []string{"class", "data-x", "required", "value", "id", "form", "name", "min", "max", "type", "checked", "placeholder", "title"}
	vals := []string{"", "a", "k", "f1", "f2", "3", "number", "checkbox", "x"}
	for _, seed := range styleSeeds(30, 30) {
		rng := rand.New(rand.NewSource(seed))
		doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body class=k>`+
			`<form id=f1><fieldset><legend>l</legend><input id=i1 required><span>s</span><input id=i2 type=number min=1 max=5 value=3><span>t</span></fieldset>`+
			`<button id=b1>b</button><button id=b2>c</button><p class=ok>ok</p></form>`+
			`<form id=f2><input id=i3 type=checkbox checked><span>u</span><input id=i4 form=f1 class=a placeholder=p><span>v</span><p class=ok>ok2</p></form></body>`,
			html.ParseOptions{})
		r := newFullyTracked(doc)
		var ctl []*dom.Node
		doc.Walk(func(n *dom.Node) bool {
			if formNode(n) {
				ctl = append(ctl, n)
			}
			return true
		})
		for step := 0; step < 40; step++ {
			styleAll(doc, r)
			n := ctl[rng.Intn(len(ctl))]
			a := attrs[rng.Intn(len(attrs))]
			desc := ""
			if rng.Intn(4) == 0 {
				n.RemoveAttribute(a)
				desc = "remove " + a
			} else {
				v := vals[rng.Intn(len(vals))]
				n.SetAttribute(a, v)
				desc = a + "=" + v
			}
			compareAll(t, fmt.Sprintf("seed %d step %d (%s on %s#%s)", seed, step, desc, n.LocalName, n.ID()), doc, r)
			if t.Failed() {
				return
			}
		}
	}
}

// Inserting and removing form controls: with only element-local form
// pseudo-classes (and :checked) in the sheets, insertions take the
// targeted path except for options and radios; with cross-element ones
// (:valid, :default) they flush. Both must match a fresh resolver.
func TestFormInsertRandom(t *testing.T) {
	sheets := []string{
		`option:checked { color: rgb(1,0,0) } :checked + .ico { margin-left: 2px } input:required + span { padding-left: 3px }
input.a:placeholder-shown { margin-top: 4px } .k input:checked ~ span { padding-top: 5px } select:has(option:checked) { margin-right: 6px }
input:in-range + span { margin-bottom: 7px }`,
		`form:valid .ok { color: rgb(8,0,0) } form:invalid .ok { color: rgb(9,0,0) } button:default { margin-left: 10px }
input:indeterminate + span { margin-top: 11px } option:checked { padding-left: 12px }`,
	}
	frags := []string{`<input required>`, `<input class=a placeholder=p>`, `<input type=checkbox checked>`, `<input type=radio name=r checked>`,
		`<input type=radio name=r>`, `<option selected>o</option>`, `<option>p</option>`, `<button>b</button>`, `<span class=ico>i</span>`,
		`<select><option>x</option><option selected>y</option></select>`, `<input type=number min=1 max=3 value=5>`, `<span>s</span>`}
	for si, sheet := range sheets {
		for _, seed := range styleSeeds(25, 25) {
			rng := rand.New(rand.NewSource(seed))
			doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body class=k>`+
				`<form id=f1><input required><span>s</span><input type=radio name=r><span class=ico>i</span><select id=s1><option>a</option><option>b</option></select>`+
				`<button>b1</button><p class=ok>ok</p></form><div id=d><input type=checkbox><span class=ico>c</span></div></body>`,
				html.ParseOptions{})
			r := newFullyTracked(doc)
			for step := 0; step < 30; step++ {
				styleAll(doc, r)
				var parents, ctl []*dom.Node
				doc.Walk(func(n *dom.Node) bool {
					if n.Type == dom.ElementNode {
						switch n.LocalName {
						case "form", "div", "select", "body":
							parents = append(parents, n)
						}
						if formNode(n) || n.HasClass("ico") {
							ctl = append(ctl, n)
						}
					}
					return true
				})
				desc := ""
				switch {
				case rng.Intn(3) == 0 && len(ctl) > 0:
					n := ctl[rng.Intn(len(ctl))]
					n.Parent.RemoveChild(n)
					desc = "remove " + n.LocalName
				default:
					p := parents[rng.Intn(len(parents))]
					f := frags[rng.Intn(len(frags))]
					if p.LocalName == "select" {
						f = frags[5+rng.Intn(2)]
					}
					nodes, _ := html.ParseFragment(strings.NewReader(f), p)
					var ref *dom.Node
					if kids := p.ChildNodes(); len(kids) > 0 {
						ref = kids[rng.Intn(len(kids))]
					}
					for _, k := range nodes {
						p.InsertBefore(k, ref)
					}
					desc = "insert " + f + " into " + p.LocalName
				}
				compareAll(t, fmt.Sprintf("sheet %d seed %d step %d (%s)", si, seed, step, desc), doc, r)
				if t.Failed() {
					return
				}
			}
		}
	}
}

// Custom element upgrades (:defined) and shadow root attachment are
// reported through the state observer: they restyle only what depends on
// them instead of flushing every cached style (dogfood round 2: each
// relative-time element github's blame view inserts while scrolling
// upgrades and attaches a shadow root, which restyled the whole 10k-element
// page twice per element).
func TestDefinedAndShadowAttachScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>p { margin: 1px } x-t:not(:defined) { color: rgb(1,2,3) } x-t:defined span { margin-left: 4px }</style><body>`)
	for i := 0; i < 200; i++ {
		b.WriteString(`<p>x</p>`)
	}
	b.WriteString(`<x-t id=t><span>a</span></x-t><div id=h><i>b</i></div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	doc.GetElementByID("h").SetAttribute("data-k", "1") // (the first record makes the resolver incremental)
	styleAll(doc, r)
	r.ChangeEpoch()
	before := map[*dom.Node]*css.ComputedStyle{}
	for n, cs := range r.cache {
		before[n] = cs
	}
	el := doc.GetElementByID("t")
	if c := r.Style(el).Color; c != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Fatalf(":not(:defined) not applied: %v", c)
	}
	lg, _ := r.Settle()
	ep := r.ChangeEpoch()
	el.SetCEState(dom.CECustom)
	sr, err := doc.GetElementByID("h").AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	styleAll(doc, r)
	for n, cs := range r.cache {
		if old, ok := before[n]; ok && old != cs && n != el && n.Parent != el {
			t.Errorf("<%s> restyled", n.LocalName)
		}
	}
	if c := r.Style(el).Color; c == (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf(":defined change not applied")
	}
	if lg2, _ := r.Settle(); lg2 == lg {
		t.Errorf("shadow attach did not bump the layout generation")
	}
	if !r.SubtreeChangedSince(doc.GetElementByID("h"), ep) {
		t.Errorf("shadow attach not in the change log")
	}
	if r.SubtreeChangedSince(doc.Body().FirstElementChild(), ep) {
		t.Errorf("an unrelated subtree reported a change")
	}
	compareAll(t, "defined+attach", doc, r)
	sr.AppendChild(doc.CreateTextNode("shadow"))
	compareAll(t, "shadow content", doc, r)
	// detached elements: nothing cached, nothing to do
	d := doc.CreateElement("x-u")
	d.SetCEState(dom.CECustom)
	if _, err := d.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen}); err != nil {
		t.Fatal(err)
	}
	doc.Body().AppendChild(d)
	compareAll(t, "detached upgrade", doc, r)
}

// A custom property change on an ancestor restyles only the descendants
// whose declarations read a changed property; the others keep their style
// objects with the new inherited set (reinherit.go). Results match a
// fresh resolver, also for own custom properties chaining the changed
// one, pseudo-elements, shadow trees and animated elements.
func TestCustomPropertyReinherit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
:root { --fg: rgb(1,2,3); --gap: 2px }
p { margin: 1px; color: var(--fg) }
.u { margin-left: var(--w, 3px) }
.own { --w2: calc(var(--w, 1px) * 2); padding-left: var(--w2) }
.own > i { margin-top: var(--w2) }
.ps::before { content: "x"; margin-left: var(--w) }
.anim { transition: margin 1s }
.inh { --w: inherit }
.inh > b { padding-top: var(--w) }
</style><body><div id=wrap>`)
	for i := 0; i < 60; i++ {
		switch i % 6 {
		case 0:
			b.WriteString(`<p>plain <span>s</span></p>`)
		case 1:
			b.WriteString(`<p class=u>reads --w</p>`)
		case 2:
			b.WriteString(`<div class=own><i>own</i></div>`)
		case 3:
			b.WriteString(`<span class=ps>p</span>`)
		case 4:
			b.WriteString(`<div class=anim><span>a</span></div>`)
		case 5:
			b.WriteString(`<div class=inh><b>b</b></div>`)
		}
	}
	b.WriteString(`<div id=host></div></div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	sr, err := doc.GetElementByID("host").AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	inner := doc.CreateElement("p")
	inner.SetAttribute("class", "u")
	sr.AppendChild(inner)
	styleAll(doc, r)
	wrap := doc.GetElementByID("wrap")
	for step, st := range []string{"--total: 10px", "--total: 20px", "--total: 20px; --w: 5px", "--w: 6px", "--w: 6px; --fg: rgb(9,9,9)", "", "--total: 1px"} {
		before := map[*dom.Node]*css.ComputedStyle{}
		for n, cs := range r.cache {
			before[n] = cs
		}
		wrap.SetAttribute("style", st)
		styleAll(doc, r)
		compareAll(t, fmt.Sprintf("step %d (%s)", step, st), doc, r)
		if step == 1 {
			// only --total changed: no descendant reads it, all keep their
			// objects but those declaring custom properties or animating
			for n, cs := range r.cache {
				if n.HasClass("own") || n.HasClass("anim") || n.HasClass("inh") {
					continue
				}
				if old, ok := before[n]; ok && old != cs && n != wrap {
					t.Errorf("step 1: <%s class=%q> got a new style object", n.LocalName, n.ClassName())
				}
			}
		}
	}
	var nb css.NameBloom
	nb.Add("--total")
	if !r.Engine.CustomRebaseSafe(&nb) {
		t.Errorf("rebase unexpectedly disabled")
	}
}

// A featureless subject reached through child combinators only
// (".g > :first-child > :first-child", ".a > *") invalidates the levels
// it can reach, not the whole subtree: inserting a sibling before a big
// row keeps the styles of the row's deeper descendants.
func TestPositionalChildDepth(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
.g > :first-child > :first-child { margin-left: 5px }
.g > :last-child > * > * { margin-right: 6px }
.k > * { padding-left: 2px }
.k > * > * { padding-right: 3px }
</style><body><div class=g id=g>`)
	for i := 0; i < 3; i++ {
		b.WriteString(`<section><div><span><b>a</b><i>b</i></span></div><div><span><b>c</b></span></div></section>`)
	}
	b.WriteString(`</div><div id=k><p><span><b>x</b></span></p><p><span>y</span></p></div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	g := doc.GetElementByID("g")
	deep := map[*dom.Node]*css.ComputedStyle{}
	snap := func() {
		clear(deep)
		g.Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && (n.LocalName == "b" || n.LocalName == "i") {
				deep[n] = r.cache[n]
			}
			return true
		})
	}
	kept := func(step string) {
		t.Helper()
		for n, cs := range deep {
			if r.cache[n] != cs {
				t.Errorf("%s: <%s> below the reachable levels was restyled", step, n.LocalName)
				return
			}
		}
	}
	snap()
	s := doc.CreateElement("section")
	s.AppendChild(doc.CreateElement("div"))
	g.InsertBefore(s, g.FirstElementChild())
	styleAll(doc, r)
	compareAll(t, "insert first", doc, r)
	kept("insert first")
	snap()
	g.RemoveChild(s)
	g.AppendChild(s)
	styleAll(doc, r)
	compareAll(t, "move last", doc, r)
	kept("move last")
	k := doc.GetElementByID("k")
	k.SetAttribute("class", "k")
	styleAll(doc, r)
	compareAll(t, "class k", doc, r)
	k.SetAttribute("class", "")
	styleAll(doc, r)
	compareAll(t, "class k removed", doc, r)
}

// Restyles that keep an element's cached style (the recomputed one is
// equal) or give it its parent's new custom-property set in place
// (reinherit.go) must leave it with the dependencies of the rules it
// matches now.
func TestRestyleKeepsDependencies(t *testing.T) {
	t.Run("declared custom property", func(t *testing.T) {
		// div.k declares --v with the value it inherits, so it shares
		// its parent's set; the parent dropping --v must not take it
		// from div.k too
		doc := html.ParseString(`<!DOCTYPE html><html class=k><style>.k { --v: 3px } .k > .e { margin-left: var(--v) }</style>`+
			`<body><div id=d class=k><p id=p class=e>x</p></div></body></html>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		styleAll(doc, r)
		doc.DocumentElement().SetAttribute("class", "")
		styleAll(doc, r)
		if v, ok := r.Style(doc.GetElementByID("d")).Custom.Get("--v"); !ok || len(v) == 0 {
			t.Errorf("div.k lost its own --v")
		}
		compareAll(t, "root .k removed", doc, r)
	})
	t.Run("var() of a newly matched rule", func(t *testing.T) {
		// .k .e starts matching while --v is unset (the margin stays
		// 0): the kept style must record that it reads --v
		doc := html.ParseString(`<!DOCTYPE html><style>.k .e { margin-bottom: var(--v) } .v { --v: 3px }</style>`+
			`<body><div id=d><span id=s class=e>x</span></div></body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		styleAll(doc, r)
		d := doc.GetElementByID("d")
		d.SetAttribute("class", "k")
		styleAll(doc, r)
		d.SetAttribute("class", "k v")
		styleAll(doc, r)
		if mb := r.Style(doc.GetElementByID("s")).MarginBottom; mb != css.Px(3) {
			t.Errorf("margin-bottom %v, want 3px", mb)
		}
		compareAll(t, "--v set", doc, r)
	})
	t.Run("attr() of a newly matched rule", func(t *testing.T) {
		// class changes restyle only what selectors reach, plus the
		// elements whose style applied attr()
		doc := html.ParseString(`<!DOCTYPE html><style>[data-on] { margin-left: attr(class px) }</style>`+
			`<body><div id=d class=0>x</div></body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		styleAll(doc, r)
		d := doc.GetElementByID("d")
		d.SetAttribute("data-on", "")
		styleAll(doc, r)
		d.SetAttribute("class", "5")
		styleAll(doc, r)
		if ml := r.Style(d).MarginLeft; ml != css.Px(5) {
			t.Errorf("margin-left %v, want 5px", ml)
		}
		compareAll(t, "data-w changed", doc, r)
	})
}

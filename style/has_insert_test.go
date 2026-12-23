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

// :has() invalidation on insertions and removals of whole subtrees
// (css.HasRule.Ins: only subtrees carrying a subject feature can flip
// descendant arguments; sibling arguments, :not()/:is() with
// combinators, state-only and featureless subjects take wider paths).
const hasInsertCSS = `
.p:has(.a) { color: rgb(1,0,0) }
.p:has(> .b) { margin-left: 2px }
.p:has(.c .d) { margin-right: 3px }
.p:has(.a > span) { padding-left: 4px }
.q:has(~ .a) { padding-right: 5px }
.q:has(~ div .b) { margin-top: 6px }
.q:has(+ .c) { margin-bottom: 7px }
.p:has(.a + .b) { padding-top: 8px }
.p:has(.c ~ .d) { padding-bottom: 9px }
.p:has(.d:not(.a ~ .d)) { border-left: 1px solid }
.p:has(.d:not(.c .d)) { border-right: 2px solid }
.p:has(:is(.a, .b) .c) { border-top: 3px solid }
.p:has(:is(.e .d)) { border-bottom: 4px solid }
:has(> .e) > .d { opacity: .5 }
.p:has(:hover) { font-weight: 700 }
.p:has(:focus) .d { font-style: italic }
.p:has(input:checked) { text-decoration-line: underline }
.p:has(:checked) .a { letter-spacing: 1px }
.q:has(*) { word-spacing: 2px }
.p:has(> :empty) { line-height: 3 }
.p:has(span) .b { text-indent: 5px }
div:has(.e) + .p { outline: 1px solid }
.p:has([data-x]) { min-width: 10px }
.p:has(.a:first-child) { min-height: 9px }
:not(:has(.b)) > .c { max-width: 50px }
.p:has(#i1) { padding-left: 11px }
.q:has(:is(.d, span.e)) .a { max-height: 12px }
.p:has(:focus-within) { margin-top: 13px }
:has(.a .b .c) { border-top-style: dashed }
`

// hasInsertSeeds returns the seeds to run: 1..def (short with -short);
// STYLE_SEEDS=N runs 1..N, STYLE_SEEDS=A-B runs A..B, STYLE_SEED=N seed
// N alone.
func hasInsertSeeds(def, short int64) []int64 {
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
	return out
}

func TestHasInsertRandom(t *testing.T) {
	tags := []string{"div", "span", "p", "em", "input"}
	classes := []string{"a", "b", "c", "d", "e", "p", "q", ""}
	for _, seed := range hasInsertSeeds(60, 10) {
		rng := rand.New(rand.NewSource(seed))
		sheet := hasInsertCSS
		if seed%3 != 0 {
			var kept []string
			for _, l := range strings.Split(hasInsertCSS, "\n") {
				if rng.Intn(5) < 3 {
					kept = append(kept, l)
				}
			}
			sheet = strings.Join(kept, "\n")
		}
		doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body>`+
			`<div class=p id=r1><div class=q><span class=c>t</span></div><div class=e><p class=d>u</p></div><input type=checkbox class=a></div>`+
			`<div class="q p"><em class=b>x</em><span class=d></span><div class=p><span class=a><span>y</span></span></div></div>`+
			`<div class=q></div><div class=p><div class=c><p class=d></p></div></div>`+
			`</body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		var build func(depth int) *dom.Node
		build = func(depth int) *dom.Node {
			tag := tags[rng.Intn(len(tags))]
			if depth > 0 && tag == "input" {
				tag = "span"
			}
			el := doc.CreateElement(tag)
			if c := classes[rng.Intn(len(classes))]; c != "" {
				el.SetAttribute("class", c)
			}
			switch rng.Intn(8) {
			case 0:
				el.SetAttribute("data-x", "1")
			case 1:
				el.SetAttribute("id", "i1")
			}
			if tag == "input" {
				el.SetAttribute("type", "checkbox")
				if rng.Intn(2) == 0 {
					el.SetAttribute("checked", "")
				}
				return el
			}
			if depth > 0 {
				for k := rng.Intn(3); k > 0; k-- {
					el.AppendChild(build(depth - 1))
				}
			}
			if rng.Intn(3) == 0 {
				el.AppendChild(doc.CreateTextNode("z"))
			}
			return el
		}
		var all []*dom.Node
		for step := 0; step < 80; step++ {
			styleAll(doc, r)
			all = all[:0]
			doc.Body().Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode && n.LocalName != "style" {
					all = append(all, n)
				}
				return true
			})
			target := all[rng.Intn(len(all))]
			body := doc.Body()
			movable := target != body
			desc := ""
			switch rng.Intn(12) {
			case 0, 1: // append a subtree
				if target.LocalName == "input" {
					target = target.Parent
				}
				target.AppendChild(build(rng.Intn(3)))
				desc = "append subtree to " + target.LocalName
			case 2, 3: // insert a subtree before
				if movable {
					target.Parent.InsertBefore(build(rng.Intn(3)), target)
					desc = "insert subtree before " + target.LocalName
				}
			case 4, 5: // remove
				if movable {
					target.Remove()
					desc = "remove " + target.LocalName
				}
			case 6: // move
				dst := all[rng.Intn(len(all))]
				if movable && dst.LocalName != "input" && !target.IsInclusiveAncestorOf(dst) {
					if rng.Intn(2) == 0 {
						dst.AppendChild(target)
					} else if dst != body {
						dst.Parent.InsertBefore(target, dst)
					}
					desc = "move " + target.LocalName
				}
			case 7: // focus, then maybe remove the focused element's ancestor
				in := all[rng.Intn(len(all))]
				in.SetAttribute("tabindex", "0")
				doc.SetFocus(in, rng.Intn(2) == 0)
				desc = "focus " + in.LocalName
				if rng.Intn(2) == 0 {
					for a := in; a != nil && a != body; a = a.Parent {
						if rng.Intn(3) == 0 {
							a.Remove()
							desc += ", remove ancestor " + a.LocalName
							break
						}
					}
				}
			case 8: // hover
				if rng.Intn(4) == 0 {
					doc.SetHover(nil)
				} else {
					doc.SetHover(target)
				}
				desc = "hover " + target.LocalName
			case 9: // replace children / text
				if target.LocalName != "input" {
					if rng.Intn(2) == 0 {
						if err := target.ReplaceChildren(build(1), build(0)); err == nil {
							desc = "replaceChildren of " + target.LocalName
						}
					} else {
						target.SetTextContent("w")
						desc = "textContent of " + target.LocalName
					}
				}
			case 10: // class
				c := classes[rng.Intn(len(classes)-1)]
				target.TokenList("class").Toggle(c, nil)
				desc = "toggle ." + c + " on " + target.LocalName
			case 11: // checked
				if target.LocalName == "input" {
					if _, ok := target.GetAttribute("checked"); ok {
						target.RemoveAttribute("checked")
					} else {
						target.SetAttribute("checked", "")
					}
					desc = "checked on input"
				}
			}
			compareAll(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r)
			if t.Failed() {
				return
			}
		}
	}
}

// Inserting elements no :has() argument subject can match does not walk
// the :has() anchors: amazon's "div[data-feature-name=x] .ape-wrapper"
// argument under an anchor matching every element made each parsed
// <div> restyle-filter the whole document.
func TestHasInsertSkipsUnrelated(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>`+
		`:has(div[data-feature-name=x] .w) .w { color: rgb(1,2,3) }`+
		`.btn:has(:focus-visible) { color: rgb(3,2,1) }`+
		`</style><body><div id=c><div class=w></div></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)
	c := doc.GetElementByID("c")
	before := len(r.cache)
	for i := 0; i < 50; i++ {
		d := doc.CreateElement("div")
		d.SetAttribute("data-feature-name", "y")
		c.AppendChild(d)
	}
	if len(r.restyle) != 0 || len(r.cache) != before {
		t.Errorf("unrelated inserts: %d restyles pending, cache %d -> %d", len(r.restyle), before, len(r.cache))
	}
	compareAll(t, "unrelated", doc, r)
	w := doc.CreateElement("div")
	w.SetAttribute("class", "w")
	f := doc.CreateElement("div")
	f.SetAttribute("data-feature-name", "x")
	f.AppendChild(w)
	c.AppendChild(f)
	styleAll(doc, r)
	old, _ := doc.QuerySelector("#c > .w")
	if got := r.Style(old).Color; got != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf("existing .w after a matching insert: %v", got)
	}
	compareAll(t, "related", doc, r)
}

// Targeted cases for the insertion conditions: each mutation must reach
// the anchors a fresh resolver sees flipped.
func TestHasInsertCases(t *testing.T) {
	type tc struct {
		name, css, body string
		mutate          func(doc *dom.Document)
	}
	el := func(doc *dom.Document, tag, class string) *dom.Node {
		e := doc.CreateElement(tag)
		if class != "" {
			e.SetAttribute("class", class)
		}
		return e
	}
	byID := func(doc *dom.Document, id string) *dom.Node { return doc.GetElementByID(id) }
	cases := []tc{
		{"inner ~ inserts the left compound", `.p:has(.c ~ .d) { color: rgb(1,0,0) }`,
			`<div class=p><span id=x class=d></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "em", "c"), x) }},
		{"inner + inserts the left compound", `.p:has(.a + .b) { color: rgb(1,0,0) }`,
			`<div class=p><span id=x class=b></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "em", "a"), x) }},
		{"inner + breaks adjacency", `.p:has(.a + .b) { color: rgb(1,0,0) }`,
			`<div class=p><span class=a></span><span id=x class=b></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "i", ""), x) }},
		{"leading + breaks adjacency", `.q:has(+ .c) { color: rgb(1,0,0) }`,
			`<div><div class=q></div><span id=x class=c></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "i", ""), x) }},
		{"leading ~ with descendants", `.q:has(~ div .b) { color: rgb(1,0,0) }`,
			`<div><div class=q></div><div id=x></div></div>`,
			func(doc *dom.Document) { byID(doc, "x").AppendChild(el(doc, "span", "b")) }},
		{":not() with a sibling combinator", `.p:has(.d:not(.a ~ .d)) { color: rgb(1,0,0) }`,
			`<div class=p><span id=x class=d></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "em", "a"), x) }},
		{":not() with a descendant combinator, class on the anchor", `.p:has(.d:not(.c .d)) { color: rgb(1,0,0) }`,
			`<div class=p id=x><span class=d></span></div>`,
			func(doc *dom.Document) { byID(doc, "x").TokenList("class").Toggle("c", nil) }},
		{":not() with a descendant combinator, class above the anchor", `.p:has(.d:not(.c .d)) { color: rgb(1,0,0) }`,
			`<div id=x><div class=p><span class=d></span></div></div>`,
			func(doc *dom.Document) { byID(doc, "x").TokenList("class").Toggle("c", nil) }},
		{":is() with a descendant combinator, class above the anchor", `.p:has(:is(.e .d)) { color: rgb(1,0,0) }`,
			`<div id=x><div class=p><span class=d></span></div></div>`,
			func(doc *dom.Document) { byID(doc, "x").TokenList("class").Toggle("e", nil) }},
		{"state-only subject: checked input", `.p:has(:checked) { color: rgb(1,0,0) }`,
			`<div class=p id=x></div>`,
			func(doc *dom.Document) {
				in := el(doc, "input", "")
				in.SetAttribute("type", "checkbox")
				in.SetAttribute("checked", "")
				w := el(doc, "div", "")
				w.AppendChild(in)
				byID(doc, "x").AppendChild(w)
			}},
		{"state-only subject: remove the focused element's ancestor", `.p:has(:focus) { color: rgb(1,0,0) }`,
			`<div class=p><div id=w><span id=f tabindex=0></span></div></div>`,
			func(doc *dom.Document) { byID(doc, "w").Remove() }},
		{"featureless subject", `.q:has(> *) { color: rgb(1,0,0) }`,
			`<div class=q id=x></div>`,
			func(doc *dom.Document) { byID(doc, "x").AppendChild(el(doc, "b", "")) }},
		{"subject in a deep inserted subtree", `:has(div[data-k=x] .w) .t { color: rgb(1,0,0) }`,
			`<div id=x></div><p class=t></p>`,
			func(doc *dom.Document) {
				d := el(doc, "div", "")
				d.SetAttribute("data-k", "x")
				sp := el(doc, "span", "")
				sp.AppendChild(el(doc, "i", "w"))
				d.AppendChild(sp)
				byID(doc, "x").AppendChild(d)
			}},
		{"structural subject", `.p:has(> .a:first-child) { color: rgb(1,0,0) }`,
			`<div class=p><span id=x class=a></span></div>`,
			func(doc *dom.Document) { x := byID(doc, "x"); x.Parent.InsertBefore(el(doc, "i", ""), x) }},
	}
	for _, c := range cases {
		doc := html.ParseString(`<!DOCTYPE html><style>`+c.css+`</style><body>`+c.body+`</body>`, html.ParseOptions{})
		r := newFullyTracked(doc)
		if strings.Contains(c.name, "focused") {
			doc.SetFocus(byID(doc, "f"), false) // (styled before the removal)
		}
		styleAll(doc, r)
		c.mutate(doc)
		compareAll(t, c.name, doc, r)
		styleAll(doc, r)
		func() {
			// the mutation again, on the new state (the element may be gone)
			defer func() { recover() }()
			c.mutate(doc)
		}()
		compareAll(t, c.name+" (again)", doc, r)
	}
}

// amazonHasCSS is a sample of the :has() rules of amazon.fr's search
// results page (verbatim selectors), with plain rules around them.
const amazonHasCSS = `
.a-button.a-button-focus:has(:focus-visible) { outline: 2px solid }
.a-button-primary.a-button-focus:has(:focus-visible) .a-button-inner { color: rgb(1,1,1) }
.a-checkbox-fancy:has(:focus-visible) label, .a-radio-fancy:has(:focus-visible) label { color: rgb(2,2,2) }
#a-page:has(#nav-bottombar) #nav-cover { color: rgb(3,3,3) }
#a-page:has(#nav-bottombar):active:not(.nav-dragging):not(:has(#nav-bottombar:active)) #nav-bottombar { color: rgb(4,4,4) }
.a-button:has(.s-bia-atc-focused) { color: rgb(5,5,5) }
.s-stream-prelude:has(~ .s-desktop-content .s-result-item) { display: none }
.s-stream-prelude:has(~ div .s-desktop-content .s-stream-skel) { display: none }
.s-card-container:has(.search-afo-align) .puis-atdb-buynow { margin-top: 1px }
.s-card-container:has(.search-puis-afo-align-t1) :has(.search-puis-afo-align-t1) { margin-top: 2px }
.s-tiles-carousel:has(.a-carousel-card:last-child:nth-child(-n+3)) .a-carousel-viewport { margin-top: 3px }
.s-saint-results-carousel-widget-title:has(> :empty) { display: none }
.accordion-atc-group-row > .accordion-atc-group-item:not(:has(* > *)) { display: none }
.a-row:has(> span[aria-label] > .a-color-price) { color: rgb(6,6,6) }
.puis-image-action:has(.ax-atc.aok-hidden) .ax-qs-preload { display: none }
:has(.s-image) { --has-image: 1 }
.a-container:has(div[data-feature-name=mobile-dp-lpo] > .celwidget) :has(div[data-feature-name=mobile-dp-ilm] > .celwidget) :not(:has(div[data-feature-name=mobile-dp-ilm] .ape-wrapper)) .ape-wrapper[data-slot-name*=mobile-detail-lpo] { margin: 4px }
.ape-wrapper[data-page-type=Events]:has(img.ad-background-image) .ape-placement { margin: 5px }
.s-color-swatch-internal-container:has(.s-color-swatch-outer-square) .s-color-swatch-outer-square-selected { margin: 6px }
.s-result-item { padding: 1px } .s-card-container { border: 1px solid } .a-price { color: rgb(7,7,7) }
.a-section:last-child { margin-bottom: 0 } .s-image { max-width: 100% }
`

// amazonCard appends to parent, element by element as the HTML parser
// inserts them, a search result card shaped like amazon's.
func amazonCard(doc *dom.Document, parent *dom.Node, i int) {
	type spec struct {
		tag, class string
		attrs      []string
		kids       []spec
	}
	el := func(tag, class string, kids ...spec) spec { return spec{tag: tag, class: class, kids: kids} }
	withAttrs := func(s spec, a ...string) spec { s.attrs = a; return s }
	price := el("span", "a-price", el("span", "a-offscreen"), el("span", "", el("span", "a-price-whole"), el("span", "a-price-fraction")))
	card := withAttrs(el("div", "sg-col-4-of-24 s-result-item s-asin sg-col s-widget-spacing-small",
		el("div", "sg-col-inner",
			withAttrs(el("div", "s-widget-container s-spacing-small celwidget",
				el("div", "rush-component s-expand-height",
					el("span", "a-declarative",
						el("div", "puis-card-container s-card-container aok-relative puis-expand-height puis",
							el("div", "a-section a-spacing-base desktop-grid-content-view search-afo-align",
								el("div", "s-product-image-container aok-relative s-text-center",
									el("span", "rush-component",
										el("a", "a-link-normal s-no-outline",
											el("div", "a-section aok-relative s-image-square-aspect",
												withAttrs(el("img", "s-image"), "src", "x.jpg", "alt", "")))),
									el("div", "a-section a-spacing-none s-color-swatch-container",
										el("div", "s-color-swatch-internal-container",
											el("span", "s-color-swatch-outer-square", el("span", "s-color-swatch-inner-square"))))),
								el("div", "a-section a-spacing-small puis-padding-left-small",
									el("div", "a-section a-spacing-none a-spacing-top-small s-title-instructions-style",
										el("h2", "a-size-base-plus a-spacing-none a-color-base a-text-normal",
											el("a", "a-link-normal s-line-clamp-4", el("span", "")))),
									el("div", "a-section a-spacing-none a-spacing-top-micro",
										withAttrs(el("div", "a-row a-size-small", el("span", "", el("span", "a-icon-alt")),
											el("span", "a-size-base s-underline-text")), "data-x", "1")),
									el("div", "a-section a-spacing-none a-spacing-top-mini",
										el("div", "a-row a-size-base a-color-base", price,
											el("span", "a-size-base a-color-secondary"))),
									el("div", "a-section a-spacing-none a-spacing-top-micro",
										el("div", "a-row a-size-base a-color-secondary s-align-children-center",
											el("span", "a-color-base", el("span", "a-text-bold")))),
									el("div", "puis-atcb-container",
										el("span", "a-button a-button-primary a-button-icon",
											el("span", "a-button-inner", withAttrs(el("button", "a-button-text"), "type", "button")))))))))),
				"data-csa-c-type", "item"))),
		"data-component-type", "s-search-result", "data-index", fmt.Sprint(i))
	var add func(p *dom.Node, s spec)
	add = func(p *dom.Node, s spec) {
		e := doc.CreateElement(s.tag)
		if s.class != "" {
			e.SetAttribute("class", s.class)
		}
		for k := 0; k+1 < len(s.attrs); k += 2 {
			e.SetAttribute(s.attrs[k], s.attrs[k+1])
		}
		p.AppendChild(e)
		e.AppendChild(doc.CreateTextNode(" "))
		for _, c := range s.kids {
			add(e, c)
		}
	}
	add(parent, card)
}

// Inserting result cards element by element (as the parser does while
// amazon's results page loads) under amazon's :has() rules, styling the
// document after each card (a rendering step).
//
//	go test ./style -run '^$' -bench HasInsertAmazon
func BenchmarkHasInsertAmazon(b *testing.B) {
	shell := `<!DOCTYPE html><style>` + amazonHasCSS + `</style><body><div id=a-page><header id=navbar><div id=nav-belt></div></header>` +
		`<div class=s-stream-prelude></div><div class="s-desktop-width-max s-desktop-content"><div class="sg-row"><div class="s-main-slot s-result-list" id=slot></div></div></div>` +
		`<div id=nav-cover></div></div></body>`
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		doc := html.ParseString(shell, html.ParseOptions{})
		r := newFullyTracked(doc)
		styleAll(doc, r)
		slot := doc.GetElementByID("slot")
		b.StartTimer()
		for c := 0; c < 60; c++ {
			amazonCard(doc, slot, c)
			styleAll(doc, r)
		}
	}
}

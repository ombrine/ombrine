package style

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

// :nth-child(An+B of S) invalidation: an attribute or state change that S
// tests restyles the siblings (and their subtrees where needed); one that S
// does not test keeps the targeted path instead of a full flush.

var nthOfSheets = []string{
	// subject position, attribute S (notion's tree-view rule)
	`ul > :not(:nth-child(1 of :not([style*="display: none"]))) { color: rgb(1,2,3) }`,
	// class and id S, nth-last
	`li:nth-child(2n+1 of .x) { padding-left: 7px } li:nth-last-child(1 of #k, .y) { padding-right: 8px }`,
	// outside the subject compound: descendants depend
	`li:nth-child(2 of .x) b { font-weight: 700 } li:nth-child(1 of .y) > i { font-style: normal }`,
	// complex S: ancestors of the S subject
	`li:nth-child(1 of .x b) { margin-left: 3px } b:nth-child(1 of .x > b) { margin-right: 4px }`,
	// state in S, pseudo-element
	`li:nth-child(1 of :hover)::before { content: "h"; color: rgb(5,5,5) } li:nth-child(2 of :not(:hover)) { height: 11px }`,
	// inside :is() with combinators
	`:is(:nth-child(odd of [data-k]) em) { text-decoration-line: underline }`,
}

func newTrackedStates(doc *dom.Document) *Resolver {
	r := newTracked(doc)
	doc.AddStateObserver(r.NoteState)
	return r
}

func TestNthOfInvalidationRandom(t *testing.T) {
	classes := []string{"", "x", "y", "x y", "z"}
	for si, sheet := range nthOfSheets {
		for seed := int64(0); seed < 12; seed++ {
			rng := rand.New(rand.NewSource(seed*31 + int64(si)))
			doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body><ul id=l>`+
				`<li class=x>1<b>b</b><i>i</i></li><li>2<b>b</b><em>e</em></li><li class=y style="color:blue">3<b>b</b></li>`+
				`<li id=k>4<span class=x><b>b</b></span></li><li data-k>5<em>e</em></li></ul><div class=x><b>d</b><b>e</b></div></body>`, html.ParseOptions{})
			r := newTrackedStates(doc)
			var all []*dom.Node
			for step := 0; step < 40; step++ {
				styleAll(doc, r)
				all = all[:0]
				doc.Body().Walk(func(n *dom.Node) bool {
					if n.Type == dom.ElementNode {
						all = append(all, n)
					}
					return true
				})
				target := all[rng.Intn(len(all))]
				desc := ""
				switch rng.Intn(6) {
				case 0:
					target.SetAttribute("class", classes[rng.Intn(len(classes))])
					desc = "class"
				case 1:
					if rng.Intn(2) == 0 {
						target.SetAttribute("style", "display: none")
					} else {
						target.SetAttribute("style", "color: red")
					}
					desc = "style"
				case 2:
					if rng.Intn(2) == 0 {
						target.SetAttribute("id", "k")
					} else {
						target.RemoveAttribute("id")
					}
					desc = "id"
				case 3:
					if rng.Intn(2) == 0 {
						target.SetAttribute("data-k", "")
					} else {
						target.RemoveAttribute("data-k")
					}
					desc = "data-k"
				case 4:
					doc.SetHover(target)
					desc = "hover"
				case 5:
					target.SetAttribute("title", "t")
					desc = "title"
				}
				compareStyles(t, fmt.Sprintf("sheet %d seed %d step %d (%s on <%s>)", si, seed, step, desc, target.LocalName), doc, r)
				if pr := NewResolver(doc); true {
					for _, n := range all {
						if !n.IsConnected() {
							continue
						}
						a, b := r.PseudoStyle(n, css.PseudoBefore), pr.PseudoStyle(n, css.PseudoBefore)
						if (a == nil) != (b == nil) {
							t.Errorf("sheet %d seed %d step %d (%s): ::before of <%s> present=%v, want %v", si, seed, step, desc, n.LocalName, a != nil, b != nil)
						}
					}
				}
				if t.Failed() {
					return
				}
			}
		}
	}
}

// A style attribute change on an element whose siblings S does not care
// about must not flush the whole document (notion: a tooltip's inline style
// animated every frame restyled all 1800 elements).
func TestNthOfUnrelatedChangeKeepsCache(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>.tree > :not(:nth-child(1 of :not([style*="display: none"]))) { margin-top: 4px } .tip:hover { color: red }</style><body><ul class=tree><li>a</li><li>b</li></ul><div id=c>`)
	for i := 0; i < 500; i++ {
		b.WriteString("<p class=q>text <span>s</span></p>")
	}
	b.WriteString(`</div><span id=tip class=tip>tip</span></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newTrackedStates(doc)
	styleAll(doc, r)
	first := doc.GetElementByID("c").FirstChild
	before := r.Style(first)
	tip := doc.GetElementByID("tip")
	for _, step := range []func(){
		func() { tip.SetAttribute("data-state", "open") }, // not tested by S
		func() { doc.SetHover(tip) },                       // S tests no state
		func() { tip.SetAttribute("style", "opacity: 0.5") }, // S tests style, but tip's siblings are few
		func() { tip.SetAttribute("class", "tip shown") },
	} {
		step()
		r.Style(tip)
		if got := r.Style(first); got != before {
			t.Fatalf("an unrelated change dropped the style of a distant element")
		}
		if n := len(r.cache); n < 1000 {
			t.Fatalf("cache has %d entries after a small change, want most of the document", n)
		}
	}
	compareStyles(t, "unrelated changes", doc, r)
	// the change S tests restyles the tree items
	li, _ := doc.QuerySelectorAll("li")
	if len(li) != 2 {
		t.Fatalf("li count %d", len(li))
	}
	styleAll(doc, r)
	li[0].SetAttribute("style", "display: none")
	compareStyles(t, "first item hidden", doc, r)
	if got := r.Style(li[1]).GetPropertyValue("margin-top"); got != "0px" {
		t.Errorf("second item margin-top %q after the first was hidden, want 0px", got)
	}
}

// A web font arrival drops only the styles that used font metrics (ex, ch,
// cap, ic) and their subtrees (InvalidateFontStyles), not the document.
func TestInvalidateFontStylesTargeted(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>#m { max-width: 10ch } #m i { width: 2ex } #m::before { content: "x"; margin-left: 1ch } .q { color: blue }</style><body><div id=m><i id=mi>a</i><b id=mb>b</b></div><div id=c>`)
	for i := 0; i < 300; i++ {
		b.WriteString("<p class=q>text</p>")
	}
	b.WriteString(`</div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	ratio := 0.5
	hook := func(cs *css.ComputedStyle) css.FontRatios { return css.FontRatios{Ex: ratio, Ch: ratio, Cap: 0.7, Ic: 1} }
	r := newTrackedStates(doc)
	r.Engine.FontRatios = hook
	styleAll(doc, r)
	m := doc.GetElementByID("m")
	r.PseudoStyle(m, css.PseudoBefore)
	first := doc.GetElementByID("c").FirstChild
	before := r.Style(first)
	ratio = 0.8 // the web font arrived: other metrics
	r.InvalidateFontStyles()
	if got := r.Style(first); got != before {
		t.Errorf("a style without font units was dropped")
	}
	ref := NewResolver(doc)
	ref.Engine.FontRatios = hook
	for _, id := range []string{"m", "mi", "mb"} {
		n := doc.GetElementByID(id)
		for _, p := range []string{"max-width", "width"} {
			if a, b := r.Style(n).GetPropertyValue(p), ref.Style(n).GetPropertyValue(p); a != b {
				t.Errorf("#%s %s = %q, want %q", id, p, a, b)
			}
		}
	}
	if a, b := r.PseudoStyle(m, css.PseudoBefore).GetPropertyValue("margin-left"), ref.PseudoStyle(m, css.PseudoBefore).GetPropertyValue("margin-left"); a != b {
		t.Errorf("::before margin-left %q, want %q", a, b)
	}
}

// Tailwind's peer-* and group-* variants put the state in a sibling or
// ancestor compound inside :is(): ".peer-active\:x:is(:where(.peer):active ~ *)".
// A state change restyles the matching following siblings, not every
// descendant of every element on the hovered chain.
func TestIsSiblingStateInvalidation(t *testing.T) {
	sheet := `.pa:is(:where(.peer):active ~ *) { color: rgb(1,2,3) }
.ph:is(:where(.peer):hover + *) { padding-left: 7px }
.pd:is(:where(.peer):hover ~ * .in) { margin-left: 3px }
.pk:is(:where(.peer):hover ~ *) > b { font-weight: 700 }
.gh:is(:where(.group):hover *) { font-style: normal }
.pc:is(:where(.peer).on ~ *) { height: 11px }`
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>` + sheet + `</style><body><div id=row><span class=peer id=p>p</span><i class=pa>a</i><i class="ph pk"><b>b</b></i><div><i class="in pd">d</i></div><i class=pc>c</i></div><div class=group id=g><p><em class=gh>g</em></p></div><div id=c>`)
	for i := 0; i < 400; i++ {
		b.WriteString("<p class=q>text</p>")
	}
	b.WriteString(`</div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newTrackedStates(doc)
	styleAll(doc, r)
	first := doc.GetElementByID("c").FirstChild
	before := r.Style(first)
	p := doc.GetElementByID("p")
	for i, step := range []func(){
		func() { doc.SetHover(p) },
		func() { doc.SetActive(p) },
		func() { doc.SetActive(nil) },
		func() { p.SetAttribute("class", "peer on") },
		func() { doc.SetHover(doc.GetElementByID("g").FirstChild) },
		func() { doc.SetHover(first) },
		func() { p.SetAttribute("class", "") },
		func() { doc.SetHover(p) },
	} {
		step()
		if n := len(r.cache); n < 400 {
			t.Fatalf("step %d: %d cached styles left, want most of the document", i, n)
		}
		compareStyles(t, fmt.Sprintf("step %d", i), doc, r)
		if got := r.Style(first); got != before {
			t.Fatalf("step %d: a state change on the chain dropped an unrelated style", i)
		}
		styleAll(doc, r)
	}
}

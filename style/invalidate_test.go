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

// The incremental resolver (fed mutation records) must compute the same
// styles as a fresh resolver after any sequence of mutations.

const invalidateCSS = `
p { color: rgb(1,1,1) }
.a { color: rgb(2,2,2) }
.a .b { margin-left: 3px }
.a > .b { margin-right: 4px }
li:last-child { color: rgb(5,5,5) }
li:first-child { color: rgb(6,6,6) }
li:nth-child(2n) { padding-left: 7px }
li:nth-last-child(2) { padding-right: 8px }
.x + .y { border-left-width: 9px; border-left-style: solid }
.x ~ .z { border-right-width: 10px; border-right-style: solid }
div:empty { height: 11px }
span:only-child { font-weight: 700 }
em:last-of-type { text-decoration-line: underline }
[data-k=v] i { font-style: normal }
`

func compareStyles(t *testing.T, step string, doc *dom.Document, inc *Resolver) {
	t.Helper()
	ref := NewResolver(doc)
	bad := 0
	doc.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode || bad > 3 {
			return true
		}
		a, b := inc.Style(n), ref.Style(n)
		for _, p := range []string{"color", "margin-left", "margin-right", "padding-left", "padding-right", "border-left-width", "border-right-width", "height", "font-weight", "text-decoration-line", "font-style"} {
			if va, vb := a.GetPropertyValue(p), b.GetPropertyValue(p); va != vb {
				t.Errorf("%s: <%s id=%s> %s = %q, want %q", step, n.LocalName, n.ID(), p, va, vb)
				bad++
				break
			}
		}
		return true
	})
}

func newTracked(doc *dom.Document) *Resolver {
	r := NewResolver(doc)
	doc.AddObserver(r.NoteMutation)
	return r
}

func styleAll(doc *dom.Document, r *Resolver) {
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			r.Style(n)
		}
		return true
	})
}

func TestIncrementalInvalidationRandom(t *testing.T) {
	tags := []string{"p", "li", "div", "span", "em", "i", "ul"}
	classes := []string{"", "a", "b", "x", "y", "z"}
	for _, seed := range styleSeeds(30, 30) {
		rng := rand.New(rand.NewSource(seed))
		sheet := invalidateCSS
		if seed%2 == 0 {
			// without :nth-last-child the :last-child path is exercised
			sheet = strings.Replace(sheet, "li:nth-last-child(2) { padding-right: 8px }", "", 1)
		}
		doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body><ul id=l><li>1</li><li>2</li></ul><div id=d class=a><p class=b>t</p></div></body>`, html.ParseOptions{})
		r := newTracked(doc)
		var all []*dom.Node
		collect := func() {
			all = all[:0]
			doc.Body().Walk(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					all = append(all, n)
				}
				return true
			})
		}
		for step := 0; step < 60; step++ {
			styleAll(doc, r)
			collect()
			target := all[rng.Intn(len(all))]
			desc := ""
			switch rng.Intn(7) {
			case 0, 1: // append
				el := doc.CreateElement(tags[rng.Intn(len(tags))])
				if c := classes[rng.Intn(len(classes))]; c != "" {
					el.SetAttribute("class", c)
				}
				target.AppendChild(el)
				desc = "append " + el.LocalName + " to " + target.LocalName
			case 2: // insert before
				if target.Parent != nil && target != doc.Body() {
					el := doc.CreateElement(tags[rng.Intn(len(tags))])
					el.SetAttribute("class", classes[rng.Intn(len(classes))])
					target.Parent.InsertBefore(el, target)
					desc = "insert " + el.LocalName + " before " + target.LocalName
				}
			case 3: // remove
				if target != doc.Body() {
					target.Remove()
					desc = "remove " + target.LocalName
				}
			case 4: // class change
				target.SetAttribute("class", classes[rng.Intn(len(classes))])
				desc = "class on " + target.LocalName
			case 5: // text
				if rng.Intn(2) == 0 {
					target.AppendChild(doc.CreateTextNode("x"))
					desc = "text into " + target.LocalName
				} else if target.FirstChild != nil && target.FirstChild.IsText() {
					target.FirstChild.SetData("")
					desc = "empty text in " + target.LocalName
				}
			case 6:
				if rng.Intn(2) == 0 {
					target.SetAttribute("data-k", "v")
				} else {
					target.RemoveAttribute("data-k")
				}
				desc = "data-k on " + target.LocalName
			}
			compareStyles(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r)
			if t.Failed() {
				return
			}
		}
	}
}

// Appending at the end of a large document (what the HTML parser does)
// must not drop the styles of the existing elements.
func TestIncrementalAppendKeepsCache(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>p:last-child{color:red} p + p {margin-top:1px} li:nth-child(odd){color:blue}</style><body><div id=c>`)
	for i := 0; i < 500; i++ {
		b.WriteString("<p>text</p>")
	}
	b.WriteString(`</div></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	c := doc.GetElementByID("c")
	first := c.FirstChild
	before := r.Style(first)
	p := doc.CreateElement("p")
	c.AppendChild(p)
	p.AppendChild(doc.CreateTextNode("new"))
	if got := r.Style(first); got != before {
		t.Errorf("appending a node dropped the style of an unrelated element")
	}
	if n := len(r.cache); n < 500 {
		t.Errorf("cache has %d entries after one append, want most of the document", n)
	}
	compareStyles(t, "append", doc, r)
	// a hover-like change without a record still flushes everything
	doc.BumpVersion()
	r.Style(first)
	if n := len(r.cache); n > 10 {
		t.Errorf("unexplained Version bump did not flush (cache %d)", n)
	}
}

func TestIncrementalStyleSheetChange(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style id=s>p{color:rgb(1,2,3)}</style><p id=p>x</p>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	doc.GetElementByID("s").FirstChild.SetData("p{color:rgb(9,9,9)}")
	if c := r.Style(doc.GetElementByID("p")).Color; c != (css.Color{R: 9, G: 9, B: 9, A: 255}) {
		t.Errorf("style text change not applied: %v", c)
	}
	st := doc.CreateElement("style")
	st.SetTextContent("p{color:rgb(4,4,4)}")
	doc.Head().AppendChild(st)
	if c := r.Style(doc.GetElementByID("p")).Color; c != (css.Color{R: 4, G: 4, B: 4, A: 255}) {
		t.Errorf("inserted <style> not applied: %v", c)
	}
}

func TestIncrementalHasFallsBack(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>div:has(.k){color:rgb(7,7,7)}</style><div id=d><span id=s></span></div>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	doc.GetElementByID("s").SetAttribute("class", "k")
	if c := r.Style(doc.GetElementByID("d")).Color; c != (css.Color{R: 7, G: 7, B: 7, A: 255}) {
		t.Errorf(":has() not re-evaluated: %v", c)
	}
}

// Appending a node and restyling the document (a rendering step during
// parsing): full flush vs incremental invalidation.
//
//	go test ./style -run '^$' -bench AppendRestyle
func BenchmarkAppendRestyle(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>p{margin:1em} .c p:last-child{color:red} p+p{padding:1px} li:nth-child(odd){color:blue}</style><body><div class=c id=c>`)
	for i := 0; i < 5000; i++ {
		sb.WriteString("<p>text <b>bold</b></p>")
	}
	sb.WriteString("</div></body>")
	for _, tracked := range []bool{false, true} {
		name := "full"
		if tracked {
			name = "incremental"
		}
		b.Run(name, func(b *testing.B) {
			doc := html.ParseString(sb.String(), html.ParseOptions{})
			r := NewResolver(doc)
			if tracked {
				doc.AddObserver(r.NoteMutation)
			}
			c := doc.GetElementByID("c")
			styleAll(doc, r)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p := doc.CreateElement("p")
				c.AppendChild(p)
				p.AppendChild(doc.CreateTextNode("new"))
				styleAll(doc, r)
			}
		})
	}
}

// TestDroppedStylesKeepPointers: descendants whose cached styles were
// dropped (an ancestor's inherited style changed) and that compute to an
// equal style get their old style pointer back, as the restyled element
// itself does (layout keys subtree reuse on style pointers); full
// flushes do the same, and changed styles still get new values.
func TestDroppedStylesKeepPointers(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>.on { color: rgb(0, 0, 1) } .on p { color: black } .on i { color: green }</style><body><div id=d><p id=p><span id=s>t</span></p><i id=i>x</i></div></body>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	d, p, s, i := doc.GetElementByID("d"), doc.GetElementByID("p"), doc.GetElementByID("s"), doc.GetElementByID("i")
	oldD, oldP, oldS, oldI := r.Style(d), r.Style(p), r.Style(s), r.Style(i)
	d.SetAttribute("class", "on")
	if r.Style(d) == oldD || r.Style(d).Color == oldD.Color {
		t.Fatal("restyled div kept its style")
	}
	if r.Style(p) != oldP || r.Style(s) != oldS {
		t.Errorf("equal descendant styles got new pointers: p %v, span %v", r.Style(p) != oldP, r.Style(s) != oldS)
	}
	if r.Style(i) == oldI || r.Style(i).Color == oldI.Color {
		t.Error("changed descendant style was reused")
	}
	// a full flush keeps equal styles too
	oldP, oldI = r.Style(p), r.Style(i)
	r.InvalidateStyles()
	if r.Style(p) != oldP || r.Style(i) != oldI {
		t.Error("full flush: equal styles got new pointers")
	}
}

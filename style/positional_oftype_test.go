package style

import (
	"math/rand"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/html"
)

// Sheets whose only far-reaching structural selectors are :*-of-type:
// applyPositional restyles only the siblings of the changed elements'
// types. The incremental styles must still match a fresh resolver.
func TestOfTypeOnlyInvalidationRandom(t *testing.T) {
	sheets := []string{
		`em:first-of-type { text-decoration-line: underline } li:last-child { color: rgb(5,5,5) }
li:nth-of-type(2) { padding-left: 7px } :nth-last-of-type(2) { padding-right: 8px } span:only-of-type { font-weight: 700 }`,
		`p:first-of-type { margin-left: 3px } .a:last-of-type { margin-right: 4px } li:first-child { color: rgb(6,6,6) }`,
	}
	tags := []string{"p", "li", "em", "span", "div"}
	for si, sheet := range sheets {
		for seed := int64(1); seed <= 20; seed++ {
			rng := rand.New(rand.NewSource(seed))
			doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body><ul id=l><li>1</li><em>2</em><li>3</li><p>4</p></ul></body>`, html.ParseOptions{})
			r := newTracked(doc)
			l := doc.GetElementByID("l")
			for step := 0; step < 60; step++ {
				styleAll(doc, r)
				var kids []*dom.Node
				for c := l.FirstChild; c != nil; c = c.NextSibling {
					kids = append(kids, c)
				}
				switch rng.Intn(3) {
				case 0, 1:
					el := doc.CreateElement(tags[rng.Intn(len(tags))])
					if rng.Intn(3) == 0 {
						el.SetAttribute("class", "a")
					}
					var ref *dom.Node
					if len(kids) > 0 {
						ref = kids[rng.Intn(len(kids))]
					}
					l.InsertBefore(el, ref)
				default:
					if len(kids) > 0 {
						kids[rng.Intn(len(kids))].Remove()
					}
				}
				compareStyles(t, "sheet "+string(rune('0'+si))+" step", doc, r)
				if t.Failed() {
					t.Fatalf("seed %d", seed)
				}
			}
		}
	}
}

// Emptying a long list one child at a time: with only the UA sheet's
// details > summary:first-of-type, removing a <div> does not walk its
// following siblings.
func TestRemoveChildrenNotQuadratic(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	run := func(n int) time.Duration {
		doc := html.ParseString(`<!DOCTYPE html><div id=g>`+strings.Repeat("<div></div>", n)+`</div>`, html.ParseOptions{})
		r := newTracked(doc)
		styleAll(doc, r)
		g := doc.GetElementByID("g")
		t0 := time.Now()
		for g.FirstChild != nil {
			_ = g.RemoveChild(g.FirstChild)
		}
		return time.Since(t0)
	}
	best := func(n int) time.Duration {
		b := time.Duration(1 << 62)
		for i := 0; i < 3; i++ {
			b = min(b, run(n))
		}
		return b
	}
	a, b := best(4000), best(16000)
	t.Logf("remove all children one by one: n=4000 %v, n=16000 %v", a, b)
	if a > 0 && b > 10*a && b > 50*time.Millisecond {
		t.Fatalf("x%.1f for x4 children (quadratic)", float64(b)/float64(a))
	}
}

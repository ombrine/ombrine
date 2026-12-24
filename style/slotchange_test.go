package style

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
)

// Slot assignment changes (a light child's slot attribute, a slot's name,
// light children and slots inserted or removed) are reported to state
// observers (dom StateFlatTree on the slot) and drop only the host's and
// the slot's subtrees; every step is compared with a fresh resolver, and
// slot attribute changes must not fall back to the full flush.
func TestSlotChangeRandom(t *testing.T) {
	page := `<!doctype html><style>p { margin: 1px } .l { font-size: 10px } #host > * { padding-left: 1px }</style>` +
		`<p>x</p><div class=l><x-c id=host><span id=a slot=s1>a</span><b id=b>b</b><i id=c slot=s2>c</i></x-c></div><p>y</p>`
	shadow := `<style>::slotted(span) { color: rgb(255,0,0) } ::slotted(*) { font-weight: 700 } slot[name=s1] { font-size: 30px }
		div { color: rgb(0,128,0) } .w slot { font-style: italic }</style>
		<div class=w><slot name=s1></slot></div><section><slot name=s2>fallback<em>e</em></slot></section><slot id=def></slot>`
	names := []string{"s1", "s2", "s3", ""}
	for _, seed := range styleSeeds(30, 15) {
		rng := rand.New(rand.NewSource(seed))
		doc, sr := shadowDoc(t, page, shadow)
		r := newFullyTracked(doc)
		host := doc.GetElementByID("host")
		doc.Body().SetAttribute("data-x", "1") // (the first record makes the resolver incremental)
		for step := 0; step < 40; step++ {
			styleAll(doc, r)
			doc.WalkShadowIncluding(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode {
					r.Style(n)
				}
				return true
			})
			var kids, slots []*dom.Node
			for c := host.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == dom.ElementNode {
					kids = append(kids, c)
				}
			}
			sr.Walk(func(n *dom.Node) bool {
				if n.IsSlot() {
					slots = append(slots, n)
				}
				return true
			})
			desc, attr := "", false
			switch k := rng.Intn(6); {
			case k < 3 && len(kids) > 0:
				c := kids[rng.Intn(len(kids))]
				v := names[rng.Intn(len(names))]
				if v == "" {
					c.RemoveAttribute("slot")
				} else {
					c.SetAttribute("slot", v)
				}
				desc, attr = fmt.Sprintf("<%s> slot=%q", c.LocalName, v), true
			case k < 4 && len(slots) > 0:
				s := slots[rng.Intn(len(slots))]
				v := names[rng.Intn(len(names))]
				s.SetAttribute("name", v)
				desc = fmt.Sprintf("slot name=%q", v)
			case k < 5:
				if len(kids) > 3 && rng.Intn(2) == 0 {
					c := kids[rng.Intn(len(kids))]
					host.RemoveChild(c)
					desc = "remove light <" + c.LocalName + ">"
				} else {
					nodes, _ := html.ParseFragment(strings.NewReader(fmt.Sprintf(`<u slot=%s>n</u>`, names[rng.Intn(len(names))])), host)
					for _, n := range nodes {
						host.AppendChild(n)
					}
					desc = "append light <u>"
				}
			default:
				if len(slots) > 1 && rng.Intn(2) == 0 {
					s := slots[rng.Intn(len(slots))]
					s.Parent.RemoveChild(s)
					desc = "remove slot"
				} else {
					s := doc.CreateElement("slot")
					s.SetAttribute("name", names[rng.Intn(len(names))])
					sr.AppendChild(s)
					desc = "append slot"
				}
			}
			if attr && !r.clean {
				t.Fatalf("seed %d step %d: %s took the full flush", seed, step, desc)
			}
			compareAll(t, fmt.Sprintf("seed %d step %d (%s)", seed, step, desc), doc, r)
			if t.Failed() {
				return
			}
		}
	}
}

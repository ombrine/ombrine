package layout

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// TestBandScanMemo checks the memoized band scans (BandItemsFor: only
// the items patched since the last scan are looked at again) against
// scans from scratch, over random paint-level animation steps, element
// and viewport scrolls, with scans of a few bands (items hashed lazily)
// and of all of them, at two band heights (a memo holds for one).
func TestBandScanMemo(t *testing.T) {
	pages := map[string]string{"inner": innerScrollerPage(), "skeleton": skeletonPage(), "abspos": absposPage()}
	incr := 0
	for name, src := range pages {
		for seed := int64(0); seed < 4; seed++ {
			n, d := runBandMemo(src, seed)
			incr += n
			if d != "" {
				t.Errorf("%s seed %d: %s", name, seed, d)
			}
		}
	}
	if incr == 0 {
		t.Error("the memo was never brought up to date incrementally")
	}
}

func runBandMemo(src string, seed int64) (incr int, fail string) {
	rng := rand.New(rand.NewSource(seed))
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 400, H: 300, DPR: 1}
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	if tr.err != nil {
		return 0, fmt.Sprintf("initial layout: %v", tr.err)
	}
	var els, scrollers []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && !n.IsHTMLElement("html") && !n.IsHTMLElement("body") && !n.IsHTMLElement("head") &&
			!n.IsHTMLElement("style") && !n.IsHTMLElement("title") && !n.IsHTMLElement("script") {
			els = append(els, n)
			if tr.IsScrollContainer(n) {
				scrollers = append(scrollers, n)
			}
		}
		return true
	})
	bandH := 256.0
	if seed%2 == 1 {
		bandH = 256 / 1.5
	}
	orig := map[*dom.Node]string{}
	var log []string
	check := func(step int) string {
		_, dh := tr.DocumentSize()
		{
			bh := bandH
			n := int(math.Ceil(math.Max(dh, vp.H)/bh)) + 1
			all := make([]int, n)
			for i := range all {
				all[i] = i
			}
			// a few bands first (the others' items keep no hash), then all
			few := []int{rng.Intn(n)}
			for _, bands := range [][]int{few, all} {
				m := tr.bmemo
				reuse := m != nil && m.dl == tr.dl && m.bh == bh && m.gen != tr.dl.gen
				gh, gi := tr.BandItemsFor(bh, bands)
				saved := tr.bmemo
				tr.bmemo = nil
				wh, wi := tr.BandItemsFor(bh, bands)
				tr.bmemo = saved
				if !slices.Equal(gh, wh) || len(gi) != len(wi) {
					return fmt.Sprintf("step %d bh %v bands %v: memo hashes %x, scratch %x\n%s", step, bh, bands, gh, wh, joinLog(log))
				}
				for j := range gi {
					if !slices.Equal(gi[j], wi[j]) {
						return fmt.Sprintf("step %d bh %v band %d: memo %d items, scratch %d\n%s", step, bh, bands[j], len(gi[j]), len(wi[j]), joinLog(log))
					}
				}
				if reuse {
					incr++
				}
			}
		}
		return ""
	}
	if d := check(-1); d != "" {
		return incr, d
	}
	for s := 0; s < 40; s++ {
		switch k := rng.Intn(10); {
		case k == 0 && len(scrollers) > 0:
			el := scrollers[rng.Intn(len(scrollers))]
			x, y := float64(rng.Intn(200)), float64(rng.Intn(400))
			tr.SetScroll(el, x, y)
			log = append(log, fmt.Sprintf("step %d: scroll <%s> to %v,%v", s, el.LocalName, x, y))
		case k == 1:
			y := float64(rng.Intn(300))
			tr.SetScroll(nil, 0, y)
			log = append(log, fmt.Sprintf("step %d: scroll viewport to %v", s, y))
		default:
			var changed []*dom.Node
			for j := 0; j < 1+rng.Intn(2); j++ {
				el := els[rng.Intn(len(els))]
				v := animPaintValue(rng, rng.Intn(11))
				if _, ok := orig[el]; !ok {
					orig[el], _ = el.GetAttribute("style")
				}
				el.SetAttribute("style", orig[el]+";"+v)
				changed = append(changed, el)
				log = append(log, fmt.Sprintf("step %d: <%s> style=%q", s, el.LocalName, v))
			}
			if !tr.RestylePaint(changed) {
				if tr = Relayout(tr, doc, r, res, vp); tr == nil {
					return incr, "Relayout returned nil"
				}
				log = append(log, fmt.Sprintf("step %d: relayout", s))
			}
			if tr.err != nil {
				return incr, fmt.Sprintf("step %d: %v", s, tr.err)
			}
		}
		if d := check(s); d != "" {
			return incr, d
		}
	}
	return incr, ""
}

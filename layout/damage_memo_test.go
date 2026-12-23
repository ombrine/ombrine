package layout

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// innerScrollerPage is a page whose document does not scroll: an inner
// element does (the whole page is the viewport layer), with fixed and
// sticky content, a blurred group and a clipped carousel.
func innerScrollerPage() string {
	var b bytes.Buffer
	b.WriteString(`<!doctype html><style>
html,body{height:100%;margin:0;overflow:hidden;font:13px sans-serif}
#main{height:100%;overflow:auto}
.card{margin:6px;padding:6px;border:1px solid #999}
.fix{position:fixed;bottom:0;left:0;width:120px;height:30px;background:#ffc}
.sticky{position:sticky;top:0;background:#eef}
.blur{filter:blur(2px)}
.car{overflow:hidden;height:40px;white-space:nowrap}
.car span{display:inline-block;width:150px;height:30px;background:#ccf}
</style><div class="fix">fixed</div><div id="main"><div class="sticky">sticky header</div>`)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, `<div class="card" id="c%d"><p>Text %d <b>bold</b></p>`, i, i)
		if i%7 == 3 {
			b.WriteString(`<div class="blur"><i>blurred</i></div>`)
		}
		if i%5 == 1 {
			b.WriteString(`<div class="car"><span>a</span><span>b</span><span>c</span><span>d</span></div>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// TestViewItemsMemo checks the memoized ViewItems / ViewportItems (only
// the items patched since the last pass are looked at again) against a
// pass from scratch, over random paint-level animation steps, element
// and viewport scrolls, on pages with an inner scroller and on ordinary
// scrolling pages.
func TestViewItemsMemo(t *testing.T) {
	pages := map[string]string{"inner": innerScrollerPage(), "skeleton": skeletonPage(), "abspos": absposPage()}
	incr := 0
	for name, src := range pages {
		for seed := int64(0); seed < 4; seed++ {
			n, d := runViewMemo(src, seed)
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

func runViewMemo(src string, seed int64) (incr int, fail string) {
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
	var els []*dom.Node
	var main *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && !n.IsHTMLElement("html") && !n.IsHTMLElement("body") && !n.IsHTMLElement("head") &&
			!n.IsHTMLElement("style") && !n.IsHTMLElement("title") && !n.IsHTMLElement("script") {
			els = append(els, n)
			if id, _ := n.GetAttribute("id"); id == "main" {
				main = n
			}
		}
		return true
	})
	orig := map[*dom.Node]string{}
	var log []string
	check := func(step int) string {
		sx, sy := tr.ScrollPosition(nil)
		view := geom.RectXYWH(sx, sy-BandMargin, vp.W, vp.H+2*BandMargin)
		for slot := 0; slot < 2; slot++ {
			call := tr.ViewItems
			if slot == 1 {
				call = tr.ViewportItems
			}
			m := tr.vmemo[slot]
			reuse := m != nil && m.usable(tr, tr.dl, view, m.from, m.only) && m.gen != tr.dl.gen
			got, gf, ok1 := call(view)
			saved := tr.vmemo
			tr.vmemo = [2]*viewMemo{}
			want, wf, ok2 := call(view)
			tr.vmemo = saved
			if ok1 != ok2 || !slices.Equal(got, want) || !slices.Equal(gf, wf) {
				return fmt.Sprintf("step %d slot %d: memo %d items (ok %v, %d fragile), scratch %d (ok %v, %d fragile)\n%s",
					step, slot, len(got), ok1, len(gf), len(want), ok2, len(wf), joinLog(log))
			}
			if reuse {
				incr++
			}
		}
		return ""
	}
	if d := check(-1); d != "" {
		return incr, d
	}
	for s := 0; s < 40; s++ {
		switch k := rng.Intn(10); {
		case k == 0 && main != nil:
			y := float64(rng.Intn(400))
			tr.SetScroll(main, 0, y)
			log = append(log, fmt.Sprintf("step %d: scroll #main to %v", s, y))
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

func joinLog(log []string) string {
	if len(log) > 16 {
		log = log[len(log)-16:]
	}
	var b bytes.Buffer
	for _, l := range log {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

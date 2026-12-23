package layout

import (
	"fmt"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// cardsPage is the shape of the dogfood forced-layout repro: a wrapping
// flex grid of n product cards (about 14 elements each).
func cardsPage(n int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>
body{font:13px sans-serif;margin:8px}
.grid{display:flex;flex-wrap:wrap;gap:8px}
.card{width:220px;border:1px solid #ddd;border-radius:6px;padding:6px}
.card .t{font-weight:bold}.card .p{color:#b12704}.card .row{display:flex;justify-content:space-between}
.card .badge{background:#eee;border-radius:3px;padding:0 4px}
.w{min-height:0}
.res{position:fixed;top:0;right:0;background:#ffc;padding:6px;font:12px monospace;white-space:pre}
</style><div class="res" id="out">results:</div><p>Intro text for the page.</p><div class="grid" id="g">`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `<div class="card w" id="c%d"><div class="t">Item %d</div><div class="row"><span class="p">%d,99 €</span><span class="badge">-%d%%</span></div><div class="row"><span>★★★★☆</span><span>(%d)</span></div><ul><li>a</li><li>b</li></ul><a href="#c%d">link</a><img alt="" width="1" height="1"></div>`, i, i, i%97, i%30, i, i)
	}
	sb.WriteString(`</div>`)
	return sb.String()
}

// incrDoc parses src with an incrementally invalidated resolver (as the
// engine wires it).
func incrDoc(src string) (*dom.Document, *style.Resolver) {
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: 1280, Height: 800, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	return doc, r
}

// BenchmarkForcedLayout: one inline style write on a card, then a layout
// (the forced-layout dogfood repro).
func BenchmarkForcedLayout(b *testing.B) {
	doc, r := incrDoc(cardsPage(1000))
	vp := Viewport{W: 1280, H: 800, DPR: 1}
	t := Layout(doc, r, resource.Null{}, vp)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		el := doc.GetElementByID(fmt.Sprintf("c%d", (i%12)*80))
		el.SetAttribute("style", fmt.Sprintf("min-height:%dpx", 60+i%40))
		t = Relayout(t, doc, r, resource.Null{}, vp)
	}
	b.ReportMetric(float64(t.carried), "carried")
}

// BenchmarkForcedLayoutScratch is BenchmarkForcedLayout without reuse.
func BenchmarkForcedLayoutScratch(b *testing.B) {
	doc, r := incrDoc(cardsPage(1000))
	vp := Viewport{W: 1280, H: 800, DPR: 1}
	t := Layout(doc, r, resource.Null{}, vp)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		el := doc.GetElementByID(fmt.Sprintf("c%d", (i%12)*80))
		el.SetAttribute("style", fmt.Sprintf("min-height:%dpx", 60+i%40))
		t = Layout(doc, r, resource.Null{}, vp)
	}
	_ = t
}

// BenchmarkPaintOnlyChange: a paint-level style change (hover-like
// background color), then a layout.
func BenchmarkPaintOnlyChange(b *testing.B) {
	doc, r := incrDoc(cardsPage(1000))
	vp := Viewport{W: 1280, H: 800, DPR: 1}
	t := Layout(doc, r, resource.Null{}, vp)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		el := doc.GetElementByID(fmt.Sprintf("c%d", (i%12)*80))
		el.SetAttribute("style", fmt.Sprintf("background:#%06x", i*7919%0xffffff))
		t = Relayout(t, doc, r, resource.Null{}, vp)
	}
	b.ReportMetric(float64(t.carried), "carried")
}

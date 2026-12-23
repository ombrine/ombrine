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

// BenchmarkRestylePaint is BenchmarkPaintOnlyChange through the in-place
// path the engine takes for paint-only changes (hover).
func BenchmarkRestylePaint(b *testing.B) {
	doc, r := incrDoc(cardsPage(1000))
	vp := Viewport{W: 1280, H: 800, DPR: 1}
	t := Layout(doc, r, resource.Null{}, vp)
	inPlace := 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		el := doc.GetElementByID(fmt.Sprintf("c%d", (i%12)*80))
		el.SetAttribute("style", fmt.Sprintf("background:#%06x", i*7919%0xffffff))
		if t.RestylePaint([]*dom.Node{el}) {
			inPlace++
		} else {
			t = Relayout(t, doc, r, resource.Null{}, vp)
		}
	}
	b.ReportMetric(float64(inPlace)/float64(b.N), "inplace/op")
}

// scrollPage is the dogfood scroll-linked restyle repro: a scroll handler
// sets a progress bar width, toggles a header class, moves a parallax
// layer and reveals cards (class change: opacity and transform).
func scrollPage(n int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>
*,::before,::after{--u-tx:0;--u-ty:0;--u-rotate:0;--u-scale-x:1;--u-scale-y:1;--u-ring:0 0 #0000;--u-shadow:0 0 #0000;box-sizing:border-box}
body{margin:0;font:15px/1.4 sans-serif}
header{position:sticky;top:0;height:56px;background:#fff;border-bottom:1px solid #ddd;z-index:2;display:flex;align-items:center;padding:0 20px}
header.scrolled{box-shadow:0 2px 8px #0003}
#bar{position:fixed;left:0;top:0;height:3px;background:#36f;width:0;z-index:3}
.card{margin:16px auto;max-width:900px;display:grid;grid-template-columns:120px 1fr;gap:12px;padding:12px;border:1px solid #ddd;border-radius:10px}
.card::before{content:"";display:block;width:120px;height:80px;border-radius:8px;background:linear-gradient(135deg,#9cf,#c9f)}
.card p{margin:0}
.reveal{opacity:0;transform:translateY(20px)}
.reveal.in{opacity:1;transform:none}
.parallax{height:240px;background:linear-gradient(#123,#456);overflow:hidden;position:relative}
.parallax div{position:absolute;left:10%;top:40px;width:80%;height:160px;background:#fc6;border-radius:12px}
</style><div id="bar"></div><header id="h">Scroll me</header><div class="parallax"><div id="px"></div></div><main id="m">`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `<section class="card reveal" id="s%d"><div><h3>Item %d</h3><p>%s</p><p><a href="#">Link</a> <span>tag</span> <span>tag</span> <span>tag</span> <em>emph</em></p></div></section>`,
			i, i, strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore et dolore magna aliqua. ", 2))
	}
	sb.WriteString(`</main>`)
	return sb.String()
}

// BenchmarkScrollLinked is one scroll event of the scroll-linked restyle
// repro followed by the layout it forces.
func BenchmarkScrollLinked(b *testing.B) {
	doc, r := incrDoc(scrollPage(400))
	vp := Viewport{W: 1280, H: 800, DPR: 1}
	t := Layout(doc, r, resource.Null{}, vp)
	bar, h, px := doc.GetElementByID("bar"), doc.GetElementByID("h"), doc.GetElementByID("px")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bar.SetAttribute("style", fmt.Sprintf("width:%d%%", i%100))
		if i%2 == 0 {
			h.SetAttribute("class", "scrolled")
		} else {
			h.SetAttribute("class", "")
		}
		px.SetAttribute("style", fmt.Sprintf("transform:translateY(%dpx)", i%200))
		if s := doc.GetElementByID(fmt.Sprintf("s%d", i%400)); s != nil {
			s.SetAttribute("class", "card reveal in")
		}
		t = Relayout(t, doc, r, resource.Null{}, vp)
	}
	b.ReportMetric(float64(t.carried), "carried")
	b.ReportMetric(float64(t.hits), "hits")
}

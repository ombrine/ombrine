package layout

import (
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
	"browser/svg"
)

// FONT-1 [Critical]: deeply nested display:contents elements must be bounded
// by maxBoxDepth rather than recursing unboundedly until stack overflow.
func TestSec4DisplayContentsDeepBounded(t *testing.T) {
	// Build a 15,000-deep DOM chain directly via DOM API (HTML parser caps
	// markup nesting, whereas JS appendChild creates arbitrarily deep trees).
	doc := html.ParseString(`<!doctype html><style>div{display:contents}</style><body></body>`, html.ParseOptions{})
	cur := doc.Body()
	for i := 0; i < 15000; i++ {
		el := doc.CreateElement("div")
		cur.AppendChild(el)
		cur = el
	}
	cur.AppendChild(doc.CreateTextNode("leaf"))
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	if tr == nil || tr.Root == nil {
		t.Fatal("Layout returned nil")
	}
}

// SVG-1 [High]: nested <foreignObject> -> <svg> -> <use> must not amplify
// exponentially by resetting SVG budgets across the layout boundary.
func TestSec4ForeignObjectExponentialBounded(t *testing.T) {
	// Wire hooks as engine does.
	prevRSVG := RenderSVG
	prevFO := svg.RenderForeignObject
	RenderSVG = func(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, vp geom.Rect) {
		svg.Render(c, root, r, res, vp)
	}
	var foCalls atomic.Int64
	svg.RenderForeignObject = func(c *gfx.Canvas, fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect) {
		foCalls.Add(1)
		PaintForeignObject(c, fo, r, res, box)
	}
	defer func() {
		RenderSVG = prevRSVG
		svg.RenderForeignObject = prevFO
	}()

	// 6 levels x 10 <use> each = 10^6 PaintForeignObject calls if unbudgeted.
	var defs strings.Builder
	for k := 1; k <= 5; k++ {
		fmt.Fprintf(&defs, `<g id="f%d"><foreignObject width="50" height="50"><svg xmlns="http://www.w3.org/2000/svg" width="50" height="50">`, k)
		for j := 0; j < 10; j++ {
			fmt.Fprintf(&defs, `<use href="#f%d"/>`, k+1)
		}
		defs.WriteString(`</svg></foreignObject></g>`)
	}
	defs.WriteString(`<g id="f6"><rect width="10" height="10" fill="red"/></g>`)
	src := fmt.Sprintf(`<!doctype html><body><svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><defs>%s</defs><use href="#f1"/></svg></body>`, defs.String())
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 200, H: 200, DPR: 1})
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	c := gfx.NewCanvas(img)

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		tr.Paint(c, geom.Rect{})
		done <- time.Since(start)
	}()
	select {
	case d := <-done:
		n := foCalls.Load()
		t.Logf("nested foreignObject->svg->use painted in %v (%d PaintForeignObject calls)", d, n)
		if n > 1000 {
			t.Errorf("exponential foreignObject blowup: %d PaintForeignObject calls (> 1000)", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nested foreignObject->svg->use hung (exponential budget reset)")
	}
}

// FONT-12 [High]: white-space:pre tabs and RTL bidiOrder with many empty spans
// must run in linear time.
func TestSec4InlineTabsAndBidiLinear(t *testing.T) {
	// 1. 15,000 tabs in white-space:pre
	src1 := `<pre>` + strings.Repeat("\t", 15000) + `</pre>`
	doc1 := html.ParseString(src1, html.ParseOptions{})
	start := time.Now()
	_ = Layout(doc1, style.NewResolver(doc1), resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	d1 := time.Since(start)
	t.Logf("15k pre tabs layout took %v", d1)
	if d1 > time.Second {
		t.Errorf("15k pre tabs took %v (O(N^2) finishItem/applyTabs)", d1)
	}

	// 2. 10,000 empty spans in RTL nowrap
	src2 := `<div dir="rtl" style="white-space:nowrap">a` + strings.Repeat(`<span></span>`, 10000) + `b</div>`
	doc2 := html.ParseString(src2, html.ParseOptions{})
	start = time.Now()
	_ = Layout(doc2, style.NewResolver(doc2), resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	d2 := time.Since(start)
	t.Logf("10k RTL nowrap empty spans layout took %v", d2)
	if d2 > 2*time.Second {
		t.Errorf("10k RTL nowrap empty spans took %v (O(N^2) bidiOrder)", d2)
	}
}

// FONT-17 [Medium]: generated content from repeated attr() must be bounded.
func TestSec4GenContentBounded(t *testing.T) {
	big := strings.Repeat("A", 32768)
	rep := strings.Repeat("attr(data-x) ", 20) // 640 KiB on one pseudo-element
	src := fmt.Sprintf(`<!doctype html><style>div::before{content: %s}</style><div data-x="%s"></div>`, rep, big)
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	var total int
	var walk func(*Box)
	walk = func(b *Box) {
		total += len(b.text)
		for _, ch := range b.Kids {
			walk(ch)
		}
	}
	walk(tr.Root)
	t.Logf("genContent produced %d bytes of text", total)
	if total > 128<<10 {
		t.Errorf("genContent produced %d bytes (> 128 KiB cap)", total)
	}
}

// Review finding #1: applyTabs must set tab-stop advances on reversed RTL glyph runs.
func TestSec4RTLTabStops(t *testing.T) {
	// RTL sliceGlyphs reverses glyphs into visual order (descending Cluster),
	// while tabWidths populates tabs in ascending byte offset order.
	it := &inlineItem{
		start: 10,
		level: 1,
		glyphs: text.Glyphs{
			{Cluster: 0, Advance: 10},
			{Cluster: 2, Advance: 8}, // tab 1
			{Cluster: 3, Advance: 10},
			{Cluster: 5, Advance: 8}, // tab 2
			{Cluster: 6, Advance: 10},
		},
	}
	lb := &lineBreaker{d: &ifcData{items: []inlineItem{*it}}}
	g := lb.sliceGlyphs(0, 10, 17, true, true)
	tabs := []tabStop{{pos: 12, w: 80}, {pos: 15, w: 64}}
	applyTabs(g, it, tabs)

	// Reversed visual order has clusters [6, 5, 3, 2, 0].
	// Tab 2 (cluster 5) is at index 1; tab 1 (cluster 2) is at index 3.
	if math.Abs(g[1].Advance-64) > 0.01 {
		t.Errorf("RTL tab at cluster 5 got Advance=%v, want 64", g[1].Advance)
	}
	if math.Abs(g[3].Advance-80) > 0.01 {
		t.Errorf("RTL tab at cluster 2 got Advance=%v, want 80", g[3].Advance)
	}
	wantX := 10.0 + 64.0 + 10.0 + 80.0
	if math.Abs(g[4].X-wantX) > 0.01 {
		t.Errorf("RTL final glyph X=%v, want %v", g[4].X, wantX)
	}
}

// Review finding #6: foreignObject depth and nested-call budgets must be
// per-document rather than process-wide so concurrent tabs do not interfere.
func TestSec4ForeignObjectPerDocumentIsolation(t *testing.T) {
	prevRSVG := RenderSVG
	prevFO := svg.RenderForeignObject
	defer func() {
		RenderSVG = prevRSVG
		svg.RenderForeignObject = prevFO
	}()

	// Subtest 1: Tab A sitting inside a foreignObject paint must not cause Tab B's
	// 300 top-level foreignObjects to count as nested calls and drop after 256.
	t.Run("no_cross_tab_nested_drop", func(t *testing.T) {
		inTabA := make(chan struct{})
		releaseTabA := make(chan struct{})
		var tabBInner atomic.Int64

		docA := html.ParseString(`<!doctype html><body><svg xmlns="http://www.w3.org/2000/svg" width="50" height="50"><foreignObject width="50" height="50"><svg id="holdA" xmlns="http://www.w3.org/2000/svg" width="20" height="20"></svg></foreignObject></svg></body>`, html.ParseOptions{})
		var sb strings.Builder
		sb.WriteString(`<!doctype html><body><svg xmlns="http://www.w3.org/2000/svg" width="400" height="400">`)
		for i := 0; i < 300; i++ {
			sb.WriteString(`<foreignObject width="10" height="10"><svg class="leafB" xmlns="http://www.w3.org/2000/svg" width="10" height="10"></svg></foreignObject>`)
		}
		sb.WriteString(`</svg></body>`)
		docB := html.ParseString(sb.String(), html.ParseOptions{})

		RenderSVG = func(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, vp geom.Rect) {
			if root.GetAttr("id") == "holdA" {
				close(inTabA)
				<-releaseTabA
				return
			}
			if root.GetAttr("class") == "leafB" {
				tabBInner.Add(1)
				return
			}
			svg.Render(c, root, r, res, vp)
		}
		svg.RenderForeignObject = PaintForeignObject

		trA := Layout(docA, style.NewResolver(docA), resource.Null{}, Viewport{W: 100, H: 100, DPR: 1})
		trB := Layout(docB, style.NewResolver(docB), resource.Null{}, Viewport{W: 400, H: 400, DPR: 1})

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			trA.Paint(gfx.NewCanvas(image.NewRGBA(image.Rect(0, 0, 100, 100))), geom.Rect{})
		}()
		<-inTabA
		trB.Paint(gfx.NewCanvas(image.NewRGBA(image.Rect(0, 0, 400, 400))), geom.Rect{})
		close(releaseTabA)
		wg.Wait()

		if got := tabBInner.Load(); got != 300 {
			t.Errorf("Tab B painted %d/300 top-level foreignObjects while Tab A was inside PaintForeignObject", got)
		}
	})

	// Subtest 2: > maxForeignDepth concurrent tabs painting foreignObjects must all succeed.
	t.Run("no_cross_tab_depth_block", func(t *testing.T) {
		const nTabs = maxForeignDepth + 4
		var entered atomic.Int32
		allEntered := make(chan struct{})
		var closeOnce sync.Once
		var painted atomic.Int32

		RenderSVG = func(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, vp geom.Rect) {
			if root.GetAttr("class") == "inner" {
				painted.Add(1)
				if entered.Add(1) == nTabs {
					closeOnce.Do(func() { close(allEntered) })
				}
				select {
				case <-allEntered:
				case <-time.After(300 * time.Millisecond):
				}
				return
			}
			svg.Render(c, root, r, res, vp)
		}
		svg.RenderForeignObject = PaintForeignObject

		trees := make([]*Tree, nTabs)
		for i := 0; i < nTabs; i++ {
			d := html.ParseString(`<!doctype html><body><svg xmlns="http://www.w3.org/2000/svg" width="40" height="40"><foreignObject width="40" height="40"><svg class="inner" xmlns="http://www.w3.org/2000/svg" width="20" height="20"></svg></foreignObject></svg></body>`, html.ParseOptions{})
			trees[i] = Layout(d, style.NewResolver(d), resource.Null{}, Viewport{W: 100, H: 100, DPR: 1})
		}
		var wg sync.WaitGroup
		for i := 0; i < nTabs; i++ {
			wg.Add(1)
			go func(tr *Tree) {
				defer wg.Done()
				tr.Paint(gfx.NewCanvas(image.NewRGBA(image.Rect(0, 0, 100, 100))), geom.Rect{})
			}(trees[i])
		}
		wg.Wait()
		if got := painted.Load(); got != nTabs {
			t.Errorf("only %d/%d concurrent tabs painted their foreignObject (global depth collision)", got, nTabs)
		}
	})
}

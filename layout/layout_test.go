package layout

import (
	"fmt"
	"image"
	"math"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

type page struct {
	t   *testing.T
	doc *dom.Document
	tr  *Tree
}

func layoutHTML(t testing.TB, src string, w, h float64) *page {
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: w, H: h, DPR: 1})
	if tr.err != nil {
		t.Errorf("%v", tr.err)
	}
	tt, _ := t.(*testing.T)
	return &page{t: tt, doc: doc, tr: tr}
}

func (p *page) box(id string) geom.Rect {
	n := p.doc.GetElementByID(id)
	if n == nil {
		p.t.Fatalf("no element #%s", id)
	}
	r, ok := p.tr.BorderBox(n)
	if !ok {
		p.t.Fatalf("#%s has no box", id)
	}
	return r
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.51 }

func (p *page) expect(id string, x, y, w, h float64) {
	p.t.Helper()
	r := p.box(id)
	if !near(r.Min.X, x) || !near(r.Min.Y, y) || !near(r.W(), w) || !near(r.H(), h) {
		p.t.Errorf("#%s = (%.2f,%.2f %.2fx%.2f), want (%.2f,%.2f %.2fx%.2f)", id, r.Min.X, r.Min.Y, r.W(), r.H(), x, y, w, h)
	}
}

func (p *page) expectY(id string, y float64) {
	p.t.Helper()
	r := p.box(id)
	if !near(r.Min.Y, y) {
		p.t.Errorf("#%s y = %.2f, want %.2f", id, r.Min.Y, y)
	}
}

const reset = `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} div{box-sizing:content-box}</style>`

func TestBlockWidths(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a style="width:300px;padding:10px;border:5px solid;margin:0 auto"></div>
<div id=b style="margin-left:20px;margin-right:30px;height:10px"></div>
<div id=c style="width:50%;height:10px;box-sizing:border-box;padding:0 10px"></div>
<div id=d style="width:100px;margin-left:auto;height:5px"></div>`, 800, 600)
	p.expect("a", 235, 0, 330, 30)
	p.expect("b", 20, 30, 750, 10)
	p.expect("c", 0, 40, 400, 10)
	p.expect("d", 700, 50, 100, 5)
}

func TestMarginCollapsing(t *testing.T) {
	p := layoutHTML(t, reset+`
<div id=a style="margin-bottom:20px;height:10px"></div>
<div id=b style="margin-top:30px;height:10px"></div>
<div id=p style="margin-top:10px"><div id=c style="margin-top:25px;height:10px"></div></div>
<div id=e style="margin:15px 0"></div>
<div id=f style="margin-top:-5px;height:10px"></div>
<div id=g style="padding-top:1px;margin-top:10px"><div id=h style="margin-top:10px;height:10px"></div></div>
<div id=i style="overflow:hidden;margin-top:0"><div id=j style="margin-top:10px;height:10px"></div></div>
`, 800, 600)
	p.expectY("a", 0)
	p.expectY("b", 40) // max(20,30)
	p.expectY("p", 75) // parent/child collapse: 50 + max(10,25)
	p.expectY("c", 75)
	p.expectY("f", 95)  // empty box e: 85 + collapse(15,15,-5)=10
	p.expectY("g", 115) // 105 + 10
	p.expectY("h", 126) // padding stops collapse
	p.expectY("j", 146) // BFC root: child margin inside (136 + 10)
}

func TestFloats(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:400px">
<div id=l1 style="float:left;width:100px;height:50px"></div>
<div id=l2 style="float:left;width:100px;height:30px"></div>
<div id=r1 style="float:right;width:150px;height:40px"></div>
<div id=l3 style="float:left;width:100px;height:20px"></div>
<div id=cl style="clear:both;height:10px"></div>
<div id=bfc style="overflow:hidden;height:10px"></div>
</div>
<div style="width:400px"><div id=f2 style="float:left;width:300px;height:20px"></div><div id=bfc2 style="overflow:hidden;width:200px;height:10px"></div></div>`, 800, 600)
	p.expect("l1", 0, 0, 100, 50)
	p.expect("l2", 100, 0, 100, 30)
	p.expect("r1", 250, 0, 150, 40)
	p.expect("l3", 100, 30, 100, 20) // does not fit next to l2+r1 (350px), goes below l2
	p.expectY("cl", 50)
	p.expect("bfc", 0, 60, 400, 10)
	p.expect("bfc2", 0, 90, 200, 10) // too wide beside the float: moves below it
}

func lineCount(p *page, id string) int {
	b := p.tr.BoxOf(p.doc.GetElementByID(id))
	if b == nil {
		return -1
	}
	return len(b.lines)
}

func TestLineBreaking(t *testing.T) {
	words := strings.Repeat("word ", 40)
	p := layoutHTML(t, reset+`<p id=a style="width:200px;margin:0">`+words+`</p>
<p id=b style="width:200px;margin:0;white-space:nowrap">`+words+`</p>
<p id=c style="width:200px;margin:0">line<br>break<br><br>x</p>
<p id=d style="width:50px;margin:0;overflow-wrap:anywhere">aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa</p>
<p id=e style="width:200px;margin:0;white-space:pre">a
b
c</p>`, 800, 600)
	if n := lineCount(p, "a"); n < 8 || n > 14 {
		t.Errorf("wrapped paragraph: %d lines", n)
	}
	if h := p.box("a").H(); !near(h, float64(lineCount(p, "a"))*20) {
		t.Errorf("height %.1f for %d lines", h, lineCount(p, "a"))
	}
	if n := lineCount(p, "b"); n != 1 {
		t.Errorf("nowrap: %d lines", n)
	}
	if n := lineCount(p, "c"); n != 4 {
		t.Errorf("br: %d lines", n)
	}
	if n := lineCount(p, "d"); n < 4 {
		t.Errorf("overflow-wrap anywhere: %d lines", n)
	}
	if n := lineCount(p, "e"); n != 3 {
		t.Errorf("pre: %d lines", n)
	}
}

func TestInlineBlockAndVerticalAlign(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=c style="line-height:20px"><span id=ib style="display:inline-block;width:50px;height:50px"></span>x</div>
<div id=c2><span id=t style="display:inline-block;width:10px;height:10px;vertical-align:top"></span><span id=big style="display:inline-block;width:10px;height:60px"></span></div>`, 800, 600)
	ib := p.box("ib")
	c := p.box("c")
	// the inline-block sits on the baseline; the line is taller than 20px
	if !(c.H() > 50) {
		t.Errorf("line height with inline-block: %.1f", c.H())
	}
	if !near(ib.Min.Y, 0) {
		t.Errorf("inline-block top %.1f", ib.Min.Y)
	}
	if r := p.box("t"); !near(r.Min.Y, p.box("c2").Min.Y) {
		t.Errorf("vertical-align:top at %.1f, line top %.1f", r.Min.Y, p.box("c2").Min.Y)
	}
}

func TestTextAlign(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:300px;text-align:center"><span id=s style="display:inline-block;width:100px;height:10px"></span></div>
<div style="width:300px;text-align:right"><span id=r style="display:inline-block;width:100px;height:10px"></span></div>`, 800, 600)
	if r := p.box("s"); !near(r.Min.X, 100) {
		t.Errorf("center: x=%.1f", r.Min.X)
	}
	if r := p.box("r"); !near(r.Min.X, 200) {
		t.Errorf("right: x=%.1f", r.Min.X)
	}
}

func TestAbsolutePositioning(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=cb style="position:relative;width:400px;height:300px;margin:10px;border:5px solid;padding:5px">
<div id=a style="position:absolute;top:10px;left:20px;width:50px;height:50px"></div>
<div id=b style="position:absolute;bottom:10px;right:20px;width:50px;height:50px"></div>
<div id=c style="position:absolute;top:0;left:0;right:0;bottom:0"></div>
<div id=d style="position:absolute;left:0;right:0;width:100px;margin:auto;height:10px"></div>
<div id=e style="position:absolute;width:30px;height:30px"></div>
</div>
<div id=f style="position:fixed;right:0;bottom:0;width:10px;height:10px"></div>`, 800, 600)
	// padding box of cb: x 15..425, y 15..325
	p.expect("a", 35, 25, 50, 50)
	p.expect("b", 355, 265, 50, 50)
	p.expect("c", 15, 15, 410, 310)
	p.expect("d", 170, 20, 100, 10) // centered by auto margins; static top
	p.expect("e", 20, 20, 30, 30)   // static position (content box origin)
	p.expect("f", 790, 590, 10, 10)
}

func TestRelativeAndSticky(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a style="position:relative;left:10px;top:20px;height:10px"></div><div id=b style="height:10px"></div>`, 800, 600)
	p.expect("a", 10, 20, 800, 10)
	p.expectY("b", 10)
}

func TestFlexDistribution(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="display:flex;width:600px">
<div id=a style="flex:1;height:10px"></div><div id=b style="flex:2;height:10px"></div><div id=c style="width:150px;height:10px"></div></div>
<div style="display:flex;width:300px;justify-content:space-between;align-items:center;height:100px">
<div id=d style="width:50px;height:20px"></div><div id=e style="width:50px;height:40px"></div></div>`, 800, 600)
	p.expect("a", 0, 0, 150, 10)
	p.expect("b", 150, 0, 300, 10)
	p.expect("c", 450, 0, 150, 10)
	p.expect("d", 0, 50, 50, 20)
	p.expect("e", 250, 40, 50, 40)
}

func TestGridTracks(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="display:grid;width:620px;grid-template-columns:100px 1fr 2fr;gap:10px;grid-auto-rows:50px">
<div id=a></div><div id=b></div><div id=c></div><div id=d style="grid-column:2 / 4"></div></div>`, 800, 600)
	p.expect("a", 0, 0, 100, 50)
	p.expect("b", 110, 0, 166.67, 50)
	p.expect("c", 286.67, 0, 333.33, 50)
	p.expect("d", 110, 60, 510, 50)
}

func TestTableColumns(t *testing.T) {
	p := layoutHTML(t, reset+`<table style="border-spacing:0;width:400px"><tr>
<td id=a style="width:100px;padding:0">x</td><td id=b style="padding:0">y</td></tr></table>
<table style="border-collapse:collapse"><tr><td id=c style="padding:0;width:50px;border:2px solid">a</td><td id=d style="padding:0;width:60px;border:4px solid">b</td></tr></table>`, 800, 600)
	p.expect("a", 0, 0, 100, 20)
	p.expect("b", 100, 0, 300, 20)
	c, d := p.box("c"), p.box("d")
	if !near(d.Min.X-c.Min.X, c.W()) {
		t.Errorf("collapsed cells overlap/gap: c=%v d=%v", c, d)
	}
}

func TestListMarkersAndCounters(t *testing.T) {
	p := layoutHTML(t, reset+`<ol id=ol start=3><li id=li>a</li><li>b</li></ol>`, 800, 600)
	b := p.tr.BoxOf(p.doc.GetElementByID("li"))
	if b == nil || b.marker() == nil {
		t.Fatal("no marker")
	}
	var txt string
	for _, k := range b.marker().Kids {
		txt += k.text
	}
	if !strings.HasPrefix(txt, "3.") {
		t.Errorf("marker text %q", txt)
	}
}

func TestHitTestAndQueries(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a style="width:100px;height:100px"><a id=link href="x">link</a></div>
<div id=o style="position:absolute;left:200px;top:0;width:50px;height:50px;z-index:1"></div>
<div id=u style="position:absolute;left:210px;top:10px;width:50px;height:50px;pointer-events:none"></div>
<div id=s style="overflow:auto;width:100px;height:50px"><div style="height:500px"></div></div>`, 800, 600)
	if n, _ := p.tr.HitTest(50, 50); n != p.doc.GetElementByID("a") {
		t.Errorf("hit = %v", n)
	}
	if n, _ := p.tr.HitTest(215, 15); n != p.doc.GetElementByID("o") {
		t.Errorf("hit through pointer-events:none = %v", n)
	}
	if l := p.tr.LinkAt(5, 5); l != p.doc.GetElementByID("link") {
		t.Errorf("LinkAt = %v", l)
	}
	if c := p.tr.CursorAt(5, 5); c != "pointer" {
		t.Errorf("cursor %q", c)
	}
	s := p.doc.GetElementByID("s")
	sw, sh, cw, ch := p.tr.ScrollInfo(s)
	// classic 15px scrollbar: clientWidth 85 as in desktop Chrome
	if !near(sh, 500) || !near(ch, 50) || !near(cw, 85) || !near(sw, 85) {
		t.Errorf("ScrollInfo = %v %v %v %v", sw, sh, cw, ch)
	}
	p.tr.SetScroll(s, 0, 1000)
	if x, y := p.tr.ScrollPosition(s); x != 0 || !near(y, 450) {
		t.Errorf("clamped scroll = %v,%v", x, y)
	}
	par, r := p.tr.Offset(p.doc.GetElementByID("o"))
	if !near(r.Min.X, 200) || par == nil || !par.IsHTMLElement("body") {
		t.Errorf("Offset = %v %v", par, r)
	}
}

func TestTransformBorderBox(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a style="width:100px;height:100px;transform:translate(10px,20px) scale(2)"></div>`, 800, 600)
	p.expect("a", -40, -30, 200, 200)
}

func TestPaintSmoke(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="background:linear-gradient(red,blue);border:3px dashed green;border-radius:10px;box-shadow:0 2px 5px black;width:100px;height:50px;opacity:.5;transform:rotate(10deg)">text <b>bold</b></div>
<p style="text-decoration:underline wavy red;text-shadow:1px 1px 2px gray">decorated</p>
<div style="filter:blur(2px) grayscale(1)">filtered</div>`, 300, 200)
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	c := gfx.NewCanvas(img)
	p.tr.Paint(c, geom.RectXYWH(0, 0, 300, 200))
	if p.tr.err != nil {
		t.Error(p.tr.err)
	}
	nonzero := 0
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			nonzero++
		}
	}
	if nonzero < 1000 {
		t.Errorf("painted only %d pixels", nonzero)
	}
}

func TestDeepNesting(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<body>")
	for i := 0; i < 12000; i++ {
		sb.WriteString("<div><span>")
	}
	sb.WriteString("deep")
	p := layoutHTML(t, sb.String(), 800, 600)
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 100, 100))
	p.tr.HitTest(5, 5)
	if p.tr.err != nil {
		t.Error(p.tr.err)
	}
}

func TestHugeValues(t *testing.T) {
	p := layoutHTML(t, `<div style="width:1e30px;height:1e30px;margin:-1e30px;padding:1e20px;border:1e10px solid"></div>
<div style="width:calc(1px/0);line-height:1e9;font-size:1e9px;letter-spacing:1e30px">x y z</div>
<div style="transform:scale(1e30) rotate(1e30deg)">t</div>
<div style="columns:1e9;flex:1e9;grid-template-columns:repeat(100000,1px);display:grid"><i>a</i></div>
<table><tr><td colspan=100000 rowspan=100000>x</td></tr></table>
<div style="box-shadow:0 0 1e9px 1e9px red;border-radius:1e30px;width:10px;height:10px"></div>`, 800, 600)
	w, h := p.tr.DocumentSize()
	if math.IsNaN(w) || math.IsNaN(h) || math.IsInf(w, 0) || math.IsInf(h, 0) {
		t.Errorf("document size %v %v", w, h)
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 200, 200))
	if p.tr.err != nil {
		t.Error(p.tr.err)
	}
}

func articleHTML(n int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{font-family:serif;max-width:700px;margin:auto} p{line-height:1.5} .c{display:flex;gap:4px}</style><body>`)
	count := 0
	for count < n {
		sb.WriteString(`<h2>Section heading</h2><p>Lorem ipsum dolor sit amet, <a href="#">consectetur</a> adipiscing elit, sed do <em>eiusmod tempor</em> incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.</p>`)
		sb.WriteString(`<ul><li>First item</li><li>Second <b>item</b></li></ul><div class=c><span>a</span><span>b</span></div>`)
		count += 12
	}
	return sb.String()
}

func TestPerformance2000Elements(t *testing.T) {
	src := articleHTML(2000)
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	// warm up fonts and styles
	Layout(doc, r, resource.Null{}, Viewport{W: 1024, H: 768, DPR: 1})
	best, calib := time.Hour, time.Hour
	for i := 0; i < 3; i++ {
		if c := perfCalibration(); c < calib {
			calib = c
		}
		start := time.Now()
		Layout(doc, r, resource.Null{}, Viewport{W: 1024, H: 768, DPR: 1})
		if d := time.Since(start); d < best {
			best = d
		}
	}
	// The 100 ms bound holds on an idle machine (calibration loop about
	// perfCalibrationRef). A loaded (or much slower) machine stretches
	// both: the bound scales with the calibration time, and the check is
	// skipped when the machine is more than 4x slower than the reference.
	slow := float64(calib) / float64(perfCalibrationRef)
	t.Logf("2000-element article layout: %v (calibration %v, %.1fx reference)", best, calib, slow)
	if testing.Short() {
		return
	}
	if raceSlowdown == 1 && slow > 4 {
		t.Skipf("machine too loaded for the timing bound (calibration %.1fx reference)", slow)
	}
	limit := 100 * time.Millisecond * raceSlowdown
	if raceSlowdown == 1 && slow > 1 {
		limit = time.Duration(float64(limit) * slow)
	}
	if best > limit {
		t.Errorf("layout took %v (want < %v)", best, limit)
	}
}

// perfCalibrationRef is perfCalibration's time on an idle reference
// machine (Zen3 desktop).
const perfCalibrationRef = 5 * time.Millisecond

var perfSink int

// perfCalibration times a fixed CPU and memory workload (hashing, map and
// slice updates, allocations: roughly what layout does).
func perfCalibration() time.Duration {
	start := time.Now()
	m := make(map[uint32]int, 64)
	var keep [][]byte
	x := uint32(1)
	for j := 0; j < 250000; j++ {
		x = x*1664525 + 1013904223
		m[x>>20] += j
		if j%64 == 0 {
			keep = append(keep, make([]byte, 32+int(x&127)))
		}
	}
	perfSink += len(m) + len(keep)
	return time.Since(start)
}

func BenchmarkLayoutArticle(b *testing.B) {
	src := articleHTML(2000)
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	Layout(doc, r, resource.Null{}, Viewport{W: 1024, H: 768, DPR: 1})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Layout(doc, r, resource.Null{}, Viewport{W: 1024, H: 768, DPR: 1})
	}
}

var _ = fmt.Sprint

// TestDeepDOM builds a 20k-deep DOM directly (the HTML parser caps depth).
func TestDeepDOM(t *testing.T) {
	doc := html.ParseString("<!doctype html><body></body>", html.ParseOptions{})
	cur := doc.Body()
	kinds := []string{"div", "span", "b", "li", "table", "td", "p"}
	for i := 0; i < 20000; i++ {
		e := doc.CreateElement(kinds[i%len(kinds)])
		if i%5 == 0 {
			e.SetAttribute("style", "position:relative;display:flex;transform:rotate(1deg);opacity:.9;float:left")
		}
		cur.AppendChild(e)
		cur = e
	}
	cur.AppendChild(doc.CreateTextNode("deep text"))
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 800, 600))
	tr.HitTest(1, 1)
	tr.BorderBox(cur)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
}

// U+2028/U+2029 are not forced breaks (CSS Text forces breaks only at
// segment breaks; Chromium and Firefox render them as an invisible soft
// wrap opportunity): bsky posts typed on iOS showed extra blank lines.
func TestLineSeparatorNotForcedBreak(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a style="white-space:pre-wrap;width:400px">First line. `+"\u2028\u2028\n\n"+`Second.</div>
<div id=b style="width:400px">First `+"\u2028"+` line</div>
<div id=c style="width:1px">aaa`+"\u2028"+`bbb</div>
<div id=d style="width:1px;white-space:nowrap">aaa`+"\u2029"+`bbb</div>
<span id=e style="white-space:pre">ab</span><br><span id=f style="white-space:pre">a`+"\u2028\u2028"+`b</span>`, 800, 600)
	for _, c := range []struct {
		id string
		h  float64
	}{{"a", 60}, {"b", 20}, {"c", 40}, {"d", 20}} {
		if h := p.box(c.id).H(); !near(h, c.h) {
			t.Errorf("#%s height %.2f, want %.0f", c.id, h, c.h)
		}
	}
	if we, wf := p.box("e").W(), p.box("f").W(); !near(we, wf) {
		t.Errorf("a<LS><LS>b width %.2f, want %.2f (zero-width separators)", wf, we)
	}
}

// CSSOM View rects of an inline split by block-level boxes include the
// anonymous blocks (one rect per run of blocks, root content width,
// border boxes), with empty rects for the empty line fragments around
// them, as Blink reports them (card links on instagram/tiktok were 0 wide).
func TestBlockInInlineClientRects(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} .w{width:300px;margin-bottom:10px}</style>
<div class=w><a id=a><div style="height:100px">card</div></a></div>
<div class=w><a id=d>before<div style="height:50px;margin:10px 20px">x</div>after</a></div>
<div class=w><a id=e><div style="height:30px">x</div><div style="height:30px">y</div></a></div>
<div class=w><a id=f><span><div style="height:40px">x</div></span></a></div>`, 800, 600)
	rects := func(id string) string {
		var sb strings.Builder
		for _, r := range p.tr.ClientRects(p.doc.GetElementByID(id)) {
			fmt.Fprintf(&sb, "[%.0f %.0f %.0f %.0f]", r.Min.X, r.Min.Y, r.W(), r.H())
		}
		return sb.String()
	}
	for _, c := range []struct{ id, want string }{
		{"a", "[0 0 0 0][0 0 300 100][0 100 0 0]"},
		{"e", "[0 230 0 0][0 230 300 60][0 290 0 0]"},
		{"f", "[0 300 0 0][0 300 300 40][0 340 0 0]"},
	} {
		if got := rects(c.id); got != c.want {
			t.Errorf("#%s rects %s, want %s", c.id, got, c.want)
		}
	}
	if got := rects("d"); !strings.Contains(got, "[0 140 300 50]") || strings.Count(got, "[") != 3 {
		t.Errorf("#d rects %s, want line, [0 140 300 50], line", got)
	}
	p.expect("a", 0, 0, 300, 100)
}

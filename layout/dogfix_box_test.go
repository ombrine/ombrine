package layout

import (
	"image"
	"strings"
	"testing"

	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// boxPaintPage paints the whole viewport of p into a new RGBA image.
func boxPaintPage(p *page, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, float64(w), float64(h)))
	return img
}

func rgbAt(img *image.RGBA, x, y int) [3]uint8 {
	i := img.PixOffset(x, y)
	return [3]uint8{img.Pix[i], img.Pix[i+1], img.Pix[i+2]}
}

// Body overflow is propagated to the viewport when the root's overflow is
// visible (CSS Overflow 3 §3.3): the document scrolls, body does not.
func TestBodyOverflowPropagatedToViewport(t *testing.T) {
	cases := map[string]string{
		"height100": `<!doctype html><style>html,body{height:100%}body{margin:0;overflow-y:scroll}</style><body><div style="height:3000px"></div>`,
		"flexroot": `<!doctype html><style>html{display:flex;height:100%}body{display:flex;flex:1 0 auto;min-height:100%;margin:0;overflow-x:auto;overflow-y:scroll}</style>
<body><div style="display:flex;flex-direction:column;flex:1 1 0%"><div style="height:3000px;flex:none"></div></div>`,
		"abspos":      `<!doctype html><style>body{margin:0;overflow-y:scroll}</style><body><div style="position:absolute;top:0;left:0;right:0;height:3000px"></div>`,
		"fixedHidden": `<!doctype html><style>body{margin:0;height:600px;overflow:hidden}</style><body><div style="height:3000px"></div>`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			p := layoutHTML(t, src, 800, 600)
			_, sh, _, _ := p.tr.ScrollInfo(nil)
			if sh < 2999 {
				t.Fatalf("document scroll height %v, want 3000", sh)
			}
			p.tr.SetScroll(nil, 0, 1000)
			if _, y := p.tr.ScrollPosition(nil); y != 1000 {
				t.Errorf("viewport scrollY %v, want 1000", y)
			}
			body := p.doc.Body()
			p.tr.SetScroll(body, 0, 500)
			if _, y := p.tr.ScrollPosition(body); y != 0 {
				t.Errorf("body scrolled to %v: body must not be a scroll container", y)
			}
			if b := p.tr.boxOf[body]; b == nil || b.isScrollContainer() || b.clipsOverflow() {
				t.Errorf("body box still clips its overflow")
			}
		})
	}
	// root overflow not visible: body keeps its own scroller
	p := layoutHTML(t, `<!doctype html><style>html{overflow:hidden;height:100%}body{margin:0;height:100%;overflow-y:scroll}</style><body><div style="height:3000px"></div>`, 800, 600)
	if _, sh, _, _ := p.tr.ScrollInfo(nil); sh != 600 {
		t.Errorf("document scroll height %v, want 600", sh)
	}
	body := p.doc.Body()
	p.tr.SetScroll(body, 0, 500)
	if _, y := p.tr.ScrollPosition(body); y != 500 {
		t.Errorf("body scrollTop %v, want 500", y)
	}
	if p.tr.Root.Style.OverflowY.String() != "hidden" {
		t.Errorf("viewport overflow-y %v, want hidden", p.tr.Root.Style.OverflowY)
	}
}

// A stacking context with a blending descendant is an isolated group: the
// blend mode does not reach the content behind the stacking context.
func TestBlendModeIsolatedByStackingContext(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}.bg{position:relative;width:400px;height:100px;background:#00ff00}
.c{position:absolute;top:0;z-index:1}.t{width:50px;height:50px;background:#808080;mix-blend-mode:plus-lighter}</style>
<div class="bg"><div class="c" style="left:0"><div class="t"></div></div><div class="c" style="left:100px;z-index:auto"><div class="t"></div></div></div>`, 400, 100)
	img := boxPaintPage(p, 400, 100)
	if got := rgbAt(img, 25, 25); got != [3]uint8{0x80, 0x80, 0x80} {
		t.Errorf("isolated tile = %v, want grey", got)
	}
	if got := rgbAt(img, 125, 25); got != [3]uint8{0x80, 0xff, 0x80} {
		t.Errorf("non-isolated tile = %v, want #80ff80", got)
	}
}

// min-width intrinsic keywords and width: stretch on flex items.
func TestFlexItemIntrinsicMinWidthAndStretch(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.f{display:flex;width:500px}.t{flex:1 1 auto}.f span{display:inline-block;width:100px;height:20px}</style>
<div class="f"><div class="t">aaaa bbbb cccc dddd eeee ffff gggg hhhh iiii jjjj kkkk llll mmmm nnnn oooo pppp qqqq rrrr ssss tttt uuuu vvvv</div><div id="b" style="min-width:fit-content"><span></span><span></span><span></span></div></div>
<div class="f"><div class="t">aaaa bbbb cccc dddd eeee ffff gggg hhhh iiii jjjj kkkk llll mmmm nnnn oooo pppp qqqq rrrr ssss tttt uuuu vvvv</div><div id="m" style="min-width:max-content"><span></span><span></span><span></span></div></div>
<div style="display:flex;gap:10px;width:500px;overflow:hidden"><div id="s1" style="min-width:max-content"><div style="width:200px;height:10px"></div></div><div style="min-width:max-content"><div style="width:200px;height:10px"></div></div><div style="min-width:max-content"><div style="width:200px;height:10px"></div></div></div>
<div style="display:flex;width:1000px"><div style="width:80px;flex:none"></div><div style="display:flex;flex:1 1 0%"><div id="st" style="display:flex;width:-webkit-fill-available"><a>x</a></div></div></div>
<div style="display:flex;width:1000px"><div style="width:80px;flex:none"></div><div style="display:flex;flex:1 1 0%"><div id="st2" style="display:flex;width:stretch;margin:0 10px"><a>x</a></div></div></div>
<div style="width:300px"><div id="fl" style="float:left;width:-moz-available;margin-left:20px">x</div></div>`, 1100, 600)
	if w := p.box("b").W(); !near(w, 300) {
		t.Errorf("min-width:fit-content item width %v, want 300", w)
	}
	if w := p.box("m").W(); !near(w, 300) {
		t.Errorf("min-width:max-content item width %v, want 300", w)
	}
	if w := p.box("s1").W(); !near(w, 200) {
		t.Errorf("min-width:max-content slide width %v, want 200", w)
	}
	if w := p.box("st").W(); !near(w, 920) {
		t.Errorf("width:-webkit-fill-available flex item width %v, want 920", w)
	}
	if w := p.box("st2").W(); !near(w, 900) {
		t.Errorf("width:stretch flex item width %v, want 900", w)
	}
	if w := p.box("fl").W(); !near(w, 280) {
		t.Errorf("width:-moz-available float width %v, want 280", w)
	}
}

// content-visibility: hidden skips the contents (size containment: the box
// is laid out empty); auto lays out normally.
func TestContentVisibility(t *testing.T) {
	p := layoutHTML(t, reset+`<style>p{margin:0;height:20px}</style>
<div id="c" style="content-visibility:hidden;padding-bottom:6px;background:#fc0"><p>one</p><p>two</p></div>
<div id="a" style="height:10px"></div>
<div id="au" style="content-visibility:auto"><p>one</p><p>two</p></div>
<span id="i" style="content-visibility:hidden">inline text</span>
<div hidden="until-found" id="u"><p>x</p></div>`, 400, 300)
	p.expect("c", 0, 0, 400, 6)
	p.expectY("a", 6)
	p.expect("au", 0, 16, 400, 40)
	if r := p.box("i"); r.W() < 10 {
		t.Errorf("content-visibility on an inline box must have no effect: width %v", r.W())
	}
	if r := p.box("u"); r.H() != 0 {
		t.Errorf("hidden=until-found height %v, want 0", r.H())
	}
}

// position: sticky on table rows and cells sticks within the table.
func TestStickyTableRowAndCell(t *testing.T) {
	var rows strings.Builder
	for i := 0; i < 100; i++ {
		rows.WriteString("<tr><td>x</td><td>y</td></tr>")
	}
	p := layoutHTML(t, reset+`<style>table{border-collapse:collapse;width:300px}td,th{padding:0;height:20px}
thead tr{position:sticky;top:0}th{background:#dde}td:first-child{position:sticky;left:0}</style>
<div style="height:100px"></div><table><thead><tr id="hr"><th id="h1">h</th><th>g</th></tr></thead><tbody>`+rows.String()+`</tbody></table>`, 400, 300)
	p.tr.SetScroll(nil, 0, 1000)
	for _, id := range []string{"hr", "h1"} {
		r := p.box(id)
		_, sy := p.tr.ScrollPosition(nil)
		if top := r.Min.Y - sy; !near(top, 0) {
			t.Errorf("#%s viewport top %v, want 0 (sticky)", id, top)
		}
	}
	// scrolled past the table: the row stays inside it
	p.tr.SetScroll(nil, 0, 5000)
	r := p.box("hr")
	if r.Max.Y > 100+20*101+0.5 {
		t.Errorf("sticky row bottom %v beyond the table", r.Max.Y)
	}
}

// An inline-block whose percentage height behaves as auto still grows to
// contain its floats (amazon nav strip).
func TestInlineBlockPercentHeightContainsFloat(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><body style="margin:0">
<div id=c2><span id=b style="display:inline-block;height:100%"><b style="float:left;width:50px;height:20px;background:blue"></b></span></div>
<div id=c3 style="height:50px"><span id=d style="display:inline-block;height:100%"><b style="float:left;width:50px;height:20px"></b></span></div>`, 400, 300)
	if h := p.box("b").H(); !near(h, 20) {
		t.Errorf("inline-block height %v, want 20", h)
	}
	if h := p.box("d").H(); !near(h, 50) {
		t.Errorf("definite percentage height %v, want 50", h)
	}
}

func countColor(img *image.RGBA, r image.Rectangle, c [3]uint8) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if rgbAt(img, x, y) == c && img.Pix[img.PixOffset(x, y)+3] == 255 {
				n++
			}
		}
	}
	return n
}

// Form controls and media with appearance: none / no decodable frame.
func TestReplacedAppearanceNoneAndVideo(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}
select{appearance:none;border:0;padding:0;margin:0;background:#fff;color:#0000ff;display:block;width:120px;height:24px}
.r{appearance:none;width:200px;height:4px;background:#00ff00;margin:20px 0;display:block;accent-color:#ff0000;border:0;padding:0}
.card{position:absolute;left:0;top:100px;width:300px;height:100px;background:#12ab34}
video{display:block;width:300px;height:100px}</style>
<select id="s"><option></option></select>
<input class="r" type="range" min="0" max="100" value="50" id="rg">
<div class="card"><video id="v" autoplay muted><source src="x.mp4" type="video/mp4"></video></div>`, 400, 300)
	img := boxPaintPage(p, 400, 300)
	if n := countColor(img, image.Rect(0, 0, 120, 24), [3]uint8{0, 0, 255}); n > 0 {
		t.Errorf("appearance:none select painted %d arrow pixels", n)
	}
	rr := p.box("rg")
	cx, cy := int(rr.Min.X+rr.W()/2), int(rr.Min.Y+rr.H()/2)
	if got := rgbAt(img, cx, cy-6); got != [3]uint8{255, 0, 0} {
		t.Errorf("appearance:none range: no thumb at the value position (got %v)", got)
	}
	if got := rgbAt(img, int(rr.Min.X)+2, cy); got != [3]uint8{0, 255, 0} {
		t.Errorf("appearance:none range: native track painted over the background (got %v)", got)
	}
	if n := countColor(img, image.Rect(0, 100, 300, 200), [3]uint8{0x12, 0xab, 0x34}); n != 300*100 {
		t.Errorf("unplayable video without poster covers the background (%d of %d pixels show it)", n, 300*100)
	}
	if n := p.doc.GetElementByID("v"); p.tr.boxOf[n] == nil {
		t.Fatal("video has no box")
	}
}

// A frame viewport with scrolling=no reserves and paints no scrollbars.
func TestViewportNoScrollbars(t *testing.T) {
	old := ScrollbarSize
	ScrollbarSize = 15
	defer func() { ScrollbarSize = old }()
	src := `<!doctype html><body style="margin:0"><div style="width:310px;height:80px;background:#eef"></div>`
	for _, no := range []bool{false, true} {
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 74, DPR: 1, NoScrollbars: no})
		_, _, cw, _ := tr.ScrollInfo(nil)
		if want := map[bool]float64{false: 285, true: 300}[no]; cw != want {
			t.Errorf("NoScrollbars=%v: viewport client width %v, want %v", no, cw, want)
		}
	}
}

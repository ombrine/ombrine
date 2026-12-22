package layout

import (
	"image"
	"testing"

	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// Regression tests for layout bugs found by the real-site survey
// (HN <center>, debian abspos static position, substack <picture>
// thumbnails, lite.cnn cleared floats, MDN display:contents grid items).

// imgProvider serves one fixed-size raster image for every URL.
type imgProvider struct {
	resource.Null
	img image.Image
}

func (p imgProvider) Image(*dom.Node, string) (image.Image, bool) { return p.img, true }

func layoutHTMLImg(t *testing.T, src string, iw, ih int, w, h float64) *page {
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	tr := Layout(doc, r, imgProvider{img: image.NewRGBA(image.Rect(0, 0, iw, ih))}, Viewport{W: w, H: h, DPR: 1})
	if tr.err != nil {
		t.Errorf("%v", tr.err)
	}
	return &page{t: t, doc: doc, tr: tr}
}

func TestSiteLegacyCenterBlocks(t *testing.T) {
	p := layoutHTML(t, reset+`<center><table id=t width="50%" cellspacing=0 cellpadding=0><tr><td style="height:20px"></td></tr></table></center>
<div align=center><div id=a style="width:300px;height:20px"></div></div>
<div align=center><div><div id=n style="width:200px;height:20px"></div></div></div>
<div style="text-align:-webkit-right"><div id=r style="width:100px;height:20px"></div></div>
<div style="text-align:center"><div id=c style="width:100px;height:20px"></div></div>
<div style="text-align:-webkit-center;width:300px"><div id=o style="width:400px;height:20px"></div></div>
<center><span>in<div id=bi style="width:100px;height:20px"></div>line</span></center>`, 800, 600)
	p.expect("t", 200, 0, 400, 20)
	p.expect("a", 250, 20, 300, 20)
	p.expect("n", 300, 40, 200, 20)
	p.expect("r", 700, 60, 100, 20)
	p.expect("c", 0, 80, 100, 20)
	p.expect("o", 0, 100, 400, 20)
	p.expect("bi", 350, 140, 100, 20)
}

func TestSiteContentsChildrenBlockified(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.k{display:contents}</style>
<div style="display:grid;grid-template-columns:100px 200px 100px;grid-template-areas:'a b c'">
<div class=k><span id=y style="grid-area:b;height:20px"></span><span id=x style="grid-area:c;height:20px"></span></div></div>`, 800, 600)
	p.expect("y", 100, 0, 200, 20)
	p.expect("x", 300, 0, 100, 20)
}

func TestSiteAbsposBlockStaticPosition(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.c{position:relative;width:400px;height:60px}.a{position:absolute;width:30px;height:10px}
i{display:inline-block;width:100px;height:30px;vertical-align:top}</style>
<div class=c>text <div id=b1 class=a></div><span id=i1 class=a></span></div>
<div class=c style="text-align:center"><i></i><a id=b2 class=a style="display:block"></a></div>
<div class=c style="text-align:right"><div id=b3 class=a></div>after</div>`, 800, 600)
	p.expect("b1", 0, 20, 30, 10)
	if r := p.box("i1"); !near(r.Min.Y, 0) || r.Min.X < 20 {
		t.Errorf("inline-level abspos left the line: %v", r)
	}
	p.expect("b2", 0, 90, 30, 10)
	p.expect("b3", 0, 120, 30, 10)
}

func TestSitePercentHeightInInline(t *testing.T) {
	p := layoutHTMLImg(t, reset+`<style>img{display:block;width:100%;height:100%}</style>
<div style="width:160px"><picture><img id=a src=x.png></picture></div>
<div style="width:160px;height:100px"><span><img id=b src=x.png></span></div>
<div style="width:160px;height:60px"><span>t<div id=d style="height:50%"></div></span></div>`, 20, 10, 800, 600)
	p.expect("a", 0, 0, 160, 80)
	p.expect("b", 0, 80, 160, 100)
	p.expect("d", 0, 200, 160, 30)
}

func TestSiteClearFloatBeforeInlineBlock(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:600px;overflow:hidden">
<div id=h style="float:left;width:50%;height:20px"></div><div id=p style="float:left;clear:both;width:50%;height:80px"></div><div id=d style="display:inline-block;width:45%;height:50px"></div></div>`, 800, 600)
	p.expect("h", 0, 0, 300, 20)
	p.expect("p", 0, 20, 300, 80)
	p.expect("d", 300, 0, 270, 50)
}

func TestSiteBlockButtonFitContent(t *testing.T) {
	p := layoutHTML(t, reset+`<style>button{padding:0;border:0;margin:0;font:16px/20px sans-serif}</style>
<button id=a style="display:block">Accept all</button>
<button id=b style="display:block;width:50%">half</button>
<div style="width:300px"><button id=c style="display:block;margin:0 auto">x</button></div>`, 800, 600)
	if r := p.box("a"); r.W() <= 0 || r.W() >= 200 {
		t.Errorf("block button width = %.1f, want fit-content", r.W())
	}
	p.expect("b", 0, 20, 400, 20)
	if r := p.box("c"); !near(r.Min.X+r.W()/2, 150) || r.W() >= 100 {
		t.Errorf("centred block button = %v", r)
	}
}

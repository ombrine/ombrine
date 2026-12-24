package layout

import (
	"image"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// pendingImgRes manages every <img> (ElementImageProvider) without an
// image: those whose id starts with "p" are still loading, the others
// are broken.
type pendingImgRes struct{ resource.Null }

func (pendingImgRes) ElementImage(n *dom.Node) (image.Image, *dom.Document, bool) {
	return nil, nil, true
}

func (pendingImgRes) ElementImageLoading(n *dom.Node) bool {
	id, _ := n.GetAttribute("id")
	return len(id) > 0 && id[0] == 'p'
}

// TestImgPendingNoAltBox: an image that is still loading takes no room
// and paints neither its alt text nor the broken-image frame (Chromium);
// a broken one shows its alt text in a frame.
func TestImgPendingNoAltBox(t *testing.T) {
	src := reset + `<style>img{vertical-align:top;color:#f00}</style>
<div><img id=p1 alt="Group chat that's all fun &amp; games"></div>
<div><img id=p2 alt="Pending sized" width=120 height=40></div>
<div><img id=p3 alt="Pending width" style="width:200px"></div>
<div><img id=b1 alt="Broken alt text"></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), pendingImgRes{}, Viewport{W: 400, H: 300, DPR: 1})
	p := &page{t: t, doc: doc, tr: tr}
	if r := p.box("p1"); r.W() != 0 || r.H() != 0 {
		t.Errorf("pending img = %vx%v, want 0x0", r.W(), r.H())
	}
	p.expect("p2", 0, 20, 120, 40)
	if r := p.box("p3"); r.W() != 200 || r.H() != 0 {
		t.Errorf("pending img with width:200px = %vx%v, want 200x0", r.W(), r.H())
	}
	b := p.box("b1")
	if b.W() < 50 || b.H() < 16 {
		t.Errorf("broken img = %vx%v, want its alt text box", b.W(), b.H())
	}
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 400, 300))
	bg := img.RGBAAt(399, 299)
	painted := func(r geom.Rect) bool {
		for y := int(r.Min.Y); y < int(r.Max.Y); y++ {
			for x := int(r.Min.X); x < int(r.Max.X); x++ {
				if img.RGBAAt(x, y) != bg {
					return true
				}
			}
		}
		return false
	}
	if painted(p.box("p2")) {
		t.Errorf("pending sized img painted its alt text or frame")
	}
	if !painted(b) {
		t.Errorf("broken img painted nothing, want its alt text")
	}
}

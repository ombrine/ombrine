package layout

import (
	"image"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

type mockEmbedFrameProvider struct {
	resource.Null
	allow  bool
	called int
	lastEl *dom.Node
	fill   css.Color
	state  uint64
}

func (m *mockEmbedFrameProvider) PaintFrame(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool {
	m.called++
	m.lastEl = n
	if !m.allow {
		return false
	}
	c.FillRect(content, solid(m.fill))
	return true
}

func (m *mockEmbedFrameProvider) FrameState(n *dom.Node) uint64 {
	return m.state
}

func TestEmbedPaintFrameAndVolatileSig(t *testing.T) {
	doc := html.ParseString(`<!doctype html><style>html,body{margin:0}embed{display:block;width:120px;height:80px}</style><embed id="pdf" type="application/pdf" src="doc.pdf">`, html.ParseOptions{})
	r := style.NewResolver(doc)
	mp := &mockEmbedFrameProvider{
		allow: true,
		fill:  css.Color{R: 0, G: 80, B: 200, A: 255},
		state: 0x11223344,
	}
	tr := Layout(doc, r, mp, Viewport{W: 200, H: 120, DPR: 1})
	if tr.err != nil {
		t.Fatalf("layout: %v", tr.err)
	}

	// Paint: PaintFrame must be invoked for <embed> and fill with blue, not white placeholder.
	img := image.NewRGBA(image.Rect(0, 0, 200, 120))
	c := gfx.NewCanvas(img)
	tr.Paint(c, geom.RectXYWH(0, 0, 200, 120))
	if mp.called == 0 {
		t.Fatalf("PaintFrame was not called for <embed>")
	}
	if mp.lastEl != doc.GetElementByID("pdf") {
		t.Errorf("PaintFrame element = %v, want #pdf", mp.lastEl)
	}
	o := img.PixOffset(60, 40)
	got := [3]uint8{img.Pix[o], img.Pix[o+1], img.Pix[o+2]}
	if got != [3]uint8{0, 80, 200} {
		t.Errorf("center pixel = %v, want [0 80 200]", got)
	}

	// Volatile signature: must reflect FrameStateProvider and change when FrameState changes.
	tr.displayList()
	var embItem *ditem
	for i := range tr.dl.items {
		it := &tr.dl.items[i]
		if it.kind == dReplaced && it.box != nil && it.box.repl != nil && it.box.repl.kind == replEmbed {
			embItem = it
			break
		}
	}
	if embItem == nil {
		t.Fatalf("no replEmbed display item found")
	}
	sig1 := tr.volatileSig(embItem, tr.nextGen())
	if sig1 == 0 {
		t.Fatalf("volatileSig(replEmbed) = 0, want non-zero frameSig")
	}
	mp.state = 0x55667788
	sig2 := tr.volatileSig(embItem, tr.nextGen())
	if sig2 == 0 || sig2 == sig1 {
		t.Errorf("volatileSig did not update with FrameState: sig1=%x sig2=%x", sig1, sig2)
	}

	// Fallback: when PaintFrame returns false, <embed> still paints the white placeholder.
	mp.allow = false
	img2 := image.NewRGBA(image.Rect(0, 0, 200, 120))
	c2 := gfx.NewCanvas(img2)
	tr.Paint(c2, geom.RectXYWH(0, 0, 200, 120))
	o2 := img2.PixOffset(60, 40)
	got2 := [3]uint8{img2.Pix[o2], img2.Pix[o2+1], img2.Pix[o2+2]}
	if got2 != [3]uint8{255, 255, 255} {
		t.Errorf("fallback pixel = %v, want white [255 255 255]", got2)
	}
}

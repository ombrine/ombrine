package layout

import (
	"bytes"
	"fmt"
	"image"
	"strings"
	"testing"

	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// TestHitIndexInverseCache verifies that repeated hit tests at the same scroll
// offset reuse per-group spatial inverses rather than calling queryGen /
// worldMatrix / invertFast on every query, and invalidate on SetScroll.
func TestHitIndexInverseCache(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>html,body{margin:0}.t{width:40px;height:20px;margin:2px}</style>`)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, `<div class=t id=t%d style="transform:translate(%dpx,%dpx) rotate(%ddeg)">x</div>`, i, i%7, i%5, i%15)
	}
	p := layoutHTML(t, sb.String(), 400, 2000)
	tr := p.tr

	// First query builds the index and populates the per-group inverse cache.
	tr.HitTest(10, 10)
	g0 := tr.paintGen
	for i := 0; i < 10; i++ {
		x, y := float64(5+i*3), float64(5+i*25)
		b1, l1, n1 := tr.hitBox(x, y)
		b2, l2, n2 := tr.hitBoxScan(x, y)
		if b1 != b2 || l1 != l2 || n1 != n2 {
			t.Fatalf("query %d (%v,%v): index=(%v,%v,%v) scan=(%v,%v,%v)", i, x, y, b1, l1, n1, b2, l2, n2)
		}
	}
	// Run 10 unclipped queries without calling hitBoxScan (which calls queryGen).
	g1 := tr.paintGen
	for i := 0; i < 10; i++ {
		tr.HitTest(float64(10+i*2), float64(10+i*20))
	}
	if tr.paintGen != g1 {
		t.Errorf("HitTest advanced paintGen from %d to %d (expected cached per-group inverses)", g1, tr.paintGen)
	}
	_ = g0

	// Scroll must invalidate the inverse cache and still agree with hitBoxScan.
	tr.SetScroll(nil, 0, 120)
	for i := 0; i < 10; i++ {
		x, y := float64(10+i*3), float64(10+i*25)
		b1, l1, n1 := tr.hitBox(x, y)
		b2, l2, n2 := tr.hitBoxScan(x, y)
		if b1 != b2 || l1 != l2 || n1 != n2 {
			t.Fatalf("after scroll (%v,%v): index=(%v,%v,%v) scan=(%v,%v,%v)", x, y, b1, l1, n1, b2, l2, n2)
		}
	}
}

type clipCountSink struct {
	fills       int
	clippedFill int
}

func (s *clipCountSink) Fill(p *gfx.Path, rule gfx.FillRule, paint gfx.Paint, st *gfx.VectorState) {
	s.fills++
	if st != nil && st.Clip != nil {
		s.clippedFill++
	}
}
func (s *clipCountSink) Stroke(*gfx.Path, gfx.StrokeStyle, gfx.Paint, *gfx.VectorState)        {}
func (s *clipCountSink) Image(image.Image, geom.Rect, geom.Rect, gfx.Filter, *gfx.VectorState) {}
func (s *clipCountSink) Mask(*image.Alpha, int, int, gfx.Paint, *gfx.VectorState)              {}
func (s *clipCountSink) PushLayer(gfx.LayerOptions, *gfx.VectorState)                          {}
func (s *clipCountSink) PopLayer()                                                             {}

// TestSquareSolidBorderTrapezoids verifies that square non-uniform solid
// borders paint trapezoids directly without ClipPath masks, and produce the
// expected pixels on multi-colored borders and CSS triangles.
func TestSquareSolidBorderTrapezoids(t *testing.T) {
	src := `<!doctype html><style>
html,body{margin:0;background:#fff}
#b{width:60px;height:40px;margin:10px;border-top:10px solid #f00;border-right:10px solid #0f0;border-bottom:10px solid #00f;border-left:10px solid #ff0}
#tri{width:0;height:0;margin:10px;border-left:20px solid transparent;border-right:20px solid transparent;border-bottom:20px solid #f00}
</style><div id=b></div><div id=tri></div>`
	p := layoutHTML(t, src, 200, 200)

	// Vector sink check: square solid borders must emit 0 clipped fills.
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	c := gfx.NewCanvas(img)
	sink := &clipCountSink{}
	c.SetVectorSink(sink)
	p.tr.Paint(c, geom.RectXYWH(0, 0, 200, 200))
	if sink.clippedFill != 0 {
		t.Errorf("square solid borders used %d clipped fills, want 0 (direct trapezoids)", sink.clippedFill)
	}

	// Raster check: each border side has its exact color, and CSS triangle has red apex.
	px := boxPaintPage(p, 200, 200)
	at := func(x, y int) [3]uint8 {
		o := px.PixOffset(x, y)
		return [3]uint8{px.Pix[o], px.Pix[o+1], px.Pix[o+2]}
	}
	// #b is at (10,10) size 80x60 with 10px borders.
	if got := at(50, 15); got != [3]uint8{255, 0, 0} {
		t.Errorf("top border = %v, want red", got)
	}
	if got := at(85, 40); got != [3]uint8{0, 255, 0} {
		t.Errorf("right border = %v, want green", got)
	}
	if got := at(50, 65); got != [3]uint8{0, 0, 255} {
		t.Errorf("bottom border = %v, want blue", got)
	}
	if got := at(15, 40); got != [3]uint8{255, 255, 0} {
		t.Errorf("left border = %v, want yellow", got)
	}
	// Interior is white.
	if got := at(50, 40); got != [3]uint8{255, 255, 255} {
		t.Errorf("interior = %v, want white", got)
	}
	// #tri is at (10,80) size 40x20: bottom-center (30,95) red, top-left (15,82) white.
	if got := at(30, 95); got != [3]uint8{255, 0, 0} {
		t.Errorf("triangle body = %v, want red", got)
	}
	if got := at(15, 82); got != [3]uint8{255, 255, 255} {
		t.Errorf("triangle outside = %v, want white", got)
	}
}

// TestMaskLayerParallel verifies that parallel striped rasterization of large
// CSS mask-image layers produces bit-identical pixels to serial rasterization
// across radial, linear and conic gradients in alpha and luminance modes.
func TestMaskLayerParallel(t *testing.T) {
	src := `<!doctype html><style>
html,body{margin:0;background:#fff}
.m1{width:240px;height:120px;background:#123456;mask-image:radial-gradient(circle at 40% 50%, #000 20%, transparent 90%)}
.m2{width:240px;height:120px;background:#cc3300;mask-image:linear-gradient(45deg, #fff, #888, #000);mask-mode:luminance}
.m3{width:240px;height:120px;background:#22aa44;mask-image:conic-gradient(from 30deg, #000, transparent 70%, #000)}
</style><div class=m1></div><div class=m2></div><div class=m3></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 240, H: 360, DPR: 2}
	tr := Layout(doc, r, resource.Null{}, vp)
	if tr.err != nil {
		t.Fatalf("layout: %v", tr.err)
	}
	render := func(par bool) []byte {
		old := maskParallel
		maskParallel = par
		defer func() { maskParallel = old }()
		img := image.NewRGBA(image.Rect(0, 0, 480, 720))
		c := gfx.NewCanvas(img)
		c.SetTransform(geom.Scale(2, 2))
		tr.Paint(c, geom.RectXYWH(0, 0, 240, 360))
		return img.Pix
	}
	gotPar := render(true)
	gotSer := render(false)
	if !bytes.Equal(gotPar, gotSer) {
		t.Fatalf("parallel mask rasterization differs from serial rasterization")
	}
	// Sanity: the masked gradients actually painted non-white pixels.
	nonWhite := 0
	for i := 0; i < len(gotPar); i += 4 {
		if gotPar[i] != 255 || gotPar[i+1] != 255 || gotPar[i+2] != 255 {
			nonWhite++
		}
	}
	if nonWhite < 10000 {
		t.Errorf("expected masked pixels, got only %d non-white pixels", nonWhite)
	}
}

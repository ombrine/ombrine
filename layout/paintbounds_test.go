package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

// paintWith paints p with canvas transform m (device pixel ratio, scroll)
// and returns the image.
func paintWith(t *testing.T, p *page, w, h int, m geom.Matrix, dirty geom.Rect) *image.RGBA {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := gfx.NewCanvas(img)
	c.SetTransform(m)
	p.tr.Paint(c, dirty)
	if p.tr.err != nil {
		t.Fatalf("paint: %v", p.tr.err)
	}
	return img
}

// maxDiff returns the largest channel difference between a and b and the
// number of pixels that differ by more than tol.
func maxDiff(a, b *image.RGBA, tol int) (int, int) {
	md, n, _ := diffBox(a, b, tol)
	return md, n
}

// diffBox is maxDiff that also returns the bounding box of the differing
// pixels.
func diffBox(a, b *image.RGBA, tol int) (int, int, image.Rectangle) {
	md, n := 0, 0
	var box image.Rectangle
	for i := 0; i < len(a.Pix); i += 4 {
		bad := false
		for k := 0; k < 4; k++ {
			d := int(a.Pix[i+k]) - int(b.Pix[i+k])
			if d < 0 {
				d = -d
			}
			md = max(md, d)
			if d > tol {
				bad = true
			}
		}
		if bad {
			n++
			x, y := (i/4)%a.Rect.Dx(), (i/4)/a.Rect.Dx()
			box = box.Union(image.Rect(x, y, x+1, y+1))
		}
	}
	return md, n, box
}

func inkPixels(img *image.RGBA) int {
	n := 0
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			n++
		}
	}
	return n
}

type paintCase struct {
	name  string
	m     geom.Matrix
	dirty geom.Rect
}

var boundsCases = []paintCase{
	{"dpr1", geom.Identity, geom.RectXYWH(0, 0, 400, 300)},
	{"dpr2", geom.Scale(2, 2), geom.RectXYWH(0, 0, 400, 300)},
	{"scrolled", geom.Translate(0, -37), geom.RectXYWH(0, 37, 400, 300)},
	{"dpr1.5-partial", geom.Scale(1.5, 1.5).Mul(geom.Translate(-13, -21)), geom.RectXYWH(13, 21, 150, 120)},
}

// comparePaint paints src with the optimization (toggled by set) on and
// off and requires identical pixels up to tol.
func comparePaint(t *testing.T, src string, set func(bool), tol int) {
	t.Helper()
	p := layoutHTML(t, src, 400, 300)
	for _, pc := range boundsCases {
		set(false)
		ref := paintWith(t, p, 800, 600, pc.m, pc.dirty)
		set(true)
		got := paintWith(t, p, 800, 600, pc.m, pc.dirty)
		if inkPixels(ref) == 0 {
			t.Fatalf("%s: reference paints nothing", pc.name)
		}
		if md, n, box := diffBox(ref, got, tol); n > 0 {
			t.Errorf("%s: %d pixels differ by more than %d (max %d) in %v", pc.name, n, tol, md, box)
		}
	}
}

func TestBoundedShadowHoleMatchesUnbounded(t *testing.T) {
	defer func() { boundShadowHole = true }()
	src := reset + `<style>div{position:absolute;width:40px;height:24px;background:#fff}</style>
<div style="left:20px;top:20px;box-shadow:0 2px 6px rgba(0,0,0,.5)"></div>
<div style="left:90px;top:20px;border-radius:12px;box-shadow:3px 4px 0 2px red, -5px -6px 10px 4px blue"></div>
<div style="left:170px;top:20px;box-shadow:0 0 30px 8px green, inset 0 0 6px black"></div>
<div style="left:20px;top:110px;transform:rotate(30deg);box-shadow:8px 8px 12px #333"></div>
<div style="left:120px;top:110px;transform:scale(3,.4);box-shadow:4px 10px 6px #a0a"></div>
<div style="left:250px;top:110px;transform:skewX(40deg);border-radius:6px;box-shadow:-10px 5px 4px 3px orange"></div>
<div style="left:300px;top:200px;background:transparent;box-shadow:0 0 50px 20px rgba(0,0,255,.4)"></div>`
	comparePaint(t, src, func(on bool) { boundShadowHole = on }, 1)
}

// Rotated text with text-shadow is left out: shadowRun's whole-pixel
// rounding of the shadow offset depends on the clip box size, so its
// output already varies with the clip (tiles, layers) by a subpixel shift.
func TestBoundedEffectLayersMatchFullLayers(t *testing.T) {
	defer func() { boundEffectLayers = true }()
	src := reset + `<style>.b{position:absolute;width:50px;height:30px}</style>
<div style="position:absolute;left:0;top:0;width:400px;height:300px;background:linear-gradient(90deg,#fc0,#0cf)"></div>
<div class=b style="left:10px;top:10px;background:red;opacity:.5"></div>
<div class=b style="left:80px;top:10px;background:#888;mix-blend-mode:multiply;box-shadow:6px 6px 10px 2px black;outline:4px solid blue;outline-offset:3px"></div>
<div class=b style="left:170px;top:10px;background:green;filter:blur(4px)"></div>
<div class=b style="left:260px;top:10px;background:navy;filter:drop-shadow(12px 9px 4px red) opacity(.8)"></div>
<div class=b style="left:10px;top:90px;opacity:.6;transform:rotate(25deg);background:purple"><span style="font-size:20px">Hi</span></div>
<div class=b style="left:10px;top:150px;opacity:.6"><span style="text-shadow:5px 5px 3px red;font-size:20px">Hi</span></div>
<div class=b style="left:100px;top:90px;opacity:.7;isolation:isolate">
  <div style="opacity:.5;filter:blur(3px);background:#0a0;width:30px;height:20px;margin-left:40px"></div>
  <div style="position:relative;left:60px;top:30px;width:20px;height:20px;background:#f0f;mix-blend-mode:difference"></div>
</div>
<div class=b style="left:220px;top:90px;clip-path:circle(20px);background:orange"></div>
<div class=b style="left:300px;top:90px;opacity:.5">
  <table style="border-collapse:collapse;border:8px solid black"><tr><td style="border:6px solid red">x</td></tr></table>
</div>
<div class=b style="left:10px;top:200px;opacity:.5"><div style="position:fixed;left:350px;top:250px;width:30px;height:30px;background:blue"></div></div>
<div class=b style="left:100px;top:200px;opacity:.8;filter:blur(2px) drop-shadow(-6px 4px 0 black)"><div style="position:relative;left:-30px;top:20px;width:20px;height:20px;background:#c00;transform:rotate(45deg)"></div></div>
<div class=b style="left:200px;top:200px;opacity:.4;mix-blend-mode:screen"></div>`
	comparePaint(t, src, func(on bool) { boundEffectLayers = on }, 1)
}

// TestBoundedEffectLayerIsSmall checks that a small translucent element
// gets a layer about its own size, not the clip box's.
func TestBoundedEffectLayerIsSmall(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="margin:50px;width:20px;height:10px;background:red;opacity:.5;filter:blur(2px)"></div>`, 400, 300)
	pt := &painter{t: p.tr, base: geom.Identity, gen: p.tr.paintGen + 1, items: p.tr.dl.items}
	p.tr.paintGen++
	for i := range pt.items {
		if pt.items[i].kind != dPush {
			continue
		}
		r, has, ok := pt.groupBounds(i)
		if !has || !ok {
			t.Fatalf("group bounds unknown: has=%v ok=%v", has, ok)
		}
		if r.Min.X > 50 || r.Min.Y > 50 || r.Max.X < 70 || r.Max.Y < 60 {
			t.Errorf("bounds %v do not cover the element", r)
		}
		if r.W() > 60 || r.H() > 50 {
			t.Errorf("bounds %v too large", r)
		}
		return
	}
	t.Fatal("no effect group")
}

// TestPseudoBoxOnlyWhenTargeted checks ::before/::after boxes are still
// generated (and only) for elements a rule targets.
func TestPseudoBoxOnlyWhenTargeted(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.x::before{content:"AB";display:block;height:17px} p::after{content:none} .y::after{content:"";display:block;height:9px}</style>
<div id=a class=x></div><div id=b></div><p id=c style="margin:0"></p><div id=d class=y></div><div id=e></div>`, 400, 300)
	p.expect("a", 0, 0, 400, 17)
	p.expectY("b", 17)
	if r := p.box("b"); r.H() != 0 {
		t.Errorf("#b height %v, want 0", r.H())
	}
	if r := p.box("c"); r.H() != 0 {
		t.Errorf("#c height %v, want 0 (content: none)", r.H())
	}
	p.expect("d", 0, 17, 400, 9)
	p.expectY("e", 26)
}

package layout

import (
	"image"
	"testing"
)

// -webkit-text-stroke strokes the glyph outlines (centered on the outline,
// after the fill), -webkit-text-fill-color replaces color for the fill and
// a transparent fill leaves only the outline (netflix rank numerals:
// color:#414141; -webkit-text-stroke:4px #fff).
func TestWebkitTextStroke(t *testing.T) {
	const src = `<!doctype html><style>html,body{margin:0}body{background:#fff;color:#000;font:bold 100px/120px "DejaVu Sans",sans-serif}
div{position:absolute;white-space:nowrap}
#a{left:20px;top:0;color:#414141;-webkit-text-stroke:4px #0000ff}
#b{left:200px;top:0;color:transparent;-webkit-text-stroke:3px #00c000}
#c{left:20px;top:140px;font-size:60px;line-height:80px;color:#ff0000;-webkit-text-fill-color:#c000c0;-webkit-text-stroke:2px #ff8000}
#d{left:400px;top:140px;font-size:60px;line-height:80px;color:#000;-webkit-text-fill-color:transparent;-webkit-text-stroke:3px #00c0c0}
#e{left:20px;top:240px;color:#606060;-webkit-text-stroke:8px #c0c000;paint-order:stroke}
#e2{left:150px;top:240px;color:#606061;-webkit-text-stroke:8px #c0c001}
#f{left:300px;top:240px;color:transparent;-webkit-text-stroke:6px #008000;text-shadow:40px 0 #ff00ff}
#g{left:450px;top:240px;color:transparent;text-shadow:40px 0 #ff00fe}
.k{top:0;color:transparent;background:#0080ff;-webkit-background-clip:text;background-clip:text}
#k1{left:420px;-webkit-text-stroke:12px transparent}
#k2{left:560px;background-color:#0080fe}
</style><div class=k id=k1>O</div><div class=k id=k2>O</div><div id=a>1</div><div id=b>23</div><div id=c>Fill</div><div id=d>Hollow</div>
<div id=e>O</div><div id=e2>O</div><div id=f>O</div><div id=g>O</div>`
	p := layoutHTML(t, src, 700, 400)
	img := boxPaintPage(p, 700, 400)
	exact := func(c [3]uint8) image.Rectangle {
		var r image.Rectangle
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if rgbAt(img, x, y) == c {
					r = r.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		return r
	}
	grow := func(r image.Rectangle, d int) image.Rectangle { return r.Inset(-d) }
	near := func(a, b image.Rectangle, tol int) bool {
		abs := func(v int) int {
			if v < 0 {
				return -v
			}
			return v
		}
		return abs(a.Min.X-b.Min.X) <= tol && abs(a.Min.Y-b.Min.Y) <= tol && abs(a.Max.X-b.Max.X) <= tol && abs(a.Max.Y-b.Max.Y) <= tol
	}

	// #a: the 4px stroke reaches 2px outside the glyph, the fill is cut
	// back 2px inside it (stroke painted over the fill).
	stroke, fill := exact([3]uint8{0, 0, 0xff}), exact([3]uint8{0x41, 0x41, 0x41})
	if stroke.Empty() || fill.Empty() {
		t.Fatalf("#a: stroke %v fill %v: want both painted", stroke, fill)
	}
	if !fill.In(stroke) || !near(grow(fill, 4), stroke, 1) {
		t.Errorf("#a: stroke box %v, fill box %v: want the stroke 4px around the fill", stroke, fill)
	}
	// #b: outline only
	if r := exact([3]uint8{0, 0xc0, 0}); r.Empty() || r.Dx() < 100 {
		t.Errorf("#b: outline-only text painted %v, want two outlined digits", r)
	}
	// #c: -webkit-text-fill-color fills, color is unused
	if r := exact([3]uint8{0xc0, 0, 0xc0}); r.Empty() {
		t.Errorf("#c: -webkit-text-fill-color not painted")
	}
	if r := exact([3]uint8{0xff, 0, 0}); !r.Empty() {
		t.Errorf("#c: color painted at %v despite -webkit-text-fill-color", r)
	}
	if r := exact([3]uint8{0xff, 0x80, 0}); r.Empty() {
		t.Errorf("#c: stroke not painted")
	}
	// #d: transparent fill paints nothing, the stroke does
	if r := exact([3]uint8{0, 0, 0}); !r.Empty() {
		t.Errorf("#d: transparent fill painted color at %v", r)
	}
	if r := exact([3]uint8{0, 0xc0, 0xc0}); r.Empty() {
		t.Errorf("#d: stroke not painted")
	}
	// #e: paint-order:stroke puts the fill over the stroke, so the fill
	// covers the whole glyph (8px wider than with the default order, #e2).
	fe, fe2 := exact([3]uint8{0x60, 0x60, 0x60}), exact([3]uint8{0x60, 0x60, 0x61})
	if fe.Empty() || fe2.Empty() || fe.Dx() < fe2.Dx()+6 {
		t.Errorf("paint-order:stroke fill box %v, default order fill box %v: want the former ~8px wider", fe, fe2)
	}
	// #f: the shadow is cast by the fill shape only (Chromium), not the
	// stroke: same box as the shadow of #g, which has no stroke.
	sf, sg := exact([3]uint8{0xff, 0, 0xff}), exact([3]uint8{0xff, 0, 0xfe})
	if sf.Empty() || sg.Empty() || sf.Dx() != sg.Dx() || sf.Dy() != sg.Dy() {
		t.Errorf("shadow of stroked text %v, of unstroked text %v: want the same size", sf, sg)
	}
	// background-clip:text includes the stroke area, even when the stroke
	// color is transparent (Blink): 12px wider than without a stroke.
	k1, k2 := exact([3]uint8{0, 0x80, 0xff}), exact([3]uint8{0, 0x80, 0xfe})
	if k1.Empty() || k2.Empty() || !near(k1, grow(k2.Add(image.Pt(k1.Min.X+6-k2.Min.X, 0)), 6), 1) {
		t.Errorf("background-clip:text with a 12px stroke %v, without %v: want 6px wider on each side", k1, k2)
	}
}

// Selected stroked text: the ::selection color fills, and an inherited
// currentcolor stroke follows it; an explicit stroke color is kept.
func TestWebkitTextStrokeSelection(t *testing.T) {
	src := `<!doctype html><style>html,body{margin:0}body{background:#fff;font:bold 80px/100px "DejaVu Sans",sans-serif}
::selection{color:#00a000;background:#ffffff}
#a{position:absolute;left:10px;top:0;color:#808080;-webkit-text-stroke:4px currentcolor}
#b{position:absolute;left:10px;top:120px;color:#808080;-webkit-text-stroke:4px #0000c0}
</style><div id=a>O</div><div id=b>O</div>`
	p := layoutHTML(t, src, 300, 240)
	ta, tb := p.doc.GetElementByID("a").FirstChild, p.doc.GetElementByID("b").FirstChild
	p.tr.Selection = &Selection{StartNode: ta, StartOffset: 0, EndNode: tb, EndOffset: 1}
	img := boxPaintPage(p, 300, 240)
	if n := countColor(img, image.Rect(0, 0, 300, 110), [3]uint8{0x80, 0x80, 0x80}); n != 0 {
		t.Errorf("selected text: %d pixels in the unselected fill color", n)
	}
	if n := countColor(img, image.Rect(0, 0, 300, 110), [3]uint8{0, 0xa0, 0}); n == 0 {
		t.Errorf("selected text: ::selection color not painted")
	}
	if n := countColor(img, image.Rect(0, 110, 300, 240), [3]uint8{0, 0, 0xc0}); n == 0 {
		t.Errorf("selected text: explicit stroke color lost")
	}
}

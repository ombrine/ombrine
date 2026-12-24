package layout

import (
	"image"
	"math"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

const emphReset = `<!doctype html><style>body{margin:0;font:20px/40px "DejaVu Sans";color:transparent}</style>`

// One mark per character that takes one: not spaces, punctuation or
// ideographic punctuation; centred on each character's advance.
func TestEmphasisCenters(t *testing.T) {
	p := layoutHTML(t, emphReset+`<div id=a style="text-emphasis:dot red">a.b,c d&#x3001;e&#x3000;f(g)</div>`, 800, 200)
	frs := textFrags(p, "a") // (fallback fonts split the text)
	if len(frs) == 0 {
		t.Fatal("no frags")
	}
	fr := frs[0]
	var xs []float64
	for _, f := range frs {
		emphasisCenters(f, func(x float64) { xs = append(xs, f.x+x) })
	}
	if len(xs) != 7 { // a b c d e f g
		t.Fatalf("%d marks, want 7: %v", len(xs), xs)
	}
	// the first mark is centred on "a"
	if g := fr.glyphs[0]; math.Abs(xs[0]-(fr.x+g.X+g.Advance/2)) > 0.01 {
		t.Errorf("first mark at %.2f, glyph a spans %.2f+%.2f", xs[0], g.X, g.Advance)
	}
	for i := 1; i < len(xs); i++ {
		if xs[i] <= xs[i-1] {
			t.Errorf("marks not in visual order: %v", xs)
		}
	}
	for _, c := range []struct {
		r    rune
		want bool
	}{{'a', true}, {'1', true}, {'+', true}, {'\u65E5', true}, {' ', false}, {'\u00A0', false}, {'\u3000', false},
		{'.', false}, {'-', false}, {'\u3002', false}, {'\u300C', false}, {'\uFF01', false}, {'\t', false}, {0x1361, false}} {
		if got := canTakeEmphasis(c.r); got != c.want {
			t.Errorf("canTakeEmphasis(%U) = %v", c.r, got)
		}
	}
}

// emphRed paints p and returns the rows and the column runs holding
// red mark pixels.
func emphRed(p *page, w, h int) (minY, maxY int, runs int) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, float64(w), float64(h)))
	minY, maxY = h, -1
	cols := make([]bool, w)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := img.PixOffset(x, y)
			if img.Pix[o] > 128 && img.Pix[o+1] < 64 && img.Pix[o+2] < 64 && img.Pix[o+3] > 128 {
				minY, maxY = min(minY, y), max(maxY, y)
				cols[x] = true
			}
		}
	}
	for x := 0; x < w; x++ {
		if cols[x] && (x == 0 || !cols[x-1]) {
			runs++
		}
	}
	return
}

// Marks sit on the font's ascent (over) or below its descent (under):
// 20px DejaVu Sans on a 40px line has its ascent 19px and descent 5px
// around a baseline at 27px.
func TestEmphasisPaintPosition(t *testing.T) {
	p := layoutHTML(t, emphReset+`<div style="text-emphasis:dot red">ab c.</div>`, 200, 60)
	minY, maxY, runs := emphRed(p, 200, 60)
	if runs != 3 {
		t.Errorf("over: %d marks, want 3", runs)
	}
	if !(minY >= 0 && maxY <= 27-19) {
		t.Errorf("over: marks in rows %d..%d, want above the ascent (row 8)", minY, maxY)
	}
	p = layoutHTML(t, emphReset+`<div style="text-emphasis:dot red;text-emphasis-position:under">ab c.</div>`, 200, 60)
	minY, maxY, runs = emphRed(p, 200, 60)
	if runs != 3 {
		t.Errorf("under: %d marks, want 3", runs)
	}
	if !(minY >= 27+5 && maxY < 50) {
		t.Errorf("under: marks in rows %d..%d, want below the descent (row 32)", minY, maxY)
	}
	// none, and an empty string: no marks
	for _, s := range []string{"text-emphasis:none red", "text-emphasis:'' red", "text-emphasis:dot transparent"} {
		p = layoutHTML(t, emphReset+`<div style="`+s+`">ab</div>`, 200, 60)
		if _, _, runs = emphRed(p, 200, 60); runs != 0 {
			t.Errorf("%s: %d marks", s, runs)
		}
	}
}

// Lines move apart where marks overflow the line box (Chromium 156
// values: 20px DejaVu Sans, line-height 20px).
func TestEmphasisLineSpacing(t *testing.T) {
	const two = `<span id=s1>ab</span><br><span id=s2>cd</span><br><span id=s3>ef</span>`
	for _, c := range []struct {
		style      string
		s2, s3, ht float64 // span tops, block height
	}{
		{"", 18, 38, 60},
		{"text-emphasis:dot", 27, 56, 78},
		{"text-emphasis:dot;text-emphasis-position:under", 29, 60, 94},
		{"text-emphasis:dot;line-height:30px", 34, 65, 92},
		{"text-emphasis:dot;line-height:36px", 42, 78, 108},
		{"text-emphasis:dot;text-emphasis-position:under;line-height:30px", 34, 65, 99},
	} {
		p := layoutHTML(t, `<!doctype html><style>body{margin:0}</style><div id=d style='font:20px/20px "DejaVu Sans";`+c.style+`'>`+two+`</div>`, 400, 300)
		d := p.box("d")
		s2, s3 := p.box("s2").Min.Y-d.Min.Y, p.box("s3").Min.Y-d.Min.Y
		if !near(s2, c.s2) || !near(s3, c.s3) || !near(d.H(), c.ht) {
			t.Errorf("%q: spans at %.2f, %.2f, height %.2f; want %.0f, %.0f, %.0f", c.style, s2, s3, d.H(), c.s2, c.s3, c.ht)
		}
	}
}

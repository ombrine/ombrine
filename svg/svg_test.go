package svg

import (
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
	"browser/xml"
)

func parseSVG(t testing.TB, src string) *dom.Document {
	t.Helper()
	doc, err := xml.ParseString(src, xml.Options{ContentType: "image/svg+xml"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return doc
}

func render(t testing.TB, src string, w, h int) *image.RGBA {
	t.Helper()
	return RenderDocument(parseSVG(t, src), w, h, nil)
}

func px(img *image.RGBA, x, y int) color.NRGBA {
	c := img.RGBAAt(x, y)
	if c.A == 0 {
		return color.NRGBA{}
	}
	return color.NRGBA{uint8(uint32(c.R) * 255 / uint32(c.A)), uint8(uint32(c.G) * 255 / uint32(c.A)), uint8(uint32(c.B) * 255 / uint32(c.A)), c.A}
}

func near(a, b color.NRGBA, tol int) bool {
	d := func(x, y uint8) bool { return int(x)-int(y) <= tol && int(y)-int(x) <= tol }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}

func wantPx(t *testing.T, img *image.RGBA, x, y int, want color.NRGBA, tol int) {
	t.Helper()
	if got := px(img, x, y); !near(got, want, tol) {
		t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want)
	}
}

var (
	red   = color.NRGBA{255, 0, 0, 255}
	green = color.NRGBA{0, 128, 0, 255}
	lime  = color.NRGBA{0, 255, 0, 255}
	blue  = color.NRGBA{0, 0, 255, 255}
	black = color.NRGBA{0, 0, 0, 255}
	none  = color.NRGBA{}
)

func feq(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestPathDataGrammar(t *testing.T) {
	cases := []struct {
		d      string
		verbs  string // M L Q C Z
		ok     bool
		lastPt geom.Point
		segs   int
	}{
		{"M10 10 L20 20", "ML", true, geom.Pt(20, 20), 2},
		{"M10,10 20,20 30,10", "MLL", true, geom.Pt(30, 10), 3},
		{"m10 10 10 0 0 10z", "MLLZ", true, geom.Pt(10, 10), 4},
		{"M0 0h10v10H0V0", "MLLLL", true, geom.Pt(0, 0), 5},
		{"M.5.5l.5.5", "ML", true, geom.Pt(1, 1), 2},
		{"M1e1-1e1L-1E+1,1e-0", "ML", true, geom.Pt(-10, 1), 2},
		{"M0 0 a1 1 0 00 1 1", "MC", true, geom.Pt(1, 1), 2},
		{"M0 0 a1 1 0 1110 0", "MCC", true, geom.Pt(10, 0), 2},
		{"M0,0a5,5,0,0,1,10,0", "MCC", true, geom.Pt(10, 0), 2},
		{"M0 0 A0 5 0 0 1 10 10", "ML", true, geom.Pt(10, 10), 2},
		{"M0 0 Q5 5 10 0 T20 0", "MQQ", true, geom.Pt(20, 0), 3},
		{"M0 0 C1 1 2 2 3 3 S5 5 6 6", "MCC", true, geom.Pt(6, 6), 3},
		{"M0 0 L10 10 X 5", "ML", false, geom.Pt(10, 10), 2},
		{"L10 10", "", false, geom.Point{}, 0},
		{"M0 0 L10", "M", false, geom.Pt(0, 0), 1},
		{"M0 0 L10 10,", "ML", false, geom.Pt(10, 10), 2},
		{"M0 0 z 5", "MZ", false, geom.Pt(0, 0), 2},
		{"M 0 0 a 1 1 0 2 0 1 1", "M", false, geom.Pt(0, 0), 1},
		{"", "", true, geom.Point{}, 0},
		{"M0 0 L1 1 M5 5", "MLM", true, geom.Pt(5, 5), 3},
		{"M 10,20 l 5 5 z l 1 1", "MLZML", true, geom.Pt(11, 21), 4},
	}
	for _, c := range cases {
		pd := parsePathData(c.d)
		var vb strings.Builder
		for _, v := range pd.path.Verbs() {
			vb.WriteByte("MLQCZ"[v])
		}
		got := vb.String()
		// Arcs become one or more cubics; compare the prefix kinds.
		if c.verbs != got && !(strings.Contains(c.verbs, "C") && strings.HasPrefix(got, strings.TrimRight(c.verbs, "C"))) {
			t.Errorf("%q: verbs %q, want %q", c.d, got, c.verbs)
		}
		if (pd.errAt < 0) != c.ok {
			t.Errorf("%q: ok=%v (errAt %d), want %v", c.d, pd.errAt < 0, pd.errAt, c.ok)
		}
		if len(pd.segs) != c.segs {
			t.Errorf("%q: %d segs, want %d", c.d, len(pd.segs), c.segs)
		}
		if cp, ok := pd.path.CurrentPoint(); ok && (!feq(cp.X, c.lastPt.X) || !feq(cp.Y, c.lastPt.Y)) {
			t.Errorf("%q: current point %v, want %v", c.d, cp, c.lastPt)
		}
	}
}

func TestPathSmoothReflection(t *testing.T) {
	pd := parsePathData("M0 0 C0 10 10 10 10 0 S20 -10 20 0")
	pts := pd.path.Points()
	// The S command's first control point reflects (10,10) about (10,0).
	if len(pts) < 7 || !pts[4].Eq(geom.Pt(10, -10)) {
		t.Fatalf("reflected control point: %v", pts)
	}
	pd = parsePathData("M0 0 Q10 10 20 0 T40 0")
	pts = pd.path.Points()
	if len(pts) < 5 || !pts[3].Eq(geom.Pt(30, -10)) {
		t.Fatalf("T reflection: %v", pts)
	}
}

func TestParseTransform(t *testing.T) {
	cases := []struct {
		s  string
		m  geom.Matrix
		ok bool
	}{
		{"translate(10)", geom.Translate(10, 0), true},
		{"translate(10,20)", geom.Translate(10, 20), true},
		{" translate( 10 20 ) ", geom.Translate(10, 20), true},
		{"scale(2)", geom.Scale(2, 2), true},
		{"scale(2 3)", geom.Scale(2, 3), true},
		{"rotate(90)", geom.Matrix{A: 0, B: 1, C: -1, D: 0}, true},
		{"rotate(90 10 10)", geom.Matrix{A: 0, B: 1, C: -1, D: 0, E: 20, F: 0}, true},
		{"skewX(45)", geom.Matrix{A: 1, C: 1, D: 1}, true},
		{"skewY(45)", geom.Matrix{A: 1, B: 1, D: 1}, true},
		{"matrix(1 2 3 4 5 6)", geom.Matrix{A: 1, B: 2, C: 3, D: 4, E: 5, F: 6}, true},
		{"translate(10) scale(2)", geom.Matrix{A: 2, D: 2, E: 10}, true},
		{"translate(10),scale(2)", geom.Matrix{A: 2, D: 2, E: 10}, true},
		{"translate(10) , scale(2)", geom.Matrix{A: 2, D: 2, E: 10}, true},
		{"translate (10)", geom.Translate(10, 0), true},
		{"", geom.Identity, true},
		{"rotate(45", geom.Identity, false},
		{"translate(1,)", geom.Identity, false},
		{"scale(1 2 3)", geom.Identity, false},
		{"foo(1)", geom.Identity, false},
		{"translate(10),", geom.Identity, false},
		{"matrix(1 2 3)", geom.Identity, false},
	}
	for _, c := range cases {
		m, ok := parseTransform(c.s)
		if ok != c.ok {
			t.Errorf("%q: ok=%v want %v", c.s, ok, c.ok)
			continue
		}
		for i, v := range []float64{m.A - c.m.A, m.B - c.m.B, m.C - c.m.C, m.D - c.m.D, m.E - c.m.E, m.F - c.m.F} {
			if math.Abs(v) > 1e-9 {
				t.Errorf("%q: got %+v want %+v (component %d)", c.s, m, c.m, i)
				break
			}
		}
	}
}

func TestPreserveAspectRatio(t *testing.T) {
	vb := geom.RectXYWH(0, 0, 10, 10)
	vp := geom.RectXYWH(0, 0, 200, 100)
	cases := []struct {
		par            string
		sx, sy, tx, ty float64
	}{
		{"", 10, 10, 50, 0},
		{"xMidYMid meet", 10, 10, 50, 0},
		{"xMinYMin", 10, 10, 0, 0},
		{"xMaxYMax meet", 10, 10, 100, 0},
		{"xMidYMid slice", 20, 20, 0, -50},
		{"xMinYMin slice", 20, 20, 0, 0},
		{"xMaxYMax slice", 20, 20, 0, -100},
		{"none", 20, 10, 0, 0},
		{"defer xMinYMax", 10, 10, 0, 0},
		{"bogus", 10, 10, 50, 0},
		{"xMidYMid foo", 10, 10, 50, 0},
	}
	for _, c := range cases {
		m := ViewBoxTransform(vb, ParseAspect(c.par), vp)
		if !feq(m.A, c.sx) || !feq(m.D, c.sy) || !feq(m.E, c.tx) || !feq(m.F, c.ty) {
			t.Errorf("%q: got %+v want scale(%v,%v) translate(%v,%v)", c.par, m, c.sx, c.sy, c.tx, c.ty)
		}
	}
	// viewBox with an origin offset.
	m := ViewBoxTransform(geom.RectXYWH(-5, -5, 10, 10), defaultAspect, geom.RectXYWH(0, 0, 100, 100))
	if p := m.Apply(geom.Pt(0, 0)); !feq(p.X, 50) || !feq(p.Y, 50) {
		t.Errorf("origin maps to %v", p)
	}
	if _, st := parseViewBox("0 0 0 10"); st != vbDisabled {
		t.Error("zero viewBox should disable rendering")
	}
	if _, st := parseViewBox("0 0 -1 10"); st != vbNone {
		t.Error("negative viewBox should be ignored")
	}
	if _, st := parseViewBox("0,0,10"); st != vbNone {
		t.Error("short viewBox should be ignored")
	}
}

func TestUnits(t *testing.T) {
	lc := &lenCtx{vpW: 200, vpH: 100, fontSize: 10, rootFontSize: 16, screenW: 1000, screenH: 500}
	cases := []struct {
		s  string
		ax axis
		v  float64
	}{
		{"10", axisX, 10}, {"10px", axisX, 10}, {"1in", axisX, 96}, {"2.54cm", axisX, 96},
		{"25.4mm", axisX, 96}, {"72pt", axisX, 96}, {"6pc", axisX, 96}, {"4Q", axisX, 96.0 / 25.4},
		{"2em", axisX, 20}, {"1rem", axisX, 16}, {"50%", axisX, 100}, {"50%", axisY, 50},
		{"10%", axisOther, math.Sqrt((200*200+100*100)/2.0) / 10}, {"10vw", axisX, 100}, {"10vh", axisX, 50},
		{"1E1", axisX, 10}, {"1em", axisX, 10},
	}
	for _, c := range cases {
		l, ok := parseLength(c.s)
		if !ok {
			t.Errorf("%q: parse failed", c.s)
			continue
		}
		if v := l.resolve(lc, c.ax); math.Abs(v-c.v) > 1e-9 {
			t.Errorf("%q: %v want %v", c.s, v, c.v)
		}
	}
	for _, bad := range []string{"", "px", "10 px", "10foo", "1.2.3"} {
		if _, ok := parseLength(bad); ok {
			t.Errorf("%q: should not parse", bad)
		}
	}
	if l, ok := parseLength("25%"); !ok || l.fraction(lc) != 0.25 {
		t.Error("percentage fraction")
	}
}

func TestBasicRendering(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100">
		<rect x="10" y="10" width="30" height="30" fill="red"/>
		<circle cx="70" cy="70" r="20" fill="blue"/>
		<path d="M50 10 h40 v20 h-40z" fill="lime"/>
	</svg>`, 0, 0)
	if img.Bounds().Dx() != 100 || img.Bounds().Dy() != 100 {
		t.Fatalf("size %v", img.Bounds())
	}
	wantPx(t, img, 25, 25, red, 0)
	wantPx(t, img, 70, 70, blue, 0)
	wantPx(t, img, 70, 20, lime, 0)
	wantPx(t, img, 5, 5, none, 0)
}

func TestPresentationAttributeCascade(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="20">
		<style>.g { fill: green } * { stroke: none } rect.imp { fill: blue !important }</style>
		<rect x="0" width="10" height="10" fill="red" class="g"/>
		<rect x="10" width="10" height="10" fill="lime"/>
		<rect x="20" width="10" height="10" fill="red" style="fill: blue"/>
		<rect x="30" width="10" height="10" class="imp" style="fill: red"/>
		<g fill="blue"><rect x="40" width="10" height="10"/></g>
		<g fill="blue"><rect x="50" width="10" height="10" fill="inherit"/></g>
		<rect x="60" width="10" height="10" fill="bogus"/>
		<rect x="70" width="10" height="10" fill="red; stroke: blue" />
		<g color="lime"><rect x="80" width="10" height="10" fill="currentColor"/></g>
	</svg>`, 0, 0)
	wantPx(t, img, 5, 5, green, 0)
	wantPx(t, img, 15, 5, lime, 0)
	wantPx(t, img, 25, 5, blue, 0)
	wantPx(t, img, 35, 5, blue, 0)
	wantPx(t, img, 45, 5, blue, 0)
	wantPx(t, img, 55, 5, blue, 0)
	wantPx(t, img, 65, 5, black, 0) // invalid value ignored: initial black
	wantPx(t, img, 75, 5, black, 0) // no declaration injection
	wantPx(t, img, 85, 5, lime, 0)
}

func TestGradientInheritance(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="100" height="40">
		<defs>
			<linearGradient id="base" x1="0" x2="0" y1="0" y2="1">
				<stop offset="0.5" stop-color="red"/><stop offset="0.5" stop-color="blue"/>
			</linearGradient>
			<linearGradient id="derived" xlink:href="#base"/>
			<linearGradient id="horiz" href="#derived" x2="1" y2="0"/>
			<linearGradient id="own" href="#base"><stop offset="0" stop-color="lime"/><stop offset="1" stop-color="lime"/></linearGradient>
			<linearGradient id="cyc1" href="#cyc2"><stop offset="0" stop-color="green"/><stop offset="1" stop-color="green"/></linearGradient>
			<linearGradient id="cyc2" href="#cyc1"/>
		</defs>
		<rect width="20" height="40" fill="url(#derived)"/>
		<rect x="20" width="40" height="40" fill="url(#horiz)"/>
		<rect x="60" width="20" height="40" fill="url(#own)"/>
		<rect x="80" width="20" height="40" fill="url(#cyc2)"/>
	</svg>`, 0, 0)
	wantPx(t, img, 10, 5, red, 0) // inherited vertical stops
	wantPx(t, img, 10, 35, blue, 0)
	wantPx(t, img, 25, 20, red, 0) // horizontal from the own x2/y2
	wantPx(t, img, 55, 20, blue, 0)
	wantPx(t, img, 70, 20, lime, 0) // own stops win
	wantPx(t, img, 90, 20, green, 0)
}

func TestGradientUnitsAndSpread(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="20">
		<linearGradient id="u" gradientUnits="userSpaceOnUse" x1="0" x2="100"><stop offset="0.5" stop-color="red"/><stop offset="0.5" stop-color="blue"/></linearGradient>
		<linearGradient id="r" x1="0" x2="0.25" spreadMethod="repeat"><stop offset="0.5" stop-color="red"/><stop offset="0.5" stop-color="blue"/></linearGradient>
		<rect x="40" width="20" height="10" fill="url(#u)"/>
		<rect x="0" y="10" width="100" height="10" fill="url(#r)"/>
	</svg>`, 0, 0)
	wantPx(t, img, 45, 5, red, 0)
	wantPx(t, img, 55, 5, blue, 0)
	wantPx(t, img, 5, 15, red, 0)
	wantPx(t, img, 20, 15, blue, 0)
	wantPx(t, img, 30, 15, red, 0)
}

func TestUseCycleAndBomb(t *testing.T) {
	// Self and mutual recursion must terminate.
	render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="50" height="50">
		<g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g><use id="self" href="#self"/>
		<g id="p"><rect width="10" height="10"/><use href="#p" x="5"/></g>
	</svg>`, 0, 0)
	// A use bomb: 2^30 instances if unbounded.
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:x="http://www.w3.org/1999/xlink" width="100" height="100"><defs><rect id="l0" width="1" height="1"/>`)
	for i := 1; i <= 30; i++ {
		b.WriteString(`<g id="l` + itoa(i) + `"><use x:href="#l` + itoa(i-1) + `"/><use x:href="#l` + itoa(i-1) + `" x="1"/></g>`)
	}
	b.WriteString(`</defs><use href="#l30"/></svg>`)
	start := time.Now()
	render(t, b.String(), 100, 100)
	if d := time.Since(start); d > raceSlowdown*5*time.Second {
		t.Fatalf("use bomb took %v", d)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var s []byte
	for i > 0 {
		s = append([]byte{byte('0' + i%10)}, s...)
		i /= 10
	}
	return string(s)
}

func TestHostileInputsBounded(t *testing.T) {
	inputs := []string{
		// pattern referencing itself through its content
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><pattern id="p" width="10" height="10" patternUnits="userSpaceOnUse"><rect width="10" height="10" fill="url(#p)"/></pattern><rect width="100" height="100" fill="url(#p)"/></svg>`,
		// marker recursion
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><marker id="m"><path d="M0 0 L5 5" stroke="black" marker-end="url(#m)"/></marker><path d="M0 0 L50 50" stroke="black" marker-end="url(#m)" marker-start="url(#m)"/></svg>`,
		// clip-path / mask / filter cycles
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><clipPath id="c" clip-path="url(#c)"><rect width="50" height="50" clip-path="url(#c)"/></clipPath><mask id="m"><rect width="100" height="100" fill="white" mask="url(#m)"/></mask><filter id="f"><feImage href="#r"/></filter><rect id="r" width="100" height="100" clip-path="url(#c)" mask="url(#m)" filter="url(#f)"/></svg>`,
		// huge filter region and blur
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><filter id="f" x="-100000" y="-100000" width="1000000" height="1000000" filterUnits="userSpaceOnUse"><feGaussianBlur stdDeviation="100000"/><feMorphology radius="100000"/><feTurbulence baseFrequency="1" numOctaves="1000"/></filter><rect width="100" height="100" filter="url(#f)"/></svg>`,
		// tiny pattern tiles over a huge area
		`<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200"><pattern id="p" width="0.0001" height="0.0001" patternUnits="userSpaceOnUse"><rect width="1" height="1"/></pattern><rect width="200" height="200" fill="url(#p)" transform="scale(1000)"/></svg>`,
		// huge pattern tile
		`<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200"><pattern id="p" width="1e9" height="1e9" patternUnits="userSpaceOnUse"><rect width="1e9" height="1e9" fill="red"/></pattern><rect width="200" height="200" fill="url(#p)"/></svg>`,
		// absurd dash arrays and stroke widths
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><path d="M0 0 L1e9 1e9" stroke="black" stroke-dasharray="0.00001" stroke-width="1e9"/></svg>`,
		// many nested groups
		`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10">` + strings.Repeat(`<g opacity="0.9">`, 400) + `<rect width="10" height="10"/>` + strings.Repeat(`</g>`, 400) + `</svg>`,
		// deep nested svg viewports with transforms
		`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10">` + strings.Repeat(`<svg viewBox="0 0 1e-300 1e-300">`, 100) + strings.Repeat(`</svg>`, 100) + `</svg>`,
		// text bomb
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><text x="` + strings.Repeat("1 ", 100000) + `" rotate="` + strings.Repeat("5 ", 100000) + `">` + strings.Repeat("x", 100000) + `</text></svg>`,
		// numeric extremes
		`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100" viewBox="0 0 1e308 1e308"><circle r="1e308" cx="-1e308"/><rect width="NaN" height="Infinity"/><path d="M1e400 1e400 L-1e400 0"/></svg>`,
	}
	for i, src := range inputs {
		start := time.Now()
		doc, _ := xml.ParseString(src, xml.Options{})
		RenderDocument(doc, 0, 0, nil)
		t.Logf("input %d: %v", i, time.Since(start))
		if d := time.Since(start); d > raceSlowdown*10*time.Second {
			t.Errorf("input %d took %v", i, d)
		}
	}
}

func TestMarkerVertices(t *testing.T) {
	pd := parsePathData("M0 0 L10 0 L10 10 Z")
	vs := markerVertices(pd.segs)
	if len(vs) != 4 {
		t.Fatalf("%d vertices", len(vs))
	}
	if vs[0].which != 0 || vs[1].which != 1 || vs[3].which != 2 {
		t.Fatalf("vertex kinds %+v", vs)
	}
	// Corner at (10,0): bisector of +x and +y is 45°.
	if a := bisectAngle(vs[1].in, vs[1].out); !feq(a, math.Pi/4) {
		t.Errorf("corner angle %v", a)
	}
	// Closed subpath start: incoming is the closing segment (pointing to
	// -x/-y diagonal), outgoing +x.
	if isZeroVec(vs[0].in) {
		t.Error("closed subpath start should have an incoming direction")
	}
}

func TestHitTestAndBBox(t *testing.T) {
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" width="200" height="100" viewBox="0 0 100 50">
		<rect id="r" x="10" y="10" width="20" height="20" fill="red"/>
		<g transform="translate(50 0)"><circle id="c" cx="10" cy="20" r="10" fill="none" stroke="black" stroke-width="4"/></g>
		<rect id="np" x="70" y="10" width="20" height="20" fill="red" pointer-events="none"/>
		<rect id="hid" x="70" y="30" width="20" height="10" fill="red" visibility="hidden"/>
		<rect id="hidall" x="70" y="30" width="20" height="10" fill="none" visibility="hidden" pointer-events="all"/>
		<a href="#x"><rect id="link" x="0" y="40" width="10" height="10"/></a>
	</svg>`)
	root := doc.DocumentElement()
	rs := style.NewResolver(doc)
	vp := geom.RectXYWH(0, 0, 200, 100)
	check := func(x, y float64, want string) {
		t.Helper()
		n := HitTest(root, rs, vp, geom.Pt(x, y))
		got := ""
		if n != nil {
			got = n.ID()
		}
		if got != want {
			t.Errorf("hit (%v,%v) = %q, want %q", x, y, got, want)
		}
	}
	check(40, 40, "r")       // inside rect (user 20,20)
	check(5, 5, "")          // empty
	check(140, 40, "c")      // circle stroke at user (70,20)
	check(120, 40, "")       // center of circle: fill none → miss
	check(147, 40, "")       // outside the stroke
	check(160, 40, "")       // pointer-events none
	check(160, 70, "hidall") // hidden but pointer-events=all
	if l := LinkAt(root, rs, nil, vp, geom.Pt(10, 90)); l == nil || l.LocalName != "a" {
		t.Errorf("LinkAt = %v", l)
	}
	if b := BBox(doc.GetElementByID("r"), rs); b != geom.RectXYWH(10, 10, 20, 20) {
		t.Errorf("rect bbox %v", b)
	}
	if b := BBox(doc.GetElementByID("c"), rs); !feq(b.Min.X, 0) || !feq(b.W(), 20) {
		t.Errorf("circle bbox %v", b)
	}
	g := doc.GetElementByID("c").Parent
	// getBBox is in the group's own user space (inside its transform).
	if b := BBox(g, rs); !feq(b.Min.X, 0) || !feq(b.W(), 20) {
		t.Errorf("group bbox %v", b)
	}
	m := ScreenCTM(doc.GetElementByID("c"), rs, vp)
	if p := m.Apply(geom.Pt(10, 20)); !feq(p.X, 120) || !feq(p.Y, 40) {
		t.Errorf("screen CTM maps to %v", p)
	}
	if l := TotalLength(doc.GetElementByID("r"), rs); !feq(l, 80) {
		t.Errorf("rect length %v", l)
	}
	if p, ok := PointAtLength(doc.GetElementByID("r"), rs, 30); !ok || !feq(p.X, 30) || !feq(p.Y, 20) {
		t.Errorf("point at length %v", p)
	}
}

func TestIntrinsicSize(t *testing.T) {
	cases := []struct {
		attrs       string
		w, h, ratio float64
		ok          bool
	}{
		{`width="100" height="50"`, 100, 50, 2, true},
		{`width="1in" height="2in"`, 96, 192, 0.5, true},
		{`viewBox="0 0 30 10"`, 0, 0, 3, true},
		{`width="100%" viewBox="0 0 30 10"`, 0, 0, 3, true},
		{`width="60" viewBox="0 0 30 10"`, 60, 0, 3, true},
		{``, 0, 0, 0, false},
	}
	for _, c := range cases {
		doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" `+c.attrs+`/>`)
		w, h, r, ok := IntrinsicSize(doc.DocumentElement(), nil)
		if ok != c.ok || !feq(w, c.w) || !feq(h, c.h) || !feq(r, c.ratio) {
			t.Errorf("%s: got %v %v %v %v", c.attrs, w, h, r, ok)
		}
	}
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 30 10"/>`)
	if w, h := DocumentSize(doc, 0, 0); w != 300 || h != 100 {
		t.Errorf("document size %v %v", w, h)
	}
}

func TestInlineSVGInHTML(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><html><head><style>svg .s { fill: green }</style></head><body style="color: blue">
		<svg width="40" height="20" viewBox="0 0 4 2"><rect class="s" width="2" height="2" fill="red"/><rect x="2" width="2" height="2" fill="currentColor"/></svg>
	</body></html>`, html.ParseOptions{})
	var root *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if root == nil && isSVG(n, "svg") {
			root = n
		}
		return true
	})
	if root == nil {
		t.Fatal("no svg element")
	}
	w, h, _, ok := IntrinsicSize(root, nil)
	if !ok || w != 40 || h != 20 {
		t.Fatalf("intrinsic %v %v %v", w, h, ok)
	}
	img := image.NewRGBA(image.Rect(0, 0, 100, 50))
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Translate(10, 10))
	rs := style.NewResolver(doc)
	Render(c, root, rs, nil, geom.RectXYWH(0, 0, 40, 20))
	wantPx(t, img, 20, 20, green, 0)
	wantPx(t, img, 40, 20, blue, 0)
	wantPx(t, img, 5, 5, none, 0)
	if c.Transform() != geom.Translate(10, 10) {
		t.Error("canvas state not restored")
	}
	if n := HitTest(root, rs, geom.RectXYWH(10, 10, 40, 20), geom.Pt(40, 20)); n == nil || n.LocalName != "rect" {
		t.Errorf("hit = %v", n)
	}
}

func TestClipMaskOpacity(t *testing.T) {
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="20">
		<clipPath id="c"><rect width="5" height="20"/><rect x="15" width="5" height="20"/></clipPath>
		<mask id="m"><rect width="100" height="20" fill="white"/><rect x="45" width="5" height="20" fill="black"/></mask>
		<rect width="20" height="20" fill="red" clip-path="url(#c)"/>
		<rect x="40" width="20" height="20" fill="blue" mask="url(#m)"/>
		<g opacity="0.5"><rect x="70" width="20" height="20" fill="blue"/><rect x="80" width="20" height="20" fill="blue"/></g>
	</svg>`, 0, 0)
	wantPx(t, img, 2, 10, red, 0)
	wantPx(t, img, 10, 10, none, 0)
	wantPx(t, img, 17, 10, red, 0)
	wantPx(t, img, 42, 10, blue, 0)
	wantPx(t, img, 47, 10, none, 0)
	wantPx(t, img, 85, 10, color.NRGBA{0, 0, 255, 128}, 2) // group opacity: no double blending
}

func TestTestdataRenders(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.svg")
	if len(files) == 0 {
		t.Skip("no testdata")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		doc, err := xml.ParseBytes(data, xml.Options{})
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		img := RenderDocument(doc, 0, 0, nil)
		if img.Bounds().Empty() {
			t.Errorf("%s: empty image", f)
		}
		if HasAnimations(doc) {
			for _, at := range []float64{0.5, 2.25, 100} {
				RenderDocumentAt(doc, 0, 0, nil, at)
			}
		}
		if d := time.Since(start); d > raceSlowdown*5*time.Second {
			t.Errorf("%s: took %v", f, d)
		}
	}
}

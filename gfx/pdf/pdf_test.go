package pdf

import (
	"bytes"
	"flag"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

var update = flag.Bool("update", false, "rewrite golden files")

func loadFont(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("font %s: %v", path, err)
	}
	return b
}

func testDB(t testing.TB) *text.FontDB {
	db := text.NewFontDB()
	db.SetSystemFontDirs(nil)
	return db
}

func webFace(t testing.TB, db *text.FontDB, family, path string) text.Face {
	t.Helper()
	f, err := db.AddWebFont(family, loadFont(t, path), text.WebFontDescriptor{})
	if err != nil {
		t.Fatalf("AddWebFont %s: %v", path, err)
	}
	return f
}

func checker(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{200, 30, 30, 255}
			if (x/4+y/4)%2 == 0 {
				c = color.NRGBA{30, 30, 200, uint8(128 + x*127/w)}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// drawSample draws one page exercising every operation kind.
func drawSample(t testing.TB, d *Document) {
	db := testDB(t)
	goFace := db.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	p := d.BeginPage(612, 792)
	c := p.Canvas()

	// paths: fill, even-odd, stroke with dashes, caps, joins
	c.FillRect(geom.RectXYWH(20, 20, 200, 60), gfx.SolidRGBA(240, 200, 0, 255))
	ring := gfx.NewPath()
	ring.Circle(300, 50, 40)
	ring.Circle(300, 50, 20)
	c.Fill(ring, gfx.EvenOdd, gfx.SolidRGBA(0, 128, 0, 200))
	zig := gfx.NewPath()
	zig.MoveTo(380, 20)
	zig.LineTo(420, 80)
	zig.QuadTo(440, 20, 470, 80)
	zig.CubicTo(490, 20, 520, 90, 560, 30)
	c.Stroke(zig, gfx.StrokeStyle{Width: 4, Cap: gfx.RoundCap, Join: gfx.BevelJoin, Dash: []float64{10, 5}}, gfx.SolidRGBA(0, 0, 0, 255))

	// clip (rounded) + transform
	c.Save()
	clip := gfx.NewPath()
	clip.RoundRect(20, 100, 200, 100, gfx.UniformRadii(20))
	c.ClipPath(clip, gfx.NonZero)
	c.Translate(20, 100)
	c.Rotate(0.2)
	c.FillRect(geom.RectXYWH(-20, -20, 120, 160), gfx.SolidRGBA(0, 100, 255, 255))
	c.Restore()

	// gradients
	lg := gfx.NewLinearGradient(240, 100, 440, 100)
	lg.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	lg.AddColorStop(0.5, color.NRGBA{255, 255, 0, 255})
	lg.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
	c.FillRect(geom.RectXYWH(240, 100, 200, 45), lg)
	lr := gfx.NewLinearGradient(240, 150, 280, 150)
	lr.AddColorStop(0, color.NRGBA{0, 0, 0, 255})
	lr.AddColorStop(1, color.NRGBA{0, 0, 0, 0})
	lr.Spread = gfx.SpreadReflect
	c.FillRect(geom.RectXYWH(240, 150, 200, 45), lr)
	rg := gfx.NewRadialGradient(520, 150, 0, 520, 150, 50)
	rg.AddColorStop(0, color.NRGBA{255, 255, 255, 255})
	rg.AddColorStop(1, color.NRGBA{0, 120, 0, 255})
	c.FillRect(geom.RectXYWH(460, 100, 120, 100), rg)
	cg := gfx.NewConicGradient(0, 80, 260)
	cg.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	cg.AddColorStop(0.5, color.NRGBA{0, 255, 0, 255})
	cg.AddColorStop(1, color.NRGBA{255, 0, 0, 255})
	circ := gfx.NewPath()
	circ.Circle(80, 260, 40)
	c.Fill(circ, gfx.NonZero, cg) // raster fallback

	// images: alpha (Flate + SMask), pattern tiles, JPEG passthrough
	img := checker(32, 32)
	c.DrawImage(img, geom.RectXYWH(0, 0, 32, 32), geom.RectXYWH(140, 220, 64, 64), true)
	c.DrawImage(img, geom.RectXYWH(8, 8, 16, 16), geom.RectXYWH(220, 220, 64, 64), false)
	pat := gfx.NewPattern(checker(8, 8), gfx.Repeat)
	c.FillRect(geom.RectXYWH(300, 220, 100, 60), pat)
	var jb bytes.Buffer
	jimg := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range jimg.Pix {
		jimg.Pix[i] = uint8(i * 7)
		if i%4 == 3 {
			jimg.Pix[i] = 255
		}
	}
	jpeg.Encode(&jb, jimg, nil)
	d.opts.JPEGData = func(im image.Image) []byte {
		if im == image.Image(jimg) {
			return jb.Bytes()
		}
		return nil
	}
	c.DrawImage(jimg, geom.RectXYWH(0, 0, 40, 30), geom.RectXYWH(420, 220, 80, 60), true)

	// layers: opacity, blend mode, mask
	c.PushLayer(0.5)
	c.FillRect(geom.RectXYWH(20, 320, 100, 60), gfx.SolidRGBA(255, 0, 0, 255))
	c.FillRect(geom.RectXYWH(60, 340, 100, 60), gfx.SolidRGBA(0, 0, 255, 255))
	c.PopLayer()
	c.PushLayerWith(gfx.LayerOptions{Opacity: 1, Op: gfx.Multiply})
	c.FillRect(geom.RectXYWH(180, 320, 100, 80), gfx.SolidRGBA(0, 200, 200, 255))
	c.PopLayer()
	mask := image.NewAlpha(image.Rect(300, 320, 400, 400))
	for y := 320; y < 400; y++ {
		for x := 300; x < 400; x++ {
			mask.SetAlpha(x, y, color.Alpha{uint8((x - 300) * 255 / 100)})
		}
	}
	c.PushMask(mask)
	c.FillRect(geom.RectXYWH(300, 320, 100, 80), gfx.SolidRGBA(128, 0, 128, 255))
	c.PopMask()
	c.FillMask(mask, 120, 0, gfx.SolidRGBA(0, 0, 0, 255))

	// shadow (raster) under a vector shape
	c.Save()
	c.SetShadow(gfx.Shadow{OffsetX: 4, OffsetY: 4, Blur: 6, Color: color.NRGBA{0, 0, 0, 160}})
	c.FillRect(geom.RectXYWH(20, 420, 120, 40), gfx.SolidRGBA(255, 255, 255, 255))
	c.Restore()

	// text: embedded TrueType (Go fonts), synthetic bold/oblique,
	// gradient paint, stroke
	src := "Hello, PDF world! fi ffl"
	run := text.Shape(goFace, 18, src, text.ShapeOptions{})
	text.DrawTextSource(c, run, src, geom.Pt(160, 450), gfx.SolidRGBA(0, 0, 0, 255))
	webFace(t, db, "Synth", "../text/sfnt/testdata/dejavusub.ttf")
	bold := db.Match([]string{"Synth"}, 700, text.StyleItalic, 100)
	src2 := "AÅöfi Bold italic"
	text.DrawTextSource(c, text.Shape(bold, 18, src2, text.ShapeOptions{}), src2, geom.Pt(160, 480), gfx.SolidRGBA(120, 0, 0, 255))
	g2 := gfx.NewLinearGradient(20, 0, 300, 0)
	g2.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	g2.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
	src3 := "Gradient text"
	text.DrawTextSource(c, text.Shape(goFace, 28, src3, text.ShapeOptions{}), src3, geom.Pt(20, 520), g2)
	text.StrokeText(c, text.Shape(goFace, 28, "Stroked", text.ShapeOptions{}), geom.Pt(300, 520), gfx.StrokeStyle{Width: 1}, gfx.SolidRGBA(0, 0, 0, 255))

	// other font formats when available
	y := 560.0
	for _, ft := range [][2]string{{"../text/sfnt/testdata/dejavusub.ttf", "AÅfiö→€ ÅA"}, {"../text/sfnt/testdata/cidcff.otf", "一二三永語あア한"}, {"../text/sfnt/testdata/seac.otf", "AÁ´AÁ"}} {
		fp := ft[0]
		if _, err := os.Stat(fp); err != nil {
			continue
		}
		f := webFace(t, db, "F"+filepath.Base(fp), fp)
		s := ft[1]
		text.DrawTextSource(c, text.Shape(f, 16, s, text.ShapeOptions{}), s, geom.Pt(20, y), gfx.SolidRGBA(0, 0, 0, 255))
		y += 24
	}

	p.AddLink(geom.RectXYWH(160, 432, 200, 22), "https://example.com/a?b=(c)")
	p.AddLink(geom.RectXYWH(0, 0, 10, 10), "javascript:alert(1)") // dropped
	p.AddInternalLink(geom.RectXYWH(20, 700, 100, 20), "target")
	p.End()
	p2 := d.BeginPage(612, 792)
	text.DrawTextSource(p2.Canvas(), text.Shape(goFace, 14, "Second page target", text.ShapeOptions{}), "Second page target", geom.Pt(40, 100), nil)
	d.AddDestination("target", 1, 80)
}

func renderSample(t testing.TB) []byte {
	var b bytes.Buffer
	d := New(&b, Options{Title: "Sample – test", Producer: "browser-go", Lang: "en"})
	drawSample(t, d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSampleDocument(t *testing.T) {
	data := renderSample(t)
	objs := checkPDF(t, data)
	all := func(re string) int {
		n := 0
		r := regexp.MustCompile(re)
		for _, o := range objs {
			n += len(r.FindAll(o, -1))
		}
		return n
	}
	for _, want := range []struct {
		re   string
		what string
	}{
		{`/Subtype/CIDFontType2`, "TrueType CID font"},
		{`/FontFile2 `, "embedded TrueType"},
		{`/ToUnicode `, "ToUnicode"},
		{`/ShadingType 2`, "axial shading"},
		{`/ShadingType 3`, "radial shading"},
		{`/Filter/DCTDecode`, "JPEG passthrough"},
		{`/SMask `, "soft mask"},
		{`/Group<</S/Transparency/I true`, "transparency group"},
		{`/BM/Multiply`, "blend mode"},
		{`/S/URI/URI\(https://example.com/a\?b=\\\(c\\\)\)`, "URI link"},
		{`/Dest/target`, "internal link"},
		{`/Dests<</target\[`, "named destination"},
		{`\nW n`, "clip"},
		{`\] 0 d`, "dash"},
		{`7 Tr`, "text clip for gradient text"},
		{`2 Tr`, "synthetic bold"},
	} {
		if all(want.re) == 0 {
			t.Errorf("missing %s (%s)", want.what, want.re)
		}
	}
	if all(`javascript`) != 0 {
		t.Error("javascript: link kept")
	}
	// ToUnicode maps the text
	if all(`<0048>`) == 0 { // "H"
		t.Error("ToUnicode has no H")
	}
	if all(`<00660069>|<0066><0069>`) == 0 {
		t.Log("no fi mapping (ligature not formed?)")
	}
	if out := os.Getenv("PDF_DEMO_OUT"); out != "" {
		os.WriteFile(out, data, 0o644)
	}
}

func TestGolden(t *testing.T) {
	data := renderSample(t)
	again := renderSample(t)
	if !bytes.Equal(data, again) {
		t.Fatal("output is not deterministic")
	}
	path := filepath.Join("testdata", "sample.pdf")
	if *update {
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no golden (run with -update): %v", err)
	}
	if !bytes.Equal(want, data) {
		t.Errorf("output differs from %s (%d vs %d bytes); run go test -update after checking it", path, len(data), len(want))
	}
}

func TestEmptyDocument(t *testing.T) {
	var b bytes.Buffer
	d := New(&b, Options{})
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	objs := checkPDF(t, b.Bytes())
	found := false
	for _, o := range objs {
		if bytes.Contains(o, []byte("/Count 1")) {
			found = true
		}
	}
	if !found {
		t.Error("empty document should have one page")
	}
}

func TestHostile(t *testing.T) {
	var b bytes.Buffer
	d := New(&b, Options{})
	p := d.BeginPage(math.NaN(), 1e30)
	c := p.Canvas()
	nan := math.NaN()
	bad := gfx.NewPath()
	bad.MoveTo(nan, 1e300)
	bad.LineTo(1e30, -1e30)
	bad.CubicTo(math.Inf(1), 0, 0, math.Inf(-1), 5, 5)
	c.Fill(bad, gfx.NonZero, gfx.SolidRGBA(1, 2, 3, 255))
	c.Stroke(bad, gfx.StrokeStyle{Width: 1e30, Dash: []float64{1e-300, nan}}, nil)
	c.SetTransform(geom.Matrix{A: nan, D: 1e300})
	c.FillRect(geom.RectXYWH(0, 0, 10, 10), gfx.SolidRGBA(0, 0, 0, 255))
	c.SetTransform(geom.Identity)
	// deep layers and clips, unbalanced
	for i := 0; i < 500; i++ {
		c.PushLayer(0.9)
		c.ClipRect(geom.RectXYWH(float64(i), 0, 100, 100))
	}
	c.FillRect(geom.RectXYWH(0, 0, 50, 50), gfx.SolidRGBA(0, 0, 0, 255))
	for i := 0; i < 600; i++ {
		c.PopLayer()
	}
	// gradients with hostile stops/spreads
	g := gfx.NewLinearGradient(0, 0, 1e-9, 0)
	g.Spread = gfx.SpreadRepeat
	g.AddColorStop(nan, color.NRGBA{1, 2, 3, 4})
	c.FillRect(geom.RectXYWH(0, 0, 500, 500), g)
	g2 := gfx.NewLinearGradient(0, 0, 0.001, 0)
	g2.Spread = gfx.SpreadReflect
	g2.AddColorStop(0, color.NRGBA{1, 2, 3, 255})
	g2.AddColorStop(1, color.NRGBA{100, 2, 3, 255})
	c.FillRect(geom.RectXYWH(0, 0, 500, 500), g2)
	r := gfx.NewRadialGradient(0, 0, -5, nan, 0, 1e300)
	c.FillRect(geom.RectXYWH(0, 0, 500, 500), r)
	// enormous glyph run with odd values
	db := testDB(t)
	face := db.Match([]string{"serif"}, 400, text.StyleNormal, 100)
	run := text.Shape(face, 12, strings.Repeat("x", 20000), text.ShapeOptions{})
	run[3].Size = nan
	run[4].X = math.Inf(1)
	run[5].Face = nil
	text.DrawTextSource(c, run, "mismatched source", geom.Pt(0, 100), nil)
	// shadow with absurd values
	c.SetShadow(gfx.Shadow{OffsetX: 1e9, Blur: 1e9, Color: color.Black})
	c.FillRect(geom.RectXYWH(0, 0, 10, 10), nil)
	c.SetShadow(gfx.Shadow{})
	// images: zero size, huge sub-rect
	c.DrawImage(image.NewRGBA(image.Rect(0, 0, 0, 0)), geom.RectXYWH(0, 0, 1, 1), geom.RectXYWH(0, 0, 1, 1), true)
	c.DrawImage(checker(4, 4), geom.RectXYWH(-1e30, 0, 2e30, 1), geom.RectXYWH(0, 0, 100, 100), true)
	p.AddLink(geom.Rect{Min: geom.Pt(nan, 0), Max: geom.Pt(1, 1)}, "https://x")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	checkPDF(t, b.Bytes())
}

func TestPageLimit(t *testing.T) {
	var b bytes.Buffer
	d := New(&b, Options{})
	for i := 0; i < 5; i++ {
		d.BeginPage(100, 100)
	}
	if d.PageCount() != 5 {
		t.Fatalf("pages = %d", d.PageCount())
	}
	d.Close()
	checkPDF(t, b.Bytes())
}

func TestFnum(t *testing.T) {
	for v, want := range map[float64]string{0: "0", -0.00001: "0", 1.5: "1.5", 2.25: "2.25", 1e9: "10000000", -3: "-3", 0.1234567: "0.1235"} {
		if got := fnum(v); got != want {
			t.Errorf("fnum(%v) = %q, want %q", v, got, want)
		}
	}
	if fnum(math.NaN()) != "0" {
		t.Error("NaN")
	}
}

func TestPDFString(t *testing.T) {
	if got := pdfString("a(b)\\"); got != `(a\(b\)\\)` {
		t.Errorf("got %s", got)
	}
	if got := pdfString("é"); got != "<FEFF00E9>" {
		t.Errorf("got %s", got)
	}
	if got := pdfName("a b/c"); got != "/a#20b#2Fc" {
		t.Errorf("got %s", got)
	}
}

func TestHugePage(t *testing.T) {
	var b bytes.Buffer
	d := New(&b, Options{})
	p := d.BeginPage(14400, 14400)
	c := p.Canvas()
	cl := gfx.NewPath()
	cl.RoundRect(10, 10, 5000, 5000, gfx.UniformRadii(40))
	c.ClipPath(cl, gfx.NonZero)
	c.PushLayer(0.5)
	c.FillRect(geom.RectXYWH(0, 0, 19000, 19000), gfx.SolidRGBA(0, 0, 255, 255))
	_ = c.Target()
	c.PopLayer()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	checkPDF(t, b.Bytes())
}

func TestType3Fallback(t *testing.T) {
	db := testDB(t)
	f := webFace(t, db, "Var", "../text/testdata/otvar_hvar.ttf")
	inst := text.Instance(f, []text.Variation{{Tag: "wght", Value: 900}})
	var b bytes.Buffer
	d := New(&b, Options{})
	p := d.BeginPage(300, 200)
	src := "ABOCE AB"
	text.DrawTextSource(p.Canvas(), text.Shape(inst, 30, src, text.ShapeOptions{}), src, geom.Pt(10, 60), nil)
	text.DrawTextSource(p.Canvas(), text.Shape(f, 30, src, text.ShapeOptions{}), src, geom.Pt(10, 120), nil)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	objs := checkPDF(t, b.Bytes())
	var t3, cid, tu bool
	for _, o := range objs {
		t3 = t3 || bytes.Contains(o, []byte("/Subtype/Type3"))
		cid = cid || bytes.Contains(o, []byte("/Subtype/CIDFontType2"))
		tu = tu || bytes.Contains(o, []byte("<41><0041>")) || bytes.Contains(o, []byte("<00><0041>"))
	}
	if !t3 || !cid {
		t.Errorf("type3=%v cid=%v, want both (instance vs default)", t3, cid)
	}
	if !tu {
		t.Error("Type 3 ToUnicode lacks A")
	}
	if out := os.Getenv("PDF_DEMO_OUT"); out != "" {
		os.WriteFile(out+".t3.pdf", b.Bytes(), 0o644)
	}
}

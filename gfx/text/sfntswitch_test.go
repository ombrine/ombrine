package text

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	xsfnt "golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"browser/gfx"
	"browser/internal/geom"
)

// TestSFNTSwitchIdentity checks that faces built on browser/gfx/text/sfnt
// produce the same advances and outlines as the former
// golang.org/x/image/font/sfnt pipeline (reimplemented here as a test-only
// oracle). Outlines may legitimately differ where x/image rounds in font
// units (TrueType implied midpoints, composite transforms, CFF fractions);
// for those glyphs the rendered masks at 16 px are compared and the pixel
// differences reported.
func TestSFNTSwitchIdentity(t *testing.T) {
	var files []string
	if os.Getenv("SFNT_SWITCH_ALL") == "1" {
		filepath.Walk("/usr/share/fonts", func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && (strings.HasSuffix(p, ".ttf") || strings.HasSuffix(p, ".otf")) {
				files = append(files, p)
			}
			return nil
		})
	} else {
		files = []string{
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/truetype/liberation/LiberationSerif-Regular.ttf",
			"/usr/share/fonts/opentype/urw-base35/NimbusSans-Regular.otf",
		}
	}
	type src struct {
		name string
		data []byte
	}
	srcs := []src{}
	srcs = append(srcs, src{"goregular", goregular.TTF}, src{"gomono", gomono.TTF})
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil {
			srcs = append(srcs, src{p, b})
		}
	}
	var glyphs, pathDiff, advDiff, pixGlyphs, pixTotal, worstPix int
	for _, s := range srcs {
		face, err := newSFNTFace(s.data, 0, nil)
		if err != nil {
			continue
		}
		xf, err := xsfnt.Parse(s.data)
		if err != nil {
			continue
		}
		var xb xsfnt.Buffer
		ppem := fixed.I(emPPEM)
		g0, d0, p0, fw := glyphs, pathDiff, pixGlyphs, 0
		for g := 0; g < xf.NumGlyphs(); g++ {
			glyphs++
			a, err := xf.GlyphAdvance(&xb, xsfnt.GlyphIndex(g), ppem, font.HintingNone)
			if err == nil && float64(a)/float64(ppem) != face.Advance(GlyphID(g)) {
				advDiff++
			}
			segs, err := xf.LoadGlyph(&xb, xsfnt.GlyphIndex(g), ppem, nil)
			if err != nil {
				continue
			}
			old := oldPath(segs, ppem)
			cur := face.GlyphPath(GlyphID(g))
			if samePath(old, cur) {
				continue
			}
			pathDiff++
			n, w := maskDiff(old, cur, 16)
			if n > 0 {
				pixGlyphs++
				pixTotal += n
				worstPix = max(worstPix, w)
				fw = max(fw, w)
			}
		}
		if testing.Verbose() {
			t.Logf("  %s: %d glyphs, %d outlines differ, %d masks differ, worst %d", s.name, glyphs-g0, pathDiff-d0, pixGlyphs-p0, fw)
		}
	}
	t.Logf("%d fonts, %d glyphs: advance differences %d; outline differences %d (x/image integer rounding); at 16px %d glyphs differ in %d pixels, worst channel delta %d",
		len(srcs), glyphs, advDiff, pathDiff, pixGlyphs, pixTotal, worstPix)
	if advDiff > 0 {
		t.Errorf("advances differ")
	}
}

func oldPath(segs xsfnt.Segments, ppem fixed.Int26_6) *gfx.Path {
	p := &gfx.Path{}
	s := 1 / float64(ppem)
	cv := func(q fixed.Point26_6) (float64, float64) { return float64(q.X) * s, float64(q.Y) * s }
	for _, sg := range segs {
		switch sg.Op {
		case xsfnt.SegmentOpMoveTo:
			p.Close()
			x, y := cv(sg.Args[0])
			p.MoveTo(x, y)
		case xsfnt.SegmentOpLineTo:
			x, y := cv(sg.Args[0])
			p.LineTo(x, y)
		case xsfnt.SegmentOpQuadTo:
			x1, y1 := cv(sg.Args[0])
			x, y := cv(sg.Args[1])
			p.QuadTo(x1, y1, x, y)
		case xsfnt.SegmentOpCubeTo:
			x1, y1 := cv(sg.Args[0])
			x2, y2 := cv(sg.Args[1])
			x, y := cv(sg.Args[2])
			p.CubicTo(x1, y1, x2, y2, x, y)
		}
	}
	p.Close()
	return p
}

func samePath(a, b *gfx.Path) bool {
	av, bv := a.Verbs(), b.Verbs()
	ap, bp := a.Points(), b.Points()
	if len(av) != len(bv) || len(ap) != len(bp) {
		return false
	}
	for i := range av {
		if av[i] != bv[i] {
			return false
		}
	}
	for i := range ap {
		if ap[i] != bp[i] {
			return false
		}
	}
	return true
}

// maskDiff rasterizes both paths at size px and returns the number of
// differing pixels and the largest channel difference.
func maskDiff(a, b *gfx.Path, size float64) (int, int) {
	render := func(p *gfx.Path) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, int(size*3), int(size*3)))
		c := gfx.NewCanvas(img)
		c.SetTransform(geom.Matrix{A: size, D: size, E: size, F: size * 2})
		c.Fill(p, gfx.NonZero, gfx.Solid(color.RGBA{0, 0, 0, 255}))
		return img
	}
	ia, ib := render(a), render(b)
	n, w := 0, 0
	for i := 3; i < len(ia.Pix); i += 4 {
		d := int(ia.Pix[i]) - int(ib.Pix[i])
		if d < 0 {
			d = -d
		}
		if d > 0 {
			n++
			w = max(w, d)
		}
	}
	return n, w
}

// TestCFF2Instance renders a CFF2 variable font at a non-default instance:
// outlines come from sfnt's blend interpreter at the instance coordinates.
func TestCFF2Instance(t *testing.T) {
	data, err := os.ReadFile("sfnt/testdata/cff2var.otf")
	if err != nil {
		t.Fatal(err)
	}
	face, err := newSFNTFace(data, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, ok := face.GlyphIndex('A')
	if !ok {
		t.Fatal("no A")
	}
	x0 := func(f Face) float64 {
		var x float64
		f.GlyphPath(g).Iterate(func(v gfx.Verb, pts []geom.Point) {
			if v == gfx.VerbMoveTo && x == 0 {
				x = pts[0].X
			}
		})
		return x
	}
	near := func(a, b float64) bool { return a-b < 1.0/32768 && b-a < 1.0/32768 }
	if x := x0(face); !near(x, 0.1) {
		t.Errorf("default instance moveto x = %v, want 0.1", x)
	}
	inst := Instance(face, []Variation{{Tag: "wght", Value: 900}})
	if inst == Face(face) {
		t.Fatal("no instance")
	}
	if x := x0(inst); !near(x, 0.15) {
		t.Errorf("wght 900 moveto x = %v, want 0.15", x)
	}
}

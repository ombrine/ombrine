package pdf

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"

	"browser/gfx"
	"browser/gfx/text"
	"browser/gfx/text/sfnt"
	"browser/internal/geom"
)

func fontSeeds(f *testing.F, exts ...string) {
	for _, p := range []string{"dejavusub.ttf", "ttfeatures.ttf", "cidcff.otf", "seac.otf", "cff2var.otf"} {
		if b, err := os.ReadFile(filepath.Join("../text/sfnt/testdata", p)); err == nil {
			f.Add(b, []byte{1, 2, 3, 0, 5})
		}
	}
	if b, err := os.ReadFile("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"); err == nil && len(b) < 1<<20 {
		f.Add(b, []byte{0, 36, 0, 37, 1, 0})
	}
}

func usedFrom(b []byte) map[uint16]bool {
	used := map[uint16]bool{}
	for i := 0; i+1 < len(b) && i < 512; i += 2 {
		used[binary.BigEndian.Uint16(b[i:])] = true
	}
	return used
}

func FuzzSubsetTrueType(f *testing.F) {
	fontSeeds(f)
	f.Fuzz(func(t *testing.T, data, glyphs []byte) {
		if len(data) > 4<<20 {
			return
		}
		ft, err := sfnt.Parse(data)
		if err != nil || ft.OutlineFormat() != sfnt.OutlineGlyf {
			return
		}
		checkSubset(t, ft, usedFrom(glyphs))
	})
}

func FuzzSubsetCFF(f *testing.F) {
	fontSeeds(f)
	f.Fuzz(func(t *testing.T, data, glyphs []byte) {
		if len(data) > 4<<20 {
			return
		}
		ft, err := sfnt.Parse(data)
		if err != nil {
			// raw CFF bytes: the subsetter alone must not panic
			SubsetCFF(data, usedFrom(glyphs))
			return
		}
		if ft.OutlineFormat() != sfnt.OutlineCFF {
			return
		}
		checkSubset(t, ft, usedFrom(glyphs))
	})
}

// opReader turns fuzz bytes into operation parameters.
type opReader struct{ b []byte }

func (r *opReader) byte() byte {
	if len(r.b) == 0 {
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *opReader) num() float64 {
	c := r.byte()
	switch c {
	case 255:
		return math.NaN()
	case 254:
		return math.Inf(1)
	case 253:
		return 1e30
	case 252:
		return -1e300
	}
	v := int16(uint16(c)<<8 | uint16(r.byte()))
	return float64(v) / 16
}

func FuzzPageOps(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13})
	f.Add(bytes.Repeat([]byte{6, 1, 2, 3, 7, 9, 9}, 20))
	f.Add([]byte{11, 255, 254, 253, 252, 0, 3, 1, 2, 4, 5})
	db := text.NewFontDB()
	db.SetSystemFontDirs(nil)
	face := db.Match([]string{"serif"}, 400, text.StyleNormal, 100)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		var out bytes.Buffer
		d := New(&out, Options{RasterDPI: 72})
		r := &opReader{b: data}
		p := d.BeginPage(200+r.num(), 200+r.num())
		c := p.Canvas()
		img := checker(6, 5)
		for steps := 0; len(r.b) > 0 && steps < 200; steps++ {
			path := gfx.NewPath()
			path.MoveTo(r.num(), r.num())
			path.LineTo(r.num(), r.num())
			path.QuadTo(r.num(), r.num(), r.num(), r.num())
			path.Close()
			col := gfx.SolidRGBA(r.byte(), r.byte(), r.byte(), r.byte())
			switch r.byte() % 16 {
			case 0:
				c.Fill(path, gfx.FillRule(r.byte()%2), col)
			case 1:
				c.Stroke(path, gfx.StrokeStyle{Width: r.num(), Cap: gfx.LineCap(r.byte() % 3), Join: gfx.LineJoin(r.byte() % 4), Dash: []float64{r.num(), r.num(), r.num()}, NonScaling: r.byte()%2 == 0}, col)
			case 2:
				c.Save()
			case 3:
				c.Restore()
			case 4:
				c.ClipPath(path, gfx.NonZero)
			case 5:
				c.ClipRect(geom.RectXYWH(r.num(), r.num(), r.num(), r.num()))
			case 6:
				c.PushLayerWith(gfx.LayerOptions{Opacity: r.num(), Op: gfx.CompositeOp(r.byte() % 27)})
			case 7:
				c.PopLayer()
			case 8:
				c.SetTransform(geom.Matrix{A: r.num(), B: r.num(), C: r.num(), D: r.num(), E: r.num(), F: r.num()})
			case 9:
				g := gfx.NewLinearGradient(r.num(), r.num(), r.num(), r.num())
				g.Spread = gfx.Spread(r.byte() % 3)
				g.AddColorStop(r.num(), col)
				g.AddColorStop(r.num(), color.NRGBA{r.byte(), 0, 0, r.byte()})
				c.Fill(path, gfx.NonZero, g)
			case 10:
				g := gfx.NewRadialGradient(r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
				g.Spread = gfx.Spread(r.byte() % 3)
				g.AddColorStop(0, col)
				g.AddColorStop(1, color.NRGBA{0, r.byte(), 0, 255})
				c.Fill(path, gfx.NonZero, g)
			case 11:
				c.DrawImage(img, geom.RectXYWH(r.num(), r.num(), r.num(), r.num()), geom.RectXYWH(r.num(), r.num(), r.num(), r.num()), r.byte()%2 == 0)
			case 12:
				pt := gfx.NewPattern(img, gfx.RepeatMode(r.byte()%4))
				pt.Transform = geom.Matrix{A: r.num(), D: r.num(), E: r.num()}
				c.Fill(path, gfx.NonZero, pt)
			case 13:
				s := string(r.b[:min(len(r.b), 12)])
				run := text.Shape(face, r.num(), s, text.ShapeOptions{})
				text.DrawTextSource(c, run, s, geom.Pt(r.num(), r.num()), col)
			case 14:
				m := image.NewAlpha(image.Rect(int(r.byte()), int(r.byte()), int(r.byte()), int(r.byte())))
				for i := range m.Pix {
					m.Pix[i] = uint8(i)
				}
				if r.byte()%2 == 0 {
					c.FillMask(m, int(r.byte()), 0, col)
				} else {
					c.PushMask(m)
				}
			case 15:
				c.SetShadow(gfx.Shadow{OffsetX: r.num(), OffsetY: r.num(), Blur: r.num(), Color: col})
			}
		}
		p.AddLink(geom.RectXYWH(r.num(), r.num(), r.num(), r.num()), "https://example.com/")
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		checkPDF(t, out.Bytes())
	})
}

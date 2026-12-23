package pdf_test

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/gfx"
	"browser/gfx/pdf"
	"browser/gfx/text"
	"browser/gfx/text/sfnt"
	"browser/internal/geom"
	"browser/pdffont"
	"browser/pdfread"
	"browser/pdfrender"
)

type rtCursor struct{ b []byte }

func (c *rtCursor) u8() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v
}

func (c *rtCursor) num() float64 {
	b := c.u8()
	switch b {
	case 255:
		return math.NaN()
	case 254:
		return math.Inf(1)
	case 253:
		return -1e9
	}
	return float64(int16(uint16(b)<<8|uint16(c.u8()))) / 32
}

var (
	rtFontOnce sync.Once
	rtFontDB   *text.FontDB
	rtFace     text.Face
	rtJPEGImg  *image.RGBA
	rtJPEGData []byte
)

func initRTAssets() {
	rtFontOnce.Do(func() {
		rtFontDB = text.NewFontDB()
		rtFontDB.SetSystemFontDirs(nil)
		rtFace = rtFontDB.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)

		rtJPEGImg = image.NewRGBA(image.Rect(0, 0, 8, 8))
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				rtJPEGImg.SetRGBA(x, y, color.RGBA{uint8(x * 32), uint8(y * 32), 128, 255})
			}
		}
		var jb bytes.Buffer
		_ = jpeg.Encode(&jb, rtJPEGImg, &jpeg.Options{Quality: 75})
		rtJPEGData = jb.Bytes()
	})
}

func makeChecker(w, h int, alpha uint8) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x+y)%2 == 0 {
				img.SetNRGBA(x, y, color.NRGBA{220, 40, 40, alpha})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{40, 80, 220, 255})
			}
		}
	}
	return img
}

// FuzzRoundTrip builds a fuzzed multi-page display list (paths, strokes,
// clips, layers, blend modes, masks, linear/radial/conic gradients, images
// including JPEG passthrough, patterns, shadows, links, destinations, and
// known visible text runs), writes it to PDF with gfx/pdf, reads it back with
// pdfread, and renders/extracts text with pdfrender — asserting exact page
// count, title, valid structure, zero warnings, no panics, and text round-trip.
func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte{1, 0, 10, 0, 0, 20, 0, 20, 1, 10, 0, 50, 0, 50, 13, 6, 7})
	f.Add([]byte{2, 3, 4, 255, 254, 9, 10, 11, 12, 14, 15, 16, 17})
	f.Add([]byte{3, 7, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})

	initRTAssets()

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 2048 {
			return
		}
		c := &rtCursor{b: data}
		nPages := int(c.u8()%3) + 1
		optFlags := c.u8()

		title := ""
		if optFlags&1 != 0 {
			title = fmt.Sprintf("Doc%d", optFlags)
		}
		opts := pdf.Options{
			Title:      title,
			Author:     "FuzzAuthor",
			Lang:       "en",
			NoCompress: optFlags&2 != 0,
			RasterDPI:  72,
		}
		if optFlags&4 != 0 {
			opts.CreationDate = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
		}
		if optFlags&8 != 0 {
			opts.JPEGData = func(img image.Image) []byte {
				if img == rtJPEGImg {
					return rtJPEGData
				}
				return nil
			}
		}

		var out bytes.Buffer
		doc := pdf.New(&out, opts)
		imgOpaque := makeChecker(6, 6, 255)
		imgAlpha := makeChecker(6, 6, 128)

		expectedTokens := make([]string, nPages)
		expectedSizes := make([][2]float64, nPages)

		for pi := 0; pi < nPages; pi++ {
			wPt := 200.0 + float64(c.u8())
			hPt := 200.0 + float64(c.u8())
			expectedSizes[pi] = [2]float64{wPt, hPt}
			p := doc.BeginPage(wPt, hPt)
			cv := p.Canvas()

			// Always draw a clean, unclipped ASCII marker token first so we
			// can verify text round-trip stability on every page.
			marker := fmt.Sprintf("PAGE%dTOK", pi+1)
			expectedTokens[pi] = marker
			run := text.Shape(rtFace, 14, marker, text.ShapeOptions{})
			text.DrawTextSource(cv, run, marker, geom.Pt(20, 40), gfx.SolidRGBA(0, 0, 0, 255))

			doc.AddDestination(fmt.Sprintf("dest-%d", pi), pi, 10)
			p.AddLink(geom.RectXYWH(10, 10, 50, 20), "https://example.com/p")
			p.AddInternalLink(geom.RectXYWH(70, 10, 50, 20), fmt.Sprintf("dest-%d", pi))

			// Drive fuzzed display-list ops
			for step := 0; len(c.b) > 0 && step < 48; step++ {
				op := c.u8() % 18
				path := gfx.NewPath()
				path.MoveTo(c.num(), c.num())
				path.LineTo(c.num(), c.num())
				path.QuadTo(c.num(), c.num(), c.num(), c.num())
				path.Close()
				col := gfx.SolidRGBA(c.u8(), c.u8(), c.u8(), c.u8())
				switch op {
				case 0:
					cv.Fill(path, gfx.FillRule(c.u8()%2), col)
				case 1:
					cv.Stroke(path, gfx.StrokeStyle{
						Width:      math.Abs(c.num()),
						Cap:        gfx.LineCap(c.u8() % 3),
						Join:       gfx.LineJoin(c.u8() % 4),
						MiterLimit: c.num(),
						Dash:       []float64{math.Abs(c.num()), math.Abs(c.num())},
						NonScaling: c.u8()&1 != 0,
					}, col)
				case 2:
					cv.Save()
				case 3:
					cv.Restore()
				case 4:
					cv.ClipPath(path, gfx.FillRule(c.u8()%2))
				case 5:
					cv.ClipRect(geom.RectXYWH(c.num(), c.num(), c.num(), c.num()))
				case 6:
					cv.PushLayerWith(gfx.LayerOptions{Opacity: float64(c.u8()) / 255, Op: gfx.CompositeOp(c.u8() % 27)})
				case 7:
					cv.PopLayer()
				case 8:
					cv.SetTransform(geom.Matrix{A: c.num(), B: c.num(), C: c.num(), D: c.num(), E: c.num(), F: c.num()})
				case 9:
					g := gfx.NewLinearGradient(c.num(), c.num(), c.num(), c.num())
					g.Spread = gfx.Spread(c.u8() % 3)
					g.AddColorStop(0, col)
					g.AddColorStop(1, color.NRGBA{c.u8(), c.u8(), c.u8(), c.u8()})
					cv.Fill(path, gfx.NonZero, g)
				case 10:
					g := gfx.NewRadialGradient(c.num(), c.num(), math.Abs(c.num()), c.num(), c.num(), math.Abs(c.num()))
					g.Spread = gfx.Spread(c.u8() % 3)
					g.AddColorStop(0, col)
					g.AddColorStop(1, color.NRGBA{c.u8(), c.u8(), c.u8(), c.u8()})
					cv.Fill(path, gfx.NonZero, g)
				case 11:
					g := gfx.NewConicGradient(c.num(), c.num(), c.num())
					g.AddColorStop(0, col)
					g.AddColorStop(1, color.NRGBA{255, 255, 0, 255})
					cv.Fill(path, gfx.NonZero, g)
				case 12:
					var src image.Image = imgOpaque
					switch c.u8() % 3 {
					case 1:
						src = imgAlpha
					case 2:
						src = rtJPEGImg
					}
					cv.DrawImage(src, geom.RectXYWH(0, 0, 6, 6), geom.RectXYWH(c.num(), c.num(), c.num(), c.num()), c.u8()&1 != 0)
				case 13:
					pt := gfx.NewPattern(imgOpaque, gfx.RepeatMode(c.u8()%4))
					pt.Transform = geom.Matrix{A: 1, D: 1, E: c.num(), F: c.num()}
					cv.Fill(path, gfx.NonZero, pt)
				case 14:
					s := fmt.Sprintf("W%d", c.u8())
					r2 := text.Shape(rtFace, 10+float64(c.u8()%16), s, text.ShapeOptions{})
					text.DrawTextSource(cv, r2, s, geom.Pt(c.num(), c.num()), col)
				case 15:
					m := image.NewAlpha(image.Rect(0, 0, 8, 8))
					for i := range m.Pix {
						m.Pix[i] = uint8(i * 4)
					}
					if c.u8()&1 == 0 {
						cv.FillMask(m, int(c.u8()%32), int(c.u8()%32), col)
					} else {
						cv.PushMask(m)
					}
				case 16:
					cv.SetShadow(gfx.Shadow{OffsetX: float64(int8(c.u8())) / 4, OffsetY: float64(int8(c.u8())) / 4, Blur: float64(c.u8() % 8), Color: col})
				case 17:
					// Try disallowed link scheme (must be ignored by AddLink)
					p.AddLink(geom.RectXYWH(10, 10, 30, 30), "javascript:alert(1)")
				}
			}
			if err := p.End(); err != nil {
				t.Fatalf("Page.End: %v", err)
			}
		}
		if err := doc.Close(); err != nil {
			t.Fatalf("Document.Close: %v", err)
		}

		// ---- Round-trip verification with pdfread + pdfrender ----
		pdfBytes := out.Bytes()
		rd, err := pdfread.Open(pdfBytes, pdfread.Options{})
		if err != nil {
			t.Fatalf("pdfread.Open failed on writer output: %v", err)
		}
		if warns := rd.Warnings(); len(warns) != 0 {
			t.Fatalf("pdfread.Open produced warnings on writer output: %v", warns)
		}
		if rd.NumPages() != nPages {
			t.Fatalf("round-trip page count %d != expected %d", rd.NumPages(), nPages)
		}
		if rd.Title() != title {
			t.Fatalf("round-trip title %q != expected %q", rd.Title(), title)
		}

		ren := pdfrender.New(rd, pdfrender.Options{Fonts: rtFontDB})
		for pi := 0; pi < nPages; pi++ {
			pg, err := rd.Page(pi)
			if err != nil {
				t.Fatalf("rd.Page(%d): %v", pi, err)
			}
			if math.Abs(pg.MediaBox.W()-expectedSizes[pi][0]) > 0.5 || math.Abs(pg.MediaBox.H()-expectedSizes[pi][1]) > 0.5 {
				t.Fatalf("page %d MediaBox %v != expected %v", pi, pg.MediaBox, expectedSizes[pi])
			}
			// Check no javascript: link ever made it into the PDF
			for _, an := range rd.Annotations(pg) {
				if an.Action != nil && an.Action.Kind == "URI" && strings.HasPrefix(strings.ToLower(an.Action.URI), "javascript:") {
					t.Fatalf("javascript: URI leaked into PDF annotation: %q", an.Action.URI)
				}
			}
			b := &pdfread.Budget{
				MaxOps:     500000,
				MaxDecoded: 16 << 20,
				MaxPixels:  4 << 20,
				MaxFonts:   50,
				Deadline:   time.Now().Add(2 * time.Second),
			}
			if _, err := ren.RenderPage(pi, pdfrender.RenderOptions{Scale: 0.25, Budget: b}); err != nil {
				t.Fatalf("pdfrender.RenderPage(%d) failed on writer output: %v", pi, err)
			}
			runs, err := ren.PageText(pi, 0, &pdfread.Budget{MaxOps: 500000, MaxDecoded: 16 << 20, Deadline: time.Now().Add(2 * time.Second)})
			if err != nil {
				t.Fatalf("pdfrender.PageText(%d) failed on writer output: %v", pi, err)
			}
			var allText strings.Builder
			for _, r := range runs {
				allText.WriteString(r.Text)
			}
			if !strings.Contains(allText.String(), expectedTokens[pi]) {
				t.Fatalf("page %d extracted text %q missing expected marker %q", pi, allText.String(), expectedTokens[pi])
			}
		}
	})
}

// FuzzSubsetCFFDeep tests SubsetCFF on raw/mutated CFF blobs and verifies
// that whenever SubsetCFF succeeds, the output parses cleanly with
// pdffont.ParseCFF as a CID-keyed CFF font and finishes quickly.
func FuzzSubsetCFFDeep(f *testing.F) {
	f.Add([]byte{1, 0, 4, 4, 0, 1, 1, 1, 2, 'A', 0, 1, 1, 1, 1}, []byte{0, 1, 0, 2})
	for _, p := range []string{"cidcff.otf", "seac.otf"} {
		if b, err := os.ReadFile(filepath.Join("../text/sfnt/testdata", p)); err == nil {
			if ft, err := sfnt.Parse(b); err == nil {
				if cff := ft.Table("CFF "); len(cff) > 0 {
					f.Add(cff, []byte{0, 1, 0, 2, 0, 5})
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, data, gbytes []byte) {
		if len(data) > 512<<10 {
			return
		}
		// garbage in, garbage out: the invariant only holds for CFF data
		// that parses (gfx/text never loads anything else)
		if _, err := pdffont.ParseCFF(data); err != nil {
			return
		}
		used := map[uint16]bool{}
		for i := 0; i+1 < len(gbytes) && i < 64; i += 2 {
			used[uint16(gbytes[i])<<8|uint16(gbytes[i+1])] = true
		}
		start := time.Now()
		sub, err := pdf.SubsetCFF(data, used)
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("SubsetCFF slow: %v (len=%d)", el, len(data))
		}
		if err != nil {
			return
		}
		cf, perr := pdffont.ParseCFF(sub)
		if perr != nil {
			t.Fatalf("SubsetCFF returned unparseable CFF (%d bytes): %v", len(sub), perr)
		}
		if !cf.IsCID() {
			t.Fatalf("SubsetCFF output is not CID-keyed")
		}
	})
}

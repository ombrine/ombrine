package pdfrender

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/pdfread"
)

type prCursor struct{ b []byte }

func (c *prCursor) u8() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v
}

func (c *prCursor) u16() uint16 { return uint16(c.u8())<<8 | uint16(c.u8()) }

func (c *prCursor) take(maxLen int) []byte {
	n := int(c.u8())
	if n > maxLen {
		n = maxLen
	}
	if n > len(c.b) {
		n = len(c.b)
	}
	out := c.b[:n]
	c.b = c.b[n:]
	return out
}

func checkRenderErr(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	if strings.Contains(msg, "render panic") || strings.Contains(msg, "text panic") ||
		strings.Contains(msg, "internal error") || strings.Contains(msg, "decode panic") {
		t.Fatalf("%s recovered panic: %v", what, err)
	}
}

func checkTextRuns(t *testing.T, runs []TextRun) {
	t.Helper()
	for i, r := range runs {
		nr := utf8.RuneCountInString(r.Text)
		if len(r.Offsets) != nr+1 {
			t.Fatalf("TextRun[%d]: len(Offsets)=%d != runeCount(%q)+1=%d", i, len(r.Offsets), r.Text, nr+1)
		}
		for _, v := range []float64{r.X, r.Y, r.Width, r.Size, r.Ascent, r.Descent, r.Angle} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("TextRun[%d]: non-finite metric in %+v", i, r)
			}
		}
	}
}

// buildHostileRenderPDF builds a structured PDF exercising all rendering
// subsystems: Form XObjects (with recursion), Tiling & Shading Patterns (with
// recursion), Type 3 fonts (with recursion), ExtGState soft masks & blend mode
// arrays, Images (1/2/4/8/16 bpc, ImageMask, ColorKey, Stencil Mask, SMask),
// Shadings 1..7 (meshes), ColorSpaces (Lab, ICCBased, Indexed, Separation,
// DeviceN), Functions (Types 0, 2, 3, 4), Annotations, and Optional Content.
func buildHostileRenderPDF(raw []byte) []byte {
	c := &prCursor{b: raw}
	scenario := c.u8() % 10
	payload := c.take(128)
	extra := c.take(128)

	switch scenario {
	case 0:
		// Form XObject recursion + Transparency group + SoftMask
		return pageDoc(
			"/GS1 gs /Fm1 Do",
			"<< /XObject << /Fm1 5 0 R >> /ExtGState << /GS1 6 0 R >> >>",
			stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency /K true >> /Resources << /XObject << /Fm1 5 0 R >> /ExtGState << /GS1 6 0 R >> >>",
				"q 0.5 0 0 0.5 1 1 cm /Fm1 Do Q "+string(payload)),
			fmt.Sprintf("<< /CA 0.5 /ca 0.5 /BM /Multiply /SMask << /S /Luminosity /G 5 0 R /BC [0.5] /TR << /FunctionType 2 /Domain [0 1] /C0 [0] /C1 [1] /N 1 >> >> >>"),
		)
	case 1:
		// Tiling pattern recursion (coloured and uncoloured)
		pt := int(c.u8()%2) + 1
		csOp := "/Pattern cs /P1 scn"
		if pt == 2 {
			csOp = "[/Pattern /DeviceRGB] cs 1 0 0 /P1 scn"
		}
		return pageDoc(
			csOp+" 0 0 100 100 re f",
			"<< /Pattern << /P1 5 0 R >> >>",
			stream(fmt.Sprintf("/Type /Pattern /PatternType 1 /PaintType %d /TilingType 1 /BBox [0 0 20 20] /XStep %d /YStep %d /Resources << /Pattern << /P1 5 0 R >> >>",
				pt, int(c.u8()%20)+1, int(c.u8()%20)+1),
				csOp+" 0 0 10 10 re f "+string(payload)),
		)
	case 2:
		// Type 3 font with recursive CharProc + d0/d1 + ToUnicode
		return pageDoc(
			"BT /F3 12 Tf 10 50 Td (AB) Tj ET",
			"<< /Font << /F3 5 0 R >> >>",
			"<< /Type /Font /Subtype /Type3 /FontBBox [0 0 1000 1000] /FontMatrix [0.001 0 0 0.001 0 0] /CharProcs << /A 6 0 R /B 7 0 R >> /Encoding << /Differences [65 /A /B] >> /FirstChar 65 /LastChar 66 /Widths [500 500] /Resources << /Font << /F3 5 0 R >> >> >>",
			stream("", "500 0 0 0 500 500 d1 BT /F3 12 Tf (B) Tj ET "+string(payload)),
			stream("", "500 0 d0 0 0 500 500 re f BT /F3 12 Tf (A) Tj ET"),
		)
	case 3:
		// Images: huge dimensions under budget, masks, color-key, inline images
		w := int(c.u16()) + 1
		h := int(c.u16()) + 1
		if c.u8()&1 != 0 {
			w, h = 65535, 65535
		}
		bpc := []int{1, 2, 4, 8, 16}[int(c.u8())%5]
		csName := []string{"/DeviceGray", "/DeviceRGB", "/DeviceCMYK", "[/Indexed /DeviceRGB 3 <ff000000ff000000ffff00ff>]", "[/Lab << /WhitePoint [0.95 1 1.09] >>]"}[int(c.u8())%5]
		imFlag := ""
		if c.u8()&2 != 0 {
			imFlag = "/ImageMask true /Decode [1 0]"
		}
		maskRef := ""
		switch c.u8() % 4 {
		case 1:
			maskRef = "/Mask [0 10 0 10 0 10]"
		case 2:
			maskRef = "/Mask 6 0 R"
		case 3:
			// Separate non-cyclic SMask (note: cyclic SMask is tested in scenario 9)
			maskRef = "/SMask 6 0 R"
		}
		return pageDoc(
			fmt.Sprintf("q 50 0 0 50 10 10 cm /Im1 Do Q BI /W 2 /H 2 /BPC 8 /CS /RGB ID %s EI", string(extra)),
			"<< /XObject << /Im1 5 0 R >> >>",
			stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent %d /ColorSpace %s %s %s", w, h, bpc, csName, imFlag, maskRef), string(payload)),
			stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /ColorSpace /DeviceGray", int(c.u16())+1, int(c.u8())+1), string(extra)),
		)
	case 4:
		// Shadings 1, 2, 3, 4, 5, 6, 7 with fuzzed mesh streams and functions
		st := int(c.u8()%7) + 1
		var shObj string
		switch st {
		case 1:
			shObj = "<< /ShadingType 1 /ColorSpace /DeviceRGB /Domain [0 1 0 1] /Matrix [100 0 0 100 0 0] /Function 6 0 R >>"
		case 2:
			shObj = "<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [0 0 100 100] /Function 6 0 R /Extend [true false] >>"
		case 3:
			shObj = "<< /ShadingType 3 /ColorSpace /DeviceRGB /Coords [20 20 5 80 80 40] /Function 6 0 R /Extend [false true] >>"
		case 4:
			shObj = stream("/ShadingType 4 /ColorSpace /DeviceRGB /BitsPerCoordinate 8 /BitsPerComponent 8 /BitsPerFlag 8 /Decode [0 100 0 100 0 1 0 1 0 1]", string(payload))
		case 5:
			vpr := int(c.u8()%8) + 2
			shObj = stream(fmt.Sprintf("/ShadingType 5 /ColorSpace /DeviceRGB /BitsPerCoordinate 8 /BitsPerComponent 8 /VerticesPerRow %d /Decode [0 100 0 100 0 1 0 1 0 1]", vpr), string(payload))
		case 6, 7:
			shObj = stream(fmt.Sprintf("/ShadingType %d /ColorSpace /DeviceRGB /BitsPerCoordinate 8 /BitsPerComponent 8 /BitsPerFlag 8 /Decode [0 100 0 100 0 1 0 1 0 1]", st), string(payload))
		}
		fnObj := "<< /FunctionType 2 /Domain [0 1] /C0 [1 0 0] /C1 [0 0 1] /N 1 >>"
		switch c.u8() % 3 {
		case 1:
			fnObj = stream("/FunctionType 4 /Domain [0 1 0 1] /Range [0 1 0 1 0 1]", "{ "+string(extra)+" }")
		case 2:
			fnObj = stream("/FunctionType 0 /Domain [0 1] /Range [0 1 0 1 0 1] /Size [4] /BitsPerSample 8", string(extra))
		}
		return pageDoc(
			"/Sh1 sh /Pattern cs /P2 scn 0 0 50 50 re f",
			"<< /Shading << /Sh1 5 0 R >> /Pattern << /P2 << /PatternType 2 /Shading 5 0 R >> >> >>",
			shObj, fnObj,
		)
	case 5:
		// Separation & DeviceN color spaces with sampled/PS/stitching functions
		return pageDoc(
			"/CS1 cs 0.5 0.3 scn 10 10 80 80 re f /CS2 CS 0.4 SCN 0 0 m 100 100 l S",
			"<< /ColorSpace << /CS1 [/DeviceN [/Cyan /Magenta] /DeviceRGB 5 0 R] /CS2 [/Separation /Spot /DeviceCMYK 6 0 R] >> >>",
			stream("/FunctionType 4 /Domain [0 1 0 1] /Range [0 1 0 1 0 1]", "{ dup "+string(payload)+" }"),
			stream("/FunctionType 0 /Domain [0 1] /Range [0 1 0 1 0 1 0 1] /Size [8] /BitsPerSample 8", string(extra)),
		)
	case 6:
		// Annotations + Optional Content (OCG/OCMD) + appearance recursion
		return buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [6 0 R] /D << /BaseState /ON /OFF [6 0 R] >> >> >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /MC0 7 0 R >> >> /Annots [5 0 R] >>",
			stream("", "/OC /MC0 BDC 0 0 50 50 re f EMC "+string(payload)),
			"<< /Type /Annot /Subtype /Stamp /Rect [10 10 90 90] /F 4 /AP << /N 8 0 R >> >>",
			"<< /Type /OCG /Name (Layer1) >>",
			"<< /Type /OCMD /OCGs [6 0 R] /P /AnyOn >>",
			stream("/Type /XObject /Subtype /Form /BBox [0 0 50 50] /Resources << /XObject << /Self 8 0 R >> >>", "1 0 0 rg 0 0 50 50 re f /Self Do"),
		}, "")
	case 7:
		// Type 0 CID font with custom CMap, ToUnicode, W, W2, vertical mode
		wmode := int(c.u8() % 2)
		return pageDoc(
			fmt.Sprintf("BT /F0 12 Tf 10 50 Td <%02x%02x%02x%02x> Tj [(%s) -250 (%s)] TJ ET",
				c.u8(), c.u8(), c.u8(), c.u8(), "Hi", "Go"),
			"<< /Font << /F0 5 0 R >> >>",
			fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /FuzzCID /Encoding 6 0 R /ToUnicode 7 0 R /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /FuzzCID /DW 600 /W [0 [500 600] 10 20 700] /DW2 [880 -1000] /W2 [0 10 -900 500 880] >>] >>"),
			stream("", fmt.Sprintf("/WMode %d def 1 begincodespacerange <0000> <FFFF> endcodespacerange 1 begincidrange <0000> <00FF> 0 endcidrange %s", wmode, string(payload))),
			stream("", "1 begincodespacerange <0000> <FFFF> endcodespacerange 1 beginbfrange <0000> <00FF> <0041> endbfrange "+string(extra)),
		)
	case 8:
		// Deeply nested q/Q, text clip modes 4..7, degenerate CTM, dash arrays
		return pageDoc(
			fmt.Sprintf("q q q [0 0 0] 0 d 1e30 0 0 1e30 0 0 cm BT /F1 12 Tf 7 Tr (clip) Tj ET 0 0 50 50 re W* B* Q %s", string(payload)),
			"<< /Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >> >>",
		)
	default:
		// Arbitrary content ops with a rich resource dictionary
		return pageDoc(
			string(payload)+" "+string(extra),
			"<< /XObject << /Im1 5 0 R /Fm1 6 0 R >> /ExtGState << /GS1 7 0 R >> /Font << /F1 8 0 R >> >>",
			stream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /BitsPerComponent 8 /ColorSpace /DeviceRGB", "\xff\x00\x00\x00\xff\x00\x00\x00\xff\xff\xff\xff"),
			stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100]", "0 0 50 50 re f"),
			"<< /ca 0.5 /CA 0.5 /BM [/Multiply /Screen] /LW 2 /LC 1 /LJ 1 /ML 5 /D [[2 1] 0] >>",
			"<< /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /WinAnsiEncoding >>",
		)
	}
}

// FuzzRenderStructured drives structured hostile PDFs through pdfrender,
// verifying no recovered panics, TextRun invariants, and strict budget/deadline
// adherence.
func FuzzRenderStructured(f *testing.F) {
	for s := byte(0); s < 10; s++ {
		f.Add([]byte{s, 4, '0', ' ', '0', ' ', 'm', 4, '1', '0', ' ', '1', '0', ' ', 'l', ' ', 'S'})
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 2048 {
			return
		}
		pdfBytes := buildHostileRenderPDF(raw)
		d, err := pdfread.Open(pdfBytes, pdfread.Options{MaxObjects: 4096})
		checkRenderErr(t, "Open", err)
		if err != nil {
			return
		}
		r := New(d, Options{})
		start := time.Now()
		for i := 0; i < d.NumPages() && i < 2; i++ {
			b := &pdfread.Budget{
				MaxOps:     50000,
				MaxDecoded: 4 << 20,
				MaxPixels:  1 << 20,
				MaxFonts:   20,
				Deadline:   time.Now().Add(300 * time.Millisecond),
			}
			_, rerr := r.RenderPage(i, RenderOptions{Scale: 0.5, Budget: b})
			checkRenderErr(t, "RenderPage", rerr)

			bt := &pdfread.Budget{
				MaxOps:     50000,
				MaxDecoded: 4 << 20,
				MaxPixels:  1 << 20,
				MaxFonts:   20,
				Deadline:   time.Now().Add(300 * time.Millisecond),
			}
			runs, terr := r.PageText(i, 0, bt)
			checkRenderErr(t, "PageText", terr)
			checkTextRuns(t, runs)
		}
		if el := time.Since(start); el > 3*time.Second {
			t.Fatalf("render exceeded deadline budget: %v", el)
		}
	})
}

// FuzzCMapAndPSDeep exercises CMap parsing/lookup and PostScript calculator
// compilation/execution with extreme edge cases (NaN, Inf, MinInt64, deep
// nesting, large codespace/bf tables) and checks invariants and timing.
func FuzzCMapAndPSDeep(f *testing.F) {
	f.Add([]byte("{ dup 0 eq { pop 1 } { dup 100 copy 3 -1 roll idiv mod bitshift } ifelse }"),
		[]byte("1 begincodespacerange <00> <FF> endcodespacerange 1 beginbfrange <00> <FF> <D800> endbfrange"),
		[]byte{0, 1, 0x80, 0xff}, float64(math.NaN()), float64(math.Inf(1)))
	f.Add([]byte("{ -9223372036854775808 -1 idiv -9223372036854775808 -1 mod 100 1 roll }"),
		[]byte("/WMode 1 def /UniJIS-UTF16-V usecmap 1 begincidrange <0000> <FFFF> 4294967290 endcidrange"),
		[]byte{0xff, 0xff, 0x00, 0x01}, float64(-1e300), float64(1e300))

	f.Fuzz(func(t *testing.T, psSrc, cmapSrc, codes []byte, a, b float64) {
		if len(psSrc) > 4096 || len(cmapSrc) > 8192 || len(codes) > 1024 {
			return
		}
		start := time.Now()
		if p, err := compilePS(psSrc); err == nil {
			st := make([]float64, psStackMax)
			st[0], st[1] = a, b
			n := p.run(st, 2)
			if n < 0 || n > psStackMax {
				t.Fatalf("PS stack out of bounds: %d", n)
			}
			for i := 0; i < n; i++ {
				if i >= 2 && (math.IsNaN(st[i]) || math.IsInf(st[i], 0)) {
					t.Fatalf("PS produced non-finite stack[%d]=%v", i, st[i])
				}
			}
		}
		r := &Renderer{fonts: map[pdfread.Object]*pdfFont{}}
		cm := r.parseCMap(cmapSrc, 0)
		if cm != nil {
			for s, i := codes, 0; len(s) > 0 && i < 256; i++ {
				code, n := cm.next(s)
				if n <= 0 || n > len(s) {
					t.Fatalf("cmap.next consumed %d of %d", n, len(s))
				}
				cm.cid(code, n)
				cm.toUnicode(code)
				s = s[n:]
			}
		}
		if el := time.Since(start); el > time.Second {
			t.Fatalf("slow CMap/PS input: %v", el)
		}
	})
}

// FuzzRenderCyclesAndBudgets specifically targets reference cycles (image
// SMask loops, ExtGState BM array loops, function stitching/array DAGs,
// huge CMap tables, huge stencil masks under tight Budget) so crashers/hangs
// in these paths can be tested and minimized independently.
func FuzzRenderCyclesAndBudgets(f *testing.F) {
	f.Add(uint8(0), uint8(1), uint8(1), []byte{0, 0, 0, 0})
	f.Add(uint8(1), uint8(1), uint8(1), []byte{0, 0, 0, 0})
	f.Add(uint8(2), uint8(4), uint8(8), []byte{0, 0, 0, 0})
	f.Add(uint8(3), uint8(8), uint8(8), []byte{0, 0, 0, 0})
	f.Add(uint8(4), uint8(8), uint8(8), []byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, kind, p1, p2 uint8, payload []byte) {
		if len(payload) > 512 {
			return
		}
		var pdfBytes []byte
		switch kind % 6 {
		case 0:
			// Self-referencing /SMask on an Image XObject
			w := int(p1%4) + 1
			h := int(p2%4) + 1
			pdfBytes = pageDoc(
				"q 50 0 0 50 0 0 cm /Im1 Do Q",
				"<< /XObject << /Im1 5 0 R >> >>",
				stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /ColorSpace /DeviceGray /SMask 5 0 R", w, h), string(payload)),
			)
		case 1:
			// Self-referencing /BM array in ExtGState
			pdfBytes = pageDoc(
				"/GS1 gs 0 0 50 50 re f",
				"<< /ExtGState << /GS1 5 0 R >> >>",
				"<< /BM 6 0 R >>",
				"[6 0 R]",
			)
		case 2:
			// Stitching function DAG blowup (depth <= 8, fanout p1)
			depth := int(p1%6) + 2
			fan := int(p2%16) + 2
			objs := []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Shading << /Sh1 5 0 R >> >> >>",
				stream("", "/Sh1 sh"),
				"<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [0 0 100 0] /Function 6 0 R >>",
			}
			for d := 0; d < depth; d++ {
				nextObj := 6 + d + 1
				var fns, bnds, encs strings.Builder
				for k := 0; k < fan; k++ {
					fmt.Fprintf(&fns, "%d 0 R ", nextObj)
					if k > 0 {
						fmt.Fprintf(&bnds, "%g ", float64(k)/float64(fan))
					}
					encs.WriteString("0 1 ")
				}
				objs = append(objs, fmt.Sprintf("<< /FunctionType 3 /Domain [0 1] /Functions [%s] /Bounds [%s] /Encode [%s] >>", fns.String(), bnds.String(), encs.String()))
			}
			objs = append(objs, "<< /FunctionType 2 /Domain [0 1] /C0 [0 0 0] /C1 [1 1 1] /N 1 >>")
			pdfBytes = buildPDF(objs, "")
		case 3:
			// Sampled function claiming large /Size with tiny stream
			sz := int(p1%64) + 1
			sz2 := int(p2%64) + 1
			pdfBytes = pageDoc(
				"/CS1 cs 0.5 0.5 scn 0 0 50 50 re f",
				"<< /ColorSpace << /CS1 [/DeviceN [/A /B] /DeviceRGB 5 0 R] >> >>",
				stream(fmt.Sprintf("/FunctionType 0 /Domain [0 1 0 1] /Range [0 1 0 1 0 1] /Size [%d %d] /BitsPerSample 8", sz, sz2), string(payload)),
			)
		case 4:
			// Huge stencil /Mask stream on a tiny 1x1 image (bypasses Budget.MaxPixels)
			mw := (int(p1) + 1) * 4096
			mh := int(p2%16) + 1
			pdfBytes = pageDoc(
				"q 50 0 0 50 0 0 cm /Im1 Do Q",
				"<< /XObject << /Im1 5 0 R >> >>",
				stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Mask 6 0 R", "\xff\x00\x00"),
				stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ImageMask true /BitsPerComponent 1", mw, mh), string(payload)),
			)
		case 5:
			// CMap with thousands of codespacerange entries + long non-matching Tj string
			blocks := int(p1%64) + 1
			var cm strings.Builder
			for i := 0; i < blocks; i++ {
				cm.WriteString("1000 begincodespacerange\n")
				for j := 0; j < 1000; j++ {
					cm.WriteString("<0001> <0001>\n")
				}
				cm.WriteString("endcodespacerange\n")
			}
			strLen := (int(p2%16) + 1) * 1024
			pdfBytes = buildPDF([]string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Font << /F0 5 0 R >> >> >>",
				stream("/Filter /FlateDecode", flateStr("BT /F0 12 Tf ("+strings.Repeat("A", strLen)+") Tj ET")),
				"<< /Type /Font /Subtype /Type0 /BaseFont /F /Encoding 6 0 R /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /F >>] >>",
				stream("/Filter /FlateDecode", flateStr(cm.String())),
			}, "")
		}
		d, err := pdfread.Open(pdfBytes, pdfread.Options{MaxObjects: 1024})
		checkRenderErr(t, "Open", err)
		if err != nil {
			return
		}
		r := New(d, Options{})
		start := time.Now()
		b := &pdfread.Budget{
			MaxOps:     50000,
			MaxDecoded: 16 << 20,
			MaxPixels:  4 << 20,
			MaxFonts:   20,
			Deadline:   time.Now().Add(300 * time.Millisecond),
		}
		if kind%6 == 0 {
			// Default deadline (no 300ms cutoff) to expose unbounded recursion depth
			b.Deadline = time.Time{}
		}
		_, rerr := r.RenderPage(0, RenderOptions{Scale: 0.5, Budget: b})
		checkRenderErr(t, "RenderPage", rerr)
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("RenderPage hung/exceeded deadline (%v) for kind=%d p1=%d p2=%d", el, kind%6, p1, p2)
		}
	})
}

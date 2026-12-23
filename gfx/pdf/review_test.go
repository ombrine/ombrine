package pdf_test

// Regression tests from an external review of the PDF writer: mask paint
// alpha, 12-bit JPEG passthrough, CFF subsetting (String INDEX overflow,
// FontSet Name INDEX, seac after escaped operators), q/Q balance after a
// recovered panic, synthetic bold stroke width per size.

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"

	"browser/gfx"
	"browser/gfx/pdf"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/pdfread"
	"browser/pdfrender"
)

// TestReviewMaskAlphaIgnored proves gfx/pdf ignores paint color alpha in Page.Mask / maskImage.
func TestReviewMaskAlphaIgnored(t *testing.T) {
	mask := image.NewAlpha(image.Rect(0, 0, 40, 40))
	for i := range mask.Pix {
		mask.Pix[i] = 255
	}
	// Direct gfx.Canvas with alpha=0 paint: must remain white.
	direct := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for i := 0; i < len(direct.Pix); i += 4 {
		direct.Pix[i], direct.Pix[i+1], direct.Pix[i+2], direct.Pix[i+3] = 255, 255, 255, 255
	}
	dc := gfx.NewCanvas(direct)
	dc.FillMask(mask, 10, 10, color.NRGBA{255, 0, 0, 0})   // completely transparent red
	dc.FillMask(mask, 55, 10, color.NRGBA{255, 0, 0, 128}) // 50% alpha red

	// PDF canvas with identical calls.
	var buf bytes.Buffer
	doc := pdf.New(&buf, pdf.Options{NoCompress: true})
	pg := doc.BeginPage(75, 75) // 100x100 CSS px
	pc := pg.Canvas()
	pc.FillMask(mask, 10, 10, color.NRGBA{255, 0, 0, 0})
	pc.FillMask(mask, 55, 10, color.NRGBA{255, 0, 0, 128})
	if err := doc.Close(); err != nil {
		t.Fatal(err)
	}

	// Render PDF back via pdfread+pdfrender at 1 CSS px = 0.75 pt -> scale = 4/3 px/pt.
	rdoc, err := pdfread.Open(buf.Bytes(), pdfread.Options{})
	if err != nil {
		t.Fatalf("pdfread.Open: %v", err)
	}
	rend := pdfrender.New(rdoc, pdfrender.Options{})
	pdfImg, err := rend.RenderPage(0, pdfrender.RenderOptions{Scale: 4.0 / 3.0})
	if err != nil {
		t.Fatalf("RenderPage: %v", err)
	}

	d0, p0 := direct.RGBAAt(25, 25), pdfImg.RGBAAt(25, 25)
	d1, p1 := direct.RGBAAt(70, 25), pdfImg.RGBAAt(70, 25)
	t.Logf("alpha=0   direct=%v pdf=%v", d0, p0)
	t.Logf("alpha=128 direct=%v pdf=%v", d1, p1)
	if p0.G < 200 || p0.B < 200 {
		t.Errorf("alpha=0 FillMask painted opaque color in PDF: direct=%v pdf=%v", d0, p0)
	}
	if p1.G < 80 {
		t.Errorf("alpha=128 FillMask painted opaque color in PDF: direct=%v pdf=%v", d1, p1)
	}
}

// TestReviewStrokeTextGradient proves StrokeText with a gradient fills instead of stroking.
// TestReviewBoldSizeChange proves consecutive synthetic bold segments with different sizes reuse the first size's stroke width.
func TestReviewBoldSizeChange(t *testing.T) {
	db := text.NewFontDB()
	db.SetSystemFontDirs(nil)
	b, err := os.ReadFile("../text/sfnt/testdata/dejavusub.ttf")
	if err != nil {
		t.Skip(err)
	}
	if _, err := db.AddWebFont("Synth", b, text.WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	bold := db.Match([]string{"Synth"}, 700, text.StyleNormal, 100)
	r1 := text.Shape(bold, 48, "A", text.ShapeOptions{})
	r2 := text.Shape(bold, 10, "A", text.ShapeOptions{})
	r2[0].X = 60
	combined := append(r1, r2...)

	var buf bytes.Buffer
	doc := pdf.New(&buf, pdf.Options{NoCompress: true})
	pg := doc.BeginPage(200, 100)
	text.DrawTextSource(pg.Canvas(), combined, "AA", geom.Pt(10, 60), gfx.SolidRGBA(0, 0, 0, 255))
	if err := doc.Close(); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	wCount := strings.Count(s, " w\n")
	t.Logf("line width 'w' ops emitted for 48px+10px synthetic bold in one run: %d", wCount)
	if wCount < 2 {
		t.Errorf("only %d 'w' operator emitted for two synthetic bold sizes (48px and 10px)", wCount)
	}
}

// buildMinimalNonCIDCFF creates a valid name-keyed (non-CID) CFF table with an optional explicit FontMatrix.
func buildMinimalNonCIDCFF(fontMatrixBytes []byte, charstring1 []byte, extraStrings int) []byte {
	var topDict []byte
	if len(fontMatrixBytes) > 0 {
		topDict = append(topDict, fontMatrixBytes...)
		topDict = append(topDict, 12, 7) // FontMatrix
	}
	// placeholder charset (15), CharStrings (17), Private (18)
	makeTop := func(csOff, privSize, privOff int) []byte {
		var d []byte
		if len(fontMatrixBytes) > 0 {
			d = append(d, fontMatrixBytes...)
			d = append(d, 12, 7)
		}
		// charset = 0 (ISOAdobe)
		d = append(d, 29, byte(csOff>>24), byte(csOff>>16), byte(csOff>>8), byte(csOff), 17)
		d = append(d, 29, byte(privSize>>24), byte(privSize>>16), byte(privSize>>8), byte(privSize))
		d = append(d, 29, byte(privOff>>24), byte(privOff>>16), byte(privOff>>8), byte(privOff), 18)
		return d
	}
	writeIx := func(items [][]byte) []byte {
		if len(items) == 0 {
			return []byte{0, 0}
		}
		total := 1
		for _, it := range items {
			total += len(it)
		}
		osz := 1
		for total >= 1<<(8*osz) {
			osz++
		}
		out := []byte{byte(len(items) >> 8), byte(len(items)), byte(osz)}
		put := func(v int) {
			for k := osz - 1; k >= 0; k-- {
				out = append(out, byte(v>>(8*k)))
			}
		}
		o := 1
		put(o)
		for _, it := range items {
			o += len(it)
			put(o)
		}
		for _, it := range items {
			out = append(out, it...)
		}
		return out
	}

	nameIx := writeIx([][]byte{[]byte("TestFont")})
	var strs [][]byte
	for i := 0; i < extraStrings; i++ {
		strs = append(strs, []byte("s"))
	}
	strIx := writeIx(strs)
	gsubrIx := writeIx(nil)
	// glyph 0: endchar; glyph 1: big 500x500 square or custom charstring
	if charstring1 == nil {
		// rmoveto(100,100) hlineto(500) vlineto(500) hlineto(-500) endchar
		charstring1 = []byte{
			28, 0, 100, 28, 0, 100, 21, // rmoveto
			28, 1, 244, 6, // hlineto 500
			28, 1, 244, 7, // vlineto 500
			28, 0xFE, 0x0C, 6, // hlineto -500
			14, // endchar
		}
	}
	csIx := writeIx([][]byte{{14}, charstring1})
	priv := []byte{139, 20} // defaultWidthX = 0

	top0 := writeIx([][]byte{makeTop(0, 0, 0)})
	csOff := 4 + len(nameIx) + len(top0) + len(strIx) + len(gsubrIx)
	privOff := csOff + len(csIx)
	top := writeIx([][]byte{makeTop(csOff, len(priv), privOff)})

	var out []byte
	out = append(out, 1, 0, 4, 4)
	out = append(out, nameIx...)
	out = append(out, top...)
	out = append(out, strIx...)
	out = append(out, gsubrIx...)
	out = append(out, csIx...)
	out = append(out, priv...)
	return out
}

// TestReviewCFFStringIndexOverflow proves SubsetCFF corrupts String INDEX when len(strIx) >= 65534.
func TestReviewCFFStringIndexOverflow(t *testing.T) {
	cff := buildMinimalNonCIDCFF(nil, nil, 65534)
	sub, err := pdf.SubsetCFF(cff, map[uint16]bool{1: true})
	if err != nil {
		t.Logf("SubsetCFF returned error (expected if guarded): %v", err)
		return
	}
	// Check String INDEX count in output!
	// Header(4) + NameIx + TopIx -> StrIx
	pos := 4
	skipIx := func(p int) (int, int) {
		cnt := int(binary.BigEndian.Uint16(sub[p:]))
		if cnt == 0 {
			return 0, p + 2
		}
		osz := int(sub[p+2])
		lastOff := 0
		base := p + 3 + cnt*osz
		for k := 0; k < osz; k++ {
			lastOff = lastOff<<8 | int(sub[base+k])
		}
		return cnt, p + 3 + (cnt+1)*osz - 1 + lastOff
	}
	_, pos = skipIx(pos) // Name
	_, pos = skipIx(pos) // Top
	strCnt := int(binary.BigEndian.Uint16(sub[pos:]))
	t.Logf("input strings=65534, output String INDEX count=%d (uint16 wrapped from 65536!)", strCnt)
	if strCnt != 65536 {
		t.Errorf("SubsetCFF silently wrapped String INDEX count to %d (corrupt CFF)", strCnt)
	}
}

// TestReviewCFFMultiFontNameIndex proves SubsetCFF keeps all Name INDEX entries while writing only 1 Top DICT.
func TestReviewCFFMultiFontNameIndex(t *testing.T) {
	// Build a CFF with 2 names in Name INDEX (and 2 Top DICTs)
	single := buildMinimalNonCIDCFF(nil, nil, 0)
	// Replace Name INDEX of 1 item ("TestFont", 8 bytes -> 14 bytes total at offset 4)
	// Easier: build directly with 2 names and 2 top dicts
	writeIx := func(items [][]byte) []byte {
		if len(items) == 0 {
			return []byte{0, 0}
		}
		total := 1
		for _, it := range items {
			total += len(it)
		}
		osz := 1
		for total >= 1<<(8*osz) {
			osz++
		}
		out := []byte{byte(len(items) >> 8), byte(len(items)), byte(osz)}
		put := func(v int) {
			for k := osz - 1; k >= 0; k-- {
				out = append(out, byte(v>>(8*k)))
			}
		}
		o := 1
		put(o)
		for _, it := range items {
			o += len(it)
			put(o)
		}
		for _, it := range items {
			out = append(out, it...)
		}
		return out
	}
	_ = single
	nameIx := writeIx([][]byte{[]byte("FontA"), []byte("FontB")})
	strIx := writeIx(nil)
	gsubrIx := writeIx(nil)
	csIx := writeIx([][]byte{{14}, {14}})
	priv := []byte{139, 20}
	makeTop := func(csOff, privSize, privOff int) []byte {
		var d []byte
		d = append(d, 29, byte(csOff>>24), byte(csOff>>16), byte(csOff>>8), byte(csOff), 17)
		d = append(d, 29, byte(privSize>>24), byte(privSize>>16), byte(privSize>>8), byte(privSize))
		d = append(d, 29, byte(privOff>>24), byte(privOff>>16), byte(privOff>>8), byte(privOff), 18)
		return d
	}
	t0 := makeTop(0, 0, 0)
	topIx0 := writeIx([][]byte{t0, t0})
	csOff := 4 + len(nameIx) + len(topIx0) + len(strIx) + len(gsubrIx)
	privOff := csOff + len(csIx)
	t1 := makeTop(csOff, len(priv), privOff)
	topIx := writeIx([][]byte{t1, t1})
	var cff []byte
	cff = append(cff, 1, 0, 4, 4)
	cff = append(cff, nameIx...)
	cff = append(cff, topIx...)
	cff = append(cff, strIx...)
	cff = append(cff, gsubrIx...)
	cff = append(cff, csIx...)
	cff = append(cff, priv...)

	sub, err := pdf.SubsetCFF(cff, map[uint16]bool{1: true})
	if err != nil {
		t.Logf("SubsetCFF rejected multi-font CFF: %v", err)
		return
	}
	nameCnt := int(binary.BigEndian.Uint16(sub[4:]))
	// find Top DICT INDEX
	osz := int(sub[6])
	lastOff := 0
	base := 7 + nameCnt*osz
	for k := 0; k < osz; k++ {
		lastOff = lastOff<<8 | int(sub[base+k])
	}
	topPos := 7 + (nameCnt+1)*osz - 1 + lastOff
	topCnt := int(binary.BigEndian.Uint16(sub[topPos:]))
	t.Logf("output Name INDEX count=%d, Top DICT INDEX count=%d", nameCnt, topCnt)
	if nameCnt != topCnt {
		t.Errorf("invalid CFF produced: Name INDEX count (%d) != Top DICT INDEX count (%d)", nameCnt, topCnt)
	}
}

// TestReviewCFFSeacEscapedOp proves usesSeac misses seac charstrings using escaped stack/math ops (12 <op>).
func TestReviewCFFSeacEscapedOp(t *testing.T) {
	// Type 2 charstring: push 0 0 65 194, then 1 1 add (12 10) -> wait: put 12 10 before the 4 args?
	// Even simpler: push 10 20 12 10 (add -> 30 = adx), then 0 (ady), 65 (bchar 'A'), 194 (achar acute), 14 (endchar).
	// Valid Type 2 stack before endchar has 4 operands (30, 0, 65, 194) => seac!
	// Wait: after 12 10, usesSeac wipes stack so it only sees 3 operands (0, 65, 194) => MISSES SEAC!
	cs := []byte{
		139 + 10, // 10
		139 + 20, // 20
		12, 10,   // add => 30 (adx); usesSeac wipes stack here!
		139,      // 0 (ady)
		139 + 65, // 65 ('A')
		247, 86,  // 194 (acute)
		14,       // endchar (4 operands = seac!)
	}
	cff := buildMinimalNonCIDCFF(nil, cs, 0)
	_, err := pdf.SubsetCFF(cff, map[uint16]bool{1: true})
	t.Logf("SubsetCFF on seac charstring using 'add' (12 10): err=%v", err)
	if err == nil {
		t.Errorf("SubsetCFF failed to detect seac when charstring uses escaped math/stack op (12 10 add)")
	}
}

// TestReviewCFFNonDefaultFontMatrix tests how Poppler (pdftoppm) and pdfrender render a PDF embedding a non-CID CFF font with explicit FontMatrix (e.g. 2000 upem or explicit 0.001).
// TestReview12BitJPEGPassthrough checks whether gfx/pdf embeds a 12-bit SOF1 JPEG with /BitsPerComponent 8.
func TestReview12BitJPEGPassthrough(t *testing.T) {
	// Construct a minimal SOF1 12-bit JPEG header (FF D8, FF C1 len=17 prec=12 h=4 w=4 comps=3 ..., FF DA ... FF D9)
	jpeg12 := []byte{
		0xFF, 0xD8,
		0xFF, 0xC1, 0x00, 0x11, // SOF1, len 17
		12,         // 12-bit sample precision!
		0x00, 0x04, // height 4
		0x00, 0x04, // width 4
		3,          // 3 components
		1, 0x11, 0,
		2, 0x11, 1,
		3, 0x11, 1,
		0xFF, 0xDA, 0x00, 0x02,
		0xFF, 0xD9,
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	doc := pdf.New(&buf, pdf.Options{
		NoCompress: true,
		JPEGData:   func(image.Image) []byte { return jpeg12 },
	})
	pg := doc.BeginPage(100, 100)
	pg.Canvas().DrawImage(img, geom.RectXYWH(0, 0, 4, 4), geom.RectXYWH(0, 0, 40, 40), true)
	if err := doc.Close(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("/Filter/DCTDecode")) && bytes.Contains(buf.Bytes(), []byte("/BitsPerComponent 8")) {
		t.Errorf("12-bit SOF1 JPEG passed through as DCTDecode with hardcoded /BitsPerComponent 8")
	}
}

// TestReviewDirectDestsInCatalog verifies /Dests is written inline (not indirect) in Catalog, violating ISO 32000-1 Table 28.
// TestReviewClipPanicRecoveryImbalance proves Page.op() recover() leaves s.groups out of sync with q/Q in s.buf.
func TestReviewClipPanicRecoveryImbalance(t *testing.T) {
	var buf bytes.Buffer
	doc := pdf.New(&buf, pdf.Options{NoCompress: true})
	pg := doc.BeginPage(200, 200)
	c := pg.Canvas()
	// Draw under a clip (pushes 1 clip group 'q')
	c.Save()
	c.ClipRect(geom.RectXYWH(10, 10, 50, 50))
	c.FillRect(geom.RectXYWH(10, 10, 20, 20), gfx.SolidRGBA(0, 0, 0, 255))
	c.Restore()
	// Now draw without clip (setClip pops the clip group, emitting 'Q') with a panicking Image!
	c.DrawImage(panickingImage{}, geom.RectXYWH(0, 0, 10, 10), geom.RectXYWH(0, 0, 10, 10), true)
	if err := doc.Close(); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	// Extract page content stream
	idx := strings.Index(s, "stream\n")
	end := strings.Index(s, "\nendstream")
	stream := s[idx+7 : end]
	qs := strings.Count(stream, "q\n") + strings.Count(stream, "q ")
	Qs := strings.Count(stream, "Q\n") + strings.Count(stream, " Q")
	t.Logf("after panic in DrawImage following clip pop: q=%d Q=%d\nstream:\n%s", qs, Qs, stream)
	if qs != Qs {
		t.Errorf("unbalanced q/Q (%d vs %d) after panic recovery in Page.op()", qs, Qs)
	}
}

type panickingImage struct{}

func (panickingImage) ColorModel() color.Model { return color.RGBAModel }
func (panickingImage) Bounds() image.Rectangle { panic("boom in Bounds") }
func (panickingImage) At(x, y int) color.Color { return color.Black }

package pdfrender

import (
	"image"
	"math"
	"testing"

	"browser/internal/geom"
	"browser/pdfread"
)

func TestGlyphRune(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rune
		ok   bool
	}{
		{"A", 'A', true}, {"fi", 0xFB01, true}, {"f_f_i", 0xFB03, true}, {"f_f_l.alt", 0xFB04, true},
		{"uni00AD", 0xAD, true}, {"sfthyphen", 0xAD, true}, {"a_b", 0, false}, {"", 0, false},
	} {
		r, ok := glyphRune(tc.name)
		if r != tc.r || ok != tc.ok {
			t.Errorf("glyphRune(%q) = %U %v, want %U %v", tc.name, r, ok, tc.r, tc.ok)
		}
	}
	if alts := altGlyphNames("f_f_i"); len(alts) == 0 || alts[0] != "ffi" {
		t.Errorf("altGlyphNames(f_f_i) = %q", alts)
	}
	if alts := altGlyphNames("sfthyphen"); !contains(alts, "hyphen") {
		t.Errorf("altGlyphNames(sfthyphen) = %q", alts)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestExpertText(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"Asmall", "a"}, {"Aacutesmall", "á"}, {"oneoldstyle", "1"}, {"dollaroldstyle", "$"},
		{"A", "A"}, {"onesuperior", "¹"}, {"Asmall.alt", "a"},
	} {
		s, _ := glyphNameUnicode(tc.name)
		if got := expertText(tc.name, s); got != tc.want {
			t.Errorf("expertText(%q, %q) = %q, want %q", tc.name, s, got, tc.want)
		}
	}
}

func TestStandardWidths(t *testing.T) {
	for _, tc := range []struct {
		font, glyph string
		w           float64
	}{
		{"Helvetica", "A", 667}, {"Helvetica", "quoteright", 222}, {"Helvetica", "quotesingle", 191},
		{"Helvetica", "eacute", 556}, {"Helvetica", "iacute", 278}, {"Helvetica", "i", 222},
		{"Helvetica", "Aacute", 667}, {"Helvetica", "endash", 556}, {"Helvetica", "space", 278},
		{"Helvetica-Oblique", "m", 833}, {"Arial,Bold", "A", 722}, {"Arial-BoldMT", "fi", 611},
		{"Times-Bold", "W", 1000}, {"TimesNewRomanPS-BoldItalicMT", "A", 667}, {"Times-Roman", "quoteleft", 333},
		{"Times-Italic", "emdash", 889}, {"Courier-Bold", "W", 600}, {"CourierNewPSMT", "ccedilla", 600},
	} {
		w, ok := standardWidth(standardFamily(tc.font), tc.glyph)
		if !ok || w != tc.w {
			t.Errorf("%s %s: %v %v, want %v", tc.font, tc.glyph, w, ok, tc.w)
		}
	}
	for _, f := range []string{"ArialNarrow", "Arial-Black", "Verdana", "Symbol", "HelveticaNeue-Light"} {
		if fam := standardFamily(f); fam != stdNone {
			t.Errorf("%s: family %d", f, fam)
		}
	}
	if _, ok := standardWidth(stdHelv, "uni4E00"); ok {
		t.Error("CJK width from Helvetica metrics")
	}
	if b := baseLetter(0x01C6); b != 0 { // dž is a digraph
		t.Errorf("baseLetter(dž) = %q", b)
	}

	// a non-embedded Helvetica without /Widths gets the standard widths;
	// one with /Widths keeps them
	d, err := pdfread.Open(buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
	}, ""), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(d, Options{})
	f := r.parseFont(pdfread.Dict{"Type": pdfread.Name("Font"), "Subtype": pdfread.Name("Type1"),
		"BaseFont": pdfread.Name("Helvetica"), "Encoding": pdfread.Name("WinAnsiEncoding")}, nil)
	if f.subst != nil {
		for code, want := range map[int]float64{'A': 667, 'i': 222, 0xED: 278, 0x96: 556, 0x27: 191, 0x92: 222} {
			if got := f.width(uint32(code), nil); got != want {
				t.Errorf("Helvetica code %#x: width %v, want %v", code, got, want)
			}
		}
	}
	f = r.parseFont(pdfread.Dict{"Type": pdfread.Name("Font"), "Subtype": pdfread.Name("Type1"),
		"BaseFont": pdfread.Name("Helvetica"), "FirstChar": 65, "Widths": pdfread.Array{900}}, nil)
	if got := f.width('A', nil); got != 900 {
		t.Errorf("explicit width %v", got)
	}
	if got := f.width('B', nil); !(got != 667 || f.subst == nil) {
		t.Errorf("standard width applied despite /Widths: %v", got)
	}
}

// Several characters for one code (ToUnicode "xyz") are all drawn by a
// substitute face, not just the first.
func TestSubstituteSeveralRunes(t *testing.T) {
	cmapData := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <00> <FF> endcodespacerange " +
		"2 beginbfchar <41> <00780079007A> <42> <0078> endbfchar endcmap CMapName currentdict /CMap defineresource pop end end"
	d, err := pdfread.Open(buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
		stream("", cmapData),
	}, ""), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(d, Options{})
	f := r.parseFont(pdfread.Dict{"Type": pdfread.Name("Font"), "Subtype": pdfread.Name("Type1"),
		"BaseFont": pdfread.Name("Verdana"), "ToUnicode": pdfread.Ref{Num: 3}}, nil)
	if f.subst == nil {
		t.Skip("no substitute face installed")
	}
	three, one := f.glyphFor(r, 'A', 1), f.glyphFor(r, 'B', 1)
	if three.path == nil || one.path == nil {
		t.Fatal("no glyph paths")
	}
	if !(three.width > 2.5*one.width) {
		t.Errorf("xyz advance %v vs x %v", three.width, one.width)
	}
	if b3, b1 := three.path.Bounds(), one.path.Bounds(); !(b3.W() > 2*b1.W()) {
		t.Errorf("xyz drawn %v wide, x %v", b3.W(), b1.W())
	}
}

func TestDeviceRotation(t *testing.T) {
	for _, rot := range []int{0, 90, 180, 270} {
		g := pageGeometry(&pdfread.Page{MediaBox: pdfread.Rect{X1: 200, Y1: 100}, CropBox: pdfread.Rect{X1: 200, Y1: 100}, UserUnit: 1}, rot)
		if got := deviceRotation(geom.Scale(2, 2).Mul(g.Matrix)); got != rot {
			t.Errorf("rotation %d detected as %d", rot, got)
		}
	}
}

// A NoRotate annotation stays upright on a rotated page.
func TestNoRotateAnnotation(t *testing.T) {
	for _, tc := range []struct {
		flags int
		wide  bool
	}{{4, false}, {4 | 16, true}} {
		ap := "0 0 1 rg 0 0 40 20 re f"
		data := buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Rotate 90 /Contents 4 0 R /Annots [5 0 R] >>",
			stream("", ""),
			"<< /Type /Annot /Subtype /Stamp /Rect [80 80 120 100] /F " + itoa(tc.flags) + " /AP << /N 6 0 R >> >>",
			stream("/Type /XObject /Subtype /Form /BBox [0 0 40 20]", ap),
		}, "")
		d, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		img, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1})
		if err != nil {
			t.Fatal(err)
		}
		b := blueBounds(img)
		if b.Empty() {
			t.Fatalf("flags %d: annotation not drawn", tc.flags)
		}
		if wide := b.Dx() > b.Dy(); wide != tc.wide {
			t.Errorf("flags %d: drawn %v (wide %v, want %v)", tc.flags, b, wide, tc.wide)
		}
		if tc.wide && (math.Abs(float64(b.Dx()-40)) > 2 || math.Abs(float64(b.Dy()-20)) > 2) {
			t.Errorf("upright annotation %v, want 40x20", b)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func blueBounds(img *image.RGBA) image.Rectangle {
	var r image.Rectangle
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.B > 200 && c.R < 80 && c.G < 80 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

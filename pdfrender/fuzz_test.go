package pdfrender

import (
	"testing"
	"time"

	"browser/pdfread"
)

// FuzzPSCalculator compiles and runs PostScript calculator functions.
func FuzzPSCalculator(f *testing.F) {
	for _, s := range []string{"{ add }", "{ 2 copy mul 3 1 roll add }", "{ dup 0 lt { neg } if sqrt }",
		"{ true not { 1 } { 2 } ifelse }", "{ 1 2 bitshift 10 3 idiv 10 3 mod 0 1 atan }", "{ 3 index exch pop cvi cvr }",
		"{ { { { 1 } if } if } if }", "{ 0 1 2 3 4 5 6 7 8 9 99 copy }"} {
		f.Add([]byte(s), 0.5, 0.25)
	}
	f.Fuzz(func(t *testing.T, src []byte, a, b float64) {
		p, err := compilePS(src)
		if err != nil {
			return
		}
		st := make([]float64, psStackMax)
		st[0], st[1] = a, b
		n := p.run(st, 2)
		if n < 0 || n > psStackMax {
			t.Fatalf("stack size %d", n)
		}
	})
}

// FuzzCMap parses CMaps and maps codes through them.
func FuzzCMap(f *testing.F) {
	f.Add([]byte("/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <0000> <FFFF> endcodespacerange "+
		"2 beginbfrange <0000> <00FF> <0041> <0100> <0102> [<0061> <0062006300640065> <D83DDE00>] endbfrange "+
		"1 begincidrange <0300> <03FF> 5 endcidrange 1 begincidchar <1234> 7 endcidchar endcmap"), []byte{0, 0x41, 1, 1, 3, 4})
	f.Add([]byte("/WMode 1 def /Identity-H usecmap 1 begincodespacerange <00> <80> <8140> <FEFE> endcodespacerange"), []byte{0x81, 0x41, 0x20})
	f.Fuzz(func(t *testing.T, data, codes []byte) {
		r := &Renderer{fonts: map[pdfread.Object]*pdfFont{}}
		c := r.parseCMap(data, 0)
		if c == nil {
			return
		}
		for s, i := codes, 0; len(s) > 0 && i < 1000; i++ {
			code, n := c.next(s)
			if n <= 0 || n > len(s) {
				t.Fatalf("next consumed %d of %d", n, len(s))
			}
			c.cid(code, n)
			c.toUnicode(code)
			s = s[n:]
		}
	})
}

// FuzzRender renders fuzzed documents and content streams, bounded by a
// budget.
func FuzzRender(f *testing.F) {
	f.Add(pageDoc("1 0 0 rg 10 10 50 50 re f 0 0 1 RG 5 w 0 0 m 100 100 l S", "<< >>"))
	f.Add(pageDoc("BT /F1 12 Tf 10 50 Td (Hello) Tj [(A) -500 (B)] TJ ET", "<< /Font << /F1 5 0 R >> >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding << /Differences [65 /B /C] >> >>"))
	f.Add(pageDoc("q 50 0 0 50 10 10 cm /Im1 Do Q /Fm1 Do", "<< /XObject << /Im1 5 0 R /Fm1 6 0 R >> >>",
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceRGB /BitsPerComponent 8", "\xff\x00\x00\x00\xff\x00\x00\x00\xff\xff\xff\xff"),
		stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency >>", "0.5 g 0 0 30 30 re f /Fm1 Do")))
	f.Add(pageDoc("/Sh1 sh /P1 scn", "<< /Shading << /Sh1 5 0 R >> >>",
		"<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [0 0 100 0] /Function << /FunctionType 2 /Domain [0 1] /C0 [1 0 0] /C1 [0 0 1] /N 1 >> /Extend [true true] >>"))
	f.Add(pageDoc("/GS1 gs 0 0 100 100 re f", "<< /ExtGState << /GS1 5 0 R >> >>",
		"<< /CA 0.5 /ca 0.5 /BM /Multiply /SMask << /S /Luminosity /G 6 0 R >> >>",
		stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100]", "/Sh sh")))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			return
		}
		r := New(d, Options{})
		for i := 0; i < d.NumPages() && i < 3; i++ {
			b := &pdfread.Budget{MaxOps: 200000, MaxDecoded: 16 << 20, MaxPixels: 4 << 20, MaxFonts: 50, Deadline: time.Now().Add(2 * time.Second)}
			r.RenderPage(i, RenderOptions{Scale: 0.5, Budget: b})
			r.PageText(i, 90, &pdfread.Budget{MaxOps: 200000, MaxDecoded: 16 << 20, MaxPixels: 4 << 20, MaxFonts: 50})
		}
	})
}

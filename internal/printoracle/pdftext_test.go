package printoracle

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// buildPDF assembles objects (bodies without "N 0 obj") into a PDF with
// a classic xref table; streams are given as [2]string{dict, data}.
func buildPDF(objs []any, root int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := make([]int, len(objs)+1)
	for i, o := range objs {
		offs[i+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n", i+1)
		switch x := o.(type) {
		case string:
			b.WriteString(x)
		case [2]string:
			fmt.Fprintf(&b, "%s/Length %d>>\nstream\n%s\nendstream", strings.TrimSuffix(x[0], ">>"), len(x[1]), x[1])
		}
		b.WriteString("\nendobj\n")
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&b, "trailer\n<</Size %d/Root %d 0 R>>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, root, xref)
	return b.Bytes()
}

func deflate(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

const toUni = `/CIDInit /ProcSet findresource begin 12 dict begin begincmap
1 begincodespacerange <0000> <FFFF> endcodespacerange
2 beginbfchar <0001> <0048> <0002> <0069> endbfchar
1 beginbfrange <0003> <0005> <0061> endbfrange
1 beginbfrange <0010> <0011> [<00660069> <0020>] endbfrange
endcmap CMapName currentdict /CMap defineresource pop end end`

func testDoc() []byte {
	content := "BT /F1 12 Tf 1 0 0 1 72 720 Tm <00010002> Tj ET\n" +
		"q 2 0 0 2 0 0 cm BT /F1 10 Tf 36 300 Td [<0003> -500 <00040005>] TJ 12 TL T* <0003> Tj ET Q\n" +
		"BT /F1 10 Tf 0 14 TD 100 100 Td <0010> Tj ET\n"
	objs := []any{
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1/MediaBox[0 0 612 792]>>",
		"<</Type/Page/Parent 2 0 R/Resources<</Font<</F1 5 0 R>>>>/Contents 4 0 R>>",
		[2]string{"<</Filter/FlateDecode>>", deflate(content)},
		"<</Type/Font/Subtype/Type0/BaseFont/X/Encoding/Identity-H/DescendantFonts[6 0 R]/ToUnicode 7 0 R>>",
		"<</Type/Font/Subtype/CIDFontType2/BaseFont/X/DW 500/W[1[600 250] 3 5 400]>>",
		[2]string{"<<>>", toUni},
	}
	return buildPDF(objs, 1)
}

func TestExtractClassic(t *testing.T) {
	pages, err := ExtractText(testDoc())
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 {
		t.Fatalf("pages = %d", len(pages))
	}
	p := pages[0]
	if math.Abs(p.W-816) > 0.01 || math.Abs(p.H-1056) > 0.01 {
		t.Errorf("size %vx%v", p.W, p.H)
	}
	g := p.Glyphs
	if len(g) < 7 {
		t.Fatalf("glyphs: %+v", g)
	}
	// "Hi" at 72,720 pt -> 96, (792-720)*4/3 = 96 px
	if g[0].Text != "H" || math.Abs(g[0].X-96) > 0.01 || math.Abs(g[0].Y-96) > 0.01 {
		t.Errorf("H: %+v", g[0])
	}
	// advance of H: 600/1000*12pt = 7.2pt = 9.6px
	if math.Abs(g[1].X-(96+9.6)) > 0.01 || g[1].Text != "i" {
		t.Errorf("i: %+v", g[1])
	}
	// scaled block: a at (72,600)pt, size 20pt
	if g[2].Text != "a" || math.Abs(g[2].X-96) > 0.01 || math.Abs(g[2].Y-(792-600)*ptToPx) > 0.01 || math.Abs(g[2].Size-20*ptToPx) > 0.01 {
		t.Errorf("a: %+v", g[2])
	}
	// TJ -500 at 10pt*2: a advance 400/1000*20=8pt, then +10pt
	if math.Abs(g[3].X-(72+8+10)*ptToPx) > 0.01 || g[3].Text != "b" {
		t.Errorf("b: %+v", g[3])
	}
	lines := p.Lines()
	var texts []string
	for _, l := range lines {
		texts = append(texts, l.Text)
	}
	got := strings.Join(texts, "|")
	if got != "Hi|a bc|a|fi" {
		t.Errorf("lines = %q", got)
	}
	if !strings.Contains(got, "fi") {
		t.Errorf("ligature mapping missing: %q", got)
	}
}

// TestClip: glyphs outside the clip box are dropped.
func TestClip(t *testing.T) {
	content := "q 0 0 100 100 re W n BT /F1 12 Tf 50 50 Td <0001> Tj 150 0 Td <0001> Tj ET Q BT /F1 12 Tf 300 50 Td <0002> Tj ET"
	objs := []any{
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1/MediaBox[0 0 612 792]>>",
		"<</Type/Page/Parent 2 0 R/Resources<</Font<</F1 5 0 R>>>>/Contents 4 0 R>>",
		[2]string{"<<>>", content},
		"<</Type/Font/Subtype/Type0/BaseFont/X/Encoding/Identity-H/DescendantFonts[6 0 R]/ToUnicode 7 0 R>>",
		"<</Type/Font/Subtype/CIDFontType2/BaseFont/X/DW 500>>",
		[2]string{"<<>>", toUni},
	}
	pages, err := ExtractText(buildPDF(objs, 1))
	if err != nil {
		t.Fatal(err)
	}
	var s string
	for _, g := range pages[0].Glyphs {
		s += g.Text
	}
	if s != "Hi" {
		t.Errorf("visible glyphs %q, want \"Hi\"", s)
	}
}

// TestExtractXrefStream: xref stream with predictor + object stream.
func TestExtractXrefStream(t *testing.T) {
	content := "BT /F1 12 Tf 50 100 Td (Hello) Tj ET"
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	offs := map[int]int{}
	obj := func(n int, s string) {
		offs[n] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, s)
	}
	// objects 1 (catalog) and 2 (pages) live in object stream 5
	objStmHdr := "1 0 2 30 "
	o1 := "<</Type/Catalog/Pages 2 0 R>>"
	o1 += strings.Repeat(" ", 30-len(o1))
	o2 := "<</Type/Pages/Kids[3 0 R]/Count 1>>"
	stm := objStmHdr + o1 + o2
	z := deflate(stm)
	obj(3, "<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Resources<</Font<</F1 6 0 R>>>>/Contents 4 0 R>>")
	obj(4, fmt.Sprintf("<</Length %d>>\nstream\n%s\nendstream", len(content), content))
	obj(5, fmt.Sprintf("<</Type/ObjStm/N 2/First %d/Filter/FlateDecode/Length %d>>\nstream\n%s\nendstream", len(objStmHdr), len(z), z))
	obj(6, "<</Type/Font/Subtype/Type1/BaseFont/Helvetica/FirstChar 72/Widths[722 556 0 0 222 222 0 556]>>")
	xrefOff := b.Len()
	// rows: type(1) field2(2) field3(1), PNG Up predictor
	rows := [][]byte{
		{0, 0, 0, 0},
		{2, 0, 5, 0},
		{2, 0, 5, 1},
		{1, byte(offs[3] >> 8), byte(offs[3]), 0},
		{1, byte(offs[4] >> 8), byte(offs[4]), 0},
		{1, byte(offs[5] >> 8), byte(offs[5]), 0},
		{1, byte(offs[6] >> 8), byte(offs[6]), 0},
		{1, byte(xrefOff >> 8), byte(xrefOff), 0},
	}
	var raw []byte
	prev := make([]byte, 4)
	for _, r := range rows {
		raw = append(raw, 2)
		for i := range r {
			raw = append(raw, r[i]-prev[i])
		}
		prev = r
	}
	zx := deflate(string(raw))
	obj(7, fmt.Sprintf("<</Type/XRef/Size 8/W[1 2 1]/Root 1 0 R/Filter/FlateDecode/DecodeParms<</Predictor 12/Columns 4>>/Length %d>>\nstream\n%s\nendstream", len(zx), zx))
	fmt.Fprintf(&b, "startxref\n%d\n%%%%EOF\n", xrefOff)
	pages, err := ExtractText(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 {
		t.Fatalf("pages = %d", len(pages))
	}
	ls := pages[0].Lines()
	if len(ls) != 1 || ls[0].Text != "Hello" {
		t.Fatalf("lines = %+v", ls)
	}
	if math.Abs(pages[0].W-200*ptToPx) > 0.01 {
		t.Errorf("width %v", pages[0].W)
	}
	// o has no width in /Widths (0): next glyph at same x as o
	g := pages[0].Glyphs
	if math.Abs(g[1].X-g[0].X-722.0/1000*12*ptToPx) > 0.01 {
		t.Errorf("advance: %+v", g[:2])
	}
}

// TestBrokenXref: wrong startxref falls back to scanning objects.
func TestBrokenXref(t *testing.T) {
	d := testDoc()
	i := bytes.LastIndex(d, []byte("startxref"))
	broken := append(append([]byte{}, d[:i]...), []byte("startxref\n12\n%%EOF\n")...)
	pages, err := ExtractText(broken)
	if err != nil || len(pages) != 1 || len(pages[0].Glyphs) == 0 {
		t.Fatalf("pages=%d err=%v", len(pages), err)
	}
}

func FuzzExtractText(f *testing.F) {
	f.Add(testDoc())
	f.Add([]byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj trailer<</Root 1 0 R>>"))
	f.Add([]byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 1 0 R/Kids[1 0 R]>>endobj trailer<</Root 1 0 R>>"))
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data []byte) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			pages, _ := ExtractText(data)
			for i := range pages {
				pages[i].Lines()
				pages[i].Words()
			}
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("hang on %q", data)
		}
	})
}

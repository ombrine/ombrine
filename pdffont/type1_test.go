package pdffont

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/gfx/text/sfnt"
)

// ---- Type 1 font builder (test encoder) ----

// encrypt is the inverse of decrypt.
func encrypt(src []byte, r uint16) []byte {
	out := make([]byte, len(src))
	for i, p := range src {
		c := p ^ byte(r>>8)
		out[i] = c
		r = (uint16(c)+r)*52845 + 22719
	}
	return out
}

// Charstring operators for csEnc.
type t1op int

const (
	opHstem t1op = 1
	opVstem t1op = 3
	opVmove t1op = 4
	opRline t1op = 5
	opHline t1op = 6
	opVline t1op = 7
	opRRcrv t1op = 8
	opClose t1op = 9
	opCall  t1op = 10
	opRet   t1op = 11
	opHsbw  t1op = 13
	opEnd   t1op = 14
	opRmove t1op = 21
	opHmove t1op = 22
	opVHcrv t1op = 30
	opHVcrv t1op = 31
	// escapes (12 x) encoded as 1200+x
	opDotsec   t1op = 1200
	opSeac     t1op = 1206
	opSbw      t1op = 1207
	opDiv      t1op = 1212
	opOther    t1op = 1216
	opPop      t1op = 1217
	opSetPoint t1op = 1233
)

// csEnc encodes a Type 1 charstring from ints and t1ops.
func csEnc(items ...any) []byte {
	var b []byte
	for _, it := range items {
		switch v := it.(type) {
		case int:
			switch {
			case v >= -107 && v <= 107:
				b = append(b, byte(v+139))
			case v >= 108 && v <= 1131:
				v -= 108
				b = append(b, byte(v/256+247), byte(v%256))
			case v >= -1131 && v <= -108:
				v = -v - 108
				b = append(b, byte(v/256+251), byte(v%256))
			default:
				u := uint32(int32(v))
				b = append(b, 255, byte(u>>24), byte(u>>16), byte(u>>8), byte(u))
			}
		case t1op:
			if v >= 1200 {
				b = append(b, 12, byte(v-1200))
			} else {
				b = append(b, byte(v))
			}
		default:
			panic(fmt.Sprintf("csEnc: %T", it))
		}
	}
	return b
}

type t1Font struct {
	name     string
	matrix   string // e.g. "[0.001 0 0 0.001 0 0]"
	encoding string // cleartext /Encoding value; "" = StandardEncoding
	lenIV    int    // -1 = unencrypted charstrings; default 4 when lenIVSet false
	lenIVSet bool
	subrs    [][]byte
	glyphs   []struct {
		name string
		cs   []byte
	}
	rd, nd, np string
}

func (f *t1Font) glyph(name string, cs []byte) {
	f.glyphs = append(f.glyphs, struct {
		name string
		cs   []byte
	}{name, cs})
}

// cleartext returns the cleartext part ending with "eexec\r".
func (f *t1Font) cleartext() []byte {
	var b bytes.Buffer
	b.WriteString("%!PS-AdobeFont-1.0: " + f.name + " 001.000\n")
	b.WriteString("11 dict begin\n/FontInfo 2 dict dup begin\n/Notice (A (nested) string \\) with { braces) readonly def\nend readonly def\n")
	fmt.Fprintf(&b, "/FontName /%s def\n/PaintType 0 def\n/FontType 1 def\n", f.name)
	m := f.matrix
	if m == "" {
		m = "[0.001 0 0 0.001 0 0]"
	}
	fmt.Fprintf(&b, "/FontMatrix %s readonly def\n", m)
	b.WriteString("/FontBBox {-10 -20 1000 900} readonly def\n")
	enc := f.encoding
	if enc == "" {
		enc = "StandardEncoding def"
	}
	b.WriteString("/Encoding " + enc + "\n")
	b.WriteString("currentdict end\ncurrentfile eexec\r")
	return b.Bytes()
}

// private returns the plaintext private part.
func (f *t1Font) private() []byte {
	rd, nd, np := f.rd, f.nd, f.np
	if rd == "" {
		rd, nd, np = "RD", "ND", "NP"
	}
	lenIV := 4
	if f.lenIVSet {
		lenIV = f.lenIV
	}
	enc := func(cs []byte) []byte {
		if lenIV < 0 {
			return cs
		}
		pre := make([]byte, lenIV)
		for i := range pre {
			pre[i] = byte(17 * (i + 1))
		}
		return encrypt(append(pre, cs...), charstringKey)
	}
	var b bytes.Buffer
	b.WriteString("dup /Private 8 dict dup begin\n")
	fmt.Fprintf(&b, "/%s {string currentfile exch readstring pop} executeonly def\n", rd)
	fmt.Fprintf(&b, "/%s {noaccess def} executeonly def\n", nd)
	fmt.Fprintf(&b, "/%s {noaccess put} executeonly def\n", np)
	b.WriteString("/MinFeature {16 16} def\n/password 5839 def\n")
	if f.lenIVSet {
		fmt.Fprintf(&b, "/lenIV %d def\n", f.lenIV)
	}
	b.WriteString("/OtherSubrs [ {} {} {} { systemdict /internaldict known not {pop 3} if } ] noaccess def\n")
	if f.subrs != nil {
		fmt.Fprintf(&b, "/Subrs %d array\n", len(f.subrs))
		for i, s := range f.subrs {
			e := enc(s)
			fmt.Fprintf(&b, "dup %d %d %s ", i, len(e), rd)
			b.Write(e)
			fmt.Fprintf(&b, " %s\n", np)
		}
		b.WriteString("ND\n")
	}
	fmt.Fprintf(&b, "2 index /CharStrings %d dict dup begin\n", len(f.glyphs))
	for _, g := range f.glyphs {
		e := enc(g.cs)
		fmt.Fprintf(&b, "/%s %d %s ", g.name, len(e), rd)
		b.Write(e)
		fmt.Fprintf(&b, " %s\n", nd)
	}
	b.WriteString("end\nend\nreadonly put\nnoaccess put\ndup /FontName get exch definefont pop\nmark currentfile closefile\n")
	return b.Bytes()
}

func (f *t1Font) eexec() []byte {
	return encrypt(append([]byte{0x80, 0x31, 0xF5, 0x22}, f.private()...), eexecKey)
}

const t1Trailer = "\n0000000000000000000000000000000000000000000000000000000000000000\ncleartomark\n"

// binary returns the PDF FontFile form with a binary eexec section.
func (f *t1Font) binary() []byte {
	return append(append(f.cleartext(), f.eexec()...), t1Trailer...)
}

// hexForm returns the PFA form with a hex eexec section.
func (f *t1Font) hexForm() []byte {
	h := strings.ToUpper(hex.EncodeToString(f.eexec()))
	var b strings.Builder
	for i := 0; i < len(h); i += 64 {
		b.WriteString(h[i:min(i+64, len(h))])
		b.WriteString("\n")
	}
	return append(append(f.cleartext(), b.String()...), t1Trailer...)
}

// pfb returns the PFB form.
func (f *t1Font) pfb() []byte {
	seg := func(t byte, d []byte) []byte {
		n := len(d)
		return append([]byte{0x80, t, byte(n), byte(n >> 8), byte(n >> 16), byte(n >> 24)}, d...)
	}
	var b []byte
	b = append(b, seg(1, f.cleartext())...)
	b = append(b, seg(2, f.eexec())...)
	b = append(b, seg(1, []byte(t1Trailer))...)
	return append(b, 0x80, 3)
}

// standardSubrs are the four fixed Subrs (flex and hint replacement).
func standardSubrs() [][]byte {
	return [][]byte{
		csEnc(3, 0, opOther, opPop, opPop, opSetPoint, opRet),
		csEnc(0, 1, opOther, opRet),
		csEnc(0, 2, opOther, opRet),
		csEnc(opRet),
	}
}

func testFont() *t1Font {
	f := &t1Font{name: "TestFont"}
	f.subrs = append(standardSubrs(),
		csEnc(0, 100, opHstem, opRet),                 // 4: hint subr
		csEnc(100, 0, opRline, opRet),                 // 5: draw
		csEnc(0, 100, opRline, 5, opCall, opRet),      // 6: nested
		csEnc(opRet),                                  // 7
		csEnc(30, 30, opRmove, 7, opCall, opRet),      // 8
		csEnc(2000, 2, opDiv, opRet),                  // 9: leaves 1000
		csEnc(50, 1, opRline, opEnd),                  // 10: endchar inside a subr
		csEnc(-100, 0, opRline, opClose, opRet),       // 11
		csEnc(10, 20, 30, 40, 50, 60, opRRcrv, opRet), // 12
	)
	f.glyph(".notdef", csEnc(0, 250, opHsbw, opEnd))
	f.glyph("space", csEnc(0, 278, opHsbw, opEnd))
	// A rectangle 100x200 with lsb 50.
	f.glyph("A", csEnc(50, 600, opHsbw, 0, 0, opRmove, 100, opHline, 200, opVline, -100, opHline, opClose, opEnd))
	// Using subroutines and hint replacement.
	f.glyph("B", csEnc(0, 500, opHsbw, 0, 0, opRmove,
		4, 1, 3, opOther, opPop, opCall, // hint replacement
		6, opCall, 11, opCall, opEnd))
	// div operands.
	f.glyph("C", csEnc(0, 3000, 3, opDiv, opHsbw, 10, 10, opRmove, 9, opCall, 0, opRline, opClose, opEnd))
	// Flex: two curves from (0,0) through reference point (50,10).
	f.glyph("D", csEnc(0, 500, opHsbw, 0, 0, opRmove,
		1, opCall, // start flex
		50, 10, opRmove, 2, opCall, // reference point
		-40, 0, opRmove, 2, opCall, // c1 (10,10)
		20, 5, opRmove, 2, opCall, // c2 (30,15)
		20, -5, opRmove, 2, opCall, // p3 (50,10)
		20, -5, opRmove, 2, opCall, // c3 (70,5)
		20, -5, opRmove, 2, opCall, // c4 (90,0)
		10, 0, opRmove, 2, opCall, // p6 (100,0)
		50, 100, 0, 0, opCall, // flex end: height, x, y
		0, 100, opRline, opClose, opEnd))
	// Curves with vh/hv forms and sbw.
	f.glyph("E", csEnc(5, 6, 700, 0, opSbw, 0, 0, opRmove, 10, 20, 30, 40, opVHcrv, 10, 20, 30, 40, opHVcrv, opClose, opEnd))
	// Glyph ending inside a subroutine.
	f.glyph("F", csEnc(0, 100, opHsbw, 0, 0, opRmove, 10, opCall))
	// Accent: a small square at lsb 20.
	f.glyph("acute", csEnc(20, 333, opHsbw, 0, 500, opRmove, 50, opHline, 50, opVline, -50, opHline, opClose, opEnd))
	// seac: A + acute (StandardEncoding codes 65 and 194).
	f.glyph("Aacute", csEnc(50, 600, opHsbw, 20, 100, 50, 65, 194, opSeac))
	// Drawing without a moveto after closepath, and a subr-only path.
	f.glyph("G", csEnc(0, 400, opHsbw, 8, opCall, 12, opCall, opClose, 10, 0, opRline, 0, 10, opRline, opClose, opEnd))
	return f
}

func segStr(segs []sfnt.Segment) string {
	var b strings.Builder
	for _, s := range segs {
		switch s.Op {
		case sfnt.SegMoveTo:
			fmt.Fprintf(&b, "M%g,%g ", s.Args[0].X, s.Args[0].Y)
		case sfnt.SegLineTo:
			fmt.Fprintf(&b, "L%g,%g ", s.Args[0].X, s.Args[0].Y)
		case sfnt.SegQuadTo:
			fmt.Fprintf(&b, "Q%g,%g,%g,%g ", s.Args[0].X, s.Args[0].Y, s.Args[1].X, s.Args[1].Y)
		case sfnt.SegCubeTo:
			fmt.Fprintf(&b, "C%g,%g,%g,%g,%g,%g ", s.Args[0].X, s.Args[0].Y, s.Args[1].X, s.Args[1].Y, s.Args[2].X, s.Args[2].Y)
		}
	}
	return strings.TrimSpace(b.String())
}

func segPoints(op sfnt.SegmentOp) int {
	switch op {
	case sfnt.SegQuadTo:
		return 2
	case sfnt.SegCubeTo:
		return 3
	}
	return 1
}

// checkClosed verifies the contour invariants of an outline.
func checkClosed(t *testing.T, what string, segs []sfnt.Segment) {
	t.Helper()
	var start, cur sfnt.Point
	open := false
	for i, s := range segs {
		end := s.Args[segPoints(s.Op)-1]
		if s.Op == sfnt.SegMoveTo {
			if open && cur != start {
				t.Errorf("%s: contour before segment %d not closed", what, i)
			}
			start, open = end, true
		} else if !open {
			t.Errorf("%s: segment %d without moveto", what, i)
		}
		cur = end
	}
	if open && cur != start {
		t.Errorf("%s: last contour not closed", what)
	}
}

func TestType1Forms(t *testing.T) {
	f := testFont()
	forms := map[string][]byte{"binary": f.binary(), "hex": f.hexForm(), "pfb": f.pfb()}
	for name, data := range forms {
		t.Run(name, func(t *testing.T) {
			if got := Sniff(data); got != FormatType1 {
				t.Errorf("Sniff = %v", got)
			}
			ft, err := ParseType1(data)
			if err != nil {
				t.Fatal(err)
			}
			checkType1Glyphs(t, ft)
		})
	}
}

func checkType1Glyphs(t *testing.T, ft *Type1) {
	t.Helper()
	if ft.Name() != "TestFont" {
		t.Errorf("Name = %q", ft.Name())
	}
	if ft.FontMatrix() != DefaultFontMatrix {
		t.Errorf("FontMatrix = %v", ft.FontMatrix())
	}
	if ft.FontBBox() != [4]float64{-10, -20, 1000, 900} {
		t.Errorf("FontBBox = %v", ft.FontBBox())
	}
	if e := ft.Encoding(); e[65] != "A" || e[194] != "acute" || e[0] != "" {
		t.Errorf("Encoding: %q %q", e[65], e[194])
	}
	if !ft.HasGlyph("Aacute") || ft.HasGlyph("Z") {
		t.Error("HasGlyph")
	}
	names := ft.GlyphNames()
	if len(names) != 11 || names[0] != ".notdef" {
		t.Errorf("GlyphNames = %v", names)
	}
	cases := []struct {
		glyph string
		width float64
		want  string
	}{
		{".notdef", 250, ""},
		{"A", 600, "M50,0 L150,0 L150,200 L50,200 L50,0"},
		{"B", 500, "M0,0 L0,100 L100,100 L0,100 L0,0"},
		{"C", 1000, "M10,10 L1010,10 L10,10"},
		{"D", 500, "M0,0 C10,10,30,15,50,10 C70,5,90,0,100,0 L100,100 L0,0"},
		{"E", 700, "M5,6 C5,16,25,46,65,46 C75,46,95,76,95,116 L5,6"},
		{"F", 100, "M0,0 L50,1 L0,0"},
		{"Aacute", 600, "M50,0 L150,0 L150,200 L50,200 L50,0 M150,550 L200,550 L200,600 L150,600 L150,550"},
		{"G", 400, "M30,30 C40,50,70,90,120,150 L30,30 M120,150 L130,150 L130,160 L120,150"},
	}
	for _, c := range cases {
		segs, w, err := ft.Glyph(c.glyph)
		if err != nil {
			t.Errorf("%s: %v", c.glyph, err)
			continue
		}
		if w != c.width {
			t.Errorf("%s: width %v, want %v", c.glyph, w, c.width)
		}
		if got := segStr(segs); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.glyph, got, c.want)
		}
		checkClosed(t, c.glyph, segs)
	}
	if _, _, err := ft.Glyph("nonexistent"); err != ErrNotFound {
		t.Errorf("missing glyph: %v", err)
	}
}

func TestType1Variants(t *testing.T) {
	// Alternative RD/ND/NP names, unencrypted charstrings, custom
	// encodings and a font matrix.
	f := testFont()
	f.rd, f.nd, f.np = "-|", "|-", "|"
	f.lenIV, f.lenIVSet = -1, true
	f.matrix = "[0.002 0 0.0005 0.002 0 0]"
	f.encoding = "256 array\n0 1 255 {1 index exch /.notdef put} for\ndup 65 /B put\ndup 66 /A put\nreadonly def"
	ft, err := ParseType1(f.binary())
	if err != nil {
		t.Fatal(err)
	}
	if m := ft.FontMatrix(); m != [6]float64{0.002, 0, 0.0005, 0.002, 0, 0} {
		t.Errorf("FontMatrix = %v", m)
	}
	e := ft.Encoding()
	if e[65] != "B" || e[66] != "A" || e[67] != "" || e[32] != "" {
		t.Errorf("Encoding: %q %q %q", e[65], e[66], e[67])
	}
	segs, w, err := ft.Glyph("A")
	if err != nil || w != 600 || segStr(segs) != "M50,0 L150,0 L150,200 L50,200 L50,0" {
		t.Errorf("A: %v %v %s", err, w, segStr(segs))
	}

	f2 := testFont()
	f2.encoding = "[/a /b /c] def"
	f2.lenIV, f2.lenIVSet = 0, true
	ft2, err := ParseType1(f2.hexForm())
	if err != nil {
		t.Fatal(err)
	}
	if e := ft2.Encoding(); e[0] != "a" || e[2] != "c" || e[3] != "" {
		t.Errorf("literal encoding: %q", e[:4])
	}
	if _, w, err := ft2.Glyph("Aacute"); err != nil || w != 600 {
		t.Errorf("Aacute: %v %v", w, err)
	}
}

// TestType1EexecStart checks that binary eexec data starting with
// whitespace bytes is found (the 4 leading cipher bytes are arbitrary).
func TestType1EexecStart(t *testing.T) {
	f := testFont()
	priv := f.private()
	found := false
	for seed := 0; seed < 4096 && !found; seed++ {
		pre := []byte{byte(seed), byte(seed >> 4), 0x55, 0xAA}
		enc := encrypt(append(pre, priv...), eexecKey)
		if !isPSSpace(enc[0]) {
			continue
		}
		found = true
		data := append(append(f.cleartext(), enc...), t1Trailer...)
		ft, err := ParseType1(data)
		if err != nil {
			t.Fatalf("leading 0x%02x: %v", enc[0], err)
		}
		checkType1Glyphs(t, ft)
	}
	if !found {
		t.Skip("no seed produced a whitespace first byte")
	}
}

func TestType1Damaged(t *testing.T) {
	data := testFont().binary()
	// Truncations must never panic; once CharStrings start, some glyphs
	// survive.
	for n := 0; n < len(data); n += 7 {
		ft, err := ParseType1(data[:n])
		if err != nil {
			continue
		}
		for _, g := range ft.GlyphNames() {
			segs, _, _ := ft.Glyph(g)
			checkClosed(t, g, segs)
		}
	}
	if _, err := ParseType1([]byte("%!PS-AdobeFont-1.0\n/FontName /X def\ncurrentfile eexec\n")); err == nil {
		t.Error("font without glyphs accepted")
	}
}

func TestType1Limits(t *testing.T) {
	f := &t1Font{name: "Hostile"}
	// Subr 0 calls itself: recursion depth limit.
	f.subrs = [][]byte{csEnc(0, opCall), csEnc(1, 1, opRline, 1, opCall)}
	f.glyph("rec", csEnc(0, 100, opHsbw, 0, opCall, opEnd))
	// Infinite-ish work: subr 1 draws and recurses (depth bounded), and
	// a long linear charstring exhausts the op budget.
	f.glyph("deep", csEnc(0, 100, opHsbw, 0, 0, opRmove, 1, opCall, opEnd))
	var long []any
	long = append(long, 0, 100, opHsbw, 0, 0, opRmove)
	for i := 0; i < MaxCharstringOps; i++ {
		long = append(long, 1, opHline)
	}
	f.glyph("long", csEnc(long...))
	// Stack overflow, bad callothersubr, division by zero, bad seac.
	var push []any
	for i := 0; i < 60; i++ {
		push = append(push, 1)
	}
	f.glyph("stack", csEnc(push...))
	f.glyph("other", csEnc(0, 100, opHsbw, 1, 2, 3, 40, 0, opOther, opEnd))
	f.glyph("div0", csEnc(0, 100, opHsbw, 5, 0, opDiv, 0, opRmove, opEnd))
	f.glyph("seac", csEnc(0, 100, opHsbw, 0, 0, 0, 65, 300, opSeac))
	f.glyph("seacself", csEnc(0, 100, opHsbw, 0, 0, 0, 65, 65, opSeac))
	f.glyph("A", csEnc(0, 100, opHsbw, 0, 0, 0, 65, 65, opSeac))
	f.glyph("trunc", []byte{139, 139, 13, 255, 1})
	ft, err := ParseType1(f.binary())
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range ft.GlyphNames() {
		segs, _, err := ft.Glyph(g)
		checkClosed(t, g, segs)
		if len(segs) > MaxSegments {
			t.Errorf("%s: %d segments", g, len(segs))
		}
		t.Logf("%s: %d segs, %v", g, len(segs), err)
		switch g {
		case "rec", "deep", "long", "stack", "other", "seac", "seacself", "A", "trunc":
			if err == nil {
				t.Errorf("%s: no error", g)
			}
		}
	}
}

// ---- system fonts (skipped when absent) ----

// afmWidths reads "C code ; WX w ; N name ;" lines of an AFM file.
func afmWidths(t *testing.T, path string) map[string]float64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil // no AFM: widths are not compared
	}
	m := map[string]float64{}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "C ") {
			continue
		}
		var w float64
		var name string
		for _, f := range strings.Split(line, ";") {
			fs := strings.Fields(f)
			if len(fs) == 2 && fs[0] == "WX" {
				fmt.Sscan(fs[1], &w)
			}
			if len(fs) == 2 && fs[0] == "N" {
				name = fs[1]
			}
		}
		if name != "" {
			m[name] = w
		}
	}
	return m
}

func TestType1SystemFonts(t *testing.T) {
	var files []string
	pats := []string{"/usr/share/fonts/type1/urw-base35/*.t1", "/usr/share/fonts/type1/texlive-fonts-recommended/*.pfb"}
	if g := os.Getenv("PDFFONT_T1_GLOB"); g != "" {
		pats = strings.Fields(g)
	}
	for _, pat := range pats {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Skip("no system Type 1 fonts")
	}
	// All fonts with PDFFONT_SYSFONTS=1 (dev), a few otherwise.
	if os.Getenv("PDFFONT_SYSFONTS") == "" && len(files) > 4 {
		files = files[len(files)-4:]
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		ft, err := ParseType1(data)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		afm := strings.TrimSuffix(strings.TrimSuffix(path, ".t1"), ".pfb") + ".afm"
		widths := afmWidths(t, afm)
		bad := 0
		for _, g := range ft.GlyphNames() {
			segs, w, err := ft.Glyph(g)
			if err != nil {
				t.Errorf("%s %s: %v", filepath.Base(path), g, err)
				bad++
			}
			checkClosed(t, g, segs)
			if aw, ok := widths[g]; ok && math.Abs(aw-w) > 0.5 {
				t.Errorf("%s %s: width %v, AFM %v", filepath.Base(path), g, w, aw)
				bad++
			}
			if bad > 5 {
				break
			}
		}
	}
}

// TestType1EexecHexLookalike checks binary eexec data whose first four
// cipher bytes are hex digits.
func TestType1EexecHexLookalike(t *testing.T) {
	f := testFont()
	// Choose the 4 random plaintext bytes so the ciphertext starts "BEEF".
	var pre [4]byte
	r := uint16(eexecKey)
	for i, c := range []byte("BEEF") {
		pre[i] = c ^ byte(r>>8)
		r = (uint16(c)+r)*52845 + 22719
	}
	enc := encrypt(append(pre[:], f.private()...), eexecKey)
	if string(enc[:4]) != "BEEF" {
		t.Fatalf("cipher starts %q", enc[:4])
	}
	ft, err := ParseType1(append(append(f.cleartext(), enc...), t1Trailer...))
	if err != nil {
		t.Fatal(err)
	}
	checkType1Glyphs(t, ft)
}

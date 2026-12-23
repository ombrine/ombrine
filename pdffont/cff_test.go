package pdffont

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/gfx/text/sfnt"
)

// ---- CFF builder (test encoder) ----

func cffIndexBytes(objs [][]byte) []byte {
	if len(objs) == 0 {
		return []byte{0, 0}
	}
	b := []byte{byte(len(objs) >> 8), byte(len(objs)), 4}
	off := uint32(1)
	put := func(v uint32) { b = binary.BigEndian.AppendUint32(b, v) }
	put(off)
	for _, o := range objs {
		off += uint32(len(o))
		put(off)
	}
	for _, o := range objs {
		b = append(b, o...)
	}
	return b
}

// dictInt5 encodes an int DICT operand in the fixed 5-byte form.
func dictInt5(v int) []byte {
	return binary.BigEndian.AppendUint32([]byte{29}, uint32(int32(v)))
}

// dictOp encodes a DICT operator (1200+x for escapes).
func dictOp(op int) []byte {
	if op >= 1200 {
		return []byte{12, byte(op - 1200)}
	}
	return []byte{byte(op)}
}

// dictReal encodes a real DICT operand (BCD).
func dictReal(s string) []byte {
	var nibs []byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			nibs = append(nibs, c-'0')
		case c == '.':
			nibs = append(nibs, 0xA)
		case c == '-':
			nibs = append(nibs, 0xE)
		case c == 'E':
			if i+1 < len(s) && s[i+1] == '-' {
				nibs = append(nibs, 0xC)
				i++
			} else {
				nibs = append(nibs, 0xB)
			}
		}
	}
	nibs = append(nibs, 0xF)
	if len(nibs)%2 == 1 {
		nibs = append(nibs, 0xF)
	}
	b := []byte{30}
	for i := 0; i < len(nibs); i += 2 {
		b = append(b, nibs[i]<<4|nibs[i+1])
	}
	return b
}

func dictMatrix(vals ...string) []byte {
	var b []byte
	for _, v := range vals {
		b = append(b, dictReal(v)...)
	}
	return append(b, dictOp(dFontMatrix)...)
}

// t2 encodes a Type 2 charstring from ints and ops (t2op).
type t2op int

func t2(items ...any) []byte {
	var b []byte
	for _, it := range items {
		switch v := it.(type) {
		case int:
			if v >= -107 && v <= 107 {
				b = append(b, byte(v+139))
			} else {
				b = append(b, 28, byte(v>>8), byte(v))
			}
		case t2op:
			if v >= 1200 {
				b = append(b, 12, byte(v-1200))
			} else {
				b = append(b, byte(v))
			}
		}
	}
	return b
}

const (
	t2rmoveto  t2op = 21
	t2hmoveto  t2op = 22
	t2rlineto  t2op = 5
	t2hlineto  t2op = 6
	t2vlineto  t2op = 7
	t2endchar  t2op = 14
	t2callsubr t2op = 10
	t2callg    t2op = 29
	t2return   t2op = 11
	t2hstem    t2op = 1
)

type cffFDBuild struct {
	dict    []byte // extra Font DICT entries (e.g. FontMatrix)
	private []byte // Private DICT entries (without Subrs)
	subrs   [][]byte
}

type cffBuild struct {
	name        string
	top         []byte // extra Top DICT entries
	strings     []string
	gsubrs      [][]byte
	charstrings [][]byte
	charset     []byte // custom charset (nil: charsetID)
	charsetID   int
	encoding    []byte // custom encoding (nil: encodingID)
	encodingID  int
	fd          cffFDBuild   // name-keyed Private
	fds         []cffFDBuild // CID-keyed FDArray
	fdselect    []byte
}

func (c *cffBuild) bytes() []byte {
	privBytes := func(fd cffFDBuild, subrsOff int) []byte {
		p := append([]byte(nil), fd.private...)
		if len(fd.subrs) > 0 {
			p = append(p, dictInt5(subrsOff)...)
			p = append(p, dictOp(dSubrs)...)
		}
		return p
	}
	build := func(offs map[string]int) []byte {
		var top []byte
		top = append(top, c.top...)
		top = append(top, dictInt5(offs["charstrings"])...)
		top = append(top, dictOp(dCharStrings)...)
		if c.charset != nil {
			top = append(top, dictInt5(offs["charset"])...)
		} else {
			top = append(top, dictInt5(c.charsetID)...)
		}
		top = append(top, dictOp(dCharset)...)
		if c.encoding != nil {
			top = append(top, dictInt5(offs["encoding"])...)
			top = append(top, dictOp(dEncoding)...)
		} else if c.encodingID != 0 {
			top = append(top, dictInt5(c.encodingID)...)
			top = append(top, dictOp(dEncoding)...)
		}
		if c.fds == nil {
			p := privBytes(c.fd, 0)
			top = append(top, dictInt5(len(p))...)
			top = append(top, dictInt5(offs["private"])...)
			top = append(top, dictOp(dPrivate)...)
		} else {
			top = append(top, dictInt5(offs["fdarray"])...)
			top = append(top, dictOp(dFDArray)...)
			top = append(top, dictInt5(offs["fdselect"])...)
			top = append(top, dictOp(dFDSelect)...)
		}
		var strs [][]byte
		for _, s := range c.strings {
			strs = append(strs, []byte(s))
		}
		out := []byte{1, 0, 4, 4}
		out = append(out, cffIndexBytes([][]byte{[]byte(c.name)})...)
		out = append(out, cffIndexBytes([][]byte{top})...)
		out = append(out, cffIndexBytes(strs)...)
		out = append(out, cffIndexBytes(c.gsubrs)...)
		offs["charstrings"] = len(out)
		out = append(out, cffIndexBytes(c.charstrings)...)
		if c.charset != nil {
			offs["charset"] = len(out)
			out = append(out, c.charset...)
		}
		if c.encoding != nil {
			offs["encoding"] = len(out)
			out = append(out, c.encoding...)
		}
		if c.fds == nil {
			offs["private"] = len(out)
			p := privBytes(c.fd, len(privBytes(c.fd, 0)))
			out = append(out, p...)
			out = append(out, cffIndexBytes(c.fd.subrs)...)
		} else {
			// Font DICTs with fixed-size Private operands.
			privOffs := make([]int, len(c.fds))
			var fdDicts [][]byte
			for i, fd := range c.fds {
				d := append([]byte(nil), fd.dict...)
				d = append(d, dictInt5(len(privBytes(fd, 0)))...)
				d = append(d, dictInt5(offs["fdpriv"+string(rune('0'+i))])...)
				d = append(d, dictOp(dPrivate)...)
				fdDicts = append(fdDicts, d)
			}
			offs["fdarray"] = len(out)
			out = append(out, cffIndexBytes(fdDicts)...)
			offs["fdselect"] = len(out)
			out = append(out, c.fdselect...)
			for i, fd := range c.fds {
				privOffs[i] = len(out)
				offs["fdpriv"+string(rune('0'+i))] = len(out)
				p := privBytes(fd, len(privBytes(fd, 0)))
				out = append(out, p...)
				out = append(out, cffIndexBytes(fd.subrs)...)
			}
		}
		return out
	}
	offs := map[string]int{}
	build(offs)
	return build(offs) // second pass with the real offsets (same sizes)
}

func TestCFFNameKeyed(t *testing.T) {
	sq := func(w int) []byte {
		return t2(w, 0, 0, t2rmoveto, 100, t2hlineto, 100, t2vlineto, -100, t2hlineto, t2endchar)
	}
	c := &cffBuild{
		name:    "Test-CFF",
		top:     dictMatrix("0.002", "0", "0", "0.002", "0", "0"),
		strings: []string{"custom1", "custom2"},
		gsubrs:  [][]byte{t2(500, 0, 0, t2rmoveto, t2return)}, // width inside a global subr
		charstrings: [][]byte{
			t2(t2endchar), // .notdef: default width
			sq(50),        // A (nominal 600 + 50)
			sq(-100),      // custom1
			t2(-107, t2callg, 10, t2hlineto, 10, t2vlineto, t2endchar), // custom2, via gsubr 0 (bias 107)
			t2(-107, t2callsubr, t2endchar),                            // B: local subr 0 draws, no width
		},
		// charset format 1: SIDs 34 (A), 391, 392 (custom1, custom2), 35 (B)
		charset: []byte{1, 0, 34, 0, 1, 135, 1, 0, 35, 0},
		// encoding format 1 with supplements: codes 65.. for gids 1..4,
		// plus code 200 → SID 391 (custom1)
		encoding: []byte{0x81, 1, 65, 3, 1, 200, 1, 135},
		fd: cffFDBuild{
			private: append(append(dictInt5(300), dictOp(dDefaultW)...), append(dictInt5(600), dictOp(dNominalW)...)...),
			subrs:   [][]byte{t2(10, 10, t2rlineto, t2return)},
		},
	}
	data := c.bytes()
	if Sniff(data) != FormatCFF {
		t.Errorf("Sniff = %v", Sniff(data))
	}
	f, err := ParseCFF(data)
	if err != nil {
		t.Fatal(err)
	}
	if f.Name() != "Test-CFF" || f.IsCID() || f.NumGlyphs() != 5 {
		t.Errorf("name %q cid %v n %d", f.Name(), f.IsCID(), f.NumGlyphs())
	}
	if m := f.FontMatrix(); m != [6]float64{0.002, 0, 0, 0.002, 0, 0} || f.GlyphFontMatrix(1) != m {
		t.Errorf("FontMatrix %v", m)
	}
	wantNames := []string{".notdef", "A", "custom1", "custom2", "B"}
	for g, n := range wantNames {
		if got := f.GlyphName(g); got != n {
			t.Errorf("GlyphName(%d) = %q, want %q", g, got, n)
		}
		if gid, ok := f.GlyphByName(n); !ok || gid != g {
			t.Errorf("GlyphByName(%q) = %d %v", n, gid, ok)
		}
	}
	enc := f.Encoding()
	if enc[65] != "A" || enc[66] != "custom1" || enc[67] != "custom2" || enc[68] != "B" || enc[200] != "custom1" || enc[69] != "" {
		t.Errorf("Encoding: %q %q %q %q %q", enc[65], enc[66], enc[67], enc[68], enc[200])
	}
	if gid, ok := f.GlyphByCID(3); !ok || gid != 3 {
		t.Errorf("GlyphByCID identity: %d %v", gid, ok)
	}
	cases := []struct {
		gid   int
		width float64
		segs  string
	}{
		{0, 300, ""},
		{1, 650, "M0,0 L100,0 L100,100 L0,100 L0,0"},
		{2, 500, "M0,0 L100,0 L100,100 L0,100 L0,0"},
		{3, 1100, "M0,0 L10,0 L10,10 L0,0"},
		{4, 300, "M0,0 L10,10 L0,0"},
	}
	for _, cs := range cases {
		segs, w, err := f.Glyph(cs.gid)
		if err != nil {
			t.Errorf("glyph %d: %v", cs.gid, err)
			continue
		}
		if w != cs.width || segStr(segs) != cs.segs {
			t.Errorf("glyph %d: width %v segs %s; want %v %s", cs.gid, w, segStr(segs), cs.width, cs.segs)
		}
	}
	if _, _, err := f.Glyph(5); err != ErrNotFound {
		t.Errorf("glyph 5: %v", err)
	}
}

func TestCFFCIDKeyed(t *testing.T) {
	sq := func(w int) []byte {
		return t2(w, 0, 0, t2rmoveto, 100, t2hlineto, 100, t2vlineto, -100, t2hlineto, t2endchar)
	}
	ros := append(append(append(dictInt5(391), dictInt5(392)...), dictInt5(0)...), dictOp(dROS)...)
	c := &cffBuild{
		name:        "Test-CID",
		top:         append(ros, dictMatrix("1", "0", "0", "1", "0", "0")...),
		strings:     []string{"Adobe", "Identity"},
		charstrings: [][]byte{t2(t2endchar), sq(10), sq(20), t2(0, t2callsubr, t2endchar)},
		// charset format 2: gids 1..3 = CIDs 100..102
		charset: []byte{2, 0, 100, 0, 2},
		fds: []cffFDBuild{
			{dict: dictMatrix("0.001", "0", "0", "0.001", "0", "0"), private: append(dictInt5(1000), dictOp(dNominalW)...)},
			{dict: dictMatrix("0.0005", "0", "0", "0.0005", "0", "0"), private: append(dictInt5(2000), dictOp(dNominalW)...),
				subrs: [][]byte{t2(5, 0, 0, t2rmoveto, t2return)}},
		},
		// FDSelect format 3: gids 0-1 → FD 0, 2-3 → FD 1
		fdselect: []byte{3, 0, 2, 0, 0, 0, 0, 2, 1, 0, 4},
	}
	c.charstrings[3] = t2(-107, t2callsubr, 10, t2hlineto, t2endchar)
	f, err := ParseCFF(c.bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !f.IsCID() || f.NumGlyphs() != 4 {
		t.Fatalf("cid %v n %d", f.IsCID(), f.NumGlyphs())
	}
	for cid, want := range map[int]int{0: 0, 100: 1, 101: 2, 102: 3} {
		if g, ok := f.GlyphByCID(cid); !ok || g != want {
			t.Errorf("GlyphByCID(%d) = %d %v", cid, g, ok)
		}
		if f.GlyphCID(want) != cid {
			t.Errorf("GlyphCID(%d) = %d", want, f.GlyphCID(want))
		}
	}
	if _, ok := f.GlyphByCID(5); ok {
		t.Error("GlyphByCID(5) found")
	}
	if f.GlyphName(1) != "" {
		t.Error("CID font glyph name")
	}
	if m := f.GlyphFontMatrix(1); m != [6]float64{0.001, 0, 0, 0.001, 0, 0} {
		t.Errorf("GlyphFontMatrix(1) = %v", m)
	}
	if m := f.GlyphFontMatrix(2); m != [6]float64{0.0005, 0, 0, 0.0005, 0, 0} {
		t.Errorf("GlyphFontMatrix(2) = %v", m)
	}
	for gid, want := range map[int]float64{1: 1010, 2: 2020, 3: 2005} {
		if w := f.Width(gid); w != want {
			t.Errorf("Width(%d) = %v, want %v", gid, w, want)
		}
	}
	segs, _, err := f.Glyph(3)
	if err != nil || segStr(segs) != "M0,0 L10,0 L0,0" {
		t.Errorf("glyph 3: %v %s", err, segStr(segs))
	}
}

// cffOf extracts the CFF table of an OpenType font.
func cffOf(t *testing.T, path string) (cff []byte, otf *sfnt.Font) {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	otf, err = sfnt.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return otf.Table("CFF "), otf
}

// compareCFF checks every step-th glyph of f against sfnt's outline and
// (with widths) the hmtx advance of the original OpenType font. .notdef
// widths are not compared: fonts often disagree with their own hmtx there.
func compareCFF(t *testing.T, what string, f *CFF, otf *sfnt.Font, step int, widths bool) {
	t.Helper()
	var b sfnt.Buffer
	bad := 0
	for g := 0; g < f.NumGlyphs() && bad < 5; g += step {
		want, err := otf.LoadGlyph(&b, sfnt.GlyphID(g))
		if err != nil {
			continue
		}
		wantStr := segStr(want)
		segs, w, err := f.Glyph(g)
		if err != nil || segStr(segs) != wantStr {
			t.Errorf("%s glyph %d: %v\n got %s\nwant %s", what, g, err, segStr(segs), wantStr)
			bad++
		}
		if adv := otf.Advance(sfnt.GlyphID(g)); widths && g > 0 && float64(adv) != w {
			t.Errorf("%s glyph %d: width %v, hmtx %d", what, g, w, adv)
			bad++
		}
		if n := otf.GlyphName(sfnt.GlyphID(g)); n != "" && !f.IsCID() && n != f.GlyphName(g) {
			t.Errorf("%s glyph %d: name %q, post %q", what, g, f.GlyphName(g), n)
			bad++
		}
	}
}

func TestCFFTestdata(t *testing.T) {
	data, otf := cffOf(t, "testdata/seac.otf")
	f, err := ParseCFF(data)
	if err != nil {
		t.Fatal(err)
	}
	compareCFF(t, "seac", f, otf, 1, false) // hmtx disagrees with the charstrings
	if g, ok := f.GlyphByName("Aacute"); !ok || g != 3 {
		t.Errorf("Aacute: %d %v", g, ok)
	}
	if e := f.Encoding(); e[65] != "A" || e[194] != "acute" {
		t.Errorf("encoding %q %q", e[65], e[194])
	}

	data, otf = cffOf(t, "testdata/cidcff.otf")
	f, err = ParseCFF(data)
	if err != nil {
		t.Fatal(err)
	}
	if !f.IsCID() {
		t.Error("cidcff not CID-keyed")
	}
	compareCFF(t, "cidcff", f, otf, 1, true)
	if g, ok := f.GlyphByCID(1461); !ok || g != 1 {
		t.Errorf("GlyphByCID(1461) = %d %v", g, ok)
	}
}

func TestCFFSystemFonts(t *testing.T) {
	files, _ := filepath.Glob("/usr/share/fonts/opentype/urw-base35/*.otf")
	if len(files) == 0 {
		t.Skip("no system OpenType CFF fonts")
	}
	full := os.Getenv("PDFFONT_SYSFONTS") != ""
	if !full && len(files) > 3 {
		files = files[:3]
	}
	for _, p := range files {
		data, otf := cffOf(t, p)
		f, err := ParseCFF(data)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		compareCFF(t, filepath.Base(p), f, otf, 1, true)
	}
	if full {
		for _, p := range []string{"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"} {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			data, otf := cffOf(t, p)
			f, err := ParseCFF(data)
			if err != nil {
				t.Errorf("%s: %v", p, err)
				continue
			}
			compareCFF(t, filepath.Base(p), f, otf, 97, true)
		}
	}
}

func TestCFFDamaged(t *testing.T) {
	data, _ := cffOf(t, "testdata/seac.otf")
	for n := 0; n < len(data); n++ {
		f, err := ParseCFF(data[:n])
		if err != nil {
			continue
		}
		for g := 0; g < f.NumGlyphs(); g++ {
			f.Glyph(g)
			f.GlyphName(g)
		}
		f.Encoding()
	}
	// Byte flips.
	for i := 0; i < len(data); i++ {
		d := append([]byte(nil), data...)
		d[i] ^= 0xFF
		f, err := ParseCFF(d)
		if err != nil {
			continue
		}
		for g := 0; g < f.NumGlyphs(); g++ {
			segs, _, _ := f.Glyph(g)
			checkClosed(t, "flip", segs)
		}
	}
}

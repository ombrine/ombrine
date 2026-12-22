package sfnt

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

func loadTestdata(t *testing.T, name string) *Font {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(b)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

func TestTTFeatures(t *testing.T) {
	f := loadTestdata(t, "ttfeatures.ttf")
	if f.OutlineFormat() != OutlineGlyf || f.NumGlyphs() != 15 || f.UnitsPerEm() != 1000 {
		t.Fatalf("format %v glyphs %d upem %d", f.OutlineFormat(), f.NumGlyphs(), f.UnitsPerEm())
	}
	for r, want := range map[rune]GlyphID{'A': 1, 'B': 2, 'o': 3, 0xC5: 4, 'n': 12, ' ': 13, 0x4E00: 14, 0x1F600: 2, 'Z': 0, -5: 0, 0x110000: 0} {
		if g := f.GlyphIndex(r); g != want {
			t.Errorf("GlyphIndex(%U) = %d, want %d", r, g, want)
		}
	}
	if p, e, fm := f.CmapEncoding(); p != 3 || e != 10 || fm != 12 {
		t.Errorf("cmap %d/%d fmt %d, want 3/10 fmt 12", p, e, fm)
	}
	// format 14
	if g, k := f.GlyphVariant('A', 0xFE00); k != VariantDefault {
		t.Errorf("A+FE00 = %d %v, want default", g, k)
	}
	if g, k := f.GlyphVariant('B', 0xFE00); k != VariantGlyph || g != 3 {
		t.Errorf("B+FE00 = %d %v, want glyph 3", g, k)
	}
	if g, k := f.GlyphVariant(0x4E00, 0xE0100); k != VariantGlyph || g != 1 {
		t.Errorf("4E00+E0100 = %d %v", g, k)
	}
	if _, k := f.GlyphVariant('C', 0xFE00); k != VariantNone {
		t.Errorf("C+FE00 found")
	}
	if _, k := f.GlyphVariant('A', 0xFE01); k != VariantNone {
		t.Errorf("A+FE01 found")
	}
	// metrics
	for g := 0; g < f.NumGlyphs(); g++ {
		if a := f.Advance(GlyphID(g)); a != 500+7*g {
			t.Errorf("advance(%d) = %d", g, a)
		}
		adv, tsb, ok := f.VMetric(GlyphID(g))
		if !ok || adv != 1000 || int(tsb) != 100+g {
			t.Errorf("vmetric(%d) = %d %d %v", g, adv, tsb, ok)
		}
	}
	if a := f.Advance(99); a != 0 {
		t.Errorf("out-of-range advance %d", a)
	}
	// kern
	for _, c := range []struct {
		a, b GlyphID
		v    int
	}{{1, 2, -40}, {2, 1, 25}, {1, 1, 7}, {2, 2, 0}, {0, 1, 0}} {
		if k := f.Kern(c.a, c.b); k != c.v {
			t.Errorf("kern(%d,%d) = %d, want %d", c.a, c.b, k, c.v)
		}
	}
	// names and post
	n := f.Names()
	if n.Family != "Test Features" || n.Subfamily != "Regular" {
		t.Errorf("names %+v", n)
	}
	found := false
	for _, r := range f.NameRecords(NameFamily) {
		if r.Value == "Testschrift" && r.LanguageID == 0x407 {
			found = true
		}
	}
	if !found {
		t.Errorf("localized family missing: %+v", f.NameRecords(NameFamily))
	}
	for g, want := range map[GlyphID]string{0: ".notdef", 1: "A", 3: "blob", 13: "space", 14: "uni4E00"} {
		if s := f.GlyphName(g); s != want {
			t.Errorf("GlyphName(%d) = %q, want %q", g, s, want)
		}
	}
	if o := f.OS2(); o == nil || o.XHeight != 480 || o.CapHeight != 700 || o.TypoAscender != 780 {
		t.Errorf("OS/2 %+v", o)
	}
	if h := f.HHea(); h.Ascender != 800 || h.Descender != -200 {
		t.Errorf("hhea %+v", h)
	}
	// every outline loads; the empty glyph is empty
	var b Buffer
	for g := 0; g < f.NumGlyphs(); g++ {
		segs, err := f.LoadGlyph(&b, GlyphID(g))
		if err != nil {
			t.Errorf("glyph %d: %v", g, err)
		}
		if (g == 13) != (len(segs) == 0) {
			t.Errorf("glyph %d: %d segments", g, len(segs))
		}
	}
	if _, err := f.LoadGlyph(&b, 15); err != ErrNotFound {
		t.Errorf("glyph 15: %v", err)
	}
}

func TestCmapSubtableFormats(t *testing.T) {
	f := loadTestdata(t, "ttfeatures.ttf")
	cm := view(f.Table("cmap"))
	n := int(cm.u16(2))
	seen := map[uint16]bool{}
	for i := 0; i < n; i++ {
		pid, eid := cm.u16(4+8*i), cm.u16(6+8*i)
		sub, _ := cm.tail(int(cm.u32(8 + 8*i)))
		c, ok := validateCmapSub(sub, sub.u16(0))
		if !ok {
			continue
		}
		c.mac = pid == 1 && eid == 0
		seen[c.format] = true
		if g := c.lookup('A'); g != 1 {
			t.Errorf("fmt %d (%d/%d): A -> %d", c.format, pid, eid, g)
		}
		if c.format == 0 {
			if g := c.lookup(0xC5); g != 4 { // Å via Mac Roman 0x81
				t.Errorf("fmt 0: Å -> %d", g)
			}
		}
		if c.format == 6 {
			if g := c.lookup('E'); g != 3 {
				t.Errorf("fmt 6: E -> %d", g)
			}
			if g := c.lookup('D'); g != 0 {
				t.Errorf("fmt 6: D -> %d", g)
			}
		}
	}
	for _, fm := range []uint16{0, 4, 6, 12} {
		if !seen[fm] {
			t.Errorf("format %d not exercised", fm)
		}
	}
}

func TestCmapSynthetic(t *testing.T) {
	// format 4 with an idRangeOffset segment and idDelta applied to the
	// glyphIdArray value; format 10; format 13; format 2; symbol remap.
	seg := 2
	f4 := cat(be16s(4, 0, 0, seg*2, 0, 0, 0),
		be16s(0x43, 0xFFFF), be16s(0), // endCode
		be16s(0x41, 0xFFFF), // startCode
		be16s(5, 1),         // idDelta
		be16s(4, 0),         // idRangeOffset: segment 0 -> glyphIdArray[0]
		be16s(10, 0, 30))    // glyphIdArray for 0x41..0x43
	c, ok := validateCmapSub(view(f4), 4)
	if !ok {
		t.Fatal("format 4 rejected")
	}
	for r, want := range map[rune]uint32{0x41: 15, 0x42: 0, 0x43: 35, 0x44: 0, 0xFFFF: 0} {
		if g := c.lookup(r); g != want {
			t.Errorf("fmt4 %U -> %d, want %d", r, g, want)
		}
	}
	f10 := cat(be16s(10, 0), be32s(0, 0, 0x10000, 3), be16s(7, 0, 9))
	if c, ok := validateCmapSub(view(f10), 10); !ok || c.lookup(0x10000) != 7 || c.lookup(0x10001) != 0 || c.lookup(0x10002) != 9 || c.lookup(0x10003) != 0 {
		t.Errorf("format 10")
	}
	f13 := cat(be16s(13, 0), be32s(0, 0, 1), be32s(0x100, 0x1FF, 42))
	if c, ok := validateCmapSub(view(f13), 13); !ok || c.lookup(0x100) != 42 || c.lookup(0x1FF) != 42 || c.lookup(0x200) != 0 {
		t.Errorf("format 13")
	}
	// format 2: byte 0x41 single-byte via subHeader 0; lead byte 0x81 with
	// trail bytes 0x40.. via subHeader 1
	keys := make([]int, 256)
	keys[0x81] = 8
	sub0 := be16s(0x41, 2, 0, 2+8) // first, count, delta, rangeOffset -> glyphs[0]
	sub1 := be16s(0x40, 2, 100, 2+4)
	f2 := cat(be16s(2, 0, 0), be16s(keys...), sub0, sub1, be16s(5, 6), be16s(1, 2))
	c, ok = validateCmapSub(view(f2), 2)
	if !ok {
		t.Fatal("format 2 rejected")
	}
	for code, want := range map[rune]uint32{0x41: 5, 0x42: 6, 0x43: 0, 0x81: 0, 0x8140: 101, 0x8141: 102, 0x8142: 0, 0x4141: 0} {
		if g := c.lookup(code); g != want {
			t.Errorf("fmt2 %#x -> %d, want %d", code, g, want)
		}
	}
	// symbol cmap: U+0041 -> U+F041
	sym := cat(be16s(0, 1), be16s(3, 0), be32s(12), cat(be16s(12, 0), be32s(28, 0, 1), be32s(0xF041, 0xF041, 7)))
	font := &Font{cmap: parseCmap(view(sym)), numGlyphs: 10}
	if g := font.GlyphIndex('A'); g != 7 {
		t.Errorf("symbol remap: %d", g)
	}
	if g := font.GlyphIndex(0xF041); g != 7 {
		t.Errorf("symbol direct: %d", g)
	}
	// glyph ids beyond numGlyphs map to 0
	font = &Font{cmap: parseCmap(view(cmap12(map[rune]int{'A': 50}))), numGlyphs: 10}
	if g := font.GlyphIndex('A'); g != 0 {
		t.Errorf("out-of-range glyph id returned: %d", g)
	}
}

func TestSeacAndCID(t *testing.T) {
	f := loadTestdata(t, "seac.otf")
	var b Buffer
	segs, err := f.LoadGlyph(&b, 3)
	if err != nil || len(segs) != 11 {
		t.Fatalf("seac glyph: %v, %d segments", err, len(segs))
	}
	// the accent is offset by (adx, ady) = (150, 120)
	if p := segs[7].Args[0]; p != (Point{250, 720}) {
		t.Errorf("accent start %v", p)
	}
	c := loadTestdata(t, "cidcff.otf")
	if !c.cff.cid || len(c.cff.fds) < 2 || c.cff.fdSelect == nil {
		t.Errorf("cidcff: cid %v fds %d", c.cff.cid, len(c.cff.fds))
	}
	if g := c.GlyphIndex(0x4E00); g == 0 {
		t.Error("一 not mapped")
	} else if segs, err := c.LoadGlyph(&b, g); err != nil || len(segs) == 0 {
		t.Errorf("一: %v", err)
	}
}

func TestCFF2Blend(t *testing.T) {
	f := loadTestdata(t, "cff2var.otf")
	if f.OutlineFormat() != OutlineCFF2 {
		t.Fatal("not CFF2")
	}
	var b Buffer
	for _, c := range []struct {
		coord, x float64
	}{{0, 100}, {0.25, 102.5}, {0.5, 105}, {1, 150}} {
		segs, err := f.LoadGlyphVar(&b, 1, []float64{c.coord})
		if err != nil || len(segs) == 0 {
			t.Fatalf("coord %v: %v", c.coord, err)
		}
		if x := segs[0].Args[0].X; x != c.x {
			t.Errorf("coord %v: moveto x %v, want %v", c.coord, x, c.x)
		}
	}
}

// TestMalformed builds broken fonts and checks they fail cleanly.
func TestMalformed(t *testing.T) {
	good := glyfFont([][]byte{nil, simpleGlyph([][3]int{{0, 0, 1}, {100, 0, 1}, {50, 100, 0}})}, map[rune]int{'A': 1})
	if _, err := Parse(good); err != nil {
		t.Fatalf("good font: %v", err)
	}
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	cases := map[string][]byte{
		"empty":      nil,
		"short":      good[:11],
		"bad tag":    mut(func(b []byte) []byte { copy(b, "wOFF"); return b }),
		"truncated":  good[:len(good)-8],
		"tables cap": mut(func(b []byte) []byte { binary.BigEndian.PutUint16(b[4:], 0xFFFF); return b }),
		"overlap": mut(func(b []byte) []byte {
			// point the second table into the middle of the first
			o := binary.BigEndian.Uint32(b[12+8:])
			binary.BigEndian.PutUint32(b[12+16+8:], o+2)
			return b
		}),
		"ttc count": []byte("ttcf\x00\x01\x00\x00\xff\xff\xff\xff"),
		"ttc loop":  cat([]byte("ttcf\x00\x01\x00\x00"), be32s(1, 0)),
	}
	for name, data := range cases {
		if _, err := Parse(data); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	// duplicate tags: the first record wins (rename the glyf record, the
	// second in tag order, to cmap)
	dup := mut(func(b []byte) []byte { copy(b[12+16:], "cmap"); return b })
	f, err := Parse(dup)
	if err != nil {
		t.Fatalf("duplicate tag: %v", err)
	}
	if f.GlyphIndex('A') != 1 || f.OutlineFormat() != OutlineNone || f.HasTable("glyf") {
		t.Errorf("duplicate tag: first record did not win")
	}
}

func TestGlyfLimits(t *testing.T) {
	tri := simpleGlyph([][3]int{{0, 0, 1}, {100, 0, 1}, {50, 100, 0}})
	compRec := func(gid, more int) []byte {
		fl := 0x0002 | 0x0001
		if more != 0 {
			fl |= 0x0020
		}
		return cat(be16s(fl, gid), be16s(0, 0))
	}
	composite := func(recs ...[]byte) []byte { return cat(be16s(0xFFFF, 0, 0, 0, 0), cat(recs...)) }
	// glyph 2 -> 3 -> 2 cycle; glyph 4 nests 10 deep; glyph 15 has huge
	// fan-out: 2^k components through repeated doubling.
	glyphs := [][]byte{nil, tri, composite(compRec(3, 0)), composite(compRec(2, 0))}
	for i := 0; i < 10; i++ { // glyphs 4..13: each references the next
		glyphs = append(glyphs, composite(compRec(5+i, 0)))
	}
	glyphs = append(glyphs, tri) // 14
	// 15..30: each references the next twice (2^16 leaves without caps)
	for i := 0; i < 16; i++ {
		glyphs = append(glyphs, composite(compRec(16+i, 1), compRec(16+i, 0)))
	}
	glyphs = append(glyphs, tri) // 31
	f, err := Parse(glyfFont(glyphs, nil))
	if err != nil {
		t.Fatal(err)
	}
	var b Buffer
	if _, err := f.LoadGlyph(&b, 2); !errors.Is(err, ErrFormat) {
		t.Errorf("cycle: %v", err)
	}
	if _, err := f.LoadGlyph(&b, 4); !errors.Is(err, ErrBudget) {
		t.Errorf("depth: %v", err)
	}
	if _, err := f.LoadGlyph(&b, 6); err != nil { // 8 levels deep: allowed
		t.Errorf("depth 8: %v", err)
	}
	if _, err := f.LoadGlyph(&b, 15); !errors.Is(err, ErrBudget) {
		t.Errorf("fan-out: %v", err)
	}
	if segs, err := f.LoadGlyph(&b, 1); err != nil || len(segs) != 3 {
		t.Errorf("simple: %v %d", err, len(segs))
	}
}

func TestCharstringLimits(t *testing.T) {
	var b Buffer
	run := func(cs, subr []byte, cff2 bool) error {
		c := charstringFont(t, cs, subr, subr, cff2)
		return c.loadGlyph(&b, 0, nil)
	}
	// infinite recursion through callsubr (subr 0 calls itself: bias 107)
	self := []byte{139 - 107, 10}
	if err := run([]byte{139 - 107, 10}, self, false); !errors.Is(err, ErrBudget) {
		t.Errorf("recursion: %v", err)
	}
	// stack overflow
	over := make([]byte, 0, 60)
	for i := 0; i < 49; i++ {
		over = append(over, 139)
	}
	if err := run(append(over, 5), []byte{11}, false); err == nil {
		t.Error("stack overflow accepted")
	}
	if err := run(append(over, 5), []byte{11}, true); err != nil { // CFF2 allows 513
		t.Errorf("cff2 stack: %v", err)
	}
	// op budget: a subr that pushes and drops in a long chain of calls
	long := make([]byte, 0, 40000)
	for len(long) < 39990 {
		long = append(long, 139, 139, 5)
	}
	loop := cat([]byte{139, 139, 21}, long)
	if err := run(cat(loop, []byte{139 - 107, 10, 139 - 107, 10, 14}), cat(long, []byte{11}), false); !errors.Is(err, ErrBudget) {
		t.Errorf("budget: %v", err)
	}
	// hintmask bytes beyond the charstring
	if err := run([]byte{139, 139, 139, 139, 1, 19}, []byte{11}, false); err == nil {
		t.Error("truncated hintmask accepted")
	}
	// non-finite results are rejected (div by zero yields 0, mul overflows)
	cs := []byte{139, 139, 21, 28, 0x7F, 0xFF}
	for i := 0; i < 12; i++ {
		cs = append(cs, 12, 27, 12, 24) // dup mul: squares the top
	}
	cs = append(cs, 139, 5, 14)
	if err := run(cs, []byte{11}, false); err == nil {
		t.Error("overflowing coordinates accepted")
	}
	// blend without a variation store index
	if err := run([]byte{139, 139, 139, 139, 140, 16, 21}, []byte{}, true); err != nil {
		t.Errorf("blend: %v", err)
	}
	if err := run([]byte{139, 139, 140, 16, 21}, []byte{}, true); err == nil {
		t.Error("short blend accepted")
	}
}

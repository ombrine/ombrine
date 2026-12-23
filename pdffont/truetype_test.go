package pdffont

import (
	"encoding/binary"
	"os"
	"testing"

	"browser/gfx/text/sfnt"
)

func loadTestTTF(t *testing.T) ([]byte, map[string]rd) {
	data, err := os.ReadFile("testdata/dejavusub.ttf")
	if err != nil {
		t.Fatal(err)
	}
	tables, ok := readTables(data)
	if !ok {
		t.Fatal("readTables")
	}
	return data, tables
}

// rebuild assembles a font from tables, with replacements (nil value =
// drop the table).
func rebuild(tables map[string]rd, repl map[string][]byte) []byte {
	var ts []sfntTable
	for tag, d := range tables {
		if r, ok := repl[tag]; ok {
			if r == nil {
				continue
			}
			ts = append(ts, sfntTable{tag, r})
			continue
		}
		ts = append(ts, sfntTable{tag, d})
	}
	for tag, r := range repl {
		if _, ok := tables[tag]; !ok && r != nil {
			ts = append(ts, sfntTable{tag, r})
		}
	}
	return buildSFNT(0x00010000, ts)
}

func compareTT(t *testing.T, what string, f *TrueType, ref *sfnt.Font) {
	t.Helper()
	if f.NumGlyphs() != ref.NumGlyphs() {
		t.Errorf("%s: NumGlyphs %d, want %d", what, f.NumGlyphs(), ref.NumGlyphs())
	}
	var b sfnt.Buffer
	for g := 0; g < ref.NumGlyphs() && g < f.NumGlyphs(); g++ {
		want, err := ref.LoadGlyph(&b, sfnt.GlyphID(g))
		if err != nil {
			t.Fatal(err)
		}
		wantStr := segStr(want)
		segs, err := f.Glyph(g)
		if err != nil || segStr(segs) != wantStr {
			t.Errorf("%s glyph %d: %v\n got %s\nwant %s", what, g, err, segStr(segs), wantStr)
		}
	}
}

func TestTrueType(t *testing.T) {
	data, _ := loadTestTTF(t)
	ref, err := sfnt.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if Sniff(data) != FormatTrueType {
		t.Errorf("Sniff = %v", Sniff(data))
	}
	f, err := ParseTrueType(data)
	if err != nil {
		t.Fatal(err)
	}
	if f.UnitsPerEm() != 2048 || f.IsCFF() || f.NumGlyphs() != 11 {
		t.Errorf("upem %d cff %v n %d", f.UnitsPerEm(), f.IsCFF(), f.NumGlyphs())
	}
	compareTT(t, "orig", f, ref)
	for g := 0; g < 11; g++ {
		if a := f.Advance(g); a != float64(ref.Advance(sfnt.GlyphID(g))) {
			t.Errorf("Advance(%d) = %v", g, a)
		}
	}
	if !f.HasCmap(3, 1) || !f.HasCmap(0, 3) || f.HasCmap(3, 0) {
		t.Error("HasCmap")
	}
	if c := f.Cmaps(); len(c) != 2 {
		t.Errorf("Cmaps = %v", c)
	}
	for r, want := range map[uint32]int{'A': 1, 'f': 2, 0x20AC: 8, 0x2192: 9} {
		if g, ok := f.CmapLookup(3, 1, r); !ok || g != want {
			t.Errorf("CmapLookup(3,1,%#x) = %d %v", r, g, ok)
		}
	}
	if _, ok := f.CmapLookup(3, 1, 'Z'); ok {
		t.Error("unmapped code found")
	}
	if _, ok := f.CmapLookup(3, 0, 'A'); ok {
		t.Error("missing subtable found")
	}
}

// postV2 builds a post format 2 table naming the glyphs.
func postV2(names []string) []byte {
	b := make([]byte, 32)
	binary.BigEndian.PutUint32(b, 0x00020000)
	b = binary.BigEndian.AppendUint16(b, uint16(len(names)))
	var extra []string
	for _, n := range names {
		idx := -1
		for i, m := range macGlyphNames {
			if m == n {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = len(macGlyphNames) + len(extra)
			extra = append(extra, n)
		}
		b = binary.BigEndian.AppendUint16(b, uint16(idx))
	}
	for _, n := range extra {
		b = append(b, byte(len(n)))
		b = append(b, n...)
	}
	return b
}

func TestTrueTypePostNames(t *testing.T) {
	data, tables := loadTestTTF(t)
	ref, _ := sfnt.Parse(data)
	names := []string{".notdef", "A", "f", "i", "glyph4", "glyph5", "Aring", "odieresis", "Euro", "arrowright", "A"}
	f, err := ParseTrueType(rebuild(tables, map[string][]byte{"post": postV2(names)}))
	if err != nil {
		t.Fatal(err)
	}
	compareTT(t, "post2", f, ref)
	for g, n := range names {
		if f.GlyphName(g) != n {
			t.Errorf("GlyphName(%d) = %q, want %q", g, f.GlyphName(g), n)
		}
	}
	if g, ok := f.GlyphByName("A"); !ok || g != 1 {
		t.Errorf("GlyphByName(A) = %d %v (lowest gid wins)", g, ok)
	}
	if g, ok := f.GlyphByName("arrowright"); !ok || g != 9 {
		t.Errorf("GlyphByName(arrowright) = %d %v", g, ok)
	}
	// Format 1.
	p1 := make([]byte, 32)
	binary.BigEndian.PutUint32(p1, 0x00010000)
	f, err = ParseTrueType(rebuild(tables, map[string][]byte{"post": p1}))
	if err != nil {
		t.Fatal(err)
	}
	if f.GlyphName(3) != "space" {
		t.Errorf("format 1 name %q", f.GlyphName(3))
	}
}

func TestTrueTypeRebuild(t *testing.T) {
	data, tables := loadTestTTF(t)
	ref, _ := sfnt.Parse(data)
	be := binary.BigEndian
	head := func(mod func(h []byte)) []byte {
		h := append([]byte(nil), tables["head"]...)
		mod(h)
		return h
	}
	maxp := func(n int) []byte {
		m := append([]byte(nil), tables["maxp"]...)
		be.PutUint16(m[4:], uint16(n))
		return m
	}
	// loca converted to the long format.
	shortLoca := tables["loca"]
	var longLoca []byte
	for i := 0; i+1 < len(shortLoca); i += 2 {
		longLoca = be.AppendUint32(longLoca, 2*uint32(be.Uint16(shortLoca[i:])))
	}
	cases := []struct {
		name   string
		repl   map[string][]byte
		glyphs int
		upem   int
	}{
		{"no hhea/hmtx/cmap/post/name/OS2", map[string][]byte{"hhea": nil, "hmtx": nil, "cmap": nil, "post": nil, "name": nil, "OS/2": nil}, 11, 2048},
		{"bad upem", map[string][]byte{"head": head(func(h []byte) { be.PutUint16(h[18:], 0) })}, 11, 1000},
		{"bad loca format", map[string][]byte{"head": head(func(h []byte) { be.PutUint16(h[50:], 7) })}, 11, 2048},
		{"head says long", map[string][]byte{"head": head(func(h []byte) { be.PutUint16(h[50:], 1) })}, 11, 2048},
		{"head says short, loca long", map[string][]byte{"loca": longLoca}, 11, 2048},
		{"maxp too large", map[string][]byte{"maxp": maxp(500)}, 11, 2048},
		{"no maxp", map[string][]byte{"maxp": nil}, 11, 2048},
		{"no head", map[string][]byte{"head": nil}, 11, 1000},
		{"short head", map[string][]byte{"head": tables["head"][:20]}, 11, 2048},
	}
	for _, c := range cases {
		f, err := ParseTrueType(rebuild(tables, c.repl))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if f.NumGlyphs() != c.glyphs || f.UnitsPerEm() != c.upem {
			t.Errorf("%s: n %d upem %d", c.name, f.NumGlyphs(), f.UnitsPerEm())
		}
		compareTT(t, c.name, f, ref)
	}
	// Missing hmtx: advances are 0; missing hhea: derived from hmtx.
	f, _ := ParseTrueType(rebuild(tables, map[string][]byte{"hmtx": nil}))
	if f.Advance(1) != 0 {
		t.Error("advance without hmtx")
	}
	f, _ = ParseTrueType(rebuild(tables, map[string][]byte{"hhea": nil}))
	if f.Advance(1) != float64(ref.Advance(1)) {
		t.Errorf("advance without hhea: %v", f.Advance(1))
	}
	// A table record pointing past the end and a truncated glyf.
	bad := append([]byte(nil), data...)
	if _, err := ParseTrueType(bad[:len(bad)/2]); err != nil {
		t.Logf("truncated: %v", err)
	}
	if _, err := ParseTrueType([]byte("\x00\x01\x00\x00\x00\x00")); err == nil {
		t.Error("empty font accepted")
	}
}

func TestTrueTypeOpenTypeCFF(t *testing.T) {
	data, err := os.ReadFile("testdata/seac.otf")
	if err != nil {
		t.Fatal(err)
	}
	f, err := ParseTrueType(data)
	if err != nil {
		t.Fatal(err)
	}
	if !f.IsCFF() || f.CFF() == nil || f.NumGlyphs() != 4 {
		t.Fatalf("cff %v n %d", f.IsCFF(), f.NumGlyphs())
	}
	if g, ok := f.GlyphByName("acute"); !ok || g != 2 {
		t.Errorf("GlyphByName(acute) = %d %v", g, ok)
	}
	if f.GlyphName(3) != "Aacute" {
		t.Errorf("GlyphName(3) = %q", f.GlyphName(3))
	}
	segs, err := f.Glyph(3)
	if err != nil || len(segs) == 0 {
		t.Errorf("seac glyph: %v %d", err, len(segs))
	}
	// Broken sfnt wrapper (no hhea): the CFF table is used directly.
	tables, _ := readTables(data)
	f, err = ParseTrueType(rebuild(tables, map[string][]byte{"hhea": nil, "maxp": nil}))
	if err != nil {
		t.Fatal(err)
	}
	if segs2, err := f.Glyph(3); err != nil || segStr(segs2) != segStr(segs) {
		t.Errorf("rebuilt OTF: %v", err)
	}
}

// cmapTable wraps subtables into a cmap table.
func cmapTable(subs ...[]byte) []byte {
	type rec struct {
		pid, eid uint16
		d        []byte
	}
	var recs []rec
	for i, s := range subs {
		recs = append(recs, rec{3, uint16(i), s})
	}
	b := []byte{0, 0, 0, byte(len(recs))}
	off := 4 + 8*len(recs)
	for _, r := range recs {
		b = binary.BigEndian.AppendUint16(b, r.pid)
		b = binary.BigEndian.AppendUint16(b, r.eid)
		b = binary.BigEndian.AppendUint32(b, uint32(off))
		off += len(r.d)
	}
	for _, r := range recs {
		b = append(b, r.d...)
	}
	return b
}

func u16s(vs ...int) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	return b
}

func TestCmapFormats(t *testing.T) {
	_, tables := loadTestTTF(t)
	// format 0: code 65 → 3
	f0 := make([]byte, 262)
	copy(f0, u16s(0, 262, 0))
	f0[6+65] = 3
	// format 4, unsorted segments, one with idRangeOffset:
	// seg0: 0x41..0x42 delta → gids 5,6 ; seg1: 0x30..0x31 via array → 7,8 ; seg2: 0xFFFF
	f4 := u16s(4, 0, 0, 6, 0, 0, 0)
	f4 = append(f4, u16s(0x42, 0x31, 0xFFFF)...) // endCode
	f4 = append(f4, u16s(0)...)
	f4 = append(f4, u16s(0x41, 0x30, 0xFFFF)...) // startCode
	f4 = append(f4, u16s(5-0x41, 0, 1)...)       // idDelta
	f4 = append(f4, u16s(0, 4, 0)...)            // idRangeOffset (seg1 → glyphIdArray[0])
	f4 = append(f4, u16s(7, 8)...)               // glyphIdArray
	binary.BigEndian.PutUint16(f4[2:], uint16(len(f4)))
	// format 6: codes 0x100..0x102 → 1,2,3
	f6 := u16s(6, 16, 0, 0x100, 3, 1, 2, 3)
	// format 12: 0x1F600..0x1F602 → 4..6
	f12 := u16s(12, 0)
	f12 = binary.BigEndian.AppendUint32(f12, 28)
	f12 = binary.BigEndian.AppendUint32(f12, 0)
	f12 = binary.BigEndian.AppendUint32(f12, 1)
	f12 = binary.BigEndian.AppendUint32(f12, 0x1F600)
	f12 = binary.BigEndian.AppendUint32(f12, 0x1F602)
	f12 = binary.BigEndian.AppendUint32(f12, 4)
	// format 2: one-byte code 0x41 → 2 ; two-byte 0x8140 → 9
	f2 := u16s(2, 0, 0)
	keys := make([]int, 256)
	keys[0x81] = 8
	f2 = append(f2, u16s(keys...)...)
	// subHeader 0 (one byte): first 0x41, count 1, delta 0, ro → array[0]
	// subHeader 1: first 0x40, count 1, delta 0, ro → array[1]
	f2 = append(f2, u16s(0x41, 1, 0, 2*8-6+2*0+2)...)
	f2 = append(f2, u16s(0x40, 1, 0, 2-6+2+2)...)
	f2 = append(f2, u16s(2, 9)...)
	// fix idRangeOffsets: offset from the field to the glyph array entry
	sh0 := 6 + 512
	arr := sh0 + 16
	binary.BigEndian.PutUint16(f2[sh0+6:], uint16(arr-(sh0+6)))
	binary.BigEndian.PutUint16(f2[sh0+8+6:], uint16(arr+2-(sh0+8+6)))
	binary.BigEndian.PutUint16(f2[2:], uint16(len(f2)))

	font, err := ParseTrueType(rebuild(tables, map[string][]byte{"cmap": cmapTable(f0, f4, f6, f12, f2)}))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		eid  uint16
		code uint32
		gid  int
		ok   bool
	}{
		{0, 65, 3, true}, {0, 66, 0, false}, {0, 300, 0, false},
		{1, 0x41, 5, true}, {1, 0x42, 6, true}, {1, 0x30, 7, true}, {1, 0x31, 8, true}, {1, 0x43, 0, false}, {1, 0x2F, 0, false},
		{2, 0x100, 1, true}, {2, 0x102, 3, true}, {2, 0x103, 0, false},
		{3, 0x1F601, 5, true}, {3, 0x1F603, 0, false},
		{4, 0x41, 2, true}, {4, 0x8140, 9, true}, {4, 0x8141, 0, false}, {4, 0x81, 0, false},
	}
	for _, c := range cases {
		g, ok := font.CmapLookup(3, c.eid, c.code)
		if g != c.gid || ok != c.ok {
			t.Errorf("eid %d code %#x: %d %v, want %d %v", c.eid, c.code, g, ok, c.gid, c.ok)
		}
	}
}

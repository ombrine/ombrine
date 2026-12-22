package sfnt

// Regression tests for the independent (Neon) review findings; see the
// "font parsers: independent review (Neon)" section of gfx/TODO.md.
// NEON_WRITE_SEEDS=1 regenerates the matching fuzz corpus files in
// testdata/fuzz.

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func writeSeed(t *testing.T, fuzz, name string, data []byte) {
	t.Helper()
	if os.Getenv("NEON_WRITE_SEEDS") != "1" {
		return
	}
	dir := filepath.Join("testdata", "fuzz", fuzz)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := "go test fuzz v1\n[]byte(" + strconv.Quote(string(data)) + ")\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// blankNameTable builds a name table of count English family-name records
// that all point at one string of UTF-16 spaces (they decode blank). The
// storage overlaps the record array when count is large, as in the
// reviewer's probe; records overlapping the spaces are left as zeros.
func blankNameTable(count int) []byte {
	storage := min(6+12*count, 65520)
	b := make([]byte, max(6+12*count, storage+1024))
	binary.BigEndian.PutUint16(b[2:], uint16(count))
	binary.BigEndian.PutUint16(b[4:], uint16(storage))
	for i := 0; i < count; i++ {
		r := 6 + 12*i
		if r+12 > storage && r < storage+1024 {
			continue
		}
		copy(b[r:], be16s(3, 1, 0x409, NameFamily, 1024, 0))
	}
	for o := storage; o < storage+1024; o += 2 {
		b[o+1] = ' '
	}
	return b
}

// Finding 6: ParseNameRecords decoded every matching record when they all
// decoded blank (65535 × 1 KiB, ~320 MiB allocated per call).
func TestNeonNameRecordAttempts(t *testing.T) {
	b := blankNameTable(65535)
	var a, z runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	recs := ParseNameRecords(b, NameFamily)
	runtime.ReadMemStats(&z)
	if len(recs) != 0 {
		t.Errorf("got %d records", len(recs))
	}
	if n := z.TotalAlloc - a.TotalAlloc; n > 8<<20 {
		t.Errorf("allocated %d MiB for a %d KiB name table", n>>20, len(b)>>10)
	}
	writeSeed(t, "FuzzParse", "neon-name-blank-records", buildFont(0x00010000, map[string][]byte{
		"head": headTable(1000, false), "hhea": hheaTable(1), "maxp": maxpTable(1),
		"hmtx": make([]byte, 4), "name": blankNameTable(600),
	}))
}

// Finding 9: format 12 startGlyphID + (code - start) wrapped past 2^32 into
// the valid glyph range.
func TestNeonCmap12Wraparound(t *testing.T) {
	cm := cat(be16s(0, 1), be16s(3, 10), be32s(12),
		be16s(12, 0), be32s(28, 0, 1), be32s('A', 'P', -1)) // startGlyphID 0xFFFFFFFF
	writeSeed(t, "FuzzCmap", "neon-cmap12-wrap", cm)
	font := &Font{cmap: parseCmap(view(cm)), numGlyphs: 0xFFFF}
	for _, r := range "ACP" {
		if g := font.GlyphIndex(r); g != 0 {
			t.Errorf("GlyphIndex(%q) = %d, want 0", r, g)
		}
	}
}

// Finding 10: 128*(len(d)-pos) overflowed int on 32-bit platforms for a
// simple glyph over 16 MiB, rejecting a valid glyph. Only meaningful on
// 32-bit (the test glyph is 16 MiB, so it is skipped with -short).
func TestNeonSimpleGlyphOver16MiB(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates 16 MiB")
	}
	g := make([]byte, 16<<20+100)
	copy(g, be16s(1, 0, 0, 0, 0, 0, 0)) // 1 contour, endPts[0] = 0, no instructions
	g[14] = 0x31                        // on-curve, x and y same: no coordinate bytes
	font, err := Parse(buildFont(0x00010000, map[string][]byte{
		"head": headTable(1000, true), "hhea": hheaTable(1), "maxp": maxpTable(1),
		"hmtx": make([]byte, 4), "glyf": g, "loca": be32s(0, len(g)),
	}))
	if err != nil {
		t.Fatal(err)
	}
	var buf Buffer
	if _, err := font.LoadGlyph(&buf, 0); err != nil {
		t.Errorf("LoadGlyph: %v", err)
	}
}

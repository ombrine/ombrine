package otcolor

import (
	"bytes"
	"reflect"
	"sync/atomic"
	"testing"
)

// countingReader counts reads and bytes read through it.
type countingReader struct {
	r            *bytes.Reader
	reads, bytes atomic.Int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	c.reads.Add(1)
	c.bytes.Add(int64(len(p)))
	return c.r.ReadAt(p, off)
}

func lazySbixTable() []byte {
	dupe := func(g int) []byte { return []byte{byte(g >> 8), byte(g)} }
	big := append(append([]byte(nil), tinyPNG...), make([]byte, 4096)...) // a PNG with a long tail
	return buildSbix(8, 40, map[int][]byte{
		1: sbixGlyph(2, 0xFFFE, "png ", tinyPNG),
		2: sbixGlyph(0, 0, "dupe", dupe(1)),
		3: sbixGlyph(0, 0, "dupe", dupe(4)),
		4: sbixGlyph(0, 0, "dupe", dupe(3)), // dupe cycle
		5: sbixGlyph(0, 0, "jpg ", []byte{1, 2, 3}),
		6: sbixGlyph(1, 1, "png ", big),
	})
}

func TestSbixLazyMatchesMemory(t *testing.T) {
	b := lazySbixTable()
	mem, err := ParseSbix(b, 8)
	if err != nil {
		t.Fatal(err)
	}
	cr := &countingReader{r: bytes.NewReader(b)}
	lazy, err := ParseSbixAt(cr, int64(len(b)), 8)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem.Strikes(), lazy.Strikes()) {
		t.Fatalf("strikes %v vs %v", mem.Strikes(), lazy.Strikes())
	}
	for g := uint16(0); g < 12; g++ {
		if mem.Has(g) != lazy.Has(g) {
			t.Errorf("glyph %d: Has %v vs lazy %v", g, mem.Has(g), lazy.Has(g))
		}
		bm, ok := mem.Glyph(g, 30)
		lbm, lok := lazy.Glyph(g, 30)
		if ok != lok || !reflect.DeepEqual(bm, lbm) {
			t.Errorf("glyph %d: %+v %v vs lazy %+v %v", g, bm, ok, lbm, lok)
		}
	}
	// Has reads only the record heads: the 4 KB PNG tail of glyph 6 is
	// not read.
	cr.bytes.Store(0)
	lazy.Has(6)
	if n := cr.bytes.Load(); n > 64 {
		t.Errorf("Has read %d bytes", n)
	}
	// no reads at all for a glyph without a record
	cr.reads.Store(0)
	lazy.Has(0)
	lazy.Glyph(7, 20)
	if n := cr.reads.Load(); n != 0 {
		t.Errorf("%d reads for missing glyphs", n)
	}
}

func TestCBDTLazyMatchesMemory(t *testing.T) {
	for _, tc := range []struct{ idx, img int }{{1, 17}, {3, 17}, {4, 18}, {5, 19}} {
		gids := []int{5, 9, 12}
		cblc, cbdt := buildCB(20, tc.idx, tc.img, gids)
		mem, err := ParseCBDT(cblc, cbdt)
		if err != nil {
			t.Fatal(err)
		}
		cr := &countingReader{r: bytes.NewReader(cbdt)}
		lazy, err := ParseCBDTAt(cblc, cr, int64(len(cbdt)))
		if err != nil {
			t.Fatal(err)
		}
		for g := uint16(0); g < 16; g++ {
			bm, ok := mem.Glyph(g, 16)
			lbm, lok := lazy.Glyph(g, 16)
			if ok != lok || !reflect.DeepEqual(bm, lbm) || mem.Has(g) != lazy.Has(g) {
				t.Errorf("%v glyph %d: %+v %v vs lazy %+v %v", tc, g, bm, ok, lbm, lok)
			}
		}
		cr.reads.Store(0)
		for g := uint16(0); g < 16; g++ {
			lazy.Has(g)
		}
		if n := cr.reads.Load(); n != 0 {
			t.Errorf("%v: Has read the CBDT table %d times", tc, n)
		}
	}
}

// A lazy table whose file shrank (or lies about its size) gives missing
// glyphs, never a panic.
func TestLazyShortFile(t *testing.T) {
	b := lazySbixTable()
	lazy, err := ParseSbixAt(bytes.NewReader(b), int64(len(b)), 8)
	if err != nil {
		t.Fatal(err)
	}
	lazy.lazy.r = bytes.NewReader(b[:len(b)-100]) // truncated under us
	if _, ok := lazy.Glyph(6, 30); ok {
		t.Error("glyph read past the end of a truncated file")
	}
	if _, err := ParseSbixAt(bytes.NewReader(b[:20]), int64(len(b)), 8); err == nil {
		t.Error("short file accepted")
	}
	cblc, cbdt := buildCB(20, 1, 17, []int{5, 6, 7})
	lc, err := ParseCBDTAt(cblc, bytes.NewReader(cbdt[:10]), int64(len(cbdt)))
	if err == nil {
		for g := uint16(0); g < 10; g++ {
			if _, ok := lc.Glyph(g, 20); ok {
				t.Errorf("glyph %d from a truncated CBDT", g)
			}
		}
	}
}

func TestCorruptLazy(t *testing.T) {
	mutateAll(t, lazySbixTable(), func(b []byte) {
		if tab, err := ParseSbixAt(bytes.NewReader(b), int64(len(b)), 8); err == nil {
			for g := uint16(0); g < 10; g++ {
				tab.Has(g)
				tab.Glyph(g, 30)
			}
		}
	})
	cblc, cbdt := buildCB(20, 4, 18, []int{5, 9, 12})
	mutateAll(t, cbdt, func(b []byte) {
		if tab, err := ParseCBDTAt(cblc, bytes.NewReader(b), int64(len(b))); err == nil {
			for g := uint16(0); g < 16; g++ {
				tab.Glyph(g, 16)
			}
		}
	})
}

// The real Noto Color Emoji CBDT read lazily gives the same bitmaps.
func TestCBDTNotoLazy(t *testing.T) {
	tb, g := notoTables(t)
	mem, err := ParseCBDT(tb["CBLC"], tb["CBDT"])
	if err != nil {
		t.Fatal(err)
	}
	lazy, err := ParseCBDTAt(tb["CBLC"], bytes.NewReader(tb["CBDT"]), int64(len(tb["CBDT"])))
	if err != nil {
		t.Fatal(err)
	}
	for _, gid := range []uint16{g, g + 1, g + 50, 3, 0xFFFF} {
		bm, ok := mem.Glyph(gid, 20)
		lbm, lok := lazy.Glyph(gid, 20)
		if ok != lok || !reflect.DeepEqual(bm, lbm) || mem.Has(gid) != lazy.Has(gid) {
			t.Errorf("glyph %d differs (ok %v/%v)", gid, ok, lok)
		}
	}
}

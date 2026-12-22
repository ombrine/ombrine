package sfnt

import (
	"encoding/binary"
	"os"
	"testing"

	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"

	"browser/gfx/text/otvar"
	"browser/internal/fuzzcheck"
)

// Fuzz targets. Each iteration runs under internal/fuzzcheck (soft limits:
// 1 s and 64 MiB allocated; hard: hang/heap watchdog). Seeds are the Go
// fonts, small system fonts when present, testdata fonts and synthetic
// edge cases.

var fuzzLimits = fuzzcheck.Limits{Alloc: 64 << 20}

// smallSeedFonts returns system/testdata fonts small enough for seeds.
func smallSeedFonts() [][]byte {
	paths := []string{
		"testdata/cff2var.otf", "testdata/cidcff.otf", "testdata/seac.otf",
		"testdata/ttfeatures.ttf", "testdata/dejavusub.ttf",
		"/usr/share/fonts/opentype/mathjax/MathJax_Size4-Regular.otf",
		"/usr/share/fonts/truetype/povray/povlogo.ttf",
	}
	var out [][]byte
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil && len(b) < 32<<10 {
			out = append(out, b)
		}
	}
	return out
}

// exerciseFont calls every Font API on f.
func exerciseFont(f *Font) {
	f.Names()
	f.NameRecords(NameFamily)
	f.OS2()
	f.Post()
	f.Tags()
	f.Table("GSUB")
	var b Buffer
	n := f.NumGlyphs()
	for _, r := range []rune{0, ' ', 'A', 'z', 0xE9, 0x3B1, 0x416, 0x5D0, 0x627, 0x915, 0x4E00, 0xAC00, 0xF041, 0xFFFD, 0x1F600, 0x10FFFF, -1} {
		g := f.GlyphIndex(r)
		f.GlyphVariant(r, 0xFE0F)
		f.GlyphVariant(r, 0xE0100)
		f.HMetric(g)
		f.VMetric(g)
		f.Kern(g, g+1)
		f.GlyphName(g)
		f.LoadGlyph(&b, g)
	}
	coords := []float64{0.5, -1, 1}
	for g := 0; g < n && g < 48; g++ {
		f.LoadGlyph(&b, GlyphID(g))
		f.LoadGlyphVar(&b, GlyphID(g), coords)
	}
	f.LoadGlyph(&b, GlyphID(n-1))
	f.LoadGlyph(&b, GlyphID(n))
}

func FuzzParse(f *testing.F) {
	f.Add(gomono.TTF[:4096])
	for _, b := range smallSeedFonts() {
		f.Add(b)
	}
	f.Add([]byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x01\x00\x00\x00\x0c"))
	f.Add(glyfFont([][]byte{nil, simpleGlyph([][3]int{{0, 0, 1}, {100, 0, 1}, {50, 100, 0}})}, map[rune]int{'A': 1}))
	// minimal CFF/CFF2 fonts (hardening_test.go) reaching DICT, FDArray,
	// Private DICT and ItemVariationStore parsing
	f.Add(hCFF1([]byte{149, 149, 21, 189, 139, 5, 14}))
	f.Add(hCFF2([][]byte{{139, 15, 139, 139, 21, 139, 139, 139, 139, 139, 139, 140, 16, 5}}, 1, []byte{139, 140, 141, 140, 23, 6, 0x1E, 0x1A, 0x5F, 7}, hIVS(2, 2, 1, 2)))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.RunLimits(t, fuzzLimits, func() {
			n, err := NumFonts(data)
			if err != nil {
				return
			}
			for i := 0; i < n && i < 3; i++ {
				if font, err := ParseIndex(data, i); err == nil {
					exerciseFont(font)
				}
			}
		}, data)
	})
}

// glyphTables splits a FuzzGlyph input "u16 n, (n+1) u32 offsets, glyf"
// into loca and glyf.
func glyphTables(in []byte) (loca, glyf []byte, n int) {
	if len(in) < 2 {
		return nil, nil, 0
	}
	n = int(binary.BigEndian.Uint16(in))
	if n == 0 || n > 64 || len(in) < 2+4*(n+1) {
		return nil, nil, 0
	}
	return in[2 : 2+4*(n+1)], in[2+4*(n+1):], n
}

func packGlyphTables(loca, glyf []byte, n int) []byte {
	return cat(be16s(n), loca[:4*(n+1)], glyf)
}

// otfFont wraps a CFF or CFF2 table into a minimal OpenType font.
func otfFont(tag string, cff []byte, n int) []byte {
	hmtx := []byte{}
	for i := 0; i < n; i++ {
		hmtx = append(hmtx, be16s(500, 0)...)
	}
	return buildFont(0x4F54544F, map[string][]byte{
		"head": headTable(1000, false),
		"hhea": hheaTable(n),
		"maxp": cat(be32s(0x00005000), be16s(n)),
		"hmtx": hmtx,
		tag:    cff,
	})
}

func FuzzGlyph(f *testing.F) {
	// glyf seeds: the first glyphs of the Go fonts
	for _, src := range [][]byte{goregular.TTF, gomono.TTF} {
		if font, err := Parse(src); err == nil {
			n := 40
			loca := make([]byte, 4*(n+1))
			var glyf []byte
			for g := 0; g < n; g++ {
				d, _ := font.glyfData(GlyphID(g))
				glyf = append(glyf, d...)
				binary.BigEndian.PutUint32(loca[4*(g+1):], uint32(len(glyf)))
			}
			f.Add(packGlyphTables(loca, glyf, n), false, false)
		}
	}
	for _, b := range smallSeedFonts() {
		if font, err := Parse(b); err == nil {
			if t := font.Table("CFF "); t != nil && len(t) < 1<<18 {
				f.Add(t, true, false)
			}
			if t := font.Table("CFF2"); t != nil {
				f.Add(t, true, true)
			}
		}
	}
	f.Fuzz(func(t *testing.T, in []byte, isCFF, cff2 bool) {
		fuzzcheck.RunLimits(t, fuzzLimits, func() {
			var data []byte
			n := 64
			if isCFF {
				tag := "CFF "
				if cff2 {
					tag = "CFF2"
				}
				data = otfFont(tag, in, n)
			} else {
				loca, glyf, nn := glyphTables(in)
				if nn == 0 {
					return
				}
				n = nn
				hmtx := make([]byte, 4*n)
				data = buildFont(0x00010000, map[string][]byte{
					"head": headTable(1000, true), "hhea": hheaTable(n), "maxp": maxpTable(n),
					"hmtx": hmtx, "loca": loca, "glyf": glyf,
				})
			}
			font, err := Parse(data)
			if err != nil {
				return
			}
			var b Buffer
			for g := 0; g < font.NumGlyphs(); g++ {
				font.LoadGlyph(&b, GlyphID(g))
				font.LoadGlyphVar(&b, GlyphID(g), []float64{1, -0.5})
			}
		}, in, isCFF, cff2)
	})
}

func FuzzCmap(f *testing.F) {
	for _, src := range append([][]byte{goregular.TTF}, smallSeedFonts()...) {
		if font, err := Parse(src); err == nil {
			if t := font.Table("cmap"); len(t) < 1<<16 {
				f.Add(t)
			}
		}
	}
	f.Add(cmap12(map[rune]int{'A': 1, 'B': 2, 0x1F600: 3}))
	f.Add(cat(be16s(0, 1), be16s(0, 5), be32s(12), be16s(14), be32s(21, 1), []byte{0xFE, 0, 0xF}, be32s(0, 0)))
	f.Fuzz(func(t *testing.T, cm []byte) {
		fuzzcheck.RunLimits(t, fuzzLimits, func() {
			font := &Font{cmap: parseCmap(view(cm)), numGlyphs: 0xFFFF}
			for _, r := range []rune{0, 1, 'A', 0x7F, 0xFF, 0x100, 0x3000, 0xF020, 0xFFFF, 0x10000, 0x1F600, 0x10FFFF} {
				font.GlyphIndex(r)
				font.GlyphVariant(r, 0xFE00)
				font.GlyphVariant(r, 0xE01EF)
			}
			for r := rune(0); r < 0x300; r += 3 {
				font.GlyphIndex(r)
			}
		}, cm)
	})
}

// buildIndex encodes a CFF INDEX (16- or 32-bit count, 4-byte offsets).
func buildIndex(cff2 bool, objs ...[]byte) []byte {
	var out []byte
	if cff2 {
		out = be32s(len(objs))
	} else {
		out = be16s(len(objs))
	}
	if len(objs) == 0 {
		return out
	}
	out = append(out, 4)
	off := 1
	out = append(out, be32s(off)...)
	for _, o := range objs {
		off += len(o)
		out = append(out, be32s(off)...)
	}
	for _, o := range objs {
		out = append(out, o...)
	}
	return out
}

func mustIndex(t testing.TB, b []byte, cff2 bool) index {
	ix, _, err := parseIndex(view(b), 0, cff2)
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

// charstringFont builds an in-memory cffFont whose glyphs all run cs, with
// three local and three global subroutines and, for CFF2, a variation
// store with two regions.
func charstringFont(t testing.TB, cs, subr, gsubr []byte, cff2 bool) *cffFont {
	glyphs := make([][]byte, 230) // ISOAdobe SIDs reach every seac component
	for i := range glyphs {
		glyphs[i] = cs
	}
	c := &cffFont{cff2: cff2, numGlyphs: len(glyphs)}
	c.charStrings = mustIndex(t, buildIndex(cff2, glyphs...), cff2)
	c.gsubrs = mustIndex(t, buildIndex(cff2, gsubr, gsubr, gsubr), cff2)
	c.gbias = subrBias(c.gsubrs.count)
	ls := mustIndex(t, buildIndex(cff2, subr, subr, subr), cff2)
	c.fds = []fdInfo{{subrs: ls, bias: subrBias(ls.count)}}
	if cff2 {
		// VariationStore: format 1, region list (1 axis, 2 regions), one
		// ItemVariationData with both regions
		regions := cat(be16s(1, 2), be16s(0, 16384, 16384), be16s(0xC000, 0xC000, 0))
		ivd := cat(be16s(0, 0, 2), be16s(0, 1))
		ivs := cat(be16s(1), be32s(12), be16s(1), be32s(12+len(regions)), regions, ivd)
		st, err := otvar.ParseItemVariationStore(ivs)
		if err != nil {
			t.Fatal(err)
		}
		c.vstore = st
	}
	return c
}

func FuzzCFFCharstring(f *testing.F) {
	// rmoveto, rlineto, rrcurveto, hintmask, callsubr, flex, endchar
	f.Add([]byte{139, 139, 21, 239, 139, 5, 150, 150, 150, 150, 150, 150, 8, 139, 139, 1, 19, 0xFF, 139, 10, 14}, []byte{150, 139, 5, 11}, []byte{139, 150, 5, 11}, false)
	f.Add([]byte{139, 139, 139, 139, 139, 139, 139, 139, 139, 139, 139, 139, 139, 12, 35, 14}, []byte{11}, []byte{11}, false)
	f.Add([]byte{139, 139, 21, 200, 210, 220, 140, 141, 16, 5}, []byte{}, []byte{}, true)                    // blend
	f.Add([]byte{139, 139, 160, 199, 14}, []byte{11}, []byte{11}, false)                                     // seac
	f.Add([]byte{140, 140, 12, 10, 141, 12, 24, 12, 27, 12, 28, 139, 12, 29, 14}, []byte{}, []byte{}, false) // arithmetic
	f.Fuzz(func(t *testing.T, cs, subr, gsubr []byte, cff2 bool) {
		fuzzcheck.RunLimits(t, fuzzLimits, func() {
			c := charstringFont(t, cs, subr, gsubr, cff2)
			var b Buffer
			c.loadGlyph(&b, 0, nil)
			c.loadGlyph(&b, 1, []float64{0.5})
			c.loadGlyph(&b, 2, []float64{-1})
		}, cs, subr, gsubr, cff2)
	})
}

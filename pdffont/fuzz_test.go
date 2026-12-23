package pdffont

import (
	"os"
	"testing"
	"time"
)

// maxFuzzGlyphs bounds the glyphs loaded per fuzz input.
const maxFuzzGlyphs = 300

func checkFuzzSegs(t *testing.T, what string, n int) {
	if n > MaxSegments {
		t.Fatalf("%s: %d segments", what, n)
	}
}

func FuzzType1(f *testing.F) {
	tf := testFont()
	f.Add(tf.binary())
	f.Add(tf.hexForm())
	f.Add(tf.pfb())
	v := testFont()
	v.rd, v.nd, v.np = "-|", "|-", "|"
	v.lenIV, v.lenIVSet = -1, true
	v.encoding = "256 array\n0 1 255 {1 index exch /.notdef put} for\ndup 65 /B put\nreadonly def"
	f.Add(v.binary())
	f.Add(append(tf.cleartext(), tf.private()...)) // unencrypted private part
	f.Fuzz(func(t *testing.T, data []byte) {
		start := time.Now()
		ft, err := ParseType1(data)
		if err != nil {
			return
		}
		ft.Name()
		ft.FontMatrix()
		enc := ft.Encoding()
		for _, n := range enc {
			ft.HasGlyph(n)
		}
		for i, n := range ft.GlyphNames() {
			if i >= maxFuzzGlyphs {
				break
			}
			segs, _, _ := ft.Glyph(n)
			checkFuzzSegs(t, n, len(segs))
			GlyphToUnicode(n)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("slow input: %v", d)
		}
	})
}

func FuzzCFF(f *testing.F) {
	for _, p := range []string{"testdata/seac.otf", "testdata/cidcff.otf"} {
		if data, err := os.ReadFile(p); err == nil {
			if tables, ok := readTables(data); ok {
				f.Add([]byte(tables["CFF "]))
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		start := time.Now()
		c, err := ParseCFF(data)
		if err != nil {
			return
		}
		c.Name()
		c.IsCID()
		c.FontMatrix()
		c.Encoding()
		n := min(c.NumGlyphs(), maxFuzzGlyphs)
		for g := 0; g < n; g++ {
			segs, _, _ := c.Glyph(g)
			checkFuzzSegs(t, "cff", len(segs))
			if name := c.GlyphName(g); name != "" {
				c.GlyphByName(name)
			}
			c.GlyphByCID(c.GlyphCID(g))
			c.GlyphFontMatrix(g)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("slow input: %v", d)
		}
	})
}

func FuzzTrueType(f *testing.F) {
	for _, p := range []string{"testdata/dejavusub.ttf", "testdata/seac.otf", "testdata/cidcff.otf"} {
		if data, err := os.ReadFile(p); err == nil {
			f.Add(data)
			if tables, ok := readTables(data); ok {
				f.Add(rebuild(tables, map[string][]byte{"hhea": nil, "maxp": nil, "post": postV2([]string{".notdef", "A", "B"})}))
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		start := time.Now()
		tt, err := ParseTrueType(data)
		if err != nil {
			return
		}
		tt.UnitsPerEm()
		tt.IsCFF()
		n := min(tt.NumGlyphs(), maxFuzzGlyphs)
		for g := 0; g < n; g++ {
			segs, _ := tt.Glyph(g)
			checkFuzzSegs(t, "tt", len(segs))
			tt.Advance(g)
			if name := tt.GlyphName(g); name != "" {
				tt.GlyphByName(name)
			}
		}
		for _, c := range tt.Cmaps() {
			for code := uint32(0); code < 300; code++ {
				tt.CmapLookup(c[0], c[1], code)
			}
			tt.CmapLookup(c[0], c[1], 0x1F600)
			tt.CmapLookup(c[0], c[1], 0xF041)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("slow input: %v", d)
		}
	})
}

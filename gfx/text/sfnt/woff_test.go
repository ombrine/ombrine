package sfnt

import (
	"os"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"

	"browser/gfx/text/woff"
)

// TestWOFFOutput parses what gfx/text/woff produces (WOFF2 rebuilds glyf,
// loca and hmtx) and checks that every glyph's outline, advance and cmap
// entry matches the original font.
func TestWOFFOutput(t *testing.T) {
	cases := []struct {
		file string
		orig []byte
		idx  int
	}{
		{"goregular.woff", goregular.TTF, 0},
		{"goregular.woff2", goregular.TTF, 0},
		{"gomono-hmtx.woff2", gomono.TTF, 0},
		{"gocollection.woff2", gobold.TTF, 0},
		{"gocollection.woff2", goitalic.TTF, 1},
		{"ComicNeue-Regular.woff", nil, 0},
		{"ComicNeue-Regular.woff2", nil, 0},
		{"fontawesome-webfont.woff2", nil, 0},
		{"mjx-ncm-zero.woff2", nil, 0},
	}
	if b, err := os.ReadFile("/usr/share/fonts/opentype/comic-neue/ComicNeue-Regular.otf"); err == nil {
		cases[5].orig, cases[6].orig = b, b
	}
	var b1, b2 Buffer
	for _, c := range cases {
		in, err := os.ReadFile("../woff/testdata/" + c.file)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := woff.Decode(in)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		got, err := ParseIndex(raw, c.idx)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		for g := 0; g < got.NumGlyphs(); g++ {
			if _, err := got.LoadGlyph(&b1, GlyphID(g)); err != nil {
				t.Errorf("%s glyph %d: %v", c.file, g, err)
				break
			}
		}
		if c.orig == nil {
			continue
		}
		want, err := Parse(c.orig)
		if err != nil {
			t.Fatal(err)
		}
		if got.NumGlyphs() != want.NumGlyphs() {
			t.Fatalf("%s: %d glyphs, want %d", c.file, got.NumGlyphs(), want.NumGlyphs())
		}
		bad := 0
		for g := 0; g < want.NumGlyphs() && bad < 5; g++ {
			gs, err1 := got.LoadGlyph(&b1, GlyphID(g))
			ws, err2 := want.LoadGlyph(&b2, GlyphID(g))
			if (err1 == nil) != (err2 == nil) || len(gs) != len(ws) || got.Advance(GlyphID(g)) != want.Advance(GlyphID(g)) {
				bad++
				t.Errorf("%s glyph %d differs", c.file, g)
				continue
			}
			for i := range gs {
				if gs[i] != ws[i] {
					bad++
					t.Errorf("%s glyph %d segment %d: %v vs %v", c.file, g, i, gs[i], ws[i])
					break
				}
			}
		}
		for r := rune(0); r < 0x3000; r++ {
			if got.GlyphIndex(r) != want.GlyphIndex(r) {
				t.Errorf("%s: cmap differs at %U", c.file, r)
				break
			}
		}
	}
}

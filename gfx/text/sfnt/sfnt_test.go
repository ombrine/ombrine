package sfnt

import (
	"fmt"
	"os"
	"testing"
)

func TestParseSystemFonts(t *testing.T) {
	fonts := allTestFonts(t)
	if len(fonts) < 4 {
		t.Log("few system fonts available")
	}
	kinds := map[OutlineFormat]int{}
	var b Buffer
	for _, tf := range fonts {
		f, err := ParseIndex(tf.data, tf.idx)
		if err != nil {
			t.Errorf("%s#%d: %v", tf.name, tf.idx, err)
			continue
		}
		kinds[f.OutlineFormat()]++
		if f.NumGlyphs() < 1 || f.UnitsPerEm() < 16 {
			t.Errorf("%s: bad numGlyphs/upem", tf.name)
		}
		if f.GlyphIndex('A') == 0 && f.GlyphIndex(0x4E00) == 0 && f.GlyphIndex(0xF041) == 0 {
			p, e, fm := f.CmapEncoding()
			t.Logf("%s#%d: maps neither A nor 一 (cmap %d/%d fmt %d)", tf.name, tf.idx, p, e, fm)
		}
		fails := 0
		step := 1
		if f.NumGlyphs() > 3000 && os.Getenv("SFNT_DIFF") != "1" {
			step = f.NumGlyphs() / 3000
		}
		for g := 0; g < f.NumGlyphs(); g += step {
			if _, err := f.LoadGlyph(&b, GlyphID(g)); err != nil {
				fails++
				if fails <= 3 {
					t.Errorf("%s#%d glyph %d: %v", tf.name, tf.idx, g, err)
				}
			}
		}
		if n := f.Names(); n.Family == "" {
			t.Errorf("%s#%d: no family name", tf.name, tf.idx)
		}
	}
	t.Logf("%d faces: %v", len(fonts), fmt.Sprint(kinds))
}

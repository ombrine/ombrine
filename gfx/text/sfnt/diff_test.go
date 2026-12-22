package sfnt

import (
	"fmt"
	"math"
	"os"
	"sort"
	"testing"

	"golang.org/x/image/font"
	xsfnt "golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Differential test against golang.org/x/image/font/sfnt (test-only
// oracle). x/image works in integer font units: it truncates implied
// TrueType midpoints, rounds composite transforms and CFF 16.16 operands
// to integers, ignores seac accents and point-matched components, and
// returns raw glyph IDs for out-of-range cmap results. Differences that
// are fully explained by that integer rounding (≤ 0.5 unit per point, or
// ≤ 1 unit after a transform) are counted separately from real mismatches.
//
// SFNT_DIFF=1 checks every code point (0..0x10FFFF) instead of a sample
// and prints per-font details.

type diffStats struct {
	faces, xFail                   int
	glyphs, exact, rounding        int
	structural, real               int
	xErrOnly, oursErrOnly, bothErr int
	advance, advMismatch           int
	cmapChecked, cmapMismatch      int
	cmapOursOnly, cmapXOutOfRange  int
	examples                       []string
}

func (s *diffStats) example(format string, a ...any) {
	if len(s.examples) < 60 {
		s.examples = append(s.examples, fmt.Sprintf(format, a...))
	}
}

func xParse(tf testFont) (*xsfnt.Font, error) {
	if IsCollection(tf.data) {
		c, err := xsfnt.ParseCollection(tf.data)
		if err != nil {
			return nil, err
		}
		return c.Font(tf.idx)
	}
	return xsfnt.Parse(tf.data)
}

func TestDifferentialXImage(t *testing.T) {
	full := os.Getenv("SFNT_DIFF") == "1"
	var st diffStats
	var b Buffer
	var xb xsfnt.Buffer
	perFont := map[string][2]int{}
	for _, tf := range allTestFonts(t) {
		f, err := ParseIndex(tf.data, tf.idx)
		if err != nil {
			t.Errorf("%s: %v", tf.name, err)
			continue
		}
		st.faces++
		xf, err := xParse(tf)
		if err != nil {
			st.xFail++
			st.example("x/image cannot parse %s#%d: %v", tf.name, tf.idx, err)
			continue
		}
		key := fmt.Sprintf("%s#%d", tf.name, tf.idx)
		if xf.NumGlyphs() != f.NumGlyphs() {
			t.Errorf("%s: numGlyphs %d vs x/image %d", key, f.NumGlyphs(), xf.NumGlyphs())
		}
		if int(xf.UnitsPerEm()) != f.UnitsPerEm() {
			t.Errorf("%s: upem %d vs x/image %d", key, f.UnitsPerEm(), xf.UnitsPerEm())
		}
		ppem := fixed.Int26_6(f.UnitsPerEm()) // x/image returns font units at this ppem
		bad := 0
		step := 1
		if !full && f.NumGlyphs() > 3000 {
			step = f.NumGlyphs() / 3000 // sample big fonts unless SFNT_DIFF=1
		}
		for g := 0; g < f.NumGlyphs(); g += step {
			st.glyphs++
			// advances
			xa, xerr := xf.GlyphAdvance(&xb, xsfnt.GlyphIndex(g), ppem, font.HintingNone)
			if xerr == nil {
				st.advance++
				if int(xa) != f.Advance(GlyphID(g)) {
					st.advMismatch++
					st.example("%s g%d advance %d vs x/image %d", key, g, f.Advance(GlyphID(g)), xa)
				}
			}
			ours, oerr := f.LoadGlyph(&b, GlyphID(g))
			xs, xerr := xf.LoadGlyph(&xb, xsfnt.GlyphIndex(g), ppem, nil)
			switch {
			case oerr != nil && xerr != nil:
				st.bothErr++
				continue
			case oerr != nil:
				st.oursErrOnly++
				st.example("%s g%d: ours fails (%v), x/image ok", key, g, oerr)
				bad++
				continue
			case xerr != nil:
				st.xErrOnly++
				if st.xErrOnly < 20 {
					st.example("%s g%d: x/image fails (%v), ours %d segs", key, g, xerr, len(ours))
				}
				continue
			}
			switch c := compareSegs(ours, xs); c {
			case 0:
				st.exact++
			case 1:
				st.rounding++
			case 2:
				st.real++
				bad++
				st.example("%s g%d: point mismatch beyond rounding", key, g)
			case 3:
				st.structural++
				bad++
				st.example("%s g%d: structure differs (%d vs %d segs)", key, g, len(ours), len(xs))
			}
		}
		// cmap
		limit := rune(0x1FFFF)
		if full {
			limit = 0x10FFFF
		}
		for r := rune(0); r <= limit; r++ {
			if !full && r > 0x800 && r%31 != 0 {
				continue
			}
			st.cmapChecked++
			ours := f.GlyphIndex(r)
			xg, err := xf.GlyphIndex(&xb, r)
			if err != nil {
				xg = 0
			}
			if int(xg) >= f.NumGlyphs() {
				if ours == 0 {
					st.cmapXOutOfRange++
					continue
				}
			}
			if uint16(xg) != uint16(ours) {
				if xg == 0 {
					st.cmapOursOnly++
					if st.cmapOursOnly < 10 {
						st.example("%s U+%04X: ours %d, x/image 0", key, r, ours)
					}
					continue
				}
				st.cmapMismatch++
				if st.cmapMismatch < 20 {
					st.example("%s U+%04X: ours %d, x/image %d", key, r, ours, xg)
				}
			}
		}
		if bad > 0 {
			perFont[key] = [2]int{bad, f.NumGlyphs()}
		}
	}
	t.Logf("faces %d (x/image failed on %d); glyphs %d: exact %d, integer-rounding-only %d, real %d, structural %d; ours-only errors %d, x/image-only errors %d, both %d",
		st.faces, st.xFail, st.glyphs, st.exact, st.rounding, st.real, st.structural, st.oursErrOnly, st.xErrOnly, st.bothErr)
	t.Logf("advances compared %d, mismatches %d; cmap lookups %d: mismatches %d, mapped only by us %d, x/image out-of-range ids %d",
		st.advance, st.advMismatch, st.cmapChecked, st.cmapMismatch, st.cmapOursOnly, st.cmapXOutOfRange)
	keys := make([]string, 0, len(perFont))
	for k := range perFont {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("  %s: %d/%d glyphs differ", k, perFont[k][0], perFont[k][1])
	}
	for _, e := range st.examples {
		t.Log("  " + e)
	}
	if st.oursErrOnly > 0 || st.advMismatch > 0 || st.cmapMismatch > 0 {
		t.Errorf("unexpected differences")
	}
}

// compareSegs returns 0 if equal within 1/64 unit, 1 if every point is
// within the integer rounding of x/image, 2 for larger point differences
// and 3 for a different segment structure. x/image's y axis points down.
func compareSegs(ours []Segment, xs xsfnt.Segments) int {
	if len(ours) != len(xs) {
		return 3
	}
	worst := 0.0
	for i, s := range ours {
		if int(s.Op) != int(xs[i].Op) {
			return 3
		}
		for k := 0; k < s.Op.points(); k++ {
			dx := math.Abs(s.Args[k].X - float64(xs[i].Args[k].X))
			dy := math.Abs(s.Args[k].Y + float64(xs[i].Args[k].Y))
			worst = math.Max(worst, math.Max(dx, dy))
		}
	}
	switch {
	case worst <= 1.0/64:
		return 0
	case worst <= 1.0:
		return 1
	}
	return 2
}

package text

import (
	"runtime"
	"sync"
	"unicode"

	"golang.org/x/text/width"

	"browser/gfx"
)

// Cell metrics (text mode: a terminal character grid).
//
// A CellFace lays every character out as one terminal cell: narrow
// characters advance CellAdvance em, East Asian wide and fullwidth
// characters twice that, combining marks nothing. Its glyph IDs encode the
// character (BMP characters are their own ID; other planes get IDs in the
// surrogate range, which no valid rune uses), so a painter can map shaped
// glyphs back to characters without the source text (CellRune). It has no
// outlines: it is meant for vector sinks that draw characters into cells.
//
// NewCellFontDB returns a database whose Match always returns a CellFace
// (one per weight class and style, so sinks can tell bold and italic).
// Non-sfnt faces are shaped by shapeSimple, so layout needs no change.

// CellAdvance is the advance of a narrow character in em.
const CellAdvance = 0.5

// CellFace is the cell-metric face (see NewCellFontDB).
type CellFace struct {
	id     uint64
	bold   bool
	italic bool
	astral *cellAstral // shared by the four instances of a database
}

// cellAstral maps characters outside the BMP to glyph IDs in the
// surrogate range and back.
type cellAstral struct {
	mu    sync.Mutex
	ids   map[rune]GlyphID
	runes []rune // runes[id-cellAstralBase]
}

const (
	cellAstralBase = 0xD800
	cellAstralMax  = 0xE000 - cellAstralBase
)

var cellEmptyPath = &gfx.Path{}

// NewCellFontDB returns a font database for text mode: every Match
// returns a CellFace, also in its document databases (web fonts are
// ignored).
func NewCellFontDB() *FontDB {
	db := newFontDB(runtime.GOOS, nil)
	a := &cellAstral{ids: map[rune]GlyphID{}}
	for i := range db.cell {
		db.cell[i] = &CellFace{id: faceIDs.Add(1), bold: i&1 != 0, italic: i&2 != 0, astral: a}
	}
	return db
}

// cellFace returns the cell face of db's root for weight and style, nil
// for ordinary databases.
func (db *FontDB) cellFace(weight int, style Style) Face {
	root := db
	for root.parent != nil {
		root = root.parent
	}
	if root.cell[0] == nil {
		return nil
	}
	i := 0
	if weight >= 600 {
		i |= 1
	}
	if style != StyleNormal {
		i |= 2
	}
	return root.cell[i]
}

// Bold reports whether the face stands for a bold weight (>= 600).
func (f *CellFace) Bold() bool { return f.bold }

// Italic reports whether the face stands for an italic or oblique style.
func (f *CellFace) Italic() bool { return f.italic }

// Metrics implements Face: one cell is CellAdvance em wide and 1 em tall.
func (f *CellFace) Metrics() Metrics {
	return Metrics{Ascent: 0.75, Descent: 0.25, XHeight: 0.5, CapHeight: 0.7, HasXHeight: true, HasCapHeight: true,
		UnderlinePosition: 0.125, UnderlineThickness: 0.0625, StrikeoutPosition: -0.3, StrikeoutThickness: 0.0625,
		UnitsPerEm: 1000}
}

func (f *CellFace) Family() string { return "monospace" }
func (f *CellFace) Weight() int {
	if f.bold {
		return 700
	}
	return 400
}
func (f *CellFace) Style() Style {
	if f.italic {
		return StyleItalic
	}
	return StyleNormal
}
func (f *CellFace) Stretch() int { return 100 }
func (f *CellFace) ID() uint64   { return f.id }

// GlyphIndex implements Face: every valid character has a glyph.
func (f *CellFace) GlyphIndex(r rune) (GlyphID, bool) {
	switch {
	case r <= 0 || r > unicode.MaxRune || r >= 0xD800 && r < 0xE000:
		return 0, false
	case r < 0x10000:
		return GlyphID(r), true
	}
	a := f.astral
	a.mu.Lock()
	defer a.mu.Unlock()
	if id, ok := a.ids[r]; ok {
		return id, true
	}
	if len(a.runes) >= cellAstralMax {
		return 0xFFFD, true // table full: replacement character
	}
	id := GlyphID(cellAstralBase + len(a.runes))
	a.runes = append(a.runes, r)
	a.ids[r] = id
	return id, true
}

// CellRune returns the character of glyph g of a CellFace (0 if g is not
// a character).
func (f *CellFace) CellRune(g GlyphID) rune {
	if g >= cellAstralBase && g < cellAstralBase+cellAstralMax {
		a := f.astral
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := int(g) - cellAstralBase; i < len(a.runes) {
			return a.runes[i]
		}
		return 0
	}
	return rune(g)
}

// CellWidth returns the number of cells r takes: 0 for combining marks
// and format characters, 2 for East Asian wide and fullwidth characters,
// else 1.
func CellWidth(r rune) int {
	if r < 0x300 {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r == 0xad {
			return 0
		}
		return 1
	}
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) || r >= 0x1160 && r <= 0x11ff {
		return 0 // marks, format characters, Hangul medial vowels / final consonants
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// Advance implements Face.
func (f *CellFace) Advance(g GlyphID) float64 {
	return float64(CellWidth(f.CellRune(g))) * CellAdvance
}

// Kern implements Face: no kerning.
func (f *CellFace) Kern(a, b GlyphID) float64 { return 0 }

// GlyphPath implements Face: cell faces have no outlines.
func (f *CellFace) GlyphPath(g GlyphID) *gfx.Path { return cellEmptyPath }

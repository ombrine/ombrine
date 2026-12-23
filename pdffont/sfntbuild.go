package pdffont

import (
	"encoding/binary"
	"sort"
)

// Synthetic sfnt containers, so that gfx/text/sfnt loads the glyphs of bare
// CFF data and of damaged TrueType subsets. Only the tables sfnt.Parse
// requires (head, hhea, maxp) are synthesized; checksums are left zero
// (sfnt ignores them).

type sfntTable struct {
	tag  string
	data []byte
}

// buildSFNT assembles an sfnt file from tables (4-byte aligned).
func buildSFNT(version uint32, tables []sfntTable) []byte {
	sort.Slice(tables, func(i, j int) bool { return tables[i].tag < tables[j].tag })
	n := len(tables)
	size := 12 + 16*n
	for _, t := range tables {
		size += (len(t.data) + 3) &^ 3
	}
	out := make([]byte, 12+16*n, size)
	be := binary.BigEndian
	be.PutUint32(out[0:], version)
	be.PutUint16(out[4:], uint16(n))
	es, p := 0, 1
	for p*2 <= n {
		p *= 2
		es++
	}
	be.PutUint16(out[6:], uint16(16*p))
	be.PutUint16(out[8:], uint16(es))
	be.PutUint16(out[10:], uint16(16*n-16*p))
	for i, t := range tables {
		r := out[12+16*i:]
		copy(r[0:4], t.tag)
		be.PutUint32(r[8:], uint32(len(out)))
		be.PutUint32(r[12:], uint32(len(t.data)))
		out = append(out, t.data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

// synthHead returns a 54-byte head table.
func synthHead(unitsPerEm int, locaLong bool) []byte {
	h := make([]byte, 54)
	be := binary.BigEndian
	be.PutUint32(h[0:], 0x00010000)
	be.PutUint32(h[12:], 0x5F0F3CF5)
	be.PutUint16(h[18:], uint16(unitsPerEm))
	be.PutUint16(h[48:], 2) // fontDirectionHint
	if locaLong {
		be.PutUint16(h[50:], 1)
	}
	return h
}

// synthHhea returns a 36-byte hhea table with numberOfHMetrics n.
func synthHhea(n int) []byte {
	h := make([]byte, 36)
	binary.BigEndian.PutUint32(h[0:], 0x00010000)
	binary.BigEndian.PutUint16(h[34:], uint16(n))
	return h
}

// synthMaxp returns a maxp table (version 0.5) for numGlyphs glyphs.
func synthMaxp(numGlyphs int) []byte {
	m := make([]byte, 6)
	binary.BigEndian.PutUint32(m[0:], 0x00005000)
	binary.BigEndian.PutUint16(m[4:], uint16(numGlyphs))
	return m
}

// buildOTTO wraps bare CFF data into a minimal OpenType font. The glyph
// count is the CharStrings count when it can be read (sfnt clamps it to
// the INDEX anyway).
func buildOTTO(cff []byte) []byte {
	n := 0xFFFF
	if f, err := cffGlyphCount(cff); err == nil {
		n = f
	}
	return buildSFNT(0x4F54544F, []sfntTable{
		{"CFF ", cff},
		{"head", synthHead(1000, false)},
		{"hhea", synthHhea(0)},
		{"maxp", synthMaxp(n)},
	})
}

// cffGlyphCount reads the CharStrings count of the first font.
func cffGlyphCount(data []byte) (int, error) {
	d := rd(data)
	_, p, ok := parseCFFIndex(d, d.u8(2))
	if !ok {
		return 0, ErrFormat
	}
	top, _, ok := parseCFFIndex(d, p)
	if !ok {
		return 0, ErrFormat
	}
	td, ok := top.get(0)
	if !ok {
		return 0, ErrFormat
	}
	off := -1
	parseCFFDict(td, func(op int, a []float64) bool {
		if op == dCharStrings && len(a) > 0 {
			off, _ = dictInt(a[len(a)-1])
		}
		return true
	})
	if off <= 0 {
		return 0, ErrFormat
	}
	cs, _, ok := parseCFFIndex(d, off)
	if !ok || cs.count == 0 {
		return 0, ErrFormat
	}
	return min(cs.count, 0xFFFF), nil
}

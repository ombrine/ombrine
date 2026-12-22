package sfnt

// cmap: formats 0, 2, 4, 6, 10, 12 and 13 for the character map and
// format 14 for Unicode variation sequences. Lookups read the subtable
// bytes directly (binary searches over validated array bounds), so a cmap
// costs no allocation at parse time whatever its size.

type cmapInfo struct {
	sub    view   // the chosen subtable, clamped to its declared length
	format uint16 // 0 = none
	pid    uint16
	eid    uint16
	symbol bool // (3,0): retry U+0000..U+00FF at U+F000..U+F0FF
	mac    bool // (1,0): Mac OS Roman codes
	uvs    view // format 14 subtable, or nil

	// validated layout of the chosen subtable
	n     int // segments (fmt 4), groups (fmt 12/13), entries (fmt 6/10)
	first uint32
}

// cmapPriority ranks encoding records: full-repertoire Unicode first, then
// BMP Unicode, then symbol, then Mac Roman. This is FreeType's choice (a
// Unicode charmap, falling back to MS Symbol), which is what Chromium's
// Skia/FreeType glyph lookup sees, and matches the former x/image loader.
// HarfBuzz's own cmap code would prefer a (3,0) symbol subtable when a
// font has both; such fonts are rare.
func cmapPriority(pid, eid uint16) int {
	switch {
	case pid == 3 && eid == 10:
		return 10
	case pid == 0 && eid == 6:
		return 9
	case pid == 0 && eid == 4:
		return 8
	case pid == 3 && eid == 1:
		return 7
	case pid == 0 && eid == 3:
		return 6
	case pid == 0 && eid == 2:
		return 5
	case pid == 0 && eid == 1:
		return 4
	case pid == 0 && eid == 0:
		return 3
	case pid == 3 && eid == 0:
		return 2
	case pid == 1 && eid == 0:
		return 1
	}
	return 0
}

func parseCmap(t view) cmapInfo {
	var best cmapInfo
	bestPri := 0
	if len(t) < 4 {
		return best
	}
	n := int(t.u16(2))
	if max := (len(t) - 4) / 8; n > max {
		n = max
	}
	for i := 0; i < n; i++ {
		r := 4 + 8*i
		pid, eid := t.u16(r), t.u16(r+2)
		sub, ok := t.tail(toInt(t.u32(r + 4)))
		if !ok || len(sub) < 2 {
			continue
		}
		format := sub.u16(0)
		if pid == 0 && eid == 5 {
			if format == 14 && best.uvs == nil {
				if l := toInt(sub.u32(2)); l >= 10 && l <= len(sub) {
					best.uvs = sub[:l:l]
				} else if l > len(sub) {
					best.uvs = sub
				}
			}
			continue
		}
		pri := cmapPriority(pid, eid)
		if pri <= bestPri {
			continue
		}
		c, ok := validateCmapSub(sub, format)
		if !ok {
			continue
		}
		c.pid, c.eid = pid, eid
		c.symbol = pid == 3 && eid == 0
		c.mac = pid == 1 && eid == 0
		c.uvs = best.uvs
		best, bestPri = c, pri
	}
	return best
}

// validateCmapSub checks the header and array bounds of a subtable.
// Declared lengths are trusted only to shrink the view: some fonts store
// a truncated 16-bit length for big format 4 subtables, so the arrays are
// checked against the bytes actually present.
func validateCmapSub(sub view, format uint16) (cmapInfo, bool) {
	c := cmapInfo{format: format}
	switch format {
	case 0:
		if len(sub) < 6+256 {
			return c, false
		}
		c.sub = sub[: 6+256 : 6+256]
	case 2:
		// header(6) + subHeaderKeys[256]
		if len(sub) < 6+512 {
			return c, false
		}
		c.sub = clampLen(sub, int(sub.u16(2)))
		if len(c.sub) < 6+512 {
			c.sub = sub
		}
	case 4:
		if len(sub) < 14 {
			return c, false
		}
		segX2 := int(sub.u16(6))
		if segX2%2 != 0 || segX2 == 0 {
			return c, false
		}
		c.n = segX2 / 2
		// endCode[n], reservedPad, startCode[n], idDelta[n], idRangeOffset[n]
		if !sub.has(14, 8*c.n+2) {
			return c, false
		}
		c.sub = sub
	case 6:
		if len(sub) < 10 {
			return c, false
		}
		c.first = uint32(sub.u16(6))
		c.n = int(sub.u16(8))
		if !sub.has(10, 2*c.n) {
			return c, false
		}
		c.sub = sub
	case 10:
		if len(sub) < 20 {
			return c, false
		}
		c.first = sub.u32(12)
		c.n = toInt(sub.u32(16))
		if c.n < 0 || c.n > len(sub)/2 || !sub.has(20, 2*c.n) {
			return c, false
		}
		c.sub = sub
	case 12, 13:
		if len(sub) < 16 {
			return c, false
		}
		c.n = toInt(sub.u32(12))
		if c.n < 0 || c.n > len(sub)/12 || !sub.has(16, 12*c.n) {
			return c, false
		}
		c.sub = sub
	default:
		return c, false
	}
	return c, true
}

func clampLen(v view, n int) view {
	if n >= 0 && n < len(v) {
		return v[:n:n]
	}
	return v
}

// GlyphIndex returns the glyph of rune r, or 0 if the font does not map it
// (or maps it to a glyph index outside the font).
func (f *Font) GlyphIndex(r rune) GlyphID {
	g := f.cmap.lookup(r)
	if g == 0 && f.cmap.symbol && r >= 0 && r <= 0xFF {
		g = f.cmap.lookup(0xF000 + r)
	}
	if int(g) >= f.numGlyphs {
		return 0
	}
	return GlyphID(g)
}

func (c *cmapInfo) lookup(r rune) uint32 {
	if r < 0 || r > 0x10FFFF {
		return 0
	}
	code := uint32(r)
	if c.mac {
		b, ok := macRomanEncode(r)
		if !ok {
			return 0
		}
		code = uint32(b)
	}
	s := c.sub
	switch c.format {
	case 0:
		if code < 256 {
			return uint32(s.u8(6 + int(code)))
		}
	case 2:
		return cmap2Lookup(s, code)
	case 4:
		return c.lookup4(code)
	case 6:
		if code >= c.first && code-c.first < uint32(c.n) {
			return uint32(s.u16(10 + 2*int(code-c.first)))
		}
	case 10:
		if code >= c.first && code-c.first < uint32(c.n) {
			return uint32(s.u16(20 + 2*int(code-c.first)))
		}
	case 12, 13:
		lo, hi := 0, c.n
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			o := 16 + 12*m
			start, end := s.u32(o), s.u32(o+4)
			switch {
			case code < start:
				hi = m
			case code > end:
				lo = m + 1
			default:
				// uint64: startGlyphID + (code - start) must not wrap
				// past 2^32 back into the valid glyph range.
				g := uint64(s.u32(o + 8))
				if c.format == 12 {
					g += uint64(code - start)
				}
				if g > 0xFFFF {
					return 0
				}
				return uint32(g)
			}
		}
	}
	return 0
}

func (c *cmapInfo) lookup4(code uint32) uint32 {
	if code > 0xFFFF {
		return 0
	}
	s, n := c.sub, c.n
	ends := 14
	starts := ends + 2*n + 2
	deltas := starts + 2*n
	ranges := deltas + 2*n
	// first segment whose endCode >= code
	lo, hi := 0, n
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if uint32(s.u16(ends+2*m)) < code {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo >= n {
		return 0
	}
	i := lo
	start := uint32(s.u16(starts + 2*i))
	if code < start {
		return 0
	}
	delta := uint32(s.u16(deltas + 2*i))
	ro := int(s.u16(ranges + 2*i))
	if ro == 0 {
		return (code + delta) & 0xFFFF
	}
	// &idRangeOffset[i] + ro + 2*(code-start)
	g := uint32(s.u16(ranges + 2*i + ro + 2*int(code-start)))
	if g == 0 {
		return 0
	}
	return (g + delta) & 0xFFFF
}

// cmap2Lookup maps a 1- or 2-byte code through a format 2 subtable
// (mixed 8/16-bit encodings; codes above 0xFFFF never match).
func cmap2Lookup(s view, code uint32) uint32 {
	if code > 0xFFFF {
		return 0
	}
	var k int
	var idx uint32
	if code < 0x100 {
		k, idx = int(s.u16(6+2*int(code)))/8, code // subHeaderKeys hold index*8
		if k != 0 {
			return 0 // a lead byte of a 2-byte code
		}
	} else {
		k, idx = int(s.u16(6+2*int(code>>8)))/8, code&0xFF
		if k == 0 {
			return 0 // not a lead byte
		}
	}
	sh := 6 + 512 + 8*k
	first, count := uint32(s.u16(sh)), uint32(s.u16(sh+2))
	delta := uint32(s.u16(sh + 4))
	ro := int(s.u16(sh + 6))
	if idx < first || idx-first >= count {
		return 0
	}
	// idRangeOffset is relative to its own position.
	g := uint32(s.u16(sh + 6 + ro + 2*int(idx-first)))
	if g == 0 {
		return 0
	}
	return (g + delta) & 0xFFFF
}

// VariantKind is the result kind of a variation sequence lookup.
type VariantKind int

const (
	VariantNone    VariantKind = iota // the sequence is not in the font
	VariantDefault                    // use the nominal glyph of the base character
	VariantGlyph                      // use the returned glyph
)

// GlyphVariant looks up the Unicode variation sequence r+vs in the format
// 14 subtable.
func (f *Font) GlyphVariant(r, vs rune) (GlyphID, VariantKind) {
	b := f.cmap.uvs
	if b == nil || r < 0 || vs < 0 {
		return 0, VariantNone
	}
	n := toInt(b.u32(6))
	if max := (len(b) - 10) / 11; n < 0 || n > max {
		n = max
	}
	lo, hi := 0, n
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if rune(b.u24(10+11*m)) < vs {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo >= n || rune(b.u24(10+11*lo)) != vs {
		return 0, VariantNone
	}
	rec := 10 + 11*lo
	if d, ok := b.tail(toInt(b.u32(rec + 3))); ok && b.u32(rec+3) != 0 {
		// DefaultUVS: ranges {startUnicodeValue u24, additionalCount u8}
		cnt := toInt(d.u32(0))
		if max := (len(d) - 4) / 4; cnt < 0 || cnt > max {
			cnt = max
		}
		lo, hi := 0, cnt
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			o := 4 + 4*m
			if rune(d.u24(o))+rune(d.u8(o+3)) < r {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo < cnt && rune(d.u24(4+4*lo)) <= r {
			return 0, VariantDefault
		}
	}
	if d, ok := b.tail(toInt(b.u32(rec + 7))); ok && b.u32(rec+7) != 0 {
		// NonDefaultUVS: mappings {unicodeValue u24, glyphID u16}
		cnt := toInt(d.u32(0))
		if max := (len(d) - 4) / 5; cnt < 0 || cnt > max {
			cnt = max
		}
		lo, hi := 0, cnt
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if rune(d.u24(4+5*m)) < r {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo < cnt && rune(d.u24(4+5*lo)) == r {
			g := d.u16(4 + 5*lo + 3)
			if int(g) < f.numGlyphs {
				return GlyphID(g), VariantGlyph
			}
		}
	}
	return 0, VariantNone
}

// CmapEncoding returns the platform and encoding IDs and the format of the
// subtable used by GlyphIndex (format 0 when the font has no usable cmap).
func (f *Font) CmapEncoding() (pid, eid, format uint16) {
	return f.cmap.pid, f.cmap.eid, f.cmap.format
}

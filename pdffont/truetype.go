package pdffont

import (
	"sync"

	"browser/gfx/text/sfnt"
)

// TrueType (FontFile2) and OpenType (FontFile3 /OpenType) font programs.
// The tables are located by a tolerant directory reader (truncated tables
// are clamped, bad records skipped); glyphs are loaded by gfx/text/sfnt,
// on the original data when sfnt accepts it and on a rebuilt minimal sfnt
// (glyf/loca with fixed-up head and maxp, or the CFF table) otherwise.
// cmap, hmtx and post are read here directly, so fonts missing them or
// with tables sfnt would reject still map and measure their glyphs.

// TrueType is a parsed TrueType or OpenType font. It is immutable and safe
// for concurrent use.
type TrueType struct {
	tables    map[string]rd
	sf        *sfnt.Font
	cff       *CFF // OpenType CFF: font-level CFF data (glyph names)
	numGlyphs int
	upem      int

	hmtx        rd
	numHMetrics int

	size int // bytes of font data retained

	cmaps []cmapSub

	postOnce sync.Once
	post     []string // gid → name ("" none)
	postMap  map[string]int
}

// readTables reads the table directory of the (first) font in data.
// Records pointing outside the data are skipped and truncated tables
// clamped; the first record of a tag wins.
func readTables(data []byte) (map[string]rd, bool) {
	t, _, ok := readTablesExtent(data)
	return t, ok
}

// readTablesExtent is readTables that also returns the end of the last
// byte the directory and its tables cover.
func readTablesExtent(data []byte) (map[string]rd, int, bool) {
	d := rd(data)
	off := 0
	if len(d) >= 16 && string(d[:4]) == "ttcf" {
		off = d.u32i(12)
	}
	if !d.has(off, 12) {
		return nil, 0, false
	}
	switch d.u32(off) {
	case 0x00010000, 0x74727565 /* true */, 0x4F54544F /* OTTO */ :
	default:
		return nil, 0, false
	}
	n := min(d.u16(off+4), 512)
	tables := make(map[string]rd, n)
	end := off + 12
	for i := 0; i < n; i++ {
		r := off + 12 + 16*i
		if !d.has(r, 16) {
			break
		}
		end = max(end, r+16)
		tag := string(d[r : r+4])
		to, tn := d.u32i(r+8), d.u32i(r+12)
		if _, dup := tables[tag]; dup || to >= len(d) {
			continue
		}
		tn = min(tn, len(d)-to)
		tables[tag] = d[to : to+tn : to+tn]
		end = max(end, to+tn)
	}
	return tables, end, len(tables) > 0
}

// DataSize returns the bytes of font data the parsed font keeps.
func (f *TrueType) DataSize() int { return f.size }

// ParseTrueType parses a TrueType or OpenType font program (the first font
// of a collection). The returned font may keep a reference to data, which
// must not be modified afterwards.
func ParseTrueType(data []byte) (f *TrueType, err error) {
	defer recoverErr(&err)
	if len(data) > MaxFontSize {
		return nil, ErrTooLarge
	}
	tables, end, ok := readTablesExtent(data)
	if !ok {
		return nil, ErrFormat
	}
	if waste := len(data) - end; waste > 64<<10 && waste > len(data)/4 {
		// bytes after the last table (padding) are not kept alive by the
		// parsed font: keep a copy of what the directory covers
		data = append([]byte(nil), data[:end]...)
		if tables, _, ok = readTablesExtent(data); !ok {
			return nil, ErrFormat
		}
	}
	f = &TrueType{tables: tables, size: len(data)}

	cffData := tables["CFF "]
	var sf *sfnt.Font
	if locaConsistent(tables) {
		if s, err := sfnt.ParseIndex(data, 0); err == nil && s.OutlineFormat() != sfnt.OutlineNone {
			sf = s
		}
	}
	if sf != nil && len(cffData) > 4 && cffData[0] == 1 {
		// Font-level CFF data (charset names) for the glyphs sfnt
		// loads from the original font.
		if c, err := parseCFFTables(cffData); err == nil {
			c.sf = sf
			c.numGlyphs = min(c.numGlyphs, sf.NumGlyphs())
			f.cff = c
		}
	}
	if sf == nil {
		var c *CFF
		if len(cffData) > 0 {
			c, _ = ParseCFF(cffData)
		}
		switch {
		case c != nil:
			// Damaged sfnt wrapper: load the CFF table on its own.
			f.cff, sf = c, c.sf
		case tables["glyf"] != nil && tables["loca"] != nil:
			var rebuiltSize int
			sf, rebuiltSize, err = rebuildGlyf(tables)
			if err != nil {
				return nil, err
			}
			f.size += rebuiltSize
		default:
			if _, err := sfnt.ParseIndex(data, 0); err == sfnt.ErrUnsupported {
				return nil, ErrUnsupported
			}
			return nil, ErrFormat
		}
	}
	f.sf = sf
	f.numGlyphs = sf.NumGlyphs()
	f.upem = 1000
	if h := tables["head"]; len(h) >= 20 {
		if u := h.u16(18); u >= 16 && u <= 16384 {
			f.upem = u
		}
	}
	f.hmtx = tables["hmtx"]
	if hh := tables["hhea"]; len(hh) >= 36 {
		f.numHMetrics = hh.u16(34)
	} else {
		f.numHMetrics = len(f.hmtx) / 4
	}
	f.numHMetrics = min(f.numHMetrics, len(f.hmtx)/4, f.numGlyphs)
	f.cmaps = parseCmapTable(tables["cmap"])
	return f, nil
}

// headLocaLong returns the head table's indexToLocFormat (ok=false when
// head is missing or the value is invalid).
func headLocaLong(tables map[string]rd) (long, ok bool) {
	h := tables["head"]
	if len(h) < 54 {
		return false, false
	}
	switch h.i16(50) {
	case 0:
		return false, true
	case 1:
		return true, true
	}
	return false, false
}

// maxpGlyphs returns maxp.numGlyphs (0 if missing).
func maxpGlyphs(tables map[string]rd) int {
	if m := tables["maxp"]; len(m) >= 6 {
		return m.u16(4)
	}
	return 0
}

// locaScore scores a loca format: the number of entries (of the first
// n+1) that lie inside glyf and do not decrease. avail is the number of
// entries the table holds (capped at n+1).
func locaScore(loca rd, glyfLen, n int, long bool) (score, avail int) {
	if long {
		avail = len(loca) / 4
	} else {
		avail = len(loca) / 2
	}
	avail = min(avail, n+1)
	prev := 0
	for i := 0; i < avail; i++ {
		var v int
		if long {
			v = loca.u32i(4 * i)
		} else {
			v = 2 * loca.u16(2*i)
		}
		if v >= prev && v <= glyfLen {
			score++
		}
		prev = v
	}
	return score, avail
}

// chooseLoca picks the loca format and glyph count for a glyf font:
// head's format unless the other one fits the data better, and at most
// as many glyphs as loca describes.
func chooseLoca(tables map[string]rd) (long bool, n int) {
	loca, glyf := tables["loca"], tables["glyf"]
	n = maxpGlyphs(tables)
	headLong, headOK := headLocaLong(tables)
	if n == 0 {
		// No maxp: infer the count from the loca size.
		if headOK && headLong {
			n = len(loca)/4 - 1
		} else {
			n = len(loca)/2 - 1
		}
		n = max(0, min(n, 0xFFFF))
	}
	long = headLong
	if !headOK {
		long = len(loca) >= 4*(n+1)
	}
	s, avail := locaScore(loca, len(glyf), n, long)
	if s < n+1 {
		if s2, avail2 := locaScore(loca, len(glyf), n, !long); s2 > s {
			long, avail = !long, avail2
		}
	}
	return long, max(0, min(n, avail-1))
}

// locaConsistent reports whether a glyf font's head/maxp/loca agree (sfnt
// would load its glyphs). Fonts without glyf are always consistent.
func locaConsistent(tables map[string]rd) bool {
	if tables["glyf"] == nil || tables["loca"] == nil {
		return true
	}
	headLong, ok := headLocaLong(tables)
	if !ok {
		return false
	}
	long, n := chooseLoca(tables)
	return long == headLong && n == maxpGlyphs(tables)
}

// rebuildGlyf builds a minimal sfnt (head, hhea, maxp, loca, glyf) around
// the glyf data of a damaged font.
func rebuildGlyf(tables map[string]rd) (*sfnt.Font, int, error) {
	long, n := chooseLoca(tables)
	if n <= 0 {
		return nil, 0, ErrFormat
	}
	upem := 1000
	if h := tables["head"]; len(h) >= 20 {
		if u := h.u16(18); u >= 16 && u <= 16384 {
			upem = u
		}
	}
	entrySize := 2
	if long {
		entrySize = 4
	}
	loca := tables["loca"]
	if need := (n + 1) * entrySize; len(loca) > need {
		loca = loca[:need]
	}
	data := buildSFNT(0x00010000, []sfntTable{
		{"head", synthHead(upem, long)},
		{"hhea", synthHhea(0)},
		{"maxp", synthMaxp(n)},
		{"loca", loca},
		{"glyf", tables["glyf"]},
	})
	sf, err := sfnt.Parse(data)
	if err != nil {
		return nil, 0, ErrFormat
	}
	return sf, len(data), nil
}

// NumGlyphs returns the number of glyphs.
func (f *TrueType) NumGlyphs() int { return f.numGlyphs }

// UnitsPerEm returns head.unitsPerEm (1000 when missing or invalid).
// Glyph outlines and advances are in these units.
func (f *TrueType) UnitsPerEm() int { return f.upem }

// IsCFF reports whether the outlines are CFF charstrings (OpenType 'OTTO').
func (f *TrueType) IsCFF() bool {
	fm := f.sf.OutlineFormat()
	return fm == sfnt.OutlineCFF || fm == sfnt.OutlineCFF2
}

// CFF returns the font-level CFF data of an OpenType CFF font (charset
// names, CID mapping), or nil.
func (f *TrueType) CFF() *CFF { return f.cff }

// Advance returns the hmtx advance width of gid in font units (0 if the
// font has no usable hmtx).
func (f *TrueType) Advance(gid int) (adv float64) {
	defer func() {
		if recover() != nil {
			adv = 0
		}
	}()
	n := f.numHMetrics
	if n <= 0 || gid < 0 || gid >= f.numGlyphs {
		return 0
	}
	if gid >= n {
		gid = n - 1
	}
	return float64(f.hmtx.u16(4 * gid))
}

// Glyph returns the outline of gid in font units (y up). TrueType
// instructions are never executed. On error segs is nil.
func (f *TrueType) Glyph(gid int) (segs []sfnt.Segment, err error) {
	defer func() {
		if r := recover(); r != nil {
			segs, err = nil, errInternal
		}
	}()
	if gid < 0 || gid >= f.numGlyphs {
		return nil, ErrNotFound
	}
	b := sfntBufPool.Get().(*sfnt.Buffer)
	s, err := f.sf.LoadGlyph(b, sfnt.GlyphID(gid))
	segs = copySegs(s)
	sfntBufPool.Put(b)
	if err != nil {
		return nil, mapSfntErr(err)
	}
	return segs, nil
}

// GlyphName returns the post table name of gid (formats 1, 2 and 2.5),
// falling back to the CFF charset for OpenType CFF fonts; "" if none.
func (f *TrueType) GlyphName(gid int) (name string) {
	defer func() {
		if recover() != nil {
			name = ""
		}
	}()
	f.loadPost()
	if gid >= 0 && gid < len(f.post) && f.post[gid] != "" {
		return f.post[gid]
	}
	if f.cff != nil {
		return f.cff.GlyphName(gid)
	}
	return ""
}

// GlyphByName returns the glyph with the given post (or CFF charset) name.
// The lowest glyph index wins when names repeat.
func (f *TrueType) GlyphByName(name string) (gid int, ok bool) {
	defer func() {
		if recover() != nil {
			gid, ok = 0, false
		}
	}()
	f.loadPost()
	if g, ok := f.postMap[name]; ok {
		return g, true
	}
	if f.cff != nil {
		if g, ok := f.cff.GlyphByName(name); ok && g < f.numGlyphs {
			return g, true
		}
	}
	return 0, false
}

func (f *TrueType) loadPost() {
	f.postOnce.Do(func() {
		defer func() {
			if recover() != nil {
				f.post, f.postMap = nil, nil
			}
		}()
		f.post = parsePostNames(f.tables["post"], f.numGlyphs)
		f.postMap = make(map[string]int, len(f.post))
		for g := len(f.post) - 1; g >= 0; g-- {
			if n := f.post[g]; n != "" {
				f.postMap[n] = g
			}
		}
	})
}

// parsePostNames decodes the glyph names of a post table: format 1 (the
// standard Macintosh order), 2 (index + Pascal strings) and 2.5 (offsets
// into the standard order). Other formats have no names.
func parsePostNames(t rd, numGlyphs int) []string {
	if len(t) < 32 {
		return nil
	}
	switch t.u32(0) {
	case 0x00010000:
		n := min(numGlyphs, len(macGlyphNames))
		out := make([]string, n)
		copy(out, macGlyphNames[:n])
		return out
	case 0x00020000:
		cnt := t.u16(32)
		if !t.has(34, 2*cnt) {
			cnt = max(0, (len(t)-34)/2)
		}
		// Pascal strings after the index, read once (bounded by the
		// table size).
		var extra []string
		pos := 34 + 2*cnt
		for pos < len(t) && len(extra) < 0xFFFF {
			l := int(t[pos])
			s, ok := t.sub(pos+1, l)
			if !ok {
				break
			}
			extra = append(extra, string(s))
			pos += 1 + l
		}
		n := min(cnt, numGlyphs)
		out := make([]string, n)
		for g := 0; g < n; g++ {
			idx := t.u16(34 + 2*g)
			switch {
			case idx < len(macGlyphNames):
				out[g] = macGlyphNames[idx]
			case idx-len(macGlyphNames) < len(extra):
				out[g] = extra[idx-len(macGlyphNames)]
			}
		}
		return out
	case 0x00025000:
		n := min(numGlyphs, len(t)-34, t.u16(32))
		if n <= 0 {
			return nil
		}
		out := make([]string, n)
		for g := 0; g < n; g++ {
			idx := g + int(int8(t[34+g]))
			if idx >= 0 && idx < len(macGlyphNames) {
				out[g] = macGlyphNames[idx]
			}
		}
		return out
	}
	return nil
}

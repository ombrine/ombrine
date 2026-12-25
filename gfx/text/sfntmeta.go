package text

import (
	"encoding/binary"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf16"

	"browser/gfx/text/sfnt"
)

// This file contains a tiny, bounds-checked reader for the sfnt table
// directory and the few tables needed for font discovery and matching
// (name, OS/2, cmap coverage). It reads through an io.ReaderAt so system
// fonts can be indexed without loading whole files.

var errBadFont = errors.New("text: malformed font")

const (
	maxTables       = 256
	maxNameTable    = 1 << 20
	maxCmapTable    = 16 << 20
	maxCmapSegments = 1 << 17
)

type tableRec struct {
	off, length uint32
}

type sfntDir struct {
	r      io.ReaderAt
	size   int64
	tables map[string]tableRec
}

func readAt(r io.ReaderAt, size int64, off int64, n int) ([]byte, error) {
	if off < 0 || n < 0 || off+int64(n) > size {
		return nil, errBadFont
	}
	b := make([]byte, n)
	if _, err := r.ReadAt(b, off); err != nil && !(err == io.EOF && n == len(b)) {
		return nil, err
	}
	return b, nil
}

// numFontsInFile returns the number of fonts in a TTC, or 1.
func numFontsInFile(r io.ReaderAt, size int64) (int, error) {
	h, err := readAt(r, size, 0, 12)
	if err != nil {
		return 0, err
	}
	if string(h[:4]) == "ttcf" {
		n := int(binary.BigEndian.Uint32(h[8:12]))
		if n <= 0 || n > 512 {
			return 0, errBadFont
		}
		return n, nil
	}
	return 1, nil
}

// openDir parses the table directory of font index idx.
func openDir(r io.ReaderAt, size int64, idx int) (*sfntDir, error) {
	h, err := readAt(r, size, 0, 12)
	if err != nil {
		return nil, err
	}
	off := int64(0)
	if string(h[:4]) == "ttcf" {
		n := int(binary.BigEndian.Uint32(h[8:12]))
		if idx < 0 || idx >= n || n > 512 {
			return nil, errBadFont
		}
		ob, err := readAt(r, size, 12+4*int64(idx), 4)
		if err != nil {
			return nil, err
		}
		off = int64(binary.BigEndian.Uint32(ob))
		h, err = readAt(r, size, off, 12)
		if err != nil {
			return nil, err
		}
	}
	switch binary.BigEndian.Uint32(h[:4]) {
	case 0x00010000, 0x4F54544F /*OTTO*/, 0x74727565 /*true*/ :
	default:
		return nil, errBadFont
	}
	nt := int(binary.BigEndian.Uint16(h[4:6]))
	if nt > maxTables {
		return nil, errBadFont
	}
	recs, err := readAt(r, size, off+12, 16*nt)
	if err != nil {
		return nil, err
	}
	d := &sfntDir{r: r, size: size, tables: make(map[string]tableRec, nt)}
	for i := 0; i < nt; i++ {
		rec := recs[16*i:]
		tag := string(rec[:4])
		o := binary.BigEndian.Uint32(rec[8:12])
		l := binary.BigEndian.Uint32(rec[12:16])
		if int64(o)+int64(l) > size {
			continue
		}
		d.tables[tag] = tableRec{o, l}
	}
	return d, nil
}

func (d *sfntDir) table(tag string, max int) ([]byte, error) {
	t, ok := d.tables[tag]
	if !ok {
		return nil, nil
	}
	if int(t.length) > max {
		return nil, errBadFont
	}
	return readAt(d.r, d.size, int64(t.off), int(t.length))
}

// fontMeta is the information used to index and match a face.
type fontMeta struct {
	Family, Subfamily, FullName, PostScript string
	TypoFamily                              string
	Weight                                  int
	Width                                   int // usWidthClass 1..9
	Italic, Oblique                         bool
	// OS/2 metrics (font units); HasOS2 tells whether they are valid
	HasOS2                 bool
	UseTypo                bool
	TypoAscender, TypoDesc int16
	TypoLineGap            int16
	StrikeSize, StrikePos  int16
	XHeight, CapHeight     int16
	WinAscent, WinDescent  uint16
	UnicodeRange           [4]uint32
}

func u16(b []byte, i int) uint16 {
	if i+2 > len(b) {
		return 0
	}
	return binary.BigEndian.Uint16(b[i:])
}

func u32(b []byte, i int) uint32 {
	if i+4 > len(b) {
		return 0
	}
	return binary.BigEndian.Uint32(b[i:])
}

func readMeta(d *sfntDir) (fontMeta, error) {
	var m fontMeta
	m.Weight = 400
	m.Width = 5
	name, err := d.table("name", maxNameTable)
	if err != nil {
		return m, err
	}
	parseNames(name, &m)
	os2, err := d.table("OS/2", 4096)
	if err == nil && len(os2) >= 68 {
		m.HasOS2 = true
		w := int(u16(os2, 4))
		if w >= 1 && w <= 9 {
			w *= 100 // some fonts use 1..9
		}
		if w >= 1 && w <= 1000 {
			m.Weight = w
		}
		wc := int(u16(os2, 6))
		if wc >= 1 && wc <= 9 {
			m.Width = wc
		}
		m.StrikeSize = int16(u16(os2, 26))
		m.StrikePos = int16(u16(os2, 28))
		for i := 0; i < 4; i++ {
			m.UnicodeRange[i] = u32(os2, 42+4*i)
		}
		fs := u16(os2, 62)
		m.Italic = fs&1 != 0
		m.Oblique = fs&(1<<9) != 0
		m.UseTypo = fs&(1<<7) != 0
		if len(os2) >= 78 {
			m.TypoAscender = int16(u16(os2, 68))
			m.TypoDesc = int16(u16(os2, 70))
			m.TypoLineGap = int16(u16(os2, 72))
			m.WinAscent = u16(os2, 74)
			m.WinDescent = u16(os2, 76)
		}
		if len(os2) >= 90 && u16(os2, 0) >= 2 {
			m.XHeight = int16(u16(os2, 86))
			m.CapHeight = int16(u16(os2, 88))
		}
	}
	sub := strings.ToLower(m.Subfamily)
	if !m.HasOS2 {
		if strings.Contains(sub, "bold") {
			m.Weight = 700
		}
		if strings.Contains(sub, "italic") {
			m.Italic = true
		}
	}
	if strings.Contains(sub, "oblique") {
		m.Oblique = true
	}
	if m.TypoFamily != "" {
		m.Family = m.TypoFamily
	}
	return m, nil
}

func parseNames(b []byte, m *fontMeta) {
	if len(b) < 6 {
		return
	}
	count := int(u16(b, 2))
	strOff := int(u16(b, 4))
	type cand struct {
		score int
		val   string
	}
	best := map[uint16]cand{}
	attempts := map[uint16]int{}
	for i := 0; i < count; i++ {
		r := 6 + 12*i
		if r+12 > len(b) {
			break
		}
		pid, eid, lang, nid := u16(b, r), u16(b, r+2), u16(b, r+4), u16(b, r+6)
		l, o := int(u16(b, r+8)), int(u16(b, r+10))
		if nid != 1 && nid != 2 && nid != 4 && nid != 6 && nid != 16 && nid != 17 {
			continue
		}
		s := strOff + o
		if s < 0 || s+l > len(b) || l == 0 {
			continue
		}
		score := 0
		isUTF16 := false
		switch {
		case pid == 3 && (eid == 1 || eid == 10 || eid == 0):
			isUTF16 = true
			score = 2
			if lang == 0x409 {
				score = 4
			}
		case pid == 0:
			isUTF16 = true
			score = 3
		case pid == 1 && eid == 0:
			score = 1
			if lang == 0 {
				score = 2
			}
		default:
			continue
		}
		if c, ok := best[nid]; ok && score <= c.score {
			continue
		}
		if attempts[nid] >= 8 {
			continue
		}
		attempts[nid]++
		if l > sfnt.MaxNameLen {
			l = sfnt.MaxNameLen
			if isUTF16 {
				l &^= 1
			}
		}
		raw := b[s : s+l]
		var val string
		if isUTF16 {
			val = decodeUTF16BE(raw)
		} else {
			val = macRoman(raw)
		}
		val = strings.TrimSpace(val)
		if val == "" {
			continue
		}
		best[nid] = cand{score, val}
	}
	m.Family = best[1].val
	m.Subfamily = best[2].val
	m.FullName = best[4].val
	m.PostScript = best[6].val
	m.TypoFamily = best[16].val
	if v := best[17].val; v != "" {
		m.Subfamily = v
	}
}

func decodeUTF16BE(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.BigEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func macRoman(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		if c < 0x80 {
			r[i] = rune(c)
		} else {
			r[i] = '?'
		}
	}
	return string(r)
}

// runeRanges is a sorted list of inclusive code point ranges.
type runeRanges [][2]rune

func (rr runeRanges) contains(r rune) bool {
	i := sort.Search(len(rr), func(i int) bool { return rr[i][1] >= r })
	return i < len(rr) && rr[i][0] <= r
}

// readCoverage parses the best Unicode cmap subtable (format 12, 4, 0, 6,
// 10, 13) into code point ranges. Glyph 0 mappings are excluded.
func readCoverage(d *sfntDir) (runeRanges, error) {
	b, err := d.table("cmap", maxCmapTable)
	if err != nil || b == nil {
		return nil, err
	}
	if len(b) < 4 {
		return nil, errBadFont
	}
	n := int(u16(b, 2))
	bestOff, bestScore := -1, 0
	for i := 0; i < n && 4+8*i+8 <= len(b); i++ {
		pid, eid := u16(b, 4+8*i), u16(b, 6+8*i)
		off := int(u32(b, 8+8*i))
		if off >= len(b) {
			continue
		}
		format := u16(b, off)
		score := 0
		switch {
		case pid == 3 && eid == 10 && format == 12, pid == 0 && (eid == 4 || eid == 6) && format == 12:
			score = 5
		case pid == 3 && eid == 1 && format == 4, pid == 0 && eid <= 3 && format == 4:
			score = 4
		case pid == 3 && eid == 0: // symbol fonts map to U+F0xx
			score = 2
		case pid == 0:
			score = 3
		case pid == 1 && eid == 0 && format == 0:
			score = 1
		}
		if score > bestScore {
			bestScore, bestOff = score, off
		}
	}
	if bestOff < 0 {
		return nil, nil
	}
	return parseCmapSubtable(b[bestOff:])
}

func parseCmapSubtable(b []byte) (runeRanges, error) {
	var rr runeRanges
	add := func(lo, hi rune) {
		if lo > hi || lo < 0 || hi > 0x10FFFF {
			return
		}
		if n := len(rr); n > 0 && rr[n-1][1]+1 >= lo && rr[n-1][0] <= lo {
			if hi > rr[n-1][1] {
				rr[n-1][1] = hi
			}
			return
		}
		rr = append(rr, [2]rune{lo, hi})
	}
	switch u16(b, 0) {
	case 0:
		for i := 0; i < 256 && 6+i < len(b); i++ {
			if b[6+i] != 0 {
				add(rune(i), rune(i))
			}
		}
	case 4:
		segX2 := int(u16(b, 6))
		segs := segX2 / 2
		if segs > maxCmapSegments || 14+segX2*4+2 > len(b) {
			return nil, errBadFont
		}
		ends := 14
		starts := 16 + segX2
		deltas := starts + segX2
		ranges := deltas + segX2
		for i := 0; i < segs; i++ {
			end := rune(u16(b, ends+2*i))
			start := rune(u16(b, starts+2*i))
			delta := u16(b, deltas+2*i)
			ro := int(u16(b, ranges+2*i))
			if start > end || start == 0xFFFF {
				continue
			}
			if ro == 0 {
				// glyph = (c + delta) & 0xFFFF; exclude c mapping to 0
				z := rune((0x10000 - int(delta)) & 0xFFFF)
				if z >= start && z <= end {
					add(start, z-1)
					add(z+1, end)
				} else {
					add(start, end)
				}
				continue
			}
			// glyphIdArray lookups
			for c := start; c <= end; c++ {
				gi := ranges + 2*i + ro + 2*int(c-start)
				if gi+2 > len(b) {
					break
				}
				if u16(b, gi) != 0 {
					add(c, c)
				}
			}
		}
	case 6:
		first := rune(u16(b, 6))
		cnt := int(u16(b, 8))
		for i := 0; i < cnt && 10+2*i+2 <= len(b); i++ {
			if u16(b, 10+2*i) != 0 {
				add(first+rune(i), first+rune(i))
			}
		}
	case 12, 13:
		ng := int(u32(b, 12))
		if ng > maxCmapSegments || 16+12*ng > len(b) {
			return nil, errBadFont
		}
		for i := 0; i < ng; i++ {
			o := 16 + 12*i
			lo, hi, g := rune(u32(b, o)), rune(u32(b, o+4)), u32(b, o+8)
			if g == 0 && u16(b, 0) == 13 {
				continue
			}
			if g == 0 && lo == hi {
				continue
			}
			add(lo, hi)
		}
	case 10:
		first := rune(u32(b, 12))
		cnt := int(u32(b, 16))
		if cnt > maxCmapSegments {
			return nil, errBadFont
		}
		for i := 0; i < cnt && 20+2*i+2 <= len(b); i++ {
			if u16(b, 20+2*i) != 0 {
				add(first+rune(i), first+rune(i))
			}
		}
	}
	sort.Slice(rr, func(i, j int) bool { return rr[i][0] < rr[j][0] })
	// merge overlaps
	out := rr[:0]
	for _, r := range rr {
		if n := len(out); n > 0 && r[0] <= out[n-1][1]+1 {
			if r[1] > out[n-1][1] {
				out[n-1][1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

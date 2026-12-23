package pdf

import (
	"encoding/binary"
	"errors"
	"sort"

	"browser/gfx/text/sfnt"
)

// TrueType (glyf) subsetting. Glyph IDs are kept: unused glyphs become
// empty, and the font is cut after the highest used glyph, so the PDF can
// use glyph IDs as CIDs (Identity CIDToGIDMap). Composite glyphs pull in
// their components. Hinting tables (cvt, fpgm, prep) are kept as is.

var errSubset = errors.New("pdf: cannot subset font")

const (
	maxSubsetGlyphs  = 65535
	maxCompositeHops = 16
	maxFontProgram   = 64 << 20
)

// SubsetTrueType returns a TrueType font with only the glyphs in used
// (plus .notdef and composite components) kept.
func SubsetTrueType(f *sfnt.Font, used map[uint16]bool) ([]byte, error) {
	if f == nil || f.OutlineFormat() != sfnt.OutlineGlyf {
		return nil, errSubset
	}
	head := f.Table("head")
	hhea := f.Table("hhea")
	maxp := f.Table("maxp")
	loca := f.Table("loca")
	glyf := f.Table("glyf")
	if len(head) < 54 || len(hhea) < 36 || len(maxp) < 6 || loca == nil || glyf == nil {
		return nil, errSubset
	}
	n := f.NumGlyphs()
	if n <= 0 || n > maxSubsetGlyphs {
		return nil, errSubset
	}
	long := int16(binary.BigEndian.Uint16(head[50:])) != 0
	glyphRange := func(g int) (int, int, bool) {
		if g < 0 || g >= n {
			return 0, 0, false
		}
		var a, b int
		if long {
			if 4*g+8 > len(loca) {
				return 0, 0, false
			}
			a = int(binary.BigEndian.Uint32(loca[4*g:]))
			b = int(binary.BigEndian.Uint32(loca[4*g+4:]))
		} else {
			if 2*g+4 > len(loca) {
				return 0, 0, false
			}
			a = 2 * int(binary.BigEndian.Uint16(loca[2*g:]))
			b = 2 * int(binary.BigEndian.Uint16(loca[2*g+2:]))
		}
		if a < 0 || b < a || b > len(glyf) {
			return 0, 0, false
		}
		return a, b, true
	}
	// closure over composite components
	keep := map[int]bool{0: true}
	var queue []int
	for g := range used {
		if int(g) < n && !keep[int(g)] {
			keep[int(g)] = true
			queue = append(queue, int(g))
		}
	}
	queue = append(queue, 0)
	for hops := 0; len(queue) > 0 && hops < maxCompositeHops*len(keep)+16; hops++ {
		g := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		a, b, ok := glyphRange(g)
		if !ok || b-a < 10 {
			continue
		}
		for _, c := range components(glyf[a:b]) {
			if c < n && !keep[c] {
				keep[c] = true
				queue = append(queue, c)
			}
		}
	}
	maxG := 0
	for g := range keep {
		if g > maxG {
			maxG = g
		}
	}
	nn := maxG + 1
	// glyf + loca (long)
	newLoca := make([]byte, 4*(nn+1))
	var newGlyf []byte
	for g := 0; g < nn; g++ {
		binary.BigEndian.PutUint32(newLoca[4*g:], uint32(len(newGlyf)))
		if !keep[g] {
			continue
		}
		a, b, ok := glyphRange(g)
		if !ok || b == a {
			continue
		}
		newGlyf = append(newGlyf, glyf[a:b]...)
		for len(newGlyf)%4 != 0 {
			newGlyf = append(newGlyf, 0)
		}
		if len(newGlyf) > maxFontProgram {
			return nil, errSubset
		}
	}
	binary.BigEndian.PutUint32(newLoca[4*nn:], uint32(len(newGlyf)))
	// hmtx with every metric long
	hmtx := make([]byte, 4*nn)
	for g := 0; g < nn; g++ {
		adv, lsb, _ := f.HMetric(sfnt.GlyphID(g))
		binary.BigEndian.PutUint16(hmtx[4*g:], adv)
		binary.BigEndian.PutUint16(hmtx[4*g+2:], uint16(lsb))
	}
	nh := append([]byte(nil), hhea[:36]...)
	binary.BigEndian.PutUint16(nh[34:], uint16(nn))
	nm := append([]byte(nil), maxp...)
	binary.BigEndian.PutUint16(nm[4:], uint16(nn))
	nhd := append([]byte(nil), head[:54]...)
	binary.BigEndian.PutUint32(nhd[8:], 0) // checkSumAdjustment, set by writeSfnt
	binary.BigEndian.PutUint16(nhd[50:], 1)
	tables := map[string][]byte{
		"head": nhd, "hhea": nh, "maxp": nm, "loca": newLoca, "glyf": newGlyf, "hmtx": hmtx,
		"cmap": minimalCmap(), "post": postV3(f.Table("post")),
	}
	for _, t := range []string{"cvt ", "fpgm", "prep", "OS/2", "name"} {
		if b := f.Table(t); b != nil && len(b) < 4<<20 {
			tables[t] = b
		}
	}
	return writeSfnt(0x00010000, tables), nil
}

// components returns the glyph IDs a composite glyph references (nil for
// simple glyphs).
func components(g []byte) []int {
	if len(g) < 10 || int16(binary.BigEndian.Uint16(g)) >= 0 {
		return nil
	}
	var out []int
	p := 10
	for i := 0; i < 1024; i++ {
		if p+4 > len(g) {
			break
		}
		flags := binary.BigEndian.Uint16(g[p:])
		out = append(out, int(binary.BigEndian.Uint16(g[p+2:])))
		p += 4
		if flags&0x0001 != 0 { // ARG_1_AND_2_ARE_WORDS
			p += 4
		} else {
			p += 2
		}
		switch {
		case flags&0x0008 != 0: // WE_HAVE_A_SCALE
			p += 2
		case flags&0x0040 != 0: // X_AND_Y_SCALE
			p += 4
		case flags&0x0080 != 0: // TWO_BY_TWO
			p += 8
		}
		if flags&0x0020 == 0 { // MORE_COMPONENTS
			break
		}
	}
	return out
}

// minimalCmap is a (3,1) format 4 cmap with no mappings (the PDF selects
// glyphs by ID; some consumers want a cmap anyway).
func minimalCmap() []byte {
	b := []byte{
		0, 0, 0, 1, // version, numTables
		0, 3, 0, 1, 0, 0, 0, 12, // platform 3, encoding 1, offset 12
		// format 4, length 24, language 0, segCountX2 2, searchRange 2,
		// entrySelector 0, rangeShift 0, endCode[0xFFFF], pad,
		// startCode[0xFFFF], idDelta[1], idRangeOffset[0]
		0, 4, 0, 24, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0,
		0xFF, 0xFF, 0, 0, 0xFF, 0xFF, 0, 1, 0, 0,
	}
	return b
}

// postV3 returns a version 3 post table (no glyph names) from the
// original's header.
func postV3(orig []byte) []byte {
	b := make([]byte, 32)
	if len(orig) >= 32 {
		copy(b, orig[:32])
	}
	binary.BigEndian.PutUint32(b, 0x00030000)
	return b
}

// writeSfnt assembles an sfnt file from tables (sorted by tag), with
// checksums and head.checkSumAdjustment.
func writeSfnt(version uint32, tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	nt := len(tags)
	es := 0
	for 1<<(es+1) <= nt {
		es++
	}
	sr := (1 << es) * 16
	hdr := make([]byte, 12+16*nt)
	binary.BigEndian.PutUint32(hdr, version)
	binary.BigEndian.PutUint16(hdr[4:], uint16(nt))
	binary.BigEndian.PutUint16(hdr[6:], uint16(sr))
	binary.BigEndian.PutUint16(hdr[8:], uint16(es))
	binary.BigEndian.PutUint16(hdr[10:], uint16(nt*16-sr))
	out := hdr
	headOff := -1
	for i, t := range tags {
		data := tables[t]
		off := len(out)
		if t == "head" {
			headOff = off
		}
		rec := hdr[12+16*i:]
		copy(rec, t)
		binary.BigEndian.PutUint32(rec[4:], checksum(data))
		binary.BigEndian.PutUint32(rec[8:], uint32(off))
		binary.BigEndian.PutUint32(rec[12:], uint32(len(data)))
		out = append(out, data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		hdr = out[:12+16*nt] // out may have moved
	}
	if headOff >= 0 && headOff+12 <= len(out) {
		adj := 0xB1B0AFBA - checksum(out)
		binary.BigEndian.PutUint32(out[headOff+8:], adj)
	}
	return out
}

func checksum(b []byte) uint32 {
	var s uint32
	for len(b) >= 4 {
		s += binary.BigEndian.Uint32(b)
		b = b[4:]
	}
	if len(b) > 0 {
		var t [4]byte
		copy(t[:], b)
		s += binary.BigEndian.Uint32(t[:])
	}
	return s
}

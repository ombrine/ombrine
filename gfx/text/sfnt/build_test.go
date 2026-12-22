package sfnt

import (
	"encoding/binary"
	"sort"
)

// buildFont assembles an sfnt from raw tables (no checksums, 4-byte
// aligned), for synthetic and malformed test fonts.
func buildFont(version uint32, tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	n := len(tags)
	out := make([]byte, 12+16*n)
	binary.BigEndian.PutUint32(out, version)
	binary.BigEndian.PutUint16(out[4:], uint16(n))
	for i, t := range tags {
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		rec := out[12+16*i:]
		copy(rec, (t + "    ")[:4])
		binary.BigEndian.PutUint32(rec[8:], uint32(len(out)))
		binary.BigEndian.PutUint32(rec[12:], uint32(len(tables[t])))
		out = append(out, tables[t]...)
	}
	return out
}

func be16s(v ...int) []byte {
	b := make([]byte, 2*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint16(b[2*i:], uint16(x))
	}
	return b
}

func be32s(v ...int) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], uint32(x))
	}
	return b
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func headTable(upem int, longLoca bool) []byte {
	h := make([]byte, 54)
	binary.BigEndian.PutUint32(h, 0x00010000)
	binary.BigEndian.PutUint32(h[12:], 0x5F0F3CF5)
	binary.BigEndian.PutUint16(h[18:], uint16(upem))
	if longLoca {
		h[51] = 1
	}
	return h
}

func hheaTable(numHMetrics int) []byte {
	h := make([]byte, 36)
	binary.BigEndian.PutUint32(h, 0x00010000)
	binary.BigEndian.PutUint16(h[4:], 800)
	binary.BigEndian.PutUint16(h[6:], uint16(0xFFFF-200+1)) // -200
	binary.BigEndian.PutUint16(h[34:], uint16(numHMetrics))
	return h
}

func maxpTable(n int) []byte { return cat(be32s(0x00005000), be16s(n)) }

// glyfFont builds a TrueType font from glyph records (glyph 0 = glyphs[0]).
// cmap maps runes to glyph IDs through a format 12 subtable.
func glyfFont(glyphs [][]byte, cmap map[rune]int) []byte {
	var glyf []byte
	loca := []int{0}
	for _, g := range glyphs {
		glyf = append(glyf, g...)
		for len(glyf)%2 != 0 {
			glyf = append(glyf, 0)
		}
		loca = append(loca, len(glyf))
	}
	hmtx := []byte{}
	for i := range glyphs {
		hmtx = append(hmtx, be16s(500+i, 10)...)
	}
	tables := map[string][]byte{
		"head": headTable(1000, true),
		"hhea": hheaTable(len(glyphs)),
		"maxp": maxpTable(len(glyphs)),
		"hmtx": hmtx,
		"loca": be32s(loca...),
		"glyf": glyf,
		"cmap": cmap12(cmap),
	}
	return buildFont(0x00010000, tables)
}

func cmap12(m map[rune]int) []byte {
	keys := make([]int, 0, len(m))
	for r := range m {
		keys = append(keys, int(r))
	}
	sort.Ints(keys)
	var groups []byte
	for _, r := range keys {
		groups = append(groups, be32s(r, r, m[rune(r)])...)
	}
	sub := cat(be16s(12, 0), be32s(16+len(groups), 0, len(keys)), groups)
	return cat(be16s(0, 1), be16s(3, 10), be32s(12), sub)
}

// simpleGlyph encodes a simple glyph from contours of (x, y, on) points
// using 16-bit deltas.
func simpleGlyph(contours ...[][3]int) []byte {
	var ends []int
	n := 0
	for _, c := range contours {
		n += len(c)
		ends = append(ends, n-1)
	}
	out := be16s(len(contours), 0, 0, 0, 0)
	out = append(out, be16s(ends...)...)
	out = append(out, be16s(0)...) // no instructions
	var xs, ys []byte
	px, py := 0, 0
	for _, c := range contours {
		for _, p := range c {
			fl := byte(0)
			if p[2] != 0 {
				fl = 1
			}
			out = append(out, fl)
			xs = append(xs, be16s(p[0]-px)...)
			ys = append(ys, be16s(p[1]-py)...)
			px, py = p[0], p[1]
		}
	}
	return cat(out, xs, ys)
}

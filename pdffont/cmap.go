package pdffont

import "sort"

// Raw cmap subtable lookups by (platformID, encodingID), as PDF TrueType
// font selection needs (Annex 9.6.6.4 of ISO 32000): formats 0, 2, 4, 6,
// 10, 12 and 13. Lookups read the subtable bytes directly; format 4
// segments that are not sorted (seen in PDF subsets) fall back to a
// linear scan.

type cmapSub struct {
	pid, eid uint16
	format   int
	d        rd
	sorted   bool // format 4: endCodes ascending
}

// maxCmapRecords caps the encoding records examined.
const maxCmapRecords = 256

func parseCmapTable(t rd) []cmapSub {
	if len(t) < 4 {
		return nil
	}
	n := min(t.u16(2), (len(t)-4)/8, maxCmapRecords)
	var subs []cmapSub
	for i := 0; i < n; i++ {
		r := 4 + 8*i
		pid, eid := uint16(t.u16(r)), uint16(t.u16(r+2))
		sub, ok := t.tail(t.u32i(r + 4))
		if !ok || len(sub) < 4 {
			continue
		}
		format := sub.u16(0)
		var l int
		switch format {
		case 0, 2, 4, 6:
			l = sub.u16(2)
		case 10, 12, 13:
			l = sub.u32i(4)
		default:
			continue
		}
		if l <= 0 || l > len(sub) {
			l = len(sub) // wrong lengths are common: use what is there
		}
		cs := cmapSub{pid: pid, eid: eid, format: format, d: sub[:l:l]}
		if format == 4 {
			cs.sorted = cmap4Sorted(cs.d)
		}
		subs = append(subs, cs)
	}
	return subs
}

func cmap4Sorted(d rd) bool {
	segs := d.u16(6) / 2
	prev := -1
	for i := 0; i < segs; i++ {
		e := d.u16(14 + 2*i)
		if e < prev {
			return false
		}
		prev = e
	}
	return true
}

// HasCmap reports whether the font has a supported cmap subtable for the
// platform/encoding pair (e.g. (3,1) Windows Unicode BMP, (3,0) Windows
// Symbol, (1,0) Mac Roman, (3,10) Windows Unicode full).
func (f *TrueType) HasCmap(platformID, encodingID uint16) bool {
	for i := range f.cmaps {
		if f.cmaps[i].pid == platformID && f.cmaps[i].eid == encodingID {
			return true
		}
	}
	return false
}

// Cmaps returns the (platformID, encodingID) pairs of the supported cmap
// subtables, in table order (a new slice).
func (f *TrueType) Cmaps() [][2]uint16 {
	out := make([][2]uint16, 0, len(f.cmaps))
	for _, c := range f.cmaps {
		out = append(out, [2]uint16{c.pid, c.eid})
	}
	return out
}

// CmapLookup maps code through the first supported subtable for the
// platform/encoding pair, without any remapping: for a (3,0) symbol
// subtable the caller retries code+0xF000 itself, as PDF requires. ok is
// false when the code is unmapped or maps to glyph 0 or beyond NumGlyphs.
func (f *TrueType) CmapLookup(platformID, encodingID uint16, code uint32) (gid int, ok bool) {
	defer func() {
		if recover() != nil {
			gid, ok = 0, false
		}
	}()
	for i := range f.cmaps {
		c := &f.cmaps[i]
		if c.pid != platformID || c.eid != encodingID {
			continue
		}
		g := c.lookup(code)
		if g > 0 && g < f.numGlyphs {
			return g, true
		}
		return 0, false
	}
	return 0, false
}

func (c *cmapSub) lookup(code uint32) int {
	d := c.d
	switch c.format {
	case 0:
		if code < 256 {
			return d.u8(6 + int(code))
		}
	case 2:
		return cmap2(d, code)
	case 4:
		if code > 0xFFFF {
			return 0
		}
		return cmap4(d, int(code), c.sorted)
	case 6:
		first, n := d.u16(6), d.u16(8)
		if code >= uint32(first) && code < uint32(first+n) {
			return d.u16(10 + 2*int(code-uint32(first)))
		}
	case 10:
		first, n := d.u32(12), d.u32(16)
		if code >= first && code-first < n && code-first < 1<<24 {
			return d.u16(20 + 2*int(code-first))
		}
	case 12, 13:
		if len(d) < 16 {
			return 0
		}
		n := min(d.u32i(12), (len(d)-16)/12)
		i := sort.Search(n, func(i int) bool { return d.u32(16+12*i+4) >= code })
		if i < n {
			r := 16 + 12*i
			start, end, g := d.u32(r), d.u32(r+4), d.u32(r+8)
			if code >= start && code <= end {
				if c.format == 12 {
					g += code - start
				}
				if g <= 0xFFFF {
					return int(g)
				}
			}
		}
	}
	return 0
}

// cmap2 is the high-byte mapping through table format (CJK encodings).
func cmap2(d rd, code uint32) int {
	if code > 0xFFFF {
		return 0
	}
	hi, lo := int(code>>8), int(code&0xFF)
	k := d.u16(6+2*hi) / 8
	if hi == 0 {
		if k != 0 {
			return 0 // first byte of a two-byte code
		}
	} else if k == 0 {
		return 0
	}
	if hi == 0 {
		lo = int(code)
	}
	sh := 6 + 512 + 8*k
	first, count := d.u16(sh), d.u16(sh+2)
	delta, ro := d.i16(sh+4), d.u16(sh+6)
	if lo < first || lo >= first+count {
		return 0
	}
	g := d.u16(sh + 6 + ro + 2*(lo-first))
	if g == 0 {
		return 0
	}
	return (g + delta) & 0xFFFF
}

func cmap4(d rd, code int, sorted bool) int {
	segX2 := d.u16(6) &^ 1
	segs := segX2 / 2
	if !d.has(14, 4*segX2+2) {
		segs = max(0, (len(d)-16)/8)
		segX2 = 2 * segs
	}
	end := func(i int) int { return d.u16(14 + 2*i) }
	seg := func(i int) int {
		start := d.u16(16 + segX2 + 2*i)
		if code < start || code > end(i) {
			return -1
		}
		delta := d.u16(16 + 2*segX2 + 2*i)
		roPos := 16 + 3*segX2 + 2*i
		ro := d.u16(roPos)
		if ro == 0 {
			return (code + delta) & 0xFFFF
		}
		g := d.u16(roPos + ro + 2*(code-start))
		if g == 0 {
			return 0
		}
		return (g + delta) & 0xFFFF
	}
	if sorted {
		i := sort.Search(segs, func(i int) bool { return end(i) >= code })
		if i < segs {
			if g := seg(i); g >= 0 {
				return g
			}
		}
		return 0
	}
	for i := 0; i < segs; i++ {
		if g := seg(i); g >= 0 {
			return g
		}
	}
	return 0
}

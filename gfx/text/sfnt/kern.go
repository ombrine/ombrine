package sfnt

// Legacy 'kern' table: Microsoft version 0 and Apple version 1 headers,
// formats 0 (sorted pairs) and 2 (class arrays), horizontal subtables
// only. Cross-stream, minimum-value, vertical and variation subtables are
// ignored.

const maxKernSubtables = 64

type kernSub struct {
	format   uint8
	override bool
	data     view // from the subtable header to the end of the table
	hdr      int  // header size (MS 6, Apple 8)
	nPairs   int  // format 0
}

func parseKern(t view) []kernSub {
	if len(t) < 4 {
		return nil
	}
	var subs []kernSub
	apple := t.u16(0) == 1 && t.u16(2) == 0
	var n, pos int
	if apple {
		if len(t) < 8 {
			return nil
		}
		n, pos = toInt(t.u32(4)), 8
	} else if t.u16(0) == 0 {
		n, pos = int(t.u16(2)), 4
	} else {
		return nil
	}
	for i := 0; i < n && i < maxKernSubtables; i++ {
		st, ok := t.tail(pos)
		if !ok {
			break
		}
		var length, format int
		var horiz, override bool
		hdr := 6
		if apple {
			if len(st) < 8 {
				break
			}
			length = toInt(st.u32(0))
			cov := st.u16(4)
			format = int(cov & 0xFF)
			horiz = cov&0xE000 == 0 // not vertical, cross-stream or variation
			hdr = 8
		} else {
			if len(st) < 6 {
				break
			}
			length = int(st.u16(2))
			cov := st.u16(4)
			format = int(cov >> 8)
			horiz = cov&0x7 == 0x1 // horizontal, not minimum, not cross-stream
			override = cov&0x8 != 0
		}
		if horiz && (format == 0 || format == 2) {
			ks := kernSub{format: uint8(format), override: override, data: st, hdr: hdr}
			ok := true
			if format == 0 {
				// The 16-bit subtable length overflows for big pair lists, so
				// the pairs are bounded by the table end, not the length.
				ks.nPairs = int(st.u16(hdr))
				if max := (len(st) - hdr - 8) / 6; ks.nPairs > max {
					ks.nPairs = max
				}
				ok = ks.nPairs > 0
			} else if len(st) < hdr+8 {
				ok = false
			}
			if ok {
				subs = append(subs, ks)
			}
		}
		if !apple && format == 0 && len(st) >= hdr+2 {
			// A format 0 pair list longer than the 16-bit length: the next
			// subtable starts after the pairs.
			length = max(length, hdr+8+6*int(st.u16(hdr)))
		}
		if length < hdr {
			break
		}
		pos += length
	}
	return subs
}

// Kern returns the legacy 'kern' table adjustment (font units) between
// glyphs a and b. GPOS kerning is the shaper's job (gfx/text/ot).
func (f *Font) Kern(a, b GlyphID) int {
	total := 0
	for i := range f.kern {
		k := &f.kern[i]
		v, ok := k.lookup(a, b)
		if !ok {
			continue
		}
		if k.override {
			total = v
		} else {
			total += v
		}
	}
	return total
}

func (k *kernSub) lookup(a, b GlyphID) (int, bool) {
	d := k.data
	switch k.format {
	case 0:
		key := uint32(a)<<16 | uint32(b)
		base := k.hdr + 8
		lo, hi := 0, k.nPairs
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			kk := d.u32(base + 6*m)
			switch {
			case kk < key:
				lo = m + 1
			case kk > key:
				hi = m
			default:
				return int(d.i16(base + 6*m + 4)), true
			}
		}
	case 2:
		h := k.hdr
		left := kernClass(d, int(d.u16(h+2)), a)
		right := kernClass(d, int(d.u16(h+4)), b)
		arr := int(d.u16(h + 6))
		if left == 0 && right == 0 {
			return 0, false
		}
		// class values are byte offsets from the subtable start
		o := left + right
		if o < arr || !d.has(o, 2) {
			return 0, false
		}
		return int(d.i16(o)), true
	}
	return 0, false
}

func kernClass(d view, off int, g GlyphID) int {
	first, n := int(d.u16(off)), int(d.u16(off+2))
	i := int(g) - first
	if off == 0 || i < 0 || i >= n {
		return 0
	}
	return int(d.u16(off + 4 + 2*i))
}

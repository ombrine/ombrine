package aac

// Table-driven Huffman decoding: a root table indexed by the next
// rootBits bits, with one level of subtables for longer codes. Entries
// with length 0 mark bit patterns that are no valid code.

type vlcEntry struct {
	sym  int16
	len  int8  // code length (>0), or -subBits for a subtable pointer
	_    uint8 // padding
	next int32 // subtable offset when len < 0
}

type vlc struct {
	rootBits uint
	tab      []vlcEntry
}

type vlcCode struct {
	code uint32
	len  int
	sym  int
}

// buildVLC constructs a decoder; codes must form a prefix code with
// lengths <= 32.
func buildVLC(rootBits uint, codes []vlcCode) *vlc {
	v := &vlc{rootBits: rootBits}
	rootSize := 1 << rootBits
	v.tab = make([]vlcEntry, rootSize)
	// Subtable sizes: for every root prefix, the longest code beyond root.
	maxSub := make([]int, rootSize)
	for _, c := range codes {
		if c.len > int(rootBits) {
			prefix := c.code >> uint(c.len-int(rootBits))
			if d := c.len - int(rootBits); d > maxSub[prefix] {
				maxSub[prefix] = d
			}
		}
	}
	for p := 0; p < rootSize; p++ {
		if maxSub[p] > 0 {
			v.tab[p] = vlcEntry{len: int8(-maxSub[p]), next: int32(len(v.tab))}
			v.tab = append(v.tab, make([]vlcEntry, 1<<uint(maxSub[p]))...)
		}
	}
	for _, c := range codes {
		if c.len <= int(rootBits) {
			shift := int(rootBits) - c.len
			base := int(c.code) << uint(shift)
			for i := 0; i < 1<<uint(shift); i++ {
				v.tab[base+i] = vlcEntry{sym: int16(c.sym), len: int8(c.len)}
			}
			continue
		}
		prefix := c.code >> uint(c.len-int(rootBits))
		e := v.tab[prefix]
		subBits := int(-e.len)
		rest := c.len - int(rootBits)
		low := int(c.code & (1<<uint(rest) - 1))
		shift := subBits - rest
		base := int(e.next) + low<<uint(shift)
		for i := 0; i < 1<<uint(shift); i++ {
			v.tab[base+i] = vlcEntry{sym: int16(c.sym), len: int8(rest)}
		}
	}
	return v
}

// decode reads one symbol; ok is false for an invalid code.
func (v *vlc) decode(r *bitReader) (int, bool) {
	bits := r.peek32()
	e := v.tab[bits>>(32-v.rootBits)]
	if e.len > 0 {
		r.pos += int(e.len)
		return int(e.sym), true
	}
	if e.len == 0 {
		return 0, false
	}
	sub := uint(-e.len)
	idx := (bits << v.rootBits) >> (32 - sub)
	e2 := v.tab[int(e.next)+int(idx)]
	if e2.len <= 0 {
		return 0, false
	}
	r.pos += int(v.rootBits) + int(e2.len)
	return int(e2.sym), true
}

// codesFromLengths assigns codes in table order (each entry's code is the
// previous code plus one unit at its length), the layout of the SBR and PS
// tables. tab holds (symbol, length) pairs.
func codesFromLengths(tab []uint8, offset int) []vlcCode {
	var out []vlcCode
	var code uint64 // left aligned in 32 bits
	for i := 0; i+1 < len(tab); i += 2 {
		l := int(tab[i+1])
		out = append(out, vlcCode{code: uint32(code >> uint(32-l)), len: l, sym: int(tab[i]) + offset})
		code += 1 << uint(32-l)
	}
	return out
}

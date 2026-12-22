package sfnt

// Every byte of a font is read through these helpers. Out-of-range reads
// return zero (and report !ok or set a sticky error flag) instead of
// panicking, and sub-views are always re-based so that offsets are small
// relative values: no code in this package adds three untrusted offsets
// together or slices font data directly.

// view is a read-only window onto font data.
type view []byte

// has reports whether [off, off+n) lies inside v. It is overflow-safe for
// any int inputs.
func (v view) has(off, n int) bool {
	return off >= 0 && n >= 0 && off <= len(v) && n <= len(v)-off
}

// sub returns v[off:off+n] (capacity-limited), or ok=false.
func (v view) sub(off, n int) (view, bool) {
	if !v.has(off, n) {
		return nil, false
	}
	return v[off : off+n : off+n], true
}

// tail returns v[off:], or ok=false if off is out of range.
func (v view) tail(off int) (view, bool) {
	if off < 0 || off > len(v) {
		return nil, false
	}
	return v[off:len(v):len(v)], true
}

func (v view) u8(off int) uint8 {
	if off < 0 || off >= len(v) {
		return 0
	}
	return v[off]
}

func (v view) u16(off int) uint16 {
	if !v.has(off, 2) {
		return 0
	}
	return uint16(v[off])<<8 | uint16(v[off+1])
}

func (v view) i16(off int) int16 { return int16(v.u16(off)) }

func (v view) u24(off int) uint32 {
	if !v.has(off, 3) {
		return 0
	}
	return uint32(v[off])<<16 | uint32(v[off+1])<<8 | uint32(v[off+2])
}

func (v view) u32(off int) uint32 {
	if !v.has(off, 4) {
		return 0
	}
	return uint32(v[off])<<24 | uint32(v[off+1])<<16 | uint32(v[off+2])<<8 | uint32(v[off+3])
}

// offN reads an unsigned big-endian integer of size n (1..4 bytes).
func (v view) offN(off, n int) uint32 {
	switch n {
	case 1:
		return uint32(v.u8(off))
	case 2:
		return uint32(v.u16(off))
	case 3:
		return v.u24(off)
	case 4:
		return v.u32(off)
	}
	return 0
}

// toInt converts an untrusted 32-bit offset or count to int, mapping values
// that do not fit (32-bit platforms) to -1, which every bounds check
// rejects.
func toInt(u uint32) int {
	if uint64(u) > uint64(maxInt) {
		return -1
	}
	return int(u)
}

const maxInt = int(^uint(0) >> 1)

// cursor is a sequential reader with a sticky error flag.
type cursor struct {
	v   view
	pos int
	bad bool
}

func (c *cursor) u8() uint8 {
	if c.pos < 0 || c.pos >= len(c.v) {
		c.bad = true
		return 0
	}
	b := c.v[c.pos]
	c.pos++
	return b
}

func (c *cursor) u16() uint16 {
	if !c.v.has(c.pos, 2) {
		c.bad = true
		return 0
	}
	x := c.v.u16(c.pos)
	c.pos += 2
	return x
}

func (c *cursor) u32() uint32 {
	if !c.v.has(c.pos, 4) {
		c.bad = true
		return 0
	}
	x := c.v.u32(c.pos)
	c.pos += 4
	return x
}

func (c *cursor) skip(n int) {
	if !c.v.has(c.pos, n) {
		c.bad = true
		c.pos = len(c.v)
		return
	}
	c.pos += n
}

func (c *cursor) done() bool { return c.pos >= len(c.v) }

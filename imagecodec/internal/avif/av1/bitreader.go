package av1

// bitReader implements the spec's f(n), su(n), ns(n), le(n), leb128() and
// uvlc() descriptors (4.10, 8.1) over a byte slice. Reading past the end
// yields zero bits and sets overrun; callers check overrun where the spec
// would otherwise read garbage.
type bitReader struct {
	data    []byte
	pos     int // bit position
	overrun bool
}

func (b *bitReader) bit() int {
	i := b.pos >> 3
	if i >= len(b.data) {
		b.overrun = true
		b.pos++
		return 0
	}
	v := int(b.data[i]>>(7-uint(b.pos&7))) & 1
	b.pos++
	return v
}

// f reads n bits (n <= 32) MSB first.
func (b *bitReader) f(n int) int {
	x := 0
	for i := 0; i < n; i++ {
		x = x<<1 | b.bit()
	}
	return x
}

func (b *bitReader) flag() bool { return b.bit() != 0 }

// su reads an n-bit two's complement signed value.
func (b *bitReader) su(n int) int {
	v := b.f(n)
	signMask := 1 << uint(n-1)
	if v&signMask != 0 {
		v -= 2 * signMask
	}
	return v
}

// ns reads a non-symmetric unsigned value in [0, n).
func (b *bitReader) ns(n int) int {
	if n <= 1 {
		return 0
	}
	w := 0
	for x := n; x != 0; x >>= 1 {
		w++
	}
	m := (1 << uint(w)) - n
	v := b.f(w - 1)
	if v < m {
		return v
	}
	extra := b.bit()
	return (v << 1) - m + extra
}

// le reads n little-endian bytes.
func (b *bitReader) le(n int) int {
	t := 0
	for i := 0; i < n; i++ {
		t += b.f(8) << uint(i*8)
	}
	return t
}

// leb128 reads an unsigned LEB128 value; ok is false if it does not fit in
// 32 bits (the spec requires values < 2^32).
func (b *bitReader) leb128() (uint64, bool) {
	var v uint64
	for i := 0; i < 8; i++ {
		x := b.f(8)
		v |= uint64(x&0x7f) << uint(i*7)
		if x&0x80 == 0 {
			return v, v <= 0xffffffff
		}
	}
	return v, false
}

// uvlc reads a variable length unsigned value (at most 32 leading zeros).
func (b *bitReader) uvlc() int {
	lz := 0
	for {
		if b.overrun {
			return 0
		}
		if b.bit() != 0 {
			break
		}
		lz++
	}
	if lz >= 32 {
		return 1<<31 - 1 // only used for timing info, which is ignored
	}
	return b.f(lz) + (1 << uint(lz)) - 1
}

func (b *bitReader) byteAlign() {
	b.pos = (b.pos + 7) &^ 7
}

// bytePos returns the current position in bytes (rounded down).
func (b *bitReader) bytePos() int { return b.pos >> 3 }

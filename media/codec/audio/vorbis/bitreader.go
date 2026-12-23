package vorbis

// bitReader reads a Vorbis packet LSB-first (Vorbis I spec, section 2).
// Reading past the end of the packet sets eop and yields zero bits; the
// caller decides whether that is an error (headers) or a nominal end of
// decode (audio packets).
type bitReader struct {
	data []byte
	pos  int    // next byte of data to load into bits
	bits uint64 // buffered bits, next bit in bit 0
	n    uint   // number of valid bits in bits
	eop  bool
}

func (b *bitReader) init(p []byte) {
	*b = bitReader{data: p}
}

func (b *bitReader) refill() {
	for b.n <= 56 && b.pos < len(b.data) {
		b.bits |= uint64(b.data[b.pos]) << b.n
		b.pos++
		b.n += 8
	}
}

// read returns the next n bits (n <= 32).
func (b *bitReader) read(n uint) uint32 {
	if n == 0 {
		return 0
	}
	if b.n < n {
		b.refill()
		if b.n < n {
			b.eop = true
			b.bits, b.n = 0, 0
			b.pos = len(b.data)
			return 0
		}
	}
	v := uint32(b.bits & (1<<n - 1))
	b.bits >>= n
	b.n -= n
	return v
}

func (b *bitReader) readBool() bool { return b.read(1) == 1 }

// peek returns the next n bits (n <= 32) without consuming them; missing
// bits past the end of the packet read as zero.
func (b *bitReader) peek(n uint) uint32 {
	if b.n < n {
		b.refill()
	}
	return uint32(b.bits & (1<<n - 1))
}

// skip consumes n bits previously examined with peek; it sets eop when the
// packet does not hold them.
func (b *bitReader) skip(n uint) {
	if b.n < n {
		b.refill()
		if b.n < n {
			b.eop = true
			b.bits, b.n = 0, 0
			b.pos = len(b.data)
			return
		}
	}
	b.bits >>= n
	b.n -= n
}

// bitsLeft returns the number of unread bits.
func (b *bitReader) bitsLeft() int {
	return int(b.n) + 8*(len(b.data)-b.pos)
}

// ilog is the Vorbis ilog function: the position of the highest set bit,
// counting from 1 (ilog(0) = 0).
func ilog(x int) uint {
	n := uint(0)
	for x > 0 {
		n++
		x >>= 1
	}
	return n
}

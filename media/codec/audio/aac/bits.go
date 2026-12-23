package aac

import "encoding/binary"

// bitReader reads MSB-first bit fields. Reads past the end return zero
// bits and set the position beyond n; callers check overrun() at element
// boundaries and inside every loop whose trip count comes from the
// bitstream, so truncated input can never loop forever.
type bitReader struct {
	b   []byte
	pos int // bit position
	n   int // total bits
}

func newBitReader(b []byte) bitReader {
	return bitReader{b: b, n: len(b) * 8}
}

func (r *bitReader) reset(b []byte) {
	r.b = b
	r.pos = 0
	r.n = len(b) * 8
}

// peek32 returns the next 32 bits (zero padded past the end).
func (r *bitReader) peek32() uint32 {
	byteOff := r.pos >> 3
	if byteOff+8 <= len(r.b) {
		v := binary.BigEndian.Uint64(r.b[byteOff:])
		return uint32(v << uint(r.pos&7) >> 32)
	}
	var v uint64
	for i := 0; i < 8; i++ {
		v <<= 8
		if byteOff+i < len(r.b) && byteOff+i >= 0 {
			v |= uint64(r.b[byteOff+i])
		}
	}
	return uint32(v << uint(r.pos&7) >> 32)
}

// peek returns the next n bits (1 <= n <= 32) without consuming them.
func (r *bitReader) peek(n uint) uint32 {
	return r.peek32() >> (32 - n)
}

func (r *bitReader) skip(n int) { r.pos += n }

// read returns the next n bits, 0 <= n <= 32.
func (r *bitReader) read(n uint) uint32 {
	if n == 0 {
		return 0
	}
	v := r.peek32() >> (32 - n)
	r.pos += int(n)
	return v
}

func (r *bitReader) readInt(n uint) int { return int(r.read(n)) }

func (r *bitReader) bit() bool {
	if r.pos >= r.n {
		r.pos++
		return false
	}
	v := r.b[r.pos>>3]>>(7-uint(r.pos&7))&1 != 0
	r.pos++
	return v
}

func (r *bitReader) flag() int {
	if r.bit() {
		return 1
	}
	return 0
}

// left returns the number of unread bits (negative after an overrun).
func (r *bitReader) left() int { return r.n - r.pos }

func (r *bitReader) overrun() bool { return r.pos > r.n }

// byteAlign advances to the next byte boundary relative to base (a bit
// position).
func (r *bitReader) byteAlign(base int) {
	if d := (r.pos - base) & 7; d != 0 {
		r.pos += 8 - d
	}
}

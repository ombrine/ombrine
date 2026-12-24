// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

import (
	"encoding/binary"
	"math/bits"
)

// boolDecoder is the RFC 6386 section 7 boolean entropy decoder with
// libvpx's (dboolhuff) semantics: the value window is 64 bits wide and,
// once the data is exhausted, zeros are shifted in. Reading past the end
// is never an error by itself (libvpx keeps decoding and only flags the
// frame as corrupt); overrun reports it.
type boolDecoder struct {
	data  []byte
	pos   int
	value uint64 // bits left-aligned
	count int    // valid bits in value below the top 8 (libvpx count)
	rng   uint32 // range, 128..255 between reads
}

// lotsOfBits marks the end of the data (libvpx VP8_LOTS_OF_BITS).
const lotsOfBits = 0x40000000

func (b *boolDecoder) init(data []byte) {
	b.data = data
	b.pos = 0
	b.value = 0
	b.count = -8
	b.rng = 255
	b.fill()
}

// fill loads bytes into value until at least 8 bits beyond the top byte
// are available or the data ends.
func (b *boolDecoder) fill() {
	shift := 48 - b.count
	if b.pos+8 <= len(b.data) {
		n := shift>>3 + 1
		v := binary.BigEndian.Uint64(b.data[b.pos:])
		b.value |= (v >> uint(64-8*n)) << uint(shift+8-8*n)
		b.pos += n
		b.count += 8 * n
		return
	}
	for shift >= 0 {
		if b.pos >= len(b.data) {
			b.count += lotsOfBits
			return
		}
		b.value |= uint64(b.data[b.pos]) << uint(shift)
		b.pos++
		b.count += 8
		shift -= 8
	}
}

// readBool decodes one bool whose probability of being 0 is prob/256.
func (b *boolDecoder) readBool(prob uint8) bool {
	split := 1 + (((b.rng - 1) * uint32(prob)) >> 8)
	if b.count < 0 {
		b.fill()
	}
	bigsplit := uint64(split) << 56
	bit := false
	if b.value >= bigsplit {
		b.rng -= split
		b.value -= bigsplit
		bit = true
	} else {
		b.rng = split
	}
	shift := bits.LeadingZeros8(uint8(b.rng))
	b.rng <<= uint(shift)
	b.value <<= uint(shift)
	b.count -= shift
	return bit
}

// readBit decodes a bool with probability 1/2 as 0 or 1.
func (b *boolDecoder) readBit() int {
	if b.readBool(128) {
		return 1
	}
	return 0
}

// read returns 0/1 for a bool with the given probability.
func (b *boolDecoder) read(prob uint8) int {
	if b.readBool(prob) {
		return 1
	}
	return 0
}

// readLiteral reads an n-bit unsigned value, most significant bit first.
func (b *boolDecoder) readLiteral(n int) int {
	v := 0
	for i := 0; i < n; i++ {
		v = v<<1 | b.readBit()
	}
	return v
}

// readSigned reads a magnitude of n bits followed by a sign bit.
func (b *boolDecoder) readSigned(n int) int {
	v := b.readLiteral(n)
	if b.readBit() != 0 {
		return -v
	}
	return v
}

// readOptionalSigned reads a flag and, when set, a signed n-bit value.
func (b *boolDecoder) readOptionalSigned(n int) int {
	if b.readBit() == 0 {
		return 0
	}
	return b.readSigned(n)
}

// overrun reports whether bits beyond the end of the data were consumed
// (libvpx vp8dx_bool_error).
func (b *boolDecoder) overrun() bool {
	return b.count > 64 && b.count < lotsOfBits
}

// readTree decodes a value with a libvpx-style tree (pairs of entries;
// a value <= 0 is a leaf holding -value) and node probabilities.
func (b *boolDecoder) readTree(tree []int8, probs []uint8) int {
	i := 0
	for {
		i = int(tree[i+b.read(probs[i>>1])])
		if i <= 0 {
			return -i
		}
	}
}

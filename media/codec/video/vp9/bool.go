// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import (
	"encoding/binary"
	"math/bits"
)

// lotsOfBits marks the end of the data in boolDecoder.count (libvpx
// LOTS_OF_BITS): once the buffer is exhausted the decoder keeps returning
// zero bits and hasError reports reads past the end.
const lotsOfBits = 0x40000000

// boolDecoder is the VP9 arithmetic decoder (spec 9.2, libvpx vpx_reader)
// with a 64-bit window.
type boolDecoder struct {
	value uint64
	count int // bits buffered in value beyond the top byte, minus 8
	rng   uint32
	buf   []byte
	pos   int
}

// init starts decoding data and reads the marker bit, which must be 0.
func (b *boolDecoder) init(data []byte) bool {
	b.buf = data
	b.pos = 0
	b.value = 0
	b.count = -8
	b.rng = 255
	b.fill()
	return b.read(128) == 0
}

func (b *boolDecoder) fill() {
	shift := 64 - 8 - (b.count + 8)
	left := len(b.buf) - b.pos
	if left > 8 {
		nbits := (shift &^ 7) + 8
		nv := binary.BigEndian.Uint64(b.buf[b.pos:]) >> uint(64-nbits)
		b.count += nbits
		b.pos += nbits >> 3
		b.value |= nv << uint(shift&7)
		return
	}
	bitsLeft := left * 8
	bitsOver := shift + 8 - bitsLeft
	loopEnd := 0
	if bitsOver >= 0 {
		b.count += lotsOfBits
		loopEnd = bitsOver
	}
	if bitsOver < 0 || bitsLeft > 0 {
		for shift >= loopEnd && b.pos < len(b.buf) {
			b.count += 8
			b.value |= uint64(b.buf[b.pos]) << uint(shift)
			b.pos++
			shift -= 8
		}
	}
}

// read decodes one bool with probability prob/256 of being 0.
func (b *boolDecoder) read(prob int) int {
	split := (b.rng*uint32(prob) + uint32(256-prob)) >> 8
	if b.count < 0 {
		b.fill()
	}
	bigsplit := uint64(split) << 56
	bit := 0
	if b.value >= bigsplit {
		b.rng -= split
		b.value -= bigsplit
		bit = 1
	} else {
		b.rng = split
	}
	shift := bits.LeadingZeros32(b.rng) - 24
	b.rng <<= uint(shift)
	b.value <<= uint(shift)
	b.count -= shift
	return bit
}

func (b *boolDecoder) readBit() int { return b.read(128) }

func (b *boolDecoder) readLiteral(n int) int {
	v := 0
	for i := n - 1; i >= 0; i-- {
		v |= b.read(128) << uint(i)
	}
	return v
}

// readTree decodes a symbol with a libvpx-layout tree.
func (b *boolDecoder) readTree(tree []int8, probs []uint8) int {
	i := 0
	for {
		i = int(tree[i+b.read(int(probs[i>>1]))])
		if i <= 0 {
			return -i
		}
	}
}

// hasError reports whether more bits were consumed than the buffer holds
// (libvpx vpx_reader_has_error).
func (b *boolDecoder) hasError() bool {
	return b.count > 64 && b.count < lotsOfBits
}

// bitReader reads the uncompressed header MSB first.
type bitReader struct {
	data []byte
	pos  int // bit position
	err  bool
}

func (r *bitReader) bit() int {
	p := r.pos >> 3
	if p >= len(r.data) {
		r.err = true
		return 0
	}
	v := int(r.data[p]>>(7-uint(r.pos&7))) & 1
	r.pos++
	return v
}

func (r *bitReader) literal(n int) int {
	v := 0
	for i := n - 1; i >= 0; i-- {
		v |= r.bit() << uint(i)
	}
	return v
}

func (r *bitReader) signedLiteral(n int) int {
	v := r.literal(n)
	if r.bit() != 0 {
		return -v
	}
	return v
}

func (r *bitReader) bytesRead() int { return (r.pos + 7) >> 3 }

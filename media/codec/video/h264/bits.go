package h264

import "errors"

var errOverread = errors.New("h264: read past the end of a NAL unit")

// bitReader reads RBSP bits directly from an EBSP (escaped) NAL payload,
// skipping emulation_prevention_three_byte (0x03 after two zero bytes) on
// the fly, so no unescaped copy is needed.
type bitReader struct {
	b     []byte // EBSP bytes
	pos   int    // next byte of b to load
	zeros int    // consecutive zero bytes loaded (for emulation prevention)
	cur   uint32 // current byte being consumed (low 8 bits)
	left  uint   // bits left in cur
	epb   int    // emulation prevention bytes skipped so far
	bits  int    // RBSP bits consumed
	err   error
}

func newBitReader(b []byte) *bitReader { return &bitReader{b: b} }

func (r *bitReader) load() bool {
	for r.pos < len(r.b) {
		c := r.b[r.pos]
		r.pos++
		if r.zeros >= 2 && c == 3 {
			r.zeros = 0
			r.epb++
			continue
		}
		if c == 0 {
			r.zeros++
		} else {
			r.zeros = 0
		}
		r.cur = uint32(c)
		r.left = 8
		return true
	}
	return false
}

func (r *bitReader) u1() uint32 {
	if r.left == 0 && !r.load() {
		if r.err == nil {
			r.err = errOverread
		}
		return 0
	}
	r.left--
	r.bits++
	return (r.cur >> r.left) & 1
}

func (r *bitReader) flag() bool { return r.u1() == 1 }

// u reads n <= 32 bits.
func (r *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<1 | r.u1()
		if r.err != nil {
			return 0
		}
	}
	return v
}

// ue reads an unsigned Exp-Golomb code (values up to 2^32-2).
func (r *bitReader) ue() uint32 {
	lz := 0
	for r.u1() == 0 {
		if r.err != nil {
			return 0
		}
		lz++
		if lz > 31 {
			r.err = errors.New("h264: Exp-Golomb code too long")
			return 0
		}
	}
	if lz == 0 {
		return 0
	}
	return (1<<lz - 1) + r.u(lz)
}

// se reads a signed Exp-Golomb code.
func (r *bitReader) se() int32 {
	k := r.ue()
	if k&1 == 1 {
		return int32((k + 1) >> 1)
	}
	return -int32(k >> 1)
}

// rawBitPos is the position in the escaped payload (emulation prevention
// bytes counted), in bits.
func (r *bitReader) rawBitPos() int { return r.pos*8 - int(r.left) }

// moreRBSPData implements more_rbsp_data(): true when bits other than the
// rbsp_trailing_bits remain. stop is the raw bit position of the stop bit
// (see stopBit).
func (r *bitReader) moreRBSPData(stop int) bool {
	return r.err == nil && r.rawBitPos() < stop
}

// stopBit returns the raw bit position of the rbsp_stop_one_bit in an EBSP
// payload: the last set bit, ignoring trailing zero bytes (cabac_zero_words)
// and an emulation prevention byte that protects them. -1 when there is
// none.
func stopBit(b []byte) int {
	i := len(b) - 1
	for i >= 0 {
		c := b[i]
		if c == 0 {
			i--
			continue
		}
		if c == 3 && i >= 2 && b[i-1] == 0 && b[i-2] == 0 {
			i--
			continue
		}
		bit := 0
		for c&1 == 0 {
			c >>= 1
			bit++
		}
		return i*8 + 7 - bit
	}
	return -1
}

package h264syntax

import "math/bits"

// errTruncated is the error of a read past the end of the data.
var errTruncated = corruptf("bitstream truncated")

// BitReader reads H.264 syntax elements MSB first. It can read either an
// RBSP (emulation prevention already removed) or an escaped NAL unit, in
// which case every 0x03 byte following two zero bytes is skipped on the
// fly and counted. Errors are sticky: after the first error every read
// returns 0 and Err returns that error. Nothing panics.
type BitReader struct {
	buf     []byte
	pos     int  // index of the next byte to load
	cur     byte // current byte
	left    uint // bits left in cur
	escaped bool
	zeros   int // consecutive zero bytes loaded (escaped mode)
	epb     int // emulation prevention bytes skipped
	nbits   int // RBSP bits consumed
	err     error
}

// NewBitReader returns a reader over an RBSP.
func NewBitReader(rbsp []byte) *BitReader {
	return &BitReader{buf: rbsp}
}

// NewEscapedBitReader returns a reader over an escaped NAL unit payload
// (the bytes between start codes), removing emulation prevention bytes as
// it goes.
func NewEscapedBitReader(nal []byte) *BitReader {
	return &BitReader{buf: nal, escaped: true}
}

func (r *BitReader) reset(b []byte, escaped bool) {
	*r = BitReader{buf: b, escaped: escaped}
}

// Err returns the first error encountered, or nil.
func (r *BitReader) Err() error { return r.err }

// BitPos returns the number of RBSP bits consumed so far.
func (r *BitReader) BitPos() int { return r.nbits }

// EPBCount returns the number of emulation prevention bytes skipped so
// far (escaped mode only).
func (r *BitReader) EPBCount() int { return r.epb }

func (r *BitReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func (r *BitReader) load() bool {
	if r.pos >= len(r.buf) {
		r.fail(errTruncated)
		return false
	}
	b := r.buf[r.pos]
	r.pos++
	if r.escaped {
		if r.zeros >= 2 && b == 3 {
			r.epb++
			r.zeros = 0
			if r.pos >= len(r.buf) {
				r.fail(errTruncated)
				return false
			}
			b = r.buf[r.pos]
			r.pos++
		}
		if b == 0 {
			r.zeros++
		} else {
			r.zeros = 0
		}
	}
	r.cur = b
	r.left = 8
	return true
}

// U reads n bits (0 <= n <= 32) as an unsigned value: u(n).
func (r *BitReader) U(n int) uint32 {
	if r.err != nil {
		return 0
	}
	if n < 0 || n > 32 {
		r.fail(corruptf("u(%d) out of range", n))
		return 0
	}
	var v uint64
	for n > 0 {
		if r.left == 0 && !r.load() {
			return 0
		}
		take := uint(n)
		if take > r.left {
			take = r.left
		}
		shift := r.left - take
		v = v<<take | uint64((r.cur>>shift)&byte(1<<take-1))
		r.left -= take
		n -= int(take)
		r.nbits += int(take)
	}
	return uint32(v)
}

// Flag reads one bit as a boolean.
func (r *BitReader) Flag() bool { return r.U(1) != 0 }

// Skip skips n bits.
func (r *BitReader) Skip(n int) {
	for n > 32 && r.err == nil {
		r.U(32)
		n -= 32
	}
	r.U(n)
}

// UE reads an Exp-Golomb coded unsigned value: ue(v). More than 32
// leading zero bits, or a value above 2^32-1, is an error.
func (r *BitReader) UE() uint32 {
	if r.err != nil {
		return 0
	}
	lz := 0
	for {
		if r.left == 0 && !r.load() {
			return 0
		}
		// Count leading zeros in the remaining bits of cur.
		rem := r.cur & byte(1<<r.left-1)
		if rem == 0 {
			lz += int(r.left)
			r.nbits += int(r.left)
			r.left = 0
			if lz > 32 {
				r.fail(corruptf("ue(v) with more than 32 leading zeros"))
				return 0
			}
			continue
		}
		z := bits.LeadingZeros8(rem) - int(8-r.left)
		lz += z
		r.left -= uint(z) + 1 // also consume the 1 bit
		r.nbits += z + 1
		break
	}
	if lz > 32 {
		r.fail(corruptf("ue(v) with more than 32 leading zeros"))
		return 0
	}
	suffix := uint64(r.U(lz))
	if r.err != nil {
		return 0
	}
	v := uint64(1)<<uint(lz) - 1 + suffix
	if v > 0xFFFFFFFF {
		r.fail(corruptf("ue(v) overflow"))
		return 0
	}
	return uint32(v)
}

// SE reads an Exp-Golomb coded signed value: se(v). Values outside the
// int32 range are an error.
func (r *BitReader) SE() int32 {
	k := uint64(r.UE())
	if r.err != nil {
		return 0
	}
	if k&1 == 1 {
		v := (k + 1) / 2
		if v > 1<<31-1 {
			r.fail(corruptf("se(v) overflow"))
			return 0
		}
		return int32(v)
	}
	return -int32(k / 2)
}

// ueMax reads ue(v) and checks it against an inclusive maximum.
func (r *BitReader) ueMax(max uint32, what string) int {
	v := r.UE()
	if r.err != nil {
		return 0
	}
	if v > max {
		r.fail(corruptf("%s = %d out of range (max %d)", what, v, max))
		return 0
	}
	return int(v)
}

// seRange reads se(v) and checks it against an inclusive range.
func (r *BitReader) seRange(min, max int32, what string) int {
	v := r.SE()
	if r.err != nil {
		return 0
	}
	if v < min || v > max {
		r.fail(corruptf("%s = %d out of range [%d, %d]", what, v, min, max))
		return 0
	}
	return int(v)
}

// ByteAligned reports whether the reader is at a byte boundary.
func (r *BitReader) ByteAligned() bool { return r.left == 0 }

// MoreRBSPData implements more_rbsp_data() for a reader over an RBSP:
// true if there is more data before the rbsp_stop_one_bit. For an escaped
// reader it is computed on the escaped bytes, which is equivalent except
// for a trailing cabac_zero_word, which never follows the syntax this
// package reads with it.
func (r *BitReader) MoreRBSPData() bool {
	if r.err != nil {
		return false
	}
	// Find the last non-zero byte.
	last := len(r.buf) - 1
	for last >= 0 && r.buf[last] == 0 {
		last--
	}
	if last < 0 {
		return false
	}
	// Bit index (from the start of buf) of the stop bit.
	stop := last*8 + 7 - bits.TrailingZeros8(r.buf[last])
	// Position of the next unread bit in buf.
	next := r.pos*8 - int(r.left)
	return next < stop
}

// BitWriter writes H.264 syntax elements MSB first into an RBSP.
type BitWriter struct {
	buf  []byte
	cur  byte
	used uint // bits used in cur
}

// Bytes returns the bytes written so far; a partial final byte is padded
// with zero bits (call TrailingBits first for a proper RBSP).
func (w *BitWriter) Bytes() []byte {
	if w.used > 0 {
		return append(w.buf[:len(w.buf):len(w.buf)], w.cur<<(8-w.used))
	}
	return w.buf
}

// BitLen returns the number of bits written.
func (w *BitWriter) BitLen() int { return len(w.buf)*8 + int(w.used) }

// Reset empties the writer, keeping its buffer.
func (w *BitWriter) Reset() { w.buf, w.cur, w.used = w.buf[:0], 0, 0 }

// U writes the low n bits of v (0 <= n <= 32).
func (w *BitWriter) U(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		w.cur = w.cur<<1 | byte(v>>uint(i)&1)
		w.used++
		if w.used == 8 {
			w.buf = append(w.buf, w.cur)
			w.cur, w.used = 0, 0
		}
	}
}

// Flag writes one bit.
func (w *BitWriter) Flag(b bool) {
	if b {
		w.U(1, 1)
	} else {
		w.U(1, 0)
	}
}

// UE writes v as ue(v).
func (w *BitWriter) UE(v uint32) {
	x := uint64(v) + 1
	n := 64 - bits.LeadingZeros64(x) // bits in x
	if n > 32 {
		// Only v = 2^32-1 needs 33 bits of x: 32 zeros, then 1 and 32 zero bits.
		w.U(32, 0)
		w.U(1, 1)
		w.U(32, 0)
		return
	}
	w.U(n-1, 0)
	w.U(n, uint32(x))
}

// SE writes v as se(v).
func (w *BitWriter) SE(v int32) {
	if v > 0 {
		w.UE(uint32(2*int64(v) - 1))
	} else {
		w.UE(uint32(-2 * int64(v)))
	}
}

// TrailingBits writes rbsp_trailing_bits(): a one bit and zero bits up to
// the next byte boundary.
func (w *BitWriter) TrailingBits() {
	w.U(1, 1)
	for w.used != 0 {
		w.U(1, 0)
	}
}

// AlignZero pads with zero bits up to the next byte boundary.
func (w *BitWriter) AlignZero() {
	for w.used != 0 {
		w.U(1, 0)
	}
}

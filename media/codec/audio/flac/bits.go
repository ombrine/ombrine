package flac

import (
	"encoding/binary"
	"math/bits"
)

// bitReader reads MSB-first bits from a byte slice. Reads past the end
// yield zero bits; callers check overrun() before trusting the result.
//
// cache holds the next bits left-aligned; the n top bits are accounted
// for (pos points past them). Bits below those n may already hold the
// following stream bits (the fast refill loads 8 bytes at a time), which
// is harmless because a later refill ORs in the same values.
type bitReader struct {
	data  []byte
	pos   int // next byte to load
	cache uint64
	n     uint
}

func (r *bitReader) init(b []byte) {
	*r = bitReader{data: b}
}

func (r *bitReader) refill() {
	if r.pos+8 <= len(r.data) {
		v := binary.BigEndian.Uint64(r.data[r.pos:])
		r.cache |= v >> r.n
		adv := (63 - r.n) >> 3
		r.pos += int(adv)
		r.n += adv << 3
		return
	}
	for r.n <= 56 {
		var b byte
		if r.pos < len(r.data) {
			b = r.data[r.pos]
		}
		r.pos++
		r.cache |= uint64(b) << (56 - r.n)
		r.n += 8
	}
}

// consumed returns the number of bits read so far.
func (r *bitReader) consumed() int { return r.pos*8 - int(r.n) }

// overrun reports whether more bits were read than the data holds.
func (r *bitReader) overrun() bool { return r.consumed() > len(r.data)*8 }

// read returns the next k bits (k <= 32).
func (r *bitReader) read(k uint) uint32 {
	if k == 0 {
		return 0
	}
	if r.n < k {
		r.refill()
	}
	v := uint32(r.cache >> (64 - k))
	r.cache <<= k
	r.n -= k
	return v
}

// read64 returns the next k bits (k <= 64).
func (r *bitReader) read64(k uint) uint64 {
	if k <= 32 {
		return uint64(r.read(k))
	}
	hi := uint64(r.read(k - 32))
	return hi<<32 | uint64(r.read(32))
}

// signed returns the next k bits as a two's complement value (k <= 64).
func (r *bitReader) signed(k uint) int64 {
	if k == 0 {
		return 0
	}
	v := r.read64(k)
	return int64(v<<(64-k)) >> (64 - k)
}

// unary counts zero bits up to and including the next one bit. ok is
// false when the end of data is passed.
func (r *bitReader) unary() (q uint64, ok bool) {
	for {
		if r.n < 32 {
			r.refill()
		}
		if r.cache != 0 {
			z := uint(bits.LeadingZeros64(r.cache))
			if z < r.n {
				r.cache <<= z + 1
				r.n -= z + 1
				return q + uint64(z), true
			}
		}
		q += uint64(r.n)
		r.cache = 0
		r.n = 0
		if r.pos > len(r.data) {
			return 0, false
		}
	}
}

// alignByte skips to the next byte boundary.
func (r *bitReader) alignByte() {
	k := r.n & 7
	r.cache <<= k
	r.n -= k
}

// readRice decodes len(dst) Rice-coded residuals with parameter k.
func (r *bitReader) readRice(dst []int64, k uint) bool {
	for i := range dst {
		// Fast path: quotient and remainder within the cache.
		if r.n < 40 {
			r.refill()
		}
		var q uint64
		z := uint(bits.LeadingZeros64(r.cache))
		if r.cache != 0 && z+1+k <= r.n {
			r.cache <<= z + 1
			r.n -= z + 1
			q = uint64(z)
		} else {
			var ok bool
			if q, ok = r.unary(); !ok {
				return false
			}
		}
		u := q<<k | uint64(r.read(k))
		dst[i] = int64(u>>1) ^ -int64(u&1)
	}
	return !r.overrun()
}

var crc8Table [256]uint8
var crc16Table [256]uint16

func init() {
	for i := range 256 {
		c := uint8(i)
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
		crc8Table[i] = c
		w := uint16(i) << 8
		for range 8 {
			if w&0x8000 != 0 {
				w = w<<1 ^ 0x8005
			} else {
				w <<= 1
			}
		}
		crc16Table[i] = w
	}
}

// CRC8 is the FLAC frame header CRC (polynomial 0x07, init 0).
func CRC8(b []byte) uint8 {
	var c uint8
	for _, v := range b {
		c = crc8Table[c^v]
	}
	return c
}

// CRC16 is the FLAC frame CRC (polynomial 0x8005, init 0).
func CRC16(b []byte) uint16 { return UpdateCRC16(0, b) }

// UpdateCRC16 continues a CRC16 over more bytes.
func UpdateCRC16(c uint16, b []byte) uint16 {
	for _, v := range b {
		c = c<<8 ^ crc16Table[byte(c>>8)^v]
	}
	return c
}

package av1

import (
	"math/bits"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// symbolDecoder is the spec's symbol decoder (8.2) in the equivalent
// windowed formulation used by libaom/dav1d: dif holds the inverted
// SymbolValue left-aligned in a 64-bit window, so bits are refilled a byte
// at a time instead of bit by bit. Reading past the end of the tile data
// behaves like the spec's zero padding.
type symbolDecoder struct {
	buf           []byte
	pos           int
	dif           uint64
	rng           uint32
	cnt           int
	disableUpdate bool
	// consumed counts the renormalization shifts: the spec's
	// SymbolMaxBits is 8*len(buf) - 15 - consumed.
	consumed int
}

const ecWindow = 64

func (s *symbolDecoder) init(data []byte, disableUpdate bool) {
	s.buf = data
	s.pos = 0
	s.dif = (1 << (ecWindow - 1)) - 1
	s.rng = 0x8000
	s.cnt = -15
	s.consumed = 0
	s.disableUpdate = disableUpdate
	s.refill()
}

func (s *symbolDecoder) refill() {
	sh := ecWindow - 9 - (s.cnt + 15)
	for ; sh >= 0 && s.pos < len(s.buf); sh -= 8 {
		s.dif ^= uint64(s.buf[s.pos]) << uint(sh)
		s.pos++
		s.cnt += 8
	}
	if s.pos >= len(s.buf) {
		// No more data: the window is padded with ones (zero bits of the
		// inverted value); stop refilling.
		s.cnt = 0x4000
	}
}

func (s *symbolDecoder) normalize(rng uint32) {
	d := 16 - bits.Len32(rng)
	s.cnt -= d
	s.consumed += d
	s.dif = ((s.dif + 1) << uint(d)) - 1
	s.rng = rng << uint(d)
	if s.cnt < 0 {
		s.refill()
	}
}

// symbol implements read_symbol(cdf) (8.2.6) for a spec-format CDF array of
// length N+1 (ascending values ending in 32768, then the adaptation
// counter), including the adaptation step.
func (s *symbolDecoder) symbol(cdf []uint16) int {
	n := len(cdf) - 1
	if n < 2 {
		return 0
	}
	c := uint32(s.dif >> (ecWindow - 16))
	r := s.rng
	u, v := r, r
	ret := -1
	for ret < n-1 {
		ret++
		u = v
		f := 32768 - uint32(cdf[ret])
		v = ((r>>8)*(f>>EC_PROB_SHIFT))>>(7-EC_PROB_SHIFT) + EC_MIN_PROB*uint32(n-ret-1)
		if c >= v {
			break
		}
	}
	s.dif -= uint64(v) << (ecWindow - 16)
	s.normalize(u - v)
	if !s.disableUpdate {
		cnt := cdf[n]
		// rate = 3 + (cnt > 15) + (cnt > 31) + Min(FloorLog2(N), 2)
		rate := uint(3)
		if cnt > 15 {
			rate++
		}
		if cnt > 31 {
			rate++
		}
		if n >= 4 {
			rate += 2
		} else {
			rate++
		}
		for i := 0; i < n-1; i++ {
			if i < ret {
				cdf[i] -= cdf[i] >> rate
			} else {
				cdf[i] += (32768 - cdf[i]) >> rate
			}
		}
		if cnt < 32 {
			cdf[n] = cnt + 1
		}
	}
	return ret
}

// overflowed reports whether the decoder has read well past the end of its
// data. Conformance (8.2.4 exit process) requires SymbolMaxBits >= -14 at
// the end of the tile, i.e. consumed <= 8*len(buf) - 1; consumed only
// grows, so this can be checked at any point. A little slack is allowed.
func (s *symbolDecoder) overflowed() bool {
	return s.consumed > 8*len(s.buf)+16
}

// bool implements read_bool() (8.2.3): an equiprobable bit, no adaptation.
func (s *symbolDecoder) bool() int {
	c := uint32(s.dif >> (ecWindow - 16))
	r := s.rng
	v := ((r>>8)*(16384>>EC_PROB_SHIFT))>>(7-EC_PROB_SHIFT) + EC_MIN_PROB
	if c < v {
		s.normalize(v)
		return 1
	}
	s.dif -= uint64(v) << (ecWindow - 16)
	s.normalize(r - v)
	return 0
}

// literal implements read_literal(n) (8.2.5).
func (s *symbolDecoder) literal(n int) int {
	x := 0
	for i := 0; i < n; i++ {
		x = 2*x + s.bool()
	}
	return x
}

// symbol4 is symbol for a 4-symbol CDF (the coefficient base and range
// CDFs), unrolled and with few data-dependent branches: the decoded
// symbol is the length of the run of thresholds v0 > v1 > v2 that c lies
// below, exactly as symbol's loop determines it.
func (s *symbolDecoder) symbol4(cdf *[5]uint16) int {
	c := uint32(s.dif >> (ecWindow - 16))
	r := s.rng
	r8 := r >> 8
	var vs [8]uint32
	vs[0] = r
	vs[1] = (r8*((32768-uint32(cdf[0]))>>EC_PROB_SHIFT))>>(7-EC_PROB_SHIFT) + EC_MIN_PROB*3
	vs[2] = (r8*((32768-uint32(cdf[1]))>>EC_PROB_SHIFT))>>(7-EC_PROB_SHIFT) + EC_MIN_PROB*2
	vs[3] = (r8*((32768-uint32(cdf[2]))>>EC_PROB_SHIFT))>>(7-EC_PROB_SHIFT) + EC_MIN_PROB*1
	vs[4] = (r8 * ((32768 - uint32(cdf[3])) >> EC_PROB_SHIFT)) >> (7 - EC_PROB_SHIFT)
	a0 := b2w(c < vs[1])
	a1 := a0 & b2w(c < vs[2])
	a2 := a1 & b2w(c < vs[3])
	ret := a0 + a1 + a2
	u, v := vs[ret&7], vs[(ret+1)&7]
	s.dif -= uint64(v) << (ecWindow - 16)
	s.normalize(u - v)
	if !s.disableUpdate {
		cnt := cdf[4]
		rate := 5 + uint(b2w(cnt > 15)) + uint(b2w(cnt > 31))
		for i := uint(0); i < 3; i++ {
			x := cdf[i]
			if i < ret {
				x -= x >> rate
			} else {
				x += (32768 - x) >> rate
			}
			cdf[i] = x
		}
		if cnt < 32 {
			cdf[4] = cnt + 1
		}
	}
	return int(ret)
}

func b2w(b bool) uint {
	if b {
		return 1
	}
	return 0
}

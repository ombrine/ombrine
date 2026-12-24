package av1

import (
	"math/bits"
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// specSymbolDecoder is a literal transcription of the spec's bit-serial
// symbol decoder (8.2.2, 8.2.6), used to check the windowed implementation.
type specSymbolDecoder struct {
	br                                      bitReader
	SymbolValue, SymbolRange, SymbolMaxBits int
}

func (s *specSymbolDecoder) init(data []byte) {
	s.br = bitReader{data: data}
	sz := len(data)
	numBits := min(sz*8, 15)
	buf := s.br.f(numBits)
	paddedBuf := buf << uint(15-numBits)
	s.SymbolValue = ((1 << 15) - 1) ^ paddedBuf
	s.SymbolRange = 1 << 15
	s.SymbolMaxBits = 8*sz - 15
}

func (s *specSymbolDecoder) readSymbol(cdf []uint16, update bool) int {
	N := len(cdf) - 1
	cur := s.SymbolRange
	symbol := -1
	prev := 0
	for {
		symbol++
		prev = cur
		f := (1 << 15) - int(cdf[symbol])
		cur = ((s.SymbolRange >> 8) * (f >> EC_PROB_SHIFT)) >> (7 - EC_PROB_SHIFT)
		cur += EC_MIN_PROB * (N - symbol - 1)
		if s.SymbolValue >= cur {
			break
		}
	}
	s.SymbolRange = prev - cur
	s.SymbolValue -= cur
	nb := 15 - (bits.Len(uint(s.SymbolRange)) - 1)
	s.SymbolRange <<= uint(nb)
	numBits := min(nb, max(0, s.SymbolMaxBits))
	newData := s.br.f(numBits)
	paddedData := newData << uint(nb-numBits)
	s.SymbolValue = paddedData ^ (((s.SymbolValue + 1) << uint(nb)) - 1)
	s.SymbolMaxBits -= nb
	if update {
		rate := 3 + b2i(cdf[N] > 15) + b2i(cdf[N] > 31) + min(bits.Len(uint(N))-1, 2)
		tmp := 0
		for i := 0; i < N-1; i++ {
			if i == symbol {
				tmp = 1 << 15
			}
			c := int(cdf[i])
			if tmp < c {
				c -= (c - tmp) >> uint(rate)
			} else {
				c += (tmp - c) >> uint(rate)
			}
			cdf[i] = uint16(c)
		}
		if cdf[N] < 32 {
			cdf[N]++
		}
	}
	return symbol
}

func randomCDF(rng *rand.Rand, n int) []uint16 {
	cdf := make([]uint16, n+1)
	// Strictly increasing values in [1, 32767], last = 32768.
	vals := make([]int, 0, n-1)
	for len(vals) < n-1 {
		v := 1 + rng.Intn(32767)
		dup := false
		for _, w := range vals {
			if w == v {
				dup = true
			}
		}
		if !dup {
			vals = append(vals, v)
		}
	}
	for i := 1; i < len(vals); i++ {
		for j := i; j > 0 && vals[j] < vals[j-1]; j-- {
			vals[j], vals[j-1] = vals[j-1], vals[j]
		}
	}
	for i, v := range vals {
		cdf[i] = uint16(v)
	}
	cdf[n-1] = 32768
	return cdf
}

func TestSymbolDecoderMatchesSpec(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 300; iter++ {
		data := make([]byte, rng.Intn(64))
		rng.Read(data)
		if iter%5 == 0 {
			for i := range data {
				data[i] = 0
			}
		}
		update := iter%3 != 0
		var a symbolDecoder
		a.init(data, !update)
		var b specSymbolDecoder
		b.init(data)
		cdfsA := make([][]uint16, 8)
		cdfsB := make([][]uint16, 8)
		for i := range cdfsA {
			cdfsA[i] = randomCDF(rng, 2+rng.Intn(15))
			cdfsB[i] = append([]uint16(nil), cdfsA[i]...)
		}
		for k := 0; k < 400; k++ {
			var got, want int
			switch rng.Intn(4) {
			case 0:
				got = a.bool()
				// read_bool (8.2.3) is read_symbol of {1 << 14, 1 << 15, 0}
				// without adaptation.
				want = b.readSymbol([]uint16{1 << 14, 1 << 15, 0}, false)
			default:
				i := rng.Intn(len(cdfsA))
				got = a.symbol(cdfsA[i])
				want = b.readSymbol(cdfsB[i], update)
			}
			if got != want {
				t.Fatalf("iter %d symbol %d: got %d want %d", iter, k, got, want)
			}
			if a.consumed != 8*len(data)-15-b.SymbolMaxBits {
				t.Fatalf("iter %d symbol %d: consumed %d, spec SymbolMaxBits %d", iter, k, a.consumed, b.SymbolMaxBits)
			}
		}
		for i := range cdfsA {
			for j := range cdfsA[i] {
				if cdfsA[i][j] != cdfsB[i][j] {
					t.Fatalf("iter %d: cdf %d differs", iter, i)
				}
			}
		}
	}
}

func TestBitReader(t *testing.T) {
	// leb128: 0xE5 0x8E 0x26 = 624485.
	b := bitReader{data: []byte{0xE5, 0x8E, 0x26}}
	if v, ok := b.leb128(); !ok || v != 624485 || b.bytePos() != 3 {
		t.Errorf("leb128 = %d %v pos %d", v, ok, b.bytePos())
	}
	// leb128 longer than 8 bytes is invalid.
	b = bitReader{data: []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}}
	if _, ok := b.leb128(); ok {
		t.Error("9-byte leb128 accepted")
	}
	// uvlc: 00101 -> leadingZeros 2, value 1 -> (1<<2)-1+1 = 4.
	b = bitReader{data: []byte{0x28}}
	if v := b.uvlc(); v != 4 {
		t.Errorf("uvlc = %d", v)
	}
	// uvlc of all zeros must terminate.
	b = bitReader{data: make([]byte, 8)}
	_ = b.uvlc()
	if !b.overrun {
		t.Error("uvlc of zeros: no overrun")
	}
	// su(4): 1111 = -1.
	b = bitReader{data: []byte{0xF0}}
	if v := b.su(4); v != -1 {
		t.Errorf("su = %d", v)
	}
	// le(2): 0x34 0x12 = 0x1234.
	b = bitReader{data: []byte{0x34, 0x12}}
	if v := b.le(2); v != 0x1234 {
		t.Errorf("le = %#x", v)
	}
	// ns(5): w=3, m=3; first 2 bits 01 -> 1; 11 + extra bit 1 -> (3<<1)-3+1 = 4.
	b = bitReader{data: []byte{0x40}}
	if v := b.ns(5); v != 1 {
		t.Errorf("ns = %d", v)
	}
	b = bitReader{data: []byte{0xE0}}
	if v := b.ns(5); v != 4 {
		t.Errorf("ns = %d", v)
	}
	// Reading past the end sets overrun and yields zeros.
	b = bitReader{data: []byte{0xFF}}
	if v := b.f(16); v != 0xFF00 || !b.overrun {
		t.Errorf("f(16) past end = %#x overrun %v", v, b.overrun)
	}
}

// TestSymbol4MatchesSymbol checks the unrolled 4-symbol decoder against the
// generic one on random data and random (valid) CDFs, with and without
// adaptation.
func TestSymbol4MatchesSymbol(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	for iter := 0; iter < 300; iter++ {
		data := make([]byte, 1+rng.Intn(64))
		rng.Read(data)
		disable := iter%5 == 0
		var a, b symbolDecoder
		a.init(data, disable)
		b.init(data, disable)
		var cdfA, cdfB [3][5]uint16
		for k := range cdfA {
			var v [3]int
			for i := range v {
				v[i] = 1 + rng.Intn(32766)
			}
			if v[0] > v[1] {
				v[0], v[1] = v[1], v[0]
			}
			if v[1] > v[2] {
				v[1], v[2] = v[2], v[1]
			}
			if v[0] > v[1] {
				v[0], v[1] = v[1], v[0]
			}
			cdfA[k] = [5]uint16{uint16(v[0]), uint16(v[1]), uint16(v[2]), 32768, uint16(rng.Intn(33))}
		}
		cdfB = cdfA
		for n := 0; n < 200; n++ {
			k := rng.Intn(3)
			x := a.symbol(cdfA[k][:])
			y := b.symbol4(&cdfB[k])
			if x != y || a.pos != b.pos || a.dif != b.dif || a.rng != b.rng || a.cnt != b.cnt ||
				a.consumed != b.consumed || cdfA != cdfB {
				t.Fatalf("iter %d step %d: symbol %d symbol4 %d (states %+v / %+v, cdfs %v / %v)", iter, n, x, y, a, b, cdfA, cdfB)
			}
		}
	}
}

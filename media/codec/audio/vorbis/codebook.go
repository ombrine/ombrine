package vorbis

import (
	"math"
	"math/bits"
	"sort"
)

// Setup-header limits. The setup header is hostile input: a few bytes of
// an ordered codebook can declare millions of entries, so every
// allocation derived from it is capped.
const (
	maxBookDims = 16 // as FFmpeg; libvorbis-encoded books use <= 8
	// maxTotalEntries caps the sum of entries over all codebooks of a
	// setup header (real streams use a few tens of thousands).
	maxTotalEntries = 1 << 20
	// maxTotalVQ caps the sum of entries*dimensions over all codebooks
	// with a value mapping (float32 each).
	maxTotalVQ = 1 << 21
	fastBits   = 10
	// maxVQValue bounds codebook values so that floor * residue sums,
	// coupling and the IMDCT stay finite in float32.
	maxVQValue = 1e15
)

type longCode struct {
	code  uint32 // MSB-first codeword, left-aligned to 32 bits
	entry int32
	len   uint8
}

type codebook struct {
	dim     int
	entries int
	used    int // entries with a codeword
	// Huffman decode. fast is indexed by the next fastLen bits of the
	// packet: entry<<5 | length, or -1 (long code or invalid).
	fastLen uint
	fast    []int32
	long    []longCode // codes longer than fastLen, sorted by code
	// Value mapping (lookup type 1 or 2): vq[entry*dim : (entry+1)*dim].
	lookup int
	vq     []float32
}

// setupBudget tracks the per-setup-header allocation caps.
type setupBudget struct {
	entries int
	vq      int
}

func float32Unpack(x uint32) float32 {
	mant := float64(x & 0x1fffff)
	if x&0x80000000 != 0 {
		mant = -mant
	}
	exp := int((x&0x7fe00000)>>21) - 20 - 768
	if exp > 63 {
		exp = 63
	}
	if exp < -63 {
		exp = -63
	}
	return float32(math.Ldexp(mant, exp))
}

// lookup1Values returns the greatest r with r^dim <= entries (Vorbis I
// spec 9.2.3), computed with integers only.
func lookup1Values(entries, dim int) int {
	if entries < 1 || dim < 1 {
		return 0
	}
	r := int(math.Floor(math.Pow(float64(entries), 1/float64(dim))))
	if r < 1 {
		r = 1
	}
	// powLE reports whether v^dim <= entries.
	powLE := func(v int) bool {
		acc := 1
		for i := 0; i < dim; i++ {
			if acc > entries/v {
				return false
			}
			acc *= v
		}
		return acc <= entries
	}
	for r > 1 && !powLE(r) {
		r--
	}
	for powLE(r + 1) {
		r++
	}
	return r
}

// readCodebook parses one codebook (spec 3.2.1). With build false only
// the bits are consumed (the demuxer needs the mode table, not the books).
func readCodebook(br *bitReader, budget *setupBudget, build bool) (*codebook, error) {
	if br.read(24) != 0x564342 {
		return nil, errSetup("bad codebook sync")
	}
	dim := int(br.read(16))
	entries := int(br.read(24))
	if br.eop {
		return nil, errSetup("truncated codebook")
	}
	if dim < 1 || entries < 1 {
		return nil, errSetup("empty codebook")
	}
	if dim > maxBookDims {
		return nil, errUnsupportedSetup("codebook dimensions %d", dim)
	}
	if ilog(dim)+ilog(entries) > 24 {
		return nil, errSetup("codebook too large")
	}
	budget.entries += entries
	if budget.entries > maxTotalEntries {
		return nil, errUnsupportedSetup("codebooks too large")
	}
	cb := &codebook{dim: dim, entries: entries}
	var lengths []uint8
	if br.readBool() { // ordered
		length := int(br.read(5)) + 1
		lengths = make([]uint8, entries)
		for i := 0; i < entries; {
			num := int(br.read(ilog(entries - i)))
			if br.eop {
				return nil, errSetup("truncated codebook lengths")
			}
			if length > 32 || num > entries-i || (num > 0 && (num-1)>>(length-1) > 1) {
				return nil, errSetup("bad ordered codebook")
			}
			for j := 0; j < num; j++ {
				lengths[i] = uint8(length)
				i++
			}
			length++
		}
	} else {
		sparse := br.readBool()
		minBits := 5
		if sparse {
			minBits = 1
		}
		if entries*minBits > br.bitsLeft() {
			return nil, errSetup("truncated codebook lengths")
		}
		lengths = make([]uint8, entries)
		for i := range lengths {
			if !sparse || br.readBool() {
				lengths[i] = uint8(br.read(5) + 1)
			}
		}
		if br.eop {
			return nil, errSetup("truncated codebook lengths")
		}
	}
	cb.lookup = int(br.read(4))
	switch cb.lookup {
	case 0:
	case 1, 2:
		minV := float32Unpack(br.read(32))
		delta := float32Unpack(br.read(32))
		valueBits := uint(br.read(4)) + 1
		seq := br.readBool()
		var nq int
		if cb.lookup == 1 {
			nq = lookup1Values(entries, dim)
		} else {
			nq = entries * dim
		}
		if br.eop || nq*int(valueBits) > br.bitsLeft() {
			return nil, errSetup("truncated codebook values")
		}
		budget.vq += entries * dim
		if budget.vq > maxTotalVQ {
			return nil, errUnsupportedSetup("codebook values too large")
		}
		var mult []uint32
		if build {
			mult = make([]uint32, nq)
		}
		for i := 0; i < nq; i++ {
			v := br.read(valueBits)
			if build {
				mult[i] = v
			}
		}
		if br.eop {
			return nil, errSetup("truncated codebook values")
		}
		if build {
			cb.vq = make([]float32, entries*dim)
			for e := 0; e < entries; e++ {
				if lengths[e] == 0 {
					continue
				}
				last := float32(0)
				div := 1
				for k := 0; k < dim; k++ {
					var q uint32
					if cb.lookup == 1 {
						q = mult[(e/div)%nq]
						div *= nq
					} else {
						q = mult[e*dim+k]
					}
					v := float32(float32(q)*delta) + minV + last
					if !(v >= -maxVQValue && v <= maxVQValue) {
						// Far beyond any real stream; bounding the values keeps
						// the output finite (no Inf/NaN reaches the device).
						return nil, errUnsupportedSetup("codebook value %g", v)
					}
					if seq {
						last = v
					}
					cb.vq[e*dim+k] = v
				}
			}
		}
	default:
		return nil, errSetup("bad codebook lookup type")
	}
	if build {
		if err := cb.buildHuffman(lengths); err != nil {
			return nil, err
		}
	}
	return cb, nil
}

// buildHuffman assigns the codewords (spec 3.2.1, as libvorbis'
// _make_words) and builds the decode tables. Over- and underpopulated
// trees are rejected, except the single-entry book with a 1-bit length.
func (cb *codebook) buildHuffman(lengths []uint8) error {
	var marker [33]uint32
	used := 0
	maxLen := uint(0)
	type ent struct {
		code  uint32
		entry int32
		len   uint8
	}
	var list []ent
	for i, l8 := range lengths {
		if l8 == 0 {
			continue
		}
		l := int(l8)
		entry := marker[l]
		if l < 32 && entry>>uint(l) != 0 {
			return errSetup("overpopulated codebook")
		}
		list = append(list, ent{entry, int32(i), l8})
		used++
		if uint(l) > maxLen {
			maxLen = uint(l)
		}
		for j := l; j > 0; j-- {
			if marker[j]&1 != 0 {
				if j == 1 {
					marker[1]++
				} else {
					marker[j] = marker[j-1] << 1
				}
				break
			}
			marker[j]++
		}
		for j := l + 1; j < 33; j++ {
			if marker[j]>>1 == entry {
				entry = marker[j]
				marker[j] = marker[j-1] << 1
			} else {
				break
			}
		}
	}
	cb.used = used
	if used == 0 {
		// A book with no used entries can never decode anything.
		cb.fastLen = 0
		cb.fast = []int32{-1}
		return nil
	}
	if used == 1 && marker[2] == 2 {
		// Single-entry book: always decodes its entry, consuming 1 bit.
		cb.fastLen = 1
		e := list[0].entry<<5 | 1
		cb.fast = []int32{e, e}
		return nil
	}
	for i := 1; i < 33; i++ {
		if marker[i]&(0xffffffff>>(32-uint(i))) != 0 {
			return errSetup("underpopulated codebook")
		}
	}
	fl := maxLen
	if fl > fastBits {
		fl = fastBits
	}
	cb.fastLen = fl
	cb.fast = make([]int32, 1<<fl)
	for i := range cb.fast {
		cb.fast[i] = -1
	}
	for _, e := range list {
		if uint(e.len) <= fl {
			rev := bits.Reverse32(e.code) >> (32 - uint(e.len))
			v := e.entry<<5 | int32(e.len)
			for idx := rev; idx < 1<<fl; idx += 1 << e.len {
				cb.fast[idx] = v
			}
		} else {
			cb.long = append(cb.long, longCode{code: e.code << (32 - uint(e.len)), entry: e.entry, len: e.len})
		}
	}
	sort.Slice(cb.long, func(a, b int) bool { return cb.long[a].code < cb.long[b].code })
	return nil
}

// decode reads one Huffman codeword and returns its entry number, or -1
// at end of packet or for a codeword not in the book.
func (cb *codebook) decode(br *bitReader) int {
	v := cb.fast[br.peek(cb.fastLen)]
	if v >= 0 {
		br.skip(uint(v & 31))
		if br.eop {
			return -1
		}
		return int(v >> 5)
	}
	if len(cb.long) == 0 {
		return -1
	}
	x := bits.Reverse32(br.peek(32))
	// Largest i with long[i].code <= x.
	lo, hi := 0, len(cb.long)
	for hi-lo > 1 {
		mid := int(uint(lo+hi) >> 1)
		if cb.long[mid].code <= x {
			lo = mid
		} else {
			hi = mid
		}
	}
	c := &cb.long[lo]
	if c.code > x || (c.code^x)>>(32-uint(c.len)) != 0 {
		return -1
	}
	br.skip(uint(c.len))
	if br.eop {
		return -1
	}
	return int(c.entry)
}

// decodeVQ reads one codeword and returns its value vector (nil at end of
// packet / invalid codeword).
func (cb *codebook) decodeVQ(br *bitReader) []float32 {
	e := cb.decode(br)
	if e < 0 {
		return nil
	}
	return cb.vq[e*cb.dim : e*cb.dim+cb.dim]
}

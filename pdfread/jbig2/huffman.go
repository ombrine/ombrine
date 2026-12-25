package jbig2

import "fmt"

// Huffman table decoding (T.88 6.4.x, 7.4.13 and Annex B).

// bitReader reads MSB-first bits; reading past the end is an error.
type bitReader struct {
	data []byte
	pos  int // bit position
}

func (r *bitReader) bit() (int, error) {
	if r.pos>>3 >= len(r.data) {
		return 0, errTruncated
	}
	b := int(r.data[r.pos>>3]>>(7-uint(r.pos&7))) & 1
	r.pos++
	return b, nil
}

func (r *bitReader) bits(n int) (uint32, error) {
	var v uint32
	for i := 0; i < n; i++ {
		b, err := r.bit()
		if err != nil {
			return 0, err
		}
		v = v<<1 | uint32(b)
	}
	return v, nil
}

func (r *bitReader) align() { r.pos = (r.pos + 7) &^ 7 }

func (r *bitReader) bytePos() int { return (r.pos + 7) >> 3 }

// Kinds of table lines.
const (
	lineNormal = iota
	lineLower
	lineUpper
	lineOOB
)

type huffLine struct {
	prefLen, rangeLen int
	low               int64
	kind              int
}

type huffTable struct {
	lines []huffLine
	// nodes is a binary decoding tree; node 0 is the root. A child value
	// of 0 means no code; negative values are leaves -(line index + 1).
	nodes [][2]int32
}

const maxPrefLen = 32

// newHuffTable assigns prefix codes to lines (B.3) and builds the decoding
// tree.
func newHuffTable(lines []huffLine) (*huffTable, error) {
	var count [maxPrefLen + 1]int
	for _, l := range lines {
		if l.prefLen < 0 || l.prefLen > maxPrefLen || l.rangeLen < 0 || l.rangeLen > 32 {
			return nil, fmt.Errorf("%w: bad Huffman table line", ErrFormat)
		}
		count[l.prefLen]++
	}
	count[0] = 0
	// Line indexes grouped by prefix length, in table order.
	var start [maxPrefLen + 2]int
	for l := 1; l <= maxPrefLen; l++ {
		start[l+1] = start[l] + count[l]
	}
	order := make([]int32, start[maxPrefLen+1])
	fill := start
	for i, l := range lines {
		if l.prefLen > 0 {
			order[fill[l.prefLen]] = int32(i)
			fill[l.prefLen]++
		}
	}
	t := &huffTable{lines: lines, nodes: make([][2]int32, 1, 64)}
	maxNodes := 4*len(lines) + 4096
	var firstCode [maxPrefLen + 1]uint64
	for curLen := 1; curLen <= maxPrefLen; curLen++ {
		firstCode[curLen] = (firstCode[curLen-1] + uint64(count[curLen-1])) << 1
		code := firstCode[curLen]
		for _, i := range order[start[curLen]:start[curLen+1]] {
			if code>>uint(curLen) != 0 {
				return nil, fmt.Errorf("%w: oversubscribed Huffman table", ErrFormat)
			}
			// Insert code into the tree.
			node := int32(0)
			for b := curLen - 1; b >= 0; b-- {
				bit := (code >> uint(b)) & 1
				next := t.nodes[node][bit]
				if next < 0 {
					return nil, fmt.Errorf("%w: ambiguous Huffman table", ErrFormat)
				}
				if b == 0 {
					if next != 0 {
						return nil, fmt.Errorf("%w: ambiguous Huffman table", ErrFormat)
					}
					t.nodes[node][bit] = -(i + 1)
					break
				}
				if next == 0 {
					if len(t.nodes) >= maxNodes {
						return nil, fmt.Errorf("%w: Huffman table too large", ErrFormat)
					}
					next = int32(len(t.nodes))
					t.nodes = append(t.nodes, [2]int32{})
					t.nodes[node][bit] = next
				}
				node = next
			}
			code++
		}
	}
	return t, nil
}

// decode reads one value; ok is false for OOB.
func (t *huffTable) decode(r *bitReader) (v int64, ok bool, err error) {
	node := int32(0)
	for depth := 0; depth < maxPrefLen; depth++ {
		b, err := r.bit()
		if err != nil {
			return 0, false, err
		}
		next := t.nodes[node][b]
		if next == 0 {
			return 0, false, fmt.Errorf("%w: invalid Huffman code", ErrFormat)
		}
		if next > 0 {
			node = next
			continue
		}
		l := &t.lines[-next-1]
		if l.kind == lineOOB {
			return 0, false, nil
		}
		off, err := r.bits(l.rangeLen)
		if err != nil {
			return 0, false, err
		}
		if l.kind == lineLower {
			return l.low - int64(off), true, nil
		}
		return l.low + int64(off), true, nil
	}
	return 0, false, fmt.Errorf("%w: invalid Huffman code", ErrFormat)
}

// decodeNoOOB decodes a value from a table where OOB is not allowed.
func (t *huffTable) decodeNoOOB(r *bitReader) (int64, error) {
	v, ok, err := t.decode(r)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("%w: unexpected OOB", ErrFormat)
	}
	return v, nil
}

// Standard tables B.1 to B.15, as {PREFLEN, RANGELEN, RANGELOW, kind}.
var standardTableLines = [15][][4]int64{
	{{1, 4, 0, 0}, {2, 8, 16, 0}, {3, 16, 272, 0}, {3, 32, 65808, lineUpper}},
	{{1, 0, 0, 0}, {2, 0, 1, 0}, {3, 0, 2, 0}, {4, 3, 3, 0}, {5, 6, 11, 0},
		{6, 32, 75, lineUpper}, {6, 0, 0, lineOOB}},
	{{8, 8, -256, 0}, {1, 0, 0, 0}, {2, 0, 1, 0}, {3, 0, 2, 0}, {4, 3, 3, 0},
		{5, 6, 11, 0}, {8, 32, -257, lineLower}, {7, 32, 75, lineUpper}, {6, 0, 0, lineOOB}},
	{{1, 0, 1, 0}, {2, 0, 2, 0}, {3, 0, 3, 0}, {4, 3, 4, 0}, {5, 6, 12, 0},
		{5, 32, 76, lineUpper}},
	{{7, 8, -255, 0}, {1, 0, 1, 0}, {2, 0, 2, 0}, {3, 0, 3, 0}, {4, 3, 4, 0},
		{5, 6, 12, 0}, {7, 32, -256, lineLower}, {6, 32, 76, lineUpper}},
	{{5, 10, -2048, 0}, {4, 9, -1024, 0}, {4, 8, -512, 0}, {4, 7, -256, 0},
		{5, 6, -128, 0}, {5, 5, -64, 0}, {4, 5, -32, 0}, {2, 7, 0, 0}, {3, 7, 128, 0},
		{3, 8, 256, 0}, {4, 9, 512, 0}, {4, 10, 1024, 0}, {6, 32, -2049, lineLower},
		{6, 32, 2048, lineUpper}},
	{{4, 9, -1024, 0}, {3, 8, -512, 0}, {4, 7, -256, 0}, {5, 6, -128, 0},
		{5, 5, -64, 0}, {4, 5, -32, 0}, {4, 5, 0, 0}, {5, 5, 32, 0}, {5, 6, 64, 0},
		{4, 7, 128, 0}, {3, 8, 256, 0}, {3, 9, 512, 0}, {3, 10, 1024, 0},
		{5, 32, -1025, lineLower}, {5, 32, 2048, lineUpper}},
	{{8, 3, -15, 0}, {9, 1, -7, 0}, {8, 1, -5, 0}, {9, 0, -3, 0}, {7, 0, -2, 0},
		{4, 0, -1, 0}, {2, 1, 0, 0}, {5, 0, 2, 0}, {6, 0, 3, 0}, {3, 4, 4, 0},
		{6, 1, 20, 0}, {4, 4, 22, 0}, {4, 5, 38, 0}, {5, 6, 70, 0}, {5, 7, 134, 0},
		{6, 7, 262, 0}, {7, 8, 390, 0}, {6, 10, 646, 0}, {9, 32, -16, lineLower},
		{9, 32, 1670, lineUpper}, {2, 0, 0, lineOOB}},
	{{8, 4, -31, 0}, {9, 2, -15, 0}, {8, 2, -11, 0}, {9, 1, -7, 0}, {7, 1, -5, 0},
		{4, 1, -3, 0}, {3, 1, -1, 0}, {3, 1, 1, 0}, {5, 1, 3, 0}, {6, 1, 5, 0},
		{3, 5, 7, 0}, {6, 2, 39, 0}, {4, 5, 43, 0}, {4, 6, 75, 0}, {5, 7, 139, 0},
		{5, 8, 267, 0}, {6, 8, 523, 0}, {7, 9, 779, 0}, {6, 11, 1291, 0},
		{9, 32, -32, lineLower}, {9, 32, 3339, lineUpper}, {2, 0, 0, lineOOB}},
	{{7, 4, -21, 0}, {8, 0, -5, 0}, {7, 0, -4, 0}, {5, 0, -3, 0}, {2, 2, -2, 0},
		{5, 0, 2, 0}, {6, 0, 3, 0}, {7, 0, 4, 0}, {8, 0, 5, 0}, {2, 6, 6, 0},
		{5, 5, 70, 0}, {6, 5, 102, 0}, {6, 6, 134, 0}, {6, 7, 198, 0}, {6, 8, 326, 0},
		{6, 9, 582, 0}, {6, 10, 1094, 0}, {7, 11, 2118, 0}, {8, 32, -22, lineLower},
		{8, 32, 4166, lineUpper}, {2, 0, 0, lineOOB}},
	{{1, 0, 1, 0}, {2, 1, 2, 0}, {4, 0, 4, 0}, {4, 1, 5, 0}, {5, 1, 7, 0},
		{5, 2, 9, 0}, {6, 2, 13, 0}, {7, 2, 17, 0}, {7, 3, 21, 0}, {7, 4, 29, 0},
		{7, 5, 45, 0}, {7, 6, 77, 0}, {7, 32, 141, lineUpper}},
	{{1, 0, 1, 0}, {2, 0, 2, 0}, {3, 1, 3, 0}, {5, 0, 5, 0}, {5, 1, 6, 0},
		{6, 1, 8, 0}, {7, 0, 10, 0}, {7, 1, 11, 0}, {7, 2, 13, 0}, {7, 3, 17, 0},
		{7, 4, 25, 0}, {8, 5, 41, 0}, {8, 32, 73, lineUpper}},
	{{1, 0, 1, 0}, {3, 0, 2, 0}, {4, 0, 3, 0}, {5, 0, 4, 0}, {4, 1, 5, 0},
		{3, 3, 7, 0}, {6, 1, 15, 0}, {6, 2, 17, 0}, {6, 3, 21, 0}, {6, 4, 29, 0},
		{6, 5, 45, 0}, {7, 6, 77, 0}, {7, 32, 141, lineUpper}},
	{{3, 0, -2, 0}, {3, 0, -1, 0}, {1, 0, 0, 0}, {3, 0, 1, 0}, {3, 0, 2, 0}},
	{{7, 4, -24, 0}, {6, 2, -8, 0}, {5, 1, -4, 0}, {4, 0, -2, 0}, {3, 0, -1, 0},
		{1, 0, 0, 0}, {3, 0, 1, 0}, {4, 0, 2, 0}, {5, 1, 3, 0}, {6, 2, 5, 0},
		{7, 4, 9, 0}, {7, 32, -25, lineLower}, {7, 32, 25, lineUpper}},
}

var standardTables [15]*huffTable

func init() {
	for i, tl := range standardTableLines {
		lines := make([]huffLine, len(tl))
		for j, l := range tl {
			lines[j] = huffLine{prefLen: int(l[0]), rangeLen: int(l[1]), low: l[2], kind: int(l[3])}
		}
		t, err := newHuffTable(lines)
		if err != nil {
			panic("jbig2: bad standard table B." + fmt.Sprint(i+1))
		}
		standardTables[i] = t
	}
}

// stdTable returns standard table B.n.
func stdTable(n int) *huffTable { return standardTables[n-1] }

// maxTableLines bounds the number of lines of a user-defined table.
const maxTableLines = 1 << 16

// parseTable parses a code table segment (7.4.13).
func parseTable(data []byte) (*huffTable, error) {
	return parseTableBudget(data, nil)
}

func parseTableBudget(data []byte, d *decoder) (*huffTable, error) {
	if len(data) < 9 {
		return nil, fmt.Errorf("%w: short table segment", ErrFormat)
	}
	flags := data[0]
	oob := flags&1 != 0
	htps := int(flags>>1&7) + 1
	htrs := int(flags>>4&7) + 1
	low := int64(int32(be32(data[1:])))
	high := int64(int32(be32(data[5:])))
	if low > high {
		return nil, fmt.Errorf("%w: bad table range", ErrFormat)
	}
	r := &bitReader{data: data[9:]}
	var lines []huffLine
	charged := 0
	for cur := low; cur < high; {
		if len(lines) >= maxTableLines {
			return nil, fmt.Errorf("%w: table too large", ErrFormat)
		}
		if d != nil && len(lines)-charged >= 256 {
			if err := d.chargeBytes(256 * 32); err != nil {
				return nil, err
			}
			charged += 256
		}
		pl, err := r.bits(htps)
		if err != nil {
			return nil, err
		}
		rl, err := r.bits(htrs)
		if err != nil {
			return nil, err
		}
		if rl > 32 {
			return nil, fmt.Errorf("%w: bad table range length", ErrFormat)
		}
		lines = append(lines, huffLine{prefLen: int(pl), rangeLen: int(rl), low: cur})
		cur += int64(1) << rl
	}
	pl, err := r.bits(htps)
	if err != nil {
		return nil, err
	}
	lines = append(lines, huffLine{prefLen: int(pl), rangeLen: 32, low: low - 1, kind: lineLower})
	pl, err = r.bits(htps)
	if err != nil {
		return nil, err
	}
	lines = append(lines, huffLine{prefLen: int(pl), rangeLen: 32, low: high, kind: lineUpper})
	if oob {
		pl, err = r.bits(htps)
		if err != nil {
			return nil, err
		}
		lines = append(lines, huffLine{prefLen: int(pl), kind: lineOOB})
	}
	if d != nil && len(lines) > charged {
		if err := d.chargeBytes(int64(len(lines)-charged) * 32); err != nil {
			return nil, err
		}
	}
	t, err := newHuffTable(lines)
	if err != nil {
		return nil, err
	}
	if d != nil {
		if err := d.chargeBytes(int64(len(t.nodes)) * 8); err != nil {
			return nil, err
		}
	}
	return t, nil
}

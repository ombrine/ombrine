// Package vp8l implements a decoder for the WebP lossless bitstream (VP8L)
// as specified in RFC 9649. It is written for hostile input: every size is
// validated before allocation, every Huffman code is checked for
// completeness, every backward reference is bounds-checked, and reading past
// the end of the data yields zero bits plus a truncation flag rather than a
// panic.
package vp8l

import (
	"image"

	"browser/imagecodec/internal/common"
)

const (
	signature = 0x2f

	numLiteralCodes  = 256
	numLengthCodes   = 24
	numDistanceCodes = 40
	maxCacheBits     = 11

	codeLengthCodes = 19
	maxAllowedCode  = 15

	// rootBits is the size of the first-level Huffman lookup table.
	rootBits = 8
)

const (
	predictorTransform     = 0
	crossColorTransform    = 1
	subtractGreenTransform = 2
	colorIndexingTransform = 3
)

var codeLengthCodeOrder = [codeLengthCodes]uint8{
	17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
}

// distanceMap lists the (dx, dy) pairs for the 120 short distance codes.
var distanceMap = [120][2]int8{
	{0, 1}, {1, 0}, {1, 1}, {-1, 1}, {0, 2}, {2, 0}, {1, 2}, {-1, 2},
	{2, 1}, {-2, 1}, {2, 2}, {-2, 2}, {0, 3}, {3, 0}, {1, 3}, {-1, 3},
	{3, 1}, {-3, 1}, {2, 3}, {-2, 3}, {3, 2}, {-3, 2}, {0, 4}, {4, 0},
	{1, 4}, {-1, 4}, {4, 1}, {-4, 1}, {3, 3}, {-3, 3}, {2, 4}, {-2, 4},
	{4, 2}, {-4, 2}, {0, 5}, {3, 4}, {-3, 4}, {4, 3}, {-4, 3}, {5, 0},
	{1, 5}, {-1, 5}, {5, 1}, {-5, 1}, {2, 5}, {-2, 5}, {5, 2}, {-5, 2},
	{4, 4}, {-4, 4}, {3, 5}, {-3, 5}, {5, 3}, {-5, 3}, {0, 6}, {6, 0},
	{1, 6}, {-1, 6}, {6, 1}, {-6, 1}, {2, 6}, {-2, 6}, {6, 2}, {-6, 2},
	{4, 5}, {-4, 5}, {5, 4}, {-5, 4}, {3, 6}, {-3, 6}, {6, 3}, {-6, 3},
	{0, 7}, {7, 0}, {1, 7}, {-1, 7}, {5, 5}, {-5, 5}, {7, 1}, {-7, 1},
	{4, 6}, {-4, 6}, {6, 4}, {-6, 4}, {2, 7}, {-2, 7}, {7, 2}, {-7, 2},
	{3, 7}, {-3, 7}, {7, 3}, {-7, 3}, {5, 6}, {-5, 6}, {6, 5}, {-6, 5},
	{8, 0}, {4, 7}, {-4, 7}, {7, 4}, {-7, 4}, {8, 1}, {8, 2}, {6, 6},
	{-6, 6}, {8, 3}, {5, 7}, {-5, 7}, {7, 5}, {-7, 5}, {8, 4}, {6, 7},
	{-6, 7}, {7, 6}, {-7, 6}, {8, 5}, {7, 7}, {-7, 7}, {8, 6}, {8, 7},
}

// ---------------------------------------------------------------------------
// Bit reader (LSB first).

type bitReader struct {
	data  []byte
	pos   int // next byte of data to load (may run past len(data))
	val   uint64
	nbits uint
}

func (b *bitReader) fill() {
	if b.pos+8 <= len(b.data) && b.nbits <= 56 {
		// Fast path: load whole bytes while there is room.
		for b.nbits <= 56 {
			b.val |= uint64(b.data[b.pos]) << b.nbits
			b.pos++
			b.nbits += 8
		}
		return
	}
	for b.nbits <= 56 {
		var c uint64
		if b.pos < len(b.data) {
			c = uint64(b.data[b.pos])
		}
		b.pos++
		b.val |= c << b.nbits
		b.nbits += 8
	}
}

// read returns the next n (<= 32) bits.
func (b *bitReader) read(n uint) uint32 {
	if b.nbits < n {
		b.fill()
	}
	v := uint32(b.val & (1<<n - 1))
	b.val >>= n
	b.nbits -= n
	return v
}

// overrun reports whether more bits were consumed than the data holds.
func (b *bitReader) overrun() bool {
	return int64(b.pos)*8-int64(b.nbits) > int64(len(b.data))*8
}

// ---------------------------------------------------------------------------
// Huffman codes.

// hentry is one lookup table entry. For direct entries, val is the symbol
// and bits the number of bits to consume. For a root entry with sub != 0,
// val is the index of a second-level table of 1<<sub entries and bits is
// rootBits.
type hentry struct {
	val  uint16
	bits uint8
	sub  uint8
}

type huffTree struct {
	t        []hentry
	rootBits uint8
}

// readSym decodes one symbol.
func (b *bitReader) readSym(h *huffTree) int {
	if b.nbits < maxAllowedCode {
		b.fill()
	}
	t := h.t
	e := t[b.val&(1<<h.rootBits-1)]
	if e.sub != 0 {
		b.val >>= h.rootBits
		b.nbits -= uint(h.rootBits)
		e = t[int(e.val)+int(b.val&(1<<e.sub-1))]
	}
	b.val >>= e.bits
	b.nbits -= uint(e.bits)
	return int(e.val)
}

// buildTree builds a lookup table from code lengths. A tree must either
// have exactly one used symbol (decoded with zero bits) or be complete.
// budget, if non-nil, is decremented by the table size and must stay >= 0.
func buildTree(lengths []uint8, budget *int) (huffTree, error) {
	return buildTreeOpt(lengths, budget, false)
}

// buildTreeOpt is buildTree; when skipTable is true, only Kraft completeness
// is checked without allocating lookup tables (for unreferenced meta-prefix groups).
func buildTreeOpt(lengths []uint8, budget *int, skipTable bool) (huffTree, error) {
	var count [maxAllowedCode + 1]int
	nz, last, maxLen := 0, 0, 0
	for s, l := range lengths {
		if l == 0 {
			continue
		}
		if l > maxAllowedCode {
			return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: code length %d", l)
		}
		count[l]++
		nz++
		last = s
		if int(l) > maxLen {
			maxLen = int(l)
		}
	}
	if nz == 0 {
		return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: empty Huffman code")
	}
	if nz == 1 {
		if budget != nil {
			*budget--
			if *budget < 0 {
				return huffTree{}, common.Errorf(common.ErrLimit, "vp8l: Huffman tables too large")
			}
		}
		if skipTable {
			return huffTree{}, nil
		}
		return huffTree{t: []hentry{{val: uint16(last)}}}, nil
	}
	left := 1
	for l := 1; l <= maxAllowedCode; l++ {
		left <<= 1
		left -= count[l]
		if left < 0 {
			return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: over-subscribed Huffman code")
		}
	}
	if left != 0 {
		return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: incomplete Huffman code")
	}
	if skipTable {
		if budget != nil {
			*budget -= nz
			if *budget < 0 {
				return huffTree{}, common.Errorf(common.ErrLimit, "vp8l: Huffman tables too large")
			}
		}
		return huffTree{}, nil
	}
	rb := maxLen
	if rb > rootBits {
		rb = rootBits
	}
	var next [maxAllowedCode + 2]int
	code := 0
	for l := 1; l <= maxAllowedCode; l++ {
		code = (code + count[l-1]) << 1
		next[l] = code
	}
	// First pass: canonical codes (bit-reversed) and second-level sizes.
	codes := make([]uint16, len(lengths))
	var subMax [1 << rootBits]uint8
	rootMask := 1<<rb - 1
	for s, l := range lengths {
		if l == 0 {
			continue
		}
		c := next[l]
		next[l]++
		r := reverse(c, int(l))
		codes[s] = uint16(r)
		if int(l) > rb {
			ri := r & rootMask
			if d := uint8(int(l) - rb); d > subMax[ri] {
				subMax[ri] = d
			}
		}
	}
	size := 1 << rb
	for ri := 0; ri < 1<<rb; ri++ {
		if subMax[ri] != 0 {
			size += 1 << subMax[ri]
		}
	}
	if budget != nil {
		*budget -= size
		if *budget < 0 {
			return huffTree{}, common.Errorf(common.ErrLimit, "vp8l: Huffman tables too large")
		}
	}
	t := make([]hentry, size)
	off := 1 << rb
	for ri := 0; ri < 1<<rb; ri++ {
		if subMax[ri] != 0 {
			t[ri] = hentry{val: uint16(off), bits: uint8(rb), sub: subMax[ri]}
			off += 1 << subMax[ri]
		}
	}
	for s, l := range lengths {
		if l == 0 {
			continue
		}
		r := int(codes[s])
		if int(l) <= rb {
			for k := r; k < 1<<rb; k += 1 << l {
				t[k] = hentry{val: uint16(s), bits: l}
			}
			continue
		}
		root := t[r&rootMask]
		base := int(root.val)
		step := 1 << (int(l) - rb)
		for k := r >> rb; k < 1<<root.sub; k += step {
			t[base+k] = hentry{val: uint16(s), bits: uint8(int(l) - rb)}
		}
	}
	return huffTree{t: t, rootBits: uint8(rb)}, nil
}

func reverse(c, n int) int {
	r := 0
	for i := 0; i < n; i++ {
		r = r<<1 | c&1
		c >>= 1
	}
	return r
}

// readCode reads one prefix code over an alphabet of the given size.
func (d *decoder) readCode(alphabet int, lengths []uint8, budget *int, skipTable bool) (huffTree, error) {
	br := &d.br
	lengths = lengths[:alphabet]
	for i := range lengths {
		lengths[i] = 0
	}
	if br.read(1) == 1 { // simple code
		if d.st != nil {
			d.st.simpleCodes++
		}
		nsym := br.read(1) + 1
		first8 := br.read(1)
		s0 := int(br.read(1 + 7*uint(first8)))
		if s0 < alphabet {
			lengths[s0] = 1
		}
		if nsym == 2 {
			s1 := int(br.read(8))
			if s1 < alphabet {
				lengths[s1] = 1
			}
		}
	} else {
		var clLengths [codeLengthCodes]uint8
		n := int(br.read(4)) + 4
		for i := 0; i < n; i++ {
			clLengths[codeLengthCodeOrder[i]] = uint8(br.read(3))
		}
		clTree, err := buildTree(clLengths[:], nil)
		if err != nil {
			return huffTree{}, err
		}
		maxSymbol := alphabet
		if br.read(1) == 1 {
			nbits := 2 + 2*uint(br.read(3))
			maxSymbol = 2 + int(br.read(nbits))
			if maxSymbol > alphabet {
				return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: max_symbol %d > %d", maxSymbol, alphabet)
			}
		}
		prev := uint8(8)
		sym := 0
		for sym < alphabet {
			if maxSymbol == 0 {
				break
			}
			maxSymbol--
			if br.overrun() {
				return huffTree{}, common.Errorf(common.ErrTruncated, "vp8l: code lengths")
			}
			cl := br.readSym(&clTree)
			if cl < 16 {
				lengths[sym] = uint8(cl)
				sym++
				if cl != 0 {
					prev = uint8(cl)
				}
				continue
			}
			var extra uint
			var rep int
			var val uint8
			switch cl {
			case 16:
				extra, rep, val = 2, 3, prev
			case 17:
				extra, rep, val = 3, 3, 0
			default:
				extra, rep, val = 7, 11, 0
			}
			rep += int(br.read(extra))
			if sym+rep > alphabet {
				return huffTree{}, common.Errorf(common.ErrFormat, "vp8l: code length repeat overflows")
			}
			for ; rep > 0; rep-- {
				lengths[sym] = val
				sym++
			}
		}
	}
	if br.overrun() {
		return huffTree{}, common.Errorf(common.ErrTruncated, "vp8l: prefix code")
	}
	return buildTreeOpt(lengths, budget, skipTable)
}

// group is the set of five prefix codes used for a region.
type group [5]huffTree

const (
	green = iota
	red
	blue
	alpha
	dist
)

// ---------------------------------------------------------------------------
// Decoder.

type transform struct {
	typ   int
	bits  uint
	xsize int // width before this transform was applied (decode side)
	data  []uint32
}

type decoder struct {
	br         bitReader
	width      int
	height     int
	transforms []transform
	seen       uint
	budget     int // remaining Huffman table entries
	lengths    []uint8
	st         *stats // test-only instrumentation
}

// stats records which bitstream features were used (tests only).
type stats struct {
	transforms  [4]int
	bundleBits  [4]int
	cache       int
	metaGroups  int
	simpleCodes int
	shortDist   int
	longDist    int
	predModes   [16]int
}

// DecodeHeader parses the 5-byte VP8L header.
func DecodeHeader(data []byte) (w, h int, hasAlpha bool, err error) {
	if len(data) < 5 {
		return 0, 0, false, common.Errorf(common.ErrTruncated, "vp8l: short header")
	}
	if data[0] != signature {
		return 0, 0, false, common.Errorf(common.ErrFormat, "vp8l: bad signature")
	}
	v := uint32(data[1]) | uint32(data[2])<<8 | uint32(data[3])<<16 | uint32(data[4])<<24
	w = int(v&0x3fff) + 1
	h = int(v>>14&0x3fff) + 1
	hasAlpha = v>>28&1 == 1
	if v>>29 != 0 {
		return 0, 0, false, common.Errorf(common.ErrFormat, "vp8l: bad version %d", v>>29)
	}
	return w, h, hasAlpha, nil
}

func subSample(size int, bits uint) int {
	return (size + 1<<bits - 1) >> bits
}

func newDecoder(data []byte, w, h int) *decoder {
	px := int64(w) * int64(h)
	// Huffman table budget: generous for legitimate files, bounded for
	// hostile ones (each table entry is 4 bytes).
	budget := int64(1<<21) + px
	if budget > 1<<25 {
		budget = 1 << 25
	}
	return &decoder{
		br:      bitReader{data: data},
		width:   w,
		height:  h,
		budget:  int(budget),
		lengths: make([]uint8, numLiteralCodes+numLengthCodes+1<<maxCacheBits),
	}
}

// Decode decodes a complete VP8L bitstream (with its 5-byte header) into an
// NRGBA image. On truncation it returns the rows decoded so far (the rest
// transparent) together with an error wrapping common.ErrTruncated.
func Decode(data []byte, l common.Limits) (*image.NRGBA, error) {
	w, h, _, err := DecodeHeader(data)
	if err != nil {
		return nil, err
	}
	if err := common.CheckDims(w, h, l); err != nil {
		return nil, err
	}
	d := newDecoder(data[5:], w, h)
	pix, rows, err := d.decodeMain()
	if pix == nil {
		return nil, err
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	n := rows * w
	if n > len(pix) {
		n = len(pix)
	}
	out := img.Pix
	for i, p := range pix[:n] {
		o := out[4*i : 4*i+4 : 4*i+4]
		o[0] = uint8(p >> 16)
		o[1] = uint8(p >> 8)
		o[2] = uint8(p)
		o[3] = uint8(p >> 24)
	}
	return img, err
}

// DecodeAlpha decodes a header-less VP8L stream of the given size (the
// ALPH chunk's lossless mode) and returns the green channel, w*h bytes. On
// truncation it returns the decoded rows (rest zero) with ErrTruncated.
func DecodeAlpha(data []byte, w, h int, l common.Limits) ([]byte, error) {
	if err := common.CheckDims(w, h, l); err != nil {
		return nil, err
	}
	d := newDecoder(data, w, h)
	pix, rows, err := d.decodeMain()
	if pix == nil {
		return nil, err
	}
	out := make([]byte, w*h)
	n := rows * w
	if n > len(pix) {
		n = len(pix)
	}
	for i, p := range pix[:n] {
		out[i] = uint8(p >> 8)
	}
	return out, err
}

// decodeMain decodes the level-0 image stream. It returns the final ARGB
// pixels (width*height), the number of complete rows, and an error. pix is
// nil when nothing displayable was decoded.
func (d *decoder) decodeMain() (pix []uint32, rows int, err error) {
	xsize := d.width
	br := &d.br
	for br.read(1) == 1 {
		if len(d.transforms) >= 4 {
			return nil, 0, common.Errorf(common.ErrFormat, "vp8l: too many transforms")
		}
		if xsize, err = d.readTransform(xsize); err != nil {
			return nil, 0, err
		}
	}
	if br.overrun() {
		return nil, 0, common.Errorf(common.ErrTruncated, "vp8l: transforms")
	}
	data, decoded, err := d.decodeImageStream(xsize, d.height, true)
	if data == nil {
		return nil, 0, err
	}
	rows = decoded / xsize
	if rows == 0 {
		if err == nil {
			err = common.Errorf(common.ErrFormat, "vp8l: no rows")
		}
		return nil, 0, err
	}
	if decoded < len(data) {
		// Clear the partially decoded row and everything after it so the
		// inverse transforms operate on a well-defined buffer.
		for i := rows * xsize; i < len(data); i++ {
			data[i] = 0
		}
	}
	// Apply inverse transforms in reverse order.
	for i := len(d.transforms) - 1; i >= 0; i-- {
		t := &d.transforms[i]
		data = t.inverse(data, d.height)
	}
	return data, rows, err
}

func (d *decoder) readTransform(xsize int) (int, error) {
	br := &d.br
	typ := int(br.read(2))
	if d.seen&(1<<uint(typ)) != 0 {
		return 0, common.Errorf(common.ErrFormat, "vp8l: repeated transform %d", typ)
	}
	d.seen |= 1 << uint(typ)
	t := transform{typ: typ, xsize: xsize}
	switch typ {
	case predictorTransform, crossColorTransform:
		t.bits = uint(br.read(3)) + 2
		data, n, err := d.decodeImageStream(subSample(xsize, t.bits), subSample(d.height, t.bits), false)
		if err != nil {
			return 0, err
		}
		if n != len(data) {
			return 0, common.Errorf(common.ErrTruncated, "vp8l: transform data")
		}
		t.data = data
	case colorIndexingTransform:
		ncolors := int(br.read(8)) + 1
		switch {
		case ncolors > 16:
			t.bits = 0
		case ncolors > 4:
			t.bits = 1
		case ncolors > 2:
			t.bits = 2
		default:
			t.bits = 3
		}
		data, n, err := d.decodeImageStream(ncolors, 1, false)
		if err != nil {
			return 0, err
		}
		if n != len(data) {
			return 0, common.Errorf(common.ErrTruncated, "vp8l: color table")
		}
		pal := make([]uint32, 1<<(8>>t.bits))
		var prev uint32
		for i, c := range data {
			if i >= len(pal) {
				break
			}
			// Per-component delta coding.
			c = (c&0xff00ff00+prev&0xff00ff00)&0xff00ff00 | (c&0x00ff00ff+prev&0x00ff00ff)&0x00ff00ff
			pal[i] = c
			prev = c
		}
		t.data = pal
		xsize = subSample(xsize, t.bits)
	case subtractGreenTransform:
	}
	d.transforms = append(d.transforms, t)
	if d.st != nil {
		d.st.transforms[typ]++
		if typ == colorIndexingTransform {
			d.st.bundleBits[t.bits]++
		}
		if typ == predictorTransform {
			for _, m := range t.data {
				d.st.predModes[m>>8&0xf]++
			}
		}
	}
	return xsize, nil
}

// decodeImageStream decodes an entropy-coded image of xsize*ysize pixels.
// level0 enables meta prefix codes. It returns the pixel buffer, the number
// of pixels decoded (less than len on truncation) and an error. On a
// truncation of the pixel data the (partial) buffer is still returned.
func (d *decoder) decodeImageStream(xsize, ysize int, level0 bool) ([]uint32, int, error) {
	br := &d.br
	n, ok := common.MulSize(xsize, ysize)
	if !ok || n <= 0 {
		return nil, 0, common.Errorf(common.ErrFormat, "vp8l: bad image size")
	}
	cacheBits := uint(0)
	if br.read(1) == 1 {
		cacheBits = uint(br.read(4))
		if cacheBits < 1 || cacheBits > maxCacheBits {
			return nil, 0, common.Errorf(common.ErrFormat, "vp8l: color cache bits %d", cacheBits)
		}
	}
	var meta []uint32
	metaBits := uint(0)
	metaXsize := 0
	numGroups := 1
	if level0 && br.read(1) == 1 {
		metaBits = uint(br.read(3)) + 2
		metaXsize = subSample(xsize, metaBits)
		m, cnt, err := d.decodeImageStream(metaXsize, subSample(ysize, metaBits), false)
		if err != nil {
			return nil, 0, err
		}
		if cnt != len(m) {
			return nil, 0, common.Errorf(common.ErrTruncated, "vp8l: meta image")
		}
		for i, v := range m {
			g := v >> 8 & 0xffff
			m[i] = g
			if int(g) >= numGroups {
				numGroups = int(g) + 1
			}
		}
		meta = m
	}
	if br.overrun() {
		return nil, 0, common.Errorf(common.ErrTruncated, "vp8l: header")
	}
	if d.st != nil {
		if cacheBits > 0 {
			d.st.cache++
		}
		if numGroups > 1 {
			d.st.metaGroups++
		}
	}
	// Map referenced groups to dense indices; unreferenced groups are
	// parsed and validated but not kept.
	var mapping []int32
	numUsed := 1
	if meta != nil {
		mapping = make([]int32, numGroups)
		for i := range mapping {
			mapping[i] = -1
		}
		numUsed = 0
		for i, g := range meta {
			if mapping[g] < 0 {
				mapping[g] = int32(numUsed)
				numUsed++
			}
			meta[i] = uint32(mapping[g])
		}
	}
	groups := make([]group, numUsed)
	alphabets := [5]int{numLiteralCodes + numLengthCodes, numLiteralCodes, numLiteralCodes, numLiteralCodes, numDistanceCodes}
	if cacheBits > 0 {
		alphabets[0] += 1 << cacheBits
	}
	for gi := 0; gi < numGroups; gi++ {
		var dst *group
		if mapping == nil {
			dst = &groups[0]
		} else if m := mapping[gi]; m >= 0 {
			dst = &groups[m]
		}
		for j := 0; j < 5; j++ {
			t, err := d.readCode(alphabets[j], d.lengths, &d.budget, dst == nil)
			if err != nil {
				return nil, 0, err
			}
			if dst != nil {
				dst[j] = t
			}
		}
	}

	var cache []uint32
	cacheShift := uint(32 - cacheBits)
	if cacheBits > 0 {
		cache = make([]uint32, 1<<cacheBits)
	}
	data := make([]uint32, n)
	mask := -1
	if meta != nil {
		mask = 1<<metaBits - 1
	}
	lenLimit := numLiteralCodes + numLengthCodes
	cacheLimit := lenLimit + len(cache)
	g := &groups[0]
	pos, x, y := 0, 0, 0
	groupAt := func(x, y int) *group {
		if meta == nil {
			return &groups[0]
		}
		return &groups[meta[(y>>metaBits)*metaXsize+(x>>metaBits)]]
	}
	insert := func(p uint32) {
		cache[(0x1e35a7bd*p)>>cacheShift] = p
	}
	for pos < n {
		if x&mask == 0 {
			g = groupAt(x, y)
		}
		if br.overrun() {
			return data, pos, common.Errorf(common.ErrTruncated, "vp8l: pixel data")
		}
		code := br.readSym(&g[green])
		switch {
		case code < numLiteralCodes:
			r := br.readSym(&g[red])
			b := br.readSym(&g[blue])
			a := br.readSym(&g[alpha])
			p := uint32(a)<<24 | uint32(r)<<16 | uint32(code)<<8 | uint32(b)
			data[pos] = p
			if cache != nil {
				insert(p)
			}
			pos++
			x++
			if x >= xsize {
				x = 0
				y++
			}
		case code < lenLimit:
			length := d.prefixValue(code - numLiteralCodes)
			dsym := br.readSym(&g[dist])
			dcode := d.prefixValue(dsym)
			var distance int
			if d.st != nil {
				if dcode > 120 {
					d.st.longDist++
				} else {
					d.st.shortDist++
				}
			}
			if dcode > 120 {
				distance = dcode - 120
			} else {
				dm := distanceMap[dcode-1]
				distance = int(dm[1])*xsize + int(dm[0])
				if distance < 1 {
					distance = 1
				}
			}
			if br.overrun() {
				return data, pos, common.Errorf(common.ErrTruncated, "vp8l: pixel data")
			}
			if distance > pos || length > n-pos {
				return data, pos, common.Errorf(common.ErrFormat, "vp8l: invalid backward reference")
			}
			src := data[pos-distance : pos-distance+length]
			dst := data[pos : pos+length]
			if distance >= length {
				copy(dst, src)
			} else {
				for i := range dst {
					dst[i] = data[pos-distance+i]
				}
			}
			if cache != nil {
				for _, p := range dst {
					insert(p)
				}
			}
			pos += length
			x += length
			for x >= xsize {
				x -= xsize
				y++
			}
			if pos < n && x&mask != 0 {
				g = groupAt(x, y)
			}
		case code < cacheLimit:
			p := cache[code-lenLimit]
			data[pos] = p
			insert(p)
			pos++
			x++
			if x >= xsize {
				x = 0
				y++
			}
		default:
			return data, pos, common.Errorf(common.ErrFormat, "vp8l: invalid green symbol")
		}
	}
	if br.overrun() {
		// The final symbols were decoded from zero padding: the last pixels
		// are unreliable. Report truncation but keep complete rows.
		return data, n - 1, common.Errorf(common.ErrTruncated, "vp8l: pixel data")
	}
	return data, n, nil
}

// prefixValue decodes an LZ77 length or distance prefix code (1-based).
func (d *decoder) prefixValue(sym int) int {
	if sym < 4 {
		return sym + 1
	}
	extra := uint(sym-2) >> 1
	offset := (2 + sym&1) << extra
	return offset + int(d.br.read(extra)) + 1
}

// ---------------------------------------------------------------------------
// Inverse transforms.

func (t *transform) inverse(data []uint32, height int) []uint32 {
	w := t.xsize
	switch t.typ {
	case predictorTransform:
		inversePredictor(data, w, height, t.bits, t.data)
	case crossColorTransform:
		tw := subSample(w, t.bits)
		for y := 0; y < height; y++ {
			row := data[y*w : y*w+w]
			trow := t.data[(y>>t.bits)*tw:]
			for x := range row {
				m := trow[x>>t.bits]
				g2r := int8(m)
				g2b := int8(m >> 8)
				r2b := int8(m >> 16)
				p := row[x]
				gv := int8(p >> 8)
				r := int(p>>16&0xff) + int(int(g2r)*int(gv)>>5)
				r &= 0xff
				b := int(p&0xff) + int(int(g2b)*int(gv)>>5) + int(int(r2b)*int(int8(r))>>5)
				row[x] = p&0xff00ff00 | uint32(r)<<16 | uint32(b&0xff)
			}
		}
	case subtractGreenTransform:
		for i, p := range data {
			g := p >> 8 & 0xff
			r := (p>>16 + g) & 0xff
			b := (p + g) & 0xff
			data[i] = p&0xff00ff00 | r<<16 | b
		}
	case colorIndexingTransform:
		pal := t.data
		if t.bits == 0 {
			for i, p := range data {
				data[i] = pal[p>>8&0xff]
			}
			return data
		}
		pw := subSample(w, t.bits)
		out := make([]uint32, w*height)
		bpp := uint(8) >> t.bits
		pmask := uint32(1)<<bpp - 1
		xmask := 1<<t.bits - 1
		for y := 0; y < height; y++ {
			src := data[y*pw : y*pw+pw]
			dst := out[y*w : y*w+w]
			for x := range dst {
				g := src[x>>t.bits] >> 8 & 0xff
				idx := g >> (uint(x&xmask) * bpp) & pmask
				dst[x] = pal[idx]
			}
		}
		return out
	}
	return data
}

func average2(a, b uint32) uint32 {
	return (((a ^ b) & 0xfefefefe) >> 1) + (a & b)
}

func clip255(v int) uint32 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint32(v)
}

func clampAddSubtractFull(a, b, c uint32) uint32 {
	var out uint32
	for s := uint(0); s < 32; s += 8 {
		v := int(a>>s&0xff) + int(b>>s&0xff) - int(c>>s&0xff)
		out |= clip255(v) << s
	}
	return out
}

func clampAddSubtractHalf(a, b uint32) uint32 {
	var out uint32
	for s := uint(0); s < 32; s += 8 {
		av := int(a >> s & 0xff)
		bv := int(b >> s & 0xff)
		out |= clip255(av+(av-bv)/2) << s
	}
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func selectPred(l, t, tl uint32) uint32 {
	pl, pt := 0, 0
	for s := uint(0); s < 32; s += 8 {
		lv := int(l >> s & 0xff)
		tv := int(t >> s & 0xff)
		tlv := int(tl >> s & 0xff)
		pl += absInt(tv - tlv) // |p - L| where p = L + T - TL
		pt += absInt(lv - tlv) // |p - T|
	}
	if pl < pt {
		return l
	}
	return t
}

func addPixels(a, b uint32) uint32 {
	return (a&0xff00ff00+b&0xff00ff00)&0xff00ff00 | (a&0x00ff00ff+b&0x00ff00ff)&0x00ff00ff
}

func inversePredictor(data []uint32, w, h int, bits uint, modes []uint32) {
	if len(data) < w*h || w <= 0 {
		return
	}
	// First row.
	data[0] = addPixels(data[0], 0xff000000)
	for x := 1; x < w; x++ {
		data[x] = addPixels(data[x], data[x-1])
	}
	tw := subSample(w, bits)
	for y := 1; y < h; y++ {
		row := y * w
		data[row] = addPixels(data[row], data[row-w])
		mrow := modes[(y>>bits)*tw:]
		for x := 1; x < w; x++ {
			i := row + x
			mode := mrow[x>>bits] >> 8 & 0xf
			L := data[i-1]
			var p uint32
			switch mode {
			case 0:
				p = 0xff000000
			case 1:
				p = L
			case 2:
				p = data[i-w]
			case 3:
				p = data[i-w+1]
			case 4:
				p = data[i-w-1]
			case 5:
				p = average2(average2(L, data[i-w+1]), data[i-w])
			case 6:
				p = average2(L, data[i-w-1])
			case 7:
				p = average2(L, data[i-w])
			case 8:
				p = average2(data[i-w-1], data[i-w])
			case 9:
				p = average2(data[i-w], data[i-w+1])
			case 10:
				p = average2(average2(L, data[i-w-1]), average2(data[i-w], data[i-w+1]))
			case 11:
				p = selectPred(L, data[i-w], data[i-w-1])
			case 12:
				p = clampAddSubtractFull(L, data[i-w], data[i-w-1])
			case 13:
				p = clampAddSubtractHalf(average2(L, data[i-w]), data[i-w-1])
			default:
				p = 0xff000000
			}
			data[i] = addPixels(data[i], p)
		}
	}
}

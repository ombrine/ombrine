// Package brotli implements a pure-Go decoder for the Brotli compressed data
// format (RFC 7932): Decode for whole in-memory streams and Reader for
// incremental decoding (reader.go), both with a caller supplied cap on
// the decompressed size. It is used by netload for the "br"
// Content-Encoding; gfx/text keeps its own copy (whole streams only) for
// WOFF2 (see README.md).
package brotli

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

//go:embed dictionary.bin
var dictionary []byte

const dictionarySHA256 = "20e42eb1b511c21806d4d227d07e5dd06877d8ce7b3a817f378f313653f35c70"

var (
	// ErrFormat reports a malformed stream.
	ErrFormat = errors.New("brotli: invalid stream")
	// ErrTruncated reports a stream that ends before its last meta-block.
	ErrTruncated = errors.New("brotli: truncated stream")
	// ErrTooLarge reports that decoding would exceed the caller's size cap.
	ErrTooLarge = errors.New("brotli: decompressed data exceeds size limit")
)

var dictSizeBits = [25]uint{0, 0, 0, 0, 10, 10, 11, 11, 10, 10, 10, 10, 10, 9, 9, 8, 7, 7, 8, 7, 7, 6, 6, 5, 5}
var dictOffsets = [25]int{0, 0, 0, 0, 0, 4096, 9216, 21504, 35840, 44032, 53248, 63488, 74752, 87040, 93696, 100864, 104704, 106752, 108928, 113536, 115968, 118528, 119872, 121280, 122016}

func init() {
	sum := sha256.Sum256(dictionary)
	if len(dictionary) != 122784 || hex.EncodeToString(sum[:]) != dictionarySHA256 {
		panic("brotli: embedded static dictionary is corrupt")
	}
}

type transform struct {
	prefix string
	kind   uint8
	suffix string
}

// Decode decompresses a complete RFC 7932 stream. It returns an error if
// the output would exceed maxSize bytes or the stream is malformed or
// truncated.
func Decode(src []byte, maxSize int) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("%w (internal: %v)", ErrFormat, r)
		}
	}()
	if maxSize < 0 {
		maxSize = 0
	}
	d := &decoder{br: bitReader{src: src}, maxSize: maxSize}
	if err := d.run(); err != nil {
		return nil, err
	}
	return d.out, nil
}

// ---------------------------------------------------------------------------
// Bit reader

type bitReader struct {
	src   []byte
	pos   int // virtual byte position (may run past len(src) by padding)
	val   uint64
	nbits uint
	pad   int // zero bytes loaded past the end of the input

	// Streaming input (Reader): src is a window of the input that refill
	// replaces; r == nil means src is the whole input.
	r   io.Reader
	buf []byte
	eof bool  // r has no more data
	err error // read error from r (not io.EOF)
}

// fill loads input bytes until val holds more than 56 bits. Past the end
// of the input it loads zero padding (overrun reports consuming it). In
// streaming mode it stops at the end of the buffered input once val holds
// at least need bits, so it never waits for input that is not needed yet
// (a flushed prefix of a stream decodes before the rest arrives).
func (br *bitReader) fill(need uint) {
	for br.nbits <= 56 {
		var b byte
		switch {
		case br.pos < len(br.src):
			b = br.src[br.pos]
			br.pos++
		case br.r == nil:
			br.pos++
			br.pad++
		default:
			if br.nbits >= need {
				return
			}
			if br.refill() {
				continue
			}
			br.pad++
		}
		br.val |= uint64(b) << br.nbits
		br.nbits += 8
	}
}

// refill reads the next piece of a streamed input into src; false at the
// end of the input (or on a read error, kept in err).
func (br *bitReader) refill() bool {
	if br.r == nil || br.eof {
		return false
	}
	if br.buf == nil {
		br.buf = make([]byte, readBufSize)
	}
	for tries := 0; tries < 100; tries++ {
		n, err := br.r.Read(br.buf)
		if err != nil {
			br.eof = true
			if err != io.EOF {
				br.err = err
			}
		}
		if n > 0 {
			br.src, br.pos = br.buf[:n], 0
			return true
		}
		if br.eof {
			return false
		}
	}
	br.eof, br.err = true, io.ErrNoProgress
	return false
}

// drained reports whether a streamed input has no buffered byte left
// (the next refill may block).
func (br *bitReader) drained() bool { return br.r != nil && br.pos >= len(br.src) }

// bitPos returns the number of bits consumed so far.
func (br *bitReader) bitPos() int { return br.pos*8 - int(br.nbits) }

// overrun reports whether more bits were consumed than the input holds.
func (br *bitReader) overrun() bool {
	if br.r == nil {
		return br.bitPos() > len(br.src)*8
	}
	return br.pad*8 > int(br.nbits)
}

func (br *bitReader) read(n uint) uint32 {
	if n == 0 {
		return 0
	}
	if br.nbits < n {
		br.fill(n)
	}
	v := uint32(br.val & (1<<n - 1))
	br.val >>= n
	br.nbits -= n
	return v
}

func (br *bitReader) peek(n uint) uint32 {
	if br.nbits < n {
		br.fill(n)
	}
	return uint32(br.val & (1<<n - 1))
}

func (br *bitReader) skip(n uint) {
	br.val >>= n
	br.nbits -= n
}

// alignZero skips to the next byte boundary; the padding must be zero.
func (br *bitReader) alignZero() bool {
	return br.read(br.nbits%8) == 0
}

// seekByte resets the reader to an absolute byte position (must be aligned).
func (br *bitReader) seekByte(p int) {
	br.pos = p
	br.val = 0
	br.nbits = 0
	br.pad = 0
}

// takeAligned returns up to n input bytes at a byte boundary: first the
// whole bytes held in val, then buffered input, refilling (blocking) only
// when nothing is buffered. It returns nil at the end of the input. The
// slice is valid until the next call.
func (br *bitReader) takeAligned(n int, tmp *[8]byte) []byte {
	if real := int(br.nbits/8) - br.pad; br.nbits >= 8 && real > 0 {
		k := min(n, real)
		for i := 0; i < k; i++ {
			tmp[i] = byte(br.val)
			br.val >>= 8
			br.nbits -= 8
		}
		return tmp[:k]
	}
	if br.pad > 0 {
		return nil
	}
	if br.pos >= len(br.src) && !br.refill() {
		return nil
	}
	k := min(n, len(br.src)-br.pos)
	s := br.src[br.pos : br.pos+k]
	br.pos += k
	return s
}

// ---------------------------------------------------------------------------
// Prefix codes

const rootBits = 8
const maxCodeLen = 15

type huffman struct {
	single int32 // >=0: the code has one symbol, encoded with zero bits
	table  [1 << rootBits]uint32
	count  [maxCodeLen + 1]uint16
	syms   []uint16
}

// build constructs the decoder from per-symbol code lengths (0 = unused).
func (h *huffman) build(lengths []uint8) error {
	h.single = -1
	h.count = [maxCodeLen + 1]uint16{}
	n := 0
	last := 0
	for s, l := range lengths {
		if l > maxCodeLen {
			return ErrFormat
		}
		if l != 0 {
			h.count[l]++
			n++
			last = s
		}
	}
	if n == 0 {
		return ErrFormat
	}
	if n == 1 {
		h.single = int32(last)
		return nil
	}
	// Kraft check: must not be over-subscribed.
	left := 1
	for l := 1; l <= maxCodeLen; l++ {
		left <<= 1
		left -= int(h.count[l])
		if left < 0 {
			return ErrFormat
		}
	}
	var offs [maxCodeLen + 2]int
	for l := 1; l <= maxCodeLen; l++ {
		offs[l+1] = offs[l] + int(h.count[l])
	}
	if cap(h.syms) >= n {
		h.syms = h.syms[:n]
	} else {
		h.syms = make([]uint16, n)
	}
	for s, l := range lengths {
		if l != 0 {
			h.syms[offs[l]] = uint16(s)
			offs[l]++
		}
	}
	for i := range h.table {
		h.table[i] = 0
	}
	code := 0
	idx := 0
	for l := 1; l <= maxCodeLen; l++ {
		for k := 0; k < int(h.count[l]); k++ {
			if l <= rootBits {
				rev := reverseBits(uint32(code), uint(l))
				e := uint32(h.syms[idx])<<8 | uint32(l)
				for j := rev; j < 1<<rootBits; j += 1 << uint(l) {
					h.table[j] = e
				}
			}
			code++
			idx++
		}
		code <<= 1
	}
	return nil
}

func reverseBits(v uint32, n uint) uint32 {
	var r uint32
	for i := uint(0); i < n; i++ {
		r = r<<1 | v&1
		v >>= 1
	}
	return r
}

// decode reads one symbol. It returns -1 on an invalid (incomplete) code.
func (h *huffman) decode(br *bitReader) int {
	if h.single >= 0 {
		return int(h.single)
	}
	if br.nbits < maxCodeLen {
		br.fill(0)
	}
	e := h.table[br.val&(1<<rootBits-1)]
	if l := e & 0xff; l != 0 && uint(l) <= br.nbits {
		br.skip(uint(l))
		return int(e >> 8)
	}
	if br.nbits < maxCodeLen {
		// streaming: the code continues in input not buffered yet
		br.fill(maxCodeLen)
		e = h.table[br.val&(1<<rootBits-1)]
		if l := e & 0xff; l != 0 {
			br.skip(uint(l))
			return int(e >> 8)
		}
	}
	// Slow canonical decode, bit by bit (MSB of code first).
	code, first, index := 0, 0, 0
	v := br.val
	for l := 1; l <= maxCodeLen; l++ {
		code |= int(v & 1)
		v >>= 1
		cnt := int(h.count[l])
		if code-first < cnt {
			br.skip(uint(l))
			return int(h.syms[index+code-first])
		}
		index += cnt
		first += cnt
		first <<= 1
		code <<= 1
	}
	return -1
}

var codeLengthOrder = [18]int{1, 2, 3, 4, 0, 5, 17, 6, 16, 7, 8, 9, 10, 11, 12, 13, 14, 15}
var clPrefixLen = [16]uint8{2, 2, 2, 3, 2, 2, 2, 4, 2, 2, 2, 3, 2, 2, 2, 4}
var clPrefixVal = [16]uint8{0, 4, 3, 2, 0, 4, 3, 1, 0, 4, 3, 2, 0, 4, 3, 5}

func bitLength(n int) uint {
	b := uint(0)
	for n > 0 {
		b++
		n >>= 1
	}
	return b
}

// readPrefixCode reads a prefix code over an alphabet of the given size.
func (d *decoder) readPrefixCode(h *huffman, alphabetSize int) error {
	br := &d.br
	lengths := d.lenBuf[:alphabetSize]
	for i := range lengths {
		lengths[i] = 0
	}
	hskip := br.read(2)
	if hskip == 1 {
		// Simple prefix code.
		nsym := int(br.read(2)) + 1
		bits := bitLength(alphabetSize - 1)
		var syms [4]int
		for i := 0; i < nsym; i++ {
			s := int(br.read(bits))
			if s >= alphabetSize {
				return ErrFormat
			}
			for j := 0; j < i; j++ {
				if syms[j] == s {
					return ErrFormat
				}
			}
			syms[i] = s
		}
		switch nsym {
		case 1:
			lengths[syms[0]] = 1 // single symbol, zero bits; build handles n==1
		case 2:
			lengths[syms[0]], lengths[syms[1]] = 1, 1
		case 3:
			lengths[syms[0]], lengths[syms[1]], lengths[syms[2]] = 1, 2, 2
		case 4:
			if br.read(1) == 0 {
				for i := 0; i < 4; i++ {
					lengths[syms[i]] = 2
				}
			} else {
				lengths[syms[0]], lengths[syms[1]], lengths[syms[2]], lengths[syms[3]] = 1, 2, 3, 3
			}
		}
		if br.overrun() {
			return ErrTruncated
		}
		return h.build(lengths)
	}
	// Complex prefix code.
	var clLens [18]uint8
	space := 32
	num := 0
	for i := int(hskip); i < 18; i++ {
		p := br.peek(4)
		l := clPrefixLen[p]
		br.skip(uint(l))
		v := clPrefixVal[p]
		clLens[codeLengthOrder[i]] = v
		if v != 0 {
			space -= 32 >> v
			num++
			if space <= 0 {
				break
			}
		}
	}
	if !(num == 1 || space == 0) {
		return ErrFormat
	}
	var clh huffman
	if err := clh.build(clLens[:]); err != nil {
		return err
	}
	symbol := 0
	prevLen := uint8(8)
	repeat := 0
	repeatLen := uint8(0)
	sp := 32768
	for symbol < alphabetSize && sp > 0 {
		if br.overrun() {
			return ErrTruncated
		}
		c := clh.decode(br)
		if c < 0 {
			return ErrFormat
		}
		if c < 16 {
			repeat = 0
			lengths[symbol] = uint8(c)
			if c != 0 {
				prevLen = uint8(c)
				sp -= 32768 >> uint(c)
			}
			symbol++
			continue
		}
		var extraBits uint = 2
		newLen := uint8(0)
		if c == 16 {
			newLen = prevLen
		} else {
			extraBits = 3
		}
		if repeatLen != newLen {
			repeat = 0
			repeatLen = newLen
		}
		oldRepeat := repeat
		if repeat > 0 {
			repeat -= 2
			repeat <<= extraBits
		}
		repeat += int(br.read(extraBits)) + 3
		delta := repeat - oldRepeat
		if symbol+delta > alphabetSize {
			return ErrFormat
		}
		for k := 0; k < delta; k++ {
			lengths[symbol+k] = newLen
		}
		if newLen != 0 {
			sp -= delta << (15 - newLen)
		}
		symbol += delta
	}
	if sp != 0 {
		return ErrFormat
	}
	if br.overrun() {
		return ErrTruncated
	}
	return h.build(lengths)
}

// ---------------------------------------------------------------------------
// Decoder

type blockLenCode struct{ base, extra uint32 }

var blockLenCodes = [26]blockLenCode{
	{1, 2}, {5, 2}, {9, 2}, {13, 2}, {17, 3}, {25, 3}, {33, 3}, {41, 3},
	{49, 4}, {65, 4}, {81, 4}, {97, 4}, {113, 5}, {145, 5}, {177, 5}, {209, 5},
	{241, 6}, {305, 6}, {369, 7}, {497, 8}, {753, 9}, {1265, 10}, {2289, 11}, {4337, 12},
	{8433, 13}, {16625, 24},
}

var insBase = [24]uint32{0, 1, 2, 3, 4, 5, 6, 8, 10, 14, 18, 26, 34, 50, 66, 98, 130, 194, 322, 578, 1090, 2114, 6210, 22594}
var insExtra = [24]uint8{0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 12, 14, 24}
var copyBase = [24]uint32{2, 3, 4, 5, 6, 7, 8, 9, 10, 12, 14, 18, 22, 30, 38, 54, 70, 102, 134, 198, 326, 582, 1094, 2118}
var copyExtra = [24]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 24}

// cell bases for insert-and-copy codes: (insert code base, copy code base)
var cellIns = [11]uint8{0, 0, 0, 0, 8, 8, 0, 16, 8, 16, 16}
var cellCopy = [11]uint8{0, 8, 0, 8, 0, 8, 16, 0, 16, 8, 16}

var distShortIdx = [16]int{0, 1, 2, 3, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1}
var distShortOff = [16]int{0, 0, 0, 0, -1, 1, -2, 2, -3, 3, -1, 1, -2, 2, -3, 3}

type blockState struct {
	ntypes    int
	types     huffman
	counts    huffman
	cur, prev int
	remaining uint32
}

type decoder struct {
	br      bitReader
	out     []byte
	maxSize int
	window  int
	dist    [4]int // dist[0] = last distance
	lenBuf  [704]uint8
}

func (d *decoder) readVarLen256() int {
	br := &d.br
	if br.read(1) == 0 {
		return 1
	}
	n := br.read(3)
	if n == 0 {
		return 2
	}
	return int(1<<n+br.read(uint(n))) + 1
}

func (d *decoder) readBlockLen(h *huffman) (uint32, error) {
	s := h.decode(&d.br)
	if s < 0 || s >= 26 {
		return 0, ErrFormat
	}
	c := blockLenCodes[s]
	return c.base + d.br.read(uint(c.extra)), nil
}

func (d *decoder) readBlockSwitchInfo(b *blockState) error {
	b.ntypes = d.readVarLen256()
	b.cur, b.prev = 0, 1
	b.remaining = 1 << 28
	if b.ntypes >= 2 {
		if err := d.readPrefixCode(&b.types, b.ntypes+2); err != nil {
			return err
		}
		if err := d.readPrefixCode(&b.counts, 26); err != nil {
			return err
		}
		n, err := d.readBlockLen(&b.counts)
		if err != nil {
			return err
		}
		b.remaining = n
	}
	return nil
}

func (d *decoder) switchBlock(b *blockState) error {
	s := b.types.decode(&d.br)
	if s < 0 {
		return ErrFormat
	}
	var t int
	switch s {
	case 0:
		t = b.prev
	case 1:
		t = b.cur + 1
	default:
		t = s - 2
	}
	if t >= b.ntypes {
		t -= b.ntypes
	}
	if t >= b.ntypes || t < 0 {
		return ErrFormat
	}
	b.prev = b.cur
	b.cur = t
	n, err := d.readBlockLen(&b.counts)
	if err != nil {
		return err
	}
	b.remaining = n
	return nil
}

func (d *decoder) readContextMap(size, ntrees int) ([]uint8, error) {
	br := &d.br
	cm := make([]uint8, size)
	if ntrees < 2 {
		return cm, nil
	}
	rleMax := 0
	if br.read(1) == 1 {
		rleMax = int(br.read(4)) + 1
	}
	var h huffman
	if err := d.readPrefixCode(&h, ntrees+rleMax); err != nil {
		return nil, err
	}
	for i := 0; i < size; {
		if br.overrun() {
			return nil, ErrTruncated
		}
		s := h.decode(br)
		if s < 0 {
			return nil, ErrFormat
		}
		switch {
		case s == 0:
			cm[i] = 0
			i++
		case s <= rleMax:
			run := 1<<uint(s) + int(br.read(uint(s)))
			if i+run > size {
				return nil, ErrFormat
			}
			for k := 0; k < run; k++ {
				cm[i+k] = 0
			}
			i += run
		default:
			cm[i] = uint8(s - rleMax)
			i++
		}
	}
	if br.read(1) == 1 {
		// Inverse move-to-front transform.
		var mtf [256]uint8
		for i := range mtf {
			mtf[i] = uint8(i)
		}
		for i, v := range cm {
			idx := int(v)
			val := mtf[idx]
			cm[i] = val
			copy(mtf[1:idx+1], mtf[:idx])
			mtf[0] = val
		}
	}
	for _, v := range cm {
		if int(v) >= ntrees {
			return nil, ErrFormat
		}
	}
	return cm, nil
}

func (d *decoder) run() error {
	br := &d.br
	// Stream header: WBITS.
	var wbits uint
	if br.read(1) == 0 {
		wbits = 16
	} else if n := br.read(3); n != 0 {
		wbits = 17 + uint(n)
	} else if m := br.read(3); m != 0 {
		if m == 1 {
			return ErrFormat // large-window brotli is not RFC 7932
		}
		wbits = 8 + uint(m)
	} else {
		wbits = 17
	}
	d.window = 1<<wbits - 16
	d.dist = [4]int{4, 11, 15, 16}

	for {
		if br.overrun() {
			return ErrTruncated
		}
		isLast := br.read(1) == 1
		if isLast && br.read(1) == 1 {
			// ISLASTEMPTY
			if br.overrun() {
				return ErrTruncated
			}
			return nil
		}
		mnibbles := br.read(2)
		if mnibbles == 3 {
			// Metadata block.
			if br.read(1) != 0 {
				return ErrFormat
			}
			skipBytes := br.read(2)
			skipLen := 0
			for i := uint32(0); i < skipBytes; i++ {
				b := br.read(8)
				if i+1 == skipBytes && skipBytes > 1 && b == 0 {
					return ErrFormat
				}
				skipLen |= int(b) << (8 * i)
			}
			if skipBytes > 0 {
				skipLen++
			}
			if !br.alignZero() {
				return ErrFormat
			}
			if br.overrun() {
				return ErrTruncated
			}
			p := br.bitPos() / 8
			if p+skipLen > len(br.src) {
				return ErrTruncated
			}
			br.seekByte(p + skipLen)
			if isLast {
				return nil
			}
			continue
		}
		nib := uint(mnibbles) + 4
		mlen := 0
		for i := uint(0); i < nib; i++ {
			v := br.read(4)
			if i+1 == nib && nib > 4 && v == 0 {
				return ErrFormat
			}
			mlen |= int(v) << (4 * i)
		}
		mlen++
		if br.overrun() {
			return ErrTruncated
		}
		if len(d.out)+mlen > d.maxSize {
			return ErrTooLarge
		}
		// Reserve the meta-block up front (the size is known and within
		// maxSize): doubling growth capped at maxSize keeps the total
		// allocated across reallocations under 2× the output instead of
		// append's ~5× with its 1.25× steps for large slices.
		if need := len(d.out) + mlen; need > cap(d.out) {
			d.out = append(make([]byte, 0, min(max(2*cap(d.out), need), d.maxSize)), d.out...)
		}
		if !isLast && br.read(1) == 1 {
			// Uncompressed block.
			if !br.alignZero() {
				return ErrFormat
			}
			if br.overrun() {
				return ErrTruncated
			}
			p := br.bitPos() / 8
			if p+mlen > len(br.src) {
				return ErrTruncated
			}
			d.out = append(d.out, br.src[p:p+mlen]...)
			br.seekByte(p + mlen)
			continue
		}
		if err := d.compressedBlock(mlen); err != nil {
			return err
		}
		if isLast {
			return nil
		}
	}
}

func (d *decoder) compressedBlock(mlen int) error {
	br := &d.br
	var bl, bi, bd blockState
	if err := d.readBlockSwitchInfo(&bl); err != nil {
		return err
	}
	if err := d.readBlockSwitchInfo(&bi); err != nil {
		return err
	}
	if err := d.readBlockSwitchInfo(&bd); err != nil {
		return err
	}
	npostfix := uint(br.read(2))
	ndirect := int(br.read(4)) << npostfix
	postfixMask := 1<<npostfix - 1
	modes := make([]uint8, bl.ntypes)
	for i := range modes {
		modes[i] = uint8(br.read(2))
	}
	if br.overrun() {
		return ErrTruncated
	}
	ntreesL := d.readVarLen256()
	cmapL, err := d.readContextMap(64*bl.ntypes, ntreesL)
	if err != nil {
		return err
	}
	ntreesD := d.readVarLen256()
	cmapD, err := d.readContextMap(4*bd.ntypes, ntreesD)
	if err != nil {
		return err
	}
	litTrees := make([]huffman, ntreesL)
	for i := range litTrees {
		if err := d.readPrefixCode(&litTrees[i], 256); err != nil {
			return err
		}
	}
	cmdTrees := make([]huffman, bi.ntypes)
	for i := range cmdTrees {
		if err := d.readPrefixCode(&cmdTrees[i], 704); err != nil {
			return err
		}
	}
	distAlphabet := 16 + ndirect + 48<<npostfix
	distTrees := make([]huffman, ntreesD)
	for i := range distTrees {
		if err := d.readPrefixCode(&distTrees[i], distAlphabet); err != nil {
			return err
		}
	}

	remaining := mlen
	for remaining > 0 {
		if br.overrun() {
			return ErrTruncated
		}
		if bi.remaining == 0 {
			if err := d.switchBlock(&bi); err != nil {
				return err
			}
		}
		bi.remaining--
		cmd := cmdTrees[bi.cur].decode(br)
		if cmd < 0 {
			return ErrFormat
		}
		cell := cmd >> 6
		insCode := int(cellIns[cell]) + (cmd>>3)&7
		copyCode := int(cellCopy[cell]) + cmd&7
		insLen := int(insBase[insCode] + br.read(uint(insExtra[insCode])))
		copyLen := int(copyBase[copyCode] + br.read(uint(copyExtra[copyCode])))
		implicitZero := cell < 2

		if insLen > remaining {
			return ErrFormat
		}
		for k := 0; k < insLen; k++ {
			if bl.remaining == 0 {
				if err := d.switchBlock(&bl); err != nil {
					return err
				}
			}
			bl.remaining--
			var p1, p2 byte
			if n := len(d.out); n > 0 {
				p1 = d.out[n-1]
				if n > 1 {
					p2 = d.out[n-2]
				}
			}
			lut := contextLUT[int(modes[bl.cur])<<9:]
			ctx := lut[p1] | lut[256+int(p2)]
			lit := litTrees[cmapL[bl.cur<<6+int(ctx)]].decode(br)
			if lit < 0 {
				return ErrFormat
			}
			d.out = append(d.out, byte(lit))
			if k&1023 == 1023 && br.overrun() {
				return ErrTruncated
			}
		}
		remaining -= insLen
		if remaining <= 0 {
			break
		}

		var distance int
		dcode := 0
		if !implicitZero {
			if bd.remaining == 0 {
				if err := d.switchBlock(&bd); err != nil {
					return err
				}
			}
			bd.remaining--
			dctx := 3
			if copyLen <= 4 {
				dctx = copyLen - 2
			}
			dcode = distTrees[cmapD[bd.cur<<2+dctx]].decode(br)
			if dcode < 0 {
				return ErrFormat
			}
		}
		switch {
		case dcode < 16:
			distance = d.dist[distShortIdx[dcode]] + distShortOff[dcode]
			if distance <= 0 {
				return ErrFormat
			}
		case dcode < 16+ndirect:
			distance = dcode - 15
		default:
			x := dcode - ndirect - 16
			ndistbits := uint(1 + x>>(npostfix+1))
			hcode := x >> npostfix
			lcode := x & postfixMask
			offset := (2+hcode&1)<<ndistbits - 4
			distance = (offset+int(br.read(ndistbits)))<<npostfix + lcode + ndirect + 1
		}

		maxDist := d.window
		if len(d.out) < maxDist {
			maxDist = len(d.out)
		}
		if distance > maxDist {
			// Static dictionary reference.
			if copyLen < 4 || copyLen > 24 {
				return ErrFormat
			}
			nbits := dictSizeBits[copyLen]
			wordID := distance - maxDist - 1
			idx := wordID & (1<<nbits - 1)
			tid := wordID >> nbits
			if tid >= len(transforms) {
				return ErrFormat
			}
			off := dictOffsets[copyLen] + idx*copyLen
			word := dictionary[off : off+copyLen]
			before := len(d.out)
			d.out = applyTransform(d.out, word, &transforms[tid])
			n := len(d.out) - before
			if n > remaining {
				return ErrFormat
			}
			if len(d.out) > d.maxSize {
				return ErrTooLarge
			}
			remaining -= n
			continue
		}
		if dcode != 0 {
			d.dist[3], d.dist[2], d.dist[1], d.dist[0] = d.dist[2], d.dist[1], d.dist[0], distance
		}
		if copyLen > remaining {
			return ErrFormat
		}
		start := len(d.out) - distance
		if distance >= copyLen {
			d.out = append(d.out, d.out[start:start+copyLen]...)
		} else {
			for k := 0; k < copyLen; k++ {
				d.out = append(d.out, d.out[start+k])
			}
		}
		remaining -= copyLen
	}
	if br.overrun() {
		return ErrTruncated
	}
	return nil
}

func toUpper(p []byte) int {
	if len(p) == 0 {
		return 0
	}
	if p[0] < 0xc0 {
		if p[0] >= 'a' && p[0] <= 'z' {
			p[0] ^= 32
		}
		return 1
	}
	if p[0] < 0xe0 {
		if len(p) > 1 {
			p[1] ^= 32
			return 2
		}
		return 1
	}
	if len(p) > 2 {
		p[2] ^= 5
		return 3
	}
	return len(p)
}

func applyTransform(out, word []byte, t *transform) []byte {
	out = append(out, t.prefix...)
	k := t.kind
	switch {
	case k >= 1 && k <= 9:
		n := len(word) - int(k)
		if n < 0 {
			n = 0
		}
		word = word[:n]
	case k >= 12 && k <= 20:
		n := int(k) - 11
		if n > len(word) {
			n = len(word)
		}
		word = word[n:]
	}
	start := len(out)
	out = append(out, word...)
	w := out[start:]
	switch k {
	case 10:
		toUpper(w)
	case 11:
		for len(w) > 0 {
			w = w[toUpper(w):]
		}
	}
	return append(out, t.suffix...)
}

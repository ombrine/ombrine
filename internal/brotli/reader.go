package brotli

import (
	"fmt"
	"io"
)

// Incremental decoding.
//
// Reader decodes a stream as its input arrives: it returns output as soon
// as it has decoded some and the input read so far is used up, so the
// prefix of a document a server flushed early (a page's <head>) is
// available before the rest arrives, as with compress/flate. Memory is
// bounded by the stream's window (at most 16 MiB, from its header) plus a
// small output buffer, whatever the output size; the total output is
// capped by the caller (decompression bombs fail with ErrTooLarge before
// the output past the cap is produced).
//
// The decoder is a state machine over the RFC 7932 structure: meta-block
// headers and prefix codes are read whole (they are small), while the
// literals and copies of a command and the bytes of an uncompressed
// meta-block are produced in pieces of at most pendMax bytes, so neither a
// long copy nor a 16 MiB uncompressed meta-block is buffered beyond the
// window.

const (
	readBufSize = 16 << 10 // input read size
	pendMax     = 64 << 10 // output decoded ahead of the caller
	ringMin     = 64 << 10 // initial ring size (grows up to the window)
)

// errStreamTruncated is returned when the input ends inside the stream.
// It matches both ErrTruncated and io.ErrUnexpectedEOF.
var errStreamTruncated = fmt.Errorf("%w (%w)", ErrTruncated, io.ErrUnexpectedEOF)

// Reader states.
const (
	stHeader = iota // stream header (window size)
	stMeta          // meta-block header
	stRaw           // bytes of an uncompressed meta-block
	stSkip          // bytes of a metadata block
	stCmd           // next insert-and-copy command
	stIns           // literals of the current command
	stDist          // distance of the current command
	stCopy          // backward copy of the current command
	stDone
)

// Reader is an io.Reader that decompresses a Brotli stream read from an
// underlying reader. It is not safe for concurrent use.
type Reader struct {
	d      decoder // streaming bit reader, distance ring, scratch
	maxOut int64
	total  int64 // bytes produced

	ring    []byte // the last len(ring) bytes produced
	ringMax int    // window + pendMax + slack, set by the header
	w       int    // write index in ring
	pending int    // produced bytes not yet returned (they end at w)

	st     int
	err    error
	isLast bool
	rem    int // bytes left in the current meta-block (stSkip: to skip)

	// the current compressed meta-block
	bl, bi, bd  blockState
	npostfix    uint
	ndirect     int
	postfixMask int
	modes       []uint8
	cmapL       []uint8
	cmapD       []uint8
	litTrees    []huffman
	cmdTrees    []huffman
	distTrees   []huffman

	// the current command
	ins          int // literals left
	copyLen      int
	cpy          int // bytes left to copy
	dist         int
	implicitZero bool
	p1, p2       byte // the last two bytes produced (literal context)

	tmp [8]byte
	dic [64]byte // a transformed dictionary word
}

// NewReader returns a Reader decoding the stream read from r. Reading
// fails with ErrTooLarge once the output would exceed maxSize bytes.
func NewReader(r io.Reader, maxSize int64) *Reader {
	z := &Reader{maxOut: max(maxSize, 0)}
	z.d.br.r = r
	return z
}

// SetLimit changes the output cap (a navigation response that turned
// into a download, netload.Stream.ContinueAsDownload); it never lowers
// the cap below what was already produced.
func (z *Reader) SetLimit(maxSize int64) { z.maxOut = max(maxSize, z.total, 0) }

// Read implements io.Reader. A stream cut short fails with an error that
// matches both ErrTruncated and io.ErrUnexpectedEOF, after the bytes
// decoded before the cut were returned.
func (z *Reader) Read(p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	defer func() {
		if r := recover(); r != nil {
			z.err = fmt.Errorf("%w (internal: %v)", ErrFormat, r)
			z.st = stDone
			n, err = 0, z.err
		}
	}()
	for z.st != stDone && z.err == nil {
		if z.pending > 0 && (z.pending >= len(p) || z.pending >= pendMax || z.d.br.drained()) {
			break
		}
		z.step()
	}
	if z.pending > 0 {
		return z.output(p), nil
	}
	if z.err != nil {
		return 0, z.err
	}
	return 0, io.EOF
}

// output copies pending bytes into p.
func (z *Reader) output(p []byte) int {
	k := min(len(p), z.pending)
	start := z.w - z.pending
	if start < 0 {
		start += len(z.ring)
	}
	n := copy(p[:k], z.ring[start:])
	if n < k {
		n += copy(p[n:k], z.ring)
	}
	z.pending -= n
	return n
}

// put appends one output byte.
func (z *Reader) put(b byte) {
	z.ring[z.w] = b
	z.w++
	if z.w == len(z.ring) {
		if len(z.ring) < z.ringMax {
			// still linear (never wrapped): grow
			n := make([]byte, min(z.ringMax, 2*len(z.ring)))
			copy(n, z.ring)
			z.ring = n
		} else {
			z.w = 0
		}
	}
	z.pending++
	z.total++
	z.p2, z.p1 = z.p1, b
}

func (z *Reader) fail(err error) {
	if err == ErrTruncated {
		err = errStreamTruncated
	}
	if z.d.br.err != nil && (err == errStreamTruncated || err == ErrFormat) {
		err = z.d.br.err // the input failed (timeout, cancel): report that
	}
	z.err = err
	z.st = stDone
}

// truncated reports (and records) an input overrun.
func (z *Reader) truncated() bool {
	if z.d.br.overrun() {
		z.fail(ErrTruncated)
		return true
	}
	return false
}

// room is how many more bytes may be produced before returning.
func (z *Reader) room() int { return pendMax - z.pending }

// step advances the state machine by one unit of work.
func (z *Reader) step() {
	br := &z.d.br
	switch z.st {
	case stHeader:
		var wbits uint
		if br.read(1) == 0 {
			wbits = 16
		} else if n := br.read(3); n != 0 {
			wbits = 17 + uint(n)
		} else if m := br.read(3); m != 0 {
			if m == 1 {
				z.fail(ErrFormat) // large-window brotli is not RFC 7932
				return
			}
			wbits = 8 + uint(m)
		} else {
			wbits = 17
		}
		if z.truncated() {
			return
		}
		z.d.window = 1<<wbits - 16
		z.d.dist = [4]int{4, 11, 15, 16}
		z.ringMax = 1<<wbits + pendMax + 128
		z.ring = make([]byte, min(z.ringMax, ringMin))
		z.st = stMeta

	case stMeta:
		z.metaHeader()

	case stRaw:
		for z.rem > 0 && z.room() > 0 {
			b := br.takeAligned(min(z.rem, z.room()), &z.tmp)
			if b == nil {
				z.fail(ErrTruncated)
				return
			}
			for _, c := range b {
				z.put(c)
			}
			z.rem -= len(b)
			if z.pending > 0 && br.drained() {
				break
			}
		}
		if z.rem == 0 {
			z.st = stMeta // an uncompressed meta-block is never the last
		}

	case stSkip:
		for z.rem > 0 {
			b := br.takeAligned(z.rem, &z.tmp)
			if b == nil {
				z.fail(ErrTruncated)
				return
			}
			z.rem -= len(b)
			if z.pending > 0 && br.drained() {
				return
			}
		}
		if z.isLast {
			z.st = stDone
		} else {
			z.st = stMeta
		}

	case stCmd:
		if z.rem <= 0 {
			if z.truncated() {
				return
			}
			if z.isLast {
				z.st = stDone
			} else {
				z.st = stMeta
			}
			return
		}
		z.command()

	case stIns:
		z.literals()

	case stDist:
		z.distance()

	case stCopy:
		z.copyBack()
	}
}

// metaHeader reads a meta-block header (and, for a compressed meta-block,
// its prefix codes and context maps).
func (z *Reader) metaHeader() {
	br := &z.d.br
	if z.truncated() {
		return
	}
	z.isLast = br.read(1) == 1
	if z.isLast && br.read(1) == 1 {
		// ISLASTEMPTY
		if !z.truncated() {
			z.st = stDone
		}
		return
	}
	mnibbles := br.read(2)
	if mnibbles == 3 {
		// metadata block
		if br.read(1) != 0 {
			z.fail(ErrFormat)
			return
		}
		skipBytes := br.read(2)
		skipLen := 0
		for i := uint32(0); i < skipBytes; i++ {
			b := br.read(8)
			if i+1 == skipBytes && skipBytes > 1 && b == 0 {
				z.fail(ErrFormat)
				return
			}
			skipLen |= int(b) << (8 * i)
		}
		if skipBytes > 0 {
			skipLen++
		}
		if !br.alignZero() {
			z.fail(ErrFormat)
			return
		}
		if z.truncated() {
			return
		}
		z.rem = skipLen
		z.st = stSkip
		return
	}
	nib := uint(mnibbles) + 4
	mlen := 0
	for i := uint(0); i < nib; i++ {
		v := br.read(4)
		if i+1 == nib && nib > 4 && v == 0 {
			z.fail(ErrFormat)
			return
		}
		mlen |= int(v) << (4 * i)
	}
	mlen++
	if z.truncated() {
		return
	}
	if z.total+int64(mlen) > z.maxOut {
		z.fail(ErrTooLarge)
		return
	}
	z.rem = mlen
	if !z.isLast && br.read(1) == 1 {
		// uncompressed meta-block
		if !br.alignZero() {
			z.fail(ErrFormat)
			return
		}
		if z.truncated() {
			return
		}
		z.st = stRaw
		return
	}
	if err := z.blockHeader(); err != nil {
		z.fail(err)
		return
	}
	z.st = stCmd
}

// blockHeader reads the block switch information, distance parameters,
// context modes, context maps and prefix codes of a compressed
// meta-block (compressedBlock's prologue).
func (z *Reader) blockHeader() error {
	d := &z.d
	br := &d.br
	z.bl, z.bi, z.bd = blockState{}, blockState{}, blockState{}
	if err := d.readBlockSwitchInfo(&z.bl); err != nil {
		return err
	}
	if err := d.readBlockSwitchInfo(&z.bi); err != nil {
		return err
	}
	if err := d.readBlockSwitchInfo(&z.bd); err != nil {
		return err
	}
	z.npostfix = uint(br.read(2))
	z.ndirect = int(br.read(4)) << z.npostfix
	z.postfixMask = 1<<z.npostfix - 1
	z.modes = make([]uint8, z.bl.ntypes)
	for i := range z.modes {
		z.modes[i] = uint8(br.read(2))
	}
	if br.overrun() {
		return ErrTruncated
	}
	ntreesL := d.readVarLen256()
	var err error
	if z.cmapL, err = d.readContextMap(64*z.bl.ntypes, ntreesL); err != nil {
		return err
	}
	ntreesD := d.readVarLen256()
	if z.cmapD, err = d.readContextMap(4*z.bd.ntypes, ntreesD); err != nil {
		return err
	}
	z.litTrees = make([]huffman, ntreesL)
	for i := range z.litTrees {
		if err := d.readPrefixCode(&z.litTrees[i], 256); err != nil {
			return err
		}
	}
	z.cmdTrees = make([]huffman, z.bi.ntypes)
	for i := range z.cmdTrees {
		if err := d.readPrefixCode(&z.cmdTrees[i], 704); err != nil {
			return err
		}
	}
	distAlphabet := 16 + z.ndirect + 48<<z.npostfix
	z.distTrees = make([]huffman, ntreesD)
	for i := range z.distTrees {
		if err := d.readPrefixCode(&z.distTrees[i], distAlphabet); err != nil {
			return err
		}
	}
	return nil
}

// command reads the next insert-and-copy command.
func (z *Reader) command() {
	d := &z.d
	br := &d.br
	if z.truncated() {
		return
	}
	if z.bi.remaining == 0 {
		if err := d.switchBlock(&z.bi); err != nil {
			z.fail(err)
			return
		}
	}
	z.bi.remaining--
	cmd := z.cmdTrees[z.bi.cur].decode(br)
	if cmd < 0 {
		z.fail(ErrFormat)
		return
	}
	cell := cmd >> 6
	insCode := int(cellIns[cell]) + (cmd>>3)&7
	copyCode := int(cellCopy[cell]) + cmd&7
	insLen := int(insBase[insCode] + br.read(uint(insExtra[insCode])))
	z.copyLen = int(copyBase[copyCode] + br.read(uint(copyExtra[copyCode])))
	z.implicitZero = cell < 2
	if insLen > z.rem {
		z.fail(ErrFormat)
		return
	}
	z.ins = insLen
	z.st = stIns
}

// literals produces the literals of the current command.
func (z *Reader) literals() {
	d := &z.d
	br := &d.br
	for z.ins > 0 {
		if z.pending >= pendMax || z.pending > 0 && br.drained() {
			return
		}
		if z.bl.remaining == 0 {
			if err := d.switchBlock(&z.bl); err != nil {
				z.fail(err)
				return
			}
		}
		z.bl.remaining--
		lut := contextLUT[int(z.modes[z.bl.cur])<<9:]
		ctx := lut[z.p1] | lut[256+int(z.p2)]
		lit := z.litTrees[z.cmapL[z.bl.cur<<6+int(ctx)]].decode(br)
		if lit < 0 {
			z.fail(ErrFormat)
			return
		}
		if z.truncated() {
			return
		}
		z.put(byte(lit))
		z.ins--
		z.rem--
	}
	if z.rem <= 0 {
		z.st = stCmd // the meta-block ends after the literals
	} else {
		z.st = stDist
	}
}

// distance decodes the distance of the current command and starts its
// copy, or inserts a static dictionary word.
func (z *Reader) distance() {
	d := &z.d
	br := &d.br
	dcode := 0
	if !z.implicitZero {
		if z.bd.remaining == 0 {
			if err := d.switchBlock(&z.bd); err != nil {
				z.fail(err)
				return
			}
		}
		z.bd.remaining--
		dctx := 3
		if z.copyLen <= 4 {
			dctx = z.copyLen - 2
		}
		dcode = z.distTrees[z.cmapD[z.bd.cur<<2+dctx]].decode(br)
		if dcode < 0 {
			z.fail(ErrFormat)
			return
		}
	}
	var distance int
	switch {
	case dcode < 16:
		distance = d.dist[distShortIdx[dcode]] + distShortOff[dcode]
		if distance <= 0 {
			z.fail(ErrFormat)
			return
		}
	case dcode < 16+z.ndirect:
		distance = dcode - 15
	default:
		x := dcode - z.ndirect - 16
		ndistbits := uint(1 + x>>(z.npostfix+1))
		hcode := x >> z.npostfix
		lcode := x & z.postfixMask
		offset := (2+hcode&1)<<ndistbits - 4
		distance = (offset+int(br.read(ndistbits)))<<z.npostfix + lcode + z.ndirect + 1
	}
	if z.truncated() {
		return
	}
	maxDist := int64(d.window)
	if z.total < maxDist {
		maxDist = z.total
	}
	if int64(distance) > maxDist {
		// static dictionary reference
		if z.copyLen < 4 || z.copyLen > 24 {
			z.fail(ErrFormat)
			return
		}
		nbits := dictSizeBits[z.copyLen]
		wordID := distance - int(maxDist) - 1
		idx := wordID & (1<<nbits - 1)
		tid := wordID >> nbits
		if tid >= len(transforms) {
			z.fail(ErrFormat)
			return
		}
		off := dictOffsets[z.copyLen] + idx*z.copyLen
		word := dictionary[off : off+z.copyLen]
		out := applyTransform(z.dic[:0], word, &transforms[tid])
		if len(out) > z.rem {
			z.fail(ErrFormat)
			return
		}
		for _, c := range out {
			z.put(c)
		}
		z.rem -= len(out)
		z.st = stCmd
		return
	}
	if dcode != 0 {
		d.dist[3], d.dist[2], d.dist[1], d.dist[0] = d.dist[2], d.dist[1], d.dist[0], distance
	}
	if z.copyLen > z.rem {
		z.fail(ErrFormat)
		return
	}
	z.dist = distance
	z.cpy = z.copyLen
	z.st = stCopy
}

// copyBack produces (part of) the backward copy of the current command.
func (z *Reader) copyBack() {
	n := min(z.cpy, z.room())
	if n <= 0 {
		return // the caller returns the pending output first
	}
	s := z.w - z.dist
	if s < 0 {
		s += len(z.ring)
	}
	if s+n <= len(z.ring) && z.w+n < len(z.ring) {
		// fast path: no wrap, no growth; forward byte copy handles the
		// overlap of a short distance (a repeated pattern)
		dst := z.ring[z.w : z.w+n]
		src := z.ring[s : s+n]
		if z.dist >= n {
			copy(dst, src)
		} else {
			for i := range dst {
				dst[i] = z.ring[s+i]
			}
		}
		z.w += n
		z.pending += n
		z.total += int64(n)
		if n >= 2 {
			z.p2, z.p1 = dst[n-2], dst[n-1]
		} else {
			z.p2, z.p1 = z.p1, dst[0]
		}
		z.cpy -= n
		z.rem -= n
		if z.cpy == 0 {
			z.st = stCmd
		}
		return
	}
	for i := 0; i < n; i++ {
		b := z.ring[s]
		s++
		if s == len(z.ring) {
			s = 0
		}
		z.put(b)
	}
	z.cpy -= n
	z.rem -= n
	if z.cpy == 0 {
		z.st = stCmd
	}
}

package jbig2

import (
	"errors"
	"fmt"
)

// Options bounds the resources used by Decode.
type Options struct {
	// MaxPixels caps the size of every bitmap (the page and each
	// intermediate region, symbol or pattern bitmap). All bitmaps
	// allocated during one Decode share a budget of 4*MaxPixels pixels,
	// and composition work is capped at MaxPixels byte operations.
	// Values <= 0 select DefaultMaxPixels.
	MaxPixels int64
}

// DefaultMaxPixels is the default Options.MaxPixels (64M pixels).
const DefaultMaxPixels = 64 << 20

// Errors returned by Decode (possibly wrapped).
var (
	// ErrFormat reports malformed or damaged data.
	ErrFormat = errors.New("jbig2: invalid data")
	// ErrUnsupported reports a feature this decoder does not implement.
	ErrUnsupported = errors.New("jbig2: unsupported feature")
	// ErrTooLarge reports that a size or work limit was exceeded.
	ErrTooLarge = errors.New("jbig2: image exceeds limits")
)

var errTruncated = fmt.Errorf("%w: truncated data", ErrFormat)

// recoverPanics is cleared by the fuzz test so that bugs surface.
var recoverPanics = true

// Bounds on counts read from the stream.
const (
	maxDim       = 1 << 30
	maxSymbols   = 1 << 20 // symbols per dictionary / text region
	maxSymRefs   = 1 << 23 // symbol references (export lists) per Decode
	maxInstances = 1 << 24 // symbol instances per text region
	maxPatterns  = 1 << 20
)

// Segment types (T.88 7.3).
const (
	segSymbolDict          = 0
	segIntermediateText    = 4
	segImmediateText       = 6
	segImmediateLLText     = 7
	segPatternDict         = 16
	segIntermediateHalf    = 20
	segImmediateHalf       = 22
	segImmediateLLHalf     = 23
	segIntermediateGeneric = 36
	segImmediateGeneric    = 38
	segImmediateLLGeneric  = 39
	segIntermediateRefine  = 40
	segImmediateRefine     = 42
	segImmediateLLRefine   = 43
	segPageInfo            = 48
	segEndOfPage           = 49
	segEndOfStripe         = 50
	segEndOfFile           = 51
	segTables              = 53
)

type segment struct {
	num        uint32
	typ        int
	page       uint32
	refs       []uint32
	data       []byte
	unknownLen bool // data length field was 0xffffffff

	// Results kept for referring segments.
	symbols  []*bitmap // exported symbols (symbol dictionary)
	gbStats  []byte    // retained generic contexts (symbol dictionary)
	grStats  []byte    // retained refinement contexts (symbol dictionary)
	gbTempl  int
	grTempl  int
	patterns []*bitmap   // pattern dictionary
	table    *huffTable  // code table
	region   *bitmap     // intermediate region result
	info     *regionInfo // intermediate region placement
}

type regionInfo struct {
	w, h int
	x, y int
	op   int
}

type decoder struct {
	maxPixels int64
	pixLeft   int64 // remaining pixel budget
	workLeft  int64 // remaining composition work budget
	symRefs   int64 // remaining symbol reference budget

	segs map[uint32]*segment

	pageNum      uint32
	page         *bitmap
	pageDef      int  // default pixel value
	pageGrowable bool // height unknown (striped)
	pageDone     bool
	stop         bool

	firstErr error
}

// Decode decodes the first page of an embedded JBIG2 stream (PDF
// JBIG2Decode): data holds the page's segments and globals the optional
// JBIG2Globals segments, which are processed first. It returns the page as
// MSB-first packed rows, each padded to a whole byte, with 1 = black.
// When the input is damaged, the page decoded so far (if a page
// information segment was seen) is returned together with the error.
//
// Decode is DecodeGlobals followed by DecodeWithGlobals; callers
// rendering several pages that share one JBIG2Globals stream should use
// those directly so the shared symbols are decoded once.
func Decode(data, globals []byte, o Options) (width, height int, bits []byte, err error) {
	var g *Globals
	if len(globals) > 0 {
		g, _ = DecodeGlobals(globals, o)
	}
	return DecodeWithGlobals(data, g, o)
}

// Globals is a decoded JBIG2Globals stream. It is immutable and may be
// shared by concurrent DecodeWithGlobals calls.
type Globals struct {
	segs  map[uint32]*segment
	bytes int64
	err   error
}

// Bytes returns the estimated retained memory of g in bytes.
func (g *Globals) Bytes() int64 {
	if g == nil {
		return 0
	}
	return g.bytes
}

// DecodeGlobals decodes the shared segments of a JBIG2Globals stream (with
// its own Options budget). On damaged input it returns the segments
// decoded so far together with the error, which DecodeWithGlobals also
// reports for every page.
func DecodeGlobals(globals []byte, o Options) (g *Globals, err error) {
	d := newDecoder(o)
	defer func() {
		if !recoverPanics {
			return
		}
		if r := recover(); r != nil {
			g = &Globals{segs: map[uint32]*segment{}, err: fmt.Errorf("%w: internal error: %v", ErrFormat, r)}
			err = g.err
		}
	}()
	d.run(globals)
	return &Globals{segs: d.segs, bytes: d.retainedBytes(), err: d.firstErr}, d.firstErr
}

func (d *decoder) retainedBytes() int64 {
	var total int64 = 128
	for _, s := range d.segs {
		total += 128 + int64(len(s.gbStats)+len(s.grStats))
		for _, bm := range s.symbols {
			if bm != nil {
				total += 64 + int64(len(bm.data))
			}
		}
		for _, bm := range s.patterns {
			if bm != nil {
				total += 64 + int64(len(bm.data))
			}
		}
		if s.region != nil {
			total += 64 + int64(len(s.region.data))
		}
		if s.table != nil {
			total += 64 + int64(len(s.table.lines))*32 + int64(len(s.table.nodes))*8
		}
	}
	return total
}

// chargeBytes accounts non-bitmap retained memory (code tables, retained
// arithmetic contexts) against the pixel and work budgets.
func (d *decoder) chargeBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	// 8 pixels per byte of 1-bpp bitmap; clamp against overflow.
	px := n * 8
	if px < n {
		px = d.pixLeft + 1
	}
	if px > d.pixLeft {
		return fmt.Errorf("%w: decoder memory budget exhausted", ErrTooLarge)
	}
	d.pixLeft -= px
	return d.charge(n)
}

// DecodeWithGlobals is Decode with pre-decoded globals (g may be nil).
func DecodeWithGlobals(data []byte, g *Globals, o Options) (width, height int, bits []byte, err error) {
	d := newDecoder(o)
	defer func() {
		if !recoverPanics {
			return
		}
		if r := recover(); r != nil {
			width, height, bits = d.result()
			err = fmt.Errorf("%w: internal error: %v", ErrFormat, r)
		}
	}()
	if g != nil {
		for k, v := range g.segs {
			d.segs[k] = v
		}
		d.firstErr = g.err
	}
	d.run(data)
	width, height, bits = d.result()
	err = d.firstErr
	if err == nil && d.page == nil {
		err = fmt.Errorf("%w: no page information segment", ErrFormat)
	}
	return width, height, bits, err
}

func newDecoder(o Options) *decoder {
	mp := o.MaxPixels
	if mp <= 0 {
		mp = DefaultMaxPixels
	}
	if mp > 1<<32 {
		mp = 1 << 32
	}
	return &decoder{
		maxPixels: mp,
		pixLeft:   4 * mp,
		workLeft:  mp + 1<<20,
		symRefs:   maxSymRefs,
		segs:      make(map[uint32]*segment),
	}
}

func (d *decoder) result() (int, int, []byte) {
	if d.page == nil {
		return 0, 0, nil
	}
	d.page.clearPadding()
	return d.page.w, d.page.h, d.page.data
}

func (d *decoder) fail(err error) {
	if d.firstErr == nil {
		d.firstErr = err
	}
}

// alloc returns a zeroed w x h bitmap, charging the pixel budget.
func (d *decoder) alloc(w, h int) (*bitmap, error) {
	if w < 0 || h < 0 || w > maxDim || h > maxDim {
		return nil, fmt.Errorf("%w: bad bitmap size %dx%d", ErrFormat, w, h)
	}
	// Decoding loops visit every row (and column) even of empty bitmaps,
	// so size them as if empty dimensions were 1.
	px := int64(max(w, 1)) * int64(max(h, 1))
	if px > d.maxPixels {
		return nil, fmt.Errorf("%w: bitmap %dx%d", ErrTooLarge, w, h)
	}
	// Every bitmap costs at least its bookkeeping (about 128 bytes), so
	// streams cannot create millions of tiny symbols or patterns.
	cost := px + 1024
	if cost > d.pixLeft {
		return nil, fmt.Errorf("%w: pixel budget exhausted", ErrTooLarge)
	}
	d.pixLeft -= cost
	stride := (w + 7) / 8
	return &bitmap{w: w, h: h, stride: stride, data: make([]byte, stride*h)}, nil
}

// contexts allocates n arithmetic coding contexts, charging the work
// budget so that many small segments cannot churn large context arrays.
func (d *decoder) contexts(n int) ([]byte, error) {
	if err := d.charge(int64(n) >> 4); err != nil {
		return nil, err
	}
	return make([]byte, n), nil
}

// charge consumes n units of work budget.
func (d *decoder) charge(n int64) error {
	d.workLeft -= n
	if d.workLeft < 0 {
		return fmt.Errorf("%w: work budget exhausted", ErrTooLarge)
	}
	return nil
}

func be16(b []byte) int { return int(b[0])<<8 | int(b[1]) }
func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

var fileMagic = []byte{0x97, 0x4A, 0x42, 0x32, 0x0D, 0x0A, 0x1A, 0x0A}

// run processes the segments of one stream.
func (d *decoder) run(data []byte) {
	pos := 0
	random := false
	if len(data) >= 9 && string(data[:8]) == string(fileMagic) {
		// A stand-alone JBIG2 file header (not expected in PDF, but cheap
		// to accept).
		flags := data[8]
		pos = 9
		if flags&2 == 0 {
			pos += 4
		}
		random = flags&1 == 0
	}
	if random {
		var hdrs []*segment
		var lens []uint32
		for pos < len(data) && !d.stop {
			s, n, length, err := parseHeader(data[pos:])
			if err != nil {
				d.fail(err)
				break
			}
			pos += n
			hdrs = append(hdrs, s)
			lens = append(lens, length)
			if s.typ == segEndOfFile {
				break
			}
		}
		for i, s := range hdrs {
			if d.stop {
				return
			}
			if lens[i] == 0xffffffff {
				d.fail(fmt.Errorf("%w: unknown segment length in random-access file", ErrFormat))
				return
			}
			end := pos + int(lens[i])
			if int64(pos)+int64(lens[i]) > int64(len(data)) {
				end = len(data)
				d.fail(errTruncated)
			}
			s.data = data[pos:end]
			pos = end
			d.process(s)
		}
		return
	}
	for pos < len(data) && !d.stop {
		s, n, length, err := parseHeader(data[pos:])
		if err != nil {
			d.fail(err)
			return
		}
		pos += n
		var end int
		if length == 0xffffffff {
			if s.typ != segImmediateGeneric && s.typ != segImmediateLLGeneric {
				d.fail(fmt.Errorf("%w: unknown segment length", ErrFormat))
				return
			}
			e, ok := findGenericEnd(data, pos)
			if !ok {
				d.fail(errTruncated)
				e = len(data)
			}
			end = e
			s.unknownLen = true
		} else if int64(pos)+int64(length) > int64(len(data)) {
			end = len(data)
			d.fail(errTruncated)
		} else {
			end = pos + int(length)
		}
		s.data = data[pos:end]
		pos = end
		d.process(s)
	}
}

// parseHeader parses a segment header (7.2) and returns the segment, the
// header length and the data length field.
func parseHeader(b []byte) (*segment, int, uint32, error) {
	short := fmt.Errorf("%w: truncated segment header", ErrFormat)
	if len(b) < 6 {
		return nil, 0, 0, short
	}
	s := &segment{num: be32(b)}
	flags := b[4]
	s.typ = int(flags & 63)
	pos := 5
	nref := int(b[pos] >> 5)
	switch {
	case nref == 7:
		if len(b) < pos+4 {
			return nil, 0, 0, short
		}
		nref = int(be32(b[pos:]) & 0x1fffffff)
		pos += 4 + (nref+8)/8
	case nref > 4:
		return nil, 0, 0, fmt.Errorf("%w: bad referred-to segment count", ErrFormat)
	default:
		pos++
	}
	refSize := 4
	if s.num <= 256 {
		refSize = 1
	} else if s.num <= 65536 {
		refSize = 2
	}
	if pos > len(b) || nref > (len(b)-pos)/refSize {
		return nil, 0, 0, short
	}
	s.refs = make([]uint32, nref)
	for i := range s.refs {
		switch refSize {
		case 1:
			s.refs[i] = uint32(b[pos])
		case 2:
			s.refs[i] = uint32(be16(b[pos:]))
		default:
			s.refs[i] = be32(b[pos:])
		}
		pos += refSize
	}
	if flags&64 != 0 {
		if len(b) < pos+4 {
			return nil, 0, 0, short
		}
		s.page = be32(b[pos:])
		pos += 4
	} else {
		if len(b) < pos+1 {
			return nil, 0, 0, short
		}
		s.page = uint32(b[pos])
		pos++
	}
	if len(b) < pos+4 {
		return nil, 0, 0, short
	}
	length := be32(b[pos:])
	pos += 4
	return s, pos, length, nil
}

// findGenericEnd locates the end of an immediate generic region segment of
// unknown length starting at data[start:] (7.2.7): the data ends with
// 0xFF 0xAC (arithmetic) or 0x00 0x00 (MMR) followed by a 4-byte row count.
// Neither marker can occur inside valid coded data (MQ codes never put a
// byte above 0x8F after 0xFF, and T.6 codes never hold 16 zero bits in a
// row), so the first one ends the segment.
func findGenericEnd(data []byte, start int) (int, bool) {
	if len(data)-start < 18 {
		return 0, false
	}
	mmr := data[start+17]&1 != 0
	m0, m1 := byte(0xff), byte(0xac)
	if mmr {
		m0, m1 = 0, 0
	}
	for i := start + 18; i+6 <= len(data); i++ {
		if data[i] == m0 && data[i+1] == m1 {
			return i + 6, true
		}
	}
	return 0, false
}

func (d *decoder) lookup(num uint32) *segment { return d.segs[num] }

// process decodes one segment.
func (d *decoder) process(s *segment) {
	if s.page != 0 && d.pageNum != 0 && s.page != d.pageNum {
		// Another page: only the first one is decoded.
		if s.typ == segPageInfo {
			d.stop = true
		}
		return
	}
	var err error
	switch s.typ {
	case segSymbolDict:
		err = d.symbolDictSeg(s)
	case segIntermediateText, segImmediateText, segImmediateLLText:
		err = d.textRegionSeg(s)
	case segPatternDict:
		err = d.patternDictSeg(s)
	case segIntermediateHalf, segImmediateHalf, segImmediateLLHalf:
		err = d.halftoneRegionSeg(s)
	case segIntermediateGeneric, segImmediateGeneric, segImmediateLLGeneric:
		err = d.genericRegionSeg(s)
	case segIntermediateRefine, segImmediateRefine, segImmediateLLRefine:
		err = d.refineRegionSeg(s)
	case segPageInfo:
		if d.page != nil {
			d.stop = true
			return
		}
		err = d.pageInfoSeg(s)
	case segEndOfPage:
		if d.page != nil {
			d.pageDone = true
			d.stop = true
		}
	case segEndOfStripe:
		err = d.endOfStripeSeg(s)
	case segEndOfFile:
		d.stop = true
	case segTables:
		s.table, err = parseTableBudget(s.data, d)
	default:
		// Profiles, extensions and unknown segments are skipped.
	}
	d.segs[s.num] = s
	if err != nil {
		d.fail(fmt.Errorf("segment %d (type %d): %w", s.num, s.typ, err))
		if errors.Is(err, ErrTooLarge) {
			d.stop = true
		}
	}
}

func (d *decoder) pageInfoSeg(s *segment) error {
	if len(s.data) < 19 {
		return errTruncated
	}
	w := be32(s.data)
	h := be32(s.data[4:])
	flags := s.data[16]
	if w > maxDim {
		return fmt.Errorf("%w: page width %d", ErrTooLarge, w)
	}
	growable := false
	if h == 0xffffffff {
		h = 0
		growable = true
	} else if h > maxDim {
		return fmt.Errorf("%w: page height %d", ErrTooLarge, h)
	}
	b, err := d.alloc(int(w), int(h))
	if err != nil {
		return err
	}
	d.pageDef = int(flags>>2) & 1
	if d.pageDef != 0 {
		b.fill(1)
	}
	d.page = b
	d.pageGrowable = growable
	d.pageNum = s.page
	return nil
}

// growPage extends a page of unknown height to at least h rows.
func (d *decoder) growPage(h int64) error {
	p := d.page
	if !d.pageGrowable || h <= int64(p.h) {
		return nil
	}
	pw := int64(max(p.w, 1))
	if h > maxDim || pw*h > d.maxPixels {
		return fmt.Errorf("%w: page height %d", ErrTooLarge, h)
	}
	extra := (h - int64(p.h)) * pw
	if extra > d.pixLeft {
		return fmt.Errorf("%w: pixel budget exhausted", ErrTooLarge)
	}
	d.pixLeft -= extra
	n := int(h) * p.stride
	if n > cap(p.data) {
		nc := 2 * cap(p.data)
		if nc < n {
			nc = n
		}
		if maxc := int(d.maxPixels/8) + p.stride; nc > maxc && n <= maxc {
			nc = maxc
		}
		nd := make([]byte, len(p.data), nc)
		copy(nd, p.data)
		p.data = nd
	}
	old := len(p.data)
	p.data = p.data[:n]
	fill := byte(0)
	if d.pageDef != 0 {
		fill = 0xff
	}
	for i := old; i < n; i++ {
		p.data[i] = fill
	}
	p.h = int(h)
	return nil
}

func (d *decoder) endOfStripeSeg(s *segment) error {
	if d.page == nil || len(s.data) < 4 {
		return nil
	}
	return d.growPage(int64(be32(s.data)) + 1)
}

// parseRegionInfo parses a region segment information field (7.4.1).
func parseRegionInfo(b []byte) (*regionInfo, error) {
	if len(b) < 17 {
		return nil, errTruncated
	}
	w, h := be32(b), be32(b[4:])
	if w > maxDim || h > maxDim {
		return nil, fmt.Errorf("%w: region %dx%d", ErrTooLarge, w, h)
	}
	x, y := int64(be32(b[8:])), int64(be32(b[12:]))
	if x > maxDim {
		x = maxDim
	}
	if y > maxDim {
		y = maxDim
	}
	return &regionInfo{w: int(w), h: int(h), x: int(x), y: int(y), op: int(b[16] & 7)}, nil
}

// placeRegion stores an intermediate region or composes an immediate one
// onto the page.
func (d *decoder) placeRegion(s *segment, ri *regionInfo, b *bitmap, immediate bool) error {
	if !immediate {
		s.region = b
		s.info = ri
		return nil
	}
	if d.page == nil {
		return fmt.Errorf("%w: region before page information", ErrFormat)
	}
	if d.pageGrowable {
		if err := d.growPage(int64(ri.y) + int64(b.h)); err != nil {
			return err
		}
	}
	op := ri.op
	if op > opREPLACE {
		op = opOR
	}
	return d.charge(compose(d.page, b, ri.x, ri.y, op))
}

func isImmediate(typ int) bool {
	switch typ {
	case segIntermediateText, segIntermediateHalf, segIntermediateGeneric, segIntermediateRefine:
		return false
	}
	return true
}

func (d *decoder) genericRegionSeg(s *segment) error {
	ri, err := parseRegionInfo(s.data)
	if err != nil {
		return err
	}
	data := s.data[17:]
	if len(data) < 1 {
		return errTruncated
	}
	flags := data[0]
	mmr := flags&1 != 0
	p := genericParams{template: int(flags>>1) & 3, tpgdon: flags&8 != 0}
	if flags&16 != 0 {
		return fmt.Errorf("%w: generic region with 12 AT pixels", ErrUnsupported)
	}
	pos := 1
	if !mmr {
		n := 1
		if p.template == 0 {
			n = 4
		}
		if len(data) < pos+2*n {
			return errTruncated
		}
		for i := 0; i < n; i++ {
			p.at[i] = atPixel{int(int8(data[pos])), int(int8(data[pos+1]))}
			pos += 2
		}
	}
	body := data[pos:]
	h := ri.h
	if s.unknownLen && len(body) >= 4 {
		// With an unknown data length the data ends with a row count,
		// which gives the actual height (7.4.6.4).
		if rc := be32(body[len(body)-4:]); int64(rc) < int64(h) {
			h = int(rc)
		}
		body = body[:len(body)-4]
	}
	p.w, p.h = ri.w, h
	var b *bitmap
	if mmr {
		b, _, err = d.decodeMMR(body, p.w, p.h)
		if b == nil {
			return err
		}
	} else {
		b, err = d.alloc(p.w, p.h)
		if err != nil {
			return err
		}
		cx, err := d.contexts(genericContextSize[p.template])
		if err != nil {
			return err
		}
		decodeGenericArith(newMQ(body), cx, &p, b)
	}
	if perr := d.placeRegion(s, ri, b, isImmediate(s.typ)); perr != nil {
		return perr
	}
	return err
}

func (d *decoder) refineRegionSeg(s *segment) error {
	ri, err := parseRegionInfo(s.data)
	if err != nil {
		return err
	}
	data := s.data[17:]
	if len(data) < 1 {
		return errTruncated
	}
	p := refineParams{w: ri.w, h: ri.h, template: int(data[0] & 1), tpgron: data[0]&2 != 0}
	pos := 1
	if p.template == 0 {
		if len(data) < 5 {
			return errTruncated
		}
		p.at[0] = atPixel{int(int8(data[1])), int(int8(data[2]))}
		p.at[1] = atPixel{int(int8(data[3])), int(int8(data[4]))}
		pos = 5
	}
	// The reference is the referred intermediate region, or else the
	// page area under the region.
	var ref *bitmap
	for _, r := range s.refs {
		if rs := d.lookup(r); rs != nil && rs.region != nil {
			ref = rs.region
			break
		}
	}
	if ref == nil {
		if d.page == nil {
			return fmt.Errorf("%w: refinement without reference", ErrFormat)
		}
		if ref, err = d.alloc(ri.w, ri.h); err != nil {
			return err
		}
		d.page.subInto(ref, ri.x, ri.y)
		if err := d.charge(int64(ri.h) * int64(ref.stride+2)); err != nil {
			return err
		}
	}
	p.ref = ref
	b, err := d.alloc(p.w, p.h)
	if err != nil {
		return err
	}
	cx, err := d.contexts(refineContextSize[p.template])
	if err != nil {
		return err
	}
	decodeRefine(newMQ(data[pos:]), cx, &p, b)
	return d.placeRegion(s, ri, b, isImmediate(s.typ))
}

// ceilLog2 returns the smallest k with 1<<k >= n (0 for n <= 1).
func ceilLog2(n int) int {
	k := 0
	for k < 62 && int64(1)<<uint(k) < int64(n) {
		k++
	}
	return k
}

// int8x2 reads an AT pixel pair.
func readAT(b []byte) atPixel { return atPixel{int(int8(b[0])), int(int8(b[1]))} }

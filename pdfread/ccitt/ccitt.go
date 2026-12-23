package ccitt

import (
	"errors"
	"fmt"
	"math"
)

// Params are the CCITTFaxDecode parameters of PDF 32000-1 table 11
// (BlackIs1 is applied by the caller).
type Params struct {
	// K selects the coding: < 0 pure two-dimensional (Group 4), 0 pure
	// one-dimensional (Group 3 MH), > 0 mixed one- and two-dimensional
	// (Group 3 MR) with a tag bit before each row.
	K int
	// Columns is the row width in pixels; values <= 0 mean 1728.
	Columns int
	// Rows is the number of rows to decode; 0 means unknown (decode until
	// EOFB/RTC or the end of the data).
	Rows int
	// EncodedByteAlign: each row starts on a byte boundary (for K >= 0 the
	// EOL may instead end on one).
	EncodedByteAlign bool
	// EndOfLine: rows are preceded by EOL codes. EOLs are also tolerated
	// when false; when true a damaged row is resynchronised at the next
	// EOL.
	EndOfLine bool
	// EndOfBlock: the data is terminated by EOFB (K < 0) or RTC (K >= 0).
	// Terminators are recognised either way.
	EndOfBlock bool
	// DamagedRowsBeforeError is the number of damaged rows tolerated
	// before Decode reports ErrDamaged (the decoded rows are returned
	// regardless).
	DamagedRowsBeforeError int
}

// Errors returned by Decode and DecodeMMR. They are wrapped with context;
// test with errors.Is. Except for ErrTooLarge the returned rows are always
// valid partial output.
var (
	// ErrTruncated: the data ended before all Rows rows were decoded.
	ErrTruncated = errors.New("ccitt: truncated data")
	// ErrDamaged: the data contains invalid codes or inconsistent rows.
	ErrDamaged = errors.New("ccitt: damaged data")
	// ErrTooLarge: the output would exceed the size limit, or Columns is
	// out of range.
	ErrTooLarge = errors.New("ccitt: image too large")
)

const (
	defaultColumns = 1728
	maxColumns     = 1 << 20 // Decode
	maxMMRColumns  = 1 << 24 // DecodeMMR
	defaultMaxOut  = 256 << 20
)

// Decode decodes CCITT fax data into rows packed MSB-first, one bit per
// pixel, each row padded to a whole byte, with 1 = black. maxOut caps the
// output size in bytes (<= 0 means 256 MiB); exceeding it returns the rows
// decoded so far with ErrTooLarge. On damaged or truncated input the rows
// decoded so far are returned together with an error wrapping ErrDamaged
// or ErrTruncated. With Rows > 0 at most Rows rows are returned and
// anything after them is ignored.
func Decode(data []byte, p Params, maxOut int) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: internal error: %v", ErrDamaged, r)
		}
	}()
	cols := p.Columns
	if cols <= 0 {
		cols = defaultColumns
	}
	if cols > maxColumns {
		return nil, fmt.Errorf("%w: %d columns", ErrTooLarge, cols)
	}
	if maxOut <= 0 {
		maxOut = defaultMaxOut
	}
	if p.Rows < 0 {
		p.Rows = 0
	}
	d := newDecoder(data, p, cols)
	return d.run(maxOut)
}

// DecodeMMR decodes a JBIG2 MMR-coded bitmap (T.6, K<0, no byte
// alignment, EOFB optional): width x height rows packed MSB-first, 1 =
// black, rows padded to a byte. n is the number of input bytes consumed,
// rounded up to a whole byte, including a trailing EOFB if present (so
// JBIG2 halftone bitplanes can be decoded back to back). Widths up to
// 1<<24 are accepted; working memory grows with the decoded changes, not
// the width. The caller bounds width*height before calling. On damage it
// returns the full-size bitmap (undecoded rows white) and an error.
func DecodeMMR(data []byte, width, height int) (bits []byte, n int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: internal error: %v", ErrDamaged, r)
		}
	}()
	if width <= 0 || height <= 0 {
		return nil, 0, nil
	}
	if width > maxMMRColumns {
		return nil, 0, fmt.Errorf("%w: %d columns", ErrTooLarge, width)
	}
	stride := (width + 7) >> 3
	if height > math.MaxInt/stride {
		return nil, 0, fmt.Errorf("%w: %dx%d", ErrTooLarge, width, height)
	}
	total := stride * height
	d := newDecoder(data, Params{K: -1, Columns: width, Rows: height, EndOfBlock: true}, width)
	d.mmr = true
	out, err := d.run(total)
	if err == nil && len(out) < total {
		err = fmt.Errorf("%w: %d of %d rows", ErrTruncated, len(out)/stride, height)
	}
	if len(out) < total {
		out = append(out, make([]byte, total-len(out))...)
	}
	n = (d.r.pos + 7) >> 3
	if n > len(data) {
		n = len(data)
	}
	return out, n, err
}

// Row decoding status.
const (
	stOK      = iota
	stEOF     // data ended
	stInvalid // no code matched
	stEOL     // EOL inside a row
	stUncomp  // uncompressed-mode entry code (internal to readRun)
)

type bitReader struct {
	data  []byte
	pos   int // bit position; may exceed nbits (reads as zero)
	nbits int
}

// peek returns the next n (<= 24) bits, zero-padded past the end.
func (r *bitReader) peek(n uint) uint32 {
	i := r.pos >> 3
	var v uint32
	if i >= 0 && i+4 <= len(r.data) {
		d := r.data[i : i+4]
		v = uint32(d[0])<<24 | uint32(d[1])<<16 | uint32(d[2])<<8 | uint32(d[3])
	} else {
		for k := 0; k < 4; k++ {
			v <<= 8
			if j := i + k; j >= 0 && j < len(r.data) {
				v |= uint32(r.data[j])
			}
		}
	}
	v <<= uint(r.pos & 7)
	return v >> (32 - n)
}

func (r *bitReader) eof() bool { return r.pos >= r.nbits }

// avail reports whether n more bits exist.
func (r *bitReader) avail(n int) bool { return r.pos+n <= r.nbits }

// zerosFrom returns the number of consecutive zero bits at pos (up to the
// end of the data) and whether a one bit follows them.
func (r *bitReader) zerosFrom(pos int) (int, bool) {
	start := pos
	for pos < r.nbits {
		if pos&7 == 0 {
			// whole zero bytes
			i := pos >> 3
			for i < len(r.data) && r.data[i] == 0 {
				i++
			}
			pos = i << 3
			if pos >= r.nbits {
				break
			}
		}
		if r.data[pos>>3]&(0x80>>uint(pos&7)) != 0 {
			return pos - start, true
		}
		pos++
	}
	return r.nbits - start, false
}

// skipFill skips zero fill bits so that at most 11 zeros remain before the
// next one bit (an EOL then starts at pos). At the end of the data it moves
// to the end.
func (r *bitReader) skipFill() {
	z, one := r.zerosFrom(r.pos)
	if !one {
		r.pos = r.nbits
		return
	}
	if z > 11 {
		r.pos += z - 11
	}
}

// skipToEOL advances to the next EOL code (11 or more zeros then a one)
// and reports whether one was found; pos then points at the EOL.
func (r *bitReader) skipToEOL() bool {
	for r.pos < r.nbits {
		z, one := r.zerosFrom(r.pos)
		if !one {
			r.pos = r.nbits
			return false
		}
		if z >= 11 {
			r.pos += z - 11
			return true
		}
		r.pos += z + 1
	}
	return false
}

func (r *bitReader) align() { r.pos = (r.pos + 7) &^ 7 }

type decoder struct {
	r        bitReader
	p        Params
	cols     int
	stride   int
	ref, cur []int32
	mmr      bool
	damaged  int // rows with soft or hard damage
	soft     bool
}

func newDecoder(data []byte, p Params, cols int) *decoder {
	d := &decoder{r: bitReader{data: data, nbits: len(data) * 8}, p: p, cols: cols, stride: (cols + 7) >> 3}
	d.ref = append(make([]int32, 0, 64), int32(cols), int32(cols), int32(cols))
	d.cur = make([]int32, 0, 64)
	return d
}

// addChange appends a colour change at x to the coding line, clipping to
// [last, cols] and merging zero-length runs. It returns the effective x.
func (d *decoder) addChange(x int) int {
	if x > d.cols {
		x = d.cols
	}
	if x < 0 {
		x = 0
		d.soft = true
	}
	if n := len(d.cur); n > 0 {
		last := int(d.cur[n-1])
		if x < last {
			x = last
			d.soft = true
		}
		if x == last {
			d.cur = d.cur[:n-1]
			return x
		}
	}
	d.cur = append(d.cur, int32(x))
	return x
}

// endWhite terminates a broken row: the rest of it is white.
func (d *decoder) endWhite(a0 int) {
	if a0 < 0 {
		a0 = 0
	}
	if len(d.cur)&1 == 1 {
		d.addChange(a0)
	}
}

// readRun reads one run length (makeup codes plus a terminating code).
func (d *decoder) readRun(black bool) (int, int) {
	total := 0
	for {
		if d.r.eof() {
			return total, stEOF
		}
		var e tabEntry
		if black {
			e = blackTab[d.r.peek(blackBits)]
		} else {
			e = whiteTab[d.r.peek(whiteBits)]
		}
		if e.n == 0 {
			return total, stInvalid
		}
		if e.val == runEOL {
			return total, stEOL // not consumed
		}
		if !d.r.avail(int(e.n)) {
			return total, stEOF
		}
		d.r.pos += int(e.n)
		switch {
		case e.val >= 64:
			total += int(e.val)
			if total > 1<<28 {
				total = 1 << 28
			}
		case e.val >= 0:
			return total + int(e.val), stOK
		case e.val == runUncomp:
			if total != 0 {
				return total, stInvalid
			}
			return 0, stUncomp
		default:
			return total, stInvalid
		}
	}
}

// uncompressed decodes an uncompressed-mode section starting at pixel a0
// (entry code already consumed). It returns the position after the exit
// code; the colour of the next run is left as the coding-line parity.
func (d *decoder) uncompressed(a0 int) (int, int) {
	pos := a0
	if pos < 0 {
		pos = 0
	}
	run := func(n int, black int) {
		if n <= 0 {
			return
		}
		if len(d.cur)&1 != black {
			d.addChange(pos)
		}
		pos += n
		if pos > d.cols {
			pos = d.cols
		}
	}
	for !d.r.eof() {
		v := d.r.peek(12)
		z := 0
		for z < 12 && v&(0x800>>uint(z)) == 0 {
			z++
		}
		if z > 10 {
			return pos, stInvalid
		}
		if !d.r.avail(z + 1) {
			return pos, stEOF
		}
		d.r.pos += z + 1
		switch {
		case z <= 4:
			run(z, 0)
			run(1, 1)
		case z == 5:
			run(5, 0)
		default:
			run(z-6, 0)
			if !d.r.avail(1) {
				return pos, stEOF
			}
			t := int(d.r.peek(1))
			d.r.pos++
			if len(d.cur)&1 != t {
				d.addChange(pos)
			}
			return pos, stOK
		}
	}
	return pos, stEOF
}

// decode1D decodes one MH-coded row into d.cur.
func (d *decoder) decode1D() int {
	a0 := 0
	for a0 < d.cols {
		black := len(d.cur)&1 == 1
		n, st := d.readRun(black)
		if st == stUncomp {
			var st2 int
			a0, st2 = d.uncompressed(a0)
			if st2 != stOK {
				d.endWhite(a0)
				return st2
			}
			continue
		}
		if st != stOK {
			d.endWhite(a0)
			return st
		}
		a0 = d.addChange(a0 + n)
	}
	return stOK
}

// decode2D decodes one two-dimensionally coded row into d.cur, using d.ref
// as the reference line.
func (d *decoder) decode2D() int {
	ref := d.ref
	cols := d.cols
	a0 := -1
	bi := 0
	for a0 < cols {
		color := len(d.cur) & 1
		if bi > 0 {
			bi--
		}
		for ref[bi] <= int32(a0) || bi&1 != color {
			bi++
		}
		b1 := int(ref[bi])
		if d.r.eof() {
			d.endWhite(a0)
			return stEOF
		}
		e := modeTab[d.r.peek(modeBits)]
		if e.n != 0 && !d.r.avail(int(e.n)) {
			d.endWhite(a0)
			return stEOF
		}
		switch e.val {
		case modePass:
			d.r.pos += 4
			a0 = int(ref[bi+1])
			if a0 > cols {
				a0 = cols
			}
		case modeHoriz:
			d.r.pos += 3
			start := a0
			if start < 0 {
				start = 0
			}
			r1, st := d.readRun(color == 1)
			if st != stOK {
				d.endWhite(start)
				if st == stUncomp {
					st = stInvalid
				}
				return st
			}
			a1 := d.addChange(start + r1)
			r2, st := d.readRun(color == 0)
			if st != stOK {
				d.endWhite(a1)
				if st == stUncomp {
					st = stInvalid
				}
				return st
			}
			a0 = d.addChange(a1 + r2)
		case modeV0, modeVR1, modeVR2, modeVR3, modeVL1, modeVL2, modeVL3:
			d.r.pos += int(e.n)
			a1 := b1 + vdelta[e.val]
			if a1 < a0 {
				d.soft = true
				a1 = a0
			}
			a0 = d.addChange(a1)
		case modeExt:
			v := d.r.peek(12)
			if v>>2 == 0x0f && d.r.avail(10) { // 0000001111
				d.r.pos += 10
				var st int
				a0, st = d.uncompressed(a0)
				if st != stOK {
					d.endWhite(a0)
					return st
				}
				continue
			}
			d.endWhite(a0)
			return stInvalid
		default:
			if d.r.peek(12) == eolValue && d.r.avail(12) {
				d.endWhite(a0)
				return stEOL
			}
			d.endWhite(a0)
			if !d.r.avail(12) {
				return stEOF
			}
			return stInvalid
		}
	}
	return stOK
}

var vdelta = [...]int{modeV0: 0, modeVR1: 1, modeVR2: 2, modeVR3: 3, modeVL1: -1, modeVL2: -2, modeVL3: -3}

// emitRow appends the coding line as a packed row.
func (d *decoder) emitRow(out []byte) []byte {
	n := len(out)
	out = append(out, make([]byte, d.stride)...)
	row := out[n:]
	cur := d.cur
	for i := 0; i < len(cur); i += 2 {
		x0 := int(cur[i])
		x1 := d.cols
		if i+1 < len(cur) {
			x1 = int(cur[i+1])
		}
		fillRun(row, x0, x1)
	}
	return out
}

func fillRun(row []byte, x0, x1 int) {
	if x0 >= x1 {
		return
	}
	b0, b1 := x0>>3, (x1-1)>>3
	m0 := byte(0xff >> uint(x0&7))
	m1 := byte(0xff << uint(7-(x1-1)&7))
	if b0 == b1 {
		row[b0] |= m0 & m1
		return
	}
	row[b0] |= m0
	for i := b0 + 1; i < b1; i++ {
		row[i] = 0xff
	}
	row[b1] |= m1
}

// nextRef makes the coding line the reference line.
func (d *decoder) nextRef() {
	d.ref, d.cur = d.cur, d.ref[:0]
	c := int32(d.cols)
	d.ref = append(d.ref, c, c, c)
}

// zeroTail reports whether only zero bits remain from pos.
func (d *decoder) zeroTail(pos int) bool {
	_, one := d.r.zerosFrom(pos)
	return !one
}

func (d *decoder) run(maxOut int) ([]byte, error) {
	p := d.p
	r := &d.r
	var out []byte
	if p.Rows > 0 {
		want := p.Rows
		if want > maxOut/d.stride+1 {
			want = maxOut/d.stride + 1
		}
		if c := want * d.stride; c <= maxOut && c <= 64<<20 {
			out = make([]byte, 0, c)
		}
	}
	endOfLine := p.EndOfLine

	// Stream start: fill and an optional EOL, then the first tag bit.
	if !d.mmr {
		r.skipFillIfZeros()
		if r.peek(12) == eolValue && r.avail(12) {
			r.pos += 12
			endOfLine = true
		}
	}
	next2D := p.K < 0
	if p.K > 0 && !r.eof() {
		next2D = r.peek(1) == 0
		r.pos++
	}

	var hardErr error
	rows := 0
	for p.Rows == 0 || rows < p.Rows {
		r.skipFillIfZeros() // no code starts with 12 zeros
		if r.eof() {
			break
		}
		if r.peek(12) == eolValue && r.avail(12) {
			// An EOL where a row should start: a second one ends the data.
			r.pos += 12
			if p.K > 0 && !r.eof() {
				next2D = r.peek(1) == 0
				r.pos++
			}
			r.skipFillIfZeros()
			if r.peek(12) == eolValue && r.avail(12) {
				r.pos += 12
				break
			}
			continue
		}
		if len(out)+d.stride > maxOut {
			return out, fmt.Errorf("%w: output exceeds %d bytes", ErrTooLarge, maxOut)
		}
		rowStart := r.pos
		d.cur = d.cur[:0]
		d.soft = false
		var st int
		if next2D {
			st = d.decode2D()
		} else {
			st = d.decode1D()
		}
		damagedRow := false
		if st != stOK {
			if d.zeroTail(rowStart) {
				r.pos = r.nbits
				break // only fill bits remain
			}
			last := p.Rows > 0 && rows == p.Rows-1
			if st == stEOF {
				if p.Rows > 0 && !last {
					hardErr = fmt.Errorf("%w: data ends in row %d", ErrTruncated, rows)
				}
				if p.Rows > 0 || r.pos > rowStart {
					out = d.emitRow(out) // short row, completed with white
					rows++
				}
				break
			}
			damagedRow = true
			if !endOfLine && st != stEOL {
				if p.Rows > 0 {
					out = d.emitRow(out)
					rows++
				}
				hardErr = fmt.Errorf("%w: invalid code in row %d", ErrDamaged, rows)
				break
			}
		}
		if d.soft {
			damagedRow = true
		}
		if damagedRow {
			d.damaged++
		}
		out = d.emitRow(out)
		rows++
		d.nextRef()
		if p.Rows > 0 && rows >= p.Rows {
			break
		}

		// End of row: EOL, alignment, tag bit, RTC/EOFB.
		gotEOL := false
		if endOfLine || !p.EncodedByteAlign || damagedRow {
			r.skipFillIfZeros()
			if r.peek(12) == eolValue && r.avail(12) {
				r.pos += 12
				gotEOL = true
			} else if damagedRow && endOfLine {
				if r.skipToEOL() {
					r.pos += 12
					gotEOL = true
				} else {
					break
				}
			}
		}
		if p.EncodedByteAlign && !gotEOL {
			if p.EndOfBlock && r.peek(24) == eofbValue && r.avail(24) {
				r.pos += 24 // unaligned EOFB
				break
			}
			r.align()
		}
		if r.eof() {
			break
		}
		if p.K > 0 {
			next2D = r.peek(1) == 0
			r.pos++
		}
		if p.EndOfBlock && !endOfLine && p.EncodedByteAlign && r.peek(24) == eofbValue && r.avail(24) {
			r.pos += 12
			gotEOL = true
		}
		if gotEOL {
			save := r.pos
			r.skipFillIfZeros()
			if r.peek(12) == eolValue && r.avail(12) {
				r.pos += 12
				break // RTC or EOFB
			}
			r.pos = save
		}
	}
	if d.mmr && r.peek(24) == eofbValue && r.avail(24) {
		r.pos += 24
	}
	if hardErr != nil {
		return out, hardErr
	}
	if p.Rows > 0 && rows < p.Rows && !d.mmr {
		return out, fmt.Errorf("%w: %d of %d rows", ErrTruncated, rows, p.Rows)
	}
	if d.damaged > p.DamagedRowsBeforeError {
		return out, fmt.Errorf("%w: %d damaged rows", ErrDamaged, d.damaged)
	}
	return out, nil
}

// skipFillIfZeros skips zero fill bits when at least 12 zeros follow, so
// that an EOL (if any) starts at pos; if only zeros remain it moves to the
// end of the data.
func (r *bitReader) skipFillIfZeros() {
	if r.peek(12) == 0 {
		r.skipFill()
	}
}

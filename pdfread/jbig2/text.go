package jbig2

import "fmt"

// Text region decoding procedure (T.88 6.4) and text region segments
// (7.4.3).

// Reference corners.
const (
	cornerBottomLeft = iota
	cornerTopLeft
	cornerBottomRight
	cornerTopRight
)

// textCtx holds the arithmetic contexts of the text region decoding
// procedure; symbol dictionaries share one across their aggregate symbols.
type textCtx struct {
	iadt, iafs, iads, iait, iari intCtx
	iardw, iardh, iardx, iardy   intCtx
	iaid                         []byte
	gr                           []byte
	grTemplate                   int
}

func newTextCtx(symCodeLen, grTemplate int) *textCtx {
	return &textCtx{
		iaid:       make([]byte, 1<<uint(symCodeLen)),
		gr:         make([]byte, refineContextSize[grTemplate]),
		grTemplate: grTemplate,
	}
}

type textParams struct {
	huff, refine bool
	w, h         int
	numInstances int
	logStrips    int
	syms         []*bitmap
	symCodeLen   int
	symCodes     *huffTable // Huffman symbol ID table; nil: fixed-length codes
	defPixel     int
	combOp       int
	transposed   bool
	refCorner    int
	dsOffset     int
	rTemplate    int
	rAT          [2]atPixel

	fs, ds, dt, rdw, rdh, rdx, rdy, rsize *huffTable
}

// textCoder abstracts over arithmetic and Huffman decoding.
type textCoder struct {
	m  *mq
	hr *bitReader
	c  *textCtx
}

func (tc *textCoder) int(cx *intCtx, t *huffTable) (int64, bool, error) {
	if tc.hr != nil {
		return t.decode(tc.hr)
	}
	v, ok := tc.m.decodeInt(cx)
	return v, ok, nil
}

func (tc *textCoder) intNoOOB(cx *intCtx, t *huffTable) (int64, error) {
	v, ok, err := tc.int(cx, t)
	if err == nil && !ok {
		err = fmt.Errorf("%w: unexpected OOB", ErrFormat)
	}
	return v, err
}

func floorDiv2(v int64) int64 { return v >> 1 }

// decodeText runs the text region decoding procedure.
func (d *decoder) decodeText(p *textParams, tc *textCoder) (*bitmap, error) {
	out, err := d.alloc(p.w, p.h)
	if err != nil {
		return nil, err
	}
	if p.defPixel != 0 {
		out.fill(1)
	}
	strips := int64(1) << uint(p.logStrips)
	c := tc.c
	stript, err := tc.intNoOOB(&c.iadt, p.dt)
	if err != nil {
		return out, err
	}
	stript *= -strips
	var firsts int64
	n := 0
	const lim = int64(1) << 40 // keeps coordinates far from overflow
	for n < p.numInstances {
		dt, err := tc.intNoOOB(&c.iadt, p.dt)
		if err != nil {
			return out, err
		}
		stript += dt * strips
		first := true
		var curs int64
		for {
			if first {
				dfs, err := tc.intNoOOB(&c.iafs, p.fs)
				if err != nil {
					return out, err
				}
				firsts += dfs
				curs = firsts
				first = false
			} else {
				ids, ok, err := tc.int(&c.iads, p.ds)
				if err != nil {
					return out, err
				}
				if !ok {
					break
				}
				curs += ids + int64(p.dsOffset)
			}
			if n >= p.numInstances {
				break
			}
			if stript > lim || stript < -lim || curs > lim || curs < -lim || firsts > lim || firsts < -lim {
				return out, fmt.Errorf("%w: text region coordinates out of range", ErrFormat)
			}
			var curt int64
			if strips != 1 {
				if tc.hr != nil {
					v, err := tc.hr.bits(p.logStrips)
					if err != nil {
						return out, err
					}
					curt = int64(v)
				} else {
					curt, _ = tc.m.decodeInt(&c.iait)
				}
			}
			t := stript + curt
			var id int
			if tc.hr != nil {
				if p.symCodes != nil {
					v, err := p.symCodes.decodeNoOOB(tc.hr)
					if err != nil {
						return out, err
					}
					id = int(v)
				} else {
					v, err := tc.hr.bits(p.symCodeLen)
					if err != nil {
						return out, err
					}
					id = int(v)
				}
			} else {
				id = tc.m.decodeIAID(c.iaid, p.symCodeLen)
			}
			if id < 0 || id >= len(p.syms) {
				return out, fmt.Errorf("%w: symbol ID %d out of range", ErrFormat, id)
			}
			ib := p.syms[id]
			ri := 0
			if p.refine {
				if tc.hr != nil {
					if ri, err = tc.hr.bit(); err != nil {
						return out, err
					}
				} else {
					if v, _ := tc.m.decodeInt(&c.iari); v != 0 {
						ri = 1
					}
				}
			}
			if ri != 0 {
				if ib, err = d.textRefine(p, tc, ib); err != nil {
					return out, err
				}
			}
			wi, hi := int64(ib.w), int64(ib.h)
			if !p.transposed && (p.refCorner == cornerTopRight || p.refCorner == cornerBottomRight) {
				curs += wi - 1
			} else if p.transposed && (p.refCorner == cornerBottomLeft || p.refCorner == cornerBottomRight) {
				curs += hi - 1
			}
			si := curs
			var x, y int64
			if !p.transposed {
				x, y = si, t
				if p.refCorner == cornerTopRight || p.refCorner == cornerBottomRight {
					x = si - wi + 1
				}
				if p.refCorner == cornerBottomLeft || p.refCorner == cornerBottomRight {
					y = t - hi + 1
				}
			} else {
				x, y = t, si
				if p.refCorner == cornerTopRight || p.refCorner == cornerBottomRight {
					x = t - wi + 1
				}
				if p.refCorner == cornerBottomLeft || p.refCorner == cornerBottomRight {
					y = si - hi + 1
				}
			}
			if err := d.charge(16 + compose(out, ib, clampCoord(x), clampCoord(y), p.combOp)); err != nil {
				return out, err
			}
			if !p.transposed && (p.refCorner == cornerTopLeft || p.refCorner == cornerBottomLeft) {
				curs += wi - 1
			} else if p.transposed && (p.refCorner == cornerTopLeft || p.refCorner == cornerTopRight) {
				curs += hi - 1
			}
			n++
		}
	}
	return out, nil
}

func clampCoord(v int64) int {
	if v > maxDim {
		return maxDim
	}
	if v < -maxDim {
		return -maxDim
	}
	return int(v)
}

// textRefine decodes the refinement of symbol instance ib (6.4.11).
func (d *decoder) textRefine(p *textParams, tc *textCoder, ib *bitmap) (*bitmap, error) {
	c := tc.c
	rdw, err := tc.intNoOOB(&c.iardw, p.rdw)
	if err != nil {
		return nil, err
	}
	rdh, err := tc.intNoOOB(&c.iardh, p.rdh)
	if err != nil {
		return nil, err
	}
	rdx, err := tc.intNoOOB(&c.iardx, p.rdx)
	if err != nil {
		return nil, err
	}
	rdy, err := tc.intNoOOB(&c.iardy, p.rdy)
	if err != nil {
		return nil, err
	}
	m := tc.m
	var after int
	if tc.hr != nil {
		size, err := p.rsize.decodeNoOOB(tc.hr)
		if err != nil {
			return nil, err
		}
		tc.hr.align()
		start := tc.hr.bytePos()
		if size < 0 || size > int64(len(tc.hr.data)-start) {
			return nil, errTruncated
		}
		m = newMQ(tc.hr.data[start : start+int(size)])
		after = start + int(size)
	}
	gw, gh := int64(ib.w)+rdw, int64(ib.h)+rdh
	if gw < 0 || gh < 0 || gw > maxDim || gh > maxDim {
		return nil, fmt.Errorf("%w: bad refinement size", ErrFormat)
	}
	rp := refineParams{
		w: int(gw), h: int(gh), template: p.rTemplate, ref: ib,
		dx: clampCoord(floorDiv2(rdw) + rdx), dy: clampCoord(floorDiv2(rdh) + rdy),
		at: p.rAT,
	}
	out, err := d.alloc(rp.w, rp.h)
	if err != nil {
		return nil, err
	}
	decodeRefine(m, c.gr, &rp, out)
	if tc.hr != nil {
		tc.hr.pos = after * 8
	}
	return out, nil
}

// symbolsFromRefs gathers the exported symbols of the referred symbol
// dictionaries and the referred code tables.
func (d *decoder) symbolsFromRefs(s *segment) ([]*bitmap, []*huffTable, error) {
	var syms []*bitmap
	var tables []*huffTable
	total := 0
	for _, r := range s.refs {
		rs := d.lookup(r)
		if rs == nil {
			continue
		}
		switch rs.typ {
		case segSymbolDict:
			total += len(rs.symbols)
			if total > maxSymbols {
				return nil, nil, fmt.Errorf("%w: too many symbols", ErrTooLarge)
			}
			d.symRefs -= int64(len(rs.symbols))
			if d.symRefs < 0 {
				return nil, nil, fmt.Errorf("%w: too many symbol references", ErrTooLarge)
			}
			syms = append(syms, rs.symbols...)
		case segTables:
			if rs.table != nil {
				tables = append(tables, rs.table)
			}
		}
	}
	return syms, tables, nil
}

// tablePicker hands out user tables in order.
type tablePicker struct {
	user []*huffTable
	err  error
}

func (tp *tablePicker) pick(sel int, std ...int) *huffTable {
	if sel < len(std) && std[sel] > 0 {
		return stdTable(std[sel])
	}
	if sel == 3 || (sel == 1 && len(std) == 1) {
		if len(tp.user) == 0 {
			if tp.err == nil {
				tp.err = fmt.Errorf("%w: missing user code table", ErrFormat)
			}
			return nil
		}
		t := tp.user[0]
		tp.user = tp.user[1:]
		return t
	}
	if tp.err == nil {
		tp.err = fmt.Errorf("%w: bad Huffman table selection", ErrFormat)
	}
	return nil
}

func (d *decoder) textRegionSeg(s *segment) error {
	ri, err := parseRegionInfo(s.data)
	if err != nil {
		return err
	}
	data := s.data[17:]
	if len(data) < 2 {
		return errTruncated
	}
	flags := be16(data)
	pos := 2
	p := textParams{
		w: ri.w, h: ri.h,
		huff:       flags&1 != 0,
		refine:     flags&2 != 0,
		logStrips:  flags >> 2 & 3,
		refCorner:  flags >> 4 & 3,
		transposed: flags&0x40 != 0,
		combOp:     flags >> 7 & 3,
		defPixel:   flags >> 9 & 1,
		dsOffset:   flags >> 10 & 31,
		rTemplate:  flags >> 15 & 1,
	}
	if p.dsOffset >= 16 {
		p.dsOffset -= 32
	}
	hflags := 0
	if p.huff {
		if len(data) < pos+2 {
			return errTruncated
		}
		hflags = be16(data[pos:])
		pos += 2
	}
	if p.refine && p.rTemplate == 0 {
		if len(data) < pos+4 {
			return errTruncated
		}
		p.rAT[0] = readAT(data[pos:])
		p.rAT[1] = readAT(data[pos+2:])
		pos += 4
	}
	if len(data) < pos+4 {
		return errTruncated
	}
	ninst := be32(data[pos:])
	pos += 4
	if ninst > maxInstances {
		return fmt.Errorf("%w: %d symbol instances", ErrTooLarge, ninst)
	}
	p.numInstances = int(ninst)
	syms, tables, err := d.symbolsFromRefs(s)
	if err != nil {
		return err
	}
	p.syms = syms
	p.symCodeLen = ceilLog2(len(syms))
	tc := &textCoder{}
	if p.huff {
		tp := &tablePicker{user: tables}
		p.fs = tp.pick(hflags&3, 6, 7)
		p.ds = tp.pick(hflags>>2&3, 8, 9, 10)
		p.dt = tp.pick(hflags>>4&3, 11, 12, 13)
		if p.refine {
			p.rdw = tp.pick(hflags>>6&3, 14, 15)
			p.rdh = tp.pick(hflags>>8&3, 14, 15)
			p.rdx = tp.pick(hflags>>10&3, 14, 15)
			p.rdy = tp.pick(hflags>>12&3, 14, 15)
			p.rsize = tp.pick(hflags>>14&1, 1)
		}
		if tp.err != nil {
			return tp.err
		}
		hr := &bitReader{data: data[pos:]}
		if p.symCodes, err = readSymbolIDTable(hr, len(syms)); err != nil {
			return err
		}
		hr.align()
		tc.hr = hr
		tc.c = newTextCtx(0, p.rTemplate)
	} else {
		tc.m = newMQ(data[pos:])
		tc.c = newTextCtx(p.symCodeLen, p.rTemplate)
	}
	if err := d.charge(int64(p.numInstances) + (int64(refineContextSize[p.rTemplate])+1<<uint(p.symCodeLen)+10*512)>>4); err != nil {
		return err
	}
	b, derr := d.decodeText(&p, tc)
	if b == nil {
		return derr
	}
	if p.combOp > opXNOR {
		p.combOp = opOR
	}
	if err := d.placeRegion(s, ri, b, isImmediate(s.typ)); err != nil {
		return err
	}
	return derr
}

// readSymbolIDTable decodes the symbol ID Huffman table (7.4.3.1.7).
func readSymbolIDTable(r *bitReader, numSyms int) (*huffTable, error) {
	run := make([]huffLine, 35)
	for i := range run {
		v, err := r.bits(4)
		if err != nil {
			return nil, err
		}
		run[i] = huffLine{prefLen: int(v), low: int64(i)}
	}
	rt, err := newHuffTable(run)
	if err != nil {
		return nil, err
	}
	lens := make([]huffLine, numSyms)
	for i := 0; i < numSyms; {
		code, err := rt.decodeNoOOB(r)
		if err != nil {
			return nil, err
		}
		var n, val int
		switch {
		case code < 32:
			n, val = 1, int(code)
		case code == 32:
			if i == 0 {
				return nil, fmt.Errorf("%w: bad symbol ID table", ErrFormat)
			}
			v, err := r.bits(2)
			if err != nil {
				return nil, err
			}
			n, val = 3+int(v), lens[i-1].prefLen
		case code == 33:
			v, err := r.bits(3)
			if err != nil {
				return nil, err
			}
			n = 3 + int(v)
		default:
			v, err := r.bits(7)
			if err != nil {
				return nil, err
			}
			n = 11 + int(v)
		}
		for j := 0; j < n && i < numSyms; j++ {
			lens[i] = huffLine{prefLen: val, low: int64(i)}
			i++
		}
	}
	return newHuffTable(lens)
}

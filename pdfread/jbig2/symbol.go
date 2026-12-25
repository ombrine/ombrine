package jbig2

import "fmt"

// Symbol dictionary decoding procedure (T.88 6.5) and symbol dictionary
// segments (7.4.2).

var emptyBitmap = &bitmap{}

func (d *decoder) symbolDictSeg(s *segment) error {
	data := s.data
	if len(data) < 2 {
		return errTruncated
	}
	flags := be16(data)
	pos := 2
	huff := flags&1 != 0
	refagg := flags&2 != 0
	selDH, selDW := flags>>2&3, flags>>4&3
	selBM, selAgg := flags>>6&1, flags>>7&1
	ctxUsed, ctxRetained := flags&0x100 != 0, flags&0x200 != 0
	template, rtemplate := flags>>10&3, flags>>12&1
	var at [4]atPixel
	if !huff {
		n := 1
		if template == 0 {
			n = 4
		}
		if len(data) < pos+2*n {
			return errTruncated
		}
		for i := 0; i < n; i++ {
			at[i] = readAT(data[pos:])
			pos += 2
		}
	}
	var rat [2]atPixel
	if refagg && rtemplate == 0 {
		if len(data) < pos+4 {
			return errTruncated
		}
		rat[0], rat[1] = readAT(data[pos:]), readAT(data[pos+2:])
		pos += 4
	}
	if len(data) < pos+8 {
		return errTruncated
	}
	numEx, numNew := int64(be32(data[pos:])), int64(be32(data[pos+4:]))
	pos += 8
	inSyms, tables, err := d.symbolsFromRefs(s)
	if err != nil {
		return err
	}
	nIn := len(inSyms)
	if numNew > maxSymbols || int64(nIn)+numNew > maxSymbols {
		return fmt.Errorf("%w: %d new symbols", ErrTooLarge, numNew)
	}
	if numEx > int64(nIn)+numNew {
		return fmt.Errorf("%w: bad exported symbol count", ErrFormat)
	}
	if err := d.charge(16 * numNew); err != nil {
		return err
	}
	if d.symRefs -= numNew; d.symRefs < 0 {
		return fmt.Errorf("%w: too many symbols", ErrTooLarge)
	}
	total := nIn + int(numNew)
	all := make([]*bitmap, total)
	copy(all, inSyms)
	for i := nIn; i < total; i++ {
		all[i] = emptyBitmap
	}
	symCodeLen := ceilLog2(total)

	sd := &symDecoder{d: d, data: data[pos:], huff: huff, refagg: refagg,
		template: template, rtemplate: rtemplate, at: at, rat: rat,
		all: all, nIn: nIn, symCodeLen: symCodeLen}
	ctxCost := int64(refineContextSize[rtemplate]) + 1<<uint(symCodeLen) + 16*512
	if !huff {
		ctxCost += int64(genericContextSize[template])
	}
	if err := d.charge(ctxCost >> 4); err != nil {
		return err
	}
	if huff {
		tp := &tablePicker{user: tables}
		sd.tDH = tp.pick(selDH, 4, 5)
		sd.tDW = tp.pick(selDW, 2, 3)
		sd.tBM = tp.pick(selBM, 1)
		sd.tAgg = tp.pick(selAgg, 1)
		if tp.err != nil {
			return tp.err
		}
		sd.hr = &bitReader{data: sd.data}
		sd.tc = &textCoder{hr: sd.hr, c: newTextCtx(0, rtemplate)}
	} else {
		sd.m = newMQ(sd.data)
		sd.tc = &textCoder{m: sd.m, c: newTextCtx(symCodeLen, rtemplate)}
		sd.gb = make([]byte, genericContextSize[template])
	}
	// Reuse retained contexts of the last referred dictionary.
	if ctxUsed {
		for i := len(s.refs) - 1; i >= 0; i-- {
			rs := d.lookup(s.refs[i])
			if rs == nil || rs.typ != segSymbolDict {
				continue
			}
			if rs.gbStats != nil && sd.gb != nil && rs.gbTempl == template && len(rs.gbStats) == len(sd.gb) {
				copy(sd.gb, rs.gbStats)
			}
			if rs.grStats != nil && rs.grTempl == rtemplate && len(rs.grStats) == len(sd.tc.c.gr) {
				copy(sd.tc.c.gr, rs.grStats)
			}
			break
		}
	}
	derr := sd.decode(int(numNew))
	// Export even after an error so that later regions can use what was
	// decoded.
	exported, eerr := sd.export(int(numEx))
	s.symbols = exported
	if ctxRetained {
		if err := d.chargeBytes(int64(len(sd.gb) + len(sd.tc.c.gr))); err != nil {
			return err
		}
		s.gbStats, s.gbTempl = sd.gb, template
		s.grStats, s.grTempl = sd.tc.c.gr, rtemplate
	}
	if derr != nil {
		return derr
	}
	return eerr
}

type symDecoder struct {
	d          *decoder
	data       []byte
	huff       bool
	refagg     bool
	template   int
	rtemplate  int
	at         [4]atPixel
	rat        [2]atPixel
	all        []*bitmap
	nIn        int
	symCodeLen int

	m                      *mq
	hr                     *bitReader
	tc                     *textCoder
	gb                     []byte
	iadh, iadw, iaex, iaai intCtx
	tDH, tDW, tBM, tAgg    *huffTable
}

func (sd *symDecoder) int(cx *intCtx, t *huffTable) (int64, bool, error) {
	if sd.huff {
		return t.decode(sd.hr)
	}
	v, ok := sd.m.decodeInt(cx)
	return v, ok, nil
}

func (sd *symDecoder) decode(numNew int) error {
	d := sd.d
	var hcHeight int64
	decoded := 0
	classes := 0
	var widths []int
	for decoded < numNew {
		classes++
		if classes > numNew+16 {
			return fmt.Errorf("%w: too many height classes", ErrFormat)
		}
		dh, ok, err := sd.int(&sd.iadh, sd.tDH)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: OOB height class delta", ErrFormat)
		}
		hcHeight += dh
		if hcHeight < 0 || hcHeight > maxDim {
			return fmt.Errorf("%w: bad height class height", ErrFormat)
		}
		var symWidth, totWidth int64
		first := decoded
		widths = widths[:0]
		for {
			dw, ok, err := sd.int(&sd.iadw, sd.tDW)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			if decoded >= numNew {
				return fmt.Errorf("%w: too many symbols in height class", ErrFormat)
			}
			symWidth += dw
			if symWidth < 0 || symWidth > maxDim {
				return fmt.Errorf("%w: bad symbol width", ErrFormat)
			}
			totWidth += symWidth
			if totWidth > maxDim {
				return fmt.Errorf("%w: height class too wide", ErrTooLarge)
			}
			if err := d.charge(4); err != nil {
				return err
			}
			if !sd.huff || sd.refagg {
				b, err := sd.symbolBitmap(int(symWidth), int(hcHeight), decoded)
				if b != nil {
					sd.all[sd.nIn+decoded] = b
				}
				if err != nil {
					return err
				}
			} else {
				widths = append(widths, int(symWidth))
			}
			decoded++
		}
		if sd.huff && !sd.refagg {
			if err := sd.collective(int(totWidth), int(hcHeight), first, widths); err != nil {
				return err
			}
		}
	}
	return nil
}

// symbolBitmap decodes one symbol bitmap (6.5.8).
func (sd *symDecoder) symbolBitmap(w, h, decoded int) (*bitmap, error) {
	d := sd.d
	if !sd.refagg {
		b, err := d.alloc(w, h)
		if err != nil {
			return nil, err
		}
		p := genericParams{w: w, h: h, template: sd.template, at: sd.at}
		decodeGenericArith(sd.m, sd.gb, &p, b)
		return b, nil
	}
	ninst, ok, err := sd.int(&sd.iaai, sd.tAgg)
	if err != nil {
		return nil, err
	}
	if !ok || ninst < 1 || ninst > maxInstances {
		return nil, fmt.Errorf("%w: bad aggregate instance count", ErrFormat)
	}
	syms := sd.all[:sd.nIn+decoded]
	c := sd.tc.c
	if ninst == 1 {
		var id int
		var rdx, rdy int64
		m := sd.m
		after := -1
		if sd.huff {
			v, err := sd.hr.bits(sd.symCodeLen)
			if err != nil {
				return nil, err
			}
			id = int(v)
			if rdx, err = stdTable(15).decodeNoOOB(sd.hr); err != nil {
				return nil, err
			}
			if rdy, err = stdTable(15).decodeNoOOB(sd.hr); err != nil {
				return nil, err
			}
			size, err := stdTable(1).decodeNoOOB(sd.hr)
			if err != nil {
				return nil, err
			}
			sd.hr.align()
			start := sd.hr.bytePos()
			if size < 0 || size > int64(len(sd.data)-start) {
				return nil, errTruncated
			}
			m = newMQ(sd.data[start : start+int(size)])
			after = start + int(size)
		} else {
			id = sd.m.decodeIAID(c.iaid, sd.symCodeLen)
			rdx, _ = sd.m.decodeInt(&c.iardx)
			rdy, _ = sd.m.decodeInt(&c.iardy)
		}
		if id < 0 || id >= len(syms) {
			return nil, fmt.Errorf("%w: symbol ID %d out of range", ErrFormat, id)
		}
		rp := refineParams{w: w, h: h, template: sd.rtemplate, ref: syms[id],
			dx: clampCoord(rdx), dy: clampCoord(rdy), at: sd.rat}
		b, err := d.alloc(w, h)
		if err != nil {
			return nil, err
		}
		decodeRefine(m, c.gr, &rp, b)
		if after >= 0 {
			sd.hr.pos = after * 8
		}
		return b, nil
	}
	// Aggregate of several symbols: text region decoding procedure with
	// the parameters of Table 17.
	tp := textParams{
		huff: sd.huff, refine: true, w: w, h: h, numInstances: int(ninst),
		syms: syms, symCodeLen: sd.symCodeLen, refCorner: cornerTopLeft,
		rTemplate: sd.rtemplate, rAT: sd.rat, combOp: opOR,
		fs: stdTable(6), ds: stdTable(8), dt: stdTable(11), rdw: stdTable(15),
		rdh: stdTable(15), rdx: stdTable(15), rdy: stdTable(15), rsize: stdTable(1),
	}
	if err := d.charge(ninst); err != nil {
		return nil, err
	}
	return d.decodeText(&tp, sd.tc)
}

// collective decodes a height class collective bitmap (6.5.9).
func (sd *symDecoder) collective(totWidth, h, first int, widths []int) error {
	d := sd.d
	size, err := sd.tBM.decodeNoOOB(sd.hr)
	if err != nil {
		return err
	}
	sd.hr.align()
	start := sd.hr.bytePos()
	if size < 0 || size > int64(len(sd.data)-start) {
		return errTruncated
	}
	var coll *bitmap
	if size == 0 {
		// Uncompressed.
		coll, err = d.alloc(totWidth, h)
		if err != nil {
			return err
		}
		n := coll.stride * h
		if n > len(sd.data)-start {
			return errTruncated
		}
		copy(coll.data, sd.data[start:start+n])
		size = int64(n)
	} else {
		coll, _, err = d.decodeMMR(sd.data[start:start+int(size)], totWidth, h)
		if coll == nil {
			return err
		}
	}
	sd.hr.pos = (start + int(size)) * 8
	x := 0
	for i, w := range widths {
		b, aerr := d.alloc(w, h)
		if aerr != nil {
			return aerr
		}
		coll.subInto(b, x, 0)
		if cerr := d.charge(int64(h) * int64(b.stride+2)); cerr != nil {
			return cerr
		}
		sd.all[sd.nIn+first+i] = b
		x += w
	}
	return err
}

// export decodes the export flags (6.5.10) and returns the exported
// symbols.
func (sd *symDecoder) export(numEx int) ([]*bitmap, error) {
	d := sd.d
	total := len(sd.all)
	ex := make([]*bitmap, 0, numEx)
	cur := false
	idx := 0
	for iter := 0; idx < total; iter++ {
		if iter > 2*total+2 {
			return ex, fmt.Errorf("%w: bad export flags", ErrFormat)
		}
		var run int64
		var ok bool
		var err error
		if sd.huff {
			run, ok, err = stdTable(1).decode(sd.hr)
		} else {
			run, ok = sd.m.decodeInt(&sd.iaex)
		}
		if err != nil {
			return ex, err
		}
		if !ok || run < 0 || run > int64(total-idx) {
			return ex, fmt.Errorf("%w: bad export run length", ErrFormat)
		}
		if cur {
			d.symRefs -= run
			if d.symRefs < 0 {
				return ex, fmt.Errorf("%w: too many symbol references", ErrTooLarge)
			}
			ex = append(ex, sd.all[idx:idx+int(run)]...)
		}
		idx += int(run)
		cur = !cur
	}
	if len(ex) > numEx {
		ex = ex[:numEx]
	}
	return ex, nil
}

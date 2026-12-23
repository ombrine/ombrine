package jbig2

// Test-only encoders for symbol dictionaries, text regions and halftones.

import "sort"

type inst struct {
	id, x, y int
	refined  *bitmap // when non-nil, the instance is coded as a refinement
	rdx, rdy int
}

type textOpts struct {
	huff       bool
	corner     int
	transposed bool
	logStrips  int
	dsOffset   int
	combOp     int
	defPixel   int
	refine     bool
	rtemplate  int
	rat        [2]atPixel
}

// textEnc writes text region symbol instances (6.4) arithmetically or with
// Huffman tables.
type textEnc struct {
	huff bool
	e    *mqEnc
	c    *textCtx
	w    *bitWriter

	fs, ds, dt, rdw, rdh, rdx, rdy, rsize *huffTable
	symCodeLen                            int
	symCodes                              []uint64 // Huffman symbol ID codes (fixed length symCodeLen)
}

func (te *textEnc) int(cx *intCtx, t *huffTable, v int64, oob bool) {
	if te.huff {
		huffEncode(te.w, t, v, oob)
	} else {
		te.e.encodeInt(cx, v, oob)
	}
}

func finalSize(syms []*bitmap, in inst) (int, int) {
	if in.refined != nil {
		return in.refined.w, in.refined.h
	}
	return syms[in.id].w, syms[in.id].h
}

// encodeInstances writes the instances of one text region.
func (te *textEnc) encodeInstances(syms []*bitmap, insts []inst, o textOpts) {
	strips := 1 << uint(o.logStrips)
	type item struct {
		in       inst
		s, t, st int
		wi, hi   int
	}
	items := make([]item, len(insts))
	for i, in := range insts {
		wi, hi := finalSize(syms, in)
		var s, t int
		right := o.corner == cornerTopRight || o.corner == cornerBottomRight
		bottom := o.corner == cornerBottomLeft || o.corner == cornerBottomRight
		if !o.transposed {
			s, t = in.x, in.y
			if right {
				s = in.x + wi - 1
			}
			if bottom {
				t = in.y + hi - 1
			}
		} else {
			s, t = in.y, in.x
			if right {
				t = in.x + wi - 1
			}
			if bottom {
				s = in.y + hi - 1
			}
		}
		st := t
		if st >= 0 {
			st = st / strips * strips
		} else {
			st = -((-st + strips - 1) / strips) * strips
		}
		items[i] = item{in, s, t, st, wi, hi}
	}
	sort.SliceStable(items, func(a, b int) bool { return items[a].st < items[b].st })
	c := te.c
	stript := 0
	if te.huff {
		// B.11 only codes positive deltas: start below the first strip.
		v0 := 1
		if len(items) > 0 && items[0].st < 0 {
			v0 = -items[0].st/strips + 1
		}
		te.int(&c.iadt, te.dt, int64(v0), false)
		stript = -v0 * strips
	} else {
		te.int(&c.iadt, te.dt, 0, false)
	}
	firsts := 0
	for i := 0; i < len(items); {
		j := i
		for j < len(items) && items[j].st == items[i].st {
			j++
		}
		te.int(&c.iadt, te.dt, int64((items[i].st-stript)/strips), false)
		stript = items[i].st
		curs := 0
		for k := i; k < j; k++ {
			it := items[k]
			pre, post := 0, 0
			if !o.transposed {
				if o.corner == cornerTopRight || o.corner == cornerBottomRight {
					pre = it.wi - 1
				} else {
					post = it.wi - 1
				}
			} else {
				if o.corner == cornerBottomLeft || o.corner == cornerBottomRight {
					pre = it.hi - 1
				} else {
					post = it.hi - 1
				}
			}
			before := it.s - pre
			if k == i {
				te.int(&c.iafs, te.fs, int64(before-firsts), false)
				firsts = before
			} else {
				te.int(&c.iads, te.ds, int64(before-curs-o.dsOffset), false)
			}
			if strips > 1 {
				if te.huff {
					te.w.put(uint64(it.t-stript), o.logStrips)
				} else {
					te.e.encodeInt(&c.iait, int64(it.t-stript), false)
				}
			}
			if te.huff {
				if te.symCodes != nil {
					te.w.put(te.symCodes[it.in.id], te.symCodeLen)
				} else {
					te.w.put(uint64(it.in.id), te.symCodeLen)
				}
			} else {
				te.e.encodeIAID(c.iaid, te.symCodeLen, it.in.id)
			}
			if o.refine {
				ri := 0
				if it.in.refined != nil {
					ri = 1
				}
				if te.huff {
					te.w.put(uint64(ri), 1)
				} else {
					te.e.encodeInt(&c.iari, int64(ri), false)
				}
				if ri != 0 {
					te.encodeRefinement(syms[it.in.id], it.in, o)
				}
			}
			curs = it.s + post
		}
		te.int(&c.iads, te.ds, 0, true)
		i = j
	}
}

func (te *textEnc) encodeRefinement(sym *bitmap, in inst, o textOpts) {
	c := te.c
	rdw, rdh := in.refined.w-sym.w, in.refined.h-sym.h
	te.int(&c.iardw, te.rdw, int64(rdw), false)
	te.int(&c.iardh, te.rdh, int64(rdh), false)
	te.int(&c.iardx, te.rdx, int64(in.rdx), false)
	te.int(&c.iardy, te.rdy, int64(in.rdy), false)
	p := refineParams{w: in.refined.w, h: in.refined.h, template: o.rtemplate, ref: sym,
		dx: rdw>>1 + in.rdx, dy: rdh>>1 + in.rdy, at: o.rat}
	if te.huff {
		e := newMQEnc()
		encodeRefine(e, c.gr, in.refined, &p)
		b := e.finish()
		huffEncode(te.w, te.rsize, int64(len(b)), false)
		te.w.bytes(b)
		return
	}
	encodeRefine(te.e, c.gr, in.refined, &p)
}

// textRegionData builds a text region segment's data. For Huffman coding,
// standard tables are used (FS B.6, DS B.8, DT B.11, refinement B.15,
// RSIZE B.1) and a symbol ID table with fixed-length codes.
func textRegionData(w, h, x, y int, op byte, syms []*bitmap, insts []inst, o textOpts) []byte {
	b := regionInfoBytes(w, h, x, y, op)
	flags := 0
	if o.huff {
		flags |= 1
	}
	if o.refine {
		flags |= 2
	}
	flags |= o.logStrips<<2 | o.corner<<4 | o.combOp<<7 | o.defPixel<<9 | (o.dsOffset&31)<<10 | o.rtemplate<<15
	if o.transposed {
		flags |= 0x40
	}
	b = put16(b, flags)
	if o.huff {
		hf := 0 // FS B.6, DS B.8, DT B.11
		if o.refine {
			hf |= 1<<6 | 1<<8 | 1<<10 | 1<<12 // B.15
		}
		b = put16(b, hf)
	}
	if o.refine && o.rtemplate == 0 {
		b = append(b, byte(int8(o.rat[0].x)), byte(int8(o.rat[0].y)), byte(int8(o.rat[1].x)), byte(int8(o.rat[1].y)))
	}
	b = put32(b, uint32(len(insts)))
	codeLen := ceilLog2(len(syms))
	te := &textEnc{huff: o.huff, symCodeLen: codeLen}
	if o.huff {
		te.w = &bitWriter{}
		te.c = newTextCtx(0, o.rtemplate)
		te.fs, te.ds, te.dt = stdTable(6), stdTable(8), stdTable(11)
		te.rdw, te.rdh, te.rdx, te.rdy, te.rsize = stdTable(15), stdTable(15), stdTable(15), stdTable(15), stdTable(1)
		te.symCodes = writeSymbolIDTable(te.w, len(syms), codeLen)
		te.w.align()
		te.encodeInstances(syms, insts, o)
		return append(b, te.w.out...)
	}
	te.e = newMQEnc()
	te.c = newTextCtx(codeLen, o.rtemplate)
	te.encodeInstances(syms, insts, o)
	return append(b, te.e.finish()...)
}

// writeSymbolIDTable writes a symbol ID table giving every symbol a code of
// length codeLen (at least 1) and returns the codes. It uses run codes 32
// (repeat) to exercise them.
func writeSymbolIDTable(w *bitWriter, n, codeLen int) []uint64 {
	if codeLen == 0 {
		codeLen = 1
	}
	// Run code lengths: all 35 run codes get length 6.
	runLines := make([]huffLine, 35)
	for i := range runLines {
		runLines[i] = huffLine{prefLen: 6, low: int64(i)}
		w.put(6, 4)
	}
	rc := huffCodes(runLines)
	for i := 0; i < n; {
		if i > 0 && n-i >= 3 {
			k := n - i
			if k > 6 {
				k = 6
			}
			w.put(rc[32], 6)
			w.put(uint64(k-3), 2)
			i += k
			continue
		}
		w.put(rc[codeLen], 6)
		i++
	}
	lines := make([]huffLine, n)
	for i := range lines {
		lines[i] = huffLine{prefLen: codeLen, low: int64(i)}
	}
	return huffCodes(lines)
}

// symbolDictData builds an arithmetic (or Huffman, with uncompressed
// collective bitmaps) symbol dictionary without refinement. syms must be
// sorted by height (and, for Huffman, by width within a height); export
// gives the export flag of each input-then-new symbol.
func symbolDictData(syms []*bitmap, nIn int, export []bool, huff bool, template int, at [4]atPixel) []byte {
	flags := template << 10
	if huff {
		flags = 1
	}
	b := put16(nil, flags)
	if !huff {
		n := 1
		if template == 0 {
			n = 4
		}
		for i := 0; i < n; i++ {
			b = append(b, byte(int8(at[i].x)), byte(int8(at[i].y)))
		}
	}
	nEx := 0
	for _, f := range export {
		if f {
			nEx++
		}
	}
	b = put32(b, uint32(nEx))
	b = put32(b, uint32(len(syms)))
	var e *mqEnc
	var w *bitWriter
	var c [4]intCtx // IADH, IADW, IAEX
	gb := make([]byte, genericContextSize[template])
	putInt := func(cx *intCtx, t int, v int64, oob bool) {
		if huff {
			huffEncode(w, stdTable(t), v, oob)
		} else {
			e.encodeInt(cx, v, oob)
		}
	}
	if huff {
		w = &bitWriter{}
	} else {
		e = newMQEnc()
	}
	prevH := 0
	for i := 0; i < len(syms); {
		j := i
		for j < len(syms) && syms[j].h == syms[i].h {
			j++
		}
		h := syms[i].h
		putInt(&c[0], 4, int64(h-prevH), false)
		prevH = h
		prevW := 0
		totW := 0
		for k := i; k < j; k++ {
			putInt(&c[1], 2, int64(syms[k].w-prevW), false)
			prevW = syms[k].w
			totW += syms[k].w
			if !huff {
				encodeGeneric(e, gb, syms[k], template, false, at, nil)
			}
		}
		putInt(&c[1], 2, 0, true)
		if huff {
			// Uncompressed collective bitmap.
			coll := newBM(totW, h)
			x := 0
			for k := i; k < j; k++ {
				refCompose(coll, syms[k], x, 0, opOR)
				x += syms[k].w
			}
			huffEncode(w, stdTable(1), 0, false)
			w.bytes(coll.data)
		}
		i = j
	}
	// Export flags as run lengths.
	cur := false
	for i := 0; i < len(export); {
		j := i
		for j < len(export) && export[j] == cur {
			j++
		}
		putInt(&c[2], 1, int64(j-i), false)
		cur = !cur
		i = j
	}
	if huff {
		return append(b, w.out...)
	}
	return append(b, e.finish()...)
}

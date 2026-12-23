package jbig2

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"testing"
)

func decodeOK(t *testing.T, data, globals []byte) (int, int, []byte) {
	t.Helper()
	w, h, bits, err := Decode(data, globals, Options{})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return w, h, bits
}

func expectPage(t *testing.T, name string, data, globals []byte, want *bitmap) {
	t.Helper()
	w, h, bits := decodeOK(t, data, globals)
	if !bmEqual(want, w, h, bits) {
		t.Fatalf("%s: decoded page differs (got %dx%d, want %dx%d)", name, w, h, want.w, want.h)
	}
}

func TestStandardTablesKraft(t *testing.T) {
	for i, tl := range standardTableLines {
		sum := 0.0
		for _, l := range tl {
			sum += 1 / float64(int64(1)<<uint(l[0]))
		}
		if sum != 1 {
			t.Errorf("table B.%d: Kraft sum %v", i+1, sum)
		}
		// Ranges must tile the integers.
		var lines []huffLine
		for _, l := range tl {
			if l[3] == lineNormal {
				lines = append(lines, huffLine{rangeLen: int(l[1]), low: l[2]})
			}
		}
		sort.Slice(lines, func(a, b int) bool { return lines[a].low < lines[b].low })
		for j := 1; j < len(lines); j++ {
			if lines[j-1].low+int64(1)<<uint(lines[j-1].rangeLen) != lines[j].low {
				t.Errorf("table B.%d: gap before %d", i+1, lines[j].low)
			}
		}
	}
}

func TestHuffmanRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for n := 1; n <= 15; n++ {
		tab := stdTable(n)
		var vals []int64
		var oobs []bool
		w := &bitWriter{}
		hasOOB, hasLower, hasUpper := false, false, false
		lo, hi := int64(1)<<40, -int64(1)<<40
		for _, l := range tab.lines {
			switch l.kind {
			case lineOOB:
				hasOOB = true
			case lineLower:
				hasLower = true
			case lineUpper:
				hasUpper = true
			default:
				if l.low < lo {
					lo = l.low
				}
				if e := l.low + int64(1)<<uint(l.rangeLen); e > hi {
					hi = e
				}
			}
		}
		for i := 0; i < 2000; i++ {
			v := lo + r.Int63n(hi-lo)
			oob := false
			switch r.Intn(10) {
			case 0:
				if hasLower {
					v = lo - 1 - r.Int63n(100000)
				}
			case 1:
				if hasUpper {
					v = hi + r.Int63n(100000)
				}
			case 2:
				oob = hasOOB
			}
			vals = append(vals, v)
			oobs = append(oobs, oob)
			huffEncode(w, tab, v, oob)
		}
		br := &bitReader{data: w.out}
		for i := range vals {
			v, ok, err := tab.decode(br)
			if err != nil || ok == oobs[i] || (ok && v != vals[i]) {
				t.Fatalf("B.%d value %d: got %d ok=%v err=%v (oob=%v)", n, vals[i], v, ok, err, oobs[i])
			}
		}
	}
}

func TestCompose(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 500; i++ {
		dst := randomBM(r, r.Intn(40)+1, r.Intn(20)+1, 0.5)
		src := randomBM(r, r.Intn(30)+1, r.Intn(20)+1, 0.5)
		x, y, op := r.Intn(80)-40, r.Intn(40)-20, r.Intn(5)
		want := newBM(dst.w, dst.h)
		copy(want.data, dst.data)
		refCompose(want, src, x, y, op)
		compose(dst, src, x, y, op)
		if !bmEqual(want, dst.w, dst.h, dst.data) {
			t.Fatalf("compose mismatch: dst %dx%d src %dx%d at %d,%d op %d", dst.w, dst.h, src.w, src.h, x, y, op)
		}
	}
}

func TestMQRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for trial := 0; trial < 20; trial++ {
		n := r.Intn(20000) + 1
		bits := make([]int, n)
		ctxs := make([]int, n)
		p := r.Float64()
		for i := range bits {
			if r.Float64() < p {
				bits[i] = 1
			}
			ctxs[i] = r.Intn(4)
		}
		e := newMQEnc()
		cx := make([]byte, 4)
		for i := range bits {
			e.encode(cx, ctxs[i], bits[i])
		}
		data := e.finish()
		m := newMQ(data)
		dx := make([]byte, 4)
		for i := range bits {
			if got := m.decode(dx, ctxs[i]); got != bits[i] {
				t.Fatalf("trial %d bit %d: got %d want %d", trial, i, got, bits[i])
			}
		}
	}
}

func TestIntRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	e := newMQEnc()
	var cx intCtx
	idcx := make([]byte, 1<<7)
	var vals []int64
	for i := 0; i < 3000; i++ {
		var v int64
		switch r.Intn(4) {
		case 0:
			v = int64(r.Intn(9) - 4)
		case 1:
			v = int64(r.Intn(1000) - 500)
		case 2:
			v = int64(r.Intn(20000) - 10000)
		default:
			v = r.Int63n(1<<31) - 1<<30
		}
		vals = append(vals, v)
		e.encodeInt(&cx, v, false)
		e.encodeIAID(idcx, 7, int(v&127))
		if i%100 == 0 {
			e.encodeInt(&cx, 0, true)
		}
	}
	m := newMQ(e.finish())
	var dcx intCtx
	didcx := make([]byte, 1<<7)
	for i, v := range vals {
		got, ok := m.decodeInt(&dcx)
		if !ok || got != v {
			t.Fatalf("value %d: got %d ok=%v want %d", i, got, ok, v)
		}
		if id := m.decodeIAID(didcx, 7); id != int(v&127) {
			t.Fatalf("id %d: got %d want %d", i, id, v&127)
		}
		if i%100 == 0 {
			if _, ok := m.decodeInt(&dcx); ok {
				t.Fatalf("expected OOB at %d", i)
			}
		}
	}
}

func pageSegs(w, h int, flags byte, regions ...segW) []byte {
	segs := []segW{{num: 0, typ: segPageInfo, page: 1, data: pageInfo(uint32(w), uint32(h), flags, 0)}}
	segs = append(segs, regions...)
	segs = append(segs, segW{num: 1000, typ: segEndOfPage, page: 1})
	return buildSegments(segs)
}

var customAT = [4][4]atPixel{
	{{-5, -1}, {4, -2}, {-6, 0}, {1, -3}},
	{{-5, -2}},
	{{-4, -1}},
	{{1, -2}},
}

func TestGenericArith(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	sizes := [][2]int{{1, 1}, {7, 3}, {64, 40}, {133, 77}}
	for tmpl := 0; tmpl < 4; tmpl++ {
		for _, tp := range []bool{false, true} {
			for ati, at := range [][4]atPixel{nominalAT[tmpl], customAT[tmpl]} {
				for _, sz := range sizes {
					for kind := 0; kind < 3; kind++ {
						var src *bitmap
						switch kind {
						case 0:
							src = randomBM(r, sz[0], sz[1], 0.5)
						case 1:
							src = randomBM(r, sz[0], sz[1], 0.03)
						default:
							src = textLikeBM(r, sz[0], sz[1])
						}
						data := pageSegs(sz[0], sz[1], 0, segW{num: 1, typ: segImmediateLLGeneric, page: 1,
							data: genericRegionData(src, 0, 0, opOR, tmpl, tp, at)})
						w, h, bits, err := Decode(data, nil, Options{})
						if err != nil || !bmEqual(src, w, h, bits) {
							t.Fatalf("template %d tpgdon %v at %d size %v kind %d: err %v, equal %v",
								tmpl, tp, ati, sz, kind, err, bmEqual(src, w, h, bits))
						}
					}
				}
			}
		}
	}
}

func TestPageComposition(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for op := 0; op <= opREPLACE; op++ {
		for _, def := range []int{0, 1} {
			pw, ph := 90, 60
			want := newBM(pw, ph)
			want.fill(def)
			var regs []segW
			for i := 0; i < 4; i++ {
				src := textLikeBM(r, r.Intn(50)+1, r.Intn(30)+1)
				x, y := r.Intn(pw), r.Intn(ph)
				refCompose(want, src, x, y, op)
				regs = append(regs, segW{num: uint32(1 + i), typ: segImmediateGeneric, page: 1,
					data: genericRegionData(src, x, y, byte(op), i%4, i%2 == 0, nominalAT[i%4])})
			}
			flags := byte(def << 2)
			expectPage(t, "composition", pageSegs(pw, ph, flags, regs...), nil, want)
		}
	}
}

func TestStripedPageUnknownHeight(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	pw := 77
	want := newBM(pw, 50)
	var segs []segW
	segs = append(segs, segW{num: 0, typ: segPageInfo, page: 1, data: pageInfo(uint32(pw), 0xffffffff, 0, 0x8000|16)})
	for i := 0; i < 3; i++ {
		src := textLikeBM(r, pw, 16)
		refCompose(want, src, 0, i*16, opOR)
		segs = append(segs, segW{num: uint32(1 + 2*i), typ: segImmediateGeneric, page: 1, unknownLen: i == 1,
			data: append(genericRegionData(src, 0, i*16, opOR, 0, true, nominalAT[0]), put32(nil, 16)...)})
		segs = append(segs, segW{num: uint32(2 + 2*i), typ: segEndOfStripe, page: 1, data: put32(nil, uint32(i*16+15))})
	}
	// The final end of stripe extends the page to 50 rows.
	segs = append(segs, segW{num: 20, typ: segEndOfStripe, page: 1, data: put32(nil, 49)})
	segs = append(segs, segW{num: 21, typ: segEndOfPage, page: 1})
	expectPage(t, "striped", buildSegments(segs), nil, want)
}

func TestUnknownLengthRowCount(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	src := textLikeBM(r, 40, 30)
	// Region header claims 30 rows, but the row count says 20.
	short := newBM(40, 20)
	copy(short.data, src.data[:short.stride*20])
	e := newMQEnc()
	encodeGeneric(e, make([]byte, 1<<16), short, 0, false, nominalAT[0], nil)
	data := regionInfoBytes(40, 30, 0, 0, 0)
	data = append(data, 0)
	for _, a := range nominalAT[0] {
		data = append(data, byte(int8(a.x)), byte(int8(a.y)))
	}
	data = append(data, e.finish()...)
	data = put32(data, 20)
	want := newBM(40, 30)
	refCompose(want, short, 0, 0, opOR)
	stream := pageSegs(40, 30, 0, segW{num: 1, typ: segImmediateGeneric, page: 1, unknownLen: true, data: data})
	expectPage(t, "unknown length", stream, nil, want)
}

func TestHeaderForms(t *testing.T) {
	r := rand.New(rand.NewSource(10))
	src := textLikeBM(r, 30, 20)
	// Large segment numbers and page numbers, long referred-to form.
	segs := []segW{
		{num: 70000, typ: segPageInfo, page: 300, data: pageInfo(30, 20, 0, 0)},
		{num: 70001, typ: 62, page: 300, data: []byte{1, 2, 3}}, // extension: skipped
		{num: 70002, typ: segImmediateGeneric, page: 300, refs: []uint32{70001, 70000, 1, 2, 3, 4}, longRefs: true,
			data: genericRegionData(src, 0, 0, opOR, 1, false, nominalAT[1])},
		{num: 70003, typ: segEndOfPage, page: 300},
	}
	expectPage(t, "header forms", buildSegments(segs), nil, src)
	// Same with a file header in sequential organisation.
	file := append([]byte{0x97, 0x4A, 0x42, 0x32, 0x0D, 0x0A, 0x1A, 0x0A, 1, 0, 0, 0, 1}, buildSegments(segs)...)
	expectPage(t, "file header", file, nil, src)
	// Random-access organisation: all headers first.
	var hdrs, body []byte
	for _, s := range segs {
		full := buildSegments([]segW{s})
		hdrs = append(hdrs, full[:len(full)-len(s.data)]...)
		body = append(body, s.data...)
	}
	eof := buildSegments([]segW{{num: 70004, typ: segEndOfFile}})
	file = append([]byte{0x97, 0x4A, 0x42, 0x32, 0x0D, 0x0A, 0x1A, 0x0A, 2}, hdrs...)
	file = append(append(file, eof...), body...)
	expectPage(t, "random access", file, nil, src)
}

// glyphs returns n random glyph bitmaps.
func glyphs(r *rand.Rand, n int) []*bitmap {
	var g []*bitmap
	for i := 0; i < n; i++ {
		g = append(g, textLikeBM(r, r.Intn(14)+1, r.Intn(12)+1))
		if i%3 == 0 {
			g[i] = randomBM(r, g[i].w, g[i].h, 0.4)
		}
	}
	return g
}

func sortGlyphs(g []*bitmap) {
	sort.SliceStable(g, func(a, b int) bool {
		if g[a].h != g[b].h {
			return g[a].h < g[b].h
		}
		return g[a].w < g[b].w
	})
}

func allTrue(n int) []bool {
	f := make([]bool, n)
	for i := range f {
		f[i] = true
	}
	return f
}

func renderInstances(w, h int, syms []*bitmap, insts []inst, o textOpts) *bitmap {
	b := newBM(w, h)
	b.fill(o.defPixel)
	for _, in := range insts {
		g := syms[in.id]
		if in.refined != nil {
			g = in.refined
		}
		refCompose(b, g, in.x, in.y, o.combOp)
	}
	return b
}

func TestSymbolTextArith(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for trial := 0; trial < 24; trial++ {
		huff := trial%2 == 1
		g := glyphs(r, r.Intn(40)+1)
		sortGlyphs(g)
		tmpl := trial / 2 % 4
		o := textOpts{huff: huff, corner: trial / 3 % 4, transposed: trial%5 == 0, logStrips: trial % 3,
			dsOffset: trial%7 - 3, combOp: trial % 4, defPixel: trial / 4 % 2}
		pw, ph := 200, 120
		var insts []inst
		for i := 0; i < r.Intn(150)+1; i++ {
			insts = append(insts, inst{id: r.Intn(len(g)), x: r.Intn(pw+20) - 10, y: r.Intn(ph+20) - 10})
		}
		want := renderInstances(pw, ph, g, insts, o)
		dict := symbolDictData(g, 0, allTrue(len(g)), huff, tmpl, nominalAT[tmpl])
		text := textRegionData(pw, ph, 0, 0, opREPLACE, g, insts, o)
		data := pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
		w, h, bits, err := Decode(data, nil, Options{})
		if err != nil || !bmEqual(want, w, h, bits) {
			t.Fatalf("trial %d (%+v): err %v equal %v", trial, o, err, bmEqual(want, w, h, bits))
		}
		// Same with the dictionary in the globals stream.
		globals := buildSegments([]segW{{num: 1, typ: segSymbolDict, data: dict}})
		data = pageSegs(pw, ph, 0, segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
		expectPage(t, "globals", data, globals, want)
	}
}

// perturb returns a slightly modified copy of b, possibly resized.
func perturb(r *rand.Rand, b *bitmap) *bitmap {
	w, h := b.w+r.Intn(3)-1, b.h+r.Intn(3)-1
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	out := newBM(w, h)
	refCompose(out, b, 0, 0, opOR)
	for i := 0; i < 3; i++ {
		x, y := r.Intn(w), r.Intn(h)
		if out.get(x, y) == 0 {
			out.set(x, y)
		}
	}
	return out
}

func TestTextRefinement(t *testing.T) {
	r := rand.New(rand.NewSource(12))
	for trial := 0; trial < 12; trial++ {
		huff := trial%2 == 1
		g := glyphs(r, 20)
		sortGlyphs(g)
		o := textOpts{huff: huff, refine: true, rtemplate: trial / 2 % 2, corner: trial % 4,
			rat: [2]atPixel{{-1, -1}, {-1, -1}}}
		if trial%3 == 0 {
			o.rat = [2]atPixel{{-2, -1}, {1, 1}}
		}
		pw, ph := 150, 100
		var insts []inst
		for i := 0; i < 80; i++ {
			in := inst{id: r.Intn(len(g)), x: r.Intn(pw), y: r.Intn(ph)}
			if r.Intn(2) == 0 {
				in.refined = perturb(r, g[in.id])
				in.rdx, in.rdy = r.Intn(3)-1, r.Intn(3)-1
			}
			insts = append(insts, in)
		}
		want := renderInstances(pw, ph, g, insts, o)
		dict := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
		text := textRegionData(pw, ph, 0, 0, opOR, g, insts, o)
		data := pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
		w, h, bits, err := Decode(data, nil, Options{})
		if err != nil || !bmEqual(want, w, h, bits) {
			t.Fatalf("trial %d: err %v equal %v", trial, err, bmEqual(want, w, h, bits))
		}
	}
}

// refaggDictData builds an arithmetic refinement/aggregate symbol
// dictionary whose new symbols are described by items: a single
// refinement of an existing symbol, or an aggregate of instances.
type refaggItem struct {
	ref      int // REFAGGNINST == 1: refined symbol ID
	rdx, rdy int
	bm       *bitmap // the resulting symbol
	insts    []inst  // REFAGGNINST > 1
}

func refaggDictData(nIn int, inSyms []*bitmap, items []refaggItem, rtemplate int) ([]byte, []*bitmap) {
	flags := 2 | rtemplate<<12 // SDREFAGG, generic template 0
	b := put16(nil, flags)
	for _, a := range nominalAT[0] {
		b = append(b, byte(int8(a.x)), byte(int8(a.y)))
	}
	rat := [2]atPixel{{-1, -1}, {-1, -1}}
	if rtemplate == 0 {
		b = append(b, 0xff, 0xff, 0xff, 0xff)
	}
	b = put32(b, uint32(len(items)))
	b = put32(b, uint32(len(items)))
	total := nIn + len(items)
	codeLen := ceilLog2(total)
	e := newMQEnc()
	te := &textEnc{e: e, c: newTextCtx(codeLen, rtemplate), symCodeLen: codeLen}
	var iadh, iadw, iaex, iaai intCtx
	all := append([]*bitmap(nil), inSyms...)
	// Each item gets its own height class.
	prevH := 0
	for _, it := range items {
		e.encodeInt(&iadh, int64(it.bm.h-prevH), false)
		prevH = it.bm.h
		e.encodeInt(&iadw, int64(it.bm.w), false)
		if it.insts == nil {
			e.encodeInt(&iaai, 1, false)
			e.encodeIAID(te.c.iaid, codeLen, it.ref)
			e.encodeInt(&te.c.iardx, int64(it.rdx), false)
			e.encodeInt(&te.c.iardy, int64(it.rdy), false)
			p := refineParams{w: it.bm.w, h: it.bm.h, template: rtemplate, ref: all[it.ref], dx: it.rdx, dy: it.rdy, at: rat}
			encodeRefine(e, te.c.gr, it.bm, &p)
		} else {
			e.encodeInt(&iaai, int64(len(it.insts)), false)
			te.encodeInstances(all, it.insts, textOpts{corner: cornerTopLeft, refine: true, rtemplate: rtemplate, rat: rat})
		}
		e.encodeInt(&iadw, 0, true)
		all = append(all, it.bm)
	}
	// Export only the new symbols.
	e.encodeInt(&iaex, int64(nIn), false)
	e.encodeInt(&iaex, int64(len(items)), false)
	return append(b, e.finish()...), all[nIn:]
}

func TestRefAggSymbols(t *testing.T) {
	r := rand.New(rand.NewSource(13))
	for rt := 0; rt < 2; rt++ {
		g := glyphs(r, 6)
		sortGlyphs(g)
		var items []refaggItem
		// Refinements of input symbols.
		for i := 0; i < 3; i++ {
			items = append(items, refaggItem{ref: i, bm: perturb(r, g[i]), rdx: r.Intn(3) - 1})
		}
		// Aggregate of two input symbols and a refined one.
		a, b := g[3], g[4]
		w := a.w + b.w + 1
		h := a.h
		if b.h > h {
			h = b.h
		}
		agg := []inst{{id: 3, x: 0, y: 0}, {id: 4, x: a.w + 1, y: 0}, {id: 6, x: 1, y: 1, refined: perturb(r, g[0])}}
		bm := renderInstances(w, h, append(append([]*bitmap(nil), g...), items[0].bm), agg, textOpts{})
		items = append(items, refaggItem{bm: bm, insts: agg})
		// Refinement of a new symbol (the aggregate).
		items = append(items, refaggItem{ref: 6 + 3, bm: perturb(r, bm)})
		// Items need non-decreasing heights in this encoder? No: deltas may
		// be negative in arithmetic coding.
		dictA := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
		dictB, newSyms := refaggDictData(len(g), g, items, rt)
		pw, ph := 120, 60
		var insts []inst
		for i := 0; i < 40; i++ {
			insts = append(insts, inst{id: r.Intn(len(newSyms)), x: r.Intn(pw), y: r.Intn(ph)})
		}
		want := renderInstances(pw, ph, newSyms, insts, textOpts{})
		text := textRegionData(pw, ph, 0, 0, opOR, newSyms, insts, textOpts{})
		data := pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dictA},
			segW{num: 2, typ: segSymbolDict, page: 1, refs: []uint32{1}, data: dictB},
			segW{num: 3, typ: segImmediateText, page: 1, refs: []uint32{2}, data: text})
		w2, h2, bits, err := Decode(data, nil, Options{})
		if err != nil || !bmEqual(want, w2, h2, bits) {
			t.Fatalf("rtemplate %d: err %v equal %v", rt, err, bmEqual(want, w2, h2, bits))
		}
	}
}

func TestRefinementRegion(t *testing.T) {
	r := rand.New(rand.NewSource(14))
	for rt := 0; rt < 2; rt++ {
		for _, tpgron := range []bool{false, true} {
			pw, ph := 70, 50
			base := textLikeBM(r, 60, 40)
			refined := perturb(r, base)
			refined2 := newBM(60, 40)
			refCompose(refined2, refined, 0, 0, opREPLACE)
			at := [2]atPixel{{-1, -1}, {-1, -1}}
			p := refineParams{w: 60, h: 40, template: rt, ref: base, tpgron: tpgron, at: at}
			e := newMQEnc()
			encodeRefine(e, make([]byte, refineContextSize[rt]), refined2, &p)
			rdata := regionInfoBytes(60, 40, 5, 3, opREPLACE)
			flags := byte(rt)
			if tpgron {
				flags |= 2
			}
			rdata = append(rdata, flags)
			if rt == 0 {
				rdata = append(rdata, 0xff, 0xff, 0xff, 0xff)
			}
			rdata = append(rdata, e.finish()...)
			// (a) Refining an intermediate generic region.
			want := newBM(pw, ph)
			refCompose(want, refined2, 5, 3, opREPLACE)
			data := pageSegs(pw, ph, 0,
				segW{num: 1, typ: segIntermediateGeneric, page: 1, data: genericRegionData(base, 5, 3, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateRefine, page: 1, refs: []uint32{1}, data: rdata})
			expectPage(t, "refine intermediate", data, nil, want)
			// (b) Refining the page in place.
			data = pageSegs(pw, ph, 0,
				segW{num: 1, typ: segImmediateGeneric, page: 1, data: genericRegionData(base, 5, 3, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateLLRefine, page: 1, data: rdata})
			expectPage(t, "refine page", data, nil, want)
		}
	}
}

func halftoneData(r *rand.Rand, pw, ph, npats int, gw, gh int, gx, gy int32, rx, ry int, template int, skip bool, combOp, defPixel int, regionW, regionH int) (dict, region []byte, pats []*bitmap, want *bitmap) {
	for i := 0; i < npats; i++ {
		pats = append(pats, randomBM(r, pw, ph, float64(i)/float64(npats)))
	}
	coll := newBM(pw*npats, ph)
	for i, p := range pats {
		refCompose(coll, p, i*pw, 0, opOR)
	}
	dict = []byte{byte(template << 1), byte(pw), byte(ph)}
	dict = put32(dict, uint32(npats-1))
	e := newMQEnc()
	encodeGeneric(e, make([]byte, genericContextSize[template]), coll, template, false,
		[4]atPixel{{-pw, 0}, {-3, -1}, {2, -2}, {-2, -2}}, nil)
	dict = append(dict, e.finish()...)

	vals := make([]int, gw*gh)
	want = newBM(regionW, regionH)
	want.fill(defPixel)
	var skipBM *bitmap
	if skip {
		skipBM = newBM(gw, gh)
	}
	for mg := 0; mg < gh; mg++ {
		for ng := 0; ng < gw; ng++ {
			x := (int64(gx) + int64(mg*ry) + int64(ng*rx)) >> 8
			y := (int64(gy) + int64(mg*rx) - int64(ng*ry)) >> 8
			out := x+int64(pw) <= 0 || x >= int64(regionW) || y+int64(ph) <= 0 || y >= int64(regionH)
			v := r.Intn(npats)
			if skip && out {
				skipBM.set(ng, mg)
				v = 0
			}
			vals[mg*gw+ng] = v
		}
	}
	for mg := 0; mg < gh; mg++ {
		for ng := 0; ng < gw; ng++ {
			x := (int64(gx) + int64(mg*ry) + int64(ng*rx)) >> 8
			y := (int64(gy) + int64(mg*rx) - int64(ng*ry)) >> 8
			refCompose(want, pats[vals[mg*gw+ng]], int(x), int(y), combOp)
		}
	}
	region = regionInfoBytes(regionW, regionH, 0, 0, opOR)
	flags := byte(template<<1 | combOp<<4 | defPixel<<7)
	if skip {
		flags |= 8
	}
	region = append(region, flags)
	region = put32(region, uint32(gw))
	region = put32(region, uint32(gh))
	region = put32(region, uint32(gx))
	region = put32(region, uint32(gy))
	region = put16(region, rx)
	region = put16(region, ry)
	hbpp := ceilLog2(npats)
	e = newMQEnc()
	cx := make([]byte, genericContextSize[template])
	ax := 3
	if template >= 2 {
		ax = 2
	}
	at := [4]atPixel{{ax, -1}, {-3, -1}, {2, -2}, {-2, -2}}
	for j := hbpp - 1; j >= 0; j-- {
		plane := newBM(gw, gh)
		for i, v := range vals {
			g := v ^ v>>1
			if g>>uint(j)&1 != 0 {
				plane.set(i%gw, i/gw)
			}
		}
		encodeGeneric(e, cx, plane, template, false, at, skipBM)
	}
	region = append(region, e.finish()...)
	return
}

func TestHalftone(t *testing.T) {
	r := rand.New(rand.NewSource(15))
	cases := []struct {
		pw, ph, npats, gw, gh int
		gx, gy                int32
		rx, ry                int
		skip                  bool
		op, def               int
	}{
		{4, 4, 16, 20, 15, 0, 0, 4 << 8, 0, false, opOR, 0},
		{3, 5, 7, 30, 20, -300, 200, 3 << 8, 1 << 8, true, opXOR, 1},
		{6, 6, 1, 10, 10, 0, 0, 6 << 8, 0, false, opOR, 0},
		{2, 2, 2, 50, 40, 100, -50, 362, 362, true, opOR, 0},
		{8, 8, 33, 12, 9, 512, 512, 7 << 8, 2 << 8, false, opAND, 1},
	}
	for i, c := range cases {
		tmpl := i % 4
		rw, rh := 80, 60
		dict, region, _, want := halftoneData(r, c.pw, c.ph, c.npats, c.gw, c.gh, c.gx, c.gy, c.rx, c.ry, tmpl, c.skip, c.op, c.def, rw, rh)
		page := newBM(rw, rh)
		refCompose(page, want, 0, 0, opOR)
		data := pageSegs(rw, rh, 0,
			segW{num: 1, typ: segPatternDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateHalf, page: 1, refs: []uint32{1}, data: region})
		w, h, bits, err := Decode(data, nil, Options{})
		if err != nil || !bmEqual(page, w, h, bits) {
			t.Fatalf("case %d: err %v equal %v", i, err, bmEqual(page, w, h, bits))
		}
	}
}

func TestLimits(t *testing.T) {
	// Huge page: rejected without allocating.
	data := buildSegments([]segW{{num: 0, typ: segPageInfo, page: 1, data: pageInfo(1<<20, 1<<20, 0, 0)}})
	if _, _, _, err := Decode(data, nil, Options{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("huge page: %v", err)
	}
	// A region that fits the page limit but exceeds the custom MaxPixels.
	r := rand.New(rand.NewSource(16))
	src := textLikeBM(r, 100, 100)
	data = pageSegs(100, 100, 0, segW{num: 1, typ: segImmediateGeneric, page: 1,
		data: genericRegionData(src, 0, 0, 0, 0, false, nominalAT[0])})
	if _, _, _, err := Decode(data, nil, Options{MaxPixels: 5000}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("MaxPixels: %v", err)
	}
	// Truncated data returns the page so far.
	data = pageSegs(100, 100, 0, segW{num: 1, typ: segImmediateGeneric, page: 1,
		data: genericRegionData(src, 0, 0, 0, 0, false, nominalAT[0])})
	w, h, bits, err := Decode(data[:len(data)-20], nil, Options{})
	if err == nil || w != 100 || h != 100 || len(bits) != 1300 {
		t.Fatalf("truncated: %d %d %d %v", w, h, len(bits), err)
	}
	// No page information.
	if _, _, _, err := Decode(nil, nil, Options{}); err == nil {
		t.Fatal("empty stream accepted")
	}
}

func TestUnsupportedSegmentSkipped(t *testing.T) {
	r := rand.New(rand.NewSource(17))
	src := textLikeBM(r, 30, 20)
	data := pageSegs(30, 20, 0,
		segW{num: 1, typ: 52, page: 1, data: []byte{0, 0, 0, 1, 0, 0, 0, 1}}, // profiles
		segW{num: 2, typ: 33, page: 1, data: []byte{1, 2, 3, 4}},             // reserved type
		segW{num: 3, typ: segImmediateGeneric, page: 1, data: genericRegionData(src, 0, 0, 0, 2, true, nominalAT[2])})
	expectPage(t, "skip", data, nil, src)
}

// userTableData builds a code table segment covering [low, high) with
// lines of prefix length 6 and range length 7, plus lower/upper (and OOB)
// lines.
func userTableData(low, high int32, oob bool) []byte {
	flags := byte(2<<1 | 2<<4) // HTPS = 3, HTRS = 3
	if oob {
		flags |= 1
	}
	b := []byte{flags}
	b = put32(b, uint32(low))
	b = put32(b, uint32(high))
	w := &bitWriter{}
	for cur := int64(low); cur < int64(high); cur += 128 {
		w.put(6, 3)
		w.put(7, 3)
	}
	w.put(6, 3) // lower
	w.put(6, 3) // upper
	if oob {
		w.put(6, 3)
	}
	return append(b, w.out...)
}

func userTableCase(r *rand.Rand) oracleCase {
	c, _, _ := userTableStreams(r)
	return c
}

// userTableStreams also returns the symbol dictionary and text region data.
func userTableStreams(r *rand.Rand) (oracleCase, []byte, []byte) {
	g := glyphs(r, 12)
	sortGlyphs(g)
	fsData, dsData := userTableData(-300, 900, false), userTableData(-20, 1000, true)
	fsTab, err := parseTable(fsData)
	if err != nil {
		panic(err)
	}
	dsTab, err := parseTable(dsData)
	if err != nil {
		panic(err)
	}
	pw, ph := 160, 90
	var insts []inst
	for i := 0; i < 60; i++ {
		insts = append(insts, inst{id: r.Intn(len(g)), x: r.Intn(pw+40) - 20, y: r.Intn(ph)})
	}
	o := textOpts{huff: true}
	want := renderInstances(pw, ph, g, insts, o)
	// Text region with SBHUFFFS = SBHUFFDS = 3 (user tables).
	b := regionInfoBytes(pw, ph, 0, 0, opOR)
	b = put16(b, 1)
	b = put16(b, 3|3<<2)
	b = put32(b, uint32(len(insts)))
	codeLen := ceilLog2(len(g))
	te := &textEnc{huff: true, w: &bitWriter{}, c: newTextCtx(0, 0), symCodeLen: codeLen,
		fs: fsTab, ds: dsTab, dt: stdTable(11)}
	te.symCodes = writeSymbolIDTable(te.w, len(g), codeLen)
	te.w.align()
	te.encodeInstances(g, insts, o)
	text := append(b, te.w.out...)
	dict := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
	data := pageSegs(pw, ph, 0,
		segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
		segW{num: 2, typ: segTables, page: 1, data: fsData},
		segW{num: 3, typ: segTables, page: 1, data: dsData},
		segW{num: 4, typ: segImmediateText, page: 1, refs: []uint32{1, 2, 3}, data: text})
	return oracleCase{"user_tables", data, nil, want}, dict, text
}

func TestUserTables(t *testing.T) {
	c, dict, text := userTableStreams(rand.New(rand.NewSource(18)))
	expectPage(t, "user tables", c.data, nil, c.want)
	// A missing user table is an error, not a crash.
	data := pageSegs(c.want.w, c.want.h, 0,
		segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
		segW{num: 4, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
	if _, _, _, err := Decode(data, nil, Options{}); err == nil {
		t.Fatal("missing user table accepted")
	}
}

func TestSharedGlobals(t *testing.T) {
	r := rand.New(rand.NewSource(19))
	g := glyphs(r, 30)
	sortGlyphs(g)
	globals := buildSegments([]segW{{num: 1, typ: segSymbolDict, data: symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])}})
	gl, err := DecodeGlobals(globals, Options{})
	if err != nil {
		t.Fatal(err)
	}
	type page struct {
		data []byte
		want *bitmap
	}
	var pages []page
	for i := 0; i < 4; i++ {
		var insts []inst
		for j := 0; j < 50; j++ {
			insts = append(insts, inst{id: r.Intn(len(g)), x: r.Intn(100), y: r.Intn(60)})
		}
		text := textRegionData(100, 60, 0, 0, opOR, g, insts, textOpts{})
		pages = append(pages, page{pageSegs(100, 60, 0, segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text}),
			renderInstances(100, 60, g, insts, textOpts{})})
	}
	done := make(chan error)
	for _, p := range pages {
		go func(p page) {
			for k := 0; k < 3; k++ {
				w, h, bits, err := DecodeWithGlobals(p.data, gl, Options{})
				if err != nil || !bmEqual(p.want, w, h, bits) {
					done <- fmt.Errorf("page mismatch: %v", err)
					return
				}
			}
			done <- nil
		}(p)
	}
	for range pages {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// TestGenericRandomAT checks random causal AT pixels, including ones in the
// byte being decoded and far outside the bitmap.
func TestGenericRandomAT(t *testing.T) {
	r := rand.New(rand.NewSource(20))
	for iter := 0; iter < 300; iter++ {
		tmpl := iter % 4
		var at [4]atPixel
		for i := range at {
			for {
				lim := 9
				if r.Intn(4) == 0 {
					lim = 128
				}
				dx, dy := r.Intn(2*lim)-lim, -r.Intn(lim)
				if dy == 0 && r.Intn(2) == 0 {
					dx = -1 - r.Intn(8)
				}
				if dx < 128 && dy >= -128 && (dy < 0 || dx < 0) {
					at[i] = atPixel{dx, dy}
					break
				}
			}
		}
		w, h := r.Intn(70)+1, r.Intn(40)+1
		src := textLikeBM(r, w, h)
		if iter%3 == 0 {
			src = randomBM(r, w, h, 0.3)
		}
		data := pageSegs(w, h, 0, segW{num: 1, typ: segImmediateLLGeneric, page: 1,
			data: genericRegionData(src, 0, 0, opOR, tmpl, iter%2 == 0, at)})
		gw, gh, bits, err := Decode(data, nil, Options{})
		if err != nil || !bmEqual(src, gw, gh, bits) {
			t.Fatalf("iter %d template %d at %v size %dx%d: err %v", iter, tmpl, at, w, h, err)
		}
	}
}

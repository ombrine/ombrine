package jbig2

// Test-only JBIG2 encoders: MQ coder (Annex E), integer and symbol ID
// coders, generic and refinement region coders, Huffman table coder and a
// segment stream builder.

import (
	"math/rand"
)

type mqEnc struct {
	a, c uint32
	ct   int
	out  []byte // out[0] is the virtual byte preceding the stream
}

func newMQEnc() *mqEnc { return &mqEnc{a: 0x8000, ct: 12, out: []byte{0}} }

func (e *mqEnc) byteOut() {
	b := &e.out[len(e.out)-1]
	if *b == 0xff {
		e.out = append(e.out, byte(e.c>>20))
		e.c &= 0xfffff
		e.ct = 7
		return
	}
	if e.c < 0x8000000 {
		e.out = append(e.out, byte(e.c>>19))
		e.c &= 0x7ffff
		e.ct = 8
		return
	}
	*b++
	if *b == 0xff {
		e.c &= 0x7ffffff
		e.out = append(e.out, byte(e.c>>20))
		e.c &= 0xfffff
		e.ct = 7
		return
	}
	e.out = append(e.out, byte(e.c>>19))
	e.c &= 0x7ffff
	e.ct = 8
}

func (e *mqEnc) renorm() {
	for {
		e.a <<= 1
		e.c <<= 1
		e.ct--
		if e.ct == 0 {
			e.byteOut()
		}
		if e.a&0x8000 != 0 {
			break
		}
	}
}

func (e *mqEnc) encode(cx []byte, i int, d int) {
	st := cx[i]
	q := &qeTable[st>>1]
	mps := int(st & 1)
	if d == mps {
		e.a -= q.qe
		if e.a&0x8000 == 0 {
			if e.a < q.qe {
				e.a = q.qe
			} else {
				e.c += q.qe
			}
			cx[i] = q.nmps<<1 | byte(mps)
			e.renorm()
		} else {
			e.c += q.qe
		}
		return
	}
	e.a -= q.qe
	if e.a < q.qe {
		e.c += q.qe
	} else {
		e.a = q.qe
	}
	if q.sw != 0 {
		mps = 1 - mps
	}
	cx[i] = q.nlps<<1 | byte(mps)
	e.renorm()
}

// finish flushes the coder and returns the code bytes ending with 0xFF 0xAC.
func (e *mqEnc) finish() []byte {
	tempc := e.c + e.a
	e.c |= 0xffff
	if e.c >= tempc {
		e.c -= 0x8000
	}
	e.c <<= uint(e.ct)
	e.byteOut()
	e.c <<= uint(e.ct)
	e.byteOut()
	out := e.out[1:]
	if len(out) == 0 || out[len(out)-1] != 0xff {
		out = append(out, 0xff)
	}
	return append(out, 0xac)
}

func (e *mqEnc) encodeInt(cx *intCtx, v int64, oob bool) {
	prev := 1
	put := func(d int) {
		e.encode(cx[:], prev, d)
		if prev < 256 {
			prev = prev<<1 | d
		} else {
			prev = (prev<<1|d)&511 | 256
		}
	}
	if oob {
		put(1)
		put(0)
		put(0)
		put(0)
		return
	}
	s := 0
	mag := v
	if v < 0 {
		s, mag = 1, -v
	}
	put(s)
	type rng struct {
		prefix []int
		n      uint
		off    int64
	}
	rs := []rng{{[]int{0}, 2, 0}, {[]int{1, 0}, 4, 4}, {[]int{1, 1, 0}, 6, 20},
		{[]int{1, 1, 1, 0}, 8, 84}, {[]int{1, 1, 1, 1, 0}, 12, 340}, {[]int{1, 1, 1, 1, 1}, 32, 4436}}
	for _, r := range rs {
		if r.n < 32 && mag >= r.off+int64(1)<<r.n {
			continue
		}
		for _, b := range r.prefix {
			put(b)
		}
		m := mag - r.off
		for i := int(r.n) - 1; i >= 0; i-- {
			put(int(m>>uint(i)) & 1)
		}
		return
	}
}

func (e *mqEnc) encodeIAID(cx []byte, codeLen int, id int) {
	prev := 1
	for i := codeLen - 1; i >= 0; i-- {
		b := (id >> uint(i)) & 1
		e.encode(cx, prev, b)
		prev = prev<<1 | b
	}
}

// encodeGeneric codes src with the generic region procedure.
func encodeGeneric(e *mqEnc, cx []byte, src *bitmap, t int, tpgdon bool, at [4]atPixel, skip *bitmap) {
	ltp := 0
	for y := 0; y < src.h; y++ {
		if tpgdon {
			same := 1
			for x := 0; x < src.w; x++ {
				if src.get(x, y) != src.get(x, y-1) {
					same = 0
					break
				}
			}
			e.encode(cx, sltpContext[t], same^ltp)
			ltp = same
			if ltp != 0 {
				continue
			}
		}
		for x := 0; x < src.w; x++ {
			if skip != nil && skip.get(x, y) != 0 {
				continue
			}
			e.encode(cx, genericContext(src, x, y, t, &at), src.get(x, y))
		}
	}
}

func refUniform(ref *bitmap, rx, ry int) (int, bool) {
	v := ref.get(rx, ry)
	for j := -1; j <= 1; j++ {
		for i := -1; i <= 1; i++ {
			if ref.get(rx+i, ry+j) != v {
				return 0, false
			}
		}
	}
	return v, true
}

// encodeRefine codes src as a refinement of p.ref.
func encodeRefine(e *mqEnc, cx []byte, src *bitmap, p *refineParams) {
	ltp := 0
	for y := 0; y < src.h; y++ {
		if p.tpgron {
			typical := 1
			for x := 0; x < src.w && typical == 1; x++ {
				if v, ok := refUniform(p.ref, x-p.dx, y-p.dy); ok && v != src.get(x, y) {
					typical = 0
				}
			}
			e.encode(cx, refineSLTP[p.template], typical^ltp)
			ltp = typical
		}
		for x := 0; x < src.w; x++ {
			if ltp != 0 {
				if _, ok := refUniform(p.ref, x-p.dx, y-p.dy); ok {
					continue
				}
			}
			e.encode(cx, refineContext(src, p, x, y), src.get(x, y))
		}
	}
}

// bitWriter writes MSB-first bits.
type bitWriter struct {
	out []byte
	n   int
}

func (w *bitWriter) put(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.n&7 == 0 {
			w.out = append(w.out, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.out[len(w.out)-1] |= 0x80 >> uint(w.n&7)
		}
		w.n++
	}
}

func (w *bitWriter) align() { w.n = (w.n + 7) &^ 7 }

func (w *bitWriter) bytes(b []byte) {
	w.align()
	w.out = append(w.out, b...)
	w.n += 8 * len(b)
}

// huffCodes assigns the prefix codes of B.3.
func huffCodes(lines []huffLine) []uint64 {
	var count [33]int
	for _, l := range lines {
		count[l.prefLen]++
	}
	count[0] = 0
	codes := make([]uint64, len(lines))
	var first uint64
	for l := 1; l <= 32; l++ {
		first = (first + uint64(count[l-1])) << 1
		c := first
		for i, ln := range lines {
			if ln.prefLen == l {
				codes[i] = c
				c++
			}
		}
	}
	return codes
}

// huffEncode writes v (or OOB) with table t.
func huffEncode(w *bitWriter, t *huffTable, v int64, oob bool) {
	codes := huffCodes(t.lines)
	for i, l := range t.lines {
		if l.prefLen == 0 {
			continue
		}
		switch {
		case oob && l.kind == lineOOB:
			w.put(codes[i], l.prefLen)
			return
		case oob:
			continue
		case l.kind == lineNormal && v >= l.low && v < l.low+int64(1)<<uint(l.rangeLen):
			w.put(codes[i], l.prefLen)
			w.put(uint64(v-l.low), l.rangeLen)
			return
		case l.kind == lineLower && v <= l.low:
			w.put(codes[i], l.prefLen)
			w.put(uint64(l.low-v), 32)
			return
		case l.kind == lineUpper && v >= l.low:
			w.put(codes[i], l.prefLen)
			w.put(uint64(v-l.low), 32)
			return
		}
	}
	panic("value not encodable")
}

// Segment stream builder.

type segW struct {
	num  uint32
	typ  int
	refs []uint32
	page uint32
	data []byte
	// unknownLen writes 0xFFFFFFFF as the data length.
	unknownLen bool
	// longRefs forces the long referred-to segment count form.
	longRefs bool
}

func put32(b []byte, v uint32) []byte {
	return append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func put16(b []byte, v int) []byte { return append(b, byte(v>>8), byte(v)) }

func buildSegments(segs []segW) []byte {
	var out []byte
	for _, s := range segs {
		out = put32(out, s.num)
		flags := byte(s.typ)
		if s.page > 255 {
			flags |= 64
		}
		out = append(out, flags)
		if len(s.refs) <= 4 && !s.longRefs {
			out = append(out, byte(len(s.refs)<<5))
		} else {
			out = put32(out, 7<<29|uint32(len(s.refs)))
			out = append(out, make([]byte, (len(s.refs)+8)/8)...)
		}
		for _, r := range s.refs {
			switch {
			case s.num <= 256:
				out = append(out, byte(r))
			case s.num <= 65536:
				out = put16(out, int(r))
			default:
				out = put32(out, r)
			}
		}
		if s.page > 255 {
			out = put32(out, s.page)
		} else {
			out = append(out, byte(s.page))
		}
		if s.unknownLen {
			out = put32(out, 0xffffffff)
		} else {
			out = put32(out, uint32(len(s.data)))
		}
		out = append(out, s.data...)
	}
	return out
}

func pageInfo(w, h uint32, flags byte, striping int) []byte {
	var b []byte
	b = put32(b, w)
	b = put32(b, h)
	b = put32(b, 0)
	b = put32(b, 0)
	b = append(b, flags)
	return put16(b, striping)
}

func regionInfoBytes(w, h, x, y int, op byte) []byte {
	var b []byte
	b = put32(b, uint32(w))
	b = put32(b, uint32(h))
	b = put32(b, uint32(x))
	b = put32(b, uint32(y))
	return append(b, op)
}

// genericRegionData builds the data of an arithmetic generic region segment.
func genericRegionData(src *bitmap, x, y int, op byte, t int, tpgdon bool, at [4]atPixel) []byte {
	b := regionInfoBytes(src.w, src.h, x, y, op)
	flags := byte(t << 1)
	if tpgdon {
		flags |= 8
	}
	b = append(b, flags)
	n := 1
	if t == 0 {
		n = 4
	}
	for i := 0; i < n; i++ {
		b = append(b, byte(int8(at[i].x)), byte(int8(at[i].y)))
	}
	e := newMQEnc()
	encodeGeneric(e, make([]byte, genericContextSize[t]), src, t, tpgdon, at, nil)
	return append(b, e.finish()...)
}

// Bitmap helpers.

func newBM(w, h int) *bitmap {
	return &bitmap{w: w, h: h, stride: (w + 7) / 8, data: make([]byte, (w+7)/8*h)}
}

func randomBM(r *rand.Rand, w, h int, density float64) *bitmap {
	b := newBM(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if r.Float64() < density {
				b.set(x, y)
			}
		}
	}
	return b
}

// textLikeBM draws random rectangles and some noise, with repeated rows,
// to exercise typical prediction and skewed contexts.
func textLikeBM(r *rand.Rand, w, h int) *bitmap {
	b := newBM(w, h)
	for i := 0; i < w*h/200+1; i++ {
		x0, y0 := r.Intn(w), r.Intn(h)
		rw, rh := r.Intn(12)+1, r.Intn(6)+1
		for y := y0; y < y0+rh && y < h; y++ {
			for x := x0; x < x0+rw && x < w; x++ {
				b.set(x, y)
			}
		}
	}
	for i := 0; i < w*h/500; i++ {
		b.set(r.Intn(w), r.Intn(h))
	}
	return b
}

// refCompose is a per-pixel reference implementation of compose.
func refCompose(dst, src *bitmap, x, y, op int) {
	for sy := 0; sy < src.h; sy++ {
		for sx := 0; sx < src.w; sx++ {
			dx, dy := x+sx, y+sy
			if dx < 0 || dy < 0 || dx >= dst.w || dy >= dst.h {
				continue
			}
			d, s := dst.get(dx, dy), src.get(sx, sy)
			var v int
			switch op {
			case opOR:
				v = d | s
			case opAND:
				v = d & s
			case opXOR:
				v = d ^ s
			case opXNOR:
				v = 1 ^ d ^ s
			default:
				v = s
			}
			i := dy*dst.stride + dx>>3
			m := byte(0x80 >> uint(dx&7))
			if v != 0 {
				dst.data[i] |= m
			} else {
				dst.data[i] &^= m
			}
		}
	}
}

func bmEqual(a *bitmap, w, h int, bits []byte) bool {
	if a.w != w || a.h != h || len(bits) != len(a.data) {
		return false
	}
	c := *a
	c.data = append([]byte(nil), a.data...)
	c.clearPadding()
	for i := range bits {
		if bits[i] != c.data[i] {
			return false
		}
	}
	return true
}

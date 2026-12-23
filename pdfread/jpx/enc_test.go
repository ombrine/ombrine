package jpx

// A minimal JPEG 2000 encoder used only by the tests: reversible 5/3, no
// quantisation, every Part 1 code-block style, layers, LRCP/RLCP plus POC,
// precincts, SOP/EPH, PPM/PPT, tile-parts, RCT, ROI maxshift and component
// subsampling. Geometry comes from the decoder's buildTile/newPrecinct
// (independently checked against an external decoder during development);
// tier-1, tier-2, the MQ coder, the forward DWT and the codestream syntax
// are written independently here.

import (
	"encoding/binary"
	"fmt"
	"math/rand"
)

type encComp struct {
	prec   int
	signed bool
	dx, dy int
	// samples on the component grid covering the image area
	data []int32
	w, h int
}

type encParams struct {
	x0, y0, x1, y1   int // image area on the reference grid
	tw, th, tx0, ty0 int // tiles (tw == 0: one tile)
	comps            []encComp
	levels           int
	xcb, ycb         uint
	style            int
	layers           int
	order            int
	precincts        []uint8 // per resolution PPx|PPy<<4, nil = default
	sop, eph         bool
	ppm, ppt         bool
	mct              bool
	roi              int
	roiMask          func(c, x, y int) bool // band coordinates of the band of coefficient
	pocs             []pocEntry
	tileParts        int
	cocLevels        map[int]int // per component levels override (COC)
}

// ---- MQ encoder (C.2) ----

type mqEnc struct {
	buf  []byte
	a, c uint32
	ct   int
	bp   int
}

func (m *mqEnc) init() {
	m.buf = append(m.buf[:0], 0)
	m.bp = 0
	m.a = 0x8000
	m.c = 0
	m.ct = 12
}

func (m *mqEnc) put(v uint32) {
	m.bp++
	if m.bp == len(m.buf) {
		m.buf = append(m.buf, 0)
	}
	m.buf[m.bp] = byte(v)
}

func (m *mqEnc) byteOut() {
	if m.buf[m.bp] == 0xff {
		m.put(m.c >> 20)
		m.c &= 0xfffff
		m.ct = 7
	} else if m.c&0x8000000 == 0 {
		m.put(m.c >> 19)
		m.c &= 0x7ffff
		m.ct = 8
	} else {
		m.buf[m.bp]++
		if m.buf[m.bp] == 0xff {
			m.c &= 0x7ffffff
			m.put(m.c >> 20)
			m.c &= 0xfffff
			m.ct = 7
		} else {
			m.put(m.c >> 19)
			m.c &= 0x7ffff
			m.ct = 8
		}
	}
}

func (m *mqEnc) renorm() {
	for {
		m.a <<= 1
		m.c <<= 1
		m.ct--
		if m.ct == 0 {
			m.byteOut()
		}
		if m.a&0x8000 != 0 {
			return
		}
	}
}

func (m *mqEnc) encode(cx *uint8, d int) {
	s := &mqTable[*cx]
	qe := s.qe
	m.a -= qe
	if d == int(s.mps) {
		if m.a&0x8000 == 0 {
			if m.a < qe {
				m.a = qe
			} else {
				m.c += qe
			}
			*cx = s.nmps
			m.renorm()
		} else {
			m.c += qe
		}
	} else {
		if m.a < qe {
			m.c += qe
		} else {
			m.a = qe
		}
		*cx = s.nlps
		m.renorm()
	}
}

func (m *mqEnc) flush() []byte {
	tempc := m.c + m.a
	m.c |= 0xffff
	if m.c >= tempc {
		m.c -= 0x8000
	}
	m.c <<= uint(m.ct)
	m.byteOut()
	m.c <<= uint(m.ct)
	m.byteOut()
	out := append([]byte(nil), m.buf[1:m.bp+1]...)
	if len(out) > 0 && out[len(out)-1] == 0xff {
		out = out[:len(out)-1]
	}
	return out
}

type rawEnc struct {
	out []byte
	c   byte
	ct  int
}

func (r *rawEnc) init() { r.out, r.c, r.ct = nil, 0, 8 }

func (r *rawEnc) put(d int) {
	r.ct--
	r.c |= byte(d) << uint(r.ct)
	if r.ct == 0 {
		r.out = append(r.out, r.c)
		r.ct = 8
		if r.c == 0xff {
			r.ct = 7
		}
		r.c = 0
	}
}

func (r *rawEnc) flush() []byte {
	full := 8
	if len(r.out) > 0 && r.out[len(r.out)-1] == 0xff {
		full = 7
	}
	if r.ct < full {
		r.out = append(r.out, r.c)
	}
	if len(r.out) > 0 && r.out[len(r.out)-1] == 0xff {
		r.out = r.out[:len(r.out)-1]
	}
	return r.out
}

// ---- tier-1 encoder ----

type t1Enc struct {
	w, h, stride int
	flags        []uint32
	mag          []int32
	neg          []bool
	ctx          [19]uint8
	mq           mqEnc
	raw          rawEnc
	vsc          bool
	zc           *[256]uint8
}

func (t *t1Enc) resetCtx() {
	t.ctx = [19]uint8{}
	t.ctx[0] = 8
	t.ctx[ctxRL] = 6
	t.ctx[ctxUni] = 92
}

func (t *t1Enc) setSig(idx int, neg bool) {
	d := t1Decoder{stride: t.stride, flags: t.flags}
	d.setSig(idx, neg)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (t *t1Enc) sign(f uint32, neg bool, raw bool) {
	if raw {
		t.raw.put(b2i(neg))
		return
	}
	e := scLUT[f&0xfff]
	t.mq.encode(&t.ctx[e&0x1f], b2i(neg)^int(e>>7))
}

func (t *t1Enc) sigPass(p uint, raw bool) {
	for y0 := 0; y0 < t.h; y0 += 4 {
		for x := 0; x < t.w; x++ {
			for y := y0; y < min(y0+4, t.h); y++ {
				idx := (y+1)*t.stride + x + 1
				f := t.flags[idx]
				if f&fSig != 0 {
					continue
				}
				if t.vsc && y == y0+3 {
					f &= fVSCMask
				}
				if f&fNbMask == 0 {
					continue
				}
				i := y*t.w + x
				bit := int(t.mag[i]>>p) & 1
				if raw {
					t.raw.put(bit)
				} else {
					t.mq.encode(&t.ctx[t.zc[f&fNbMask]], bit)
				}
				if bit != 0 {
					t.sign(f, t.neg[i], raw)
					t.setSig(idx, t.neg[i])
				}
				t.flags[idx] |= fVisit
			}
		}
	}
}

func (t *t1Enc) refPass(p uint, raw bool) {
	for y0 := 0; y0 < t.h; y0 += 4 {
		for x := 0; x < t.w; x++ {
			for y := y0; y < min(y0+4, t.h); y++ {
				idx := (y+1)*t.stride + x + 1
				f := t.flags[idx]
				if f&(fSig|fVisit) != fSig {
					continue
				}
				bit := int(t.mag[y*t.w+x]>>p) & 1
				if raw {
					t.raw.put(bit)
				} else {
					if t.vsc && y == y0+3 {
						f &= fVSCMask
					}
					ctx := 14
					if f&fRefined != 0 {
						ctx = 16
					} else if f&fNbMask != 0 {
						ctx = 15
					}
					t.mq.encode(&t.ctx[ctx], bit)
				}
				t.flags[idx] |= fRefined
			}
		}
	}
}

func (t *t1Enc) cleanupPass(p uint) {
	s := t.stride
	for y0 := 0; y0 < t.h; y0 += 4 {
		for x := 0; x < t.w; x++ {
			idx0 := (y0+1)*s + x + 1
			y := y0
			if y0+4 <= t.h {
				f3 := t.flags[idx0+3*s]
				if t.vsc {
					f3 &= fVSCMask
				}
				if (t.flags[idx0]|t.flags[idx0+s]|t.flags[idx0+2*s]|f3)&(fSig|fVisit|fNbMask) == 0 {
					r := -1
					for k := 0; k < 4; k++ {
						if (t.mag[(y0+k)*t.w+x]>>p)&1 != 0 {
							r = k
							break
						}
					}
					if r < 0 {
						t.mq.encode(&t.ctx[ctxRL], 0)
						continue
					}
					t.mq.encode(&t.ctx[ctxRL], 1)
					t.mq.encode(&t.ctx[ctxUni], r>>1)
					t.mq.encode(&t.ctx[ctxUni], r&1)
					y = y0 + r
					idx := idx0 + r*s
					f := t.flags[idx]
					if t.vsc && r == 3 {
						f &= fVSCMask
					}
					n := t.neg[y*t.w+x]
					t.sign(f, n, false)
					t.setSig(idx, n)
					y++
				}
			}
			for ; y < min(y0+4, t.h); y++ {
				idx := idx0 + (y-y0)*s
				f := t.flags[idx]
				if f&(fSig|fVisit) == 0 {
					if t.vsc && y == y0+3 {
						f &= fVSCMask
					}
					i := y*t.w + x
					bit := int(t.mag[i]>>p) & 1
					t.mq.encode(&t.ctx[t.zc[f&fNbMask]], bit)
					if bit != 0 {
						t.sign(f, t.neg[i], false)
						t.setSig(idx, t.neg[i])
					}
				}
				t.flags[idx] &^= fVisit
			}
		}
	}
}

type encSeg struct {
	passes int
	data   []byte
}

// encodeBlock codes all bit-planes of a code-block.
func (t *t1Enc) encodeBlock(w, h int, mag []int32, neg []bool, orient, style, numbps int) []encSeg {
	t.w, t.h, t.stride = w, h, w+2
	t.flags = make([]uint32, (w+2)*(h+2))
	t.mag, t.neg = mag, neg
	t.vsc = style&cbVSC != 0
	t.zc = &zcLUT[orient]
	t.resetCtx()
	var segs []encSeg
	total := 3*numbps - 2
	pass := 0
	segLeft := 0
	raw := false
	cur := encSeg{}
	for bp := numbps - 1; bp >= 0; bp-- {
		types := []int{0, 1, 2}
		if bp == numbps-1 {
			types = []int{2}
		}
		for _, pt := range types {
			if segLeft == 0 {
				segLeft = segMaxPasses(style, pass)
				raw = style&cbBypass != 0 && pass >= 10 && pt != 2
				if raw {
					t.raw.init()
				} else {
					t.mq.init()
				}
				cur = encSeg{}
			}
			switch pt {
			case 0:
				t.sigPass(uint(bp), raw)
			case 1:
				t.refPass(uint(bp), raw)
			case 2:
				t.cleanupPass(uint(bp))
				if style&cbSegSym != 0 {
					for _, b := range []int{1, 0, 1, 0} {
						t.mq.encode(&t.ctx[ctxUni], b)
					}
				}
			}
			if style&cbReset != 0 {
				t.resetCtx()
			}
			pass++
			cur.passes++
			segLeft--
			if segLeft == 0 || pass == total {
				if raw {
					cur.data = append([]byte(nil), t.raw.flush()...)
				} else {
					cur.data = t.mq.flush()
				}
				segs = append(segs, cur)
				segLeft = 0
			}
		}
	}
	return segs
}

// ---- forward 5/3 DWT ----

func fwd53(x []int32, cas int) []int32 {
	n := len(x)
	y := append([]int32(nil), x...)
	if n == 1 {
		if cas == 1 {
			y[0] *= 2
		}
		return y
	}
	r := func(i int) int { return reflect(i, n) }
	for i := 0; i < n; i++ {
		if (i+cas)&1 == 1 {
			y[i] -= (y[r(i-1)] + y[r(i+1)]) >> 1
		}
	}
	for i := 0; i < n; i++ {
		if (i+cas)&1 == 0 {
			y[i] += (y[r(i-1)] + y[r(i+1)] + 2) >> 2
		}
	}
	out := make([]int32, 0, n)
	for i := cas; i < n; i += 2 {
		out = append(out, y[i])
	}
	for i := 1 - cas; i < n; i += 2 {
		out = append(out, y[i])
	}
	return out
}

// fwdDWT transforms buf (bw wide) in place into the Mallat layout of tc.
func fwdDWT(tc *tileComp, buf []int32, bw int) {
	for r := tc.nres - 1; r >= 1; r-- {
		res := &tc.res[r]
		rw, rh := int(res.x1-res.x0), int(res.y1-res.y0)
		if rw == 0 || rh == 0 {
			continue
		}
		casx, casy := int(res.x0&1), int(res.y0&1)
		col := make([]int32, rh)
		for x := 0; x < rw; x++ {
			for y := 0; y < rh; y++ {
				col[y] = buf[y*bw+x]
			}
			o := fwd53(col, casy)
			for y := 0; y < rh; y++ {
				buf[y*bw+x] = o[y]
			}
		}
		for y := 0; y < rh; y++ {
			copy(buf[y*bw:y*bw+rw], fwd53(buf[y*bw:y*bw+rw], casx))
		}
	}
}

// ---- tier-2 encoder ----

type bitWriter struct {
	out   []byte
	cur   byte
	n     int
	limit int
}

func (b *bitWriter) put(v int) {
	if b.limit == 0 {
		b.limit = 8
	}
	b.cur = b.cur<<1 | byte(v&1)
	b.n++
	if b.n == b.limit {
		b.out = append(b.out, b.cur)
		b.limit = 8
		if b.cur == 0xff {
			b.limit = 7
		}
		b.cur, b.n = 0, 0
	}
}

func (b *bitWriter) putBits(v, n int) {
	for i := n - 1; i >= 0; i-- {
		b.put(v >> uint(i))
	}
}

func (b *bitWriter) flush() []byte {
	if b.limit == 0 {
		b.limit = 8
	}
	if b.n > 0 {
		b.cur <<= uint(b.limit - b.n)
		b.out = append(b.out, b.cur)
	}
	if len(b.out) > 0 && b.out[len(b.out)-1] == 0xff {
		b.out = append(b.out, 0)
	}
	return b.out
}

type ttEnc struct {
	levels int
	lw     []int
	off    []int
	val    []int32
	low    []int32
	known  []bool
}

func newTTEnc(w, h int, leaves []int32) *ttEnc {
	t := &ttEnc{}
	var lh []int
	n := 0
	for {
		t.lw = append(t.lw, w)
		lh = append(lh, h)
		t.off = append(t.off, n)
		n += w * h
		t.levels++
		if w <= 1 && h <= 1 {
			break
		}
		w, h = (w+1)/2, (h+1)/2
	}
	t.val = make([]int32, n)
	t.low = make([]int32, n)
	t.known = make([]bool, n)
	for i := range t.val {
		t.val[i] = 1 << 30
	}
	copy(t.val, leaves)
	for l := 1; l < t.levels; l++ {
		for y := 0; y < lh[l-1]; y++ {
			for x := 0; x < t.lw[l-1]; x++ {
				c := t.val[t.off[l-1]+y*t.lw[l-1]+x]
				p := &t.val[t.off[l]+(y/2)*t.lw[l]+x/2]
				*p = min(*p, c)
			}
		}
	}
	return t
}

func (t *ttEnc) encode(bw *bitWriter, x, y int, thr int32) {
	var low int32
	for l := t.levels - 1; l >= 0; l-- {
		idx := t.off[l] + (y>>uint(l))*t.lw[l] + (x >> uint(l))
		if low > t.low[idx] {
			t.low[idx] = low
		} else {
			low = t.low[idx]
		}
		for low < thr {
			if low >= t.val[idx] {
				if !t.known[idx] {
					bw.put(1)
					t.known[idx] = true
				}
				break
			}
			bw.put(0)
			low++
		}
		t.low[idx] = low
	}
}

// encBlock is a coded code-block with its per-layer contributions.
type encBlock struct {
	segs   []encSeg
	zbp    int
	passes int
	lblock int
	layerP []int // passes per layer
	first  int   // first layer with passes, or 1<<20
	done   int   // passes emitted so far
}

type encPrecBand struct {
	cw, ch int
	blocks []*encBlock
	incl   *ttEnc
	zbp    *ttEnc
}

func encNumPasses(bw *bitWriter, n int) {
	switch {
	case n == 1:
		bw.put(0)
	case n == 2:
		bw.putBits(2, 2)
	case n <= 5:
		bw.putBits(3, 2)
		bw.putBits(n-3, 2)
	case n <= 36:
		bw.putBits(0xf, 4)
		bw.putBits(n-6, 5)
	default:
		bw.putBits(0x1ff, 9)
		bw.putBits(n-37, 7)
	}
}

// packet encodes one packet; returns header and body bytes.
func encPacket(bands []*encPrecBand, layer int, style int) (hdr, body []byte) {
	var bw bitWriter
	any := false
	for _, pb := range bands {
		for _, b := range pb.blocks {
			if b != nil && b.layerP[layer] > 0 {
				any = true
			}
		}
	}
	if !any {
		bw.put(0)
		return bw.flush(), nil
	}
	bw.put(1)
	for _, pb := range bands {
		for k, b := range pb.blocks {
			cx, cy := k%pb.cw, k/pb.cw
			np := 0
			if b != nil {
				np = b.layerP[layer]
			}
			if b == nil || b.first > layer {
				pb.incl.encode(&bw, cx, cy, int32(layer+1))
				continue
			}
			if b.first == layer {
				pb.incl.encode(&bw, cx, cy, int32(layer+1))
				pb.zbp.encode(&bw, cx, cy, 1<<20)
			} else {
				bw.put(b2i(np > 0))
			}
			if np == 0 {
				continue
			}
			encNumPasses(&bw, np)
			// split the passes [done, done+np) over segments
			type portion struct{ passes, length int }
			var por []portion
			var data []byte
			p0 := 0
			for _, s := range b.segs {
				p1 := p0 + s.passes
				a, e := max(p0, b.done), min(p1, b.done+np)
				if a < e {
					lo := len(s.data) * (a - p0) / s.passes
					hi := len(s.data) * (e - p0) / s.passes
					por = append(por, portion{e - a, hi - lo})
					data = append(data, s.data[lo:hi]...)
				}
				p0 = p1
			}
			need := 0
			for _, q := range por {
				bits := 0
				for (1 << uint(bits)) <= q.length {
					bits++
				}
				need = max(need, bits-floorLog2(q.passes)-b.lblock)
			}
			for i := 0; i < need; i++ {
				bw.put(1)
			}
			bw.put(0)
			b.lblock += need
			for _, q := range por {
				bw.putBits(q.length, b.lblock+floorLog2(q.passes))
			}
			b.done += np
			body = append(body, data...)
		}
	}
	return bw.flush(), body
}

type encTile struct {
	packets []encPkt
}

type encPkt struct{ hdr, body []byte }

func put16(b []byte, v int) []byte { return binary.BigEndian.AppendUint16(b, uint16(v)) }
func put32(b []byte, v int) []byte { return binary.BigEndian.AppendUint32(b, uint32(v)) }
func marker(b []byte, m int, seg []byte) []byte {
	b = put16(b, m)
	b = put16(b, len(seg)+2)
	return append(b, seg...)
}

func spcod(p *encParams, levels int) []byte {
	var s []byte
	s = append(s, byte(levels), byte(p.xcb-2), byte(p.ycb-2), byte(p.style), 1)
	if p.precincts != nil {
		for r := 0; r <= levels; r++ {
			v := uint8(0xff)
			if r < len(p.precincts) {
				v = p.precincts[r]
			}
			s = append(s, v)
		}
	}
	return s
}

func qcdBody(levels, prec int) []byte {
	s := []byte{2 << 5} // no quantisation, 2 guard bits
	gain := []int{0, 1, 1, 2}
	s = append(s, byte((prec+1)<<3))
	for r := 1; r <= levels; r++ {
		for typ := 1; typ <= 3; typ++ {
			s = append(s, byte((prec+1+gain[typ])<<3))
		}
	}
	return s
}

// encode produces a raw codestream.
func encode(p *encParams) ([]byte, error) {
	if p.tw == 0 {
		p.tw, p.th, p.tx0, p.ty0 = p.x1, p.y1, 0, 0
	}
	if p.layers == 0 {
		p.layers = 1
	}
	if p.xcb == 0 {
		p.xcb, p.ycb = 6, 6
	}
	nc := len(p.comps)
	maxPrec := 0
	for _, c := range p.comps {
		maxPrec = max(maxPrec, c.prec)
	}
	var mh []byte
	mh = put16(mh, mSOC)
	{
		var s []byte
		s = put16(s, 0)
		for _, v := range []int{p.x1, p.y1, p.x0, p.y0, p.tw, p.th, p.tx0, p.ty0} {
			s = put32(s, v)
		}
		s = put16(s, nc)
		for _, c := range p.comps {
			v := byte(c.prec - 1)
			if c.signed {
				v |= 0x80
			}
			s = append(s, v, byte(c.dx), byte(c.dy))
		}
		mh = marker(mh, mSIZ, s)
	}
	scod := byte(0)
	if p.precincts != nil {
		scod |= 1
	}
	if p.sop {
		scod |= 2
	}
	if p.eph {
		scod |= 4
	}
	cod := []byte{scod, byte(p.order)}
	cod = put16(cod, p.layers)
	cod = append(cod, byte(b2i(p.mct)))
	cod = append(cod, spcod(p, p.levels)...)
	mh = marker(mh, mCOD, cod)
	mh = marker(mh, mQCD, qcdBody(p.levels, maxPrec+1))
	for c, lv := range p.cocLevels {
		s := []byte{byte(c), 0}
		if p.precincts != nil {
			s[1] = 1
		}
		s = append(s, spcod(p, lv)...)
		mh = marker(mh, mCOC, s)
		mh = marker(mh, mQCC, append([]byte{byte(c)}, qcdBody(lv, maxPrec+1)...))
	}
	if p.roi > 0 {
		for c := 0; c < nc; c++ {
			mh = marker(mh, mRGN, []byte{byte(c), 0, byte(p.roi)})
		}
	}
	if len(p.pocs) > 0 {
		var s []byte
		for _, e := range p.pocs {
			s = append(s, byte(e.rs), byte(e.cs))
			s = put16(s, e.lye)
			s = append(s, byte(e.re), byte(e.ce), byte(e.order))
		}
		mh = marker(mh, mPOC, s)
	}
	// Parse our own main header to get the decoder's geometry.
	cs, err := parseCodestream(append(append([]byte(nil), mh...), 0xff, 0xd9))
	if err != nil {
		return nil, err
	}
	d := &decoder{cs: cs, siz: &cs.siz, nc: nc, slotBudget: 1 << 40, visitBudget: 1 << 40, candBudget: 1 << 40}
	var tiles [][]encPkt
	for ti := range cs.tiles {
		t := d.buildTile(ti, &cs.main)
		tiles = append(tiles, encodeTile(p, d, t, &cs.main))
	}
	// PPM: all packet headers in the main header.
	out := mh
	if p.ppm {
		var s []byte
		s = append(s, 0)
		for _, pk := range tiles {
			for part := 0; part < max(1, p.tileParts); part++ {
				var h []byte
				for _, q := range partPackets(pk, part, p.tileParts) {
					h = append(h, q.hdr...)
				}
				s = put32(s, len(h))
				s = append(s, h...)
			}
		}
		out = marker(out, mPPM, s)
	}
	for ti, pk := range tiles {
		nparts := max(1, p.tileParts)
		for part := 0; part < nparts; part++ {
			var th, body []byte
			pkts := partPackets(pk, part, p.tileParts)
			if p.ppt {
				var h []byte
				for _, q := range pkts {
					h = append(h, q.hdr...)
				}
				th = marker(th, mPPT, append([]byte{0}, h...))
			}
			for i, q := range pkts {
				if p.sop {
					body = put16(body, mSOP)
					body = put16(body, 4)
					body = put16(body, i)
				}
				if !p.ppm && !p.ppt {
					body = append(body, q.hdr...)
				}
				body = append(body, q.body...)
			}
			psot := 12 + len(th) + 2 + len(body)
			out = put16(out, mSOT)
			out = put16(out, 10)
			out = put16(out, ti)
			out = put32(out, psot)
			out = append(out, byte(part), byte(nparts))
			out = append(out, th...)
			out = put16(out, mSOD)
			out = append(out, body...)
		}
	}
	out = put16(out, mEOC)
	return out, nil
}

func partPackets(pk []encPkt, part, nparts int) []encPkt {
	if nparts <= 1 {
		return pk
	}
	a := len(pk) * part / nparts
	b := len(pk) * (part + 1) / nparts
	return pk[a:b]
}

func encodeTile(p *encParams, d *decoder, t *tile, hs *headerState) []encPkt {
	nc := len(t.comps)
	bufs := make([][]int32, nc)
	for c := range t.comps {
		tc := &t.comps[c]
		ec := &p.comps[c]
		bw, bh := int(tc.x1-tc.x0), int(tc.y1-tc.y0)
		buf := make([]int32, bw*bh)
		cx0 := int(ceilDiv(int64(p.x0), int64(ec.dx)))
		cy0 := int(ceilDiv(int64(p.y0), int64(ec.dy)))
		for y := 0; y < bh; y++ {
			for x := 0; x < bw; x++ {
				v := ec.data[(int(tc.y0)+y-cy0)*ec.w+int(tc.x0)+x-cx0]
				if !ec.signed {
					v -= 1 << uint(ec.prec-1)
				}
				buf[y*bw+x] = v
			}
		}
		bufs[c] = buf
	}
	if p.mct {
		r, g, b := bufs[0], bufs[1], bufs[2]
		for i := range r {
			y := (r[i] + 2*g[i] + b[i]) >> 2
			cb := b[i] - g[i]
			cr := r[i] - g[i]
			r[i], g[i], b[i] = y, cb, cr
		}
	}
	orients := [4]int{0, 1, 0, 2}
	// code all blocks of all precincts
	type key struct{ c, r, p int }
	precs := map[key][]*encPrecBand{}
	var t1 t1Enc
	td := &tileDec{d: d, t: t, hs: hs}
	for c := range t.comps {
		tc := &t.comps[c]
		bw := int(tc.x1 - tc.x0)
		fwdDWT(tc, bufs[c], bw)
		for r := 0; r < tc.nres; r++ {
			res := &tc.res[r]
			for pi := 0; pi < res.pw*res.ph; pi++ {
				pr := td.newPrecinct(res, r, pi)
				var bands []*encPrecBand
				for b := 0; b < res.nbands; b++ {
					bd := &res.bands[b]
					pb := &pr.bands[b]
					eb := &encPrecBand{cw: pb.cw, ch: pb.ch, blocks: make([]*encBlock, pb.cw*pb.ch)}
					incl := make([]int32, pb.cw*pb.ch)
					zb := make([]int32, pb.cw*pb.ch)
					for k := range eb.blocks {
						cx, cy := int64(k%pb.cw), int64(k/pb.cw)
						x0 := max(pb.bx0, (pb.cbx0+cx)<<res.cbw)
						x1 := min(pb.bx1, (pb.cbx0+cx+1)<<res.cbw)
						y0 := max(pb.by0, (pb.cby0+cy)<<res.cbh)
						y1 := min(pb.by1, (pb.cby0+cy+1)<<res.cbh)
						w, h := int(x1-x0), int(y1-y0)
						mag := make([]int32, w*h)
						neg := make([]bool, w*h)
						maxm := int32(0)
						for y := 0; y < h; y++ {
							for x := 0; x < w; x++ {
								v := bufs[c][(bd.offy+int(y0-bd.y0)+y)*bw+bd.offx+int(x0-bd.x0)+x]
								if v < 0 {
									neg[y*w+x] = true
									v = -v
								}
								if p.roi > 0 && p.roiMask != nil && p.roiMask(c, int(x0)+x, int(y0)+y) {
									v <<= uint(p.roi)
								}
								mag[y*w+x] = v
								maxm = max(maxm, v)
							}
						}
						incl[k] = 1 << 20
						if maxm == 0 {
							continue
						}
						numbps := 0
						for (int32(1) << uint(numbps)) <= maxm {
							numbps++
						}
						mbTot := bd.mb + p.roi
						if numbps > mbTot {
							panic(fmt.Sprintf("numbps %d > Mb %d", numbps, mbTot))
						}
						blk := &encBlock{zbp: mbTot - numbps, lblock: 3}
						blk.segs = t1.encodeBlock(w, h, mag, neg, orients[bd.typ], p.style, numbps)
						for _, s := range blk.segs {
							blk.passes += s.passes
						}
						blk.layerP = make([]int, p.layers)
						blk.first = 1 << 20
						for l := 0; l < p.layers; l++ {
							a := blk.passes * l / p.layers
							e := blk.passes * (l + 1) / p.layers
							if l == p.layers-1 {
								e = blk.passes
							}
							blk.layerP[l] = e - a
							if e > a && blk.first > l {
								blk.first = l
							}
						}
						incl[k] = int32(blk.first)
						zb[k] = int32(blk.zbp)
						eb.blocks[k] = blk
					}
					if pb.cw > 0 {
						eb.incl = newTTEnc(pb.cw, pb.ch, incl)
						eb.zbp = newTTEnc(pb.cw, pb.ch, zb)
					}
					bands = append(bands, eb)
				}
				precs[key{c, r, pi}] = bands
			}
		}
	}
	// packet order: POCs (LRCP/RLCP only) then the default order
	var pkts []encPkt
	done := map[key]int{}
	emit := func(c, r, pi, l int) {
		k := key{c, r, pi}
		if done[k] != l {
			return
		}
		done[k]++
		h, b := encPacket(precs[k], l, p.style)
		pkts = append(pkts, encPkt{h, b})
	}
	run := func(e pocEntry) {
		lye := min(e.lye, p.layers)
		loopRC := func(l int, r int) {
			for c := e.cs; c < min(e.ce, nc); c++ {
				tc := &t.comps[c]
				if r >= tc.nres {
					continue
				}
				res := &tc.res[r]
				for pi := 0; pi < res.pw*res.ph; pi++ {
					emit(c, r, pi, l)
				}
			}
		}
		switch e.order {
		case progLRCP:
			for l := 0; l < lye; l++ {
				for r := e.rs; r < min(e.re, MaxLevels+1); r++ {
					loopRC(l, r)
				}
			}
		case progRLCP:
			for r := e.rs; r < min(e.re, MaxLevels+1); r++ {
				for l := 0; l < lye; l++ {
					loopRC(l, r)
				}
			}
		default:
			panic("encoder supports LRCP/RLCP only")
		}
	}
	for _, e := range p.pocs {
		run(e)
	}
	run(pocEntry{0, 0, p.layers, MaxLevels + 1, nc, p.order})
	return pkts
}

// ---- JP2 wrapper ----

func box(typ string, content ...[]byte) []byte {
	n := 8
	for _, c := range content {
		n += len(c)
	}
	b := put32(nil, n)
	b = append(b, typ...)
	for _, c := range content {
		b = append(b, c...)
	}
	return b
}

type jp2Opts struct {
	enumCS int    // colr method 1 (0: no colr)
	icc    []byte // colr method 2
	pclr   []byte // raw pclr content
	cmap   []byte
	cdef   []byte
}

func wrapJP2(cs []byte, w, h, nc int, o jp2Opts) []byte {
	sig := box("jP  ", []byte{0x0d, 0x0a, 0x87, 0x0a})
	ftyp := box("ftyp", []byte("jp2 \x00\x00\x00\x00jp2 "))
	ihdr := put32(nil, h)
	ihdr = put32(ihdr, w)
	ihdr = put16(ihdr, nc)
	ihdr = append(ihdr, 7, 7, 0, 0)
	parts := [][]byte{box("ihdr", ihdr)}
	if o.enumCS != 0 {
		parts = append(parts, box("colr", put32([]byte{1, 0, 0}, o.enumCS)))
	}
	if o.icc != nil {
		parts = append(parts, box("colr", append([]byte{2, 0, 0}, o.icc...)))
	}
	if o.pclr != nil {
		parts = append(parts, box("pclr", o.pclr))
	}
	if o.cmap != nil {
		parts = append(parts, box("cmap", o.cmap))
	}
	if o.cdef != nil {
		parts = append(parts, box("cdef", o.cdef))
	}
	jp2h := box("jp2h", parts...)
	return append(append(append(sig, ftyp...), jp2h...), box("jp2c", cs)...)
}

// ---- helpers ----

func randComp(rng *rand.Rand, w, h, prec int, signed bool, smooth bool) encComp {
	c := encComp{prec: prec, signed: signed, dx: 1, dy: 1, w: w, h: h, data: make([]int32, w*h)}
	lo, hi := int32(0), int32(1)<<uint(prec)
	if signed {
		lo, hi = -hi/2, hi/2
	}
	for i := range c.data {
		var v int32
		if smooth {
			x, y := i%w, i/w
			v = lo + int32((int64(x*7+y*3)*int64(hi-lo))/int64(7*w+3*h+1)) + int32(rng.Intn(5)) - 2
			v = max(lo, min(hi-1, v))
		} else {
			v = lo + int32(rng.Int63n(int64(hi-lo)))
		}
		c.data[i] = v
	}
	return c
}

// expected8 converts a component sample to the decoder's 8-bit output.
func expected8(c *encComp, v int32) uint8 {
	if c.signed {
		v += 1 << uint(c.prec-1)
	}
	if c.prec >= 8 {
		return uint8(v >> uint(c.prec-8))
	}
	m := int32(1)<<uint(c.prec) - 1
	return uint8((v*255 + m/2) / m)
}

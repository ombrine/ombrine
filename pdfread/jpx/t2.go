package jpx

// Tier-2: packet headers (B.10), tag trees (B.10.2) and progression
// orders (B.12) including POC.

const (
	maxCBPasses = 3*31 + 1 // more passes than this cannot be decoded
	maxCBSegs   = maxCBPasses
	maxLblock   = 32
)

// bitReader reads packet header bits with the bit-stuffing rule: after an
// 0xFF byte only 7 bits of the next byte are used.
type bitReader struct {
	data []byte
	pos  int
	cur  byte
	n    uint
	over bool // read past the end (returns zeros)
}

func (b *bitReader) bit() int {
	if b.n == 0 {
		if b.pos >= len(b.data) {
			b.over = true
			return 0
		}
		ff := b.cur == 0xff
		b.cur = b.data[b.pos]
		b.pos++
		b.n = 8
		if ff {
			b.n = 7
		}
	}
	b.n--
	return int(b.cur>>b.n) & 1
}

func (b *bitReader) bits(n int) int {
	v := 0
	for i := 0; i < n; i++ {
		v = v<<1 | b.bit()
	}
	return v
}

// align skips to the end of the packet header: the rest of the current
// byte, plus the stuffed byte after a final 0xFF.
func (b *bitReader) align() {
	if b.cur == 0xff && b.pos < len(b.data) {
		b.pos++
	}
	b.n = 0
	b.cur = 0
}

// tagTree is a B.10.2 tag tree over w x h leaves; level 0 holds the
// leaves.
type tagTree struct {
	levels int
	lw     []int32
	off    []int32
	val    []int32
	low    []int32
}

const ttUnknown = 1 << 30

func tagTreeNodes(w, h int) int {
	n := 0
	for {
		n += w * h
		if w <= 1 && h <= 1 {
			return n
		}
		w, h = (w+1)/2, (h+1)/2
	}
}

func newTagTree(w, h int) *tagTree {
	t := &tagTree{}
	n := 0
	for {
		t.lw = append(t.lw, int32(w))
		t.off = append(t.off, int32(n))
		n += w * h
		t.levels++
		if w <= 1 && h <= 1 {
			break
		}
		w, h = (w+1)/2, (h+1)/2
	}
	t.val = make([]int32, n)
	t.low = make([]int32, n)
	for i := range t.val {
		t.val[i] = ttUnknown
	}
	return t
}

// decode reports whether the value of leaf (x, y) is below thr, reading
// bits as needed. Work is bounded by thr per level.
func (t *tagTree) decode(br *bitReader, x, y int, thr int32) bool {
	var low int32
	idx := 0
	for l := t.levels - 1; l >= 0; l-- {
		idx = int(t.off[l]) + (y>>uint(l))*int(t.lw[l]) + (x >> uint(l))
		if low > t.low[idx] {
			t.low[idx] = low
		} else {
			low = t.low[idx]
		}
		for low < thr && low < t.val[idx] {
			if br.bit() != 0 {
				t.val[idx] = low
			} else {
				low++
			}
			if br.over {
				t.low[idx] = low
				return false
			}
		}
		t.low[idx] = low
	}
	return t.val[idx] < thr
}

type cbSeg struct {
	passes, maxPasses int
	length            int
}

type codeblock struct {
	x0, y0, x1, y1 int64 // band coordinates
	lblock         int
	zbp            int
	passes         int
	segs           []cbSeg
	data           []byte
}

type precBand struct {
	cbx0, cby0         int64 // first code-block index in the band grid
	cw, ch             int
	bx0, by0, bx1, by1 int64 // precinct region in the band, clipped
	incl, zbp          *tagTree
	cbs                []*codeblock
}

type precinct struct {
	bands [3]precBand
}

type pendingSeg struct {
	cb     *codeblock
	seg    int // index in cb.segs, -1 to discard
	length int
}

// newPrecinct builds the code-block grid of precinct p of res.
func (td *tileDec) newPrecinct(res *resLevel, r, p int) *precinct {
	pr := &precinct{}
	i, j := int64(p%res.pw), int64(p/res.pw)
	ppx, ppy := res.ppx, res.ppy
	if r > 0 {
		ppx--
		ppy--
	}
	slots := int64(0)
	for b := 0; b < res.nbands; b++ {
		bd := &res.bands[b]
		pb := &pr.bands[b]
		pb.bx0 = max(bd.x0, (res.pcx0+i)<<ppx)
		pb.bx1 = min(bd.x1, (res.pcx0+i+1)<<ppx)
		pb.by0 = max(bd.y0, (res.pcy0+j)<<ppy)
		pb.by1 = min(bd.y1, (res.pcy0+j+1)<<ppy)
		if pb.bx0 >= pb.bx1 || pb.by0 >= pb.by1 {
			continue
		}
		pb.cbx0 = pb.bx0 >> res.cbw
		pb.cby0 = pb.by0 >> res.cbh
		pb.cw = int(ceilShift(pb.bx1, res.cbw) - pb.cbx0)
		pb.ch = int(ceilShift(pb.by1, res.cbh) - pb.cby0)
		slots += 3 * int64(tagTreeNodes(pb.cw, pb.ch))
	}
	if !td.d.spendSlots(slots) {
		return nil
	}
	for b := 0; b < res.nbands; b++ {
		pb := &pr.bands[b]
		if pb.cw == 0 {
			continue
		}
		pb.incl = newTagTree(pb.cw, pb.ch)
		pb.zbp = newTagTree(pb.cw, pb.ch)
		pb.cbs = make([]*codeblock, pb.cw*pb.ch)
	}
	return pr
}

func numPasses(br *bitReader) int {
	if br.bit() == 0 {
		return 1
	}
	if br.bit() == 0 {
		return 2
	}
	if v := br.bits(2); v < 3 {
		return 3 + v
	}
	if v := br.bits(5); v < 31 {
		return 6 + v
	}
	return 37 + br.bits(7)
}

func floorLog2(n int) int {
	l := 0
	for n > 1 {
		n >>= 1
		l++
	}
	return l
}

// segMaxPasses is the number of passes in a codeword segment starting at
// pass index first (D.4.1, Table D.9).
func segMaxPasses(style, first int) int {
	if style&cbTermAll != 0 {
		return 1
	}
	if style&cbBypass != 0 {
		if first < 10 {
			return 10 - first
		}
		if (first-1)%3 == 0 {
			return 2 // significance + refinement, raw
		}
		return 1
	}
	return 1 << 20
}

// readPacket decodes one packet (header and body). It returns false when
// decoding of the tile must stop (data exhausted, corrupt, over budget).
func (td *tileDec) readPacket(c, r, p, layer int) bool {
	tc := &td.t.comps[c]
	res := &tc.res[r]
	hs := td.hs
	if hs.sop && td.bpos+6 <= len(td.body) && td.body[td.bpos] == 0xff && td.body[td.bpos+1] == 0x91 {
		td.bpos += 6
	}
	hb, hp := td.body, &td.bpos
	if td.sepHdr {
		hb, hp = td.hdr, &td.hpos
	}
	if *hp >= len(hb) {
		return false
	}
	br := bitReader{data: hb, pos: *hp}
	td.pend = td.pend[:0]
	if br.bit() != 0 {
		if res.precs == nil {
			n := int64(res.pw) * int64(res.ph)
			if !td.d.spendSlots(n) {
				return false
			}
			res.precs = make([]*precinct, n)
		}
		pr := res.precs[p]
		if pr == nil {
			pr = td.newPrecinct(res, r, p)
			if pr == nil {
				return false
			}
			res.precs[p] = pr
		}
		style := tc.st.cbStyle
		for b := 0; b < res.nbands; b++ {
			pb := &pr.bands[b]
			n := pb.cw * pb.ch
			if !td.d.spendVisits(int64(n)) {
				return false
			}
			for k := 0; k < n; k++ {
				cb := pb.cbs[k]
				cx, cy := k%pb.cw, k/pb.cw
				var inc bool
				if cb == nil {
					inc = pb.incl.decode(&br, cx, cy, int32(layer+1))
				} else {
					inc = br.bit() != 0
				}
				if br.over {
					return false
				}
				if !inc {
					continue
				}
				if cb == nil {
					zb := 0
					for !pb.zbp.decode(&br, cx, cy, int32(zb+1)) {
						zb++
						if br.over || zb > 74 {
							return false
						}
					}
					cb = &codeblock{zbp: zb, lblock: 3}
					cb.x0 = max(pb.bx0, (pb.cbx0+int64(cx))<<res.cbw)
					cb.x1 = min(pb.bx1, (pb.cbx0+int64(cx)+1)<<res.cbw)
					cb.y0 = max(pb.by0, (pb.cby0+int64(cy))<<res.cbh)
					cb.y1 = min(pb.by1, (pb.cby0+int64(cy)+1)<<res.cbh)
					pb.cbs[k] = cb
				}
				np := numPasses(&br)
				for br.bit() != 0 {
					cb.lblock++
					if cb.lblock > maxLblock || br.over {
						return false
					}
				}
				for np > 0 {
					si := len(cb.segs) - 1
					if si < 0 || cb.segs[si].passes >= cb.segs[si].maxPasses {
						if len(cb.segs) < maxCBSegs {
							cb.segs = append(cb.segs, cbSeg{maxPasses: segMaxPasses(style, cb.passes)})
							si++
						} else {
							si = -1
						}
					}
					take := np
					if si >= 0 {
						s := &cb.segs[si]
						take = min(np, s.maxPasses-s.passes)
					} else if style&(cbTermAll|cbBypass) != 0 {
						take = min(np, segMaxPasses(style, cb.passes))
					}
					bits := cb.lblock + floorLog2(take)
					if bits > 31 {
						return false
					}
					length := br.bits(bits)
					if si >= 0 {
						cb.segs[si].passes += take
					}
					cb.passes += take
					np -= take
					td.pend = append(td.pend, pendingSeg{cb, si, length})
				}
				if br.over {
					return false
				}
			}
		}
	}
	if br.over {
		return false
	}
	br.align()
	*hp = br.pos
	if hs.eph && *hp+2 <= len(hb) && hb[*hp] == 0xff && hb[*hp+1] == 0x92 {
		*hp += 2
	}
	for _, pe := range td.pend {
		n := pe.length
		if avail := len(td.body) - td.bpos; n > avail {
			n = avail
		}
		if pe.seg >= 0 && n > 0 {
			cb := pe.cb
			cb.segs[pe.seg].length += n
			chunk := td.body[td.bpos : td.bpos+n : td.bpos+n]
			if cb.data == nil {
				cb.data = chunk
			} else {
				cb.data = append(cb.data, chunk...)
			}
		}
		td.bpos += n
	}
	return true
}

// emit handles packet (c, r, p, layer) of a progression: packets already
// read (by an earlier POC progression) are skipped.
func (td *tileDec) emit(c, r, p, layer int) bool {
	if !td.d.spendCandidate() {
		return false
	}
	res := &td.t.comps[c].res[r]
	if res.next == nil {
		n := int64(res.pw) * int64(res.ph)
		if !td.d.spendSlots(n / 4) {
			return false
		}
		res.next = make([]uint16, n)
	}
	if int(res.next[p]) != layer {
		return true
	}
	if !td.readPacket(c, r, p, layer) {
		return false
	}
	if res.next[p] < 0xffff {
		res.next[p]++
	}
	return true
}

type crPair struct{ c, r int }

// runProgressions iterates over all packets of the tile: the POC
// progressions in order, then the default progression from COD (which
// only picks up packets the POCs did not cover).
func (td *tileDec) runProgressions() {
	hs := td.hs
	for _, e := range hs.pocs {
		if !td.progression(e) {
			return
		}
	}
	td.progression(pocEntry{rs: 0, cs: 0, lye: hs.layers, re: MaxLevels + 1, ce: len(td.t.comps), order: hs.order})
}

func (td *tileDec) progression(e pocEntry) bool {
	nc := len(td.t.comps)
	lye := min(e.lye, td.hs.layers)
	ce := min(e.ce, nc)
	re := min(e.re, MaxLevels+1)
	if lye <= 0 || e.cs >= ce || e.rs >= re {
		return true
	}
	// Setting up the pairs costs work proportional to the ranges.
	if !td.d.spendCandidates(int64(re-e.rs) * int64(ce-e.cs)) {
		return false
	}
	var pairs []crPair
	add := func(c, r int) {
		tc := &td.t.comps[c]
		if r < tc.nres && tc.res[r].pw > 0 && tc.res[r].ph > 0 {
			pairs = append(pairs, crPair{c, r})
		}
	}
	if e.order == progCPRL || e.order == progPCRL {
		// component-major pairs; for PCRL this is the tie-break order at
		// equal positions
		for c := e.cs; c < ce; c++ {
			for r := e.rs; r < re; r++ {
				add(c, r)
			}
		}
	} else {
		for r := e.rs; r < re; r++ {
			for c := e.cs; c < ce; c++ {
				add(c, r)
			}
		}
	}
	np := func(pr crPair) int {
		res := &td.t.comps[pr.c].res[pr.r]
		return res.pw * res.ph
	}
	switch e.order {
	case progLRCP:
		for l := 0; l < lye; l++ {
			for _, pr := range pairs {
				for p, n := 0, np(pr); p < n; p++ {
					if !td.emit(pr.c, pr.r, p, l) {
						return false
					}
				}
			}
		}
	case progRLCP:
		for g := 0; g < len(pairs); {
			h := g
			for h < len(pairs) && pairs[h].r == pairs[g].r {
				h++
			}
			for l := 0; l < lye; l++ {
				for _, pr := range pairs[g:h] {
					for p, n := 0, np(pr); p < n; p++ {
						if !td.emit(pr.c, pr.r, p, l) {
							return false
						}
					}
				}
			}
			g = h
		}
	case progRPCL, progCPRL:
		for g := 0; g < len(pairs); {
			h := g
			for h < len(pairs) && (e.order == progRPCL && pairs[h].r == pairs[g].r || e.order == progCPRL && pairs[h].c == pairs[g].c) {
				h++
			}
			if !td.mergePositions(pairs[g:h], lye) {
				return false
			}
			g = h
		}
	case progPCRL:
		return td.mergePositions(pairs, lye)
	}
	return true
}

type posStream struct {
	c, r, key int
	i, j      int
	x, y      int64
}

func (a *posStream) less(b *posStream) bool {
	if a.y != b.y {
		return a.y < b.y
	}
	if a.x != b.x {
		return a.x < b.x
	}
	return a.key < b.key
}

// precPos is the reference-grid position at which the position-driven
// progressions of B.12.1.3-5 visit precinct (i, j) of (c, r).
func (td *tileDec) precPos(s *posStream) {
	t := td.t
	tc := &t.comps[s.c]
	res := &tc.res[s.r]
	l := uint(tc.nres - 1 - s.r)
	px := (res.pcx0 + int64(s.i)) << res.ppx
	if px < res.x0 {
		s.x = t.x0
	} else {
		s.x = (px << l) * tc.dx
	}
	py := (res.pcy0 + int64(s.j)) << res.ppy
	if py < res.y0 {
		s.y = t.y0
	} else {
		s.y = (py << l) * tc.dy
	}
}

// mergePositions visits the precincts of pairs in increasing (y, x) order
// of their reference-grid positions, ties broken by the pair order, with
// layers innermost. This equals the spec's loops over every y and x
// without iterating over empty positions.
func (td *tileDec) mergePositions(pairs []crPair, lye int) bool {
	h := make([]posStream, 0, len(pairs))
	for k, pr := range pairs {
		s := posStream{c: pr.c, r: pr.r, key: k}
		td.precPos(&s)
		h = append(h, s)
	}
	// heapify
	for i := len(h)/2 - 1; i >= 0; i-- {
		siftDown(h, i)
	}
	for len(h) > 0 {
		s := &h[0]
		res := &td.t.comps[s.c].res[s.r]
		p := s.j*res.pw + s.i
		for l := 0; l < lye; l++ {
			if !td.emit(s.c, s.r, p, l) {
				return false
			}
		}
		s.i++
		if s.i == res.pw {
			s.i = 0
			s.j++
		}
		if s.j >= res.ph {
			h[0] = h[len(h)-1]
			h = h[:len(h)-1]
		} else {
			td.precPos(s)
		}
		if len(h) > 0 {
			siftDown(h, 0)
		}
	}
	return true
}

func siftDown(h []posStream, i int) {
	for {
		l := 2*i + 1
		if l >= len(h) {
			return
		}
		m := l
		if r := l + 1; r < len(h) && h[r].less(&h[l]) {
			m = r
		}
		if !h[m].less(&h[i]) {
			return
		}
		h[i], h[m] = h[m], h[i]
		i = m
	}
}

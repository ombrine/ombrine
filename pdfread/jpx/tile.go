package jpx

import (
	"bytes"
	"fmt"
	"math"
)

type bandInfo struct {
	typ            int // 0 LL, 1 HL, 2 LH, 3 HH
	x0, y0, x1, y1 int64
	mb             int     // magnitude bit-planes (E-2), without ROI shift
	step           float32 // irreversible quantisation step (E-3)
	offx, offy     int     // position in the resolution's Mallat layout
}

type resLevel struct {
	x0, y0, x1, y1 int64
	ppx, ppy       uint
	pcx0, pcy0     int64
	pw, ph         int
	cbw, cbh       uint
	nbands         int
	bands          [3]bandInfo
	precs          []*precinct // lazily allocated on the first non-empty packet
	next           []uint16    // next layer per precinct, lazily allocated
}

type tileComp struct {
	x0, y0, x1, y1 int64
	dx, dy         int64
	st             *compStyle
	prec           int
	signed         bool
	nres           int // levels+1
	dres           int // decoded resolutions (nres - reduce)
	res            []resLevel
	ibuf           []int32   // reversible coefficients / samples
	fbuf           []float32 // irreversible coefficients / samples
	bw, bh         int       // buffer size (decoded resolution)
}

type tile struct {
	x0, y0, x1, y1 int64
	comps          []tileComp
}

type tileDec struct {
	d      *decoder
	t      *tile
	hs     *headerState
	body   []byte
	bpos   int
	hdr    []byte
	hpos   int
	sepHdr bool
	pend   []pendingSeg
}

type decoder struct {
	cs     *codestream
	box    *container
	siz    *sizInfo
	maxPix int64
	reduce uint
	hs     headerState // coding parameters of the tile being decoded

	// Output geometry on the reduced reference grid.
	X0, Y0 int64
	W, H   int
	nc     int
	direct bool // write 8-bit interleaved output directly
	out    []byte
	planes [][]uint16
	pX0    []int64 // plane origin per component
	pY0    []int64
	pW     []int
	pH     []int
	pPrec  []int // stored precision per plane (<= 16)

	// Budgets (see budget.go-like comments in spend*).
	slots, slotBudget   int64
	visits, visitBudget int64
	work, workBudget    int64
	cand, candBudget    int64
	setups              int64
	exhausted           bool
	mctUsed             bool

	tileBuf tile
	t1      t1Decoder
	dwtI    []int32
	dwtF    []float32
	rowBuf  []int32
}

const maxSetups = 1 << 22

func (d *decoder) spendSlots(n int64) bool {
	d.slots += n
	if d.slots > d.slotBudget {
		d.exhausted = true
		return false
	}
	return true
}

func (d *decoder) spendVisits(n int64) bool {
	d.visits += n
	if d.visits > d.visitBudget {
		d.exhausted = true
		return false
	}
	return true
}

func (d *decoder) spendCandidate() bool { return d.spendCandidates(1) }

func (d *decoder) spendCandidates(n int64) bool {
	d.cand += n
	if d.cand > d.candBudget {
		d.exhausted = true
		return false
	}
	return true
}

func newDecoder(cs *codestream, box *container, maxPix int64, reduce int) (*decoder, error) {
	d := &decoder{cs: cs, box: box, siz: &cs.siz, maxPix: maxPix, nc: len(cs.siz.comps)}
	siz := d.siz
	// Tile headers, and the reduce clamp.
	minLevels := MaxLevels
	for i := range cs.main.comps {
		minLevels = min(minLevels, cs.main.comps[i].levels)
	}
	for _, ti := range cs.tiles {
		if ti == nil || (ti.hm.cod == nil && len(ti.hm.cocs) == 0) {
			continue
		}
		hm := headerMarkers{cod: ti.hm.cod, cocs: ti.hm.cocs}
		cs.main.copyTo(&d.hs)
		if d.hs.apply(&hm, d.nc) != nil {
			continue // undecodable tile: left mid-grey
		}
		for c := range d.hs.comps {
			minLevels = min(minLevels, d.hs.comps[c].levels)
		}
	}
	reduce = max(0, min(reduce, minLevels))
	d.reduce = uint(reduce)

	fullW, fullH := siz.x1-siz.x0, siz.y1-siz.y0
	fullLimit := maxPix << uint(2*min(reduce, 8))
	if fullW > fullLimit/fullH {
		return nil, fmt.Errorf("%w: %dx%d image", ErrLimit, fullW, fullH)
	}
	d.X0, d.Y0 = ceilShift(siz.x0, d.reduce), ceilShift(siz.y0, d.reduce)
	w := ceilShift(siz.x1, d.reduce) - d.X0
	h := ceilShift(siz.y1, d.reduce) - d.Y0
	if w <= 0 || h <= 0 || w > maxPix/h {
		return nil, fmt.Errorf("%w: %dx%d image", ErrLimit, w, h)
	}
	d.W, d.H = int(w), int(h)
	var samples int64
	d.direct = box.pal == nil || len(box.cmap) == 0
	d.pX0 = make([]int64, d.nc)
	d.pY0 = make([]int64, d.nc)
	d.pW = make([]int, d.nc)
	d.pH = make([]int, d.nc)
	d.pPrec = make([]int, d.nc)
	for c, cp := range siz.comps {
		sx, sy := cp.dx<<d.reduce, cp.dy<<d.reduce
		x0, y0 := ceilDiv(siz.x0, sx), ceilDiv(siz.y0, sy)
		cw, ch := ceilDiv(siz.x1, sx)-x0, ceilDiv(siz.y1, sy)-y0
		d.pX0[c], d.pY0[c], d.pW[c], d.pH[c] = x0, y0, int(cw), int(ch)
		d.pPrec[c] = min(cp.prec, 16)
		samples += cw * ch
		if cp.dx != 1 || cp.dy != 1 {
			d.direct = false
		}
	}
	if samples > maxPix {
		return nil, fmt.Errorf("%w: %d component samples", ErrLimit, samples)
	}
	outComps := int64(d.nc)
	if !d.direct {
		if box.pal != nil && len(box.cmap) > 0 {
			outComps = int64(len(box.cmap))
		}
	}
	if w*h*outComps > 4*maxPix {
		return nil, fmt.Errorf("%w: %d output samples", ErrLimit, w*h*outComps)
	}

	// Budgets: header bookkeeping slots proportional to the image size,
	// packet-header code-block visits and tier-1 work proportional to the
	// image size, candidate packets proportional to the input size.
	fullSamples := fullW * fullH * int64(d.nc)
	d.slotBudget = maxPix/8 + 1<<20
	d.visitBudget = 4*fullSamples/16 + 1<<22
	d.workBudget = 64*samples + 1<<24
	d.candBudget = 4*int64(len(cs.tiles)) + 1<<20
	for _, ti := range cs.tiles {
		if ti == nil {
			continue
		}
		for _, p := range ti.parts {
			d.candBudget += 2 * int64(len(p))
		}
		d.candBudget += 2 * int64(len(ti.ppt)+len(ti.ppm))
	}

	if d.direct {
		// Areas without data decode as zero coefficients: the DC level.
		pix := make([]byte, d.nc)
		for c, cp := range siz.comps {
			pix[c] = scale8(1<<uint(cp.prec-1), cp.prec)
		}
		d.out = make([]byte, int64(d.W)*int64(d.H)*int64(d.nc))
		for i := 0; i < len(d.out); i += d.nc {
			copy(d.out[i:], pix)
		}
	} else {
		d.planes = make([][]uint16, d.nc)
		for c := range d.planes {
			p := make([]uint16, d.pW[c]*d.pH[c])
			mid := uint16(1) << uint(d.pPrec[c]-1)
			for i := range p {
				p[i] = mid
			}
			d.planes[c] = p
		}
	}
	return d, nil
}

func (d *decoder) decode() (*Image, error) {
	for i, ti := range d.cs.tiles {
		if ti == nil || d.exhausted {
			continue
		}
		d.setups += int64(d.nc)
		d.cs.main.copyTo(&d.hs)
		if d.hs.apply(&ti.hm, d.nc) != nil {
			continue // undecodable tile header: tile left mid-grey
		}
		d.decodeTile(i, ti, &d.hs)
	}
	return d.finish()
}

// buildTile computes the geometry of tile ti (B.3-B.7).
func (d *decoder) buildTile(ti int, hs *headerState) *tile {
	siz := d.siz
	p, q := int64(ti%siz.ntx), int64(ti/siz.ntx)
	// The tile structure and its buffers are reused from tile to tile.
	t := &d.tileBuf
	t.x0 = max(siz.tx0+p*siz.tw, siz.x0)
	t.x1 = min(siz.tx0+(p+1)*siz.tw, siz.x1)
	t.y0 = max(siz.ty0+q*siz.th, siz.y0)
	t.y1 = min(siz.ty0+(q+1)*siz.th, siz.y1)
	if len(t.comps) != d.nc {
		t.comps = make([]tileComp, d.nc)
	}
	for c := range t.comps {
		tc := &t.comps[c]
		res, ib, fb := tc.res, tc.ibuf, tc.fbuf
		*tc = tileComp{ibuf: ib[:0], fbuf: fb[:0]}
		cp := siz.comps[c]
		st := &hs.comps[c]
		tc.st, tc.prec, tc.signed, tc.dx, tc.dy = st, cp.prec, cp.signed, cp.dx, cp.dy
		tc.x0, tc.x1 = ceilDiv(t.x0, cp.dx), ceilDiv(t.x1, cp.dx)
		tc.y0, tc.y1 = ceilDiv(t.y0, cp.dy), ceilDiv(t.y1, cp.dy)
		tc.nres = st.levels + 1
		tc.dres = tc.nres - int(d.reduce)
		if cap(res) < tc.nres {
			res = make([]resLevel, tc.nres)
		}
		tc.res = res[:tc.nres]
		clear(tc.res)
		for r := range tc.res {
			res := &tc.res[r]
			l := uint(st.levels - r)
			res.x0, res.x1 = ceilShift(tc.x0, l), ceilShift(tc.x1, l)
			res.y0, res.y1 = ceilShift(tc.y0, l), ceilShift(tc.y1, l)
			res.ppx, res.ppy = uint(st.precincts[r]&0xf), uint(st.precincts[r]>>4)
			if res.x1 > res.x0 && res.y1 > res.y0 {
				res.pcx0, res.pcy0 = res.x0>>res.ppx, res.y0>>res.ppy
				res.pw = int(ceilShift(res.x1, res.ppx) - res.pcx0)
				res.ph = int(ceilShift(res.y1, res.ppy) - res.pcy0)
			}
			if r == 0 {
				res.cbw, res.cbh = min(st.xcb, res.ppx), min(st.ycb, res.ppy)
				res.nbands = 1
				b := &res.bands[0]
				b.x0, b.y0, b.x1, b.y1 = res.x0, res.y0, res.x1, res.y1
				b.mb, b.step = bandQuant(st, cp.prec, 0, 0)
			} else {
				res.cbw, res.cbh = min(st.xcb, res.ppx-1), min(st.ycb, res.ppy-1)
				res.nbands = 3
				nb := uint(st.levels - r + 1)
				prev := &tc.res[r-1]
				lw, lh := int(prev.x1-prev.x0), int(prev.y1-prev.y0)
				for k := 0; k < 3; k++ {
					b := &res.bands[k]
					b.typ = k + 1
					xob, yob := int64(b.typ&1), int64(b.typ>>1)
					b.x0 = ceilShift(tc.x0-(xob<<(nb-1)), nb)
					b.x1 = ceilShift(tc.x1-(xob<<(nb-1)), nb)
					b.y0 = ceilShift(tc.y0-(yob<<(nb-1)), nb)
					b.y1 = ceilShift(tc.y1-(yob<<(nb-1)), nb)
					b.offx, b.offy = int(xob)*lw, int(yob)*lh
					b.mb, b.step = bandQuant(st, cp.prec, r, b.typ)
				}
			}
		}
	}
	return t
}

// bandQuant returns Mb and the irreversible step size of a subband.
func bandQuant(st *compStyle, prec, r, typ int) (int, float32) {
	var e stepSize
	if st.qstyle == 1 {
		e = st.steps[0]
		if r > 0 {
			e.exp -= r - 1
		}
	} else {
		idx := 0
		if r > 0 {
			idx = 3*(r-1) + typ
		}
		idx = min(idx, len(st.steps)-1)
		e = st.steps[idx]
	}
	mb := st.guard + e.exp - 1
	gain := [4]int{0, 1, 1, 2}[typ]
	step := math.Ldexp(1+float64(e.mant)/2048, prec+gain-e.exp)
	return mb, float32(step)
}

func (d *decoder) decodeTile(ti int, info *tileInfo, hs *headerState) {
	t := d.buildTile(ti, hs)
	for c := range t.comps {
		d.setups += int64(t.comps[c].nres)
	}
	if d.setups > maxSetups {
		d.exhausted = true
		return
	}
	td := &tileDec{d: d, t: t, hs: hs}
	if len(info.parts) == 1 {
		td.body = info.parts[0]
	} else {
		td.body = bytes.Join(info.parts, nil)
	}
	if d.cs.ppm {
		td.hdr, td.sepHdr = info.ppm, true
	} else if info.ppt != nil {
		td.hdr, td.sepHdr = info.ppt, true
	}
	td.runProgressions()
	if d.mctApplies(t, hs) {
		d.mctUsed = true
	}
	for c := range t.comps {
		d.decodeComp(&t.comps[c])
	}
	d.output(t, hs)
}

// decodeComp runs tier-1, dequantisation and the inverse DWT for one
// tile-component.
func (d *decoder) decodeComp(tc *tileComp) {
	top := &tc.res[tc.dres-1]
	tc.bw, tc.bh = int(top.x1-top.x0), int(top.y1-top.y0)
	n := tc.bw * tc.bh
	if n == 0 {
		return
	}
	rev := tc.st.reversible
	if rev {
		if cap(tc.ibuf) < n {
			tc.ibuf = make([]int32, n)
		}
		tc.ibuf = tc.ibuf[:n]
		clear(tc.ibuf)
	} else {
		if cap(tc.fbuf) < n {
			tc.fbuf = make([]float32, n)
		}
		tc.fbuf = tc.fbuf[:n]
		clear(tc.fbuf)
	}
	orients := [4]int{0, 1, 0, 2}
	for r := 0; r < tc.dres; r++ {
		res := &tc.res[r]
		for _, pr := range res.precs {
			if pr == nil {
				continue
			}
			for b := 0; b < res.nbands; b++ {
				bd := &res.bands[b]
				pb := &pr.bands[b]
				for _, cb := range pb.cbs {
					if cb == nil || cb.passes == 0 {
						continue
					}
					numbps := bd.mb + tc.st.roiShift - cb.zbp
					if numbps <= 0 || numbps > 30 {
						continue
					}
					w, h := int(cb.x1-cb.x0), int(cb.y1-cb.y0)
					passes := int64(min(cb.passes, 3*numbps-2))
					d.work += int64(w*h) * passes
					if d.work > d.workBudget {
						d.exhausted = true
						return
					}
					d.t1.decodeBlock(cb, w, h, orients[bd.typ], tc.st.cbStyle, numbps)
					d.placeBlock(tc, bd, cb, w, h)
				}
			}
		}
	}
	if rev {
		d.idwt53(tc)
	} else {
		d.idwt97(tc)
	}
}

// placeBlock dequantises the decoded code-block into the tile-component
// buffer.
func (d *decoder) placeBlock(tc *tileComp, bd *bandInfo, cb *codeblock, w, h int) {
	ox := bd.offx + int(cb.x0-bd.x0)
	oy := bd.offy + int(cb.y0-bd.y0)
	if ox < 0 || oy < 0 || ox+w > tc.bw || oy+h > tc.bh {
		return // inconsistent geometry; cannot happen for valid sizes
	}
	t := &d.t1
	roi := uint(tc.st.roiShift)
	roiThr := int32(0)
	if roi > 0 {
		roiThr = int32(1) << (roi + 1)
	}
	stride := t.stride
	for y := 0; y < h; y++ {
		src := t.data[y*w : y*w+w]
		fl := t.flags[(y+1)*stride+1 : (y+1)*stride+1+w]
		row := (oy+y)*tc.bw + ox
		if tc.st.reversible {
			dst := tc.ibuf[row : row+w]
			for x, v := range src {
				if v == 0 {
					continue
				}
				if roi > 0 && v >= roiThr {
					v >>= roi
				}
				v >>= 1
				if fl[x]&fNeg != 0 {
					v = -v
				}
				dst[x] = v
			}
		} else {
			dst := tc.fbuf[row : row+w]
			half := bd.step * 0.5
			for x, v := range src {
				if v == 0 {
					continue
				}
				if roi > 0 && v >= roiThr {
					v >>= roi
				}
				f := float32(v) * half
				if fl[x]&fNeg != 0 {
					f = -f
				}
				dst[x] = f
			}
		}
	}
}

// mctApplies reports whether the inverse multiple-component transform is
// applied to the first three components of t.
func (d *decoder) mctApplies(t *tile, hs *headerState) bool {
	if hs.mct != 1 || len(t.comps) < 3 {
		return false
	}
	a, b, c := &t.comps[0], &t.comps[1], &t.comps[2]
	if a.x0 != b.x0 || a.x0 != c.x0 || a.x1 != b.x1 || a.x1 != c.x1 ||
		a.y0 != b.y0 || a.y0 != c.y0 || a.y1 != b.y1 || a.y1 != c.y1 ||
		a.dres != b.dres || a.dres != c.dres {
		return false
	}
	return a.st.reversible == b.st.reversible && a.st.reversible == c.st.reversible
}

// output applies the inverse MCT and DC level shift and stores the tile.
func (d *decoder) output(t *tile, hs *headerState) {
	if d.mctApplies(t, hs) && t.comps[0].bw*t.comps[0].bh > 0 {
		a, b, c := &t.comps[0], &t.comps[1], &t.comps[2]
		if a.st.reversible {
			y0, y1, y2 := a.ibuf, b.ibuf, c.ibuf
			for i := range y0 {
				g := y0[i] - (y1[i]+y2[i])>>2
				y0[i], y1[i], y2[i] = y2[i]+g, g, y1[i]+g
			}
		} else {
			y0, y1, y2 := a.fbuf, b.fbuf, c.fbuf
			for i := range y0 {
				yy, cb, cr := y0[i], y1[i], y2[i]
				y0[i] = yy + 1.402*cr
				y1[i] = yy - 0.34413*cb - 0.71414*cr
				y2[i] = yy + 1.772*cb
			}
		}
	}
	for c := range t.comps {
		tc := &t.comps[c]
		if tc.bw*tc.bh == 0 {
			continue
		}
		top := &tc.res[tc.dres-1]
		maxv := int32(1)<<uint(tc.prec) - 1
		shift := int32(1) << uint(tc.prec-1) // DC shift; signed samples are offset to unsigned
		// Clip the tile region to the plane / image.
		px0, py0 := d.pX0[c], d.pY0[c]
		x0 := max(top.x0, px0)
		y0 := max(top.y0, py0)
		x1 := min(top.x1, px0+int64(d.pW[c]))
		y1 := min(top.y1, py0+int64(d.pH[c]))
		if x0 >= x1 || y0 >= y1 {
			continue
		}
		w := int(x1 - x0)
		sx, sy := int(x0-top.x0), int(y0-top.y0)
		dxo, dyo := int(x0-px0), int(y0-py0)
		if cap(d.rowBuf) < w {
			d.rowBuf = make([]int32, w)
		}
		row := d.rowBuf[:w]
		for y := 0; y < int(y1-y0); y++ {
			src := (sy+y)*tc.bw + sx
			if tc.st.reversible {
				for x, v := range tc.ibuf[src : src+w] {
					v += shift
					if v < 0 {
						v = 0
					} else if v > maxv {
						v = maxv
					}
					row[x] = v
				}
			} else {
				fmax := float32(maxv)
				fs := float32(shift) + 0.5
				for x, f := range tc.fbuf[src : src+w] {
					f += fs
					if !(f >= 0) {
						f = 0
					} else if f > fmax {
						f = fmax
					}
					row[x] = int32(f)
				}
			}
			if d.direct {
				d.store8(row, c, tc.prec, (dyo+y)*d.W+dxo)
			} else {
				p := d.planes[c][(dyo+y)*d.pW[c]+dxo:]
				ds := uint(max(0, tc.prec-16))
				for x, v := range row {
					p[x] = uint16(v >> ds)
				}
			}
		}
	}
}

// store8 writes one row of samples of precision prec to the interleaved
// 8-bit output at pixel index pix.
func (d *decoder) store8(row []int32, c, prec, pix int) {
	nc := d.nc
	out := d.out[pix*nc+c:]
	switch {
	case prec == 8:
		for x, v := range row {
			out[x*nc] = uint8(v)
		}
	case prec > 8:
		s := uint(prec - 8)
		for x, v := range row {
			out[x*nc] = uint8(v >> s)
		}
	default:
		m := int32(1)<<uint(prec) - 1
		for x, v := range row {
			out[x*nc] = uint8((v*255 + m/2) / m)
		}
	}
}

// scale8 maps a sample of precision prec to 8 bits.
func scale8(v int32, prec int) uint8 {
	if prec >= 8 {
		return uint8(v >> uint(prec-8))
	}
	m := int32(1)<<uint(prec) - 1
	return uint8((v*255 + m/2) / m)
}

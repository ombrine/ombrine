package raster

import (
	"encoding/binary"
	"math"
	"math/bits"

	"browser/webgl/tex"
)

// worker is the per-goroutine rasterisation state.
type worker struct {
	dc      *drawCtx
	id      int
	shader  Shader
	sinit   bool
	nq      int
	tx0     int
	ty0     int
	pending [TileSize]uint64 // pixels of the tile with a fragment in the batch
	samples int64
	b       FragBatch
}

type nopShader struct{}

func (nopShader) Shade(b *FragBatch) {
	for d := range b.Out {
		for c := range b.Out[d] {
			clear(b.Out[d][c][:b.N])
			clear(b.OutI[d][c][:b.N])
		}
	}
}

func (w *worker) begin(dc *drawCtx, id int) {
	w.dc, w.id = dc, id
	w.shader, w.sinit = nil, false
	w.nq = 0
	w.samples = 0
}

func (w *worker) runTile(t int) {
	dc := w.dc
	if dc.stopped() {
		return
	}
	tx, ty := t%dc.tilesX, t/dc.tilesX
	w.tx0, w.ty0 = tx*TileSize, ty*TileSize
	rx0, ry0 := w.tx0, w.ty0
	rx1, ry1 := min(rx0+TileSize, dc.fbW)-1, min(ry0+TileSize, dc.fbH)-1
	clear(w.pending[:])
	w.nq = 0
	w.samples = 0
	r := dc.r
	refs := r.sorted[r.tileOff[t]:r.tileOff[t+1]]
	for i, ref := range refs {
		if i&63 == 63 && dc.stopped() {
			break
		}
		c := r.chunks[ref.chunk]
		s := &c.setups[ref.idx]
		vars := c.vars[s.varOff:]
		switch s.kind {
		case kindTri:
			w.rasterTri(s, vars, rx0, ry0, rx1, ry1)
		case kindLine:
			w.rasterLine(s, vars, rx0, ry0, rx1, ry1)
		case kindPoint:
			w.rasterPoint(s, vars, rx0, ry0, rx1, ry1)
		}
	}
	w.flush()
	if w.samples > 0 && dc.d.Samples != nil {
		dc.d.Samples.Add(w.samples)
	}
}

func (w *worker) rasterTri(s *setup, vars []float32, rx0, ry0, rx1, ry1 int) {
	x0, y0 := max(int(s.x0), rx0), max(int(s.y0), ry0)
	x1, y1 := min(int(s.x1), rx1), min(int(s.y1), ry1)
	if x0 > x1 || y0 > y1 {
		return
	}
	if (x1-x0+1)*(y1-y0+1) <= 256 {
		w.triQuads(s, vars, x0, y0, x1, y1, false)
		return
	}
	for by := y0 &^ 7; by <= y1; by += 8 {
		for bx := x0 &^ 7; bx <= x1; bx += 8 {
			bx0, by0 := max(bx, x0), max(by, y0)
			bx1, by1 := min(bx+7, x1), min(by+7, y1)
			fx0, fy0, fx1, fy1 := int64(bx0)*16+8, int64(by0)*16+8, int64(bx1)*16+8, int64(by1)*16+8
			if s.rejects(fx0, fy0, fx1, fy1) {
				continue
			}
			w.triQuads(s, vars, bx0, by0, bx1, by1, s.accepts(fx0, fy0, fx1, fy1))
		}
	}
}

// accepts reports whether every edge includes the whole rectangle of
// pixel centres.
func (s *setup) accepts(px0, py0, px1, py1 int64) bool {
	for i := 0; i < 3; i++ {
		x := px1
		if s.A[i] > 0 {
			x = px0
		}
		y := py1
		if s.B[i] > 0 {
			y = py0
		}
		if s.A[i]*x+s.B[i]*y+s.C[i] < s.bias[i] {
			return false
		}
	}
	return true
}

// triQuads walks the 2x2 quads covering the inclusive pixel rectangle;
// full means the triangle covers the whole rectangle.
func (w *worker) triQuads(s *setup, vars []float32, x0, y0, x1, y1 int, full bool) {
	A0, A1, A2 := s.A[0], s.A[1], s.A[2]
	B0, B1, B2 := s.B[0], s.B[1], s.B[2]
	b0, b1, b2 := s.bias[0], s.bias[1], s.bias[2]
	// lane offsets of the edge functions within a quad
	var o0, o1, o2 [4]int64
	for k := 0; k < 4; k++ {
		dx, dy := int64(k&1)*16, int64(k>>1)*16
		o0[k], o1[k], o2[k] = A0*dx+B0*dy, A1*dx+B1*dy, A2*dx+B2*dy
	}
	var lam [4][2]float32
	ia := s.ia
	for qy := y0 &^ 1; qy <= y1; qy += 2 {
		qx := x0 &^ 1
		px, py := int64(qx)*16+8, int64(qy)*16+8
		e0 := A0*px + B0*py + s.C[0]
		e1 := A1*px + B1*py + s.C[1]
		e2 := A2*px + B2*py + s.C[2]
		rowMask := uint8(0xF)
		if qy < y0 {
			rowMask &^= 0x3
		}
		if qy+1 > y1 {
			rowMask &^= 0xC
		}
		for ; qx <= x1; qx += 2 {
			m := rowMask
			if qx < x0 {
				m &^= 0x5
			}
			if qx+1 > x1 {
				m &^= 0xA
			}
			if !full {
				var c uint8
				for k := 0; k < 4; k++ {
					if e0+o0[k] >= b0 && e1+o1[k] >= b1 && e2+o2[k] >= b2 {
						c |= 1 << k
					}
				}
				m &= c
			}
			if m != 0 {
				lam[0] = [2]float32{float32(e1) * ia, float32(e2) * ia}
				lam[1] = [2]float32{float32(e1+o1[1]) * ia, float32(e2+o2[1]) * ia}
				lam[2] = [2]float32{float32(e1+o1[2]) * ia, float32(e2+o2[2]) * ia}
				lam[3] = [2]float32{float32(e1+o1[3]) * ia, float32(e2+o2[3]) * ia}
				w.emitQuad(s, vars, qx, qy, m, &lam, nil)
			}
			e0 += 32 * A0
			e1 += 32 * A1
			e2 += 32 * A2
		}
	}
}

func (w *worker) rasterLine(s *setup, vars []float32, rx0, ry0, rx1, ry1 int) {
	x0, y0 := max(int(s.x0), rx0), max(int(s.y0), ry0)
	x1, y1 := min(int(s.x1), rx1), min(int(s.y1), ry1)
	if x0 > x1 || y0 > y1 {
		return
	}
	dx, dy := s.lx1-s.lx0, s.ly1-s.ly0
	xmajor := abs32(dx) >= abs32(dy)
	// major axis coordinates
	a0, a1, b0, d := s.lx0, s.lx1, s.ly0, dx
	lo, hi := x0, x1
	olo, ohi := y0, y1
	slope := dy / dx
	if !xmajor {
		a0, a1, b0, d = s.ly0, s.ly1, s.lx0, dy
		lo, hi, olo, ohi = y0, y1, x0, x1
		slope = dx / dy
	}
	var start, end int // inclusive pixel range along the major axis
	if d > 0 {
		start = int(math.Ceil(float64(a0 - 0.5)))
		end = int(math.Ceil(float64(a1-0.5))) - 1
	} else {
		start = int(math.Floor(float64(a1-0.5))) + 1
		end = int(math.Floor(float64(a0 - 0.5)))
	}
	start, end = max(start, lo), min(end, hi)
	cqx, cqy := -1, -1
	var cm uint8
	for i := start; i <= end; i++ {
		c := float32(i) + 0.5
		o := b0 + float32((c-a0)*slope)
		oi := int(math.Floor(float64(o)))
		if oi < olo || oi > ohi {
			continue
		}
		px, py := i, oi
		if !xmajor {
			px, py = oi, i
		}
		qx, qy := px&^1, py&^1
		if qx != cqx || qy != cqy {
			if cm != 0 {
				w.lineQuad(s, vars, cqx, cqy, cm)
			}
			cqx, cqy, cm = qx, qy, 0
		}
		cm |= 1 << uint((px&1)|(py&1)<<1)
	}
	if cm != 0 {
		w.lineQuad(s, vars, cqx, cqy, cm)
	}
}

func (w *worker) lineQuad(s *setup, vars []float32, qx, qy int, m uint8) {
	var lam [4][2]float32
	dx, dy := s.lx1-s.lx0, s.ly1-s.ly0
	for k := 0; k < 4; k++ {
		cx := float32(qx+k&1) + 0.5
		cy := float32(qy+k>>1) + 0.5
		t := float32(float32(float32((cx-s.lx0)*dx)+float32((cy-s.ly0)*dy)) * s.linv)
		lam[k] = [2]float32{t, 0}
	}
	w.emitQuad(s, vars, qx, qy, m, &lam, nil)
}

func (w *worker) rasterPoint(s *setup, vars []float32, rx0, ry0, rx1, ry1 int) {
	x0, y0 := max(int(s.x0), rx0), max(int(s.y0), ry0)
	x1, y1 := min(int(s.x1), rx1), min(int(s.y1), ry1)
	if x0 > x1 || y0 > y1 {
		return
	}
	var lam [4][2]float32
	var pc [4][2]float32
	inv := 1 / s.psize
	for qy := y0 &^ 1; qy <= y1; qy += 2 {
		for qx := x0 &^ 1; qx <= x1; qx += 2 {
			var m uint8
			for k := 0; k < 4; k++ {
				x, y := qx+k&1, qy+k>>1
				if x >= x0 && x <= x1 && y >= y0 && y <= y1 {
					m |= 1 << k
				}
				pc[k] = [2]float32{0.5 + float32((float32(x)+0.5-s.px)*inv), 0.5 - float32((float32(y)+0.5-s.py)*inv)}
			}
			w.emitQuad(s, vars, qx, qy, m, &lam, &pc)
		}
	}
}

var coverThr = [4]float32{0.125, 0.625, 0.875, 0.375}

func coverOK(x, y int, v float32) bool { return v > coverThr[(x&1)|(y&1)<<1] }

// emitQuad interpolates a quad's inputs, runs early tests and appends it
// to the batch.
func (w *worker) emitQuad(s *setup, vars []float32, qx, qy int, m uint8, lam *[4][2]float32, pc *[4][2]float32) {
	dc := w.dc
	// Flush first when a covered pixel already has a pending fragment.
	sx, ry := uint(qx-w.tx0), qy-w.ty0
	row0, row1 := uint64(m&3)<<sx, uint64(m>>2&3)<<sx
	if w.nq > 0 && (w.pending[ry]&row0|w.pending[ry+1]&row1) != 0 {
		w.flush()
	}
	var z, invw, p1, p2 [4]float32
	iw0, diw1, diw2 := s.iw[0], s.iw[1]-s.iw[0], s.iw[2]-s.iw[0]
	z0, dz1, dz2 := s.z[0], s.z[1]-s.z[0], s.z[2]-s.z[0]
	for k := 0; k < 4; k++ {
		l1, l2 := lam[k][0], lam[k][1]
		z[k] = float32(z0+float32(l1*dz1)) + float32(l2*dz2)
		if s.affine {
			invw[k], p1[k], p2[k] = iw0, l1, l2
			continue
		}
		iv := float32(iw0+float32(l1*diw1)) + float32(l2*diw2)
		invw[k] = iv
		if iv > 0 && iv-iv == 0 {
			r := 1 / iv
			p1[k] = float32(float32(l1*s.iw[1]) * r)
			p2[k] = float32(float32(l2*s.iw[2]) * r)
		} else {
			p1[k], p2[k] = l1, l2
		}
	}
	if dc.earlyZ {
		for k := 0; k < 4; k++ {
			if m&(1<<k) == 0 {
				continue
			}
			x, y := qx+k&1, qy+k>>1
			if dc.cover && !coverOK(x, y, dc.coverV) {
				m &^= 1 << k
				continue
			}
			if !w.testDS(x, y, clamp01(z[k]), s.front) {
				m &^= 1 << k
			}
		}
		if m == 0 {
			return
		}
		if dc.noColor {
			// Nothing to shade or write: the early tests did all the work.
			w.samples += int64(bits.OnesCount8(m))
			return
		}
	}
	b := &w.b
	base := 4 * w.nq
	{
		X := b.X[base : base+4 : base+4]
		Y := b.Y[base : base+4 : base+4]
		x, y := int32(qx), int32(qy)
		X[0], X[1], X[2], X[3] = x, x+1, x, x+1
		Y[0], Y[1], Y[2], Y[3] = y, y, y+1, y+1
		Z := b.Z[base : base+4 : base+4]
		Z[0], Z[1], Z[2], Z[3] = z[0], z[1], z[2], z[3]
		W := b.InvW[base : base+4 : base+4]
		W[0], W[1], W[2], W[3] = invw[0], invw[1], invw[2], invw[3]
	}
	if pc != nil {
		for k := 0; k < 4; k++ {
			b.PointCoord[0][base+k], b.PointCoord[1][base+k] = pc[k][0], pc[k][1]
		}
	}
	// m may have lost lanes in the early tests: recompute the row bits.
	row0, row1 = uint64(m&3)<<sx, uint64(m>>2&3)<<sx
	w.pending[ry] |= row0
	w.pending[ry+1] |= row1
	b.Covered |= uint64(m) << uint(base)
	if s.front {
		b.Front |= 0xF << uint(base)
	}
	n := dc.nvar
	if n > 0 {
		if s.kind == kindPoint {
			for j := 0; j < n; j++ {
				v := vars[j]
				row := b.Var[j][base : base+4 : base+4]
				row[0], row[1], row[2], row[3] = v, v, v, v
			}
		} else {
			for _, j := range dc.smooth {
				v0, d1, d2 := vars[j], vars[n+int(j)], vars[2*n+int(j)]
				row := b.Var[j][base : base+4 : base+4]
				row[0] = float32(v0+float32(p1[0]*d1)) + float32(p2[0]*d2)
				row[1] = float32(v0+float32(p1[1]*d1)) + float32(p2[1]*d2)
				row[2] = float32(v0+float32(p1[2]*d1)) + float32(p2[2]*d2)
				row[3] = float32(v0+float32(p1[3]*d1)) + float32(p2[3]*d2)
			}
			for _, j := range dc.flat {
				v := vars[j]
				row := b.Var[j][base : base+4 : base+4]
				row[0], row[1], row[2], row[3] = v, v, v, v
			}
		}
	}
	w.nq++
	if w.nq == MaxQuads {
		w.flush()
	}
}

// flush shades the batch and runs the per-fragment operations.
func (w *worker) flush() {
	if w.nq == 0 {
		return
	}
	dc := w.dc
	b := &w.b
	n := 4 * w.nq
	w.nq = 0
	clear(w.pending[:])
	if dc.stopped() {
		return
	}
	b.N = n
	b.NVar = dc.nvar
	b.Kill = 0
	if n < 64 {
		b.Covered &= 1<<uint(n) - 1
	}
	if !w.sinit {
		w.sinit = true
		if dc.d.NewShader != nil {
			w.shader = dc.d.NewShader(w.id)
		}
		if w.shader == nil {
			w.shader = nopShader{}
		}
	}
	w.shader.Shade(b)
	live := b.Covered &^ b.Kill
	b.Covered = 0
	if dc.simple {
		// Early (or no) tests and a single RGBA8 target, opaque or with
		// "over" blending.
		w.samples += int64(bits.OnesCount64(live))
		w.flushRGBA8(live)
		b.Front = 0
		return
	}
	for live != 0 {
		i := bits.TrailingZeros64(live)
		live &= live - 1
		x, y := int(b.X[i]), int(b.Y[i])
		if !dc.earlyZ {
			if dc.cover && !coverOK(x, y, dc.coverV) {
				continue
			}
			if dc.a2c {
				a := b.Out[0][3][i]
				if !coverOK(x, y, a) {
					continue
				}
			}
			if dc.ds.any {
				z := b.Z[i]
				if dc.d.WritesDepth {
					z = b.Depth[i]
				}
				if !w.testDS(x, y, clamp01(z), b.Front&(1<<uint(i)) != 0) {
					continue
				}
			}
		}
		w.samples++
		w.writeColor(i, x, y)
	}
	b.Front = 0
}

func cmpFn(fn uint32, a, b float32) bool {
	switch fn {
	case NEVER:
		return false
	case LESS:
		return a < b
	case EQUAL:
		return a == b
	case LEQUAL:
		return a <= b
	case GREATER:
		return a > b
	case NOTEQUAL:
		return a != b
	case GEQUAL:
		return a >= b
	}
	return true
}

func cmpU(fn uint32, a, b uint8) bool {
	switch fn {
	case NEVER:
		return false
	case LESS:
		return a < b
	case EQUAL:
		return a == b
	case LEQUAL:
		return a <= b
	case GREATER:
		return a > b
	case NOTEQUAL:
		return a != b
	case GEQUAL:
		return a >= b
	}
	return true
}

func stencilOp(op uint32, v, ref uint8) uint8 {
	switch op {
	case ZERO:
		return 0
	case REPLACE:
		return ref
	case INCR:
		if v < 255 {
			return v + 1
		}
		return 255
	case DECR:
		if v > 0 {
			return v - 1
		}
		return 0
	case INVERT:
		return ^v
	case INCR_WRAP:
		return v + 1
	case DECR_WRAP:
		return v - 1
	}
	return v
}

// quantize rounds z to the depth buffer's precision (so equal surfaces
// compare equal).
func quantize(f *tex.Format, z float32) float32 {
	switch f.DepthBits {
	case 16:
		return float32(z16(z)) / 65535
	case 24:
		return float32(float64(z24(z)) / 16777215)
	}
	return z
}

// z16 and z24 quantise a depth in [0,1] like tex.Format.StoreDepth.
func z16(z float32) uint32 { return uint32(float32(z*65535) + 0.5) }
func z24(z float32) uint32 { return uint32(float64(z)*16777215 + 0.5) }

func cmpZ(fn uint32, a, b uint32) bool {
	switch fn {
	case NEVER:
		return false
	case LESS:
		return a < b
	case EQUAL:
		return a == b
	case LEQUAL:
		return a <= b
	case GREATER:
		return a > b
	case NOTEQUAL:
		return a != b
	case GEQUAL:
		return a >= b
	}
	return true
}

// testDS runs the stencil and depth tests for one fragment and applies
// their updates; it reports whether the fragment survives.
func (w *worker) testDS(x, y int, z float32, front bool) bool {
	ds := &w.dc.ds
	if ds.d24s8 {
		return ds.test24s8(x, y, z, front)
	}
	var sp *byte
	var sf *stencilFn
	if ds.stencil {
		o := ds.slayer + (y*ds.simg.W+x)*ds.sf.Bytes + ds.soff
		sp = &ds.simg.Data[o]
		sf = &ds.st[0]
		if !front {
			sf = &ds.st[1]
		}
		if !cmpU(sf.fn, sf.ref&sf.vmask, *sp&sf.vmask) {
			*sp = *sp&^sf.wmask | stencilOp(sf.fail, *sp, sf.ref)&sf.wmask
			return false
		}
	}
	if ds.depthTest {
		var pass bool
		switch ds.dkind {
		case dk24:
			o := ds.dlayer + (y*ds.dimg.W+x)*4
			p := ds.dimg.Data[o : o+4 : o+4]
			zq := z24(z)
			pass = cmpZ(ds.depthFunc, zq, uint32(p[1])|uint32(p[2])<<8|uint32(p[3])<<16)
			if pass && ds.depthWrite {
				p[1], p[2], p[3] = byte(zq), byte(zq>>8), byte(zq>>16)
			}
		case dk16:
			o := ds.dlayer + (y*ds.dimg.W+x)*2
			p := ds.dimg.Data[o : o+2 : o+2]
			zq := z16(z)
			pass = cmpZ(ds.depthFunc, zq, uint32(p[0])|uint32(p[1])<<8)
			if pass && ds.depthWrite {
				p[0], p[1] = byte(zq), byte(zq>>8)
			}
		case dk32f:
			o := ds.dlayer + (y*ds.dimg.W+x)*ds.df.Bytes
			p := ds.dimg.Data[o : o+4 : o+4]
			cur := clamp01(math.Float32frombits(binary.LittleEndian.Uint32(p)))
			pass = cmpFn(ds.depthFunc, z, cur)
			if pass && ds.depthWrite {
				binary.LittleEndian.PutUint32(p, math.Float32bits(z))
			}
		default:
			o := ds.dlayer + (y*ds.dimg.W+x)*ds.df.Bytes
			px := ds.dimg.Data[o : o+ds.df.Bytes]
			pass = cmpFn(ds.depthFunc, quantize(ds.df, z), ds.df.LoadDepth(px))
			if pass && ds.depthWrite {
				ds.df.StoreDepth(px, z)
			}
		}
		if !pass {
			if sp != nil {
				*sp = *sp&^sf.wmask | stencilOp(sf.zfail, *sp, sf.ref)&sf.wmask
			}
			return false
		}
	}
	if sp != nil {
		*sp = *sp&^sf.wmask | stencilOp(sf.zpass, *sp, sf.ref)&sf.wmask
	}
	return true
}

// test24s8 is testDS for a D24S8 buffer with both tests on: stencil in
// byte 0 and depth in bytes 1-3 of one texel.
func (ds *dsTarget) test24s8(x, y int, z float32, front bool) bool {
	o := ds.dlayer + (y*ds.dimg.W+x)*4
	p := ds.dimg.Data[o : o+4 : o+4]
	sf := &ds.st[0]
	if !front {
		sf = &ds.st[1]
	}
	sv := p[0]
	if !cmpU(sf.fn, sf.ref&sf.vmask, sv&sf.vmask) {
		if !sf.keep {
			p[0] = sv&^sf.wmask | stencilOp(sf.fail, sv, sf.ref)&sf.wmask
		}
		return false
	}
	zq := z24(z)
	if !cmpZ(ds.depthFunc, zq, uint32(p[1])|uint32(p[2])<<8|uint32(p[3])<<16) {
		if !sf.keep {
			p[0] = sv&^sf.wmask | stencilOp(sf.zfail, sv, sf.ref)&sf.wmask
		}
		return false
	}
	if ds.depthWrite {
		p[1], p[2], p[3] = byte(zq), byte(zq>>8), byte(zq>>16)
	}
	if !sf.keep {
		p[0] = sv&^sf.wmask | stencilOp(sf.zpass, sv, sf.ref)&sf.wmask
	}
	return true
}

func abs32(f float32) float32 {
	if f < 0 {
		return -f
	}
	return f
}

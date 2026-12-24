package raster

import "math"

const maxClipVerts = 16

// clipVert is a clip-space vertex with its barycentric weights relative to
// the primitive's original vertices (varyings are interpolated with them).
type clipVert struct {
	p [4]float32
	b [3]float32
}

const wEps = 1e-20

func finite4(p []float32) bool {
	for _, v := range p[:4] {
		if v-v != 0 { // NaN or Inf
			return false
		}
	}
	return true
}

// vid resolves position k of the index list to a vertex number, -1 if out
// of range.
func (dc *drawCtx) vid(k int) int {
	if ix := dc.d.Indices; ix != nil {
		if k < 0 || k >= len(ix) {
			return -1
		}
		v := int64(ix[k])
		if v >= int64(dc.nverts) {
			return -1
		}
		return int(v)
	}
	if k < 0 || k >= dc.nverts {
		return -1
	}
	return k
}

func (dc *drawCtx) pos(v int) []float32 { return dc.d.Verts.Pos[4*v : 4*v+4 : 4*v+4] }

func (dc *drawCtx) varsOf(v int) []float32 {
	n := dc.nvar
	return dc.d.Verts.Var[v*n : v*n+n : v*n+n]
}

func (dc *drawCtx) planeDist(j int, p *[4]float32) float32 {
	if j == 6 {
		return p[3] - wEps
	}
	pl := &dc.planes[j]
	return float32(float32(float32(pl[0]*p[0])+float32(pl[1]*p[1]))+float32(pl[2]*p[2])) + float32(pl[3]*p[3])
}

func (dc *drawCtx) outcode(p *[4]float32) uint8 {
	var m uint8
	for j := 0; j < 7; j++ {
		if !(dc.planeDist(j, p) >= 0) {
			m |= 1 << j
		}
	}
	return m
}

func lerpCV(a, b *clipVert, t float32) clipVert {
	var r clipVert
	for k := 0; k < 4; k++ {
		r.p[k] = a.p[k] + float32(t*(b.p[k]-a.p[k]))
	}
	for k := 0; k < 3; k++ {
		r.b[k] = a.b[k] + float32(t*(b.b[k]-a.b[k]))
	}
	return r
}

// setupChunk assembles and sets up the primitives of one chunk.
func (dc *drawCtx) setupChunk(c *chunk) {
	mode := dc.d.Mode
	np := 0
	for p := c.p0; p < c.p1; p++ {
		if len(c.entries) > c.maxEnt || len(c.setups) > maxChunkSetups || len(c.vars) > maxChunkVars {
			c.end = p
			return
		}
		np++
		if np&255 == 0 && dc.stopped() {
			c.end = p
			return
		}
		switch mode {
		case POINTS:
			if v := dc.vid(p); v >= 0 {
				dc.setupPoint(c, v)
			}
		case LINES, LINE_STRIP, LINE_LOOP:
			var k0, k1 int
			switch mode {
			case LINES:
				k0, k1 = 2*p, 2*p+1
			case LINE_STRIP:
				k0, k1 = p, p+1
			default:
				n := c.p1 // not the vertex count: recompute below
				_ = n
				k0, k1 = p, p+1
				if p == dc.primTotal()-1 {
					k1 = 0
				}
			}
			v0, v1 := dc.vid(k0), dc.vid(k1)
			if v0 >= 0 && v1 >= 0 {
				dc.setupLine(c, v0, v1)
			}
		default:
			var k [3]int
			switch mode {
			case TRIANGLES:
				k = [3]int{3 * p, 3*p + 1, 3*p + 2}
			case TRIANGLE_STRIP:
				if p&1 == 0 {
					k = [3]int{p, p + 1, p + 2}
				} else {
					k = [3]int{p + 1, p, p + 2}
				}
			case TRIANGLE_FAN:
				k = [3]int{0, p + 1, p + 2}
			default:
				return
			}
			ids := [3]int{dc.vid(k[0]), dc.vid(k[1]), dc.vid(k[2])}
			if ids[0] >= 0 && ids[1] >= 0 && ids[2] >= 0 {
				dc.setupTri(c, ids)
			}
		}
	}
}

// primTotal is the vertex/index count of the draw (for LINE_LOOP closing).
func (dc *drawCtx) primTotal() int {
	if dc.d.Indices != nil {
		return len(dc.d.Indices)
	}
	return dc.nverts
}

func (dc *drawCtx) setupTri(c *chunk, ids [3]int) {
	var in [3]clipVert
	var codes [3]uint8
	for i := 0; i < 3; i++ {
		p := dc.pos(ids[i])
		if !finite4(p) {
			return
		}
		copy(in[i].p[:], p)
		in[i].b[i] = 1
		codes[i] = dc.outcode(&in[i].p)
	}
	if codes[0]&codes[1]&codes[2] != 0 {
		return
	}
	if codes[0]|codes[1]|codes[2] == 0 {
		dc.emitTri(c, ids, &in[0], &in[1], &in[2], false)
		return
	}
	// Sutherland-Hodgman against the planes some vertex is outside of.
	all := codes[0] | codes[1] | codes[2]
	src, dst := c.cv[0][:0], c.cv[1][:0]
	src = append(src, in[0], in[1], in[2])
	for j := 0; j < 7; j++ {
		if all&(1<<j) == 0 {
			continue
		}
		dst = dst[:0]
		n := len(src)
		for i := 0; i < n; i++ {
			a, b := &src[i], &src[(i+1)%n]
			da, db := dc.planeDist(j, &a.p), dc.planeDist(j, &b.p)
			if da >= 0 {
				dst = append(dst, *a)
			}
			if (da >= 0) != (db >= 0) && len(dst) < maxClipVerts-1 {
				t := da / (da - db)
				if !(t >= 0) {
					t = 0
				} else if t > 1 {
					t = 1
				}
				dst = append(dst, lerpCV(a, b, t))
			}
		}
		src, dst = dst, src
		if len(src) < 3 {
			return
		}
	}
	for i := 1; i+1 < len(src); i++ {
		dc.emitTri(c, ids, &src[0], &src[i], &src[i+1], true)
	}
}

func floorDiv16(v int64) int64 {
	if v >= 0 {
		return v / 16
	}
	return -((-v + 15) / 16)
}

// emitTri sets up one (possibly clipped) triangle.
func (dc *drawCtx) emitTri(c *chunk, ids [3]int, a, b, cc *clipVert, clipped bool) {
	vs := [3]*clipVert{a, b, cc}
	var X, Y [3]int64
	var iw, z, wx, wy [3]float32
	for i, v := range vs {
		w := v.p[3]
		if !(w > 0) {
			return
		}
		iw[i] = 1 / w
		wx[i] = float32(float32(v.p[0]*iw[i])*dc.sx) + dc.ox
		wy[i] = float32(float32(v.p[1]*iw[i])*dc.sy) + dc.oy
		z[i] = float32(float32(v.p[2]*iw[i])*dc.sz) + dc.oz
		X[i] = toFixed(wx[i], dc.gx0, dc.gx1)
		Y[i] = toFixed(wy[i], dc.gy0, dc.gy1)
		if iw[i]-iw[i] != 0 || z[i]-z[i] != 0 {
			return
		}
	}
	area := (X[1]-X[0])*(Y[2]-Y[0]) - (X[2]-X[0])*(Y[1]-Y[0])
	if area == 0 {
		return
	}
	front := (area > 0) == (dc.st.FrontFace != CW)
	if dc.st.CullFace {
		switch dc.st.CullMode {
		case FRONT:
			if front {
				return
			}
		case BACK:
			if !front {
				return
			}
		case FRONT_AND_BACK:
			return
		}
	}
	order := [3]int{0, 1, 2}
	if area < 0 {
		order = [3]int{0, 2, 1}
		area = -area
	}
	var s setup
	s.kind = kindTri
	s.front = front
	var sx, sy [3]int64
	for i, o := range order {
		sx[i], sy[i] = X[o], Y[o]
		s.iw[i] = iw[o]
		s.z[i] = z[o]
	}
	minX, maxX := min(sx[0], sx[1], sx[2]), max(sx[0], sx[1], sx[2])
	minY, maxY := min(sy[0], sy[1], sy[2]), max(sy[0], sy[1], sy[2])
	x0 := floorDiv16(minX - 8 + 15)
	x1 := floorDiv16(maxX - 8)
	y0 := floorDiv16(minY - 8 + 15)
	y1 := floorDiv16(maxY - 8)
	x0 = max(x0, int64(dc.rect[0]))
	y0 = max(y0, int64(dc.rect[1]))
	x1 = min(x1, int64(dc.rect[2])-1)
	y1 = min(y1, int64(dc.rect[3])-1)
	if x0 > x1 || y0 > y1 {
		return
	}
	s.x0, s.y0, s.x1, s.y1 = int32(x0), int32(y0), int32(x1), int32(y1)
	for i := 0; i < 3; i++ {
		j, k := (i+1)%3, (i+2)%3
		s.A[i] = sy[j] - sy[k]
		s.B[i] = sx[k] - sx[j]
		s.C[i] = sx[j]*sy[k] - sy[j]*sx[k]
		if !(s.A[i] > 0 || (s.A[i] == 0 && s.B[i] > 0)) {
			s.bias[i] = 1
		}
	}
	s.ia = float32(1 / float64(area))
	// Polygon offset.
	if dc.st.PolygonOffsetFill && (dc.st.OffsetFactor != 0 || dc.st.OffsetUnits != 0) {
		dz1, dz2 := s.z[1]-s.z[0], s.z[2]-s.z[0]
		inv := 16 / float64(area)
		dzdx := (float64(s.A[1])*float64(dz1) + float64(s.A[2])*float64(dz2)) * inv
		dzdy := (float64(s.B[1])*float64(dz1) + float64(s.B[2])*float64(dz2)) * inv
		m := math.Max(math.Abs(dzdx), math.Abs(dzdy))
		r := float64(dc.offR)
		if dc.floatZ {
			mz := math.Max(math.Abs(float64(s.z[0])), math.Max(math.Abs(float64(s.z[1])), math.Abs(float64(s.z[2]))))
			_, e := math.Frexp(mz)
			r = math.Ldexp(1, e-24)
		}
		off := float32(m*float64(dc.st.OffsetFactor) + r*float64(dc.st.OffsetUnits))
		if off-off == 0 {
			for i := range s.z {
				s.z[i] += off
			}
		}
	}
	// Varyings: v0, v1-v0, v2-v0 in the setup's vertex order.
	n := dc.nvar
	s.varOff = int32(len(c.vars))
	if n > 0 {
		base := len(c.vars)
		c.vars = append(c.vars, make([]float32, 3*n)...)
		row := c.vars[base : base+3*n]
		src := [3][]float32{dc.varsOf(ids[0]), dc.varsOf(ids[1]), dc.varsOf(ids[2])}
		prov := src[2]
		var vals [3][]float32
		tmp := &c.vtmp // only the smooth components read below are written
		for i, o := range order {
			v := vs[o]
			if !clipped && v.b[0]+v.b[1]+v.b[2] == 1 && (v.b[0] == 1 || v.b[1] == 1 || v.b[2] == 1) {
				switch {
				case v.b[0] == 1:
					vals[i] = src[0]
				case v.b[1] == 1:
					vals[i] = src[1]
				default:
					vals[i] = src[2]
				}
				continue
			}
			for _, jj := range dc.smooth {
				tmp[i][jj] = float32(float32(v.b[0]*src[0][jj])+float32(v.b[1]*src[1][jj])) + float32(v.b[2]*src[2][jj])
			}
			vals[i] = tmp[i][:n]
		}
		for _, jj := range dc.smooth {
			v0 := vals[0][jj]
			row[jj] = v0
			row[n+int(jj)] = vals[1][jj] - v0
			row[2*n+int(jj)] = vals[2][jj] - v0
		}
		for _, jj := range dc.flat {
			row[jj] = prov[jj]
		}
	}
	s.affine = s.iw[0] == s.iw[1] && s.iw[0] == s.iw[2]
	idx := int32(len(c.setups))
	c.setups = append(c.setups, s)
	dc.binTri(c, &c.setups[idx], idx)
}

// binTri appends tile entries for a triangle, skipping tiles its edges
// reject.
func (dc *drawCtx) binTri(c *chunk, s *setup, idx int32) {
	tx0, tx1 := int(s.x0)/TileSize, int(s.x1)/TileSize
	ty0, ty1 := int(s.y0)/TileSize, int(s.y1)/TileSize
	if tx0 == tx1 && ty0 == ty1 {
		c.entries = append(c.entries, binEntry{tile: int32(ty0*dc.tilesX + tx0), idx: idx})
		return
	}
	test := (tx1-tx0+1)*(ty1-ty0+1) > 2
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			if test {
				px0 := int64(max(tx*TileSize, int(s.x0)))*16 + 8
				px1 := int64(min(tx*TileSize+TileSize-1, int(s.x1)))*16 + 8
				py0 := int64(max(ty*TileSize, int(s.y0)))*16 + 8
				py1 := int64(min(ty*TileSize+TileSize-1, int(s.y1)))*16 + 8
				if s.rejects(px0, py0, px1, py1) {
					continue
				}
			}
			c.entries = append(c.entries, binEntry{tile: int32(ty*dc.tilesX + tx), idx: idx})
		}
	}
}

// rejects reports whether some edge excludes the whole rectangle of pixel
// centres (fixed-point corners).
func (s *setup) rejects(px0, py0, px1, py1 int64) bool {
	for i := 0; i < 3; i++ {
		x := px0
		if s.A[i] > 0 {
			x = px1
		}
		y := py0
		if s.B[i] > 0 {
			y = py1
		}
		if s.A[i]*x+s.B[i]*y+s.C[i] < s.bias[i] {
			return true
		}
	}
	return false
}

func (dc *drawCtx) binBox(c *chunk, s *setup, idx int32) {
	tx0, tx1 := int(s.x0)/TileSize, int(s.x1)/TileSize
	ty0, ty1 := int(s.y0)/TileSize, int(s.y1)/TileSize
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			c.entries = append(c.entries, binEntry{tile: int32(ty*dc.tilesX + tx), idx: idx})
		}
	}
}

func (dc *drawCtx) appendVars(c *chunk, v0, v1 []float32, t0, t1 float32, ids [2][]float32) int32 {
	n := dc.nvar
	off := int32(len(c.vars))
	if n == 0 {
		return off
	}
	base := len(c.vars)
	c.vars = append(c.vars, make([]float32, 3*n)...)
	row := c.vars[base : base+3*n]
	for _, jj := range dc.smooth {
		a := ids[0][jj] + float32(t0*(ids[1][jj]-ids[0][jj]))
		b := ids[0][jj] + float32(t1*(ids[1][jj]-ids[0][jj]))
		row[jj] = a
		row[n+int(jj)] = b - a
	}
	for _, jj := range dc.flat {
		row[jj] = ids[1][jj]
	}
	return off
}

func (dc *drawCtx) setupLine(c *chunk, va, vb int) {
	pa, pb := dc.pos(va), dc.pos(vb)
	if !finite4(pa) || !finite4(pb) {
		return
	}
	var a, b [4]float32
	copy(a[:], pa)
	copy(b[:], pb)
	t0, t1 := float32(0), float32(1)
	for j := 0; j < 7; j++ {
		da, db := dc.planeDist(j, &a), dc.planeDist(j, &b)
		if da < 0 && db < 0 {
			return
		}
		if da < 0 {
			t0 = max(t0, da/(da-db))
		} else if db < 0 {
			t1 = min(t1, da/(da-db))
		}
	}
	if !(t0 < t1) {
		return
	}
	var e [2][4]float32
	for k := 0; k < 4; k++ {
		e[0][k] = a[k] + float32(t0*(b[k]-a[k]))
		e[1][k] = a[k] + float32(t1*(b[k]-a[k]))
	}
	var s setup
	s.kind = kindLine
	s.front = true
	var wx, wy [2]float32
	for i := 0; i < 2; i++ {
		w := e[i][3]
		if !(w > 0) {
			return
		}
		s.iw[i] = 1 / w
		wx[i] = clampF(float32(float32(e[i][0]*s.iw[i])*dc.sx)+dc.ox, dc.gx0, dc.gx1)
		wy[i] = clampF(float32(float32(e[i][1]*s.iw[i])*dc.sy)+dc.oy, dc.gy0, dc.gy1)
		s.z[i] = float32(float32(e[i][2]*s.iw[i])*dc.sz) + dc.oz
	}
	s.iw[2], s.z[2] = s.iw[0], s.z[0]
	dx, dy := wx[1]-wx[0], wy[1]-wy[0]
	l2 := float32(dx*dx) + float32(dy*dy)
	if !(l2 > 0) || l2-l2 != 0 {
		return
	}
	s.linv = 1 / l2
	s.lx0, s.ly0, s.lx1, s.ly1 = wx[0], wy[0], wx[1], wy[1]
	x0 := int64(math.Floor(float64(min(wx[0], wx[1])))) - 1
	x1 := int64(math.Floor(float64(max(wx[0], wx[1])))) + 1
	y0 := int64(math.Floor(float64(min(wy[0], wy[1])))) - 1
	y1 := int64(math.Floor(float64(max(wy[0], wy[1])))) + 1
	x0, y0 = max(x0, int64(dc.rect[0])), max(y0, int64(dc.rect[1]))
	x1, y1 = min(x1, int64(dc.rect[2])-1), min(y1, int64(dc.rect[3])-1)
	if x0 > x1 || y0 > y1 {
		return
	}
	s.x0, s.y0, s.x1, s.y1 = int32(x0), int32(y0), int32(x1), int32(y1)
	var srcs [2][]float32
	if dc.nvar > 0 {
		srcs = [2][]float32{dc.varsOf(va), dc.varsOf(vb)}
	}
	s.varOff = dc.appendVars(c, nil, nil, t0, t1, srcs)
	s.affine = s.iw[0] == s.iw[1]
	idx := int32(len(c.setups))
	c.setups = append(c.setups, s)
	dc.binBox(c, &c.setups[idx], idx)
}

func clampF(v, lo, hi float32) float32 {
	if !(v >= lo) {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (dc *drawCtx) setupPoint(c *chunk, v int) {
	p := dc.pos(v)
	if !finite4(p) {
		return
	}
	w := p[3]
	// Only near/far and w clip the point: a wide point whose centre lies
	// outside the x/y volume still draws its visible part (as in Chrome and
	// the WebGL conformance suite); the square is clipped to prect below.
	if !(w > 0) || p[2] < -w || p[2] > w {
		return
	}
	var s setup
	s.kind = kindPoint
	s.front = true
	iw := 1 / w
	s.iw = [3]float32{iw, iw, iw}
	s.affine = true
	s.px = float32(float32(p[0]*iw)*dc.sx) + dc.ox
	s.py = float32(float32(p[1]*iw)*dc.sy) + dc.oy
	z := float32(float32(p[2]*iw)*dc.sz) + dc.oz
	s.z = [3]float32{z, z, z}
	size := float32(1)
	if ps := dc.d.Verts.PointSize; v < len(ps) {
		size = ps[v]
	}
	if !(size >= 1) {
		size = 1
	}
	if size > MaxPointSize {
		size = MaxPointSize
	}
	s.psize = size
	h := size / 2
	// Reject squares entirely outside prect (also NaN/Inf centres) before
	// the integer conversion, which keeps the coordinates bounded.
	if !(s.px+h >= float32(dc.prect[0])) || !(s.px-h <= float32(dc.prect[2])) ||
		!(s.py+h >= float32(dc.prect[1])) || !(s.py-h <= float32(dc.prect[3])) {
		return
	}
	x0 := int64(math.Ceil(float64(s.px - h - 0.5)))
	x1 := int64(math.Ceil(float64(s.px+h-0.5))) - 1
	y0 := int64(math.Ceil(float64(s.py - h - 0.5)))
	y1 := int64(math.Ceil(float64(s.py+h-0.5))) - 1
	x0, y0 = max(x0, int64(dc.prect[0])), max(y0, int64(dc.prect[1]))
	x1, y1 = min(x1, int64(dc.prect[2])-1), min(y1, int64(dc.prect[3])-1)
	if x0 > x1 || y0 > y1 {
		return
	}
	s.x0, s.y0, s.x1, s.y1 = int32(x0), int32(y0), int32(x1), int32(y1)
	n := dc.nvar
	s.varOff = int32(len(c.vars))
	if n > 0 {
		base := len(c.vars)
		c.vars = append(c.vars, make([]float32, 3*n)...)
		copy(c.vars[base:base+n], dc.varsOf(v))
	}
	idx := int32(len(c.setups))
	c.setups = append(c.setups, s)
	dc.binBox(c, &c.setups[idx], idx)
}

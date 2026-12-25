package pdfrender

import (
	"errors"
	"image"
	"image/color"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
)

// Shadings (PDF 32000-1 8.7.4.5): axial and radial ones become gfx
// gradients; function-based ones and the meshes (free-form and lattice
// triangle meshes, Coons and tensor patch meshes) are rasterized into a
// device-space image.

type meshVertex struct {
	p geom.Point
	c []float64 // colour components, or the single parametric value t
}

type shading struct {
	typ    int
	cs     colorSpace
	fn     function
	bbox   *pdfread.Rect
	coords []float64
	domain []float64
	extend [2]bool
	matrix geom.Matrix // type 1
	tris   [][3]meshVertex
	bg     []float64
}

const (
	maxMeshTriangles = 1 << 20
	maxMeshVertices  = 1 << 21
	maxPatches       = 1 << 16
)

var errShading = errors.New("pdf: bad shading")

func (r *Renderer) loadShading(o pdfread.Object, res pdfread.Dict, b *pdfread.Budget) (*shading, error) {
	d := r.doc
	o = d.Resolve(o)
	dict := d.Dict(o)
	if dict == nil {
		return nil, errShading
	}
	sh := &shading{}
	sh.typ, _ = d.Int(dict["ShadingType"])
	sh.cs = r.resolveColorSpace(dict["ColorSpace"], res, b)
	if _, bad := sh.cs.(*patternSpace); bad {
		return nil, errShading
	}
	if bb, ok := d.Rect(dict["BBox"]); ok {
		sh.bbox = &bb
	}
	sh.bg = numArray(d, dict["Background"])
	if dict["Function"] != nil {
		f, err := r.loadFunction(dict["Function"], b)
		if err != nil {
			return nil, err
		}
		sh.fn = f
	}
	switch sh.typ {
	case 1:
		sh.domain = numArray(d, dict["Domain"])
		if len(sh.domain) != 4 {
			sh.domain = []float64{0, 1, 0, 1}
		}
		sh.matrix = geom.Identity
		if m, ok := matrixFromObj(d, dict["Matrix"]); ok {
			sh.matrix = m
		}
		if sh.fn == nil {
			return nil, errShading
		}
	case 2, 3:
		sh.coords = numArray(d, dict["Coords"])
		if (sh.typ == 2 && len(sh.coords) != 4) || (sh.typ == 3 && len(sh.coords) != 6) || sh.fn == nil {
			return nil, errShading
		}
		sh.domain = numArray(d, dict["Domain"])
		if len(sh.domain) != 2 {
			sh.domain = []float64{0, 1}
		}
		if ext := d.Array(dict["Extend"]); len(ext) == 2 {
			sh.extend[0] = truthy(d.Resolve(ext[0]))
			sh.extend[1] = truthy(d.Resolve(ext[1]))
		}
	case 4, 5, 6, 7:
		s, ok := o.(*pdfread.Stream)
		if !ok {
			return nil, errShading
		}
		data, err := d.Decode(s, b)
		if err != nil && len(data) == 0 {
			return nil, err
		}
		if err := r.decodeMesh(sh, s.Dict, data, b); err != nil {
			return nil, err
		}
	default:
		return nil, errShading
	}
	return sh, nil
}

// color returns the RGBA of shading parameters (components, or t when
// the shading has a function).
func (sh *shading) color(c []float64) color.NRGBA {
	var comps [maxFuncOutputs]float64
	in := c
	if sh.fn != nil {
		n := min(sh.fn.nOut(), maxFuncOutputs)
		sh.fn.eval(c, comps[:n])
		in = comps[:n]
	}
	r, g, b := sh.cs.toRGB(in)
	return color.NRGBA{uint8(r*255 + 0.5), uint8(g*255 + 0.5), uint8(b*255 + 0.5), 255}
}

// shadingOp implements "sh": paint the shading over the current clip.
func (in *interp) shadingOp(name pdfread.Name) {
	if in.c == nil {
		return
	}
	d := in.r.doc
	o := d.Dict(in.res["Shading"])[name]
	sh, err := in.r.loadShading(o, in.res, in.b)
	if err != nil {
		if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
			in.fail(err)
		}
		return
	}
	in.c.SetGlobalAlpha(in.gs.fillAlpha)
	in.c.SetCompositeOp(in.gs.blend)
	defer in.resetPaintState()
	in.paintShading(sh, in.gs.ctm)
}

// paintShading paints sh, whose shading space maps to device space by m,
// over the canvas clip.
func (in *interp) paintShading(sh *shading, m geom.Matrix) {
	c := in.c
	c.Save()
	defer c.Restore()
	c.SetTransform(m)
	if sh.bbox != nil {
		p := gfx.NewPath()
		p.Rect(sh.bbox.X0, sh.bbox.Y0, sh.bbox.W(), sh.bbox.H())
		c.ClipPath(p, gfx.NonZero)
	}
	clip := c.ClipBounds() // device space
	if clip.Empty() {
		return
	}
	if !in.chargePaint(nil, geom.Identity, 0) { // the whole clip
		return
	}
	inv, ok := m.Invert()
	if !ok {
		return
	}
	switch sh.typ {
	case 2, 3:
		in.paintGradient(sh, inv.TransformRect(clip))
	case 1:
		in.paintFunctionShading(sh, m, clip)
	default:
		in.paintMesh(sh, m, clip)
	}
}

func (in *interp) paintGradient(sh *shading, area geom.Rect) {
	const nstops = 64
	t0, t1 := sh.domain[0], sh.domain[1]
	stops := make([]gfx.GradientStop, 0, nstops+3)
	if !sh.extend[0] {
		stops = append(stops, gfx.GradientStop{Offset: 0, Color: color.NRGBA{}})
	}
	var prev color.NRGBA
	for i := 0; i <= nstops; i++ {
		s := float64(i) / nstops
		col := sh.color([]float64{t0 + s*(t1-t0)})
		off := s
		if i == 0 && !sh.extend[0] {
			off = 1e-6
		}
		if i == nstops && !sh.extend[1] {
			off = 1 - 1e-6
		}
		if i > 0 && i < nstops && col == prev {
			continue // identical stop
		}
		prev = col
		stops = append(stops, gfx.GradientStop{Offset: off, Color: col})
	}
	if !sh.extend[1] {
		stops = append(stops, gfx.GradientStop{Offset: 1, Color: color.NRGBA{}})
	}
	var paint gfx.Paint
	k := sh.coords
	if sh.typ == 2 {
		if k[0] == k[2] && k[1] == k[3] {
			return
		}
		g := gfx.NewLinearGradient(k[0], k[1], k[2], k[3])
		g.Stops = stops
		g.InterpolateUnpremultiplied = true
		paint = g
	} else {
		if k[2] < 0 || k[5] < 0 {
			return
		}
		g := gfx.NewRadialGradient(k[0], k[1], k[2], k[3], k[4], k[5])
		g.Stops = stops
		g.InterpolateUnpremultiplied = true
		paint = g
	}
	// pad the area a little: device rounding
	area = geom.Rect{Min: geom.Pt(area.Min.X-1, area.Min.Y-1), Max: geom.Pt(area.Max.X+1, area.Max.Y+1)}
	in.c.FillRect(area, paint)
}

// devRect clips the device bounds of a shading-space rectangle to clip
// and returns integer pixel bounds.
func devBounds(r geom.Rect, clip geom.Rect) image.Rectangle {
	r = geom.Rect{Min: geom.Pt(max(r.Min.X, clip.Min.X), max(r.Min.Y, clip.Min.Y)), Max: geom.Pt(min(r.Max.X, clip.Max.X), min(r.Max.Y, clip.Max.Y))}
	if r.Max.X <= r.Min.X || r.Max.Y <= r.Min.Y {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(r.Min.X)), int(math.Floor(r.Min.Y)), int(math.Ceil(r.Max.X)), int(math.Ceil(r.Max.Y)))
}

func (in *interp) paintFunctionShading(sh *shading, m geom.Matrix, clip geom.Rect) {
	dm := sh.domain
	full := m.Mul(sh.matrix) // domain space -> device
	dr := full.TransformRect(geom.Rect{Min: geom.Pt(dm[0], dm[2]), Max: geom.Pt(dm[1], dm[3])})
	rb := devBounds(dr, clip)
	if rb.Empty() {
		return
	}
	// evaluate on a grid of at most 512x512 samples
	gw, gh := min(rb.Dx(), 512), min(rb.Dy(), 512)
	if err := in.b.ChargeOps(int64(gw * gh / 8)); err != nil {
		in.fail(err)
		return
	}
	inv, ok := full.Invert()
	if !ok {
		return
	}
	img := image.NewNRGBA(image.Rect(0, 0, gw, gh))
	sx, sy := float64(rb.Dx())/float64(gw), float64(rb.Dy())/float64(gh)
	for y := 0; y < gh; y++ {
		if in.b != nil {
			if err := in.b.ChargeOps(int64(gw)); err != nil {
				in.fail(err)
				return
			}
		}
		for x := 0; x < gw; x++ {
			p := inv.Apply(geom.Pt(float64(rb.Min.X)+(float64(x)+0.5)*sx, float64(rb.Min.Y)+(float64(y)+0.5)*sy))
			if p.X < math.Min(dm[0], dm[1]) || p.X > math.Max(dm[0], dm[1]) || p.Y < math.Min(dm[2], dm[3]) || p.Y > math.Max(dm[2], dm[3]) {
				continue
			}
			img.SetNRGBA(x, y, sh.color([]float64{p.X, p.Y}))
		}
	}
	c := in.c
	c.SetTransform(full)
	p := gfx.NewPath()
	p.Rect(dm[0], dm[2], dm[1]-dm[0], dm[3]-dm[2])
	c.ClipPath(p, gfx.NonZero)
	c.SetTransform(geom.Identity)
	c.DrawImage(img, geom.RectXYWH(0, 0, float64(gw), float64(gh)), geom.RectXYWH(float64(rb.Min.X), float64(rb.Min.Y), float64(rb.Dx()), float64(rb.Dy())), true)
}

// ---- meshes ----

func (r *Renderer) decodeMesh(sh *shading, dict pdfread.Dict, data []byte, b *pdfread.Budget) error {
	d := r.doc
	bpc, _ := d.Int(dict["BitsPerCoordinate"])
	bpcomp, _ := d.Int(dict["BitsPerComponent"])
	bpf, _ := d.Int(dict["BitsPerFlag"])
	okBits := func(v int, allowed ...int) bool {
		for _, a := range allowed {
			if v == a {
				return true
			}
		}
		return false
	}
	if !okBits(bpc, 1, 2, 4, 8, 12, 16, 24, 32) || !okBits(bpcomp, 1, 2, 4, 8, 12, 16) {
		return errShading
	}
	if sh.typ != 5 && !okBits(bpf, 2, 4, 8) {
		return errShading
	}
	ncomp := sh.cs.nComps()
	if sh.fn != nil {
		ncomp = 1
	}
	dec := numArray(d, dict["Decode"])
	if len(dec) < 4+2*ncomp {
		return errShading
	}
	br := &bitReader{data: data}
	maxC := math.Pow(2, float64(bpc)) - 1
	maxComp := math.Pow(2, float64(bpcomp)) - 1
	readPt := func() (geom.Point, bool) {
		x, ok1 := br.read(bpc)
		y, ok2 := br.read(bpc)
		if !ok1 || !ok2 {
			return geom.Point{}, false
		}
		return geom.Pt(dec[0]+float64(x)*(dec[1]-dec[0])/maxC, dec[2]+float64(y)*(dec[3]-dec[2])/maxC), true
	}
	readColor := func() ([]float64, bool) {
		c := make([]float64, ncomp)
		for i := range c {
			v, ok := br.read(bpcomp)
			if !ok {
				return nil, false
			}
			c[i] = dec[4+2*i] + float64(v)*(dec[5+2*i]-dec[4+2*i])/maxComp
		}
		return c, true
	}
	readVertex := func() (meshVertex, bool) {
		p, ok := readPt()
		if !ok {
			return meshVertex{}, false
		}
		c, ok := readColor()
		return meshVertex{p: p, c: c}, ok
	}
	addTri := func(a, b2, c meshVertex) bool {
		if len(sh.tris) >= maxMeshTriangles {
			return false
		}
		sh.tris = append(sh.tris, [3]meshVertex{a, b2, c})
		return true
	}
	switch sh.typ {
	case 4:
		var va, vb, vc meshVertex
		have := false
		next := func() (uint32, meshVertex, bool) {
			fl, ok := br.read(bpf)
			if !ok {
				return 0, meshVertex{}, false
			}
			v, ok := readVertex()
			br.align()
			return fl, v, ok
		}
		for n := 0; n < maxMeshVertices; n++ {
			if b != nil && n&255 == 0 {
				if err := b.ChargeOps(256); err != nil {
					return err
				}
				if err := b.ChargeGeometry(256); err != nil {
					return err
				}
			}
			fl, v, ok := next()
			if !ok {
				break
			}
			switch {
			case fl == 0 || !have:
				_, v2, ok2 := next()
				_, v3, ok3 := next()
				if !ok2 || !ok3 {
					return nil
				}
				va, vb, vc = v, v2, v3
				have = true
			case fl == 1:
				va, vb, vc = vb, vc, v
			default:
				vb, vc = vc, v
			}
			if !addTri(va, vb, vc) {
				break
			}
		}
	case 5:
		vpr, _ := d.Int(dict["VerticesPerRow"])
		if vpr < 2 || vpr > maxMeshVertices {
			return errShading
		}
		var prev []meshVertex
		for rows := 0; rows*vpr < maxMeshVertices; rows++ {
			row := make([]meshVertex, 0, vpr)
			for i := 0; i < vpr; i++ {
				v, ok := readVertex()
				if !ok {
					break
				}
				row = append(row, v)
			}
			if len(row) < vpr {
				break
			}
			if prev != nil {
				for i := 0; i+1 < vpr; i++ {
					if !addTri(prev[i], prev[i+1], row[i]) || !addTri(prev[i+1], row[i+1], row[i]) {
						return nil
					}
				}
			}
			prev = row
			if err := b.ChargeOps(int64(vpr)); err != nil {
				return err
			}
		}
	case 6, 7:
		npts := 12
		if sh.typ == 7 {
			npts = 16
		}
		var prevPts [16]geom.Point
		var prevCol [4][]float64
		havePrev := false
		for n := 0; n < maxPatches; n++ {
			fl, ok := br.read(bpf)
			if !ok {
				break
			}
			var pts [16]geom.Point
			var cols [4][]float64
			start := 0
			if fl != 0 {
				if !havePrev || fl > 3 {
					break
				}
				// reuse an edge of the previous patch
				e := patchEdge(&prevPts, int(fl), sh.typ)
				copy(pts[:4], e[:])
				ec := patchEdgeColors(&prevCol, int(fl))
				cols[0], cols[1] = ec[0], ec[1]
				start = 4
			}
			okAll := true
			for i := start; i < npts; i++ {
				p, ok := readPt()
				if !ok {
					okAll = false
					break
				}
				pts[i] = p
			}
			cstart := 0
			if fl != 0 {
				cstart = 2
			}
			for i := cstart; i < 4 && okAll; i++ {
				c, ok := readColor()
				if !ok {
					okAll = false
					break
				}
				cols[i] = c
			}
			if !okAll {
				break
			}
			br.align()
			ctrl := patchControlPoints(&pts, sh.typ)
			if !sh.addPatch(ctrl, cols) {
				break
			}
			prevPts, prevCol, havePrev = pts, cols, true
			if err := b.ChargeOps(64); err != nil {
				return err
			}
		}
	}
	return nil
}

// Patch point order (PDF 32000-1 Figure 46/47): the 12 boundary points
// run p00 p01 p02 p03 p13 p23 p33 p32 p31 p30 p20 p10, followed for
// tensor patches by the interior points p11 p12 p22 p21.
var coonsIdx = [12][2]int{{0, 0}, {0, 1}, {0, 2}, {0, 3}, {1, 3}, {2, 3}, {3, 3}, {3, 2}, {3, 1}, {3, 0}, {2, 0}, {1, 0}}
var tensorInner = [4][2]int{{1, 1}, {1, 2}, {2, 2}, {2, 1}}

// patchEdge returns the four points of the previous patch that become
// points 0-3 of a patch with flag fl.
func patchEdge(p *[16]geom.Point, fl, typ int) [4]geom.Point {
	switch fl {
	case 1:
		return [4]geom.Point{p[3], p[4], p[5], p[6]}
	case 2:
		return [4]geom.Point{p[6], p[7], p[8], p[9]}
	default:
		return [4]geom.Point{p[9], p[10], p[11], p[0]}
	}
}

func patchEdgeColors(c *[4][]float64, fl int) [2][]float64 {
	switch fl {
	case 1:
		return [2][]float64{c[1], c[2]}
	case 2:
		return [2][]float64{c[2], c[3]}
	default:
		return [2][]float64{c[3], c[0]}
	}
}

// patchControlPoints returns the 4x4 tensor control grid [row][col].
func patchControlPoints(pts *[16]geom.Point, typ int) [4][4]geom.Point {
	var g [4][4]geom.Point
	for i, rc := range coonsIdx {
		g[rc[0]][rc[1]] = pts[i]
	}
	if typ == 7 {
		for i, rc := range tensorInner {
			g[rc[0]][rc[1]] = pts[12+i]
		}
		return g
	}
	// Coons: derive the interior points (PDF 32000-1 8.7.4.5.8)
	mix := func(a, b, c, d, e, f, gg, h geom.Point) geom.Point {
		x := (-4*a.X + 6*(b.X+c.X) - 2*(d.X+e.X) + 3*(f.X+gg.X) - h.X) / 9
		y := (-4*a.Y + 6*(b.Y+c.Y) - 2*(d.Y+e.Y) + 3*(f.Y+gg.Y) - h.Y) / 9
		return geom.Pt(x, y)
	}
	g[1][1] = mix(g[0][0], g[0][1], g[1][0], g[0][3], g[3][0], g[3][1], g[1][3], g[3][3])
	g[1][2] = mix(g[0][3], g[0][2], g[1][3], g[0][0], g[3][3], g[3][2], g[1][0], g[3][0])
	g[2][1] = mix(g[3][0], g[3][1], g[2][0], g[3][3], g[0][0], g[0][1], g[2][3], g[0][3])
	g[2][2] = mix(g[3][3], g[3][2], g[2][3], g[3][0], g[0][3], g[0][2], g[2][0], g[0][0])
	return g
}

func bern(t float64) [4]float64 {
	u := 1 - t
	return [4]float64{u * u * u, 3 * t * u * u, 3 * t * t * u, t * t * t}
}

// addPatch tessellates a tensor patch into triangles (8x8 grid).
func (sh *shading) addPatch(g [4][4]geom.Point, cols [4][]float64) bool {
	const n = 8
	var pts [n + 1][n + 1]meshVertex
	// colours: c0 at (u=0,v=0)=p00, c1 at p03, c2 at p33, c3 at p30
	nc := len(cols[0])
	for i := 0; i <= n; i++ {
		v := float64(i) / n
		bv := bern(v)
		for j := 0; j <= n; j++ {
			u := float64(j) / n
			bu := bern(u)
			var x, y float64
			for a := 0; a < 4; a++ {
				for b := 0; b < 4; b++ {
					w := bv[a] * bu[b]
					x += w * g[a][b].X
					y += w * g[a][b].Y
				}
			}
			c := make([]float64, nc)
			for k := 0; k < nc; k++ {
				c00, c03, c33, c30 := at(cols[0], k), at(cols[1], k), at(cols[2], k), at(cols[3], k)
				c[k] = (1-v)*((1-u)*c00+u*c03) + v*((1-u)*c30+u*c33)
			}
			pts[i][j] = meshVertex{p: geom.Pt(x, y), c: c}
		}
	}
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if len(sh.tris)+2 > maxMeshTriangles {
				return false
			}
			sh.tris = append(sh.tris, [3]meshVertex{pts[i][j], pts[i][j+1], pts[i+1][j]},
				[3]meshVertex{pts[i][j+1], pts[i+1][j+1], pts[i+1][j]})
		}
	}
	return true
}

// paintMesh rasterizes the triangles of a mesh shading (Gouraud).
func (in *interp) paintMesh(sh *shading, m geom.Matrix, clip geom.Rect) {
	if len(sh.tris) == 0 {
		return
	}
	// device bounds of the mesh
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, t := range sh.tris {
		for _, v := range t {
			p := m.Apply(v.p)
			minX, minY = math.Min(minX, p.X), math.Min(minY, p.Y)
			maxX, maxY = math.Max(maxX, p.X), math.Max(maxY, p.Y)
		}
	}
	rb := devBounds(geom.Rect{Min: geom.Pt(minX, minY), Max: geom.Pt(maxX, maxY)}, clip)
	if rb.Empty() {
		return
	}
	if err := in.b.ChargePixels(int64(rb.Dx()) * int64(rb.Dy())); err != nil {
		in.fail(err)
		return
	}
	if err := in.b.ChargeOps(int64(len(sh.tris))); err != nil {
		in.fail(err)
		return
	}
	img := image.NewNRGBA(rb)
	// parametric meshes: colour lookup table over t
	var lut []color.NRGBA
	var t0, t1 float64
	if sh.fn != nil {
		t0, t1 = math.Inf(1), math.Inf(-1)
		for _, t := range sh.tris {
			for _, v := range t {
				t0, t1 = math.Min(t0, at(v.c, 0)), math.Max(t1, at(v.c, 0))
			}
		}
		lut = make([]color.NRGBA, 1024)
		for i := range lut {
			tv := t0 + (t1-t0)*float64(i)/float64(len(lut)-1)
			lut[i] = sh.color([]float64{tv})
		}
	}
	for _, t := range sh.tris {
		var p [3]geom.Point
		var rgb [3][3]float64
		var tv [3]float64
		for k := 0; k < 3; k++ {
			p[k] = m.Apply(t[k].p)
		}
		// charge each triangle's device box (also polls the deadline):
		// a million overlapping full-canvas triangles used to fill
		// billions of pixels between polls every 1024 triangles
		tb := devBounds(geom.Rect{Min: geom.Pt(math.Min(p[0].X, math.Min(p[1].X, p[2].X)), math.Min(p[0].Y, math.Min(p[1].Y, p[2].Y))),
			Max: geom.Pt(math.Max(p[0].X, math.Max(p[1].X, p[2].X)), math.Max(p[0].Y, math.Max(p[1].Y, p[2].Y)))}, clip).Intersect(rb)
		if err := in.b.ChargePaint(int64(tb.Dx()) * int64(tb.Dy())); err != nil {
			in.fail(err)
			return
		}
		for k := 0; k < 3; k++ {
			if lut != nil {
				tv[k] = at(t[k].c, 0)
			} else {
				r, g, b := sh.cs.toRGB(t[k].c)
				rgb[k] = [3]float64{r, g, b}
			}
		}
		fillTriangle(img, p, func(w0, w1, w2 float64) color.NRGBA {
			if lut != nil {
				v := w0*tv[0] + w1*tv[1] + w2*tv[2]
				i := 0
				if t1 > t0 {
					i = int((v - t0) / (t1 - t0) * float64(len(lut)-1))
				}
				return lut[max(0, min(i, len(lut)-1))]
			}
			r := w0*rgb[0][0] + w1*rgb[1][0] + w2*rgb[2][0]
			g := w0*rgb[0][1] + w1*rgb[1][1] + w2*rgb[2][1]
			b := w0*rgb[0][2] + w1*rgb[1][2] + w2*rgb[2][2]
			return color.NRGBA{uint8(clamp01(r)*255 + 0.5), uint8(clamp01(g)*255 + 0.5), uint8(clamp01(b)*255 + 0.5), 255}
		})
	}
	in.c.SetTransform(geom.Identity)
	r := geom.RectXYWH(float64(rb.Min.X), float64(rb.Min.Y), float64(rb.Dx()), float64(rb.Dy()))
	in.c.DrawImage(img.SubImage(rb), r, r, false)
}

// fillTriangle fills the pixels whose centres lie in triangle p,
// colouring them from barycentric weights.
func fillTriangle(img *image.NRGBA, p [3]geom.Point, col func(w0, w1, w2 float64) color.NRGBA) {
	b := img.Rect
	area := (p[1].X-p[0].X)*(p[2].Y-p[0].Y) - (p[2].X-p[0].X)*(p[1].Y-p[0].Y)
	if area == 0 || area != area {
		return
	}
	x0 := max(b.Min.X, int(math.Floor(math.Min(p[0].X, math.Min(p[1].X, p[2].X)))))
	x1 := min(b.Max.X-1, int(math.Ceil(math.Max(p[0].X, math.Max(p[1].X, p[2].X)))))
	y0 := max(b.Min.Y, int(math.Floor(math.Min(p[0].Y, math.Min(p[1].Y, p[2].Y)))))
	y1 := min(b.Max.Y-1, int(math.Ceil(math.Max(p[0].Y, math.Max(p[1].Y, p[2].Y)))))
	inv := 1 / area
	const eps = -1e-9
	for y := y0; y <= y1; y++ {
		py := float64(y) + 0.5
		for x := x0; x <= x1; x++ {
			px := float64(x) + 0.5
			w0 := ((p[1].X-px)*(p[2].Y-py) - (p[2].X-px)*(p[1].Y-py)) * inv
			w1 := ((p[2].X-px)*(p[0].Y-py) - (p[0].X-px)*(p[2].Y-py)) * inv
			w2 := 1 - w0 - w1
			if w0 < eps || w1 < eps || w2 < eps {
				continue
			}
			c := col(w0, w1, w2)
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
		}
	}
}

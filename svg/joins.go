package svg

import (
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// stroke-linejoin: arcs (SVG 2 §13.5.4). gfx has no arcs join, so paths
// with curved segments are stroked with bevel joins and each join's arcs
// region is added: the outer offset edges are extended as circles with the
// curvature of the offset curves (lines for straight segments) until they
// meet, clipped like miter-clip at the miter length. Joins between two
// straight segments reduce to miter-clip, which gfx implements directly.

// hasCurvedJoin reports whether a join touches a curved segment.
func hasCurvedJoin(segs []pathSeg) bool {
	for i := 1; i < len(segs); i++ {
		if segs[i].kind == segCurve && segs[i-1].kind != segMove {
			return true
		}
		if segs[i-1].kind == segCurve && segs[i].kind != segMove {
			return true
		}
	}
	for _, s := range segs {
		if s.kind == segCurve {
			// A closed subpath may join its last curve to its first segment.
			for _, c := range segs {
				if c.kind == segClose {
					return true
				}
			}
			break
		}
	}
	return false
}

// joinPair is one join: incoming segment end (tangent, curvature) and
// outgoing segment start at point p.
type joinPair struct {
	p      geom.Point
	d0, d1 geom.Point // unit directions
	k0, k1 float64    // curvature of the incoming end / outgoing start
}

func unitVec(v geom.Point) (geom.Point, bool) {
	l := math.Hypot(v.X, v.Y)
	if !(l > 1e-12) || !finite(l) {
		return geom.Point{}, false
	}
	return geom.Pt(v.X/l, v.Y/l), true
}

// joinsOf lists the interior joins of a path's segments.
func joinsOf(segs []pathSeg) []joinPair {
	var out []joinPair
	subFirst := -1 // first drawing segment of the current subpath
	for i, s := range segs {
		if s.kind == segMove {
			subFirst = -1
			continue
		}
		if subFirst < 0 {
			subFirst = i
		}
		var next *pathSeg
		if i+1 < len(segs) && segs[i+1].kind != segMove {
			next = &segs[i+1]
		} else if s.kind == segClose && subFirst >= 0 && subFirst != i {
			next = &segs[subFirst]
		}
		if next == nil {
			continue
		}
		d0, ok0 := unitVec(s.t1)
		d1, ok1 := unitVec(next.t0)
		if !ok0 || !ok1 {
			continue
		}
		jp := joinPair{p: s.p1, d0: d0, d1: d1}
		if s.kind == segCurve {
			jp.k0 = s.k1
		}
		if next.kind == segCurve {
			jp.k1 = next.k0
		}
		out = append(out, jp)
		if len(out) > 1<<16 {
			break
		}
	}
	return out
}

func normal(d geom.Point) geom.Point { return geom.Pt(-d.Y, d.X) }

// edge is an offset edge: a line (k == 0) or circle through a with
// direction d.
type edge struct {
	a, d geom.Point
	k    float64
	c    geom.Point // circle center
	r    float64
}

func makeEdge(a, d geom.Point, k float64) edge {
	e := edge{a: a, d: d, k: k}
	if math.Abs(k) > 1e-9 {
		n := normal(d)
		e.c = a.Add(n.Mul(1 / k))
		e.r = math.Abs(1 / k)
		if e.r > 1e7 {
			e.k = 0
		}
	} else {
		e.k = 0
	}
	return e
}

// intersections returns the intersection points of two edges.
func intersections(e0, e1 edge) []geom.Point {
	switch {
	case e0.k == 0 && e1.k == 0:
		den := e0.d.X*e1.d.Y - e0.d.Y*e1.d.X
		if math.Abs(den) < 1e-12 {
			return nil
		}
		w := e1.a.Sub(e0.a)
		t := (w.X*e1.d.Y - w.Y*e1.d.X) / den
		return []geom.Point{e0.a.Add(e0.d.Mul(t))}
	case e0.k == 0:
		return lineCircle(e0.a, e0.d, e1.c, e1.r)
	case e1.k == 0:
		return lineCircle(e1.a, e1.d, e0.c, e0.r)
	}
	return circleCircle(e0.c, e0.r, e1.c, e1.r)
}

func lineCircle(a, d, c geom.Point, r float64) []geom.Point {
	f := a.Sub(c)
	b := f.X*d.X + f.Y*d.Y
	cc := f.X*f.X + f.Y*f.Y - r*r
	disc := b*b - cc
	if disc < 0 {
		return nil
	}
	s := math.Sqrt(disc)
	return []geom.Point{a.Add(d.Mul(-b - s)), a.Add(d.Mul(-b + s))}
}

func circleCircle(c0 geom.Point, r0 float64, c1 geom.Point, r1 float64) []geom.Point {
	dx, dy := c1.X-c0.X, c1.Y-c0.Y
	d := math.Hypot(dx, dy)
	if d < 1e-12 || d > r0+r1 || d < math.Abs(r0-r1) {
		return nil
	}
	a := (r0*r0 - r1*r1 + d*d) / (2 * d)
	h2 := r0*r0 - a*a
	if h2 < 0 {
		h2 = 0
	}
	h := math.Sqrt(h2)
	mx, my := c0.X+a*dx/d, c0.Y+a*dy/d
	return []geom.Point{geom.Pt(mx+h*dy/d, my-h*dx/d), geom.Pt(mx-h*dy/d, my+h*dx/d)}
}

// travel returns the distance travelled along edge e from its start (in
// direction e.d) to reach point x (≥ 0, or -1 if behind on a line).
func (e edge) travel(x geom.Point) float64 {
	if e.k == 0 {
		return x.Sub(e.a).X*e.d.X + x.Sub(e.a).Y*e.d.Y
	}
	a0 := math.Atan2(e.a.Y-e.c.Y, e.a.X-e.c.X)
	a1 := math.Atan2(x.Y-e.c.Y, x.X-e.c.X)
	da := a1 - a0
	if e.k > 0 {
		for da < 0 {
			da += 2 * math.Pi
		}
	} else {
		for da > 0 {
			da -= 2 * math.Pi
		}
		da = -da
	}
	return da * e.r
}

// points samples edge e from its start to point x.
func (e edge) points(x geom.Point, out []geom.Point) []geom.Point {
	if e.k == 0 {
		return append(out, x)
	}
	a0 := math.Atan2(e.a.Y-e.c.Y, e.a.X-e.c.X)
	sweep := e.travel(x) / e.r
	if e.k < 0 {
		sweep = -sweep
	}
	n := int(math.Ceil(math.Abs(sweep) / (math.Pi / 32)))
	if n < 1 {
		n = 1
	}
	if n > 64 {
		n = 64
	}
	for i := 1; i <= n; i++ {
		a := a0 + sweep*float64(i)/float64(n)
		out = append(out, geom.Pt(e.c.X+e.r*math.Cos(a), e.c.Y+e.r*math.Sin(a)))
	}
	return out
}

// arcsJoinPath returns the arcs join region at one join for half width w.
func arcsJoinPath(j joinPair, w, miterLimit float64) *gfx.Path {
	cross := j.d0.X*j.d1.Y - j.d0.Y*j.d1.X
	dot := j.d0.X*j.d1.X + j.d0.Y*j.d1.Y
	if math.Abs(cross) < 1e-9 {
		// Straight continuation needs no join; a full reversal has no
		// outer side (the miter length is infinite): bevel.
		_ = dot
		return nil
	}
	s := 1.0 // outer side along +normal
	if cross > 0 {
		s = -1
	}
	n0, n1 := normal(j.d0), normal(j.d1)
	a := j.p.Add(n0.Mul(s * w))
	b := j.p.Add(n1.Mul(s * w))
	// Offset curvature k/(1 - k·δ); past the center of curvature the
	// offset has a cusp: fall back to a straight extension.
	offK := func(k float64) float64 {
		den := 1 - k*s*w
		if den <= 1e-6 {
			return 0
		}
		return k / den
	}
	e0 := makeEdge(a, j.d0, offK(j.k0))
	// The outgoing edge is followed backwards from b: reverse direction
	// and curvature sign.
	e1 := makeEdge(b, j.d1.Mul(-1), -offK(j.k1))
	bis, ok := unitVec(n0.Add(n1).Mul(s))
	if !ok {
		bis = j.d0
	}
	limit := miterLimit * w
	var x geom.Point
	found := false
	best := math.Inf(1)
	for _, cand := range intersections(e0, e1) {
		t0, t1 := e0.travel(cand), e1.travel(cand)
		if t0 < -1e-9 || t1 < -1e-9 {
			continue
		}
		if d := t0 + t1; d < best {
			best, x, found = d, cand, true
		}
	}
	if !found {
		// Edges do not meet: miter-clip fallback with straight edges.
		e0, e1 = makeEdge(a, j.d0, 0), makeEdge(b, j.d1.Mul(-1), 0)
		if is := intersections(e0, e1); len(is) == 1 && e0.travel(is[0]) >= 0 && e1.travel(is[0]) >= 0 {
			x, found = is[0], true
		}
	}
	poly := []geom.Point{j.p, a}
	if found {
		poly = e0.points(x, poly)
		back := e1.points(x, nil) // from b to x
		for i := len(back) - 2; i >= 0; i-- {
			poly = append(poly, back[i])
		}
		poly = append(poly, b)
	} else {
		// Antiparallel: extend both edges to the limit.
		poly = append(poly, a.Add(j.d0.Mul(limit)), b.Add(j.d1.Mul(-limit)), b)
	}
	poly = clipHalfPlane(poly, j.p, bis, limit)
	if len(poly) < 3 {
		return nil
	}
	p := gfx.NewPath()
	p.MoveTo(poly[0].X, poly[0].Y)
	for _, q := range poly[1:] {
		p.LineTo(q.X, q.Y)
	}
	p.Close()
	return p
}

// clipHalfPlane keeps the part of polygon poly with (q-o)·u ≤ lim.
func clipHalfPlane(poly []geom.Point, o, u geom.Point, lim float64) []geom.Point {
	f := func(q geom.Point) float64 { return (q.X-o.X)*u.X + (q.Y-o.Y)*u.Y - lim }
	var out []geom.Point
	for i := range poly {
		cur, nxt := poly[i], poly[(i+1)%len(poly)]
		fc, fn := f(cur), f(nxt)
		if fc <= 0 {
			out = append(out, cur)
		}
		if (fc <= 0) != (fn <= 0) {
			t := fc / (fc - fn)
			out = append(out, geom.Pt(cur.X+(nxt.X-cur.X)*t, cur.Y+(nxt.Y-cur.Y)*t))
		}
	}
	return out
}

// strokeArcs strokes pd with arcs joins (st has the other stroke
// parameters) by building a coverage mask.
func (r *renderer) strokeArcs(cx *ctx, pd *pathData, st gfx.StrokeStyle, paint gfx.Paint) bool {
	c := cx.c
	bounds := deviceBounds(c)
	if bounds.Empty() {
		return true
	}
	pb := cx.ctm.TransformRect(pd.path.Bounds().Inset(-st.Width*st.MiterLimit, -st.Width*st.MiterLimit, -st.Width*st.MiterLimit, -st.Width*st.MiterLimit))
	rc := image.Rect(int(floorF(pb.Min.X)), int(floorF(pb.Min.Y)), int(ceilF(pb.Max.X)), int(ceilF(pb.Max.Y))).Intersect(bounds)
	if rc.Empty() {
		return true
	}
	if !r.chargePixels(rc) {
		return false
	}
	bevel := st
	bevel.Join = gfx.BevelJoin
	tol := 0.1 / cx.ctm.ScaleFactor()
	if !(tol > 0) || !finite(tol) {
		tol = 0.1
	}
	mask := gfx.RasterizeMask(gfx.StrokeToPath(pd.path, bevel, tol), cx.ctm, gfx.NonZero, rc)
	for _, j := range joinsOf(pd.segs) {
		if !r.charge(1) {
			break
		}
		jp := arcsJoinPath(j, st.Width/2, st.MiterLimit)
		if jp == nil {
			continue
		}
		jb := cx.ctm.TransformRect(jp.Bounds())
		jrc := image.Rect(int(floorF(jb.Min.X))-1, int(floorF(jb.Min.Y))-1, int(ceilF(jb.Max.X))+1, int(ceilF(jb.Max.Y))+1).Intersect(rc)
		if jrc.Empty() {
			continue
		}
		if !r.chargePixels(jrc) {
			break
		}
		jm := gfx.RasterizeMask(jp, cx.ctm, gfx.NonZero, jrc)
		for y := jrc.Min.Y; y < jrc.Max.Y; y++ {
			so := (y - jrc.Min.Y) * jm.Stride
			do := (y-rc.Min.Y)*mask.Stride + (jrc.Min.X - rc.Min.X)
			w := jrc.Dx()
			for x := 0; x < w; x++ {
				if v := jm.Pix[so+x]; v > mask.Pix[do+x] {
					mask.Pix[do+x] = v
				}
			}
		}
	}
	c.SetTransform(cx.ctm)
	c.FillMask(mask, 0, 0, paint)
	return true
}

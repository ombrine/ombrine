package mstream

import "math"

// Resolution sets: the region of (width, height) points a video
// candidate can produce, as in Chromium's ResolutionSet
// (media_stream_constraints_util_sets.cc): a box of width and height
// ranges cut by an aspect-ratio range. The region is convex, so it is
// represented by its vertices (computed by clipping the box with the two
// aspect half-planes).

type point struct{ w, h float64 }

func (p point) ar() float64 {
	if p.h == 0 {
		return math.Inf(1)
	}
	return p.w / p.h
}

func dist2(a, b point) float64 { return (a.w-b.w)*(a.w-b.w) + (a.h-b.h)*(a.h-b.h) }

type resSet struct {
	minW, maxW, minH, maxH float64
	minAR, maxAR           float64 // 0 and +Inf when unconstrained
}

func fullResSet(w, h float64) resSet {
	return resSet{minW: 1, maxW: w, minH: 1, maxH: h, minAR: 0, maxAR: math.Inf(1)}
}

const geomEps = 1e-9

func (r resSet) intersect(o resSet) resSet {
	return resSet{
		minW: math.Max(r.minW, o.minW), maxW: math.Min(r.maxW, o.maxW),
		minH: math.Max(r.minH, o.minH), maxH: math.Min(r.maxH, o.maxH),
		minAR: math.Max(r.minAR, o.minAR), maxAR: math.Min(r.maxAR, o.maxAR),
	}
}

// vertices returns the polygon of the set (nil when empty); degenerate
// sets (a segment or a point) return 2 or 1 vertices.
func (r resSet) vertices() []point {
	if !(r.minW <= r.maxW+geomEps) || !(r.minH <= r.maxH+geomEps) || !(r.minAR <= r.maxAR*(1+geomEps)+geomEps) {
		return nil
	}
	poly := []point{{r.minW, r.minH}, {r.maxW, r.minH}, {r.maxW, r.maxH}, {r.minW, r.maxH}}
	if r.minAR > 0 {
		a := r.minAR
		poly = clip(poly, func(p point) float64 { return p.w - a*p.h })
	}
	if !math.IsInf(r.maxAR, 1) {
		a := r.maxAR
		poly = clip(poly, func(p point) float64 { return a*p.h - p.w })
	}
	return dedupe(poly)
}

// clip keeps the part of poly where f >= 0 (Sutherland-Hodgman).
func clip(poly []point, f func(point) float64) []point {
	if len(poly) == 0 {
		return nil
	}
	out := make([]point, 0, len(poly)+2)
	tol := func(p point) float64 { return 1e-9 * (1 + math.Abs(p.w) + math.Abs(p.h)) }
	for i, p := range poly {
		q := poly[(i+1)%len(poly)]
		fp, fq := f(p), f(q)
		pin, qin := fp >= -tol(p), fq >= -tol(q)
		if pin {
			out = append(out, p)
		}
		if pin != qin && fp != fq {
			t := fp / (fp - fq)
			out = append(out, point{p.w + t*(q.w-p.w), p.h + t*(q.h-p.h)})
		}
	}
	return out
}

func dedupe(poly []point) []point {
	var out []point
	for _, p := range poly {
		dup := false
		for _, q := range out {
			if math.Abs(p.w-q.w) < 1e-7 && math.Abs(p.h-q.h) < 1e-7 {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, p)
		}
	}
	return out
}

func (r resSet) empty() bool { return len(r.vertices()) == 0 }

func (r resSet) contains(p point) bool {
	if p.w < r.minW-geomEps || p.w > r.maxW+geomEps || p.h < r.minH-geomEps || p.h > r.maxH+geomEps {
		return false
	}
	a := p.ar()
	return a >= r.minAR*(1-1e-9) && a <= r.maxAR*(1+1e-9)
}

// closestPointInSegment returns the point of segment ab closest to p.
func closestPointInSegment(p, a, b point) point {
	dw, dh := b.w-a.w, b.h-a.h
	l := dw*dw + dh*dh
	if l == 0 {
		return a
	}
	t := ((p.w-a.w)*dw + (p.h-a.h)*dh) / l
	t = math.Max(0, math.Min(1, t))
	return point{a.w + t*dw, a.h + t*dh}
}

// closestPointTo returns the point of the set closest to p (p itself
// when inside). The set must not be empty.
func (r resSet) closestPointTo(p point) point {
	v := r.vertices()
	return closestInPolygon(v, p, r.contains(p))
}

func closestInPolygon(v []point, p point, inside bool) point {
	if inside || len(v) == 0 {
		return p
	}
	if len(v) == 1 {
		return v[0]
	}
	best, bd := v[0], math.Inf(1)
	n := len(v)
	if n == 2 {
		n = 1
	}
	for i := 0; i < n; i++ {
		c := closestPointInSegment(p, v[i], v[(i+1)%len(v)])
		if d := dist2(c, p); d < bd {
			best, bd = c, d
		}
	}
	return best
}

// closestVertices returns the vertices whose key is closest to target.
func closestVertices(v []point, key func(point) float64, target float64) []point {
	best := math.Inf(1)
	for _, p := range v {
		best = math.Min(best, math.Abs(key(p)-target))
	}
	var out []point
	for _, p := range v {
		if math.Abs(key(p)-target) <= best+1e-9*(1+best) {
			out = append(out, p)
		}
	}
	return out
}

// closestToVertexOrSide: one vertex is the answer; two vertices form a
// side of the polygon and the answer is the point of that side closest
// to p.
func closestToVertexOrSide(vs []point, p point) point {
	if len(vs) == 1 {
		return vs[0]
	}
	return closestPointInSegment(p, vs[0], vs[1])
}

// selectClosestPointToIdealAspect is Chromium's
// SelectClosestPointToIdealAspectRatio.
func (r resSet) selectClosestPointToIdealAspect(ideal float64, defW, defH float64) point {
	line := r.intersect(resSet{minW: 0, maxW: math.Inf(1), minH: 0, maxH: math.Inf(1), minAR: ideal, maxAR: ideal})
	def := point{defW, defH}
	if !line.empty() {
		hp := point{defH * ideal, defH}
		wp := point{defW, defW / ideal}
		return line.closestPointTo(closestPointInSegment(def, hp, wp))
	}
	vs := closestVertices(r.vertices(), point.ar, ideal)
	a := vs[0].ar()
	hp := point{defH * a, defH}
	wp := point{defW, defW / a}
	return closestToVertexOrSide(vs, closestPointInSegment(def, hp, wp))
}

// selectClosestPointToIdeal is Chromium's
// ResolutionSet::SelectClosestPointToIdeal: the point of the set used as
// the target size of a crop-and-scale track. defW/defH is the native
// size of the candidate format. The set must not be empty.
func (r resSet) selectClosestPointToIdeal(cs ConstraintSet, defW, defH float64) point {
	iw, hasW := cs["width"].idealNum()
	ih, hasH := cs["height"].idealNum()
	ia, hasA := cs["aspectRatio"].idealNum()
	// Chromium ignores ideals that are not positive (they arrive as
	// wrapped or zero longs).
	if hasW && iw <= 0 {
		hasW = false
	}
	if hasH && ih <= 0 {
		hasH = false
	}
	if hasA && ia <= 0 {
		hasA = false
	}
	iw, ih = math.Min(iw, maxConstraintDimension), math.Min(ih, maxConstraintDimension)
	defAR := defW / defH
	n := 0
	for _, b := range []bool{hasW, hasH, hasA} {
		if b {
			n++
		}
	}
	switch n {
	case 0:
		return r.selectClosestPointToIdealAspect(defAR, defW, defH)
	case 1:
		switch {
		case hasH:
			line := r.intersect(resSet{minW: 0, maxW: math.Inf(1), minH: ih, maxH: ih, minAR: 0, maxAR: math.Inf(1)})
			if !line.empty() {
				return line.closestPointTo(point{ih * defAR, ih})
			}
			vs := closestVertices(r.vertices(), func(p point) float64 { return p.h }, ih)
			return closestToVertexOrSide(vs, point{vs[0].h * defAR, vs[0].h})
		case hasW:
			line := r.intersect(resSet{minW: iw, maxW: iw, minH: 0, maxH: math.Inf(1), minAR: 0, maxAR: math.Inf(1)})
			if !line.empty() {
				return line.closestPointTo(point{iw, iw / defAR})
			}
			vs := closestVertices(r.vertices(), func(p point) float64 { return p.w }, iw)
			return closestToVertexOrSide(vs, point{vs[0].w, vs[0].w / defAR})
		default:
			return r.selectClosestPointToIdealAspect(ia, defW, defH)
		}
	}
	var p point
	switch {
	case hasH && hasW:
		p = point{iw, ih}
	case hasH:
		p = point{ih * ia, ih}
	default:
		p = point{iw, iw / ia}
	}
	return r.closestPointTo(p)
}

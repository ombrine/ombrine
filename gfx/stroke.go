package gfx

import (
	"math"

	"browser/internal/geom"
)

// LineCap is the shape at the ends of open subpaths and dashes.
type LineCap int

const (
	ButtCap LineCap = iota
	RoundCap
	SquareCap
)

// LineJoin is the shape at corners.
type LineJoin int

const (
	MiterJoin LineJoin = iota
	RoundJoin
	BevelJoin
	MiterClipJoin // SVG 2 miter-clip: miter clipped at the miter limit instead of beveled
)

// StrokeStyle describes how a path is stroked.
//
// Width ≤ 0 strokes nothing. MiterLimit ≤ 0 means the canvas default 10
// (SVG callers should pass 4 explicitly). Dash lengths are in user units; an
// odd-length list is repeated (canvas/SVG); a list with a negative or
// non-finite value, or summing to zero, disables dashing. NonScaling strokes
// in device space (SVG vector-effect: non-scaling-stroke; Width in device px).
type StrokeStyle struct {
	Width      float64
	Cap        LineCap
	Join       LineJoin
	MiterLimit float64
	Dash       []float64
	DashOffset float64
	NonScaling bool
}

// maxDashPieces bounds the number of dashes one StrokeToPath call emits.
const maxDashPieces = 100000

// normalizedDash returns the effective dash array or nil for solid.
func (s *StrokeStyle) normalizedDash() []float64 {
	if len(s.Dash) == 0 {
		return nil
	}
	sum := 0.0
	for _, d := range s.Dash {
		if d < 0 || !finite(d) {
			return nil
		}
		sum += d
	}
	if !(sum > 0) || !finite(sum) {
		return nil
	}
	if len(s.Dash)%2 == 1 {
		return append(append([]float64(nil), s.Dash...), s.Dash...)
	}
	return s.Dash
}

// StrokeToPath converts the stroke of p into a fill path (to be filled with
// NonZero) in p's coordinate space. tolerance is the maximum flattening error
// in path units (≤0 → DefaultTolerance). Used by Canvas.Stroke, SVG hit
// testing and canvas isPointInStroke.
func StrokeToPath(p *Path, s StrokeStyle, tolerance float64) *Path {
	return StrokeToPathStop(p, s, tolerance, nil)
}

// StrokeToPathStop is StrokeToPath polling stop (nil: never) every few
// thousand points; when stop reports true it returns nil (abandoned).
func StrokeToPathStop(p *Path, s StrokeStyle, tolerance float64, stop func() bool) *Path {
	out := &Path{}
	if p.Empty() || !(s.Width > 0) || !finite(s.Width) {
		return out
	}
	if !(tolerance > 0) {
		tolerance = DefaultTolerance
	}
	// Keep the flattening tolerance meaningful relative to the width.
	ftol := tolerance
	if s.Width/2 < ftol*4 {
		ftol = math.Max(s.Width/8, tolerance*0.25)
	}
	st := stroker{
		hw:    s.Width / 2,
		cap:   s.Cap,
		join:  s.Join,
		limit: s.MiterLimit,
		tol:   tolerance,
		out:   out,
		stop:  stop,
	}
	if !(st.limit > 0) {
		st.limit = 10
	}
	if st.limit < 1 {
		st.limit = 1
	}
	polys := flattenPolylines(p, geom.Identity, ftol)
	if stop != nil && stop() {
		return nil
	}
	dash := s.normalizedDash()
	dashTotal := 0.0
	for _, d := range dash {
		dashTotal += d
	}
	budget := float64(maxDashPieces)
	for _, pl := range polys {
		if st.poll(len(pl.pts)) {
			return nil
		}
		pl = dedupe(pl)
		if dash != nil {
			// Bound the dash pieces of the whole path (each costs a few
			// hundred bytes of outline): past the budget, stroke solid.
			n := polyLen(pl.pts, pl.closed) / dashTotal * float64(len(dash)/2)
			if !(n <= budget) {
				st.strokePoly(pl)
				continue
			}
			budget -= n
			for _, d := range dashPolyline(pl, dash, s.DashOffset) {
				st.strokePoly(d)
				if st.poll(len(d.pts)) {
					return nil
				}
			}
		} else {
			st.strokePoly(pl)
		}
		if st.stopped {
			return nil
		}
	}
	return out
}

// strokePollPoints is the number of points stroked between polls of stop.
const strokePollPoints = 4096

// poll counts n points of work and polls stop when due.
func (st *stroker) poll(n int) bool {
	if st.stop == nil || st.stopped {
		return st.stopped
	}
	st.work += n
	if st.work >= strokePollPoints {
		st.work = 0
		st.stopped = st.stop()
	}
	return st.stopped
}

type stroker struct {
	hw    float64
	cap   LineCap
	join  LineJoin
	limit float64
	tol   float64
	out   *Path
	left  []geom.Point
	right []geom.Point
	// interruption (StrokeToPathStop)
	stop    func() bool
	work    int
	stopped bool
}

// dedupe removes consecutive duplicate points (and a closing duplicate).
func dedupe(pl polyline) polyline {
	if len(pl.pts) < 2 {
		return pl
	}
	pts := make([]geom.Point, 0, len(pl.pts))
	sm := make([]bool, 0, len(pl.pts))
	for i, q := range pl.pts {
		if len(pts) > 0 && nearlyEq(pts[len(pts)-1], q) {
			// keep the "corner" flag if either is a corner
			if !pl.smooth[i] {
				sm[len(sm)-1] = false
			}
			continue
		}
		pts = append(pts, q)
		sm = append(sm, pl.smooth[i])
	}
	if pl.closed && len(pts) > 1 && nearlyEq(pts[0], pts[len(pts)-1]) {
		pts = pts[:len(pts)-1]
		sm = sm[:len(sm)-1]
	}
	return polyline{pts: pts, smooth: sm, closed: pl.closed, dir: pl.dir}
}

func nearlyEq(a, b geom.Point) bool {
	dx, dy := a.X-b.X, a.Y-b.Y
	return dx*dx+dy*dy <= 1e-18*(1+a.X*a.X+a.Y*a.Y)
}

// dashPolyline splits pl into dash pieces (open polylines).
func dashPolyline(pl polyline, dash []float64, offset float64) []polyline {
	pts := pl.pts
	if len(pts) == 0 {
		return nil
	}
	if len(pts) == 1 {
		return []polyline{pl}
	}
	total := 0.0
	for _, d := range dash {
		total += d
	}
	plen := polyLen(pts, pl.closed)
	if plen/total > 1e6 {
		// Pathologically dense dashes: stroke solid.
		return []polyline{pl}
	}
	if !finite(offset) {
		offset = 0
	}
	offset = math.Mod(offset, total)
	if offset < 0 {
		offset += total
	}
	idx := 0
	rem := dash[0]
	for offset > 0 {
		if offset >= rem {
			offset -= rem
			idx = (idx + 1) % len(dash)
			rem = dash[idx]
		} else {
			rem -= offset
			offset = 0
		}
	}
	startedOn := idx%2 == 0
	var out []polyline
	var cur polyline
	on := startedOn
	if on {
		cur.pts = append(cur.pts, pts[0])
		cur.smooth = append(cur.smooth, false)
	}
	n := len(pts)
	nseg := n - 1
	if pl.closed {
		nseg = n
	}
	for i := 0; i < nseg; i++ {
		a, b := pts[i], pts[(i+1)%n]
		seg := b.Sub(a)
		l := seg.Len()
		if l == 0 {
			continue
		}
		dir := seg.Mul(1 / l)
		pos := 0.0
		for l-pos >= rem {
			pos += rem
			q := a.Add(seg.Mul(pos / l))
			if on {
				cur.pts = append(cur.pts, q)
				cur.smooth = append(cur.smooth, false)
				cur.dir = dir
				out = append(out, cur)
				cur = polyline{}
			} else {
				cur = polyline{pts: []geom.Point{q}, smooth: []bool{false}, dir: dir}
			}
			on = !on
			idx = (idx + 1) % len(dash)
			rem = dash[idx]
		}
		rem -= l - pos
		if on {
			if len(cur.pts) == 0 {
				cur.pts = append(cur.pts, a)
				cur.smooth = append(cur.smooth, false)
			}
			end := (i + 1) % n
			sm := pl.smooth[end]
			if pl.closed && end == 0 {
				sm = false
			}
			cur.pts = append(cur.pts, b)
			cur.smooth = append(cur.smooth, sm)
			cur.dir = dir
		}
	}
	if on && len(cur.pts) > 0 {
		if pl.closed && startedOn && len(out) > 0 && nearlyEq(out[0].pts[0], pts[0]) {
			// Merge the dash that wraps around the start of a closed path.
			first := out[0]
			merged := polyline{pts: append(cur.pts, first.pts[1:]...), smooth: append(cur.smooth, first.smooth[1:]...), dir: first.dir}
			merged.smooth[len(cur.pts)-1] = false
			out[0] = merged
		} else if !(pl.closed && startedOn && len(out) == 0) {
			out = append(out, cur)
		} else {
			// The whole closed path is "on": stroke it closed.
			return []polyline{pl}
		}
	}
	return out
}

func (st *stroker) strokePoly(pl polyline) {
	pts := pl.pts
	if len(pts) == 0 {
		return
	}
	if len(pts) == 1 || (len(pts) == 2 && nearlyEq(pts[0], pts[1])) {
		st.dot(pts[0], pl.dir)
		return
	}
	if pl.closed && len(pts) >= 2 {
		st.strokeClosed(pl)
		return
	}
	st.strokeOpen(pl)
}

// dot draws the cap of a zero-length subpath.
func (st *stroker) dot(c geom.Point, dir geom.Point) {
	switch st.cap {
	case RoundCap:
		st.circle(c)
	case SquareCap:
		if dir.X == 0 && dir.Y == 0 {
			dir = geom.Point{X: 1}
		}
		d := dir.Mul(st.hw)
		n := geom.Point{X: -d.Y, Y: d.X}
		st.polygon([]geom.Point{
			c.Sub(d).Add(n), c.Add(d).Add(n), c.Add(d).Sub(n), c.Sub(d).Sub(n),
		})
	}
}

func (st *stroker) circle(c geom.Point) {
	n := st.arcSteps(2 * math.Pi)
	if n < 8 {
		n = 8
	}
	pts := make([]geom.Point, n)
	for i := 0; i < n; i++ {
		s, co := math.Sincos(float64(i) * 2 * math.Pi / float64(n))
		pts[i] = geom.Point{X: c.X + co*st.hw, Y: c.Y + s*st.hw}
	}
	st.polygon(pts)
}

// polygon emits a closed contour oriented consistently with stroke outlines
// (negative shoelace area in y-down coordinates as computed below).
func (st *stroker) polygon(pts []geom.Point) {
	if len(pts) < 3 {
		return
	}
	if signedArea(pts) > 0 {
		for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
			pts[i], pts[j] = pts[j], pts[i]
		}
	}
	st.emit(pts)
}

func signedArea(pts []geom.Point) float64 {
	a := 0.0
	for i := range pts {
		j := (i + 1) % len(pts)
		a += pts[i].X*pts[j].Y - pts[j].X*pts[i].Y
	}
	return a / 2
}

func (st *stroker) emit(pts []geom.Point) {
	if len(pts) == 0 {
		return
	}
	st.out.MoveTo(pts[0].X, pts[0].Y)
	for _, q := range pts[1:] {
		st.out.LineTo(q.X, q.Y)
	}
	st.out.Close()
}

// arcSteps returns the number of segments for an arc of the given angle at
// radius hw within tolerance.
func (st *stroker) arcSteps(angle float64) int {
	angle = math.Abs(angle)
	r := st.hw
	if r <= st.tol {
		return int(math.Max(1, math.Ceil(angle/(math.Pi/2))))
	}
	step := 2 * math.Acos(1-st.tol/r)
	if !(step > 0) {
		step = 0.1
	}
	n := int(math.Ceil(angle / step))
	if n < 1 {
		n = 1
	}
	if n > 1024 {
		n = 1024
	}
	return n
}

// arcPoints appends points on the circle of radius hw around c from
// direction vector a to direction vector b (both of length hw), going the
// way given by sweep (radians, signed); endpoints excluded.
func (st *stroker) arcPoints(dst []geom.Point, c, a geom.Point, sweep float64) []geom.Point {
	n := st.arcSteps(sweep)
	a0 := math.Atan2(a.Y, a.X)
	for i := 1; i < n; i++ {
		s, co := math.Sincos(a0 + sweep*float64(i)/float64(n))
		dst = append(dst, geom.Point{X: c.X + co*st.hw, Y: c.Y + s*st.hw})
	}
	return dst
}

func unitNormal(a, b geom.Point) (dir, nrm geom.Point) {
	d := b.Sub(a)
	l := d.Len()
	if l == 0 {
		return geom.Point{X: 1}, geom.Point{Y: 1}
	}
	d = d.Mul(1 / l)
	return d, geom.Point{X: -d.Y, Y: d.X}
}

// joinSide appends the join at vertex v on one side. nA, nB are the offset
// vectors (length hw) of the incoming/outgoing segments on this side; lenA,
// lenB the segment lengths; outer reports whether this side is the outside
// of the turn.
func (st *stroker) joinSide(dst []geom.Point, v, nA, nB geom.Point, lenA, lenB float64, outer, smooth bool) []geom.Point {
	hw2 := st.hw * st.hw
	cosT := nA.Dot(nB) / hw2
	if cosT > 1 {
		cosT = 1
	}
	if cosT < -1 {
		cosT = -1
	}
	pA, pB := v.Add(nA), v.Add(nB)
	if cosT > 1-1e-12 {
		// collinear
		return append(dst, pA)
	}
	if !outer {
		// Inner side: use the offset lines' intersection when it lies
		// within both segments, else route through the pivot (keeps the
		// fill a correct union).
		if cosT > -0.999 {
			th := math.Acos(cosT)
			d := st.hw * math.Tan(th/2)
			if d <= 0.5*math.Min(lenA, lenB) {
				m := nA.Add(nB).Mul(1 / (1 + cosT))
				return append(dst, v.Add(m))
			}
		}
		return append(dst, pA, v, pB)
	}
	dst = append(dst, pA)
	join := st.join
	if smooth {
		join = RoundJoin
	}
	switch join {
	case RoundJoin:
		sweep := math.Atan2(nA.Cross(nB), nA.Dot(nB))
		dst = st.arcPoints(dst, v, nA, sweep)
	case MiterJoin, MiterClipJoin:
		// miter length ratio = 1/cos(θ/2) where θ is the turn angle
		c2 := math.Sqrt((1 + cosT) / 2) // cos(θ/2)
		if c2 > 1e-9 && 1/c2 <= st.limit {
			m := nA.Add(nB).Mul(1 / (1 + cosT))
			dst = append(dst, v.Add(m))
		} else if join == MiterClipJoin {
			// clip the miter at distance limit*hw from v along the bisector
			bis := nA.Add(nB)
			bl := bis.Len()
			if bl > 0 {
				bis = bis.Mul(1 / bl)
				clipD := st.limit * st.hw
				// points on each offset line at distance clipD along bisector
				// line: pA + t*dirA where dirA ⟂ nA
				for _, pr := range [2][2]geom.Point{{pA, nA}, {pB, nB}} {
					p0, nn := pr[0], pr[1]
					tan := geom.Point{X: -nn.Y, Y: nn.X}
					den := tan.Dot(bis)
					if math.Abs(den) < 1e-12 {
						continue
					}
					t := (clipD - p0.Sub(v).Dot(bis)) / den
					dst = append(dst, p0.Add(tan.Mul(t)))
				}
				// keep order pA..pB consistent: the two clip points were
				// appended in A,B order.
			}
		}
	}
	return append(dst, pB)
}

func (st *stroker) strokeOpen(pl polyline) {
	pts := pl.pts
	n := len(pts)
	st.left = st.left[:0]
	st.right = st.right[:0]
	d0, n0 := unitNormal(pts[0], pts[1])
	n0 = n0.Mul(st.hw)
	st.left = append(st.left, pts[0].Add(n0))
	st.right = append(st.right, pts[0].Sub(n0))
	prevN := n0
	prevLen := pts[1].Sub(pts[0]).Len()
	for i := 1; i < n-1; i++ {
		if i&1023 == 0 && st.poll(1024) {
			return
		}
		dA := pts[i].Sub(pts[i-1])
		dB := pts[i+1].Sub(pts[i])
		_, nb := unitNormal(pts[i], pts[i+1])
		nb = nb.Mul(st.hw)
		lenB := dB.Len()
		cr := dA.Cross(dB)
		st.left = st.joinSide(st.left, pts[i], prevN, nb, prevLen, lenB, cr < 0, pl.smooth[i])
		st.right = st.joinSide(st.right, pts[i], prevN.Mul(-1), nb.Mul(-1), prevLen, lenB, cr > 0, pl.smooth[i])
		prevN, prevLen = nb, lenB
	}
	dl, _ := unitNormal(pts[n-2], pts[n-1])
	last := pts[n-1]
	st.left = append(st.left, last.Add(prevN))
	st.right = append(st.right, last.Sub(prevN))

	contour := make([]geom.Point, 0, len(st.left)+len(st.right)+16)
	contour = append(contour, st.left...)
	contour = st.capPoints(contour, last, prevN, dl)
	for i := len(st.right) - 1; i >= 0; i-- {
		contour = append(contour, st.right[i])
	}
	contour = st.capPoints(contour, pts[0], n0.Mul(-1), d0.Mul(-1))
	st.emit(contour)
}

// capPoints appends the cap at endpoint c. nrm is the offset vector of the
// side we are coming from (we go from c+nrm to c-nrm); dir points outward.
func (st *stroker) capPoints(dst []geom.Point, c, nrm, dir geom.Point) []geom.Point {
	switch st.cap {
	case SquareCap:
		e := dir.Mul(st.hw)
		dst = append(dst, c.Add(nrm).Add(e), c.Sub(nrm).Add(e))
	case RoundCap:
		// semicircle from +nrm through +dir to -nrm
		sweep := math.Pi
		if nrm.Cross(dir) < 0 {
			sweep = -math.Pi
		}
		dst = st.arcPoints(dst, c, nrm, sweep)
	}
	return dst
}

func (st *stroker) strokeClosed(pl polyline) {
	pts := pl.pts
	n := len(pts)
	st.left = st.left[:0]
	st.right = st.right[:0]
	for i := 0; i < n; i++ {
		if i&1023 == 1023 && st.poll(1024) {
			return
		}
		prev := pts[(i-1+n)%n]
		v := pts[i]
		next := pts[(i+1)%n]
		_, na := unitNormal(prev, v)
		_, nb := unitNormal(v, next)
		na, nb = na.Mul(st.hw), nb.Mul(st.hw)
		dA, dB := v.Sub(prev), next.Sub(v)
		cr := dA.Cross(dB)
		smooth := pl.smooth[i] && i != 0
		st.left = st.joinSide(st.left, v, na, nb, dA.Len(), dB.Len(), cr < 0, smooth)
		st.right = st.joinSide(st.right, v, na.Mul(-1), nb.Mul(-1), dA.Len(), dB.Len(), cr > 0, smooth)
	}
	st.emit(st.left)
	r := make([]geom.Point, len(st.right))
	for i := range st.right {
		r[i] = st.right[len(st.right)-1-i]
	}
	st.emit(r)
}

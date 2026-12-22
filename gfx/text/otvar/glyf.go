package otvar

import "math"

// Point is a point in font units (y up).
type Point struct{ X, Y float64 }

// Limits for the glyph loader.
const (
	maxDepth        = 8       // composite nesting
	maxPoints       = 1 << 16 // total points of a flattened glyph
	maxComponents   = 1 << 12 // total components visited per glyph
	glyphWorkBudget = 1 << 22 // gvar delta/IUP operations per glyph
)

// Composite glyph flags.
const (
	argsAreWords   = 0x0001
	argsAreXY      = 0x0002
	roundXYToGrid  = 0x0004
	haveScale      = 0x0008
	moreComponents = 0x0020
	haveXYScale    = 0x0040
	haveTwoByTwo   = 0x0080
	useMyMetrics   = 0x0200
	scaledOffset   = 0x0800
	unscaledOffset = 0x1000
)

// Glyph is an instanced TrueType glyph: the points of all contours
// (composites flattened), font units, y up.
type Glyph struct {
	Points  []Point
	OnCurve []bool
	EndPts  []int // inclusive end index of each contour
	// Phantom points after variation: [0] left side bearing point,
	// [1] advance point, [2] top, [3] bottom.
	Phantom [4]Point
	// Default (unvaried) phantom points.
	Phantom0 [4]Point
}

// Advance returns the horizontal advance (font units) from the phantom points.
func (g *Glyph) Advance() float64 { return g.Phantom[1].X - g.Phantom[0].X }

// ShiftX returns the horizontal shift renderers apply so that a varied left
// side bearing point keeps the glyph origin: -(Δ of phantom point 0).
func (g *Glyph) ShiftX() float64 { return -(g.Phantom[0].X - g.Phantom0[0].X) }

type loadState struct {
	budget     int
	points     int
	components int
}

// glyphBytes returns the glyf data of gid via loca.
func (f *Font) glyphBytes(gid int) ([]byte, bool) {
	if gid < 0 || gid >= f.numGlyphs {
		return nil, false
	}
	var s, e int
	if f.locaLong {
		s, e = int(be32(f.loca, 4*gid)), int(be32(f.loca, 4*gid+4))
	} else {
		s, e = 2*int(be16(f.loca, 2*gid)), 2*int(be16(f.loca, 2*gid+2))
	}
	if s == e {
		return nil, true
	}
	if e < s || !has(f.glyf, s, e-s) {
		return nil, false
	}
	return f.glyf[s:e], true
}

// hMetric returns the hmtx advance and left side bearing of gid.
func (f *Font) hMetric(gid int) (adv, lsb float64) {
	n := f.numHMetrics
	if n <= 0 {
		return 0, 0
	}
	if gid < n {
		return float64(be16(f.hmtx, 4*gid)), float64(int16(be16(f.hmtx, 4*gid+2)))
	}
	return float64(be16(f.hmtx, 4*(n-1))), float64(int16(be16(f.hmtx, 4*n+2*(gid-n))))
}

// parseSimple decodes the points of a simple glyph.
func parseSimple(g []byte, nc int, st *loadState) (pts []Point, on []bool, ends []int, err error) {
	o := 10
	if !has(g, o, 2*nc+2) {
		return nil, nil, nil, errBad
	}
	ends = make([]int, nc)
	prev := -1
	for i := 0; i < nc; i++ {
		e := int(be16(g, o+2*i))
		if e <= prev {
			return nil, nil, nil, errBad
		}
		ends[i] = e
		prev = e
	}
	n := prev + 1
	st.points += n
	if st.points > maxPoints {
		return nil, nil, nil, errBudget
	}
	o += 2 * nc
	o += 2 + int(be16(g, o))
	if o > len(g) {
		return nil, nil, nil, errBad
	}
	flags := make([]byte, n)
	for i := 0; i < n; {
		if o >= len(g) {
			return nil, nil, nil, errBad
		}
		fl := g[o]
		o++
		rep := 1
		if fl&0x08 != 0 {
			if o >= len(g) {
				return nil, nil, nil, errBad
			}
			rep += int(g[o])
			o++
		}
		for ; rep > 0 && i < n; rep-- {
			flags[i] = fl
			i++
		}
	}
	pts = make([]Point, n)
	on = make([]bool, n)
	v := 0
	for i := 0; i < n; i++ {
		fl := flags[i]
		switch {
		case fl&0x02 != 0:
			if o >= len(g) {
				return nil, nil, nil, errBad
			}
			d := int(g[o])
			o++
			if fl&0x10 == 0 {
				d = -d
			}
			v += d
		case fl&0x10 == 0:
			if o+2 > len(g) {
				return nil, nil, nil, errBad
			}
			v += int(int16(be16(g, o)))
			o += 2
		}
		pts[i].X = float64(int16(v))
		on[i] = fl&1 != 0
	}
	v = 0
	for i := 0; i < n; i++ {
		fl := flags[i]
		switch {
		case fl&0x04 != 0:
			if o >= len(g) {
				return nil, nil, nil, errBad
			}
			d := int(g[o])
			o++
			if fl&0x20 == 0 {
				d = -d
			}
			v += d
		case fl&0x20 == 0:
			if o+2 > len(g) {
				return nil, nil, nil, errBad
			}
			v += int(int16(be16(g, o)))
			o += 2
		}
		pts[i].Y = float64(int16(v))
	}
	return pts, on, ends, nil
}

type component struct {
	flags        uint16
	gid          int
	arg1, arg2   int
	a, b, c, d   float64 // x' = a*x + c*y; y' = b*x + d*y
	hasTransform bool
}

func parseComponents(g []byte, st *loadState) ([]component, error) {
	o := 10
	var cs []component
	for {
		st.components++
		if st.components > maxComponents {
			return nil, errBudget
		}
		if !has(g, o, 4) {
			return nil, errBad
		}
		c := component{flags: be16(g, o), gid: int(be16(g, o+2)), a: 1, d: 1}
		o += 4
		if c.flags&argsAreWords != 0 {
			if !has(g, o, 4) {
				return nil, errBad
			}
			if c.flags&argsAreXY != 0 {
				c.arg1, c.arg2 = int(int16(be16(g, o))), int(int16(be16(g, o+2)))
			} else {
				c.arg1, c.arg2 = int(be16(g, o)), int(be16(g, o+2))
			}
			o += 4
		} else {
			if !has(g, o, 2) {
				return nil, errBad
			}
			if c.flags&argsAreXY != 0 {
				c.arg1, c.arg2 = int(int8(g[o])), int(int8(g[o+1]))
			} else {
				c.arg1, c.arg2 = int(g[o]), int(g[o+1])
			}
			o += 2
		}
		switch {
		case c.flags&haveScale != 0:
			if !has(g, o, 2) {
				return nil, errBad
			}
			c.a = f2dot14(be16(g, o))
			c.d = c.a
			o += 2
			c.hasTransform = true
		case c.flags&haveXYScale != 0:
			if !has(g, o, 4) {
				return nil, errBad
			}
			c.a, c.d = f2dot14(be16(g, o)), f2dot14(be16(g, o+2))
			o += 4
			c.hasTransform = true
		case c.flags&haveTwoByTwo != 0:
			if !has(g, o, 8) {
				return nil, errBad
			}
			c.a, c.b = f2dot14(be16(g, o)), f2dot14(be16(g, o+2))
			c.c, c.d = f2dot14(be16(g, o+4)), f2dot14(be16(g, o+6))
			o += 8
			c.hasTransform = true
		}
		cs = append(cs, c)
		if c.flags&moreComponents == 0 {
			return cs, nil
		}
	}
}

// loadGlyph loads gid with variations applied at coords (nil = default).
func (f *Font) loadGlyph(gid int, coords []float64, depth int, st *loadState) (*Glyph, error) {
	if depth > maxDepth {
		return nil, errBudget
	}
	raw, ok := f.glyphBytes(gid)
	if !ok {
		return nil, errBad
	}
	adv, lsb := f.hMetric(gid)
	out := &Glyph{}
	nc := 0
	xMin := 0.0
	if len(raw) > 0 {
		if len(raw) < 10 {
			return nil, errBad
		}
		nc = int(int16(be16(raw, 0)))
		xMin = float64(int16(be16(raw, 2)))
	}
	out.Phantom0 = [4]Point{{xMin - lsb, 0}, {xMin - lsb + adv, 0}, {0, 0}, {0, 0}}
	out.Phantom = out.Phantom0
	if nc >= 0 {
		if nc > 0 {
			var err error
			out.Points, out.OnCurve, out.EndPts, err = parseSimple(raw, nc, st)
			if err != nil {
				return nil, err
			}
		}
		if coords != nil && f.gvar != nil {
			all := append(append(make([]Point, 0, len(out.Points)+4), out.Points...), out.Phantom0[:]...)
			dx := make([]float64, len(all))
			dy := make([]float64, len(all))
			if err := f.gvar.deltas(gid, coords, all, out.EndPts, dx, dy, &st.budget); err == nil {
				for i := range out.Points {
					out.Points[i].X += dx[i]
					out.Points[i].Y += dy[i]
				}
				n := len(out.Points)
				for i := 0; i < 4; i++ {
					out.Phantom[i].X += dx[n+i]
					out.Phantom[i].Y += dy[n+i]
				}
			} else if err == errBudget {
				return nil, err
			}
		}
		return out, nil
	}
	if nc != -1 {
		return nil, errBad
	}
	comps, err := parseComponents(raw, st)
	if err != nil {
		return nil, err
	}
	// Component offsets are the "points" gvar varies for composites.
	offs := make([]Point, len(comps)+4)
	for i, c := range comps {
		if c.flags&argsAreXY != 0 {
			offs[i] = Point{float64(c.arg1), float64(c.arg2)}
		}
	}
	copy(offs[len(comps):], out.Phantom0[:])
	if coords != nil && f.gvar != nil {
		dx := make([]float64, len(offs))
		dy := make([]float64, len(offs))
		if err := f.gvar.deltas(gid, coords, offs, nil, dx, dy, &st.budget); err == nil {
			for i := range offs {
				offs[i].X += dx[i]
				offs[i].Y += dy[i]
			}
			copy(out.Phantom[:], offs[len(comps):])
		} else if err == errBudget {
			return nil, err
		}
	}
	for i, c := range comps {
		child, err := f.loadGlyph(c.gid, coords, depth+1, st)
		if err != nil {
			return nil, err
		}
		if c.hasTransform {
			for k := range child.Points {
				p := child.Points[k]
				child.Points[k] = Point{c.a*p.X + c.c*p.Y, c.b*p.X + c.d*p.Y}
			}
		}
		var ox, oy float64
		if c.flags&argsAreXY != 0 {
			ox, oy = offs[i].X, offs[i].Y
			if c.hasTransform && c.flags&scaledOffset != 0 && c.flags&unscaledOffset == 0 {
				ox, oy = c.a*ox+c.c*oy, c.b*ox+c.d*oy
			}
			if c.flags&roundXYToGrid != 0 {
				ox, oy = math.Round(ox), math.Round(oy)
			}
		} else {
			// point matching: parent point arg1 aligns with child point arg2
			if c.arg1 >= len(out.Points) || c.arg2 >= len(child.Points) {
				return nil, errBad
			}
			pp, cp := out.Points[c.arg1], child.Points[c.arg2]
			ox, oy = pp.X-cp.X, pp.Y-cp.Y
		}
		base := len(out.Points)
		for _, p := range child.Points {
			out.Points = append(out.Points, Point{p.X + ox, p.Y + oy})
		}
		out.OnCurve = append(out.OnCurve, child.OnCurve...)
		for _, e := range child.EndPts {
			out.EndPts = append(out.EndPts, e+base)
		}
		if c.flags&useMyMetrics != 0 {
			out.Phantom, out.Phantom0 = child.Phantom, child.Phantom0
		}
	}
	return out, nil
}

// SegOp is an outline segment operation.
type SegOp uint8

const (
	SegMoveTo SegOp = iota
	SegLineTo
	SegQuadTo // P[0] control point, P[1] end point
)

// Segment is one outline segment in font units, y up.
type Segment struct {
	Op SegOp
	P  [2]Point
}

// Segments converts the glyph contours to move/line/quad segments, using
// the same contour walk as browser/gfx/text/sfnt (every contour is
// explicitly closed by a final line or quad back to its start point), with
// the horizontal ShiftX applied.
func (g *Glyph) Segments() []Segment {
	var out []Segment
	sx := g.ShiftX()
	pt := func(p Point) Point { return Point{p.X + sx, p.Y} }
	mid := func(a, b Point) Point { return Point{(a.X + b.X) / 2, (a.Y + b.Y) / 2} }
	s := 0
	for _, e := range g.EndPts {
		if e >= len(g.Points) || e < s {
			break
		}
		var firstOn, firstOff, lastOff Point
		var firstOnOK, firstOffOK, lastOffOK bool
		for k := s; k <= e; k++ {
			p := pt(g.Points[k])
			on := g.OnCurve[k]
			switch {
			case !firstOnOK:
				if on {
					firstOn, firstOnOK = p, true
					out = append(out, Segment{Op: SegMoveTo, P: [2]Point{p}})
				} else if !firstOffOK {
					firstOff, firstOffOK = p, true
				} else {
					firstOn, firstOnOK = mid(firstOff, p), true
					lastOff, lastOffOK = p, true
					out = append(out, Segment{Op: SegMoveTo, P: [2]Point{firstOn}})
				}
			case !lastOffOK:
				if !on {
					lastOff, lastOffOK = p, true
				} else {
					out = append(out, Segment{Op: SegLineTo, P: [2]Point{p}})
				}
			default:
				if !on {
					out = append(out, Segment{Op: SegQuadTo, P: [2]Point{lastOff, mid(lastOff, p)}})
					lastOff = p
				} else {
					out = append(out, Segment{Op: SegQuadTo, P: [2]Point{lastOff, p}})
					lastOffOK = false
				}
			}
		}
		if firstOnOK {
			switch {
			case !firstOffOK && !lastOffOK:
				out = append(out, Segment{Op: SegLineTo, P: [2]Point{firstOn}})
			case !firstOffOK && lastOffOK:
				out = append(out, Segment{Op: SegQuadTo, P: [2]Point{lastOff, firstOn}})
			case firstOffOK && !lastOffOK:
				out = append(out, Segment{Op: SegQuadTo, P: [2]Point{firstOff, firstOn}})
			default:
				out = append(out, Segment{Op: SegQuadTo, P: [2]Point{lastOff, mid(lastOff, firstOff)}})
				out = append(out, Segment{Op: SegQuadTo, P: [2]Point{firstOff, firstOn}})
			}
		}
		s = e + 1
	}
	return out
}

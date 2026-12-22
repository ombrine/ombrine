package sfnt

import "math"

// TrueType glyf/loca outlines.
//
// Simple glyphs are decoded into points (64-bit accumulation: coordinates
// never wrap), composites are flattened recursively (depth ≤ 8, cycles
// rejected, ≤ 1024 components and ≤ 65536 points per glyph) with their
// 2x2 transforms, x/y offsets (scaled the FreeType/Apple way when
// SCALED_COMPONENT_OFFSET is set) or point matching. The point list is
// then walked into quadratic segments with exact implied on-curve
// midpoints. Glyph instructions are skipped and never executed.

const (
	glyfOnCurve   = 0x01
	glyfXShort    = 0x02
	glyfYShort    = 0x04
	glyfRepeat    = 0x08
	glyfXSame     = 0x10 // or positive x short
	glyfYSame     = 0x20 // or positive y short
	compWords     = 0x0001
	compXY        = 0x0002
	compScale     = 0x0008
	compMore      = 0x0020
	compXYScale   = 0x0040
	compTwoByTwo  = 0x0080
	compScaledOff = 0x0800
	compUnscaled  = 0x1000
)

// glyfData returns the glyf bytes of g (nil for an empty glyph).
func (f *Font) glyfData(g GlyphID) (view, error) {
	i := int(g)
	var s, e int
	if f.locaLong {
		if !f.loca.has(4*i, 8) {
			return nil, ErrFormat
		}
		s, e = toInt(f.loca.u32(4*i)), toInt(f.loca.u32(4*i+4))
	} else {
		if !f.loca.has(2*i, 4) {
			return nil, ErrFormat
		}
		s, e = 2*int(f.loca.u16(2*i)), 2*int(f.loca.u16(2*i+2))
	}
	if s == e {
		return nil, nil
	}
	if s < 0 || e < s {
		return nil, ErrFormat
	}
	d, ok := f.glyf.sub(s, e-s)
	if !ok {
		return nil, ErrFormat
	}
	return d, nil
}

func (f *Font) loadGlyf(b *Buffer, g GlyphID) error {
	b.pts, b.ends, b.comps = b.pts[:0], b.ends[:0], 0
	if err := f.glyfPoints(b, g, 0); err != nil {
		return err
	}
	b.segs = appendContours(b.segs, b.pts, b.ends)
	return nil
}

func (f *Font) glyfPoints(b *Buffer, g GlyphID, depth int) error {
	if depth > MaxCompositeDepth {
		return ErrBudget
	}
	for i := 0; i < depth; i++ {
		if b.stack[i] == g {
			return ErrFormat // component cycle
		}
	}
	b.stack[depth] = g
	d, err := f.glyfData(g)
	if err != nil || d == nil {
		return err
	}
	if len(d) < 10 {
		return ErrFormat
	}
	nc := int(d.i16(0))
	if nc >= 0 {
		return appendSimple(b, d, nc)
	}
	return f.appendComposite(b, d, depth)
}

func appendSimple(b *Buffer, d view, nc int) error {
	if nc == 0 {
		return nil
	}
	if !d.has(10, 2*nc+2) {
		return ErrFormat
	}
	base := len(b.pts)
	prev := -1
	for i := 0; i < nc; i++ {
		e := int(d.u16(10 + 2*i))
		if e <= prev {
			return ErrFormat
		}
		prev = e
	}
	n := prev + 1
	if n > MaxGlyphPoints-base {
		return ErrBudget
	}
	c := cursor{v: d, pos: 10 + 2*nc}
	c.skip(int(c.u16())) // instructions: skipped, never executed
	if c.bad {
		return ErrFormat
	}
	// A flag byte plus a repeat byte describe at most 256 points, so the
	// remaining bytes bound n before anything is allocated (n-1 > 128 ×
	// remaining, divided rather than multiplied so it cannot overflow on
	// 32-bit platforms).
	if (n-1+127)/128 > len(d)-c.pos {
		return ErrFormat
	}
	// Flags: stored in the on field's slot first, decoded below. Reserve
	// the points (bounded by MaxGlyphPoints); keep the grown capacity in
	// the Buffer even if decoding fails.
	pts := growPoints(b.pts, n)
	b.pts = pts[:base]
	flags := pts[base:]
	var xLen, yLen int
	for i := 0; i < n; {
		fl := c.u8()
		cnt := 1
		if fl&glyfRepeat != 0 {
			cnt += int(c.u8())
		}
		if c.bad {
			return ErrFormat
		}
		for k := 0; k < cnt && i < n; k++ {
			flags[i].x = float64(fl) // temporarily hold the flag byte
			i++
			switch {
			case fl&glyfXShort != 0:
				xLen++
			case fl&glyfXSame == 0:
				xLen += 2
			}
			switch {
			case fl&glyfYShort != 0:
				yLen++
			case fl&glyfYSame == 0:
				yLen += 2
			}
		}
	}
	xs := cursor{v: d, pos: c.pos}
	ys := cursor{v: d, pos: c.pos + xLen}
	if !d.has(c.pos, xLen+yLen) {
		return ErrFormat
	}
	var x, y int64
	for i := range flags {
		fl := byte(flags[i].x)
		switch {
		case fl&glyfXShort != 0:
			v := int64(xs.u8())
			if fl&glyfXSame == 0 {
				v = -v
			}
			x += v
		case fl&glyfXSame == 0:
			x += int64(int16(xs.u16()))
		}
		switch {
		case fl&glyfYShort != 0:
			v := int64(ys.u8())
			if fl&glyfYSame == 0 {
				v = -v
			}
			y += v
		case fl&glyfYSame == 0:
			y += int64(int16(ys.u16()))
		}
		flags[i] = glyfPoint{float64(x), float64(y), fl&glyfOnCurve != 0}
	}
	if xs.bad || ys.bad {
		return ErrFormat
	}
	b.pts = pts
	for i := 0; i < nc; i++ {
		b.ends = append(b.ends, base+int(d.u16(10+2*i)))
	}
	return nil
}

// growPoints extends pts by n entries, reusing capacity.
func growPoints(pts []glyfPoint, n int) []glyfPoint {
	need := len(pts) + n
	if need <= cap(pts) {
		return pts[:need]
	}
	np := make([]glyfPoint, need, need+need/4)
	copy(np, pts)
	return np
}

func (f *Font) appendComposite(b *Buffer, d view, depth int) error {
	glyphBase := len(b.pts) // point matching indexes the points of this glyph
	c := cursor{v: d, pos: 10}
	for {
		b.comps++
		if b.comps > MaxComponents {
			return ErrBudget
		}
		flags := c.u16()
		gid := GlyphID(c.u16())
		var a1, a2 int
		if flags&compWords != 0 {
			u1, u2 := c.u16(), c.u16()
			if flags&compXY != 0 {
				a1, a2 = int(int16(u1)), int(int16(u2))
			} else {
				a1, a2 = int(u1), int(u2)
			}
		} else {
			u1, u2 := c.u8(), c.u8()
			if flags&compXY != 0 {
				a1, a2 = int(int8(u1)), int(int8(u2))
			} else {
				a1, a2 = int(u1), int(u2)
			}
		}
		// 2x2 matrix: x' = xx*x + yx*y, y' = xy*x + yy*y (F2Dot14 values)
		xx, xy, yx, yy := 1.0, 0.0, 0.0, 1.0
		f2 := func() float64 { return float64(int16(c.u16())) / 16384 }
		hasT := true
		switch {
		case flags&compScale != 0:
			xx = f2()
			yy = xx
		case flags&compXYScale != 0:
			xx = f2()
			yy = f2()
		case flags&compTwoByTwo != 0:
			xx = f2()
			xy = f2()
			yx = f2()
			yy = f2()
		default:
			hasT = false
		}
		if c.bad {
			return ErrFormat
		}
		if int(gid) >= f.numGlyphs {
			return ErrFormat
		}
		base := len(b.pts)
		if err := f.glyfPoints(b, gid, depth+1); err != nil {
			return err
		}
		comp := b.pts[base:]
		if hasT {
			for i := range comp {
				p := &comp[i]
				p.x, p.y = xx*p.x+yx*p.y, xy*p.x+yy*p.y
			}
		}
		var dx, dy float64
		if flags&compXY != 0 {
			dx, dy = float64(a1), float64(a2)
			if hasT && flags&compScaledOff != 0 && flags&compUnscaled == 0 {
				// FreeType's heuristic for Apple-style scaled offsets:
				// scale by the norms of the matrix rows.
				dx *= math.Hypot(xx, yx)
				dy *= math.Hypot(yy, xy)
			}
		} else {
			// point matching: parent point a1 meets component point a2
			pi, ci := glyphBase+a1, base+a2
			if a1 < 0 || pi >= base || a2 < 0 || ci >= len(b.pts) {
				return ErrFormat
			}
			dx, dy = b.pts[pi].x-b.pts[ci].x, b.pts[pi].y-b.pts[ci].y
		}
		if dx != 0 || dy != 0 {
			for i := range comp {
				comp[i].x += dx
				comp[i].y += dy
			}
		}
		if flags&compMore == 0 {
			break
		}
	}
	return nil
}

// appendContours walks TrueType contours into segments: implied on-curve
// points are exact midpoints and every contour is closed back to its
// first on-curve point. Contours without any point that can start a path
// (a single off-curve point) are dropped.
func appendContours(out []Segment, pts []glyfPoint, ends []int) []Segment {
	mid := func(a, b Point) Point { return Point{(a.X + b.X) / 2, (a.Y + b.Y) / 2} }
	s := 0
	for _, e := range ends {
		if e >= len(pts) || e < s {
			break
		}
		var firstOn, firstOff, lastOff Point
		var firstOnOK, firstOffOK, lastOffOK bool
		for k := s; k <= e; k++ {
			p := Point{pts[k].x, pts[k].y}
			on := pts[k].on
			switch {
			case !firstOnOK:
				if on {
					firstOn, firstOnOK = p, true
					out = append(out, Segment{Op: SegMoveTo, Args: [3]Point{p}})
				} else if !firstOffOK {
					firstOff, firstOffOK = p, true
				} else {
					firstOn, firstOnOK = mid(firstOff, p), true
					lastOff, lastOffOK = p, true
					out = append(out, Segment{Op: SegMoveTo, Args: [3]Point{firstOn}})
				}
			case !lastOffOK:
				if !on {
					lastOff, lastOffOK = p, true
				} else {
					out = append(out, Segment{Op: SegLineTo, Args: [3]Point{p}})
				}
			default:
				if !on {
					out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{lastOff, mid(lastOff, p)}})
					lastOff = p
				} else {
					out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{lastOff, p}})
					lastOffOK = false
				}
			}
		}
		if firstOnOK {
			switch {
			case !firstOffOK && !lastOffOK:
				out = append(out, Segment{Op: SegLineTo, Args: [3]Point{firstOn}})
			case !firstOffOK && lastOffOK:
				out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{lastOff, firstOn}})
			case firstOffOK && !lastOffOK:
				out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{firstOff, firstOn}})
			default:
				out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{lastOff, mid(lastOff, firstOff)}})
				out = append(out, Segment{Op: SegQuadTo, Args: [3]Point{firstOff, firstOn}})
			}
		}
		s = e + 1
	}
	return out
}

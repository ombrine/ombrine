package svg

import (
	"math"

	"browser/gfx"
	"browser/internal/geom"
)

// motionPath is a flattened animateMotion path with cumulative lengths.
type motionPath struct {
	pts    []geom.Point
	cum    []float64 // cumulative distance at pts[i]
	jump   []bool    // pts[i] starts a new subpath (no length from i-1)
	vertex []float64 // distance at each original segment end (incl. start = 0)
	total  float64
}

const maxMotionPoints = 1 << 16

// newMotionPath builds a motion path from absolute path commands (as
// parsed by parsePathValue).
func newMotionPath(v aval) *motionPath {
	if v.kind != avPath || len(v.cmds) == 0 {
		return nil
	}
	mp := &motionPath{}
	var cur, start, lastCtrl geom.Point
	var prev byte
	add := func(p geom.Point, jump bool) {
		if len(mp.pts) >= maxMotionPoints {
			return
		}
		d := 0.0
		if n := len(mp.pts); n > 0 {
			d = mp.cum[n-1]
			if !jump {
				d += p.Sub(mp.pts[n-1]).Len()
			}
		}
		mp.pts = append(mp.pts, p)
		mp.cum = append(mp.cum, d)
		mp.jump = append(mp.jump, jump)
	}
	seg := func(build func(p *gfx.Path)) {
		p := gfx.NewPath()
		p.MoveTo(cur.X, cur.Y)
		build(p)
		polys, _ := p.Flatten(0.05)
		for _, pl := range polys {
			for i, q := range pl {
				if i == 0 {
					continue
				}
				add(q, false)
			}
		}
	}
	k := 0
	for _, c := range v.cmds {
		if len(mp.pts) >= maxMotionPoints {
			break
		}
		n := pathArgCount(c)
		if k+n > len(v.nums) {
			break
		}
		a := v.nums[k : k+n]
		k += n
		switch c {
		case 'M':
			cur = geom.Pt(a[0], a[1])
			start = cur
			add(cur, len(mp.pts) > 0)
			if len(mp.vertex) == 0 {
				mp.vertex = append(mp.vertex, 0)
			}
			lastCtrl = cur
			prev = c
			continue
		case 'L':
			p := geom.Pt(a[0], a[1])
			add(p, false)
			cur = p
			lastCtrl = cur
		case 'H':
			p := geom.Pt(a[0], cur.Y)
			add(p, false)
			cur = p
			lastCtrl = cur
		case 'V':
			p := geom.Pt(cur.X, a[0])
			add(p, false)
			cur = p
			lastCtrl = cur
		case 'C':
			seg(func(p *gfx.Path) { p.CubicTo(a[0], a[1], a[2], a[3], a[4], a[5]) })
			lastCtrl = geom.Pt(a[2], a[3])
			cur = geom.Pt(a[4], a[5])
		case 'S':
			c1 := cur
			if prev == 'C' || prev == 'S' {
				c1 = geom.Pt(2*cur.X-lastCtrl.X, 2*cur.Y-lastCtrl.Y)
			}
			seg(func(p *gfx.Path) { p.CubicTo(c1.X, c1.Y, a[0], a[1], a[2], a[3]) })
			lastCtrl = geom.Pt(a[0], a[1])
			cur = geom.Pt(a[2], a[3])
		case 'Q':
			seg(func(p *gfx.Path) { p.QuadTo(a[0], a[1], a[2], a[3]) })
			lastCtrl = geom.Pt(a[0], a[1])
			cur = geom.Pt(a[2], a[3])
		case 'T':
			c1 := cur
			if prev == 'Q' || prev == 'T' {
				c1 = geom.Pt(2*cur.X-lastCtrl.X, 2*cur.Y-lastCtrl.Y)
			}
			seg(func(p *gfx.Path) { p.QuadTo(c1.X, c1.Y, a[0], a[1]) })
			lastCtrl = c1
			cur = geom.Pt(a[0], a[1])
		case 'A':
			seg(func(p *gfx.Path) { p.ArcToSVG(a[0], a[1], a[2], a[3] != 0, a[4] != 0, a[5], a[6]) })
			cur = geom.Pt(a[5], a[6])
			lastCtrl = cur
		case 'Z':
			add(start, false)
			cur = start
			lastCtrl = cur
		}
		prev = c
		if len(mp.cum) > 0 {
			mp.vertex = append(mp.vertex, mp.cum[len(mp.cum)-1])
		}
	}
	if len(mp.pts) == 0 {
		return nil
	}
	mp.total = mp.cum[len(mp.cum)-1]
	if len(mp.vertex) == 0 {
		mp.vertex = []float64{0}
	}
	return mp
}

// polylineMotion builds a motion path through points (values / from-to).
func polylineMotion(pts []geom.Point) *motionPath {
	if len(pts) == 0 {
		return nil
	}
	v := aval{kind: avPath}
	for i, p := range pts {
		if i == 0 {
			v.cmds = append(v.cmds, 'M')
		} else {
			v.cmds = append(v.cmds, 'L')
		}
		v.nums = append(v.nums, p.X, p.Y)
	}
	return newMotionPath(v)
}

// at returns the point and tangent angle at distance d.
func (mp *motionPath) at(d float64) (geom.Point, float64) {
	n := len(mp.pts)
	if n == 1 || mp.total <= 0 {
		return mp.pts[0], mp.angleNear(0)
	}
	if d <= 0 {
		return mp.pts[0], mp.angleNear(0)
	}
	if d >= mp.total {
		return mp.pts[n-1], mp.angleNear(n - 1)
	}
	// Binary search the segment [i-1, i] with cum[i-1] <= d < cum[i].
	lo, hi := 1, n-1
	for lo < hi {
		mid := (lo + hi) / 2
		if mp.cum[mid] <= d {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	i := lo
	for i < n-1 && mp.jump[i] {
		i++
	}
	a, b := mp.pts[i-1], mp.pts[i]
	segLen := mp.cum[i] - mp.cum[i-1]
	t := 0.0
	if segLen > 0 {
		t = (d - mp.cum[i-1]) / segLen
	}
	return geom.Pt(a.X+(b.X-a.X)*t, a.Y+(b.Y-a.Y)*t), math.Atan2(b.Y-a.Y, b.X-a.X)
}

// angleNear returns the direction of the first non-degenerate segment at
// or around point index i.
func (mp *motionPath) angleNear(i int) float64 {
	n := len(mp.pts)
	if i >= n-1 {
		for j := n - 1; j > 0; j-- {
			if !mp.jump[j] && mp.pts[j] != mp.pts[j-1] {
				return math.Atan2(mp.pts[j].Y-mp.pts[j-1].Y, mp.pts[j].X-mp.pts[j-1].X)
			}
		}
		return 0
	}
	for j := i + 1; j < n; j++ {
		if !mp.jump[j] && mp.pts[j] != mp.pts[j-1] {
			return math.Atan2(mp.pts[j].Y-mp.pts[j-1].Y, mp.pts[j].X-mp.pts[j-1].X)
		}
	}
	return 0
}

package pdf

import (
	"fmt"
	"image/color"
	"math"
	"sort"
	"strings"

	"browser/gfx"
	"browser/internal/geom"
)

// Gradients as PDF shadings (axial type 2, radial type 3) painted with
// the sh operator under the shape's clip. Alpha stops add a luminosity
// soft mask painting the same shading in gray. Repeating gradients are
// unrolled over the painted area (up to maxPeriods periods).

const maxPeriods = 256

type gstop struct {
	t float64
	c color.NRGBA
}

// stops returns g's stops sorted (stable) with offsets clamped to [0,1]
// and made monotonic, as gfx renders them.
func stops(g *gfx.Gradient) []gstop {
	if len(g.Stops) == 0 || len(g.Stops) > 4096 {
		return nil
	}
	out := make([]gstop, 0, len(g.Stops))
	for _, s := range g.Stops {
		t := s.Offset
		if t != t {
			t = 0
		}
		t = math.Max(0, math.Min(1, t))
		c, _ := solidColor(s.Color)
		out = append(out, gstop{t, c})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].t < out[j].t })
	return out
}

// piece is a function piece over [a, b] from c0 to c1.
type piece struct {
	a, b   float64
	c0, c1 color.NRGBA
}

// pieces turns stops into pieces over [0, 1], padding with the end
// colors. Fully transparent stops take their neighbor's color (gfx
// interpolates premultiplied colors; PDF interpolates the components).
func pieces(st []gstop) []piece {
	var out []piece
	if st[0].t > 0 {
		out = append(out, piece{0, st[0].t, st[0].c, st[0].c})
	}
	for i := 0; i+1 < len(st); i++ {
		a, b := st[i], st[i+1]
		if b.t <= a.t {
			continue
		}
		c0, c1 := a.c, b.c
		if c0.A == 0 {
			c0 = color.NRGBA{c1.R, c1.G, c1.B, 0}
		}
		if c1.A == 0 {
			c1 = color.NRGBA{a.c.R, a.c.G, a.c.B, 0}
			if a.c.A == 0 {
				c1 = color.NRGBA{}
			}
		}
		out = append(out, piece{a.t, b.t, c0, c1})
	}
	last := st[len(st)-1]
	if last.t < 1 {
		out = append(out, piece{last.t, 1, last.c, last.c})
	}
	if len(out) == 0 {
		// every stop at one offset: the last color everywhere
		out = append(out, piece{0, 1, last.c, last.c})
	}
	return out
}

// unroll repeats pieces (defined over [0,1]) over [k0, k1] (integers),
// mirroring odd periods for reflect.
func unroll(ps []piece, k0, k1 int, reflect bool) []piece {
	var out []piece
	for k := k0; k < k1; k++ {
		mir := reflect && k%2 != 0
		for i := range ps {
			p := ps[i]
			if mir {
				p = ps[len(ps)-1-i]
				p = piece{1 - p.b, 1 - p.a, p.c1, p.c0}
			}
			out = append(out, piece{float64(k) + p.a, float64(k) + p.b, p.c0, p.c1})
		}
	}
	return out
}

// function writes a stitching function over the pieces' range for
// component sel (rgb, or alpha as gray).
func function(ps []piece, alpha bool) string {
	comp := func(c color.NRGBA) string {
		if alpha {
			return fnum(float64(c.A) / 255)
		}
		return fnum(float64(c.R)/255) + " " + fnum(float64(c.G)/255) + " " + fnum(float64(c.B)/255)
	}
	sub := func(p piece) string {
		return fmt.Sprintf("<</FunctionType 2/Domain[0 1]/C0[%s]/C1[%s]/N 1>>", comp(p.c0), comp(p.c1))
	}
	if len(ps) == 1 && ps[0].a == 0 && ps[0].b == 1 {
		p := ps[0]
		return fmt.Sprintf("<</FunctionType 2/Domain[%s %s]/C0[%s]/C1[%s]/N 1>>", fnum(p.a), fnum(p.b), comp(p.c0), comp(p.c1))
	}
	var fs, bounds, enc strings.Builder
	for i, p := range ps {
		fs.WriteString(sub(p))
		if i > 0 {
			bounds.WriteString(fnum(p.a) + " ")
		}
		enc.WriteString("0 1 ")
	}
	return fmt.Sprintf("<</FunctionType 3/Domain[%s %s]/Functions[%s]/Bounds[%s]/Encode[%s]>>",
		fnum(ps[0].a), fnum(ps[len(ps)-1].b), fs.String(), strings.TrimSpace(bounds.String()), strings.TrimSpace(enc.String()))
}

func hasAlpha(ps []piece) bool {
	for _, p := range ps {
		if p.c0.A != 255 || p.c1.A != 255 {
			return true
		}
	}
	return false
}

func gradMatrix(g *gfx.Gradient) geom.Matrix {
	if g.Transform == (geom.Matrix{}) {
		return geom.Identity
	}
	return g.Transform
}

// linearShading paints g over device rectangle bounds (clip set).
func (p *Page) linearShading(s *stream, g *gfx.LinearGradient, st *gfx.VectorState, bounds geom.Rect) bool {
	ss := stops(&g.Gradient)
	if ss == nil {
		return true // no stops: transparent black
	}
	m := st.CTM.Mul(gradMatrix(&g.Gradient))
	inv, ok := m.Invert()
	if !ok || !finite(m.Det()) {
		return true
	}
	dx, dy := g.X1-g.X0, g.Y1-g.Y0
	l2 := dx*dx + dy*dy
	if !(l2 > 1e-12) || !finite(l2) {
		return true // degenerate: paints nothing
	}
	ps := pieces(ss)
	k0, k1 := 0, 1
	if g.Spread != gfx.SpreadPad {
		gb := inv.TransformRect(bounds)
		tmin, tmax := math.Inf(1), math.Inf(-1)
		for _, c := range []geom.Point{gb.Min, gb.Max, {X: gb.Min.X, Y: gb.Max.Y}, {X: gb.Max.X, Y: gb.Min.Y}} {
			t := ((c.X-g.X0)*dx + (c.Y-g.Y0)*dy) / l2
			tmin, tmax = math.Min(tmin, t), math.Max(tmax, t)
		}
		if !finite(tmin) || !finite(tmax) || tmax-tmin > maxPeriods {
			return false
		}
		k0, k1 = int(math.Floor(tmin)), int(math.Ceil(tmax))
		if k1 <= k0 {
			k1 = k0 + 1
		}
		ps = unroll(ps, k0, k1, g.Spread == gfx.SpreadReflect)
	}
	coords := fmt.Sprintf("%s %s %s %s", fnum(g.X0+float64(k0)*dx), fnum(g.Y0+float64(k0)*dy), fnum(g.X0+float64(k1)*dx), fnum(g.Y0+float64(k1)*dy))
	dom := fmt.Sprintf("/Domain[%d %d]", k0, k1)
	sh := func(alpha bool) ref {
		cs := "/DeviceRGB"
		if alpha {
			cs = "/DeviceGray"
		}
		return p.d.newObj(fmt.Sprintf("<</ShadingType 2/ColorSpace%s/Coords[%s]%s/Function %s/Extend[true true]>>", cs, coords, dom, function(ps, alpha)))
	}
	p.paintShading(s, sh, hasAlpha(ps), m, inv.TransformRect(bounds), st)
	return true
}

// radialShading paints g over device rectangle bounds (clip set).
func (p *Page) radialShading(s *stream, g *gfx.RadialGradient, st *gfx.VectorState, bounds geom.Rect) bool {
	ss := stops(&g.Gradient)
	if ss == nil {
		return true
	}
	m := st.CTM.Mul(gradMatrix(&g.Gradient))
	inv, ok := m.Invert()
	if !ok || !finite(m.Det()) {
		return true
	}
	r0, r1 := g.R0, g.R1
	if !(r0 >= 0) || !(r1 >= 0) || !finite(r0) || !finite(r1) || !finite(g.X0+g.Y0+g.X1+g.Y1) {
		return true
	}
	if r0 == r1 && g.X0 == g.X1 && g.Y0 == g.Y1 {
		return true // degenerate: paints nothing
	}
	ps := pieces(ss)
	x0, y0, x1, y1 := g.X0, g.Y0, g.X1, g.Y1
	t0, t1 := 0.0, 1.0
	if g.Spread != gfx.SpreadPad {
		cdx, cdy := x1-x0, y1-y0
		dr := r1 - r0
		// Strictly nested circles only (dc < |dr|): the circles sweep
		// the whole plane monotonically from the zero-radius apex without
		// overlapping. Non-nested cones fall back to raster.
		dc := math.Hypot(cdx, cdy)
		adr := math.Abs(dr)
		a := dr*dr - (cdx*cdx + cdy*cdy)
		if !(adr > 0) || !(a > 0) || dc >= adr*(1-1e-6) {
			return false
		}
		tZero := -r0 / dr
		xz, yz := x0+tZero*cdx, y0+tZero*cdy
		if !finite(tZero) || !finite(xz) || !finite(yz) {
			return false
		}
		gb := inv.TransformRect(bounds)
		corners := [4]geom.Point{gb.Min, gb.Max, {X: gb.Min.X, Y: gb.Max.Y}, {X: gb.Max.X, Y: gb.Min.Y}}
		var k0, k1 int
		var lo, hi float64
		if dr > 0 {
			// Growing circles: valid w >= tZero; each disk {w <= W} is
			// convex, so max w over gb is attained at a corner.
			wMax := tZero
			for _, c := range corners {
				ux, uy := c.X-xz, c.Y-yz
				b := ux*cdx + uy*cdy
				q := ux*ux + uy*uy
				w := tZero + (-b+math.Sqrt(math.Max(0, b*b+a*q)))/a
				wMax = math.Max(wMax, w)
			}
			if !finite(wMax) || wMax-tZero > maxPeriods {
				return false
			}
			k0, k1 = int(math.Floor(tZero)), int(math.Ceil(wMax))
			if float64(k1) <= tZero+1e-4 {
				k1++
			}
			lo, hi = tZero, float64(k1)
		} else {
			// Shrinking circles (dr < 0): valid w <= tZero; each disk
			// {w >= W} is convex, so min w over gb is attained at a corner.
			wMin := tZero
			for _, c := range corners {
				ux, uy := c.X-xz, c.Y-yz
				b := ux*cdx + uy*cdy
				q := ux*ux + uy*uy
				w := tZero + (-b-math.Sqrt(math.Max(0, b*b+a*q)))/a
				wMin = math.Min(wMin, w)
			}
			if !finite(wMin) || tZero-wMin > maxPeriods {
				return false
			}
			k0, k1 = int(math.Floor(wMin)), int(math.Ceil(tZero))
			if float64(k0) >= tZero-1e-4 {
				k0--
			}
			lo, hi = float64(k0), tZero
		}
		if k1-k0 > maxPeriods || len(ps)*(k1-k0) > 8192 {
			return false
		}
		all := unroll(ps, k0, k1, g.Spread == gfx.SpreadReflect)
		ps = trimPieces(all, lo, hi)
		if len(ps) == 0 {
			return true
		}
		t0, t1 = ps[0].a, ps[len(ps)-1].b
		x0, y0, r0 = g.X0+t0*cdx, g.Y0+t0*cdy, math.Max(0, g.R0+t0*dr)
		x1, y1, r1 = g.X0+t1*cdx, g.Y0+t1*cdy, math.Max(0, g.R0+t1*dr)
	}
	coords := fmt.Sprintf("%s %s %s %s %s %s", fnum(x0), fnum(y0), fnum(r0), fnum(x1), fnum(y1), fnum(r1))
	dom := fmt.Sprintf("/Domain[%s %s]", fnum(t0), fnum(t1))
	sh := func(alpha bool) ref {
		cs := "/DeviceRGB"
		if alpha {
			cs = "/DeviceGray"
		}
		return p.d.newObj(fmt.Sprintf("<</ShadingType 3/ColorSpace%s/Coords[%s]%s/Function %s/Extend[true true]>>", cs, coords, dom, function(ps, alpha)))
	}
	p.paintShading(s, sh, hasAlpha(ps), m, inv.TransformRect(bounds), st)
	return true
}

// trimPieces clips pieces to [lo, hi], interpolating endpoints at the cuts.
func trimPieces(all []piece, lo, hi float64) []piece {
	var out []piece
	for _, q := range all {
		if q.b <= lo+1e-5 || q.a >= hi-1e-5 {
			continue
		}
		if q.a < lo {
			f := (lo - q.a) / (q.b - q.a)
			q.c0 = lerpColor(q.c0, q.c1, f)
			q.a = lo
		}
		if q.b > hi {
			f := (hi - q.a) / (q.b - q.a)
			q.c1 = lerpColor(q.c0, q.c1, f)
			q.b = hi
		}
		out = append(out, q)
	}
	return out
}

func lerpColor(a, b color.NRGBA, f float64) color.NRGBA {
	l := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*f)) }
	return color.NRGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), l(a.A, b.A)}
}

// paintShading emits "cm gs sh" for a shading in gradient space (m maps
// it to device space); gb is the painted area in gradient space (soft
// mask bounding box).
func (p *Page) paintShading(s *stream, mk func(alpha bool) ref, alpha bool, m geom.Matrix, gb geom.Rect, st *gfx.VectorState) {
	d := p.d
	color := mk(false)
	s.printf("%s cm\n", fmatrix(m))
	var smask ref
	if alpha {
		ash := mk(true)
		bbox := fmt.Sprintf("[%s %s %s %s]", fnum(gb.Min.X), fnum(gb.Min.Y), fnum(gb.Max.X), fnum(gb.Max.Y))
		form := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Form/BBox%s/Group<</S/Transparency/CS/DeviceGray>>/Resources<</Shading<</S %s>>>>", bbox, ash),
			[]byte("/S sh"), "")
		smask = d.newObj(fmt.Sprintf("<</Type/Mask/S/Luminosity/G %s>>", form))
	}
	s.gstate(d, st.Alpha, st.Alpha, blendMode(st.Op), smask)
	name := fmt.Sprintf("S%d", color)
	s.res.add('S', name, color)
	s.printf("/%s sh\n", name)
}

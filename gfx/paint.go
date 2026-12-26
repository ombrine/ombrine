package gfx

import (
	"image"
	"image/color"
	"math"

	"browser/internal/geom"
)

// Paint is anything Fill/Stroke can paint with:
//
//   - Solid, or any color.Color (color.NRGBA is straight alpha; color.RGBA
//     is premultiplied per Go convention)
//   - *LinearGradient, *RadialGradient, *ConicGradient
//   - *Pattern
//
// A nil Paint paints opaque black.
type Paint interface{}

// Solid is a straight-alpha (non-premultiplied) 8-bit color paint.
type Solid color.NRGBA

// RGBA implements color.Color.
func (s Solid) RGBA() (r, g, b, a uint32) { return color.NRGBA(s).RGBA() }

// SolidRGBA is a convenience constructor for straight-alpha colors.
func SolidRGBA(r, g, b, a uint8) Solid { return Solid{r, g, b, a} }

// premul is a premultiplied 8-bit RGBA color.
type premul [4]uint8

func toPremul(c color.Color) premul {
	switch v := c.(type) {
	case Solid:
		return premulNRGBA(color.NRGBA(v))
	case color.NRGBA:
		return premulNRGBA(v)
	case color.RGBA:
		if v.R > v.A {
			v.R = v.A
		}
		if v.G > v.A {
			v.G = v.A
		}
		if v.B > v.A {
			v.B = v.A
		}
		return premul{v.R, v.G, v.B, v.A}
	case nil:
		return premul{0, 0, 0, 255}
	}
	r, g, b, a := c.RGBA()
	return premul{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
}

func premulNRGBA(c color.NRGBA) premul {
	a := uint32(c.A)
	return premul{mul255(uint32(c.R), a), mul255(uint32(c.G), a), mul255(uint32(c.B), a), c.A}
}

// mul255 returns round(a*b/255) for a, b in [0,255].
func mul255(a, b uint32) uint8 {
	t := a*b + 128
	return uint8((t + (t >> 8)) >> 8)
}

// Spread controls gradient behavior outside [0,1].
type Spread int

const (
	SpreadPad Spread = iota
	SpreadRepeat
	SpreadReflect
)

// GradientStop is a color stop. Color is straight alpha unless it is a
// color.RGBA (premultiplied).
type GradientStop struct {
	Offset float64
	Color  color.Color
}

// Gradient holds the parts shared by all gradient kinds.
//
// Transform maps gradient space to user space (SVG gradientTransform /
// pattern-like transforms); the zero Matrix is treated as identity. Colors
// are interpolated in premultiplied space (canvas/CSS) unless
// InterpolateUnpremultiplied is set.
type Gradient struct {
	Stops                      []GradientStop
	Spread                     Spread
	Transform                  geom.Matrix
	InterpolateUnpremultiplied bool
}

// AddColorStop appends a stop (canvas addColorStop). Stops are sorted
// stably by offset at render time, so insertion order breaks ties.
func (g *Gradient) AddColorStop(offset float64, c color.Color) {
	g.Stops = append(g.Stops, GradientStop{offset, c})
}

// LinearGradient interpolates along the line (X0,Y0)→(X1,Y1).
type LinearGradient struct {
	X0, Y0, X1, Y1 float64
	Gradient
}

// RadialGradient implements the canvas two-circle gradient: the start circle
// (X0,Y0,R0) maps to t=0 and the end circle (X1,Y1,R1) to t=1, with the cone
// semantics of the HTML spec (pixels with no valid ω are transparent). SVG
// radial gradients map to it as start=(fx,fy,fr), end=(cx,cy,r); call
// ClampFocalSVG11 for SVG 1.1 focal-point clamping.
type RadialGradient struct {
	X0, Y0, R0, X1, Y1, R1 float64
	Gradient
}

// ConicGradient sweeps clockwise (in y-down space) around (CX, CY) starting
// at angle Angle (radians, 0 = +x axis, canvas createConicGradient).
type ConicGradient struct {
	CX, CY, Angle float64
	Gradient
}

func NewLinearGradient(x0, y0, x1, y1 float64) *LinearGradient {
	return &LinearGradient{X0: x0, Y0: y0, X1: x1, Y1: y1}
}

func NewRadialGradient(x0, y0, r0, x1, y1, r1 float64) *RadialGradient {
	return &RadialGradient{X0: x0, Y0: y0, R0: r0, X1: x1, Y1: y1, R1: r1}
}

func NewConicGradient(angle, cx, cy float64) *ConicGradient {
	return &ConicGradient{CX: cx, CY: cy, Angle: angle}
}

// ClampFocalSVG11 moves the focal point (start circle center) inside the end
// circle as SVG 1.1 requires (to 99.9% of the radius).
func (g *RadialGradient) ClampFocalSVG11() {
	dx, dy := g.X0-g.X1, g.Y0-g.Y1
	d := math.Hypot(dx, dy)
	lim := g.R1 * 0.999
	if d > lim && d > 0 {
		g.X0 = g.X1 + dx*lim/d
		g.Y0 = g.Y1 + dy*lim/d
	}
}

// RepeatMode is a pattern's tiling.
type RepeatMode int

const (
	Repeat RepeatMode = iota
	RepeatX
	RepeatY
	NoRepeat
)

// Filter selects image sampling quality.
type Filter int

const (
	FilterBilinear Filter = iota
	FilterNearest
	FilterBicubic
)

// Pattern paints an image, tiled per Repeat. Transform maps pattern (image
// pixel) space to user space; the zero Matrix is identity.
type Pattern struct {
	Image     image.Image
	Repeat    RepeatMode
	Transform geom.Matrix
	Filter    Filter
	// Rect restricts sampling to a sub-rectangle of Image (zero = whole
	// image); used for drawImage source rectangles. Pixels outside are
	// never sampled.
	Rect image.Rectangle
	// clampEdges samples edge pixels outside the image (used by DrawImage,
	// where geometry provides the edges).
	clampEdges bool
	// windowed: Image holds only part of Rect (a window of a mipmap level
	// around the visible area, DrawImage). Sampling uses Rect's geometry;
	// texels outside Image clamp to it (never sampled for visible pixels).
	windowed bool
}

// NewPattern creates a pattern (canvas createPattern).
func NewPattern(img image.Image, repeat RepeatMode) *Pattern {
	return &Pattern{Image: img, Repeat: repeat, Transform: geom.Identity}
}

// ---- shaders ----

// shader produces premultiplied RGBA for device pixels [x, x+n) of row y
// sampled at pixel centers.
type shader interface {
	shade(x, y, n int, dst []uint8)
}

func matOrIdentity(m geom.Matrix) geom.Matrix {
	if m == (geom.Matrix{}) {
		return geom.Identity
	}
	return m
}

// resolvePaint returns either a solid color (solid=true) or a shader. A nil
// shader with solid=false means "paint nothing".
func resolvePaint(p Paint, ctm geom.Matrix) (col premul, sh shader, solid bool) {
	switch v := p.(type) {
	case nil:
		return premul{0, 0, 0, 255}, nil, true
	case *resolvedPaint:
		if v.ctm == ctm {
			return v.col, v.sh, v.solid
		}
		return resolvePaint(v.orig, ctm)
	case *LinearGradient:
		if v == nil {
			return premul{}, nil, false
		}
		return v.shader(ctm)
	case *RadialGradient:
		if v == nil {
			return premul{}, nil, false
		}
		return v.shader(ctm)
	case *ConicGradient:
		if v == nil {
			return premul{}, nil, false
		}
		return v.shader(ctm)
	case *Pattern:
		if v == nil {
			return premul{}, nil, false
		}
		s := v.shader(ctm)
		if s == nil {
			return premul{}, nil, false
		}
		return premul{}, s, false
	case color.Color:
		return toPremul(v), nil, true
	}
	return premul{}, nil, false
}

const lutSize = 1024

type gradLUT [lutSize]premul

type gradStopF struct {
	off        float64
	r, g, b, a float64
}

// gradExact evaluates piecewise-linear color stops directly when a gradient
// has hard stops (equal-offset transitions) or very narrow bands that a
// 1024-entry LUT would shift or drop.
type gradExact struct {
	stops    []gradStopF
	unpremul bool
}

func (e *gradExact) toPremul(c gradStopF) premul {
	r, g, b, a := c.r, c.g, c.b, c.a
	if e.unpremul {
		r *= a
		g *= a
		b *= a
	}
	return premul{f8(r), f8(g), f8(b), f8(a)}
}

func (e *gradExact) sample(t float64) premul {
	s := e.stops
	n := len(s)
	if !(t > s[0].off) { // catches t <= s[0].off and NaN
		return e.toPremul(s[0])
	}
	if t >= s[n-1].off {
		return e.toPremul(s[n-1])
	}
	// Binary search preserving invariant s[lo].off < t <= s[hi].off.
	lo, hi := 0, n-1
	for hi-lo > 1 {
		mid := int(uint(lo+hi) >> 1)
		if s[mid].off < t {
			lo = mid
		} else {
			hi = mid
		}
	}
	a, b := s[lo], s[hi]
	if b.off <= a.off {
		return e.toPremul(a)
	}
	f := (t - a.off) / (b.off - a.off)
	return e.toPremul(gradStopF{
		r: a.r + (b.r-a.r)*f,
		g: a.g + (b.g-a.g)*f,
		b: a.b + (b.b-a.b)*f,
		a: a.a + (b.a-a.a)*f,
	})
}

// buildGrad builds either a fast 1024-entry LUT or (when hard stops or narrow
// intervals exist) an exact O(log N) binary-search stop evaluator.
func buildGrad(g *Gradient) (lut *gradLUT, exact *gradExact, ok bool) {
	stops := normalizeStops(g.Stops)
	if len(stops) == 0 {
		return nil, nil, false
	}
	cols := make([]gradStopF, len(stops))
	for i, s := range stops {
		var c color.NRGBA
		switch v := s.Color.(type) {
		case nil:
			c = color.NRGBA{0, 0, 0, 255}
		case Solid:
			c = color.NRGBA(v)
		default:
			c = color.NRGBAModel.Convert(v).(color.NRGBA)
		}
		a := float64(c.A) / 255
		if g.InterpolateUnpremultiplied {
			cols[i] = gradStopF{s.Offset, float64(c.R) / 255, float64(c.G) / 255, float64(c.B) / 255, a}
		} else {
			cols[i] = gradStopF{s.Offset, float64(c.R) / 255 * a, float64(c.G) / 255 * a, float64(c.B) / 255 * a, a}
		}
	}
	const minLUTSpan = 4.0 / lutSize
	for i := 0; i < len(cols)-1; i++ {
		a, b := cols[i], cols[i+1]
		if b.off-a.off < minLUTSpan && (a.r != b.r || a.g != b.g || a.b != b.b || a.a != b.a) {
			return nil, &gradExact{stops: cols, unpremul: g.InterpolateUnpremultiplied}, true
		}
	}
	lut = new(gradLUT)
	j := 0
	for i := 0; i < lutSize; i++ {
		t := float64(i) / (lutSize - 1)
		for j < len(stops)-1 && stops[j+1].Offset < t {
			j++
		}
		var c gradStopF
		switch {
		case t <= stops[0].Offset:
			c = cols[0]
		case j >= len(stops)-1:
			c = cols[len(cols)-1]
		default:
			o0, o1 := stops[j].Offset, stops[j+1].Offset
			f := 0.0
			if o1 > o0 {
				f = (t - o0) / (o1 - o0)
			}
			a, b := cols[j], cols[j+1]
			c = gradStopF{r: a.r + (b.r-a.r)*f, g: a.g + (b.g-a.g)*f, b: a.b + (b.b-a.b)*f, a: a.a + (b.a-a.a)*f}
		}
		if g.InterpolateUnpremultiplied {
			c.r *= c.a
			c.g *= c.a
			c.b *= c.a
		}
		lut[i] = premul{f8(c.r), f8(c.g), f8(c.b), f8(c.a)}
	}
	return lut, nil, true
}

func f8(v float64) uint8 {
	v = v*255 + 0.5
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

// normalizeStops clamps offsets to [0,1], makes them monotonic, and keeps
// insertion order for equal offsets (stable sort, then running max).
func normalizeStops(in []GradientStop) []GradientStop {
	if len(in) == 0 {
		return nil
	}
	out := make([]GradientStop, 0, len(in))
	for _, s := range in {
		o := s.Offset
		if math.IsNaN(o) {
			continue
		}
		o = math.Max(0, math.Min(1, o))
		out = append(out, GradientStop{o, s.Color})
	}
	// SVG/CSS: offsets less than a previous one are raised to it.
	for i := 1; i < len(out); i++ {
		if out[i].Offset < out[i-1].Offset {
			out[i].Offset = out[i-1].Offset
		}
	}
	return out
}

// spreadT maps t into [0,1] per spread.
func spreadT(t float64, s Spread) float64 {
	switch s {
	case SpreadRepeat:
		t -= math.Floor(t)
	case SpreadReflect:
		t = math.Mod(math.Abs(t), 2)
		if t > 1 {
			t = 2 - t
		}
	default:
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
	}
	return t
}

func lutIndex(t float64) int {
	i := int(t*(lutSize-1) + 0.5)
	if i < 0 {
		return 0
	}
	if i >= lutSize {
		return lutSize - 1
	}
	return i
}

// inverse device→gradient-space matrix
func gradInverse(ctm, gt geom.Matrix) (geom.Matrix, bool) {
	return ctm.Mul(matOrIdentity(gt)).Invert()
}

type linearShader struct {
	lut            *gradLUT
	exact          *gradExact
	inv            geom.Matrix
	x0, y0, dx, dy float64 // gradient vector scaled by 1/|d|²
	spread         Spread
}

func (g *LinearGradient) shader(ctm geom.Matrix) (premul, shader, bool) {
	lut, exact, ok := buildGrad(&g.Gradient)
	if !ok {
		return premul{}, nil, false
	}
	dx, dy := g.X1-g.X0, g.Y1-g.Y0
	l2 := dx*dx + dy*dy
	if !(l2 > 0) || !finite(l2) {
		return premul{}, nil, false // canvas: degenerate gradient paints nothing
	}
	inv, ok := gradInverse(ctm, g.Transform)
	if !ok {
		return premul{}, nil, false
	}
	return premul{}, &linearShader{lut: lut, exact: exact, inv: inv, x0: g.X0, y0: g.Y0, dx: dx / l2, dy: dy / l2, spread: g.Spread}, false
}

func (s *linearShader) shade(x, y, n int, dst []uint8) {
	px, py := float64(x)+0.5, float64(y)+0.5
	u := s.inv.A*px + s.inv.C*py + s.inv.E
	v := s.inv.B*px + s.inv.D*py + s.inv.F
	t := (u-s.x0)*s.dx + (v-s.y0)*s.dy
	dt := s.inv.A*s.dx + s.inv.B*s.dy
	if s.exact != nil {
		for i := 0; i < n; i++ {
			c := s.exact.sample(spreadT(t, s.spread))
			dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = c[0], c[1], c[2], c[3]
			t += dt
		}
		return
	}
	if s.spread == SpreadPad {
		const k = lutSize - 1
		t, dt = t*k+0.5, dt*k
		for i := 0; i < n; i++ {
			idx := 0
			if t >= lutSize-1 {
				idx = lutSize - 1
			} else if t > 0 {
				idx = int(t)
			}
			c := s.lut[idx]
			d := dst[4*i : 4*i+4 : 4*i+4]
			d[0], d[1], d[2], d[3] = c[0], c[1], c[2], c[3]
			t += dt
		}
		return
	}
	for i := 0; i < n; i++ {
		c := s.lut[lutIndex(spreadT(t, s.spread))]
		dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = c[0], c[1], c[2], c[3]
		t += dt
	}
}

type radialShader struct {
	lut                  *gradLUT
	exact                *gradExact
	inv                  geom.Matrix
	x0, y0, r0, cdx, cdy float64
	dr, a                float64
	spread               Spread
}

func (g *RadialGradient) shader(ctm geom.Matrix) (premul, shader, bool) {
	if g.R0 < 0 || g.R1 < 0 || !finite(g.R0) || !finite(g.R1) {
		return premul{}, nil, false
	}
	if g.X0 == g.X1 && g.Y0 == g.Y1 && g.R0 == g.R1 {
		return premul{}, nil, false
	}
	lut, exact, ok := buildGrad(&g.Gradient)
	if !ok {
		return premul{}, nil, false
	}
	inv, ok := gradInverse(ctm, g.Transform)
	if !ok {
		return premul{}, nil, false
	}
	cdx, cdy := g.X1-g.X0, g.Y1-g.Y0
	dr := g.R1 - g.R0
	return premul{}, &radialShader{lut: lut, exact: exact, inv: inv, x0: g.X0, y0: g.Y0, r0: g.R0, cdx: cdx, cdy: cdy, dr: dr,
		a: cdx*cdx + cdy*cdy - dr*dr, spread: g.Spread}, false
}

func (s *radialShader) shade(x, y, n int, dst []uint8) {
	py := float64(y) + 0.5
	for i := 0; i < n; i++ {
		px := float64(x+i) + 0.5
		u := s.inv.A*px + s.inv.C*py + s.inv.E - s.x0
		v := s.inv.B*px + s.inv.D*py + s.inv.F - s.y0
		// Solve |p - c(ω)| = r(ω) with r(ω) = r0 + ω dr ≥ 0, maximize ω.
		b := u*s.cdx + v*s.cdy + s.r0*s.dr
		c := u*u + v*v - s.r0*s.r0
		w := math.NaN()
		if math.Abs(s.a) < 1e-9*(math.Abs(b)+1) {
			if b != 0 {
				w = c / (2 * b)
				if s.r0+w*s.dr < 0 {
					w = math.NaN()
				}
			}
		} else {
			disc := b*b - s.a*c
			if disc >= 0 {
				sq := math.Sqrt(disc)
				w1 := (b + sq) / s.a
				w2 := (b - sq) / s.a
				if w1 < w2 {
					w1, w2 = w2, w1
				}
				if s.r0+w1*s.dr >= 0 {
					w = w1
				} else if s.r0+w2*s.dr >= 0 {
					w = w2
				}
			}
		}
		if math.IsNaN(w) {
			dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = 0, 0, 0, 0
			continue
		}
		var c8 premul
		if s.exact != nil {
			c8 = s.exact.sample(spreadT(w, s.spread))
		} else {
			c8 = s.lut[lutIndex(spreadT(w, s.spread))]
		}
		dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = c8[0], c8[1], c8[2], c8[3]
	}
}

type conicShader struct {
	lut    *gradLUT
	exact  *gradExact
	inv    geom.Matrix
	cx, cy float64
	angle  float64
	spread Spread
}

func (g *ConicGradient) shader(ctm geom.Matrix) (premul, shader, bool) {
	lut, exact, ok := buildGrad(&g.Gradient)
	if !ok {
		return premul{}, nil, false
	}
	inv, ok := gradInverse(ctm, g.Transform)
	if !ok || !finite(g.Angle) {
		return premul{}, nil, false
	}
	return premul{}, &conicShader{lut: lut, exact: exact, inv: inv, cx: g.CX, cy: g.CY, angle: g.Angle, spread: g.Spread}, false
}

func (s *conicShader) shade(x, y, n int, dst []uint8) {
	py := float64(y) + 0.5
	for i := 0; i < n; i++ {
		px := float64(x+i) + 0.5
		u := s.inv.A*px + s.inv.C*py + s.inv.E - s.cx
		v := s.inv.B*px + s.inv.D*py + s.inv.F - s.cy
		a := math.Atan2(v, u) - s.angle
		t := a / twoPi
		t -= math.Floor(t)
		if s.spread != SpreadPad {
			t = spreadT(t, s.spread)
		}
		var c premul
		if s.exact != nil {
			c = s.exact.sample(t)
		} else {
			c = s.lut[lutIndex(t)]
		}
		dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = c[0], c[1], c[2], c[3]
	}
}

// ---- pattern shader ----

type patternShader struct {
	img            *image.RGBA
	rx0, ry0       int // sampling rect (image coords)
	w, h           int
	inv            geom.Matrix
	repeatX        bool
	repeatY        bool
	filter         Filter
	clamp          bool
	windowed       bool    // img covers only part of the sampling rect (Pattern.windowed)
	scaleX, scaleY float64 // device→image scale (for bicubic/nearest choice)
}

func (p *Pattern) shader(ctm geom.Matrix) shader {
	if p.Image == nil {
		return nil
	}
	img := ToRGBA(p.Image)
	r := img.Bounds()
	if p.windowed {
		r = p.Rect
	} else if !p.Rect.Empty() {
		// Rect is in the original image's coordinates; ToRGBA keeps bounds.
		r = p.Rect.Intersect(r)
	}
	if r.Empty() {
		return nil
	}
	inv, ok := ctm.Mul(matOrIdentity(p.Transform)).Invert()
	if !ok {
		return nil
	}
	return &patternShader{
		img: img, rx0: r.Min.X, ry0: r.Min.Y, w: r.Dx(), h: r.Dy(), inv: inv,
		repeatX: p.Repeat == Repeat || p.Repeat == RepeatX,
		repeatY: p.Repeat == Repeat || p.Repeat == RepeatY,
		filter:  p.Filter, clamp: p.clampEdges, windowed: p.windowed,
	}
}

// texel fetches pixel (ix, iy) in sampling-rect coordinates with wrapping /
// clamping; ok=false means transparent.
func (s *patternShader) texel(ix, iy int) (uint32, uint32, uint32, uint32) {
	if s.repeatX {
		ix %= s.w
		if ix < 0 {
			ix += s.w
		}
	} else if ix < 0 || ix >= s.w {
		if !s.clamp {
			return 0, 0, 0, 0
		}
		if ix < 0 {
			ix = 0
		} else {
			ix = s.w - 1
		}
	}
	if s.repeatY {
		iy %= s.h
		if iy < 0 {
			iy += s.h
		}
	} else if iy < 0 || iy >= s.h {
		if !s.clamp {
			return 0, 0, 0, 0
		}
		if iy < 0 {
			iy = 0
		} else {
			iy = s.h - 1
		}
	}
	if s.windowed {
		ir := s.img.Rect
		ix = min(max(ix+s.rx0, ir.Min.X), ir.Max.X-1) - s.rx0
		iy = min(max(iy+s.ry0, ir.Min.Y), ir.Max.Y-1) - s.ry0
	}
	o := (iy+s.ry0-s.img.Rect.Min.Y)*s.img.Stride + (ix+s.rx0-s.img.Rect.Min.X)*4
	px := s.img.Pix[o : o+4 : o+4]
	return uint32(px[0]), uint32(px[1]), uint32(px[2]), uint32(px[3])
}

func (s *patternShader) shade(x, y, n int, dst []uint8) {
	px, py := float64(x)+0.5, float64(y)+0.5
	u := s.inv.A*px + s.inv.C*py + s.inv.E - float64(s.rx0)
	v := s.inv.B*px + s.inv.D*py + s.inv.F - float64(s.ry0)
	du, dv := s.inv.A, s.inv.B
	const lim = 1 << 30
	if dv == 0 && s.filter == FilterBilinear && s.bilinearRow(u, v, du, n, dst) {
		return
	}
	for i := 0; i < n; i++ {
		if !(u > -lim && u < lim && v > -lim && v < lim) {
			dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = 0, 0, 0, 0
			u += du
			v += dv
			continue
		}
		var r, g, b, a uint32
		switch s.filter {
		case FilterNearest:
			r, g, b, a = s.texel(int(math.Floor(u)), int(math.Floor(v)))
		case FilterBicubic:
			r, g, b, a = s.bicubic(u, v)
		default:
			r, g, b, a = s.bilinear(u, v)
		}
		dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = uint8(r), uint8(g), uint8(b), uint8(a)
		u += du
		v += dv
	}
}

func (s *patternShader) bilinear(u, v float64) (uint32, uint32, uint32, uint32) {
	u -= 0.5
	v -= 0.5
	fu, fv := math.Floor(u), math.Floor(v)
	ix, iy := int(fu), int(fv)
	wx := uint32((u - fu) * 256)
	wy := uint32((v - fv) * 256)
	var r00, g00, b00, a00, r10, g10, b10, a10, r01, g01, b01, a01, r11, g11, b11, a11 uint32
	if px, py, ir := ix+s.rx0, iy+s.ry0, s.img.Rect; ix >= 0 && iy >= 0 && ix+1 < s.w && iy+1 < s.h &&
		px >= ir.Min.X && py >= ir.Min.Y && px+1 < ir.Max.X && py+1 < ir.Max.Y {
		// all four taps inside: no wrapping or clamping (same values as texel)
		o := (py-ir.Min.Y)*s.img.Stride + (px-ir.Min.X)*4
		t0 := s.img.Pix[o : o+8 : o+8]
		o += s.img.Stride
		t1 := s.img.Pix[o : o+8 : o+8]
		r00, g00, b00, a00 = uint32(t0[0]), uint32(t0[1]), uint32(t0[2]), uint32(t0[3])
		r10, g10, b10, a10 = uint32(t0[4]), uint32(t0[5]), uint32(t0[6]), uint32(t0[7])
		r01, g01, b01, a01 = uint32(t1[0]), uint32(t1[1]), uint32(t1[2]), uint32(t1[3])
		r11, g11, b11, a11 = uint32(t1[4]), uint32(t1[5]), uint32(t1[6]), uint32(t1[7])
	} else {
		r00, g00, b00, a00 = s.texel(ix, iy)
		r10, g10, b10, a10 = s.texel(ix+1, iy)
		r01, g01, b01, a01 = s.texel(ix, iy+1)
		r11, g11, b11, a11 = s.texel(ix+1, iy+1)
	}
	w00 := (256 - wx) * (256 - wy)
	w10 := wx * (256 - wy)
	w01 := (256 - wx) * wy
	w11 := wx * wy
	r := (r00*w00 + r10*w10 + r01*w01 + r11*w11 + 32768) >> 16
	g := (g00*w00 + g10*w10 + g01*w01 + g11*w11 + 32768) >> 16
	b := (b00*w00 + b10*w10 + b01*w01 + b11*w11 + 32768) >> 16
	a := (a00*w00 + a10*w10 + a01*w01 + a11*w11 + 32768) >> 16
	return r, g, b, a
}

// bilinearRow is shade for a row of an axis-aligned bilinear pattern (v
// constant along the row) whose two source rows are inside the image: the
// row's vertical taps and weight are computed once and the pixels with all
// four taps inside use them directly. The arithmetic is that of bilinear
// (the vertical interpolation is factored out of the same integer sums).
// It reports false when the row does not qualify.
func (s *patternShader) bilinearRow(u, v, du float64, n int, dst []uint8) bool {
	const lim = 1 << 30
	if !(v > -lim && v < lim) {
		return false
	}
	vv := v - 0.5
	fv := math.Floor(vv)
	iy := int(fv)
	ir := s.img.Rect
	py := iy + s.ry0
	if iy < 0 || iy+1 >= s.h || py < ir.Min.Y || py+1 >= ir.Max.Y {
		return false
	}
	wy := uint32((vv - fv) * 256)
	wy0 := 256 - wy
	o0 := (py - ir.Min.Y) * s.img.Stride
	row0 := s.img.Pix[o0 : o0+4*ir.Dx()]
	row1 := s.img.Pix[o0+s.img.Stride : o0+s.img.Stride+4*ir.Dx()]
	// columns [xlo, xhi) of the sampling rect have both taps in the image
	xlo := max(0, ir.Min.X-s.rx0)
	xhi := min(s.w, ir.Max.X-s.rx0)
	lastIx := math.MinInt
	var c0r, c0g, c0b, c0a, c1r, c1g, c1b, c1a uint32
	for i := 0; i < n; i++ {
		d := dst[4*i : 4*i+4 : 4*i+4]
		if !(u > -lim && u < lim) {
			d[0], d[1], d[2], d[3] = 0, 0, 0, 0
			u += du
			continue
		}
		uu := u - 0.5
		fu := math.Floor(uu)
		ix := int(fu)
		if ix < xlo || ix+1 >= xhi {
			r, g, b, a := s.bilinear(u, v)
			d[0], d[1], d[2], d[3] = uint8(r), uint8(g), uint8(b), uint8(a)
			u += du
			continue
		}
		wx := uint32((uu - fu) * 256)
		if ix != lastIx {
			// vertical interpolation of columns ix and ix+1
			o := (ix + s.rx0 - ir.Min.X) * 4
			t0 := row0[o : o+8 : o+8]
			t1 := row1[o : o+8 : o+8]
			c0r = uint32(t0[0])*wy0 + uint32(t1[0])*wy
			c0g = uint32(t0[1])*wy0 + uint32(t1[1])*wy
			c0b = uint32(t0[2])*wy0 + uint32(t1[2])*wy
			c0a = uint32(t0[3])*wy0 + uint32(t1[3])*wy
			c1r = uint32(t0[4])*wy0 + uint32(t1[4])*wy
			c1g = uint32(t0[5])*wy0 + uint32(t1[5])*wy
			c1b = uint32(t0[6])*wy0 + uint32(t1[6])*wy
			c1a = uint32(t0[7])*wy0 + uint32(t1[7])*wy
			lastIx = ix
		}
		wx0 := 256 - wx
		d[0] = uint8((c0r*wx0 + c1r*wx + 32768) >> 16)
		d[1] = uint8((c0g*wx0 + c1g*wx + 32768) >> 16)
		d[2] = uint8((c0b*wx0 + c1b*wx + 32768) >> 16)
		d[3] = uint8((c0a*wx0 + c1a*wx + 32768) >> 16)
		u += du
	}
	return true
}

// cubic weights (Catmull-Rom, B=0 C=0.5)
func cubicW(t float64) [4]float64 {
	t2, t3 := t*t, t*t*t
	return [4]float64{
		-0.5*t3 + t2 - 0.5*t,
		1.5*t3 - 2.5*t2 + 1,
		-1.5*t3 + 2*t2 + 0.5*t,
		0.5*t3 - 0.5*t2,
	}
}

func (s *patternShader) bicubic(u, v float64) (uint32, uint32, uint32, uint32) {
	u -= 0.5
	v -= 0.5
	fu, fv := math.Floor(u), math.Floor(v)
	ix, iy := int(fu), int(fv)
	wx := cubicW(u - fu)
	wy := cubicW(v - fv)
	var acc [4]float64
	for j := 0; j < 4; j++ {
		var row [4]float64
		for i := 0; i < 4; i++ {
			r, g, b, a := s.texel(ix-1+i, iy-1+j)
			row[0] += wx[i] * float64(r)
			row[1] += wx[i] * float64(g)
			row[2] += wx[i] * float64(b)
			row[3] += wx[i] * float64(a)
		}
		for k := 0; k < 4; k++ {
			acc[k] += wy[j] * row[k]
		}
	}
	a := clamp255(acc[3])
	r := math.Min(clamp255(acc[0]), a)
	g := math.Min(clamp255(acc[1]), a)
	b := math.Min(clamp255(acc[2]), a)
	return uint32(r + 0.5), uint32(g + 0.5), uint32(b + 0.5), uint32(a + 0.5)
}

func clamp255(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

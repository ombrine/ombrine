package css

import (
	"math"
	"strconv"
	"strings"
)

// Color is a computed sRGB color (non-premultiplied, 8 bits per channel).
// When Current is true the value is the keyword currentcolor; after style
// computation R,G,B,A hold the element's resolved color.
//
// Colors written with a CSS Color 4/5 syntax whose computed value keeps its
// color space (lab(), lch(), oklab(), oklch(), color(), color-mix() and
// relative colors) additionally carry that space and its components in an
// unexported field, used only by String(); R,G,B,A are always the
// gamut-clipped sRGB equivalent. Such a color compares unequal (==) to the
// rgb() color with the same channels, as their computed values differ.
type Color struct {
	R, G, B, A uint8
	Current    bool
	ext        colorExt
}

// Common colors.
var (
	Transparent  = Color{}
	Black        = Color{R: 0, G: 0, B: 0, A: 255}
	White        = Color{R: 255, G: 255, B: 255, A: 255}
	CurrentColor = Color{Current: true}
)

// RGB returns an opaque color.
func RGB(r, g, b uint8) Color { return Color{R: r, G: g, B: b, A: 255} }

// RGBA implements image/color.Color (premultiplied 16-bit channels).
func (c Color) RGBA() (r, g, b, a uint32) {
	a = uint32(c.A)
	a |= a << 8
	r = uint32(c.R)
	r |= r << 8
	r = r * a / 0xffff
	g = uint32(c.G)
	g |= g << 8
	g = g * a / 0xffff
	b = uint32(c.B)
	b |= b << 8
	b = b * a / 0xffff
	return
}

// IsTransparent reports whether alpha is zero.
func (c Color) IsTransparent() bool { return c.A == 0 }

// Opacity returns alpha in [0,1].
func (c Color) Opacity() float64 { return float64(c.A) / 255 }

// IsLegacy reports whether the color serializes as rgb()/rgba() (sRGB
// colors written as names, hex, rgb(), hsl(), hwb()). It is false for
// colors that keep a CSS Color 4 color space (lab(), oklch(), color(),
// color-mix() results, relative colors), whose String() uses that space.
func (c Color) IsLegacy() bool { return c.ext.space == csLegacy }

// Legacy returns c without its color-space information: the same R,G,B,A,
// serialized as rgb()/rgba().
func (c Color) Legacy() Color {
	c.ext = colorExt{}
	return c
}

// String serializes the computed color per CSSOM: rgb()/rgba() for legacy
// sRGB colors, otherwise in the color's own space (e.g. "lab(50 40 30)",
// "oklch(0.7 0.15 200 / 0.5)", "color(srgb 0.5 0 0.5)").
func (c Color) String() string {
	if c.ext.space != csLegacy {
		return c.ext.String()
	}
	if c.A == 255 {
		return "rgb(" + strconv.Itoa(int(c.R)) + ", " + strconv.Itoa(int(c.G)) + ", " + strconv.Itoa(int(c.B)) + ")"
	}
	return "rgba(" + strconv.Itoa(int(c.R)) + ", " + strconv.Itoa(int(c.G)) + ", " + strconv.Itoa(int(c.B)) + ", " + formatAlpha(c.A) + ")"
}

func formatAlpha(a uint8) string {
	// shortest of 2 decimals that maps back to the same byte, else 3 decimals
	v := float64(a) / 255
	r2 := math.Round(v*100) / 100
	if uint8(math.Round(r2*255)) == a {
		return FormatNumber(r2)
	}
	return FormatNumber(math.Round(v*1000) / 1000)
}

// ---------------------------------------------------------------------------
// color spaces

type colorSpace uint8

const (
	csLegacy colorSpace = iota // sRGB, serialized as rgb()/rgba()
	csSRGB
	csSRGBLinear
	csDisplayP3
	csDisplayP3Linear
	csA98
	csProPhoto
	csRec2020
	csRec2100PQ     // CSS Color HDR
	csRec2100HLG    // CSS Color HDR
	csRec2100Linear // CSS Color HDR
	csXYZD50
	csXYZD65
	csLab
	csLCH
	csOklab
	csOklch
	csHSL // interpolation only (s, l in 0..1)
	csHWB // interpolation only (w, b in 0..1)
	numColorSpaces
)

var colorSpaceNames = [numColorSpaces]string{"", "srgb", "srgb-linear", "display-p3", "display-p3-linear", "a98-rgb",
	"prophoto-rgb", "rec2020", "rec2100-pq", "rec2100-hlg", "rec2100-linear", "xyz-d50", "xyz-d65", "lab", "lch", "oklab", "oklch", "hsl", "hwb"}

func colorSpaceByName(n string) (colorSpace, bool) {
	if n == "xyz" {
		return csXYZD65, true
	}
	for i := csSRGB; i < numColorSpaces; i++ {
		if colorSpaceNames[i] == n {
			return i, true
		}
	}
	return 0, false
}

// predefined reports whether s is a color() space.
func (s colorSpace) predefined() bool { return s >= csSRGB && s <= csXYZD65 }

func (s colorSpace) hueIndex() int {
	switch s {
	case csHSL, csHWB:
		return 0
	case csLCH, csOklch:
		return 2
	}
	return -1
}

// analogous component categories (CSS Color 4 §12.2 "missing components").
const (
	anNone uint8 = iota
	anRed
	anGreen
	anBlue
	anLightness
	anColorfulness
	anHue
	anOpA
	anOpB
)

func analogOf(s colorSpace, i int) uint8 {
	switch {
	case s == csLegacy || s.predefined():
		return anRed + uint8(i)
	case s == csLab || s == csOklab:
		return [3]uint8{anLightness, anOpA, anOpB}[i]
	case s == csLCH || s == csOklch:
		return [3]uint8{anLightness, anColorfulness, anHue}[i]
	case s == csHSL:
		return [3]uint8{anHue, anColorfulness, anLightness}[i]
	case s == csHWB:
		return [3]uint8{anHue, anNone, anNone}[i]
	}
	return anNone
}

// colorExt is the color-space part of a computed Color. The zero value
// means a legacy sRGB color.
type colorExt struct {
	space colorSpace
	none  uint8 // bit i: component i is none; bit 3: alpha is none
	// dep (non-zero) indexes colorDeps: the color depends on currentcolor
	// (color-mix(), relative color, light-dark() or contrast-color() with
	// currentcolor inside), so its computed value keeps that form: it is
	// re-resolved against each inheriting element's color.
	dep uint16
	c     [3]float32
	alpha float32
}

func (e colorExt) String() string {
	var b strings.Builder
	switch e.space {
	case csHSL, csHWB:
		return e.hslString()
	case csLab, csLCH, csOklab, csOklch:
		b.WriteString(colorSpaceNames[e.space])
		b.WriteByte('(')
	default:
		b.WriteString("color(")
		b.WriteString(colorSpaceNames[e.space])
		b.WriteByte(' ')
	}
	for i := 0; i < 3; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		if e.none&(1<<i) != 0 {
			b.WriteString("none")
		} else {
			b.WriteString(formatColorNum(float64(e.c[i])))
		}
	}
	if e.none&8 != 0 {
		b.WriteString(" / none")
	} else if e.alpha != 1 {
		b.WriteString(" / ")
		b.WriteString(formatColorNum(float64(e.alpha)))
	}
	b.WriteByte(')')
	return b.String()
}

// hslString serializes an hsl()/hwb() color with missing components in
// the modern syntax (CSS Color 4 §16.2.2): hue as a number of degrees, the
// other components as percentages.
func (e colorExt) hslString() string {
	var b strings.Builder
	b.WriteString(colorSpaceNames[e.space])
	b.WriteByte('(')
	for i := 0; i < 3; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		switch {
		case e.none&(1<<i) != 0:
			b.WriteString("none")
		case i == 0:
			b.WriteString(formatColorNum(float64(e.c[0])))
		default:
			b.WriteString(formatColorNum(float64(e.c[i]) * 100))
			b.WriteByte('%')
		}
	}
	if e.none&8 != 0 {
		b.WriteString(" / none")
	} else if e.alpha != 1 {
		b.WriteString(" / ")
		b.WriteString(formatColorNum(float64(e.alpha)))
	}
	b.WriteByte(')')
	return b.String()
}

// formatColorNum formats a color component like Chromium: 6 significant
// digits; fixed notation with trailing zeros removed, or exponential
// notation ("1.23457e+6", "1.00000e-7") outside 1e-7..1e6.
func formatColorNum(v float64) string {
	if v == 0 || math.IsNaN(v) {
		return "0"
	}
	if math.IsInf(v, 0) || math.Abs(v) >= math.MaxFloat32 {
		// unbounded components (lch/oklch chroma) keep an infinite value
		// (stored as ±MaxFloat32)
		if v > 0 {
			return "calc(infinity)"
		}
		return "calc(-infinity)"
	}
	s := strconv.FormatFloat(v, 'e', 5, 64)
	i := strings.IndexByte(s, 'e')
	exp, _ := strconv.Atoi(s[i+1:])
	if exp < -6 || exp >= 6 {
		sign := "-"
		if exp >= 0 {
			sign = "+"
		} else {
			exp = -exp
		}
		return s[:i] + "e" + sign + strconv.Itoa(exp)
	}
	s = strconv.FormatFloat(v, 'f', 5-exp, 64)
	if strings.IndexByte(s, '.') >= 0 {
		s = strings.TrimRight(s, "0")
		s = strings.TrimSuffix(s, ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

// rgbaF is a float sRGB color (channels nominally 0..1).
type rgbaF struct{ r, g, b, a float64 }

func (f rgbaF) toColor() Color {
	cl := func(x float64) uint8 {
		if math.IsNaN(x) {
			x = 0
		}
		x = math.Round(x * 255)
		if x < 0 {
			return 0
		}
		if x > 255 {
			return 255
		}
		return uint8(x)
	}
	return Color{R: cl(f.r), G: cl(f.g), B: cl(f.b), A: cl(f.a)}
}

func (c Color) toF() rgbaF {
	return rgbaF{float64(c.R) / 255, float64(c.G) / 255, float64(c.B) / 255, float64(c.A) / 255}
}

// cval is a color in some color space with float components; NaN marks a
// missing (none) component or alpha. leg marks a legacy color (named, hex,
// rgb(), hsl(), hwb(): sp is csSRGB, csHSL or csHWB), which computes to an
// rgb()/rgba() value but keeps its space and missing components for
// color-mix() interpolation.
type cval struct {
	sp  colorSpace
	leg bool
	c   [3]float64
	a   float64
}

func legacyV(f rgbaF) cval { return cval{sp: csSRGB, leg: true, c: [3]float64{f.r, f.g, f.b}, a: f.a} }

var transparentV = legacyV(rgbaF{})

func hexV(v uint32) cval {
	return legacyV(rgbaF{float64(v>>16&0xff) / 255, float64(v>>8&0xff) / 255, float64(v&0xff) / 255, 1})
}

// colorV returns the float color of a computed Color.
func colorV(c Color) cval {
	if c.ext.space == csLegacy || c.ext.space >= numColorSpaces {
		return legacyV(c.toF())
	}
	v := cval{sp: c.ext.space, a: float64(c.ext.alpha)}
	for i := range v.c {
		v.c[i] = float64(c.ext.c[i])
		if c.ext.none&(1<<i) != 0 {
			v.c[i] = math.NaN()
		}
	}
	if c.ext.none&8 != 0 {
		v.a = math.NaN()
	}
	return v
}

func nanTo0f(x float64) float64 {
	if math.IsNaN(x) {
		return 0
	}
	return x
}

func (v cval) coords() [3]float64 {
	return [3]float64{nanTo0f(v.c[0]), nanTo0f(v.c[1]), nanTo0f(v.c[2])}
}

// srgb returns the (unclamped) sRGB coordinates; none counts as zero.
func (v cval) srgb() rgbaF {
	c := convertCoords(v.sp, csSRGB, v.coords())
	return rgbaF{c[0], c[1], c[2], nanTo0f(v.a)}
}

func toF32(x float64) float32 {
	switch {
	case x > math.MaxFloat32:
		return math.MaxFloat32
	case x < -math.MaxFloat32:
		return -math.MaxFloat32
	}
	return float32(x)
}

func (v cval) hasMissing() bool {
	return math.IsNaN(v.c[0]) || math.IsNaN(v.c[1]) || math.IsNaN(v.c[2]) || math.IsNaN(v.a)
}

// toColor returns the computed Color: the sRGB channels used for painting
// (gamut-mapped per CSS Color 4 §13.2) plus, for colors that do not
// serialize as rgb()/rgba(), the space and components for serialization.
// Legacy colors with missing components keep their space (color(srgb),
// hsl() or hwb() forms); hsl/hwb results without missing components
// become srgb.
func (v cval) toColor() Color {
	missing := v.hasMissing()
	if v.leg && !missing {
		// legacy colors serialize as rgb(); hsl()/hwb() with saturation
		// above 100% can be out of gamut and are gamut mapped like any
		// other color
		return v.paintSRGB().toColor()
	}
	if (v.sp == csHSL || v.sp == csHWB) && !missing {
		v = convertColor(v, csSRGB)
	}
	col := v.paintSRGB().toColor()
	if v.sp != csLegacy && v.sp < numColorSpaces {
		e := colorExt{space: v.sp}
		for i := range v.c {
			if math.IsNaN(v.c[i]) {
				e.none |= 1 << i
			} else {
				e.c[i] = toF32(v.c[i])
			}
		}
		if math.IsNaN(v.a) {
			e.none |= 8
		} else {
			e.alpha = toF32(v.a)
		}
		col.ext = e
	}
	return col
}

// paintSRGB returns the sRGB color used to paint v: in-gamut colors are
// used as is (clipped), out-of-gamut colors are gamut-mapped by reducing
// OKLCh chroma (CSS Color 4 §13.2.2, binary search with deltaEOK).
func (v cval) paintSRGB() rgbaF {
	f := v.srgb()
	const eps = 1e-5
	in := func(f rgbaF) bool {
		return f.r >= -eps && f.r <= 1+eps && f.g >= -eps && f.g <= 1+eps && f.b >= -eps && f.b <= 1+eps
	}
	if in(f) || v.sp == csLegacy || math.IsNaN(f.r+f.g+f.b) || math.IsInf(f.r+f.g+f.b, 0) {
		return f
	}
	lch := convertCoords(v.sp, csOklch, v.coords())
	a := f.a
	// lightness at the ends (within the standardized OKLab ε of 1e-5)
	// maps to white or black
	if lch[0] >= 1-1e-5 {
		return rgbaF{1, 1, 1, a}
	}
	if lch[0] <= 1e-5 {
		return rgbaF{0, 0, 0, a}
	}
	clip := func(f rgbaF) rgbaF {
		return rgbaF{math.Max(0, math.Min(1, f.r)), math.Max(0, math.Min(1, f.g)), math.Max(0, math.Min(1, f.b)), f.a}
	}
	toSRGB := func(c [3]float64) rgbaF {
		x := convertCoords(csOklch, csSRGB, c)
		return rgbaF{x[0], x[1], x[2], a}
	}
	deltaEOK := func(f rgbaF, c [3]float64) float64 {
		p := convertCoords(csSRGB, csOklab, [3]float64{f.r, f.g, f.b})
		q := polarToRect(c)
		return math.Sqrt((p[0]-q[0])*(p[0]-q[0]) + (p[1]-q[1])*(p[1]-q[1]) + (p[2]-q[2])*(p[2]-q[2]))
	}
	const jnd = 0.02
	cur := lch
	clipped := clip(toSRGB(cur))
	if deltaEOK(clipped, cur) < jnd {
		return clipped
	}
	lo, hi := 0.0, lch[1]
	loIn := true
	for i := 0; hi-lo > 1e-7 && i < 64; i++ {
		cur[1] = (lo + hi) / 2
		x := toSRGB(cur)
		if loIn && in(x) {
			lo = cur[1]
			continue
		}
		clipped = clip(x)
		e := deltaEOK(clipped, cur)
		if e < jnd {
			// CSS Color 4 returns as soon as JND - E < ε; searching on
			// until the interval is tiny keeps nearby inputs (rounded
			// conversions of the same color) on the same result
			loIn = false
			lo = cur[1]
		} else {
			hi = cur[1]
		}
	}
	return clipped
}

// interpolateInSpace interpolates two colors already converted to space,
// with alpha premultiplication and missing-component handling.
func interpolateInSpace(space colorSpace, hueMethod string, a, b cval, t float64) cval {
	hueIdx := space.hueIndex()
	aa, ba := a.a, b.a
	out := cval{sp: space}
	switch {
	case math.IsNaN(aa) && math.IsNaN(ba):
		aa, ba = 1, 1
		out.a = math.NaN()
	case math.IsNaN(aa):
		aa = ba
	case math.IsNaN(ba):
		ba = aa
	}
	alpha := aa + (ba-aa)*t
	if !math.IsNaN(out.a) || !math.IsNaN(a.a) || !math.IsNaN(b.a) {
		out.a = alpha
	}
	for i := 0; i < 3; i++ {
		x, y := a.c[i], b.c[i]
		if math.IsNaN(x) && math.IsNaN(y) {
			out.c[i] = math.NaN()
			continue
		}
		if math.IsNaN(x) {
			x = y
		}
		if math.IsNaN(y) {
			y = x
		}
		if i == hueIdx {
			x, y = fixupHue(x, y, hueMethod)
			out.c[i] = normHue(x + (y-x)*t)
			continue
		}
		// premultiply
		px, py := x*aa, y*ba
		v := px + (py-px)*t
		if alpha != 0 {
			v /= alpha
		}
		out.c[i] = v
	}
	return out
}

func fixupHue(a, b float64, method string) (float64, float64) {
	a = math.Mod(a, 360)
	if a < 0 {
		a += 360
	}
	b = math.Mod(b, 360)
	if b < 0 {
		b += 360
	}
	d := b - a
	switch method {
	case "longer":
		if d > 0 && d < 180 {
			a += 360
		} else if d > -180 && d <= 0 {
			b += 360
		}
	case "increasing":
		if d < 0 {
			b += 360
		}
	case "decreasing":
		if d > 0 {
			a += 360
		}
	default: // shorter
		if d > 180 {
			a += 360
		} else if d < -180 {
			b += 360
		}
	}
	return a, b
}

// convertColor converts v to space `to` (CSS Color 4 §4.4 and §13.4):
// powerless hues of the result become missing (their chroma set to zero
// when within ε), and missing components carry forward into analogous
// components; when every component of the analogous set that remains
// (components without individual analogs) is missing, all components of
// the remaining set of the result are missing.
func convertColor(v cval, to colorSpace) cval {
	from := v.sp
	if from == csLegacy {
		from = csSRGB
	}
	if from == to {
		v.sp, v.leg = to, false
		return v
	}
	// powerless components of the origin are missing (§13 step 2), and
	// the colorfulness of a powerless hue is zeroed (§4.4.1)
	powerless(&v, from)
	out := cval{sp: to, a: v.a, c: convertCoords(from, to, v.coords())}
	if to == csHSL {
		// hsl(): saturation is meaningless at lightness 0 or 1 (ε 1e-5)
		if l := out.c[2]; math.Abs(l) <= 1e-5 || math.Abs(1-l) < 1e-5 {
			out.c[1] = 0
		}
	}
	powerless(&out, to)
	var fromMatched, toMatched [3]bool
	for i := 0; i < 3; i++ {
		k := analogOf(from, i)
		if k == anNone {
			continue
		}
		for j := 0; j < 3; j++ {
			if analogOf(to, j) == k {
				fromMatched[i], toMatched[j] = true, true
				if math.IsNaN(v.c[i]) {
					out.c[j] = math.NaN()
				}
			}
		}
	}
	rest, allMissing := 0, true
	for i := 0; i < 3; i++ {
		if !fromMatched[i] {
			rest++
			if !math.IsNaN(v.c[i]) {
				allMissing = false
			}
		}
	}
	if rest > 0 && allMissing {
		for j := 0; j < 3; j++ {
			if !toMatched[j] {
				out.c[j] = math.NaN()
			}
		}
	}
	return out
}

// powerless marks the powerless hue of v (space sp) as missing and then
// zeroes a colorfulness within ε (hsl saturation, lch/oklch chroma; hwb:
// whiteness + blackness within ε of 100% is normalized to 100%), per CSS
// Color 4 §4.4.1. A missing hue stays missing.
func powerless(v *cval, sp colorSpace) {
	switch sp {
	case csHSL:
		if s := v.c[1]; s <= 1e-5 {
			v.c[0] = math.NaN()
			if s > 0 {
				v.c[1] = 0
			}
		}
	case csHWB:
		w, b := v.c[1], v.c[2]
		if w+b >= 1-1e-5 {
			v.c[0] = math.NaN()
			if w+b < 1 {
				v.c[2] = 1 - w
			}
		}
	case csLCH, csOklch:
		eps := 0.0015
		if sp == csOklch {
			eps = 0.000004
		}
		if c := v.c[1]; c <= eps {
			v.c[2] = math.NaN()
			if c > 0 {
				v.c[1] = 0
			}
		}
	}
}

func isSRGBFamily(s colorSpace) bool {
	return s == csLegacy || s == csSRGB || s == csHSL || s == csHWB
}

// convertCoords converts coordinates (no missing components) between spaces.
func convertCoords(from, to colorSpace, c [3]float64) [3]float64 {
	if from == csLegacy {
		from = csSRGB
	}
	if to == csLegacy {
		to = csSRGB
	}
	if from == to {
		return c
	}
	switch {
	case from == csLCH && to == csLab, from == csOklch && to == csOklab:
		return polarToRect(c)
	case from == csLab && to == csLCH, from == csOklab && to == csOklch:
		return rectToPolar(c)
	case isSRGBFamily(from) && isSRGBFamily(to):
		return fromSRGBFamily(to, toSRGBFamily(from, c))
	}
	return fromXYZ65(to, toXYZ65(from, c))
}

func polarToRect(c [3]float64) [3]float64 {
	h := c[2] * math.Pi / 180
	return [3]float64{c[0], c[1] * math.Cos(h), c[1] * math.Sin(h)}
}

func rectToPolar(c [3]float64) [3]float64 {
	return [3]float64{c[0], math.Hypot(c[1], c[2]), hueDeg(math.Atan2(c[2], c[1]))}
}

func toSRGBFamily(from colorSpace, c [3]float64) [3]float64 {
	switch from {
	case csHSL:
		r, g, b := hslToRGB(c[0], c[1], c[2])
		return [3]float64{r, g, b}
	case csHWB:
		r, g, b := hwbToRGB(c[0], c[1], c[2])
		return [3]float64{r, g, b}
	}
	return c
}

func fromSRGBFamily(to colorSpace, c [3]float64) [3]float64 {
	switch to {
	case csHSL:
		h, s, l := rgbToHSL(c[0], c[1], c[2])
		return [3]float64{h, s, l}
	case csHWB:
		h, w, b := rgbToHWB(c[0], c[1], c[2])
		return [3]float64{h, w, b}
	}
	return c
}

func toXYZ65(from colorSpace, c [3]float64) [3]float64 {
	switch {
	case isSRGBFamily(from):
		rgb := toSRGBFamily(from, c)
		x, y, z := srgbToXYZ65(rgb[0], rgb[1], rgb[2])
		return [3]float64{x, y, z}
	case from.predefined():
		x, y, z := spaceToXYZ65(colorSpaceNames[from], c)
		return [3]float64{x, y, z}
	case from == csLab:
		return labToXYZ65(c)
	case from == csLCH:
		return labToXYZ65(polarToRect(c))
	case from == csOklab:
		return oklabToXYZ65(c)
	case from == csOklch:
		return oklabToXYZ65(polarToRect(c))
	}
	return c
}

func fromXYZ65(to colorSpace, v [3]float64) [3]float64 {
	switch {
	case isSRGBFamily(to):
		r, g, b := xyz65ToSRGB(v[0], v[1], v[2])
		return fromSRGBFamily(to, [3]float64{r, g, b})
	case to.predefined():
		return xyz65ToSpace(colorSpaceNames[to], v[0], v[1], v[2])
	case to == csLab:
		return xyz65ToLab(v)
	case to == csLCH:
		return rectToPolar(xyz65ToLab(v))
	case to == csOklab:
		return xyz65ToOklab(v)
	case to == csOklch:
		return rectToPolar(xyz65ToOklab(v))
	}
	return v
}

// ---------------------------------------------------------------------------
// color space math

func hslToRGB(h, s, l float64) (float64, float64, float64) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	f := func(n float64) float64 {
		k := math.Mod(n+h/30, 12)
		a := s * math.Min(l, 1-l)
		return l - a*math.Max(-1, math.Min(math.Min(k-3, 9-k), 1))
	}
	return f(0), f(8), f(4)
}

func rgbToHSL(r, g, b float64) (h, s, l float64) {
	mx := math.Max(r, math.Max(g, b))
	mn := math.Min(r, math.Min(g, b))
	l = (mx + mn) / 2
	d := mx - mn
	if d != 0 {
		if l == 0 || l == 1 {
			s = 0
		} else {
			s = (mx - l) / math.Min(l, 1-l)
		}
		switch mx {
		case r:
			h = (g-b)/d + 0
			if g < b {
				h += 6
			}
		case g:
			h = (b-r)/d + 2
		default:
			h = (r-g)/d + 4
		}
		h *= 60
	}
	// very out-of-gamut colors can produce a negative saturation: rotate
	// the hue by 180 and use a positive saturation (CSS Color 4 sample code)
	if s < 0 {
		h += 180
		s = -s
	}
	if h >= 360 {
		h -= 360
	}
	return
}

func hwbToRGB(h, w, bl float64) (float64, float64, float64) {
	if w+bl >= 1 {
		g := w / (w + bl)
		return g, g, g
	}
	r, g, b := hslToRGB(h, 1, 0.5)
	// x*(1-w-b) + w, arranged so a fully saturated channel gives exactly
	// 1-b (hwb(120 30% 50%) has green 0.5, not 0.49999...)
	f := func(x float64) float64 { return w*(1-x) + x*(1-bl) }
	return f(r), f(g), f(b)
}

// rgbToHue is the hue of an sRGB color in degrees (0 for grays), without
// the negative-saturation rotation of rgbToHSL.
func rgbToHue(r, g, b float64) float64 {
	mx := math.Max(r, math.Max(g, b))
	mn := math.Min(r, math.Min(g, b))
	d := mx - mn
	if d == 0 {
		return 0
	}
	var h float64
	switch mx {
	case r:
		h = (g - b) / d
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h *= 60
	if h >= 360 {
		h -= 360
	}
	return h
}

func rgbToHWB(r, g, b float64) (h, w, bl float64) {
	h = rgbToHue(r, g, b)
	w = math.Min(r, math.Min(g, b))
	bl = 1 - math.Max(r, math.Max(g, b))
	return
}

func srgbToLinear(c float64) float64 {
	a := math.Abs(c)
	if a <= 0.04045 {
		return c / 12.92
	}
	return math.Copysign(math.Pow((a+0.055)/1.055, 2.4), c)
}

func linearToSRGB(c float64) float64 {
	a := math.Abs(c)
	if a <= 0.0031308 {
		return c * 12.92
	}
	return math.Copysign(1.055*math.Pow(a, 1/2.4)-0.055, c)
}

type mat3 [3][3]float64

func (m mat3) mul(v [3]float64) [3]float64 {
	return [3]float64{
		m[0][0]*v[0] + m[0][1]*v[1] + m[0][2]*v[2],
		m[1][0]*v[0] + m[1][1]*v[1] + m[1][2]*v[2],
		m[2][0]*v[0] + m[2][1]*v[1] + m[2][2]*v[2],
	}
}

// bradford returns the Bradford chromatic adaptation matrix from white
// point src to dst (XYZ, Y = 1).
func bradford(src, dst [3]float64) mat3 {
	m := mat3{{0.8951, 0.2664, -0.1614}, {-0.7502, 1.7135, 0.0367}, {0.0389, -0.0685, 1.0296}}
	s, d := m.mul(src), m.mul(dst)
	scale := mat3{{d[0] / s[0], 0, 0}, {0, d[1] / s[1], 0}, {0, 0, d[2] / s[2]}}
	return m.inverse().mulM(scale.mulM(m))
}

func (m mat3) mulM(n mat3) mat3 {
	var r mat3
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			r[i][j] = m[i][0]*n[0][j] + m[i][1]*n[1][j] + m[i][2]*n[2][j]
		}
	}
	return r
}

func (m mat3) inverse() mat3 {
	a, b, c := m[0][0], m[0][1], m[0][2]
	d, e, f := m[1][0], m[1][1], m[1][2]
	g, h, i := m[2][0], m[2][1], m[2][2]
	A := e*i - f*h
	B := -(d*i - f*g)
	C := d*h - e*g
	det := a*A + b*B + c*C
	return mat3{
		{A / det, -(b*i - c*h) / det, (b*f - c*e) / det},
		{B / det, (a*i - c*g) / det, -(a*f - c*d) / det},
		{C / det, -(a*h - b*g) / det, (a*e - b*d) / det},
	}
}

// Conversion matrices of CSS Color 4 §18 "Sample code for color
// conversions" (rgb spaces to XYZ in their own white point, Bradford
// D65<->D50, CIE Lab with the D50 white, OKLab).
var (
	linSRGBToXYZ = mat3{
		{506752.0 / 1228815, 87881.0 / 245763, 12673.0 / 70218},
		{87098.0 / 409605, 175762.0 / 245763, 12673.0 / 175545},
		{7918.0 / 409605, 87881.0 / 737289, 1001167.0 / 1053270},
	}
	linP3ToXYZ = mat3{
		{608311.0 / 1250200, 189793.0 / 714400, 198249.0 / 1000160},
		{35783.0 / 156275, 247089.0 / 357200, 198249.0 / 2500400},
		{0, 32229.0 / 714400, 5220557.0 / 5000800},
	}
	linA98ToXYZ = mat3{
		{573536.0 / 994567, 263643.0 / 1420810, 187206.0 / 994567},
		{591459.0 / 1989134, 6239551.0 / 9945670, 374412.0 / 4972835},
		{53769.0 / 1989134, 351524.0 / 4972835, 4929758.0 / 4972835},
	}
	linRec2020ToXYZ = mat3{
		{63426534.0 / 99577255, 20160776.0 / 139408157, 47086771.0 / 278816314},
		{26158966.0 / 99577255, 472592308.0 / 697040785, 8267143.0 / 139408157},
		{0, 19567812.0 / 697040785, 295819943.0 / 278816314},
	}
	proPhotoD50 = mat3{
		{0.79776664490064230, 0.13518129740053308, 0.03134773412839220},
		{0.28807482881940130, 0.71183523424187300, 0.00008993693872564},
		{0, 0, 0.82510460251046020},
	}
	d65ToD50 = mat3{
		{1.0479297925449969, 0.022946870601609652, -0.05019226628920524},
		{0.02962780877005599, 0.9904344267538799, -0.017073799063418826},
		{-0.009243040646204504, 0.015055191490298152, 0.7518742814281371},
	}
	d50ToD65 = mat3{
		{0.955473421488075, -0.02309845494876471, 0.06325924320057072},
		{-0.0283697093338637, 1.0099953980813041, 0.021041441191917323},
		{0.012314014864481998, -0.020507649298898964, 1.330365926242124},
	}
	d50White = [3]float64{0.3457 / 0.3585, 1, (1 - 0.3457 - 0.3585) / 0.3585}

	// OKLab (CSS Color 4): XYZ-D65 -> LMS, and LMS^(1/3) -> OKLab.
	xyzToLMS = mat3{
		{0.8190224379967030, 0.3619062600528904, -0.1288737815209879},
		{0.0329836539323885, 0.9292868615863434, 0.0361446663506424},
		{0.0481771893596242, 0.2642395317527308, 0.6335478284694309},
	}
	lmsToOklab = mat3{
		{0.2104542683093140, 0.7936177747023054, -0.0040720430116193},
		{1.9779985324311684, -2.4285922420485799, 0.4505937096174110},
		{0.0259040424655478, 0.7827717124575296, -0.8086757549230774},
	}
	lmsToXYZ = mat3{
		{1.2268798758459243, -0.5578149944602171, 0.2813910456659647},
		{-0.0405757452148008, 1.1122868032803170, -0.0717110580655164},
		{-0.0763729366746601, -0.4214933324022432, 1.5869240198367816},
	}
	oklabToLMS = mat3{
		{1, 0.3963377773761749, 0.2158037573099136},
		{1, -0.1055613458156586, -0.0638541728258133},
		{1, -0.0894841775298119, -1.2914855480194092},
	}
)

type rgbSpace struct {
	toXYZ   mat3 // linear -> XYZ (D65 unless d50)
	fromXYZ mat3
	d50     bool
	toLin   func(float64) float64
	fromLin func(float64) float64
}

var rgbSpaces = map[string]*rgbSpace{}

func init() {
	ident := func(x float64) float64 { return x }
	gammaA98 := func(x float64) float64 { return math.Copysign(math.Pow(math.Abs(x), 563.0/256), x) }
	invA98 := func(x float64) float64 { return math.Copysign(math.Pow(math.Abs(x), 256.0/563), x) }
	proLin := func(x float64) float64 {
		a := math.Abs(x)
		if a <= 16.0/512 {
			return x / 16
		}
		return math.Copysign(math.Pow(a, 1.8), x)
	}
	proGam := func(x float64) float64 {
		a := math.Abs(x)
		if a >= 1.0/512 {
			return math.Copysign(math.Pow(a, 1/1.8), x)
		}
		return 16 * x
	}
	// rec2020 uses the BT.1886 reference EOTF (pure gamma 2.4, extended
	// to negative values), as CSS Color 4 specifies
	r2020Lin := func(x float64) float64 { return math.Copysign(math.Pow(math.Abs(x), 2.4), x) }
	r2020Gam := func(x float64) float64 { return math.Copysign(math.Pow(math.Abs(x), 1/2.4), x) }
	add := func(name string, m mat3, d50 bool, toLin, fromLin func(float64) float64) {
		rgbSpaces[name] = &rgbSpace{toXYZ: m, fromXYZ: m.inverse(), d50: d50, toLin: toLin, fromLin: fromLin}
	}
	add("srgb", linSRGBToXYZ, false, srgbToLinear, linearToSRGB)
	add("srgb-linear", linSRGBToXYZ, false, ident, ident)
	add("display-p3", linP3ToXYZ, false, srgbToLinear, linearToSRGB)
	add("display-p3-linear", linP3ToXYZ, false, ident, ident)
	add("a98-rgb", linA98ToXYZ, false, gammaA98, invA98)
	add("prophoto-rgb", proPhotoD50, true, proLin, proGam)
	add("rec2020", linRec2020ToXYZ, false, r2020Lin, r2020Gam)
	// CSS Color HDR §11: BT.2100 primaries; linear light 1.0 is the
	// 203 cd/m2 diffuse white
	add("rec2100-linear", linRec2020ToXYZ, false, ident, ident)
	add("rec2100-pq", linRec2020ToXYZ, false, pqDecode, pqEncode)
	add("rec2100-hlg", linRec2020ToXYZ, false, hlgDecode, hlgEncode)
}

// PQ (SMPTE ST 2084) and HLG (BT.2100) transfer functions of CSS Color HDR
// §11.2 and §11.3, relative to a 203 cd/m2 media white.
const (
	pqN    = 2610.0 / 16384
	pqM    = 2523.0 / 32
	pqC1   = 3424.0 / 4096
	pqC2   = 2413.0 / 128
	pqC3   = 2392.0 / 128
	pqYw   = 203.0
	hlgA   = 0.17883277
	hlgB   = 0.28466892
	hlgC   = 0.55991073
	hlgMul = 3.7743
)

func pqDecode(x float64) float64 {
	if !(x > 0) {
		return 0
	}
	e := math.Pow(x, 1/pqM)
	d := pqC2 - pqC3*e
	if d <= 0 {
		return 10000 / pqYw * 1e3 // beyond the curve's domain: very bright
	}
	return math.Pow(math.Max(e-pqC1, 0)/d, 1/pqN) * 10000 / pqYw
}

func pqEncode(x float64) float64 {
	y := math.Max(x*pqYw/10000, 0)
	yn := math.Pow(y, pqN)
	return math.Pow((pqC1+pqC2*yn)/(1+pqC3*yn), pqM)
}

func hlgDecode(x float64) float64 {
	a := math.Abs(x)
	var v float64
	if a <= 0.5 {
		v = a * a / 3
	} else {
		v = (math.Exp((a-hlgC)/hlgA) + hlgB) / 12
	}
	return math.Copysign(v*hlgMul, x)
}

func hlgEncode(x float64) float64 {
	a := math.Abs(x) / hlgMul
	var v float64
	if a <= 1.0/12 {
		v = math.Sqrt(3 * a)
	} else {
		v = hlgA*math.Log(12*a-hlgB) + hlgC
	}
	return math.Copysign(v, x)
}

func spaceToXYZ65(space string, c [3]float64) (float64, float64, float64) {
	switch space {
	case "xyz", "xyz-d65":
		return c[0], c[1], c[2]
	case "xyz-d50":
		v := d50ToD65.mul(c)
		return v[0], v[1], v[2]
	}
	sp := rgbSpaces[space]
	if sp == nil {
		return 0, 0, 0
	}
	lin := [3]float64{sp.toLin(c[0]), sp.toLin(c[1]), sp.toLin(c[2])}
	v := sp.toXYZ.mul(lin)
	if sp.d50 {
		v = d50ToD65.mul(v)
	}
	return v[0], v[1], v[2]
}

func xyz65ToSpace(space string, x, y, z float64) [3]float64 {
	v := [3]float64{x, y, z}
	switch space {
	case "xyz", "xyz-d65":
		return v
	case "xyz-d50":
		return d65ToD50.mul(v)
	}
	sp := rgbSpaces[space]
	if sp == nil {
		return v
	}
	if sp.d50 {
		v = d65ToD50.mul(v)
	}
	l := sp.fromXYZ.mul(v)
	return [3]float64{sp.fromLin(l[0]), sp.fromLin(l[1]), sp.fromLin(l[2])}
}

func xyz65ToSRGB(x, y, z float64) (float64, float64, float64) {
	c := xyz65ToSpace("srgb", x, y, z)
	return c[0], c[1], c[2]
}

func srgbToXYZ65(r, g, b float64) (float64, float64, float64) {
	return spaceToXYZ65("srgb", [3]float64{r, g, b})
}

const (
	labKappa   = 24389.0 / 27
	labEpsilon = 216.0 / 24389
)

func labToXYZ65(c [3]float64) [3]float64 {
	L, a, b := c[0], c[1], c[2]
	f1 := (L + 16) / 116
	f0 := a/500 + f1
	f2 := f1 - b/200
	var xyz [3]float64
	if c := f0 * f0 * f0; c > labEpsilon {
		xyz[0] = c
	} else {
		xyz[0] = (116*f0 - 16) / labKappa
	}
	if L > labKappa*labEpsilon {
		xyz[1] = f1 * f1 * f1
	} else {
		xyz[1] = L / labKappa
	}
	if c := f2 * f2 * f2; c > labEpsilon {
		xyz[2] = c
	} else {
		xyz[2] = (116*f2 - 16) / labKappa
	}
	for i := range xyz {
		xyz[i] *= d50White[i]
	}
	return d50ToD65.mul(xyz)
}

func xyz65ToLab(xyz [3]float64) [3]float64 {
	v := d65ToD50.mul(xyz)
	var f [3]float64
	for i := range v {
		t := v[i] / d50White[i]
		if t > labEpsilon {
			f[i] = math.Cbrt(t)
		} else {
			f[i] = (labKappa*t + 16) / 116
		}
	}
	return [3]float64{116*f[1] - 16, 500 * (f[0] - f[1]), 200 * (f[1] - f[2])}
}

func oklabToXYZ65(c [3]float64) [3]float64 {
	l := oklabToLMS.mul(c)
	for i := range l {
		l[i] = l[i] * l[i] * l[i]
	}
	return lmsToXYZ.mul(l)
}

func xyz65ToOklab(xyz [3]float64) [3]float64 {
	l := xyzToLMS.mul(xyz)
	for i := range l {
		l[i] = math.Cbrt(l[i])
	}
	return lmsToOklab.mul(l)
}

// InterpolateColor interpolates two colors in premultiplied sRGB. The
// result is a legacy (rgb()) color.
func InterpolateColor(a, b Color, t float64) Color {
	fa, fb := legacyV(a.toF()), legacyV(b.toF())
	return interpolateInSpace(csSRGB, "", fa, fb, t).srgb().toColor()
}

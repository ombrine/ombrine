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
	csA98
	csProPhoto
	csRec2020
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

var colorSpaceNames = [numColorSpaces]string{"", "srgb", "srgb-linear", "display-p3", "a98-rgb",
	"prophoto-rgb", "rec2020", "xyz-d50", "xyz-d65", "lab", "lch", "oklab", "oklch", "hsl", "hwb"}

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
	c     [3]float32
	alpha float32
}

func (e colorExt) String() string {
	var b strings.Builder
	switch e.space {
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

// formatColorNum formats a color component like Chromium: 6 significant
// digits; fixed notation with trailing zeros removed, or exponential
// notation ("1.23457e+6", "1.00000e-7") outside 1e-7..1e6.
func formatColorNum(v float64) string {
	if v == 0 || math.IsNaN(v) {
		return "0"
	}
	if math.IsInf(v, 0) {
		v = math.Copysign(math.MaxFloat32, v)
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

// toColor returns the computed Color: gamut-clipped sRGB channels plus,
// for non-legacy spaces, the space and components for serialization.
func (v cval) toColor() Color {
	if v.leg {
		return v.srgb().toColor()
	}
	if v.sp == csHSL || v.sp == csHWB {
		v = convertColor(v, csSRGB)
	}
	col := v.srgb().toColor()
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

// ---------------------------------------------------------------------------
// specified colors

type specColorKind uint8

const (
	scLiteral specColorKind = iota
	scCurrent
	scMix
	scLightDark
	scSystem
	scRelative
)

// specColor is a specified color that may depend on currentcolor or the
// color scheme and is resolved at computed-value time.
type specColor struct {
	kind   specColorKind
	v      cval // literal
	system string
	// color-mix
	space  colorSpace
	hue    string
	a, b   *specColor // mix operands; light-dark branches; a = relative origin
	pa, pb float64    // NaN when omitted
	// relative color: function name and the arguments after the origin
	fn   string
	args []ComponentValue
}

func (s *specColor) resolve(current Color, dark bool) Color {
	return s.resolveV(colorV(current), dark).toColor()
}

func (s *specColor) resolveV(current cval, dark bool) cval {
	if s == nil {
		return transparentV
	}
	switch s.kind {
	case scCurrent:
		return current
	case scLightDark:
		if dark {
			return s.b.resolveV(current, dark)
		}
		return s.a.resolveV(current, dark)
	case scSystem:
		if dark {
			if v, ok := darkSystemColors[s.system]; ok {
				return hexV(v)
			}
		}
		return hexV(systemColors[s.system])
	case scMix:
		return mixColors(s.space, s.hue, s.a.resolveV(current, dark), s.b.resolveV(current, dark), s.pa, s.pb)
	case scRelative:
		o := s.a.resolveV(current, dark)
		if v, ok := evalColorFunc(s.fn, s.args, &o); ok {
			return v
		}
		return transparentV
	}
	return s.v
}

func (s *specColor) isLiteral() bool { return s.kind == scLiteral }

// ParseColor parses a CSS color string (no currentcolor/system-dependent
// result: those resolve against black / light scheme).
func ParseColor(s string) (Color, bool) {
	cvs := trimWS(ParseComponentValues(s))
	if len(cvs) != 1 {
		return Color{}, false
	}
	sc, ok := parseColorCV(&cvs[0])
	if !ok {
		return Color{}, false
	}
	if sc.kind == scCurrent {
		return CurrentColor, true
	}
	return sc.resolve(Black, false), true
}

func parseColorCV(c *ComponentValue) (*specColor, bool) {
	return parseColorDepth(c, 0)
}

const maxColorDepth = 16

func parseColorDepth(c *ComponentValue, depth int) (*specColor, bool) {
	if c == nil || depth > maxColorDepth {
		return nil, false
	}
	switch c.Type {
	case IdentToken:
		name := asciiLower(c.Value)
		if v, ok := namedColors[name]; ok {
			return &specColor{v: hexV(v)}, true
		}
		switch name {
		case "transparent":
			return &specColor{v: transparentV}, true
		case "currentcolor":
			return &specColor{kind: scCurrent}, true
		}
		if _, ok := systemColors[name]; ok {
			return &specColor{kind: scSystem, system: name}, true
		}
		return nil, false
	case HashToken:
		f, ok := parseHexColor(c.Value)
		if !ok {
			return nil, false
		}
		return &specColor{v: legacyV(f)}, true
	case FunctionToken:
		return parseColorFunction(c, depth)
	}
	return nil, false
}

func parseHexColor(h string) (rgbaF, bool) {
	for _, r := range h {
		if !isHex(r) {
			return rgbaF{}, false
		}
	}
	d := func(i int) float64 { return float64(hexVal(rune(h[i]))) }
	switch len(h) {
	case 3:
		return rgbaF{d(0) * 17 / 255, d(1) * 17 / 255, d(2) * 17 / 255, 1}, true
	case 4:
		return rgbaF{d(0) * 17 / 255, d(1) * 17 / 255, d(2) * 17 / 255, d(3) * 17 / 255}, true
	case 6:
		return rgbaF{(d(0)*16 + d(1)) / 255, (d(2)*16 + d(3)) / 255, (d(4)*16 + d(5)) / 255, 1}, true
	case 8:
		return rgbaF{(d(0)*16 + d(1)) / 255, (d(2)*16 + d(3)) / 255, (d(4)*16 + d(5)) / 255, (d(6)*16 + d(7)) / 255}, true
	}
	return rgbaF{}, false
}

// channel kinds for modern syntax parsing
type chanArg struct {
	val     float64
	isPct   bool
	isNone  bool
	isAngle bool
	ok      bool
}

func readChannel(c *ComponentValue, vars map[string]float64) chanArg {
	if c == nil {
		return chanArg{}
	}
	switch c.Type {
	case NumberToken:
		return chanArg{val: c.Num, ok: true}
	case PercentageToken:
		return chanArg{val: c.Num, isPct: true, ok: true}
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if ok && u.cat() == catAngle {
			f, _ := canonicalFactor(u)
			return chanArg{val: c.Num * f, isAngle: true, ok: true}
		}
	case IdentToken:
		n := asciiLower(c.Value)
		if n == "none" {
			return chanArg{isNone: true, ok: true}
		}
		if vars != nil {
			if v, ok := vars[n]; ok {
				return chanArg{val: v, ok: true}
			}
		}
	case FunctionToken:
		if isMathFunction(c.Value) {
			n, cat, ok := parseCalcFunc(c, vars)
			if !ok {
				return chanArg{}
			}
			var lc lengthCtx
			s := n.simplify(&lc)
			if s.Op != CalcValue {
				return chanArg{}
			}
			switch cat {
			case catNumber:
				return chanArg{val: nanTo0(s.Value), ok: true}
			case catPercent:
				return chanArg{val: nanTo0(s.Value), isPct: true, ok: true}
			case catAngle:
				return chanArg{val: nanTo0(s.Value), isAngle: true, ok: true}
			}
		}
	}
	return chanArg{}
}

// colorArgs splits function arguments into channels and alpha, detecting
// legacy comma syntax. Returns channels, alpha (nil when absent), legacy.
func colorArgs(v []ComponentValue) (chans []*ComponentValue, alpha *ComponentValue, legacy bool, ok bool) {
	v = trimWS(v)
	hasComma := false
	for _, c := range v {
		if c.Type == CommaToken {
			hasComma = true
			break
		}
	}
	if hasComma {
		parts := splitCommas(v)
		for _, p := range parts {
			p = trimWS(p)
			if len(p) != 1 {
				return nil, nil, false, false
			}
			cv := p[0]
			chans = append(chans, &cv)
		}
		if len(chans) == 4 {
			alpha = chans[3]
			chans = chans[:3]
		}
		if len(chans) != 3 {
			return nil, nil, false, false
		}
		return chans, alpha, true, true
	}
	slash := false
	for i := range v {
		c := &v[i]
		if c.Type == WhitespaceToken {
			continue
		}
		if c.Delim('/') {
			if slash {
				return nil, nil, false, false
			}
			slash = true
			continue
		}
		if slash {
			if alpha != nil {
				return nil, nil, false, false
			}
			alpha = c
			continue
		}
		chans = append(chans, c)
	}
	if slash && alpha == nil {
		return nil, nil, false, false
	}
	return chans, alpha, false, true
}

// alphaValue returns the alpha in [0,1]; NaN for none.
func alphaValue(c *ComponentValue, vars map[string]float64) (float64, bool) {
	if c == nil {
		if vars != nil {
			if a, ok := vars["alpha"]; ok {
				return a, true
			}
		}
		return 1, true
	}
	ch := readChannel(c, vars)
	if !ch.ok || ch.isAngle {
		return 0, false
	}
	if ch.isNone {
		return math.NaN(), true
	}
	if ch.isPct {
		return clamp01(ch.val / 100), true
	}
	return clamp01(ch.val), true
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return math.Max(0, math.Min(1, v))
}

func parseColorFunction(c *ComponentValue, depth int) (*specColor, bool) {
	name := asciiLower(c.Value)
	switch name {
	case "color-mix":
		return parseColorMix(c, depth)
	case "light-dark":
		parts := splitCommas(c.Children)
		if len(parts) != 2 {
			return nil, false
		}
		var cs [2]*specColor
		for i, p := range parts {
			p = trimWS(p)
			if len(p) != 1 {
				return nil, false
			}
			sc, ok := parseColorDepth(&p[0], depth+1)
			if !ok {
				return nil, false
			}
			cs[i] = sc
		}
		return &specColor{kind: scLightDark, a: cs[0], b: cs[1]}, true
	case "rgb", "rgba", "hsl", "hsla", "hwb", "lab", "lch", "oklab", "oklch", "color":
	default:
		return nil, false
	}
	args := c.Children
	// relative color syntax: fn(from <color> ...)
	if t := trimWS(args); len(t) > 0 && t[0].Type == IdentToken && strings.EqualFold(t[0].Value, "from") {
		cur := newCur(t[1:])
		origin, ok := parseColorDepth(cur.next(), depth+1)
		if !ok {
			return nil, false
		}
		rest := cur.rest()
		if origin.kind == scLiteral {
			v, ok := evalColorFunc(name, rest, &origin.v)
			if !ok {
				return nil, false
			}
			return &specColor{v: v}, true
		}
		// The origin depends on currentcolor or the color scheme: validate
		// now against a placeholder and evaluate at computed-value time.
		ph := legacyV(rgbaF{0, 0, 0, 1})
		if _, ok := evalColorFunc(name, rest, &ph); !ok {
			return nil, false
		}
		return &specColor{kind: scRelative, fn: name, args: rest, a: origin}, true
	}
	v, ok := evalColorFunc(name, args, nil)
	if !ok {
		return nil, false
	}
	return &specColor{v: v}, true
}

// evalColorFunc evaluates the arguments of a color function. origin is
// the origin color of relative color syntax (nil otherwise).
func evalColorFunc(name string, args []ComponentValue, origin *cval) (cval, bool) {
	if name == "color" {
		return parseColorSpaceFunc(args, origin)
	}
	var vars map[string]float64
	if origin != nil {
		vars = relativeVars(name, *origin)
	}
	chans, alpha, legacy, ok := colorArgs(args)
	if !ok || len(chans) != 3 {
		return cval{}, false
	}
	if legacy && vars != nil {
		return cval{}, false
	}
	a, ok := alphaValue(alpha, vars)
	if !ok {
		return cval{}, false
	}
	var ch [3]chanArg
	for i := range chans {
		ch[i] = readChannel(chans[i], vars)
		if !ch[i].ok {
			return cval{}, false
		}
		if legacy && ch[i].isNone {
			return cval{}, false
		}
	}
	v := func(i int) float64 {
		if ch[i].isNone {
			return 0
		}
		return ch[i].val
	}
	// Relative rgb()/hsl()/hwb() compute to color(srgb ...) and are not
	// clamped; plain ones are legacy sRGB colors (none counts as zero).
	rel := origin != nil
	finishRGB := func(r, g, b float64) cval {
		return cval{sp: csSRGB, c: [3]float64{r, g, b}, a: a}
	}
	// legacyIn returns a legacy color in space sp, keeping missing
	// components (only the modern syntax allows none).
	legacyIn := func(sp colorSpace, c [3]float64) cval {
		out := cval{sp: sp, leg: true, c: c, a: a}
		for i := 0; i < 3; i++ {
			if ch[i].isNone {
				out.c[i] = math.NaN()
			}
		}
		return out
	}
	switch name {
	case "rgb", "rgba":
		if legacy && (ch[0].isPct != ch[1].isPct || ch[1].isPct != ch[2].isPct) {
			return cval{}, false
		}
		var out [3]float64
		for i := 0; i < 3; i++ {
			if ch[i].isAngle {
				return cval{}, false
			}
			x := v(i)
			if ch[i].isPct {
				x = x * 255 / 100
			}
			if !rel {
				x = math.Max(0, math.Min(255, x))
			}
			out[i] = x / 255
		}
		if !rel {
			return legacyIn(csSRGB, out), true
		}
		res := finishRGB(out[0], out[1], out[2])
		for i := 0; i < 3; i++ {
			if ch[i].isNone {
				res.c[i] = math.NaN()
			}
		}
		return res, true
	case "hsl", "hsla":
		if ch[1].isAngle || ch[2].isAngle || ch[0].isPct {
			return cval{}, false
		}
		if legacy && (!ch[1].isPct || !ch[2].isPct) {
			return cval{}, false
		}
		if !rel {
			return legacyIn(csHSL, [3]float64{normHue(v(0)), clamp01(v(1) / 100), clamp01(v(2) / 100)}), true
		}
		r, g, b := hslToRGB(v(0), v(1)/100, v(2)/100)
		return finishRGB(r, g, b), true
	case "hwb":
		if legacy || ch[1].isAngle || ch[2].isAngle || ch[0].isPct {
			return cval{}, false
		}
		if !rel {
			return legacyIn(csHWB, [3]float64{normHue(v(0)), clamp01(v(1) / 100), clamp01(v(2) / 100)}), true
		}
		r, g, b := hwbToRGB(v(0), v(1)/100, v(2)/100)
		return finishRGB(r, g, b), true
	case "lab", "oklab", "lch", "oklch":
		if legacy {
			return cval{}, false
		}
		sp, _ := colorSpaceByName(name)
		ok := name == "oklab" || name == "oklch"
		maxL, scaleAB := 100.0, 125.0
		if ok {
			maxL, scaleAB = 1, 0.4
		}
		if name == "lch" {
			scaleAB = 150
		}
		if ch[0].isAngle || ch[1].isAngle {
			return cval{}, false
		}
		out := cval{sp: sp, a: a}
		// lightness
		L := v(0)
		if ch[0].isPct {
			L = v(0) / 100 * maxL
		}
		out.c[0] = math.Max(0, math.Min(maxL, L))
		// a / chroma
		b1 := v(1)
		if ch[1].isPct {
			b1 = v(1) / 100 * scaleAB
		}
		if sp == csLab || sp == csOklab {
			if ch[2].isAngle {
				return cval{}, false
			}
			b2 := v(2)
			if ch[2].isPct {
				b2 = v(2) / 100 * scaleAB
			}
			out.c[1], out.c[2] = b1, b2
		} else {
			if ch[2].isPct {
				return cval{}, false
			}
			out.c[1] = math.Max(0, b1)
			out.c[2] = normHue(v(2))
		}
		for i := 0; i < 3; i++ {
			if ch[i].isNone {
				out.c[i] = math.NaN()
			}
		}
		return out, true
	}
	return cval{}, false
}

func normHue(h float64) float64 {
	if math.IsNaN(h) || math.IsInf(h, 0) {
		return 0
	}
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	if h >= 360 {
		h = 0
	}
	return h
}

func parseColorSpaceFunc(args []ComponentValue, origin *cval) (cval, bool) {
	chans, alpha, legacy, ok := colorArgs(args)
	if !ok || legacy || len(chans) != 4 || chans[0].Type != IdentToken {
		return cval{}, false
	}
	space, ok := colorSpaceByName(asciiLower(chans[0].Value))
	if !ok || !space.predefined() {
		return cval{}, false
	}
	var vars map[string]float64
	if origin != nil {
		o := cval{sp: space, a: origin.a, c: convertCoords(origin.sp, space, origin.coords())}
		vars = map[string]float64{"alpha": nanTo0f(o.a)}
		names := [3]string{"r", "g", "b"}
		if space == csXYZD50 || space == csXYZD65 {
			names = [3]string{"x", "y", "z"}
		}
		for i, n := range names {
			vars[n] = nanTo0f(o.c[i])
		}
	}
	a, ok := alphaValue(alpha, vars)
	if !ok {
		return cval{}, false
	}
	out := cval{sp: space, a: a}
	for i := 0; i < 3; i++ {
		ch := readChannel(chans[i+1], vars)
		if !ch.ok || ch.isAngle {
			return cval{}, false
		}
		switch {
		case ch.isNone:
			out.c[i] = math.NaN()
		case ch.isPct:
			out.c[i] = ch.val / 100
		default:
			out.c[i] = ch.val
		}
	}
	return out, true
}

// relativeVars returns the channel keyword values of origin in the
// function's space for relative color syntax (missing components are 0).
func relativeVars(fn string, o cval) map[string]float64 {
	m := map[string]float64{"alpha": nanTo0f(o.a)}
	set := func(sp colorSpace, names [3]string, scale [3]float64) {
		c := convertCoords(o.sp, sp, o.coords())
		for i, n := range names {
			m[n] = c[i] * scale[i]
		}
	}
	switch fn {
	case "rgb", "rgba":
		set(csSRGB, [3]string{"r", "g", "b"}, [3]float64{255, 255, 255})
	case "hsl", "hsla":
		set(csHSL, [3]string{"h", "s", "l"}, [3]float64{1, 100, 100})
	case "hwb":
		set(csHWB, [3]string{"h", "w", "b"}, [3]float64{1, 100, 100})
	case "lab":
		set(csLab, [3]string{"l", "a", "b"}, [3]float64{1, 1, 1})
	case "lch":
		set(csLCH, [3]string{"l", "c", "h"}, [3]float64{1, 1, 1})
	case "oklab":
		set(csOklab, [3]string{"l", "a", "b"}, [3]float64{1, 1, 1})
	case "oklch":
		set(csOklch, [3]string{"l", "c", "h"}, [3]float64{1, 1, 1})
	}
	return m
}

func hueDeg(rad float64) float64 {
	d := rad * 180 / math.Pi
	if d < 0 {
		d += 360
	}
	return d
}

func parseColorMix(c *ComponentValue, depth int) (*specColor, bool) {
	parts := splitCommas(c.Children)
	// "[in <space> [<hue-method> hue]?]?" (default: in oklab)
	space, hue := csOklab, "shorter"
	cur := newCur(parts[0])
	if f := cur.peek(); len(parts) == 3 || f != nil && f.Type == IdentToken && strings.EqualFold(f.Value, "in") {
		if len(parts) != 3 {
			return nil, false
		}
		if _, ok := cur.keyword("in"); !ok {
			return nil, false
		}
		name, ok := cur.ident()
		if !ok {
			return nil, false
		}
		if space, ok = colorSpaceByName(name); !ok {
			return nil, false
		}
		if !cur.done() {
			h, ok := cur.keyword("shorter", "longer", "increasing", "decreasing")
			if !ok || space.hueIndex() < 0 {
				return nil, false
			}
			if _, ok := cur.keyword("hue"); !ok {
				return nil, false
			}
			hue = h
		}
		if !cur.done() {
			return nil, false
		}
		parts = parts[1:]
	}
	if len(parts) != 2 {
		return nil, false
	}
	m := &specColor{kind: scMix, space: space, hue: hue, pa: math.NaN(), pb: math.NaN()}
	for i := 0; i < 2; i++ {
		var col *specColor
		pct := math.NaN()
		pc := newCur(parts[i])
		for !pc.done() {
			x := pc.next()
			if x.Type == PercentageToken || (x.Type == FunctionToken && isMathFunction(x.Value)) {
				if !math.IsNaN(pct) {
					return nil, false
				}
				ch := readChannel(x, nil)
				if !ch.ok || !ch.isPct {
					return nil, false
				}
				pct = ch.val
				if pct < 0 || pct > 100 {
					return nil, false
				}
				continue
			}
			if col != nil {
				return nil, false
			}
			sc, ok := parseColorDepth(x, depth+1)
			if !ok {
				return nil, false
			}
			col = sc
		}
		if col == nil {
			return nil, false
		}
		if i == 0 {
			m.a, m.pa = col, pct
		} else {
			m.b, m.pb = col, pct
		}
	}
	if !math.IsNaN(m.pa) && !math.IsNaN(m.pb) && m.pa+m.pb == 0 {
		return nil, false
	}
	if m.a.kind == scLiteral && m.b.kind == scLiteral {
		return &specColor{v: mixColors(space, hue, m.a.v, m.b.v, m.pa, m.pb)}, true
	}
	return m, true
}

// validMixSpace reports whether s names a color interpolation space.
func validMixSpace(s string) bool {
	_, ok := colorSpaceByName(s)
	return ok
}

func isPolarSpace(s string) bool { return s == "hsl" || s == "hwb" || s == "lch" || s == "oklch" }

// mixColors implements color-mix() interpolation with premultiplied alpha.
// Mixes in hsl/hwb produce srgb results.
func mixColors(space colorSpace, hueMethod string, c1, c2 cval, p1, p2 float64) cval {
	switch {
	case math.IsNaN(p1) && math.IsNaN(p2):
		p1, p2 = 50, 50
	case math.IsNaN(p1):
		p1 = 100 - p2
	case math.IsNaN(p2):
		p2 = 100 - p1
	}
	sum := p1 + p2
	if !(sum > 0) {
		return transparentV
	}
	alphaMult := 1.0
	if sum < 100 {
		alphaMult = sum / 100
	}
	t := p2 / sum
	res := interpolateInSpace(space, hueMethod, convertColor(c1, space), convertColor(c2, space), t)
	if !math.IsNaN(res.a) {
		res.a = clamp01(res.a * alphaMult)
	}
	if space == csHSL || space == csHWB {
		res = convertColor(res, csSRGB)
	}
	return res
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

// Chroma at or below which the hue of a color converted to lch/oklch is
// powerless (missing), as in Chromium.
const achromaticChroma = 0.02 + 1e-9

// convertColor converts v to space `to`: powerless hues become missing and
// missing components carry forward into analogous components.
func convertColor(v cval, to colorSpace) cval {
	if v.sp == to {
		v.leg = false
		return v
	}
	out := cval{sp: to, a: v.a, c: convertCoords(v.sp, to, v.coords())}
	switch to {
	case csHSL:
		if out.c[1] == 0 || out.c[2] <= 0 || out.c[2] >= 1 {
			out.c[0] = math.NaN()
		}
	case csHWB:
		if out.c[1]+out.c[2] >= 1 {
			out.c[0] = math.NaN()
		}
	case csLCH, csOklch:
		if out.c[1] <= achromaticChroma {
			out.c[2] = math.NaN()
		}
	}
	for i := 0; i < 3; i++ {
		if !math.IsNaN(v.c[i]) {
			continue
		}
		k := analogOf(v.sp, i)
		if k == anNone {
			continue
		}
		for j := 0; j < 3; j++ {
			if analogOf(to, j) == k {
				out.c[j] = math.NaN()
			}
		}
	}
	return out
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
	return
}

func hwbToRGB(h, w, bl float64) (float64, float64, float64) {
	if w+bl >= 1 {
		g := w / (w + bl)
		return g, g, g
	}
	r, g, b := hslToRGB(h, 1, 0.5)
	k := 1 - w - bl
	return r*k + w, g*k + w, b*k + w
}

func rgbToHWB(r, g, b float64) (h, w, bl float64) {
	h, _, _ = rgbToHSL(r, g, b)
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

// Chromium converts between color spaces through XYZ-D50 using Skia's
// (skcms) D50-adapted primaries matrices; these reproduce its lab(), lch()
// and color() results.
var (
	skcmsSRGBD50 = mat3{ // SkNamedGamut::kSRGB
		{0.436065674, 0.385147095, 0.143066406},
		{0.222488403, 0.716873169, 0.060607910},
		{0.013916016, 0.097076416, 0.714096069},
	}
	skcmsP3D50 = mat3{ // SkNamedGamut::kDisplayP3
		{0.515102, 0.291965, 0.157153},
		{0.241182, 0.692236, 0.0665819},
		{-0.00104941, 0.0418818, 0.784378},
	}
	skcmsAdobeD50 = mat3{ // SkNamedGamut::kAdobeRGB
		{0.60974, 0.20528, 0.14919},
		{0.31111, 0.62567, 0.06322},
		{0.01947, 0.06087, 0.74457},
	}
	skcmsRec2020D50 = mat3{ // SkNamedGamut::kRec2020
		{0.673459, 0.165661, 0.125100},
		{0.279033, 0.675338, 0.0456288},
		{-0.00193139, 0.0299794, 0.797162},
	}
	proPhotoD50 = mat3{
		{0.7976749, 0.1351917, 0.0313534},
		{0.2880402, 0.7118741, 0.0000857},
		{0, 0, 0.8252100},
	}
	// Bradford adaptation from D65 (x 0.3127, y 0.3290) to the D50 white
	// below, as Chromium does for xyz-d65 and OKLab.
	d65ToD50 = bradford([3]float64{0.3127 / 0.3290, 1, (1 - 0.3127 - 0.3290) / 0.3290}, d50White)
	d50ToD65 = d65ToD50.inverse()
	d50White = [3]float64{0.9642, 1, 0.8251} // Chromium's D50 white for Lab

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
	lmsToXYZ   = xyzToLMS.inverse()
	oklabToLMS = lmsToOklab.inverse()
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
	const al, be = 1.09929682680944, 0.018053968510807
	r2020Lin := func(x float64) float64 {
		a := math.Abs(x)
		if a < be*4.5 {
			return x / 4.5
		}
		return math.Copysign(math.Pow((a+al-1)/al, 1/0.45), x)
	}
	r2020Gam := func(x float64) float64 {
		a := math.Abs(x)
		if a > be {
			return math.Copysign(al*math.Pow(a, 0.45)-(al-1), x)
		}
		return 4.5 * x
	}
	add := func(name string, m mat3, d50 bool, toLin, fromLin func(float64) float64) {
		rgbSpaces[name] = &rgbSpace{toXYZ: m, fromXYZ: m.inverse(), d50: d50, toLin: toLin, fromLin: fromLin}
	}
	add("srgb", skcmsSRGBD50, true, srgbToLinear, linearToSRGB)
	add("srgb-linear", skcmsSRGBD50, true, ident, ident)
	add("display-p3", skcmsP3D50, true, srgbToLinear, linearToSRGB)
	add("a98-rgb", skcmsAdobeD50, true, gammaA98, invA98)
	add("prophoto-rgb", proPhotoD50, true, proLin, proGam)
	add("rec2020", skcmsRec2020D50, true, r2020Lin, r2020Gam)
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

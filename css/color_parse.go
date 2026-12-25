package css

import (
	"math"
	"strings"
	"sync"
)

// Specified <color> values (CSS Color 4/5): parsing into a small syntax
// tree, evaluation (at parse time when possible, else at computed-value
// time against currentcolor, the color scheme and the length context), and
// the declared-value serialization of CSS Color 4 §16 / CSS Color 5 §11.

type specColorKind uint8

const (
	scLiteral   specColorKind = iota // v holds the color
	scCurrent                        // currentcolor
	scSystem                         // a system color (depends on the color scheme)
	scLightDark                      // light-dark(a, b)
	scDeferred                       // function evaluated at computed-value time
)

// colorForm is the syntax a specified color was written in, which decides
// its declared-value serialization.
type colorForm uint8

const (
	fKeyword   colorForm = iota // named color, transparent, currentcolor, system color (kw)
	fHex                        // hex color
	fFunc                       // rgb() hsl() hwb() lab() lch() oklab() oklch() color() alpha()
	fMix                        // color-mix()
	fLightDark                  // light-dark()
	fContrast                   // contrast-color()
)

// specColor is a specified color.
type specColor struct {
	kind specColorKind
	form colorForm
	v    cval       // scLiteral
	kw   string     // fKeyword: lowercase keyword
	fn   *colorFn   // fFunc
	mix  *colorMix  // fMix
	a, b *specColor // light-dark branches; contrast-color operand (a)
}

// ccKind is the kind of one color function argument as written.
type ccKind uint8

const (
	ccAbsent  ccKind = iota
	ccNone           // none
	ccNum            // <number>
	ccPct            // <percentage>
	ccAngle          // <angle>, v in degrees
	ccKeyword        // channel keyword of relative color syntax (kw)
	ccCalc           // math function
)

type colorComp struct {
	kind ccKind
	v    float64
	kw   string
	cv   *ComponentValue // ccCalc
	cat  unitCat         // ccCalc: catNumber, catPercent or catAngle
	ctx  bool            // ccCalc: needs a length context (font/viewport units)
	kws  bool            // ccCalc: references channel keywords
}

// colorFn is a color function with its arguments as written.
type colorFn struct {
	name   string     // rgb hsl hwb lab lch oklab oklch color alpha
	space  colorSpace // color(): the predefined space
	legacy bool       // comma-separated legacy syntax
	from   *specColor // origin color of relative color syntax
	ch     [3]colorComp
	alpha  colorComp
	ctx    bool // some argument needs a length context
}

type mixItem struct {
	c   *specColor
	pct float64         // NaN when omitted (or a math function needing a context)
	pcv *ComponentValue // the percentage as a math function
	ctx bool            // pcv needs a length context
}

// colorMix is a color-mix() function.
type colorMix struct {
	space colorSpace
	hue   string // hue interpolation method ("" = shorter, the default)
	items []mixItem
}

const maxColorDepth = 16

func parseColorCV(c *ComponentValue) (*specColor, bool) {
	return parseColorDepth(c, 0)
}

func parseColorDepth(c *ComponentValue, depth int) (*specColor, bool) {
	if c == nil || depth > maxColorDepth {
		return nil, false
	}
	switch c.Type {
	case IdentToken:
		name := asciiLower(c.Value)
		if v, ok := namedColors[name]; ok {
			return &specColor{v: hexV(v), kw: name}, true
		}
		switch name {
		case "transparent":
			return &specColor{v: transparentV, kw: name}, true
		case "currentcolor":
			return &specColor{kind: scCurrent, kw: name}, true
		}
		if _, ok := systemColors[name]; ok {
			return &specColor{kind: scSystem, kw: name}, true
		}
		return nil, false
	case HashToken:
		f, ok := parseHexColor(c.Value)
		if !ok {
			return nil, false
		}
		return &specColor{v: legacyV(f), form: fHex}, true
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
		return &specColor{kind: scLightDark, form: fLightDark, a: cs[0], b: cs[1]}, true
	case "contrast-color":
		p := trimWS(c.Children)
		if len(p) != 1 {
			return nil, false
		}
		sc, ok := parseColorDepth(&p[0], depth+1)
		if !ok {
			return nil, false
		}
		s := &specColor{kind: scDeferred, form: fContrast, a: sc}
		if sc.kind == scLiteral {
			s.kind, s.v = scLiteral, contrastColor(sc.v)
		}
		return s, true
	case "rgba":
		name = "rgb"
	case "hsla":
		name = "hsl"
	case "rgb", "hsl", "hwb", "lab", "lch", "oklab", "oklch", "color", "alpha":
	default:
		return nil, false
	}
	fn, ok := parseColorFn(name, c.Children, depth)
	if !ok {
		return nil, false
	}
	s := &specColor{kind: scDeferred, form: fFunc, fn: fn}
	if !fn.ctx && (fn.from == nil || fn.from.kind == scLiteral) {
		var o *cval
		if fn.from != nil {
			o = &fn.from.v
		}
		v, ok := fn.eval(o, nil)
		if !ok {
			return nil, false
		}
		s.kind, s.v = scLiteral, v
	}
	return s, true
}

// channelKeywords returns the channel keywords of relative color syntax.
func channelKeywords(fn string, space colorSpace) []string {
	switch fn {
	case "rgb":
		return []string{"r", "g", "b", "alpha"}
	case "hsl":
		return []string{"h", "s", "l", "alpha"}
	case "hwb":
		return []string{"h", "w", "b", "alpha"}
	case "lab", "oklab":
		return []string{"l", "a", "b", "alpha"}
	case "lch", "oklch":
		return []string{"l", "c", "h", "alpha"}
	case "color":
		if space == csXYZD50 || space == csXYZD65 {
			return []string{"x", "y", "z", "alpha"}
		}
		return []string{"r", "g", "b", "alpha"}
	case "alpha":
		return []string{"alpha"}
	}
	return nil
}

// component type sets: number/percentage, number/angle
const (
	ctNP = iota
	ctNA
)

func parseColorFn(name string, args []ComponentValue, depth int) (*colorFn, bool) {
	fn := &colorFn{name: name}
	cur := newCur(trimWS(args))
	if f := cur.peek(); f != nil && f.Type == IdentToken && strings.EqualFold(f.Value, "from") {
		cur.next()
		origin, ok := parseColorDepth(cur.next(), depth+1)
		if !ok {
			return nil, false
		}
		fn.from = origin
	} else if name == "alpha" {
		return nil, false
	}
	if name == "color" {
		id, ok := cur.ident()
		if !ok {
			return nil, false
		}
		sp, ok := colorSpaceByName(id)
		if !ok || !sp.predefined() {
			return nil, false
		}
		fn.space = sp
	}
	var kws []string
	if fn.from != nil {
		kws = channelKeywords(name, fn.space)
	}
	rest := cur.rest()
	var chans []*ComponentValue
	var alpha *ComponentValue
	if name == "alpha" {
		// alpha(from <color> / <alpha-value>)
		c := newCur(rest)
		if !c.delim("/") {
			return nil, false
		}
		alpha = c.next()
		if alpha == nil || !c.done() {
			return nil, false
		}
	} else {
		var ok bool
		chans, alpha, fn.legacy, ok = colorArgs(rest)
		if !ok || len(chans) != 3 {
			return nil, false
		}
		if fn.legacy && (fn.from != nil || (name != "rgb" && name != "hsl")) {
			return nil, false
		}
	}
	types := [3]int{ctNP, ctNP, ctNP}
	switch name {
	case "hsl", "hwb":
		types[0] = ctNA
	case "lch", "oklch":
		types[2] = ctNA
	}
	for i, c := range chans {
		cc, ok := parseColorComp(c, kws, &fn.ctx)
		if !ok || !compTypeOK(cc, types[i]) {
			return nil, false
		}
		fn.ch[i] = cc
	}
	if alpha != nil {
		cc, ok := parseColorComp(alpha, kws, &fn.ctx)
		if !ok || !compTypeOK(cc, ctNP) {
			return nil, false
		}
		fn.alpha = cc
	}
	if fn.legacy {
		// the legacy syntax takes no none; rgb() channels are all numbers
		// or all percentages; hsl() saturation and lightness are percentages
		for _, cc := range append(fn.ch[:], fn.alpha) {
			if cc.kind == ccNone {
				return nil, false
			}
		}
		pct := func(cc colorComp) bool { return cc.kind == ccPct || cc.kind == ccCalc && cc.cat == catPercent }
		switch name {
		case "rgb":
			if pct(fn.ch[0]) != pct(fn.ch[1]) || pct(fn.ch[1]) != pct(fn.ch[2]) {
				return nil, false
			}
		case "hsl":
			if !pct(fn.ch[1]) || !pct(fn.ch[2]) {
				return nil, false
			}
		}
	}
	return fn, true
}

func compTypeOK(cc colorComp, t int) bool {
	switch cc.kind {
	case ccPct:
		return t == ctNP
	case ccAngle:
		return t == ctNA
	case ccCalc:
		switch cc.cat {
		case catNumber:
			return true
		case catPercent:
			return t == ctNP
		case catAngle:
			return t == ctNA
		}
		return false
	}
	return true
}

func parseColorComp(c *ComponentValue, kws []string, ctx *bool) (colorComp, bool) {
	switch c.Type {
	case NumberToken:
		return colorComp{kind: ccNum, v: c.Num}, true
	case PercentageToken:
		return colorComp{kind: ccPct, v: c.Num}, true
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if ok && u.cat() == catAngle {
			f, _ := canonicalFactor(u)
			return colorComp{kind: ccAngle, v: c.Num * f}, true
		}
	case IdentToken:
		n := asciiLower(c.Value)
		if n == "none" {
			return colorComp{kind: ccNone}, true
		}
		for _, k := range kws {
			if n == k {
				return colorComp{kind: ccKeyword, kw: k}, true
			}
		}
	case FunctionToken:
		if !isMathFunction(c.Value) {
			break
		}
		var vars map[string]float64
		if len(kws) > 0 {
			vars = make(map[string]float64, len(kws))
			for _, k := range kws {
				vars[k] = 0.5
			}
		}
		n, cat, ok := parseCalcFunc(c, vars)
		if !ok || n == nil {
			break
		}
		switch cat {
		case catNumber, catPercent, catAngle:
		default:
			return colorComp{}, false
		}
		cc := colorComp{kind: ccCalc, cv: c, cat: cat, ctx: calcNeedsCtx(n, 0), kws: len(kws) > 0 && hasIdentIn(c.Children, kws, 0)}
		if cc.ctx {
			*ctx = true
		}
		return cc, true
	}
	return colorComp{}, false
}

// calcNeedsCtx reports a leaf that needs a length context (font or
// viewport relative units, tree-counting functions).
func calcNeedsCtx(n *CalcNode, depth int) bool {
	if n == nil || depth > maxSpecCalcDepth {
		return false
	}
	if n.Op == CalcValue {
		_, abs := canonicalFactor(n.Unit)
		return !abs
	}
	if n.Op == CalcSiblingIndex || n.Op == CalcSiblingCount {
		return true // resolved with the element (lengthCtx.el)
	}
	for _, a := range n.Args {
		if calcNeedsCtx(a, depth+1) {
			return true
		}
	}
	return false
}

func hasIdentIn(v []ComponentValue, kws []string, depth int) bool {
	if depth > maxSpecCalcDepth {
		return false
	}
	for i := range v {
		c := &v[i]
		if c.Type == IdentToken {
			n := asciiLower(c.Value)
			for _, k := range kws {
				if n == k {
					return true
				}
			}
		}
		if len(c.Children) > 0 && hasIdentIn(c.Children, kws, depth+1) {
			return true
		}
	}
	return false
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

// compVal is an evaluated argument.
type compVal struct {
	kind ccKind // ccNone, ccNum, ccPct or ccAngle (degrees)
	v    float64
}

// eval evaluates an argument; vars are the channel keyword values (NaN for
// missing origin components) and lc the length context (nil at parse time).
func (cc *colorComp) eval(vars map[string]float64, lc *lengthCtx) (compVal, bool) {
	switch cc.kind {
	case ccNone:
		return compVal{kind: ccNone}, true
	case ccNum, ccPct, ccAngle:
		return compVal{kind: cc.kind, v: cc.v}, true
	case ccKeyword:
		v, ok := vars[cc.kw]
		if !ok {
			return compVal{}, false
		}
		if math.IsNaN(v) {
			return compVal{kind: ccNone}, true
		}
		return compVal{kind: ccNum, v: v}, true
	case ccCalc:
		var vs map[string]float64
		if cc.kws {
			vs = make(map[string]float64, len(vars))
			for k, v := range vars {
				vs[k] = nanTo0f(v)
			}
		}
		n, cat, ok := parseCalcFunc(cc.cv, vs)
		if !ok {
			return compVal{}, false
		}
		var zero lengthCtx
		if lc == nil {
			lc = &zero
		}
		s := n.simplify(lc)
		if s == nil || s.Op != CalcValue {
			return compVal{}, false
		}
		v := nanTo0(s.Value)
		switch cat {
		case catNumber:
			return compVal{kind: ccNum, v: v}, true
		case catPercent:
			return compVal{kind: ccPct, v: v}, true
		case catAngle:
			return compVal{kind: ccAngle, v: v}, true
		}
	}
	return compVal{}, false
}

// relativeVars returns the channel keyword values of origin o for
// function fn (missing components are NaN).
func relativeVars(fn string, space colorSpace, o cval) map[string]float64 {
	m := map[string]float64{"alpha": o.a}
	set := func(sp colorSpace, names [3]string, scale [3]float64) {
		c := convertColor(o, sp)
		for i, n := range names {
			m[n] = c.c[i] * scale[i]
		}
	}
	switch fn {
	case "rgb":
		set(csSRGB, [3]string{"r", "g", "b"}, [3]float64{255, 255, 255})
	case "hsl":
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
	case "color":
		names := [3]string{"r", "g", "b"}
		if space == csXYZD50 || space == csXYZD65 {
			names = [3]string{"x", "y", "z"}
		}
		set(space, names, [3]float64{1, 1, 1})
	}
	return m
}

// eval evaluates the function; origin is the resolved origin color of
// relative color syntax (nil otherwise), lc the length context.
func (fn *colorFn) eval(origin *cval, lc *lengthCtx) (cval, bool) {
	if (fn.from != nil) != (origin != nil) {
		return cval{}, false
	}
	var vars map[string]float64
	if origin != nil {
		vars = relativeVars(fn.name, fn.space, *origin)
	}
	rel := origin != nil
	// alpha
	a := 1.0
	if rel {
		a = origin.a
	}
	if fn.alpha.kind != ccAbsent {
		av, ok := fn.alpha.eval(vars, lc)
		if !ok || av.kind == ccAngle {
			return cval{}, false
		}
		switch av.kind {
		case ccNone:
			a = math.NaN()
		case ccPct:
			a = clamp01(av.v / 100)
		default:
			a = clamp01(av.v)
		}
	}
	if fn.name == "alpha" {
		out := *origin
		out.leg = false
		out.a = a
		return out, true
	}
	var ch [3]compVal
	for i := range ch {
		var ok bool
		ch[i], ok = fn.ch[i].eval(vars, lc)
		if !ok {
			return cval{}, false
		}
	}
	v := func(i int) float64 { return ch[i].v }
	none := func(out *cval) {
		for i := 0; i < 3; i++ {
			if ch[i].kind == ccNone {
				out.c[i] = math.NaN()
			}
		}
	}
	switch fn.name {
	case "rgb":
		var out cval
		out.a = a
		for i := 0; i < 3; i++ {
			x := v(i)
			if ch[i].kind == ccPct {
				x = x * 255 / 100
			}
			if !rel {
				x = math.Max(0, math.Min(255, x))
			}
			out.c[i] = x / 255
		}
		if rel {
			out.sp = csSRGB
		} else {
			out.sp, out.leg = csSRGB, true
		}
		none(&out)
		return out, true
	case "hsl", "hwb":
		sp := csHSL
		if fn.name == "hwb" {
			sp = csHWB
		}
		out := cval{sp: sp, a: a}
		if rel {
			out.c = [3]float64{v(0), v(1) / 100, v(2) / 100}
		} else {
			s, l := v(1)/100, v(2)/100
			if sp == csHSL {
				s, l = math.Max(0, s), clamp01(l)
			} else {
				// hwb(): whiteness and blackness above 100% are kept (they
				// normalize to a gray), negative ones clamp to 0
				s, l = math.Max(0, s), math.Max(0, l)
			}
			out.c = [3]float64{normHue(v(0)), s, l}
			out.leg = true
		}
		none(&out)
		return out, true
	case "lab", "oklab", "lch", "oklch":
		sp, _ := colorSpaceByName(fn.name)
		maxL, scaleAB := 100.0, 125.0
		if sp == csOklab || sp == csOklch {
			maxL, scaleAB = 1, 0.4
		}
		if sp == csLCH {
			scaleAB = 150
		}
		out := cval{sp: sp, a: a}
		L := v(0)
		if ch[0].kind == ccPct {
			L = v(0) / 100 * maxL
		}
		out.c[0] = math.Max(0, math.Min(maxL, L))
		b1 := v(1)
		if ch[1].kind == ccPct {
			b1 = v(1) / 100 * scaleAB
		}
		if sp == csLab || sp == csOklab {
			b2 := v(2)
			if ch[2].kind == ccPct {
				b2 = v(2) / 100 * scaleAB
			}
			out.c[1], out.c[2] = b1, b2
		} else {
			out.c[1] = math.Max(0, b1)
			out.c[2] = normHue(v(2))
		}
		none(&out)
		return out, true
	case "color":
		out := cval{sp: fn.space, a: a}
		for i := 0; i < 3; i++ {
			x := v(i)
			if ch[i].kind == ccPct {
				x /= 100
			}
			out.c[i] = x
		}
		none(&out)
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

func clamp01(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return math.Max(0, math.Min(1, v))
}

func hueDeg(rad float64) float64 {
	d := rad * 180 / math.Pi
	if d < 0 {
		d += 360
	}
	return d
}

// contrastColor returns white or black, whichever contrasts most with bg
// as a background (WCAG 2.1 contrast ratio; white on ties).
func contrastColor(bg cval) cval {
	c := convertColor(bg, csSRGBLinear)
	cl := func(x float64) float64 { return math.Max(0, math.Min(1, nanTo0f(x))) }
	y := 0.2126*cl(c.c[0]) + 0.7152*cl(c.c[1]) + 0.0722*cl(c.c[2])
	if 1.05/(y+0.05) >= (y+0.05)/0.05 {
		return hexV(0xffffff)
	}
	return hexV(0)
}

// ---------------------------------------------------------------------------
// color-mix()

func parseColorMix(c *ComponentValue, depth int) (*specColor, bool) {
	parts := splitCommas(c.Children)
	m := &colorMix{space: csOklab}
	cur := newCur(parts[0])
	if f := cur.peek(); f != nil && f.Type == IdentToken && strings.EqualFold(f.Value, "in") {
		cur.next()
		name, ok := cur.ident()
		if !ok {
			return nil, false
		}
		if m.space, ok = colorSpaceByName(name); !ok {
			return nil, false
		}
		if !cur.done() {
			h, ok := cur.keyword("shorter", "longer", "increasing", "decreasing")
			if !ok || m.space.hueIndex() < 0 {
				return nil, false
			}
			if _, ok := cur.keyword("hue"); !ok {
				return nil, false
			}
			if h != "shorter" {
				m.hue = h
			}
		}
		if !cur.done() {
			return nil, false
		}
		parts = parts[1:]
	}
	if len(parts) == 0 || len(parts) > 256 {
		return nil, false
	}
	literal := true
	for _, part := range parts {
		it := mixItem{pct: math.NaN()}
		pc := newCur(part)
		for !pc.done() {
			x := pc.next()
			if x.Type == PercentageToken || (x.Type == FunctionToken && isMathFunction(x.Value)) {
				if !math.IsNaN(it.pct) || it.pcv != nil {
					return nil, false
				}
				if x.Type == PercentageToken {
					if x.Num < 0 || x.Num > 100 {
						return nil, false
					}
					it.pct = x.Num
					continue
				}
				n, cat, ok := parseCalcFunc(x, nil)
				if !ok || n == nil || cat != catPercent {
					return nil, false
				}
				it.pcv = x
				if calcNeedsCtx(n, 0) {
					it.ctx = true
					literal = false
				} else if s := n.simplify(&lengthCtx{}); s != nil && s.Op == CalcValue {
					it.pct = math.Max(0, math.Min(100, nanTo0(s.Value)))
				} else {
					return nil, false
				}
				continue
			}
			if it.c != nil {
				return nil, false
			}
			sc, ok := parseColorDepth(x, depth+1)
			if !ok {
				return nil, false
			}
			it.c = sc
		}
		if it.c == nil {
			return nil, false
		}
		if it.c.kind != scLiteral {
			literal = false
		}
		m.items = append(m.items, it)
	}
	s := &specColor{kind: scDeferred, form: fMix, mix: m}
	if literal {
		cs := make([]cval, len(m.items))
		ps := make([]float64, len(m.items))
		for i, it := range m.items {
			cs[i], ps[i] = it.c.v, it.pct
		}
		s.kind, s.v = scLiteral, mixColorsN(m.space, m.hue, cs, ps)
	}
	return s, true
}

// validMixSpace reports whether s names a color interpolation space.
func validMixSpace(s string) bool {
	_, ok := colorSpaceByName(s)
	return ok
}

func isPolarSpace(s string) bool { return s == "hsl" || s == "hwb" || s == "lch" || s == "oklch" }

// normalizeMixPercentages implements css-values-5 "normalize mix
// percentages" (NaN = omitted); it returns the percentages and leftover.
func normalizeMixPercentages(ps []float64, force bool) ([]float64, float64) {
	out := make([]float64, len(ps))
	sum, omitted := 0.0, 0
	for _, p := range ps {
		if math.IsNaN(p) {
			omitted++
		} else {
			sum += p
		}
	}
	sum = math.Min(sum, 100)
	total := 0.0
	for i, p := range ps {
		if math.IsNaN(p) {
			p = (100 - sum) / float64(omitted)
		}
		out[i] = p
		total += p
	}
	if total > 100 || (total > 0 && force) {
		for i := range out {
			out[i] *= 100 / total
		}
	}
	leftover := 0.0
	if total < 100 {
		leftover = 100 - total
	}
	return out, leftover
}

// mixColorsN implements color-mix() (CSS Color 5 §3.3) with premultiplied
// alpha; ps holds the percentages (NaN when omitted).
func mixColorsN(space colorSpace, hueMethod string, cs []cval, ps []float64) cval {
	if len(cs) == 0 {
		return transparentV
	}
	pcts, leftover := normalizeMixPercentages(ps, true)
	alphaMult := 1 - leftover/100
	color := convertColor(cs[0], space)
	pct := pcts[0]
	for i := 1; i < len(cs); i++ {
		b := convertColor(cs[i], space)
		combined := pct + pcts[i]
		t := 0.5
		if combined > 0 {
			t = pcts[i] / combined
		}
		color = interpolateInSpace(space, hueMethod, color, b, t)
		pct = combined
	}
	color.leg = false
	if !math.IsNaN(color.a) {
		color.a = clamp01(color.a * alphaMult)
	}
	return color
}

func (m *colorMix) eval(current cval, dark bool, lc *lengthCtx) cval {
	cs := make([]cval, len(m.items))
	ps := make([]float64, len(m.items))
	for i, it := range m.items {
		cs[i] = it.c.resolveV(current, dark, lc)
		ps[i] = it.pct
		if it.ctx {
			n, _, ok := parseCalcFunc(it.pcv, nil)
			var s *CalcNode
			if ok {
				s = n.simplify(lc)
			}
			if s == nil || s.Op != CalcValue {
				return transparentV
			}
			ps[i] = math.Max(0, math.Min(100, nanTo0(s.Value)))
		}
	}
	return mixColorsN(m.space, m.hue, cs, ps)
}

// ---------------------------------------------------------------------------
// resolution

// defaultLengthCtx is the length context of colors resolved outside style
// computation (ParseColor, inherited currentcolor-dependent values).
var defaultLengthCtx = lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 19.2, rootLineHeight: 19.2}

func (s *specColor) resolve(current Color, dark bool) Color {
	return s.resolveV(colorV(current), dark, nil).toColor()
}

// resolveCtx resolves s at computed-value time with length context lc.
func (s *specColor) resolveCtx(current Color, dark bool, lc *lengthCtx) Color {
	return s.resolveV(colorV(current), dark, lc).toColor()
}

func (s *specColor) resolveV(current cval, dark bool, lc *lengthCtx) cval {
	if s == nil {
		return transparentV
	}
	if lc == nil {
		lc = &defaultLengthCtx
	}
	switch s.kind {
	case scLiteral:
		return s.v
	case scCurrent:
		return current
	case scLightDark:
		if dark {
			return s.b.resolveV(current, dark, lc)
		}
		return s.a.resolveV(current, dark, lc)
	case scSystem:
		if dark {
			if v, ok := darkSystemColors[s.kw]; ok {
				return hexV(v)
			}
		}
		return hexV(systemColors[s.kw])
	}
	switch s.form {
	case fMix:
		return s.mix.eval(current, dark, lc)
	case fContrast:
		return contrastColor(s.a.resolveV(current, dark, lc))
	case fFunc:
		var o *cval
		if s.fn.from != nil {
			ov := s.fn.from.resolveV(current, dark, lc)
			o = &ov
		}
		if v, ok := s.fn.eval(o, lc); ok {
			return v
		}
	}
	return transparentV
}

func (s *specColor) isLiteral() bool { return s.kind == scLiteral }

// dependsOnCurrent reports whether s uses currentcolor (outside
// contrast-color(), which resolves to a plain color).
func (s *specColor) dependsOnCurrent(depth int) bool {
	if s == nil || depth > maxColorDepth+2 {
		return false
	}
	switch s.kind {
	case scCurrent:
		return true
	case scLiteral, scSystem:
		return false
	}
	switch s.form {
	case fLightDark:
		return s.a.dependsOnCurrent(depth+1) || s.b.dependsOnCurrent(depth+1)
	case fMix:
		for _, it := range s.mix.items {
			if it.c.dependsOnCurrent(depth + 1) {
				return true
			}
		}
	case fFunc:
		return s.fn.from.dependsOnCurrent(depth + 1)
	case fContrast:
		return s.a.dependsOnCurrent(depth + 1)
	}
	return false
}

// currentcolor-dependent computed colors (colorExt.dep): an interned table
// of the specified colors, keyed by their declared serialization and the
// color scheme in effect where they were specified. Bounded: when full,
// new values resolve eagerly (as plain colors).
type colorDep struct {
	sc   *specColor
	dark bool
}

const (
	maxColorDeps   = 1<<16 - 1
	maxColorDepKey = 4096
)

var (
	colorDepMu  sync.RWMutex
	colorDeps   = []colorDep{{}} // index 0 unused
	colorDepIdx = map[string]uint16{}
)

func internColorDep(sc *specColor, dark bool) uint16 {
	var b strings.Builder
	sc.declared(&b, 0, maxColorDepKey)
	if b.Len() > maxColorDepKey {
		return 0
	}
	key := b.String()
	if dark {
		key = "d:" + key
	}
	colorDepMu.RLock()
	i, ok := colorDepIdx[key]
	colorDepMu.RUnlock()
	if ok {
		return i
	}
	colorDepMu.Lock()
	defer colorDepMu.Unlock()
	if i, ok := colorDepIdx[key]; ok {
		return i
	}
	if len(colorDeps) >= maxColorDeps {
		return 0
	}
	i = uint16(len(colorDeps))
	colorDeps = append(colorDeps, colorDep{sc: sc, dark: dark})
	colorDepIdx[key] = i
	return i
}

// resolveColorDep re-resolves a currentcolor-dependent color x against
// the element color cur.
func resolveColorDep(x, cur Color) Color {
	colorDepMu.RLock()
	var d colorDep
	if int(x.ext.dep) < len(colorDeps) {
		d = colorDeps[x.ext.dep]
	}
	colorDepMu.RUnlock()
	if d.sc == nil {
		return x
	}
	cur.Current = false
	cur.ext.dep = 0
	r := d.sc.resolve(cur, d.dark)
	r.ext.dep = x.ext.dep
	return r
}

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

// ---------------------------------------------------------------------------
// declared-value serialization

// isColorFunctionName reports the functions whose value is a <color>.
func isColorFunctionName(n string) bool {
	switch asciiLower(n) {
	case "rgb", "rgba", "hsl", "hsla", "hwb", "lab", "lch", "oklab", "oklch", "color",
		"color-mix", "light-dark", "contrast-color", "alpha":
		return true
	}
	return false
}

// specifiedColorString returns the declared-value serialization of a
// color written as c (a color function or hex color), ok=false if c is not
// a valid color.
func specifiedColorString(c *ComponentValue) (string, bool) {
	sc, ok := parseColorCV(c)
	if !ok {
		return "", false
	}
	var b strings.Builder
	sc.declared(&b, 0, 0)
	return b.String(), true
}

func (s *specColor) declared(b *strings.Builder, depth, limit int) {
	if depth > maxColorDepth+2 || (limit > 0 && b.Len() > limit) {
		return
	}
	switch s.form {
	case fKeyword:
		b.WriteString(s.kw)
	case fHex:
		b.WriteString(s.v.toColor().String())
	case fLightDark:
		b.WriteString("light-dark(")
		s.a.declared(b, depth+1, limit)
		if limit > 0 && b.Len() > limit {
			return
		}
		b.WriteString(", ")
		s.b.declared(b, depth+1, limit)
		b.WriteByte(')')
	case fContrast:
		b.WriteString("contrast-color(")
		s.a.declared(b, depth+1, limit)
		b.WriteByte(')')
	case fMix:
		s.mix.serialize(b, limit, func(it *mixItem) { it.c.declared(b, depth+1, limit) })
	case fFunc:
		s.fn.declared(b, s, depth, limit)
	}
}

// legacyString serializes a resolved legacy color: rgb()/rgba(), or with
// missing components color(srgb ...), hsl() or hwb() (CSS Color 4 §16.2.2).
func legacyString(v cval) string {
	return v.toColor().String()
}

func (fn *colorFn) declared(b *strings.Builder, s *specColor, depth, limit int) {
	if limit > 0 && b.Len() > limit {
		return
	}
	if fn.from != nil {
		b.WriteString(fn.name)
		b.WriteString("(from ")
		fn.from.declared(b, depth+1, limit)
		if limit > 0 && b.Len() > limit {
			return
		}
		b.WriteByte(' ')
		if fn.name == "color" {
			b.WriteString(colorSpaceNames[fn.space])
			b.WriteByte(' ')
		}
		if fn.name != "alpha" {
			for i := range fn.ch {
				if i > 0 {
					b.WriteByte(' ')
				}
				fn.ch[i].relString(b)
			}
		}
		if fn.alpha.kind != ccAbsent {
			if fn.name != "alpha" {
				b.WriteByte(' ')
			}
			b.WriteString("/ ")
			fn.alpha.relString(b)
		}
		b.WriteByte(')')
		return
	}
	switch fn.name {
	case "rgb", "hsl", "hwb":
		if s.kind == scLiteral {
			b.WriteString(legacyString(s.v))
			return
		}
	}
	// canonical component-wise form (modern spaces, and legacy functions
	// whose math functions need a computed-value-time context)
	switch fn.name {
	case "color":
		b.WriteString("color(")
		b.WriteString(colorSpaceNames[fn.space])
		b.WriteByte(' ')
	default:
		b.WriteString(fn.name)
		b.WriteByte('(')
	}
	for i := range fn.ch {
		if i > 0 {
			b.WriteByte(' ')
		}
		fn.compString(b, i)
	}
	switch fn.alpha.kind {
	case ccAbsent:
	case ccNone:
		b.WriteString(" / none")
	case ccCalc:
		b.WriteString(" / ")
		b.WriteString(calcString(fn.alpha.cv, nil))
	default:
		a := fn.alpha.v
		if fn.alpha.kind == ccPct {
			a /= 100
		}
		a = clamp01(a)
		if a != 1 {
			b.WriteString(" / ")
			b.WriteString(formatColorNum(a))
		}
	}
	b.WriteByte(')')
}

// compString writes channel i of an absolute color function in canonical
// form: plain values converted to numbers (and clamped as at computed-value
// time), math functions simplified.
func (fn *colorFn) compString(b *strings.Builder, i int) {
	cc := &fn.ch[i]
	switch cc.kind {
	case ccNone:
		b.WriteString("none")
		return
	case ccCalc:
		b.WriteString(calcString(cc.cv, nil))
		return
	}
	v := cc.v
	pct := cc.kind == ccPct
	switch fn.name {
	case "rgb":
		if pct {
			v = v * 255 / 100
		}
		v = math.Max(0, math.Min(255, v))
	case "hsl", "hwb":
		if i == 0 {
			v = normHue(v)
		} else if fn.name == "hsl" && i == 1 || fn.name == "hwb" {
			v = math.Max(0, v)
		}
	case "lab", "oklab", "lch", "oklch":
		maxL, scale := 100.0, 125.0
		if fn.name == "oklab" || fn.name == "oklch" {
			maxL, scale = 1, 0.4
		}
		if fn.name == "lch" {
			scale = 150
		}
		switch {
		case i == 0:
			if pct {
				v = v / 100 * maxL
			}
			v = math.Max(0, math.Min(maxL, v))
		case i == 2 && (fn.name == "lch" || fn.name == "oklch"):
			v = normHue(v)
		default:
			if pct {
				v = v / 100 * scale
			}
			if i == 1 && (fn.name == "lch" || fn.name == "oklch") {
				v = math.Max(0, v)
			}
		}
	case "color":
		if pct {
			v /= 100
		}
	}
	b.WriteString(formatColorNum(v))
}

// relString writes a channel argument of relative color syntax as
// specified.
func (cc *colorComp) relString(b *strings.Builder) {
	switch cc.kind {
	case ccNone:
		b.WriteString("none")
	case ccKeyword:
		b.WriteString(cc.kw)
	case ccNum:
		b.WriteString(FormatNumber(cc.v))
	case ccPct:
		b.WriteString(FormatNumber(cc.v))
		b.WriteByte('%')
	case ccAngle:
		b.WriteString(FormatNumber(cc.v))
		b.WriteString("deg")
	case ccCalc:
		b.WriteString(calcString(cc.cv, cc))
	}
}

// calcString serializes a math function argument in its simplified form.
func calcString(cv *ComponentValue, cc *colorComp) string {
	if cc != nil && cc.kws {
		if s, ok := simplifiedColorMath(cv); ok {
			return s
		}
		return serializeSpecified([]ComponentValue{*cv})
	}
	if s, ok := simplifiedMath(cv); ok {
		return s
	}
	return serializeSpecified([]ComponentValue{*cv})
}

// allChannelKeywords is the union of the channel keywords of every color
// function: a parsed relative color only contains its own function's
// keywords, so the union serves all of them.
var allChannelKeywords = []string{"r", "g", "b", "h", "s", "l", "w", "a", "c", "x", "y", "z", "alpha"}

// simplifiedColorMath serializes a math function that references channel
// keywords (symbolic <number> leaves) in its simplified form.
func simplifiedColorMath(cv *ComponentValue) (string, bool) {
	return simplifiedMathWithKeywords(cv, allChannelKeywords)
}

// serialize writes color-mix() (CSS Color 5 §11.1); color writes one item's
// color.
func (m *colorMix) serialize(b *strings.Builder, limit int, color func(it *mixItem)) {
	b.WriteString("color-mix(")
	if m.space != csOklab {
		b.WriteString("in ")
		b.WriteString(colorSpaceNames[m.space])
		if m.hue != "" {
			b.WriteByte(' ')
			b.WriteString(m.hue)
			b.WriteString(" hue")
		}
		b.WriteString(", ")
	}
	n := len(m.items)
	anyMath := false
	sum, omitted := 0.0, 0
	for _, it := range m.items {
		switch {
		case it.pcv != nil:
			anyMath = true
		case math.IsNaN(it.pct):
			omitted++
		default:
			sum += it.pct
		}
	}
	share := math.NaN()
	if omitted > 0 {
		share = (100 - math.Min(sum, 100)) / float64(omitted)
	}
	omitAll := false
	if !anyMath && n > 0 {
		eff := func(it mixItem) float64 {
			if math.IsNaN(it.pct) {
				return share
			}
			return it.pct
		}
		even := 100 / float64(n)
		near, equal := true, true
		first := eff(m.items[0])
		for _, it := range m.items {
			e := eff(it)
			if math.Abs(e-even) > 0.0000005 {
				near = false
			}
			if e != first {
				equal = false
			}
		}
		omitAll = near || (equal && first > even)
	}
	for i := range m.items {
		if limit > 0 && b.Len() > limit {
			return
		}
		it := &m.items[i]
		if i > 0 {
			b.WriteString(", ")
		}
		color(it)
		if limit > 0 && b.Len() > limit {
			return
		}
		if omitAll {
			continue
		}
		switch {
		case it.pcv != nil:
			b.WriteByte(' ')
			b.WriteString(calcString(it.pcv, nil))
		case !math.IsNaN(it.pct):
			b.WriteByte(' ')
			b.WriteString(FormatNumber(it.pct))
			b.WriteByte('%')
		case !anyMath:
			b.WriteByte(' ')
			b.WriteString(FormatNumber(share))
			b.WriteByte('%')
		}
	}
	b.WriteByte(')')
}

// lowerColorKeywords returns v with top-level color keywords (named and
// system colors, transparent, currentcolor) in ASCII lowercase, as their
// declared value is serialized, for properties whose value is a color or
// contains colors (propName); other values are returned unchanged.
func lowerColorKeywords(propName string, v []ComponentValue) []ComponentValue {
	if !strings.HasSuffix(propName, "color") && !strings.HasSuffix(propName, "-shadow") &&
		propName != "fill" && propName != "stroke" && !strings.HasPrefix(propName, "border") &&
		propName != "outline" && propName != "background" && !strings.HasPrefix(propName, "text-decoration") &&
		!strings.HasPrefix(propName, "text-emphasis") && propName != "column-rule" &&
		propName != "-webkit-text-stroke" {
		return v
	}
	var out []ComponentValue
	for i := range v {
		c := &v[i]
		if c.Type != IdentToken || c.Value == asciiLower(c.Value) {
			continue
		}
		n := asciiLower(c.Value)
		_, named := namedColors[n]
		_, sys := systemColors[n]
		if !named && !sys && n != "transparent" && n != "currentcolor" {
			continue
		}
		if out == nil {
			out = append([]ComponentValue(nil), v...)
		}
		out[i].Value = n
	}
	if out == nil {
		return v
	}
	return out
}

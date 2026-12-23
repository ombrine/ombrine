package css

import (
	"math"
	"strings"
)

// Unit is the unit of a numeric CSS value. Besides real units it encodes
// length-like keywords (auto, none, normal, min-content, ...) so that a
// single Length type can represent sizing values.
type Unit uint8

const (
	UnitNumber Unit = iota // unitless number
	UnitPx
	UnitPercent
	// font-relative
	UnitEm
	UnitRem
	UnitEx
	UnitRex
	UnitCh
	UnitRch
	UnitCap
	UnitRcap
	UnitIc
	UnitRic
	UnitLh
	UnitRlh
	// viewport-relative
	UnitVw
	UnitVh
	UnitVi
	UnitVb
	UnitVmin
	UnitVmax
	// small/large/dynamic viewport variants (resolve like the v* units;
	// kept apart for serialization), in UnitVw..UnitVmax order
	UnitSvw
	UnitSvh
	UnitSvi
	UnitSvb
	UnitSvmin
	UnitSvmax
	UnitLvw
	UnitLvh
	UnitLvi
	UnitLvb
	UnitLvmin
	UnitLvmax
	UnitDvw
	UnitDvh
	UnitDvi
	UnitDvb
	UnitDvmin
	UnitDvmax
	// container-relative (resolved against the small viewport when no container)
	UnitCqw
	UnitCqh
	UnitCqi
	UnitCqb
	UnitCqmin
	UnitCqmax
	// absolute
	UnitCm
	UnitMm
	UnitQ
	UnitIn
	UnitPt
	UnitPc
	// other dimensions
	UnitFr
	UnitDeg
	UnitRad
	UnitGrad
	UnitTurn
	UnitS
	UnitMs
	UnitHz
	UnitKHz
	UnitDpi
	UnitDpcm
	UnitDppx
	// keywords
	UnitAuto
	UnitNone
	UnitNormal
	UnitMinContent
	UnitMaxContent
	UnitFitContent // fit-content keyword; fit-content(<lp>) uses Calc with CalcFitContent
	UnitContent
	UnitStretch
	// symbolic expression (see Length.Calc)
	UnitCalc
)

var unitNames = map[string]Unit{
	"px": UnitPx, "em": UnitEm, "rem": UnitRem, "ex": UnitEx, "rex": UnitRex,
	"ch": UnitCh, "rch": UnitRch, "cap": UnitCap, "rcap": UnitRcap, "ic": UnitIc, "ric": UnitRic,
	"lh": UnitLh, "rlh": UnitRlh,
	"vw": UnitVw, "vh": UnitVh, "vi": UnitVi, "vb": UnitVb, "vmin": UnitVmin, "vmax": UnitVmax,
	"svw": UnitSvw, "svh": UnitSvh, "svi": UnitSvi, "svb": UnitSvb, "svmin": UnitSvmin, "svmax": UnitSvmax,
	"lvw": UnitLvw, "lvh": UnitLvh, "lvi": UnitLvi, "lvb": UnitLvb, "lvmin": UnitLvmin, "lvmax": UnitLvmax,
	"dvw": UnitDvw, "dvh": UnitDvh, "dvi": UnitDvi, "dvb": UnitDvb, "dvmin": UnitDvmin, "dvmax": UnitDvmax,
	"cqw": UnitCqw, "cqh": UnitCqh, "cqi": UnitCqi, "cqb": UnitCqb, "cqmin": UnitCqmin, "cqmax": UnitCqmax,
	"cm": UnitCm, "mm": UnitMm, "q": UnitQ, "in": UnitIn, "pt": UnitPt, "pc": UnitPc,
	"fr": UnitFr, "deg": UnitDeg, "rad": UnitRad, "grad": UnitGrad, "turn": UnitTurn,
	"s": UnitS, "ms": UnitMs, "hz": UnitHz, "khz": UnitKHz,
	"dpi": UnitDpi, "dpcm": UnitDpcm, "dppx": UnitDppx, "x": UnitDppx,
}

var unitStrings = map[Unit]string{
	UnitNumber: "", UnitPx: "px", UnitPercent: "%", UnitEm: "em", UnitRem: "rem", UnitEx: "ex",
	UnitRex: "rex", UnitCh: "ch", UnitRch: "rch", UnitCap: "cap", UnitRcap: "rcap", UnitIc: "ic",
	UnitRic: "ric", UnitLh: "lh", UnitRlh: "rlh", UnitVw: "vw", UnitVh: "vh", UnitVi: "vi",
	UnitVb: "vb", UnitVmin: "vmin", UnitVmax: "vmax",
	UnitSvw: "svw", UnitSvh: "svh", UnitSvi: "svi", UnitSvb: "svb", UnitSvmin: "svmin", UnitSvmax: "svmax",
	UnitLvw: "lvw", UnitLvh: "lvh", UnitLvi: "lvi", UnitLvb: "lvb", UnitLvmin: "lvmin", UnitLvmax: "lvmax",
	UnitDvw: "dvw", UnitDvh: "dvh", UnitDvi: "dvi", UnitDvb: "dvb", UnitDvmin: "dvmin", UnitDvmax: "dvmax", UnitCqw: "cqw", UnitCqh: "cqh",
	UnitCqi: "cqi", UnitCqb: "cqb", UnitCqmin: "cqmin", UnitCqmax: "cqmax", UnitCm: "cm",
	UnitMm: "mm", UnitQ: "q", UnitIn: "in", UnitPt: "pt", UnitPc: "pc", UnitFr: "fr",
	UnitDeg: "deg", UnitRad: "rad", UnitGrad: "grad", UnitTurn: "turn", UnitS: "s", UnitMs: "ms",
	UnitHz: "hz", UnitKHz: "khz", UnitDpi: "dpi", UnitDpcm: "dpcm", UnitDppx: "dppx",
	UnitAuto: "auto", UnitNone: "none", UnitNormal: "normal", UnitMinContent: "min-content",
	UnitMaxContent: "max-content", UnitFitContent: "fit-content", UnitContent: "content",
	UnitStretch: "stretch",
}

func (u Unit) String() string { return unitStrings[u] }

type unitCat uint8

const (
	catNumber unitCat = iota
	catLength
	catPercent
	catAngle
	catTime
	catFreq
	catResolution
	catFlex
	catKeyword
	catInvalid
)

func (u Unit) cat() unitCat {
	switch {
	case u == UnitNumber:
		return catNumber
	case u == UnitPercent:
		return catPercent
	case u >= UnitPx && u <= UnitPc:
		return catLength
	case u == UnitFr:
		return catFlex
	case u >= UnitDeg && u <= UnitTurn:
		return catAngle
	case u == UnitS || u == UnitMs:
		return catTime
	case u == UnitHz || u == UnitKHz:
		return catFreq
	case u >= UnitDpi && u <= UnitDppx:
		return catResolution
	case u >= UnitAuto && u <= UnitStretch:
		return catKeyword
	}
	return catInvalid
}

// absolute conversion factors to canonical units (px, deg, s, hz, dppx).
func canonicalFactor(u Unit) (float64, bool) {
	switch u {
	case UnitPx, UnitDeg, UnitS, UnitHz, UnitDppx, UnitNumber, UnitPercent, UnitFr:
		return 1, true
	case UnitCm:
		return 96 / 2.54, true
	case UnitMm:
		return 96 / 25.4, true
	case UnitQ:
		return 96 / 101.6, true
	case UnitIn:
		return 96, true
	case UnitPt:
		return 96.0 / 72, true
	case UnitPc:
		return 16, true
	case UnitRad:
		return 180 / math.Pi, true
	case UnitGrad:
		return 0.9, true
	case UnitTurn:
		return 360, true
	case UnitMs:
		return 0.001, true
	case UnitKHz:
		return 1000, true
	case UnitDpi:
		return 1.0 / 96, true
	case UnitDpcm:
		return 2.54 / 96, true
	}
	return 0, false
}

func canonicalUnit(c unitCat) Unit {
	switch c {
	case catLength:
		return UnitPx
	case catAngle:
		return UnitDeg
	case catTime:
		return UnitS
	case catFreq:
		return UnitHz
	case catResolution:
		return UnitDppx
	case catPercent:
		return UnitPercent
	case catFlex:
		return UnitFr
	}
	return UnitNumber
}

// Viewport is the size used to resolve viewport-relative units.
type Viewport struct{ Width, Height float64 }

// Length is a length, percentage, length-like keyword or calc() expression.
//
// Computed lengths only use UnitPx, UnitPercent, UnitCalc (whose leaves are
// px and %), UnitFr and the keyword units; font- and viewport-relative units
// are resolved during style computation.
type Length struct {
	Value float64
	Unit  Unit
	Calc  *CalcNode // non-nil iff Unit == UnitCalc
}

// Px returns a pixel length.
func Px(v float64) Length { return Length{Value: v, Unit: UnitPx} }

// Pct returns a percentage.
func Pct(v float64) Length { return Length{Value: v, Unit: UnitPercent} }

// Common keyword lengths.
var (
	LengthAuto   = Length{Unit: UnitAuto}
	LengthNone   = Length{Unit: UnitNone}
	LengthNormal = Length{Unit: UnitNormal}
	LengthZero   = Length{Unit: UnitPx}
)

func (l Length) IsAuto() bool    { return l.Unit == UnitAuto }
func (l Length) IsNone() bool    { return l.Unit == UnitNone }
func (l Length) IsNormal() bool  { return l.Unit == UnitNormal }
func (l Length) IsPercent() bool { return l.Unit == UnitPercent }
func (l Length) IsCalc() bool    { return l.Unit == UnitCalc }

// IsKeyword reports whether l is a keyword (auto, none, min-content, ...).
func (l Length) IsKeyword() bool { return l.Unit >= UnitAuto && l.Unit <= UnitStretch }

// HasPercent reports whether resolving l needs a percentage base.
func (l Length) HasPercent() bool {
	return l.Unit == UnitPercent || (l.Unit == UnitCalc && l.Calc.hasPercent())
}

// IsZero reports whether l is a zero length or percentage.
func (l Length) IsZero() bool {
	return l.Value == 0 && (l.Unit == UnitPx || l.Unit == UnitPercent || l.Unit == UnitNumber || l.Unit.cat() == catLength)
}

// IsDefinite reports whether l resolves without layout information other
// than a percentage base (i.e. it is not a keyword).
func (l Length) IsDefinite() bool { return !l.IsKeyword() }

// Resolve converts l to px. base is the percentage basis; fontSize and
// rootFontSize resolve font-relative units (ex/ch/cap/ic use approximate
// ratios); viewport resolves vw/vh/... Keywords resolve to 0.
func (l Length) Resolve(base, fontSize, rootFontSize float64, viewport Viewport) float64 {
	c := lengthCtx{fontSize: fontSize, rootFontSize: rootFontSize, vw: viewport.Width, vh: viewport.Height, lineHeight: fontSize * 1.2, rootLineHeight: rootFontSize * 1.2}
	switch l.Unit {
	case UnitPx:
		return l.Value
	case UnitPercent:
		return l.Value * base / 100
	case UnitCalc:
		if l.Calc == nil {
			return 0
		}
		v := l.Calc.eval(&c, base)
		if math.IsNaN(v) {
			return 0
		}
		return clampFinite(v)
	case UnitNumber:
		return l.Value
	}
	if l.IsKeyword() || l.Unit == UnitFr {
		return 0
	}
	v, ok := c.toCanonical(l.Value, l.Unit)
	if !ok {
		return 0
	}
	return v
}

// ResolvePx resolves a computed length against a percentage base (computed
// lengths have no relative units left). Keywords resolve to 0.
func (l Length) ResolvePx(base float64) float64 {
	return l.Resolve(base, 16, 16, Viewport{})
}

func clampFinite(v float64) float64 {
	const big = 1e15
	if v > big {
		return big
	}
	if v < -big {
		return -big
	}
	return v
}

// String serializes the length.
func (l Length) String() string {
	switch {
	case l.Unit == UnitCalc:
		if l.Calc == nil {
			return "0px"
		}
		return l.Calc.String()
	case l.Calc != nil && l.Calc.Op == CalcSize:
		return l.Calc.String()
	case l.Unit == UnitFitContent && l.Calc != nil:
		s := l.Calc.String()
		if strings.HasPrefix(s, "calc(") && l.Calc.Op == CalcValue {
			s = s[5 : len(s)-1]
		}
		return "fit-content(" + s + ")"
	case l.IsKeyword():
		return l.Unit.String()
	}
	return FormatNumber(l.Value) + l.Unit.String()
}

// lengthCtx holds what is needed to absolutize relative units.
type lengthCtx struct {
	fontSize, rootFontSize     float64
	lineHeight, rootLineHeight float64
	vw, vh                     float64
	vertical                   bool          // writing mode for vi/vb
	cq                         *cqCtx        // container query units (nil: viewport)
	fu                         *fontUnits    // ex/ch/cap/ic from font metrics (nil: fixed ratios)
	el                         Element       // element being styled: sibling-index() / sibling-count() (may be nil)
	sib                        *siblingCache // memo for el's sibling-index() / sibling-count() (may be nil; sibindex.go)
	calcMemo                   *calcMemo     // stable computed calc nodes (may be nil; absolutize)
	csize                      float64       // value of the calc-size() size keyword, when csizeOK
	csizeOK                    bool
}

func (c *lengthCtx) toCanonical(v float64, u Unit) (float64, bool) {
	if f, ok := canonicalFactor(u); ok {
		return v * f, true
	}
	if u >= UnitSvw && u <= UnitDvmax {
		u = UnitVw + (u-UnitSvw)%6
	}
	switch u {
	case UnitEm:
		return v * c.fontSize, true
	case UnitRem:
		return v * c.rootFontSize, true
	case UnitEx:
		return v * c.fontSize * c.fu.ratios().Ex, true
	case UnitRex:
		return v * c.rootFontSize * 0.5, true
	case UnitCh:
		return v * c.fontSize * c.fu.ratios().Ch, true
	case UnitRch:
		return v * c.rootFontSize * 0.5, true
	case UnitCap:
		return v * c.fontSize * c.fu.ratios().Cap, true
	case UnitRcap:
		return v * c.rootFontSize * 0.7, true
	case UnitIc:
		return v * c.fontSize * c.fu.ratios().Ic, true
	case UnitRic:
		return v * c.rootFontSize, true
	case UnitLh:
		return v * c.lineHeight, true
	case UnitRlh:
		return v * c.rootLineHeight, true
	case UnitCqw, UnitCqh, UnitCqi, UnitCqb, UnitCqmin, UnitCqmax:
		if px, ok := c.cqUnit(v, u); ok {
			return px, true
		}
		// no query container: the small viewport size
		switch u {
		case UnitCqw:
			u = UnitVw
		case UnitCqh:
			u = UnitVh
		case UnitCqi:
			u = UnitVi
		case UnitCqb:
			u = UnitVb
		case UnitCqmin:
			u = UnitVmin
		default:
			u = UnitVmax
		}
		return c.toCanonical(v, u)
	case UnitVw:
		return v * c.vw / 100, true
	case UnitVh:
		return v * c.vh / 100, true
	case UnitVi:
		if c.vertical {
			return v * c.vh / 100, true
		}
		return v * c.vw / 100, true
	case UnitVb:
		if c.vertical {
			return v * c.vw / 100, true
		}
		return v * c.vh / 100, true
	case UnitVmin:
		return v * math.Min(c.vw, c.vh) / 100, true
	case UnitVmax:
		return v * math.Max(c.vw, c.vh) / 100, true
	}
	return 0, false
}

// absolutize converts a specified length to its computed form.
func (c *lengthCtx) absolutize(l Length) Length {
	if l.IsCalcSize() {
		return Length{Unit: l.Unit, Calc: simplifyCalc(l.Calc, calcEnv{lc: c}, 0)}
	}
	switch l.Unit {
	case UnitPx, UnitPercent, UnitFr:
		return l
	case UnitCalc:
		n := l.Calc.simplify(c)
		if n.Op == CalcValue {
			if n.Unit == UnitPercent {
				return Pct(clampFinite(nanTo0(n.Value)))
			}
			return Px(clampFinite(nanTo0(n.Value)))
		}
		// the same computed tree as last time from this specified node:
		// keep the earlier node, so that recomputing a style gives an
		// equal Length (DiffStyles compares the pointers) and an unchanged
		// style keeps its pointer (style.Resolver.reuse)
		if c.calcMemo != nil && n != l.Calc {
			if m := c.calcMemo.m[l.Calc]; m != nil && calcNodeEqual(n, m, 0) {
				n = m
			} else {
				c.calcMemo.put(l.Calc, n)
			}
		}
		return Length{Unit: UnitCalc, Calc: n}
	case UnitNumber:
		return Px(l.Value)
	}
	if l.IsKeyword() {
		return l
	}
	v, ok := c.toCanonical(l.Value, l.Unit)
	if !ok {
		return Px(0)
	}
	return Px(clampFinite(v))
}

func nanTo0(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

// ---------------------------------------------------------------------------
// value cursor over component values

type vcur struct {
	v    []ComponentValue
	i    int
	base string // base URL for url() resolution
}

func (p *vcur) resolve(u string) string {
	if p.base == "" || u == "" {
		return u
	}
	return ResolveURL(p.base, u)
}

func newCur(v []ComponentValue) *vcur { return &vcur{v: v} }

func (p *vcur) skipWS() {
	for p.i < len(p.v) && p.v[p.i].Type == WhitespaceToken {
		p.i++
	}
}

func (p *vcur) peek() *ComponentValue {
	p.skipWS()
	if p.i < len(p.v) {
		return &p.v[p.i]
	}
	return nil
}

func (p *vcur) next() *ComponentValue {
	c := p.peek()
	if c != nil {
		p.i++
	}
	return c
}

func (p *vcur) done() bool { return p.peek() == nil }

// ident consumes an ident and returns it lowercased.
func (p *vcur) ident() (string, bool) {
	c := p.peek()
	if c == nil || c.Type != IdentToken {
		return "", false
	}
	p.i++
	return asciiLower(c.Value), true
}

// keyword consumes one of the given (lowercase) keywords.
func (p *vcur) keyword(kws ...string) (string, bool) {
	c := p.peek()
	if c == nil || c.Type != IdentToken {
		return "", false
	}
	l := asciiLower(c.Value)
	for _, k := range kws {
		if l == k {
			p.i++
			return k, true
		}
	}
	return "", false
}

func (p *vcur) comma() bool {
	c := p.peek()
	if c != nil && c.Type == CommaToken {
		p.i++
		return true
	}
	return false
}

func (p *vcur) delim(d string) bool {
	c := p.peek()
	if c != nil && c.Type == DelimToken && c.Value == d {
		p.i++
		return true
	}
	return false
}

// rest returns the remaining values (whitespace-trimmed).
func (p *vcur) rest() []ComponentValue { return trimWS(p.v[p.i:]) }

// ---------------------------------------------------------------------------
// numeric parsing

type numFlags uint16

const (
	fNeg        numFlags = 1 << iota // negative values allowed
	fPct                             // percentages allowed
	fNum                             // unitless numbers allowed as px (SVG / quirks)
	fFr                              // flex (fr) allowed
	fNoZeroNum                       // unitless 0 not allowed
	fAnchor                          // anchor() allowed (inset properties; anchor.go)
	fAnchorSize                      // anchor-size() allowed (inset, margin and sizing properties)
)

func isMathFunction(name string) bool {
	switch asciiLower(name) {
	case "calc", "-webkit-calc", "-moz-calc", "min", "max", "clamp", "round", "mod", "rem", "abs", "sign",
		"sin", "cos", "tan", "asin", "acos", "atan", "atan2", "pow", "sqrt", "hypot", "log", "exp",
		"progress", "sibling-index", "sibling-count":
		return true
	}
	return false
}

// parseLengthCV parses a <length> / <length-percentage> value.
func parseLengthCV(c *ComponentValue, f numFlags) (Length, bool) {
	if c == nil {
		return Length{}, false
	}
	switch c.Type {
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if !ok {
			return Length{}, false
		}
		if u.cat() != catLength && !(u == UnitFr && f&fFr != 0) {
			return Length{}, false
		}
		if c.Num < 0 && f&fNeg == 0 {
			return Length{}, false
		}
		return Length{Value: c.Num, Unit: u}, true
	case PercentageToken:
		if f&fPct == 0 {
			return Length{}, false
		}
		if c.Num < 0 && f&fNeg == 0 {
			return Length{}, false
		}
		return Pct(c.Num), true
	case NumberToken:
		if c.Num == 0 && f&fNoZeroNum == 0 {
			return Px(0), true
		}
		if f&fNum != 0 {
			if c.Num < 0 && f&fNeg == 0 {
				return Length{}, false
			}
			return Px(c.Num), true
		}
		return Length{}, false
	case FunctionToken:
		if !isMathFunction(c.Value) && !(f&fAnchor != 0 && c.IsFunction("anchor")) && !(f&fAnchorSize != 0 && c.IsFunction("anchor-size")) {
			return Length{}, false
		}
		pct := catNumber
		if f&fPct != 0 {
			pct = catLength
		}
		n, cat, ok := parseCalcFuncPctA(c, pct, f&fAnchor != 0, f&fAnchorSize != 0)
		if !ok {
			return Length{}, false
		}
		switch cat {
		case catLength:
		case catPercent:
			if f&fPct == 0 {
				return Length{}, false
			}
		case catLengthPercent:
			if f&fPct == 0 {
				return Length{}, false
			}
		case catNumber:
			if f&fNum == 0 {
				return Length{}, false
			}
		default:
			return Length{}, false
		}
		if f&fNeg == 0 {
			n = &CalcNode{Op: CalcClampNonNeg, Args: []*CalcNode{n}}
		}
		// fold fully absolute expressions now
		if !n.hasRelative() {
			var lc lengthCtx
			s := n.simplify(&lc)
			if s.Op == CalcValue {
				v := clampFinite(nanTo0(s.Value))
				if s.Unit == UnitPercent {
					return Pct(v), true
				}
				return Px(v), true
			}
			return Length{Unit: UnitCalc, Calc: s}, true
		}
		return Length{Unit: UnitCalc, Calc: n}, true
	}
	return Length{}, false
}

// catLengthPercent is the category of a sum mixing lengths and percentages.
const catLengthPercent unitCat = 200

// catNumberPct is a number computed from percentages (calc(10% / 20%)):
// valid only where percentages are.
const catNumberPct unitCat = 201

// parseNumberCV parses a <number> (including math functions).
func parseNumberCV(c *ComponentValue) (float64, bool) {
	if c == nil {
		return 0, false
	}
	switch c.Type {
	case NumberToken:
		return c.Num, true
	case FunctionToken:
		if !isMathFunction(c.Value) {
			return 0, false
		}
		n, cat, ok := parseCalcFuncPct(c, catNumber)
		if !ok || cat != catNumber {
			return 0, false
		}
		v := provisionalFold(n)
		if v.Op != CalcValue {
			return 0, false
		}
		return clampFinite(nanTo0(v.Value)), true
	}
	return 0, false
}

// provisionalFold evaluates a math function at parse time, with default
// font metrics, a zero viewport and tree-counting functions as 1;
// declarations whose value depends on the element are re-resolved at
// computed-value time (see needsComputeMath).
func provisionalFold(n *CalcNode) *CalcNode {
	lc := lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 16 * 1.2, rootLineHeight: 16 * 1.2}
	return simplifyCalc(n, calcEnv{lc: &lc, provisional: true}, 0)
}

// provisionalFoldPct is provisionalFold where percentages are fractions
// of 1 (<number> | <percentage> contexts).
func provisionalFoldPct(n *CalcNode) *CalcNode {
	lc := lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 16 * 1.2, rootLineHeight: 16 * 1.2}
	return simplifyCalc(n, calcEnv{lc: &lc, provisional: true, pctNumber: true}, 0)
}

// parseIntegerCV parses an <integer> (calc() results are rounded).
func parseIntegerCV(c *ComponentValue) (int, bool) {
	if c == nil {
		return 0, false
	}
	if c.Type == NumberToken {
		if !c.IsInt {
			return 0, false
		}
		return clampInt(c.Num), true
	}
	if c.Type == FunctionToken {
		v, ok := parseNumberCV(c)
		if !ok {
			return 0, false
		}
		return clampInt(math.Round(v)), true
	}
	return 0, false
}

func clampInt(v float64) int {
	if v > 1<<30 {
		return 1 << 30
	}
	if v < -(1 << 30) {
		return -(1 << 30)
	}
	return int(v)
}

// parseNumberOrPercent returns a number where percentages map to v/100.
func parseNumberOrPercentCV(c *ComponentValue) (float64, bool) {
	if c == nil {
		return 0, false
	}
	if c.Type == PercentageToken {
		return c.Num / 100, true
	}
	if c.Type == FunctionToken && isMathFunction(c.Value) {
		n, cat, ok := parseCalcFuncPct(c, catNumber)
		if !ok {
			return 0, false
		}
		v := provisionalFoldPct(n)
		if v.Op != CalcValue || v.Unit != UnitNumber {
			return 0, false
		}
		switch cat {
		case catNumber, catNumberPct, catPercent:
			return clampFinite(nanTo0(v.Value)), true
		}
		return 0, false
	}
	return parseNumberCV(c)
}

// parseDimensionCV parses a value of the given category (angle, time,
// resolution, frequency) returning it in canonical units (deg, s, dppx, hz).
func parseDimensionCV(c *ComponentValue, want unitCat, allowZeroNumber bool) (float64, bool) {
	if c == nil {
		return 0, false
	}
	switch c.Type {
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if !ok || u.cat() != want {
			return 0, false
		}
		f, _ := canonicalFactor(u)
		return c.Num * f, true
	case NumberToken:
		if allowZeroNumber && c.Num == 0 {
			return 0, true
		}
		return 0, false
	case FunctionToken:
		if !isMathFunction(c.Value) {
			return 0, false
		}
		n, cat, ok := parseCalcFuncPct(c, catNumber)
		if !ok || cat != want {
			return 0, false
		}
		v := provisionalFold(n)
		if v.Op != CalcValue {
			return 0, false
		}
		if want == catAngle {
			// a multiple of 360deg: infinite angles act like 0deg
			const bigAngle = 360 * 1e6
			return math.Max(-bigAngle, math.Min(bigAngle, nanTo0(v.Value))), true
		}
		return clampFinite(nanTo0(v.Value)), true
	}
	return 0, false
}

func parseAngleCV(c *ComponentValue, zeroOK bool) (float64, bool) {
	return parseDimensionCV(c, catAngle, zeroOK)
}

func parseTimeCV(c *ComponentValue) (float64, bool) {
	return parseDimensionCV(c, catTime, false)
}

// isWideKeyword reports CSS-wide keywords.
func isWideKeyword(s string) bool {
	switch asciiLower(s) {
	case "inherit", "initial", "unset", "revert", "revert-layer", "default":
		return true
	}
	return false
}

// customIdent validates a <custom-ident> (excluding the given reserved words).
func customIdentCV(c *ComponentValue, reserved ...string) (string, bool) {
	if c == nil || c.Type != IdentToken {
		return "", false
	}
	if isWideKeyword(c.Value) {
		return "", false
	}
	l := asciiLower(c.Value)
	for _, r := range reserved {
		if l == r {
			return "", false
		}
	}
	return c.Value, true
}

func joinSpace(parts []string) string { return strings.Join(parts, " ") }

// ParseLength parses a CSS <length-percentage> (including calc() and
// keywords such as auto). Relative units are kept unresolved.
func ParseLength(s string) (Length, bool) {
	v := trimWS(ParseComponentValues(s))
	if len(v) != 1 {
		return Length{}, false
	}
	if v[0].Type == IdentToken {
		if u, ok := lengthKeywordUnits[asciiLower(v[0].Value)]; ok {
			return Length{Unit: u}, true
		}
		return Length{}, false
	}
	return parseLengthCV(&v[0], fNeg|fPct)
}

// calcNodeEqual reports whether a and b are the same calc tree (bounded
// depth: deeper trees compare unequal).
func calcNodeEqual(a, b *CalcNode, depth int) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || depth > 32 || a.Op != b.Op || a.Value != b.Value || a.Unit != b.Unit ||
		a.Mode != b.Mode || a.Name != b.Name || len(a.Args) != len(b.Args) {
		return false
	}
	for i := range a.Args {
		if !calcNodeEqual(a.Args[i], b.Args[i], depth+1) {
			return false
		}
	}
	return true
}

// calcMemo maps specified calc nodes to the node last computed from each
// (lengthCtx.absolutize), per Engine.
type calcMemo struct {
	m map[*CalcNode]*CalcNode
}

// maxCalcMemo bounds a calcMemo (past it, it starts again).
const maxCalcMemo = 1 << 14

func (cm *calcMemo) put(spec, computed *CalcNode) {
	if cm.m == nil || len(cm.m) >= maxCalcMemo {
		cm.m = make(map[*CalcNode]*CalcNode, 64)
	}
	cm.m[spec] = computed
}

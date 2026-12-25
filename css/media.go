package css

import (
	"math"
	"strings"
)

// MediaEnv describes the environment media queries are evaluated against.
// The zero value of the optional fields describes a typical desktop screen.
type MediaEnv struct {
	Width, Height float64 // viewport size in CSS px
	DPR           float64 // device pixel ratio (0 = 1)
	PrefersDark   bool
	Print         bool

	PrefersReducedMotion       bool
	PrefersReducedTransparency bool
	PrefersContrast            string // "", "more", "less", "custom"
	ForcedColors               bool
	NoHover                    bool // primary input cannot hover
	CoarsePointer              bool // primary pointer is coarse (touch)
	NoPointer                  bool
	Monochrome                 bool
	NoScripting                bool
	ScreenWidth, ScreenHeight  float64 // device size (0 = viewport size)
	ColorGamut                 string  // "", "srgb", "p3", "rec2020" ("" = srgb)

	// PageWidth, PageHeight: when printing, the page area size that the
	// width/height features see (0 = Width/Height). Width/Height stay the
	// layout viewport (viewport units), which shrink-to-fit widens
	// (Chromium: media queries see LayoutView::DefaultPageAreaSize).
	PageWidth, PageHeight float64
}

func (e *MediaEnv) dpr() float64 {
	if e.DPR <= 0 {
		return 1
	}
	return e.DPR
}

// MediaQueryList is a comma-separated list of media queries; empty matches all.
type MediaQueryList []*MediaQuery

// MediaQuery is one media query.
type MediaQuery struct {
	Not, Only bool
	Type      string          // "" = all
	Cond      *MediaCondition // may be nil
	Invalid   bool            // parse failure: behaves as "not all"
}

// MediaCondKind is the node type of a MediaCondition.
type MediaCondKind uint8

const (
	MCFeature MediaCondKind = iota
	MCAnd
	MCOr
	MCNot
	MCGeneral // <general-enclosed>: evaluates to unknown
	MCStyle   // container style() query (Style is set)
)

// MediaCondition is a boolean tree of media features.
type MediaCondition struct {
	Kind    MediaCondKind
	Feature *MediaFeature
	Args    []*MediaCondition
	Style   *StyleFeature // MCStyle
}

// MediaFeature is a single feature test. For range forms with two
// comparisons both Op1/Value1 (value <op1> name) and Op2/Value2 (name <op2>
// value) are set; plain "name: value" uses Op2 = "=".
type MediaFeature struct {
	Name           string // lowercased, min-/max- prefixes folded into ops
	Op1, Op2       string // "", "<", "<=", ">", ">=", "="
	Value1, Value2 *MediaValue
	Boolean        bool   // (name)
	Written        string // the feature name as written (for serialization of min-/max- forms)
}

// MediaValue is a feature value.
type MediaValue struct {
	Num   float64 // number / length in px / resolution in dppx / ratio as w/h
	Ident string
	Kind  uint8  // 0 number, 1 length, 2 ident, 3 ratio, 4 resolution
	Raw   string // serialized as written

	// rel is the length as written when it uses font- or viewport-relative
	// units (Num then holds its value for the initial font size and a zero
	// viewport): media queries resolve it against the initial font and the
	// viewport, container queries against the query container's font
	// (css-contain-3 6.1), at evaluation time.
	rel *Length
}

// px returns a length value in px, resolving relative units with lc (nil:
// the parse-time value).
func (v *MediaValue) px(lc *lengthCtx) float64 {
	if v.rel == nil || lc == nil {
		return v.Num
	}
	al := lc.absolutize(*v.rel)
	return al.Resolve(0, lc.fontSize, lc.rootFontSize, Viewport{Width: lc.vw, Height: lc.vh})
}

// relativeLength reports whether a specified length needs a context to
// resolve (anything but px-convertible absolute units).
func relativeLength(l Length) bool {
	if l.Unit == UnitCalc {
		return true
	}
	_, abs := canonicalFactor(l.Unit)
	return !abs
}

// ParseMediaQueryList parses a media query list string.
func ParseMediaQueryList(s string) MediaQueryList {
	return ParseMediaQueryListCV(trimWS(ParseComponentValues(s)))
}

// ParseMediaQueryListCV parses a media query list from component values.
func ParseMediaQueryListCV(v []ComponentValue) MediaQueryList {
	v = trimWS(v)
	if len(v) == 0 {
		return nil
	}
	var out MediaQueryList
	for _, part := range splitCommas(v) {
		part = trimWS(part)
		q, ok := parseMediaQuery(part)
		if !ok {
			q = &MediaQuery{Invalid: true}
		}
		out = append(out, q)
	}
	return out
}

func parseMediaQuery(v []ComponentValue) (*MediaQuery, bool) {
	if len(v) == 0 {
		return nil, false
	}
	q := &MediaQuery{}
	mp := &mqParser{v: v}
	// condition-only form
	if c := mp.peek(); c != nil && (c.Type == LeftParenToken || c.Type == FunctionToken) || (c != nil && c.Type == IdentToken && strings.EqualFold(c.Value, "not") && mp.peekAt(1) != nil && mp.peekAt(1).Type == LeftParenToken) {
		cond, ok := mp.condition(true)
		if !ok || !mp.done() {
			return nil, false
		}
		q.Cond = cond
		return q, true
	}
	id, ok := mp.ident()
	if !ok {
		return nil, false
	}
	switch id {
	case "not":
		q.Not = true
		id, ok = mp.ident()
	case "only":
		q.Only = true
		id, ok = mp.ident()
	}
	if !ok {
		return nil, false
	}
	switch id {
	case "only", "not", "and", "or", "layer":
		return nil, false
	}
	q.Type = id
	if mp.done() {
		return q, true
	}
	if k, ok := mp.ident(); !ok || k != "and" {
		return nil, false
	}
	cond, ok := mp.condition(false)
	if !ok || !mp.done() {
		return nil, false
	}
	q.Cond = cond
	return q, true
}

type mqParser struct {
	v         []ComponentValue
	i         int
	container bool // @container condition: style() queries are parsed
}

func (m *mqParser) skip() {
	for m.i < len(m.v) && m.v[m.i].Type == WhitespaceToken {
		m.i++
	}
}
func (m *mqParser) peek() *ComponentValue {
	m.skip()
	if m.i < len(m.v) {
		return &m.v[m.i]
	}
	return nil
}
func (m *mqParser) peekAt(k int) *ComponentValue {
	m.skip()
	j := m.i
	for n := 0; j < len(m.v); j++ {
		if m.v[j].Type == WhitespaceToken {
			continue
		}
		if n == k {
			return &m.v[j]
		}
		n++
	}
	return nil
}
func (m *mqParser) done() bool { return m.peek() == nil }
func (m *mqParser) ident() (string, bool) {
	c := m.peek()
	if c == nil || c.Type != IdentToken {
		return "", false
	}
	m.i++
	return asciiLower(c.Value), true
}

// condition parses <media-condition> (allowOr) or
// <media-condition-without-or>.
func (m *mqParser) condition(allowOr bool) (*MediaCondition, bool) {
	c := m.peek()
	if c == nil {
		return nil, false
	}
	if c.Type == IdentToken && strings.EqualFold(c.Value, "not") {
		m.i++
		in, ok := m.inParens()
		if !ok {
			return nil, false
		}
		return &MediaCondition{Kind: MCNot, Args: []*MediaCondition{in}}, true
	}
	first, ok := m.inParens()
	if !ok {
		return nil, false
	}
	var kind MediaCondKind
	args := []*MediaCondition{first}
	for {
		c := m.peek()
		if c == nil || c.Type != IdentToken {
			break
		}
		k := asciiLower(c.Value)
		if k != "and" && k != "or" {
			break
		}
		if k == "or" && !allowOr {
			return nil, false
		}
		nk := MCAnd
		if k == "or" {
			nk = MCOr
		}
		if len(args) > 1 && nk != kind {
			return nil, false // mixing and/or without parens
		}
		kind = nk
		m.i++
		n, ok := m.inParens()
		if !ok {
			return nil, false
		}
		args = append(args, n)
	}
	if len(args) == 1 {
		return first, true
	}
	return &MediaCondition{Kind: kind, Args: args}, true
}

func (m *mqParser) inParens() (*MediaCondition, bool) {
	c := m.peek()
	if c == nil {
		return nil, false
	}
	if c.Type == FunctionToken {
		m.i++
		if m.container && strings.EqualFold(c.Value, "style") {
			if q, ok := parseStyleQuery(c.Children, 0); ok {
				return q, true
			}
		}
		return &MediaCondition{Kind: MCGeneral}, true
	}
	if c.Type != LeftParenToken {
		return nil, false
	}
	m.i++
	inner := trimWS(c.Children)
	// nested condition?
	sub := &mqParser{v: inner, container: m.container}
	if f := sub.peek(); f != nil && (f.Type == LeftParenToken || f.Type == FunctionToken || (f.Type == IdentToken && strings.EqualFold(f.Value, "not"))) {
		if cond, ok := sub.condition(true); ok && sub.done() {
			return cond, true
		}
		return &MediaCondition{Kind: MCGeneral}, true
	}
	if feat, ok := parseMediaFeature(inner); ok {
		return &MediaCondition{Kind: MCFeature, Feature: feat}, true
	}
	return &MediaCondition{Kind: MCGeneral}, true
}

func isComparisonStart(c *ComponentValue) bool {
	return c != nil && c.Type == DelimToken && (c.Value == "<" || c.Value == ">" || c.Value == "=")
}

func parseMediaFeature(v []ComponentValue) (*MediaFeature, bool) {
	mp := &mqParser{v: v}
	// boolean / plain: ident [ ':' value ]
	if c := mp.peek(); c != nil && c.Type == IdentToken {
		save := mp.i
		name := asciiLower(c.Value)
		mp.i++
		if mp.done() {
			return &MediaFeature{Name: name, Boolean: true}, true
		}
		if n := mp.peek(); n != nil && n.Type == ColonToken {
			mp.i++
			val, ok := parseMediaValue(trimWS(mp.v[mp.i:]))
			if !ok {
				return nil, false
			}
			f := &MediaFeature{Name: name, Op2: "=", Value2: val, Written: name}
			switch {
			case strings.HasPrefix(name, "min-"):
				f.Name, f.Op2 = name[4:], ">="
			case strings.HasPrefix(name, "max-"):
				f.Name, f.Op2 = name[4:], "<="
			case strings.HasPrefix(name, "-webkit-min-"):
				f.Name, f.Op2 = "-webkit-"+name[12:], ">="
			case strings.HasPrefix(name, "-webkit-max-"):
				f.Name, f.Op2 = "-webkit-"+name[12:], "<="
			}
			return f, true
		}
		mp.i = save
	}
	// range: split on comparison operators
	var segs [][]ComponentValue
	var ops []string
	start := 0
	for i := 0; i < len(v); i++ {
		c := &v[i]
		if !isComparisonStart(c) {
			continue
		}
		op := c.Value
		j := i + 1
		if op != "=" && j < len(v) && v[j].Delim('=') {
			op += "="
			j++
		}
		segs = append(segs, trimWS(v[start:i]))
		ops = append(ops, op)
		start = j
		i = j - 1
	}
	segs = append(segs, trimWS(v[start:]))
	isName := func(s []ComponentValue) (string, bool) {
		if len(s) == 1 && s[0].Type == IdentToken {
			n := asciiLower(s[0].Value)
			// idents may also be values (e.g. "landscape"); names are features
			if knownMediaFeature(n) {
				return n, true
			}
		}
		return "", false
	}
	switch len(ops) {
	case 1:
		if name, ok := isName(segs[0]); ok {
			val, ok := parseMediaValue(segs[1])
			if !ok {
				return nil, false
			}
			return &MediaFeature{Name: name, Op2: ops[0], Value2: val}, true
		}
		if name, ok := isName(segs[1]); ok {
			val, ok := parseMediaValue(segs[0])
			if !ok {
				return nil, false
			}
			return &MediaFeature{Name: name, Op1: ops[0], Value1: val}, true
		}
	case 2:
		name, ok := isName(segs[1])
		if !ok {
			return nil, false
		}
		lt := func(o string) bool { return o == "<" || o == "<=" }
		gt := func(o string) bool { return o == ">" || o == ">=" }
		if !(lt(ops[0]) && lt(ops[1]) || gt(ops[0]) && gt(ops[1])) {
			return nil, false
		}
		v1, ok1 := parseMediaValue(segs[0])
		v2, ok2 := parseMediaValue(segs[2])
		if !ok1 || !ok2 {
			return nil, false
		}
		return &MediaFeature{Name: name, Op1: ops[0], Value1: v1, Op2: ops[1], Value2: v2}, true
	}
	return nil, false
}

func knownMediaFeature(n string) bool {
	switch n {
	case "width", "height", "aspect-ratio", "device-width", "device-height", "device-aspect-ratio",
		"orientation", "resolution", "-webkit-device-pixel-ratio", "color", "color-index", "monochrome",
		"color-gamut", "prefers-color-scheme", "prefers-reduced-motion", "prefers-reduced-transparency",
		"prefers-contrast", "forced-colors", "hover", "any-hover", "pointer", "any-pointer", "scan",
		"grid", "update", "overflow-block", "overflow-inline", "scripting", "display-mode",
		"inverted-colors", "dynamic-range", "video-dynamic-range", "inline-size", "block-size",
		"-webkit-transform-3d", "prefers-reduced-data", "environment-blending", "nav-controls":
		return true
	}
	return false
}

func parseMediaValue(v []ComponentValue) (*MediaValue, bool) {
	mv, ok := parseMediaValueInner(v)
	if ok {
		mv.Raw = SerializeValue(trimWS(v))
	}
	return mv, ok
}

func parseMediaValueInner(v []ComponentValue) (*MediaValue, bool) {
	v = trimWS(v)
	if len(v) == 0 {
		return nil, false
	}
	// ratio: <number> / <number>
	var nonWS []*ComponentValue
	for i := range v {
		if v[i].Type != WhitespaceToken {
			nonWS = append(nonWS, &v[i])
		}
	}
	if len(nonWS) == 3 && nonWS[1].Delim('/') {
		a, ok1 := parseNumberCV(nonWS[0])
		b, ok2 := parseNumberCV(nonWS[2])
		if !ok1 || !ok2 || a < 0 || b < 0 {
			return nil, false
		}
		r := math.Inf(1)
		if b != 0 {
			r = a / b
		}
		return &MediaValue{Num: r, Kind: 3}, true
	}
	if len(nonWS) != 1 {
		return nil, false
	}
	c := nonWS[0]
	switch c.Type {
	case IdentToken:
		return &MediaValue{Ident: asciiLower(c.Value), Kind: 2}, true
	case NumberToken:
		return &MediaValue{Num: c.Num, Kind: 0}, true
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if !ok {
			return nil, false
		}
		switch u.cat() {
		case catLength:
			lc := lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 19.2, rootLineHeight: 19.2}
			px, _ := lc.toCanonical(c.Num, u)
			mv := &MediaValue{Num: px, Kind: 1}
			if l := (Length{Value: c.Num, Unit: u}); relativeLength(l) {
				mv.rel = &l
			}
			return mv, true
		case catResolution:
			f, _ := canonicalFactor(u)
			return &MediaValue{Num: c.Num * f, Kind: 4}, true
		}
		return nil, false
	case FunctionToken:
		if l, ok := parseLengthCV(c, fNeg); ok {
			lc := lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 19.2, rootLineHeight: 19.2}
			al := lc.absolutize(l)
			mv := &MediaValue{Num: al.Resolve(0, 16, 16, Viewport{}), Kind: 1}
			if relativeLength(l) {
				mv.rel = &l
			}
			return mv, true
		}
		if n, ok := parseNumberCV(c); ok {
			return &MediaValue{Num: n, Kind: 0}, true
		}
		if r, ok := parseDimensionCV(c, catResolution, false); ok {
			return &MediaValue{Num: r, Kind: 4}, true
		}
	}
	return nil, false
}

// Matches evaluates the list; an empty list matches.
func (l MediaQueryList) Matches(env *MediaEnv) bool {
	if len(l) == 0 {
		return true
	}
	for _, q := range l {
		if q.Matches(env) {
			return true
		}
	}
	return false
}

// String serializes the list.
func (l MediaQueryList) String() string {
	parts := make([]string, len(l))
	for i, q := range l {
		parts[i] = q.String()
	}
	return strings.Join(parts, ", ")
}

// Matches evaluates one query.
func (q *MediaQuery) Matches(env *MediaEnv) bool {
	if q.Invalid {
		return false
	}
	if env == nil {
		env = &MediaEnv{Width: 1024, Height: 768}
	}
	res := true
	switch q.Type {
	case "", "all":
	case "screen":
		res = !env.Print
	case "print":
		res = env.Print
	default:
		res = false
	}
	if res && q.Cond != nil {
		res = q.Cond.eval(env.evalFeature) == triTrue
	}
	if q.Not {
		return !res
	}
	return res
}

func (q *MediaQuery) String() string {
	if q.Invalid {
		return "not all"
	}
	var parts []string
	if q.Not {
		parts = append(parts, "not")
	}
	if q.Only {
		parts = append(parts, "only")
	}
	if q.Type != "" {
		parts = append(parts, SerializeIdent(q.Type))
	}
	if q.Cond != nil {
		if q.Type != "" {
			parts = append(parts, "and")
		}
		parts = append(parts, q.Cond.String())
	}
	return strings.Join(parts, " ")
}

func (c *MediaCondition) String() string {
	switch c.Kind {
	case MCFeature:
		return "(" + c.Feature.String() + ")"
	case MCStyle:
		return "style(" + c.Style.String() + ")"
	case MCNot:
		return "not " + c.Args[0].String()
	case MCAnd, MCOr:
		sep := " and "
		if c.Kind == MCOr {
			sep = " or "
		}
		parts := make([]string, len(c.Args))
		for i, a := range c.Args {
			parts[i] = a.String()
		}
		return strings.Join(parts, sep)
	}
	return "(unknown)"
}

func (f *MediaFeature) String() string {
	if f.Boolean {
		return SerializeIdent(f.Name)
	}
	if f.Written != "" && f.Op1 == "" {
		return SerializeIdent(f.Written) + ": " + f.Value2.String()
	}
	s := ""
	if f.Op1 != "" {
		s = f.Value1.String() + " " + f.Op1 + " "
	}
	s += SerializeIdent(f.Name)
	if f.Op2 == "=" && f.Op1 == "" {
		return s + ": " + f.Value2.String()
	}
	if f.Op2 != "" {
		s += " " + f.Op2 + " " + f.Value2.String()
	}
	return s
}

func (v *MediaValue) String() string {
	if v.Raw != "" {
		return v.Raw
	}
	switch v.Kind {
	case 1:
		return FormatNumber(v.Num) + "px"
	case 2:
		return v.Ident
	case 3:
		return FormatNumber(v.Num) + " / 1"
	case 4:
		return FormatNumber(v.Num) + "dppx"
	}
	return FormatNumber(v.Num)
}

type tri uint8

const (
	triFalse tri = iota
	triTrue
	triUnknown
)

func boolTri(b bool) tri {
	if b {
		return triTrue
	}
	return triFalse
}

// FeatureEvaluator answers single feature tests.
type FeatureEvaluator func(f *MediaFeature) (result bool, known bool)

// Eval evaluates the condition using a custom feature evaluator (used for
// container queries by layout).
func (c *MediaCondition) Eval(fe FeatureEvaluator) bool {
	return c.eval(func(f *MediaFeature) tri {
		r, ok := fe(f)
		if !ok {
			return triUnknown
		}
		return boolTri(r)
	}) == triTrue
}

func (c *MediaCondition) eval(fe func(*MediaFeature) tri, se ...func(*StyleFeature) tri) tri {
	if c == nil {
		return triTrue
	}
	switch c.Kind {
	case MCFeature:
		return fe(c.Feature)
	case MCStyle:
		if len(se) == 0 || c.Style == nil {
			return triUnknown
		}
		return se[0](c.Style)
	case MCNot:
		switch c.Args[0].eval(fe, se...) {
		case triTrue:
			return triFalse
		case triFalse:
			return triTrue
		}
		return triUnknown
	case MCAnd:
		res := triTrue
		for _, a := range c.Args {
			switch a.eval(fe, se...) {
			case triFalse:
				return triFalse
			case triUnknown:
				res = triUnknown
			}
		}
		return res
	case MCOr:
		res := triFalse
		for _, a := range c.Args {
			switch a.eval(fe, se...) {
			case triTrue:
				return triTrue
			case triUnknown:
				res = triUnknown
			}
		}
		return res
	}
	return triUnknown
}

func compareNum(a float64, op string, b float64) bool {
	const eps = 1e-9
	switch op {
	case "<":
		return a < b-eps
	case "<=":
		return a <= b+eps
	case ">":
		return a > b+eps
	case ">=":
		return a >= b-eps
	case "=":
		return math.Abs(a-b) <= eps
	}
	return false
}

func flipOp(op string) string {
	switch op {
	case "<":
		return ">"
	case "<=":
		return ">="
	case ">":
		return "<"
	case ">=":
		return "<="
	}
	return op
}

// EvalRange tests a numeric feature value against f's comparisons.
func (f *MediaFeature) EvalRange(actual float64) bool {
	return f.evalRange(actual, nil)
}

// evalRange is EvalRange with relative length values resolved by lc.
func (f *MediaFeature) evalRange(actual float64, lc *lengthCtx) bool {
	ok := true
	if f.Op1 != "" && f.Value1 != nil {
		// value op1 name  <=>  name flip(op1) value
		ok = ok && compareNum(actual, flipOp(f.Op1), f.Value1.px(lc))
	}
	if f.Op2 != "" && f.Value2 != nil {
		ok = ok && compareNum(actual, f.Op2, f.Value2.px(lc))
	}
	return ok
}

func (f *MediaFeature) values() []*MediaValue {
	var out []*MediaValue
	if f.Value1 != nil {
		out = append(out, f.Value1)
	}
	if f.Value2 != nil {
		out = append(out, f.Value2)
	}
	return out
}

func (f *MediaFeature) allKind(kinds ...uint8) bool {
	for _, v := range f.values() {
		ok := false
		for _, k := range kinds {
			if v.Kind == k {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func (f *MediaFeature) identValue() (string, bool) {
	if f.Value2 != nil && f.Value2.Kind == 2 && f.Op2 == "=" && f.Op1 == "" {
		return f.Value2.Ident, true
	}
	return "", false
}

// EvalSize evaluates size features (width, height, inline-size,
// block-size, aspect-ratio, orientation) against a box; other features are
// unknown. Used for container queries.
func (f *MediaFeature) EvalSize(w, h float64) (bool, bool) {
	return evalSizeFeature(f, w, h, nil)
}

// evalSizeFeature evaluates a size feature; lc resolves relative lengths
// in the query (nil: the parse-time values).
func evalSizeFeature(f *MediaFeature, w, h float64, lc *lengthCtx) (bool, bool) {
	switch f.Name {
	case "width", "inline-size", "device-width":
		if f.Boolean {
			return w != 0, true
		}
		if !f.allKind(1) && !(f.allKind(0) && allZero(f)) {
			return false, false
		}
		return f.evalRange(w, lc), true
	case "height", "block-size", "device-height":
		if f.Boolean {
			return h != 0, true
		}
		if !f.allKind(1) && !(f.allKind(0) && allZero(f)) {
			return false, false
		}
		return f.evalRange(h, lc), true
	case "aspect-ratio", "device-aspect-ratio":
		if f.Boolean {
			return w != 0 && h != 0, true
		}
		if !f.allKind(3, 0) {
			return false, false
		}
		r := math.Inf(1)
		if h != 0 {
			r = w / h
		}
		return f.EvalRange(r), true
	case "orientation":
		if f.Boolean {
			return true, true
		}
		id, ok := f.identValue()
		if !ok {
			return false, false
		}
		switch id {
		case "portrait":
			return h >= w, true
		case "landscape":
			return w > h, true
		}
		return false, false
	}
	return false, false
}

func allZero(f *MediaFeature) bool {
	for _, v := range f.values() {
		if v.Num != 0 {
			return false
		}
	}
	return true
}

func (env *MediaEnv) evalFeature(f *MediaFeature) tri {
	r, ok := env.feature(f)
	if !ok {
		return triUnknown
	}
	return boolTri(r)
}

func (env *MediaEnv) feature(f *MediaFeature) (bool, bool) {
	sw, sh := env.ScreenWidth, env.ScreenHeight
	if sw == 0 {
		sw = env.Width
	}
	if sh == 0 {
		sh = env.Height
	}
	enumFeature := func(actual string, allowed ...string) (bool, bool) {
		if f.Boolean {
			return actual != "none" && actual != "no-preference" && actual != "0", true
		}
		id, ok := f.identValue()
		if !ok {
			return false, false
		}
		for _, a := range allowed {
			if a == id {
				return id == actual, true
			}
		}
		return false, false
	}
	intFeature := func(actual float64) (bool, bool) {
		if f.Boolean {
			return actual != 0, true
		}
		if !f.allKind(0) {
			return false, false
		}
		return f.EvalRange(actual), true
	}
	// relative units in media queries: the initial font (16px) and the
	// viewport (mediaqueries-4 1.3)
	vw, vh := env.Width, env.Height
	if env.PageWidth > 0 && env.PageHeight > 0 {
		vw, vh = env.PageWidth, env.PageHeight
	}
	lc := &lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 19.2, rootLineHeight: 19.2, vw: vw, vh: vh}
	switch f.Name {
	case "width", "height", "aspect-ratio", "orientation":
		return evalSizeFeature(f, vw, vh, lc)
	case "device-width", "device-height", "device-aspect-ratio":
		return evalSizeFeature(f, sw, sh, lc)
	case "resolution", "-webkit-device-pixel-ratio":
		if f.Boolean {
			return true, true
		}
		if f.Name == "resolution" {
			if !f.allKind(4) {
				id, ok := f.identValue()
				if ok && id == "infinite" {
					return false, true
				}
				return false, false
			}
		} else if !f.allKind(0) {
			return false, false
		}
		return f.EvalRange(env.dpr()), true
	case "color":
		if env.Monochrome {
			return intFeature(0)
		}
		return intFeature(8)
	case "color-index":
		return intFeature(0)
	case "monochrome":
		if env.Monochrome {
			return intFeature(8)
		}
		return intFeature(0)
	case "grid":
		return intFeature(0)
	case "color-gamut":
		g := env.ColorGamut
		if g == "" {
			g = "srgb"
		}
		id, ok := f.identValue()
		if f.Boolean {
			return true, true
		}
		if !ok {
			return false, false
		}
		order := map[string]int{"srgb": 1, "p3": 2, "rec2020": 3}
		w, known := order[id]
		if !known {
			return false, false
		}
		return order[g] >= w, true
	case "prefers-color-scheme":
		cs := "light"
		if env.PrefersDark {
			cs = "dark"
		}
		if f.Boolean {
			return true, true
		}
		return enumFeature(cs, "light", "dark")
	case "prefers-reduced-motion":
		v := "no-preference"
		if env.PrefersReducedMotion {
			v = "reduce"
		}
		return enumFeature(v, "no-preference", "reduce")
	case "prefers-reduced-transparency":
		v := "no-preference"
		if env.PrefersReducedTransparency {
			v = "reduce"
		}
		return enumFeature(v, "no-preference", "reduce")
	case "prefers-reduced-data":
		return enumFeature("no-preference", "no-preference", "reduce")
	case "prefers-contrast":
		v := env.PrefersContrast
		if v == "" {
			v = "no-preference"
		}
		return enumFeature(v, "no-preference", "more", "less", "custom")
	case "forced-colors":
		v := "none"
		if env.ForcedColors {
			v = "active"
		}
		return enumFeature(v, "none", "active")
	case "hover", "any-hover":
		v := "hover"
		if env.NoHover || env.Print {
			v = "none"
		}
		return enumFeature(v, "none", "hover")
	case "pointer", "any-pointer":
		v := "fine"
		if env.CoarsePointer {
			v = "coarse"
		}
		if env.NoPointer || env.Print {
			v = "none"
		}
		return enumFeature(v, "none", "coarse", "fine")
	case "scan":
		return enumFeature("progressive", "interlace", "progressive")
	case "update":
		v := "fast"
		if env.Print {
			v = "none"
		}
		return enumFeature(v, "none", "slow", "fast")
	case "overflow-block":
		v := "scroll"
		if env.Print {
			v = "paged"
		}
		return enumFeature(v, "none", "scroll", "paged")
	case "overflow-inline":
		v := "scroll"
		if env.Print {
			v = "none"
		}
		return enumFeature(v, "none", "scroll")
	case "scripting":
		v := "enabled"
		if env.NoScripting {
			v = "none"
		}
		return enumFeature(v, "none", "initial-only", "enabled")
	case "display-mode":
		return enumFeature("browser", "fullscreen", "standalone", "minimal-ui", "browser", "picture-in-picture", "window-controls-overlay")
	case "inverted-colors":
		return enumFeature("none", "none", "inverted")
	case "dynamic-range", "video-dynamic-range":
		return enumFeature("standard", "standard", "high")
	case "-webkit-transform-3d":
		return intFeature(1)
	}
	return false, false
}

package css

import "math"

// calc-size() (CSS Sizing 4 §7, formerly CSS Values 5):
//
//	calc-size( <calc-size-basis>, <calc-sum> )
//	<calc-size-basis> = <size-keyword> | <calc-sum> | <calc-size()> | any
//
// Representation: a Length whose Calc is a CalcSize node with Args[0] the
// basis and Args[1] the calculation. The basis is a CalcKeyword leaf (Name
// the keyword as written, lowercased, e.g. "auto" or "-webkit-fill-available",
// Unit its keyword unit; Name "any" for any), a <length-percentage> tree or
// a nested CalcSize node. The calculation is a <length-percentage> tree in
// which the size keyword is a CalcKeyword leaf named "size".
//
// Length.Unit is what the value "acts like" for everything but resolving
// the size: the basis keyword unit (UnitAuto, UnitMinContent, ...) for a
// keyword basis, UnitCalc for a <length-percentage> or any basis, and the
// inner value's unit for a nested basis. Code that does not know calc-size()
// therefore treats calc-size(auto, ...) as auto, while UnitCalc values
// resolve correctly through Length.Resolve (the CalcSize node evaluates
// its calculation with size bound to the basis). Keyword-basis values are
// resolved with Length.ResolveCalcSize once layout knows the keyword's size.
//
// Values are not resolved or simplified beyond "simplify a calculation
// tree" before used-value time; nesting is kept (Chromium serializes
// calc-size(calc-size(any, 30px), size) as written). prepareCalcSize
// implements "prepare for interpolation" for interpolation code.

// maxCalcSizeNodes bounds the size of a calc-size calculation after
// substituting nested calculations (the spec's UA-defined limit).
const maxCalcSizeNodes = 4096

// IsCalcSize reports whether l is a calc-size() value.
func (l Length) IsCalcSize() bool {
	return l.Calc != nil && l.Calc.Op == CalcSize && len(l.Calc.Args) == 2
}

// CalcSizeBasis returns the innermost calc-size basis of l (following
// nested calc-size() bases): a keyword Length (auto, min-content,
// max-content, fit-content, stretch, content), a <length-percentage>
// Length (px, % or UnitCalc), or Length{Unit: UnitNone} for any. ok is
// false when l is not a calc-size() value.
func (l Length) CalcSizeBasis() (basis Length, ok bool) {
	if !l.IsCalcSize() {
		return Length{}, false
	}
	b := l.Calc.Args[0]
	for d := 0; b != nil && b.Op == CalcSize && len(b.Args) == 2 && d < maxCalcDepth; d++ {
		b = b.Args[0]
	}
	switch {
	case b == nil:
		return Length{}, false
	case b.Op == CalcKeyword:
		if b.Name == "any" {
			return Length{Unit: UnitNone}, true
		}
		return Length{Unit: b.Unit}, true
	case b.Op == CalcValue && (b.Unit == UnitPx || b.Unit == UnitPercent):
		return Length{Value: b.Value, Unit: b.Unit}, true
	}
	return Length{Unit: UnitCalc, Calc: b}, true
}

// ResolveCalcSize resolves a computed calc-size() value at used-value
// time: size is the used size (px) of the innermost basis when it is a
// keyword (ignored for <length-percentage> and any bases, which resolve
// themselves), pctBase the percentage basis of the calculation (pass 0
// when percentages are indefinite). The result is finite and >= 0. A
// value that is not calc-size() resolves with ResolvePx(pctBase).
func (l Length) ResolveCalcSize(size, pctBase float64) float64 {
	if !l.IsCalcSize() {
		return l.ResolvePx(pctBase)
	}
	c := lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 16 * 1.2, rootLineHeight: 16 * 1.2}
	v := l.Calc.evalCalcSize(&c, pctBase, size, 0)
	if math.IsNaN(v) {
		return 0
	}
	return clampFinite(v)
}

// keywordValue evaluates a CalcKeyword leaf: the calc-size() size keyword
// when bound, otherwise NaN.
func (c *lengthCtx) keywordValue(n *CalcNode) float64 {
	if n.Name == "size" && c.csizeOK {
		return c.csize
	}
	return math.NaN()
}

// evalCalcSize evaluates a CalcSize node; kw is the used size of a
// keyword basis (NaN when unknown). The result is clamped at 0 (sizes are
// never negative); NaN propagates.
func (n *CalcNode) evalCalcSize(c *lengthCtx, base, kw float64, depth int) float64 {
	if len(n.Args) != 2 || n.Args[0] == nil || depth > maxCalcDepth {
		return math.NaN()
	}
	b := n.Args[0]
	size, bound := kw, true
	switch {
	case b.Op == CalcSize:
		size = b.evalCalcSize(c, base, kw, depth+1)
	case b.Op == CalcKeyword:
		bound = b.Name != "any"
	default:
		size = b.evalD(c, base, depth+1)
	}
	c2 := *c
	c2.csize, c2.csizeOK = size, bound
	v := n.Args[1].evalD(&c2, base, depth+1)
	if v < 0 {
		return 0
	}
	return v
}

// simplifyCalcSize simplifies the basis (unless a keyword) and the
// calculation of a CalcSize node.
func simplifyCalcSize(n *CalcNode, env calcEnv, depth int) *CalcNode {
	if len(n.Args) != 2 {
		return n
	}
	b := n.Args[0]
	if b != nil && b.Op != CalcKeyword {
		b = simplifyCalc(b, env, depth+1)
	}
	return &CalcNode{Op: CalcSize, Args: []*CalcNode{b, simplifyCalc(n.Args[1], env, depth+1)}}
}

// calcSizeBasisKeywords are the basis keywords any sizing property
// accepts (used to serialize specified values, which were validated
// against the property already).
var calcSizeBasisKeywords = append(append([]string{}, sizeKeywords...), "content")

// parseCalcSizeLength parses a calc-size() function for a sizing property
// whose sizing keywords are kws ("none" is never a basis). The result is
// simplified as a specified value.
func parseCalcSizeLength(fn *ComponentValue, kws []string) (Length, bool) {
	cp := &calcParser{pctAs: tLength + 1}
	n, u, ok := cp.calcSize(fn, kws)
	if !ok {
		return Length{}, false
	}
	return Length{Unit: u, Calc: simplifyCalc(n, calcEnv{}, 0)}, true
}

// specifiedCalcSize serializes a calc-size() function as a specified
// value; ok is false if it does not parse.
func specifiedCalcSize(fn *ComponentValue) (string, bool) {
	l, ok := parseCalcSizeLength(fn, calcSizeBasisKeywords)
	if !ok {
		return "", false
	}
	return l.Calc.String(), true
}

func isLengthPercentType(t calcType) bool {
	switch t.cat() {
	case catLength, catPercent, catLengthPercent:
		return true
	}
	return false
}

// calcSize parses calc-size(); u is the unit the value acts as.
func (cp *calcParser) calcSize(fn *ComponentValue, kws []string) (n *CalcNode, u Unit, ok bool) {
	if cp.depth > maxCalcDepth {
		return nil, 0, false
	}
	cp.depth++
	defer func() { cp.depth-- }()
	args := splitCommas(fn.Children)
	if len(args) != 2 {
		return nil, 0, false
	}
	a0, a1 := trimWS(args[0]), trimWS(args[1])
	if len(a0) == 0 || len(a1) == 0 {
		return nil, 0, false
	}
	var basis *CalcNode
	isAny := false
	switch {
	case len(a0) == 1 && a0[0].Type == IdentToken:
		k := asciiLower(a0[0].Value)
		if k == "any" {
			basis, u, isAny = &CalcNode{Op: CalcKeyword, Name: "any"}, UnitCalc, true
			break
		}
		found := false
		for _, a := range kws {
			if a == k && k != "none" {
				found = true
				break
			}
		}
		ku, known := lengthKeywordUnits[k]
		if !found || !known {
			return nil, 0, false
		}
		basis, u = &CalcNode{Op: CalcKeyword, Name: k, Unit: ku}, ku
	case len(a0) == 1 && a0[0].IsFunction("calc-size"):
		basis, u, ok = cp.calcSize(&a0[0], kws)
		if !ok {
			return nil, 0, false
		}
	default:
		save := cp.sizeKw
		cp.sizeKw = false
		b, t, ok := cp.sum(a0)
		cp.sizeKw = save
		if !ok || !isLengthPercentType(t) {
			return nil, 0, false
		}
		basis, u = b, UnitCalc
	}
	save := cp.sizeKw
	cp.sizeKw = !isAny
	calc, t, ok := cp.sum(a1)
	cp.sizeKw = save
	if !ok || !isLengthPercentType(t) {
		return nil, 0, false
	}
	return &CalcNode{Op: CalcSize, Args: []*CalcNode{basis, calc}}, u, true
}

// prepareCalcSize implements "prepare for interpolation" (CSS Sizing 4
// §7.2.1) on a CalcSize node: nested calc-size() bases are substituted
// away, a <length> basis becomes any and a basis with percentages becomes
// 100% (its percentages "de-percentified" into size * N), each time
// substituting the old basis for size in the calculation; then the
// calculation is simplified. The result's basis is a keyword, any or
// 100%. ok is false when the substitutions would exceed maxCalcSizeNodes
// or n is not a well-formed CalcSize node.
func prepareCalcSize(n *CalcNode) (*CalcNode, bool) {
	budget := maxCalcSizeNodes
	r, ok := prepareCalcSizeD(n, &budget, 0)
	if !ok {
		return nil, false
	}
	if calcDeeper(r.Args[1], maxCalcDepth) {
		return nil, false // walks stop at maxCalcDepth
	}
	return &CalcNode{Op: CalcSize, Args: []*CalcNode{r.Args[0], simplifyCalc(r.Args[1], calcEnv{}, 0)}}, true
}

// calcDeeper reports whether tree n is deeper than d levels.
func calcDeeper(n *CalcNode, d int) bool {
	if n == nil {
		return false
	}
	if d < 0 {
		return true
	}
	for _, a := range n.Args {
		if calcDeeper(a, d-1) {
			return true
		}
	}
	return false
}

func prepareCalcSizeD(n *CalcNode, budget *int, depth int) (*CalcNode, bool) {
	if n == nil || n.Op != CalcSize || len(n.Args) != 2 || n.Args[0] == nil || n.Args[1] == nil || depth > maxCalcDepth {
		return nil, false
	}
	b, calc := n.Args[0], n.Args[1]
	switch {
	case b.Op == CalcSize:
		inner, ok := prepareCalcSizeD(b, budget, depth+1)
		if !ok {
			return nil, false
		}
		c, ok := substituteSize(calc, inner.Args[1], budget, 0)
		if !ok {
			return nil, false
		}
		return &CalcNode{Op: CalcSize, Args: []*CalcNode{inner.Args[0], c}}, true
	case b.Op == CalcKeyword:
		return n, true
	case !b.hasPercent():
		c, ok := substituteSize(calc, b, budget, 0)
		if !ok {
			return nil, false
		}
		return &CalcNode{Op: CalcSize, Args: []*CalcNode{{Op: CalcKeyword, Name: "any"}, c}}, true
	}
	dp, ok := depercentify(b, budget, 0)
	if !ok {
		return nil, false
	}
	c, ok := substituteSize(calc, dp, budget, 0)
	if !ok {
		return nil, false
	}
	return &CalcNode{Op: CalcSize, Args: []*CalcNode{calcVal(100, UnitPercent), c}}, true
}

// substituteSize returns calc with every size keyword replaced by v
// (shared, not copied: trees are immutable). Every node built is charged
// to budget, and every substituted v costs its node count.
func substituteSize(calc, v *CalcNode, budget *int, depth int) (*CalcNode, bool) {
	if calc == nil {
		return nil, true
	}
	if depth > maxCalcDepth {
		return nil, false
	}
	if calc.Op == CalcKeyword && calc.Name == "size" {
		*budget -= calcNodeCount(v, *budget)
		return v, *budget >= 0
	}
	if len(calc.Args) == 0 {
		return calc, true
	}
	*budget--
	if *budget < 0 {
		return nil, false
	}
	out := *calc
	out.Args = make([]*CalcNode, len(calc.Args))
	for i, a := range calc.Args {
		r, ok := substituteSize(a, v, budget, depth+1)
		if !ok {
			return nil, false
		}
		out.Args[i] = r
	}
	return &out, true
}

// depercentify replaces each percentage N% in n with (size * N/100).
func depercentify(n *CalcNode, budget *int, depth int) (*CalcNode, bool) {
	if n == nil {
		return nil, true
	}
	if depth > maxCalcDepth {
		return nil, false
	}
	*budget--
	if *budget < 0 {
		return nil, false
	}
	if n.Op == CalcValue && n.Unit == UnitPercent {
		return &CalcNode{Op: CalcProduct, Args: []*CalcNode{{Op: CalcKeyword, Name: "size"}, calcVal(n.Value/100, UnitNumber)}}, true
	}
	if len(n.Args) == 0 {
		return n, true
	}
	out := *n
	out.Args = make([]*CalcNode, len(n.Args))
	for i, a := range n.Args {
		r, ok := depercentify(a, budget, depth+1)
		if !ok {
			return nil, false
		}
		out.Args[i] = r
	}
	return &out, true
}

// calcNodeCount counts the nodes of n, stopping past limit.
func calcNodeCount(n *CalcNode, limit int) int {
	if n == nil {
		return 0
	}
	c := 1
	for _, a := range n.Args {
		if c > limit {
			break
		}
		c += calcNodeCount(a, limit-c)
	}
	return c
}

// InterpolateSize is the interpolate-size property (CSS Sizing 4 §7.3):
// whether sizing keywords interpolate (via calc-size()) with lengths.
type InterpolateSize uint8

const (
	InterpolateSizeNumericOnly InterpolateSize = iota
	InterpolateSizeAllowKeywords
)

var interpolateSizeNames = []string{"numeric-only", "allow-keywords"}

func (v InterpolateSize) String() string {
	if int(v) < len(interpolateSizeNames) {
		return interpolateSizeNames[v]
	}
	return ""
}

// hasCalcSize reports a top-level calc-size() in v. @supports and
// CSS.supports() report calc-size() unsupported while layout resolves
// keyword-basis values as their basis (see layout/TODO.md), so pages take
// their fallback path; the CSSOM still accepts it.
func hasCalcSize(v []ComponentValue) bool {
	for i := range v {
		if v[i].IsFunction("calc-size") {
			return true
		}
	}
	return false
}

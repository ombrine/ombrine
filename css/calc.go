package css

import (
	"math"
	"strings"
)

// Math functions (css-values-4 §10, css-values-5 progress() and the tree-
// counting functions): parsing with type checking, "simplify a calculation
// tree", evaluation and "serialize a math function".

// CalcOp is the operation of a CalcNode.
type CalcOp uint8

const (
	CalcValue CalcOp = iota // leaf: Value with Unit
	CalcSum
	CalcProduct
	CalcNegate
	CalcInvert
	CalcMin
	CalcMax
	CalcClamp // Args: min (nil = none), val, max (nil = none)
	CalcRound // Mode; Args: A[, B]
	CalcMod
	CalcRem
	CalcAbs
	CalcSign
	CalcSin
	CalcCos
	CalcTan
	CalcAsin
	CalcAcos
	CalcAtan
	CalcAtan2
	CalcPow
	CalcSqrt
	CalcHypot
	CalcLog
	CalcExp
	CalcClampNonNeg  // max(0, x): range clamping for non-negative properties
	CalcProgress     // Args: value, start, end; Mode 1 = no-clamp
	CalcSiblingIndex // leaf: sibling-index()
	CalcSiblingCount // leaf: sibling-count()
	CalcKeyword      // leaf: symbolic <number> keyword (Name), e.g. a relative color channel
	CalcSize         // calc-size(): Args[0] basis, Args[1] calculation (calc_size.go)
	CalcAnchor       // leaf: anchor() (anchor.go): Name, Mode side|flags, Value percentage side, Args[0] fallback
	CalcAnchorSize   // leaf: anchor-size() (anchor.go): Name, Mode size|flags, Args[0] fallback
)

// Rounding strategies for CalcRound.
const (
	RoundNearest = iota
	RoundUp
	RoundDown
	RoundToZero
)

// maxCalcDepth bounds the nesting of math expressions (parsing and every
// recursive walk over a tree).
const maxCalcDepth = 64

// CalcNode is a math-function expression tree. In computed values the
// leaves are canonical units (px, deg, s, hz, dppx), numbers and %.
type CalcNode struct {
	Op    CalcOp
	Value float64
	Unit  Unit
	Mode  int
	Args  []*CalcNode
	Name  string // CalcKeyword; CalcAnchor, CalcAnchorSize: the anchor name
}

func (n *CalcNode) isNum() bool { return n != nil && n.Op == CalcValue }

func (n *CalcNode) hasPercent() bool {
	if n == nil {
		return false
	}
	if n.Op == CalcValue {
		return n.Unit == UnitPercent
	}
	for _, a := range n.Args {
		if a.hasPercent() {
			return true
		}
	}
	return false
}

// hasRelative reports leaves needing context (font/viewport units, %,
// tree-counting functions, keywords).
func (n *CalcNode) hasRelative() bool {
	if n == nil {
		return false
	}
	switch n.Op {
	case CalcValue:
		if n.Unit == UnitPercent {
			return true
		}
		_, abs := canonicalFactor(n.Unit)
		return !abs
	case CalcSiblingIndex, CalcSiblingCount, CalcKeyword, CalcAnchor, CalcAnchorSize:
		return true
	}
	for _, a := range n.Args {
		if a.hasRelative() {
			return true
		}
	}
	return false
}

// hasContextLeaves reports leaves that need the element's context to
// resolve (relative units and tree-counting functions), but not %.
func (n *CalcNode) hasContextLeaves() bool {
	if n == nil {
		return false
	}
	switch n.Op {
	case CalcValue:
		if n.Unit == UnitPercent {
			return false
		}
		_, abs := canonicalFactor(n.Unit)
		return !abs
	case CalcSiblingIndex, CalcSiblingCount:
		return true
	}
	for _, a := range n.Args {
		if a.hasContextLeaves() {
			return true
		}
	}
	return false
}

func (n *CalcNode) hasTreeCounting() bool {
	if n == nil {
		return false
	}
	if n.Op == CalcSiblingIndex || n.Op == CalcSiblingCount {
		return true
	}
	for _, a := range n.Args {
		if a.hasTreeCounting() {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// evaluation

// Eval evaluates a computed calc expression with the given percentage base.
func (n *CalcNode) Eval(pctBase float64) float64 {
	var c lengthCtx
	c.fontSize, c.rootFontSize = 16, 16
	return n.eval(&c, pctBase)
}

func (n *CalcNode) eval(c *lengthCtx, base float64) float64 { return n.evalD(c, base, 0) }

func (n *CalcNode) evalD(c *lengthCtx, base float64, depth int) float64 {
	if n == nil || depth > maxCalcDepth {
		return math.NaN()
	}
	arg := func(i int) float64 {
		if i < len(n.Args) && n.Args[i] != nil {
			return n.Args[i].evalD(c, base, depth+1)
		}
		return math.NaN()
	}
	switch n.Op {
	case CalcValue:
		if n.Unit == UnitPercent {
			return n.Value * base / 100
		}
		v, ok := c.toCanonical(n.Value, n.Unit)
		if !ok {
			return n.Value
		}
		return v
	case CalcSiblingIndex, CalcSiblingCount:
		return float64(treeCountCached(c.sib, c.el, n.Op))
	case CalcKeyword:
		return c.keywordValue(n)
	case CalcSize:
		return n.evalCalcSize(c, base, math.NaN(), depth)
	case CalcAnchor, CalcAnchorSize:
		// unresolved (layout substitutes them): the fallback
		if f := n.anchorFallback(); f != nil {
			return f.evalD(c, base, depth+1)
		}
		return math.NaN()
	case CalcSum:
		s := 0.0
		for i := range n.Args {
			if i == 0 {
				s = arg(i)
			} else {
				s += arg(i)
			}
		}
		return s
	case CalcProduct:
		p := 1.0
		for i := range n.Args {
			if i == 0 {
				p = arg(i)
			} else {
				p *= arg(i)
			}
		}
		return p
	case CalcNegate:
		return -arg(0)
	case CalcInvert:
		return 1 / arg(0)
	case CalcClampNonNeg:
		v := arg(0)
		if v < 0 {
			return 0
		}
		return v
	case CalcClamp:
		lo, hi := math.Inf(-1), math.Inf(1)
		if n.Args[0] != nil {
			lo = arg(0)
		}
		if n.Args[2] != nil {
			hi = arg(2)
		}
		return clampOp(lo, arg(1), hi)
	}
	vals := make([]float64, len(n.Args))
	for i := range n.Args {
		vals[i] = arg(i)
	}
	return evalMathOp(n.Op, n.Mode, vals)
}

// treeCount returns sibling-index() / sibling-count() of el (1 without
// an element).
func treeCount(el Element, op CalcOp) int {
	if el == nil || isNilElement(el) {
		return 1
	}
	const limit = 1 << 20 // bound the walk on huge sibling lists
	n := 1
	if op == CalcSiblingIndex {
		for s := el.PrevElementSibling(); s != nil && !isNilElement(s) && n < limit; s = s.PrevElementSibling() {
			n++
		}
		return n
	}
	// siblings in both directions (a shadow root's children have no
	// parent element to start from)
	for s := el.PrevElementSibling(); s != nil && !isNilElement(s) && n < limit; s = s.PrevElementSibling() {
		n++
	}
	for s := el.NextElementSibling(); s != nil && !isNilElement(s) && n < limit; s = s.NextElementSibling() {
		n++
	}
	return n
}

func clampOp(lo, v, hi float64) float64 {
	if math.IsNaN(lo) || math.IsNaN(v) || math.IsNaN(hi) {
		return math.NaN()
	}
	return math.Max(lo, math.Min(v, hi))
}

func minMaxOp(op CalcOp, v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	m := v[0]
	for _, x := range v {
		if math.IsNaN(x) {
			return x
		}
		if op == CalcMin {
			m = math.Min(m, x)
		} else {
			m = math.Max(m, x)
		}
	}
	return m
}

// evalMathOp evaluates a function node on canonical argument values
// (angles in degrees).
func evalMathOp(op CalcOp, mode int, v []float64) float64 {
	get := func(i int) float64 {
		if i < len(v) {
			return v[i]
		}
		return math.NaN()
	}
	a := get(0)
	const toRad = math.Pi / 180
	switch op {
	case CalcMin, CalcMax:
		return minMaxOp(op, v)
	case CalcClamp:
		return clampOp(a, get(1), get(2))
	case CalcRound:
		b := 1.0
		if len(v) > 1 {
			b = math.Abs(v[1])
		}
		return roundOp(mode, a, b)
	case CalcMod, CalcRem:
		b := get(1)
		if math.IsNaN(a) || math.IsNaN(b) || b == 0 || math.IsInf(a, 0) {
			return math.NaN()
		}
		if math.IsInf(b, 0) {
			if op == CalcMod && a != 0 && math.Signbit(a) != math.Signbit(b) {
				return math.NaN()
			}
			return a
		}
		r := math.Mod(a, b) // sign of a
		if op == CalcMod && r != 0 && math.Signbit(r) != math.Signbit(b) {
			r += b
		}
		if r == 0 {
			// zero takes the sign of the dividend (rem) or divisor (mod)
			if op == CalcMod {
				return math.Copysign(0, b)
			}
			return math.Copysign(0, a)
		}
		return r
	case CalcAbs:
		return math.Abs(a)
	case CalcSign:
		switch {
		case a > 0:
			return 1
		case a < 0:
			return -1
		}
		return a // ±0, NaN
	case CalcSin, CalcCos, CalcTan:
		if mode == 1 { // radians
			a /= toRad
		}
		switch op {
		case CalcSin:
			return trigSin(a)
		case CalcCos:
			return trigSin(a + 90)
		}
		return trigTan(a)
	case CalcAsin:
		return math.Asin(a) / toRad
	case CalcAcos:
		return math.Acos(a) / toRad
	case CalcAtan:
		return math.Atan(a) / toRad
	case CalcAtan2:
		return math.Atan2(a, get(1)) / toRad
	case CalcPow:
		b := get(1)
		if math.IsNaN(a) || math.IsNaN(b) || (math.Abs(a) == 1 && math.IsInf(b, 0)) {
			return math.NaN()
		}
		return math.Pow(a, b)
	case CalcSqrt:
		return math.Sqrt(a)
	case CalcHypot:
		if len(v) == 1 {
			return math.Abs(a)
		}
		s := 0.0
		inf := false
		for _, x := range v {
			if math.IsNaN(x) {
				return x
			}
			inf = inf || math.IsInf(x, 0)
			s += x * x
		}
		if inf {
			return math.Inf(1)
		}
		return math.Sqrt(s)
	case CalcLog:
		if len(v) > 1 {
			if v[1] == 1 {
				return math.NaN()
			}
			return math.Log(a) / math.Log(v[1])
		}
		return math.Log(a)
	case CalcExp:
		return math.Exp(a)
	case CalcProgress:
		s, e := get(1), get(2)
		if math.IsNaN(a) || math.IsNaN(s) || math.IsNaN(e) {
			return math.NaN()
		}
		num, den := a-s, e-s
		if den == 0 {
			if mode == 0 || num == 0 {
				return 0
			}
			if num > 0 {
				return math.Inf(1)
			}
			return math.Inf(-1)
		}
		p := num / den
		if mode == 0 {
			if math.IsNaN(p) {
				return 0
			}
			p = math.Max(0, math.Min(1, p))
		}
		return p
	}
	return math.NaN()
}

// trigSin is sin() of an angle in degrees, exact at multiples of 90deg.
func trigSin(deg float64) float64 {
	if math.IsInf(deg, 0) || math.IsNaN(deg) {
		return math.NaN()
	}
	m := math.Mod(deg, 360)
	if m < 0 {
		m += 360
	}
	switch m {
	case 0:
		return math.Copysign(0, deg)
	case 90:
		return 1
	case 180:
		return 0
	case 270:
		return -1
	}
	return math.Sin(deg * math.Pi / 180)
}

// trigTan is tan() of an angle in degrees, exact at the asymptotes
// (±90deg + k*360deg give ±infinity).
func trigTan(deg float64) float64 {
	if math.IsInf(deg, 0) || math.IsNaN(deg) {
		return math.NaN()
	}
	m := math.Mod(deg, 360)
	if m < 0 {
		m += 360
	}
	switch m {
	case 90:
		return math.Inf(1)
	case 270:
		return math.Inf(-1)
	case 0, 180:
		return math.Copysign(0, deg)
	}
	return math.Tan(deg * math.Pi / 180)
}

func roundOp(mode int, a, b float64) float64 {
	if math.IsNaN(a) || math.IsNaN(b) || b == 0 {
		return math.NaN()
	}
	if math.IsInf(a, 0) {
		if math.IsInf(b, 0) {
			return math.NaN()
		}
		return a
	}
	if math.IsInf(b, 0) {
		switch mode {
		case RoundUp:
			if a > 0 {
				return math.Inf(1)
			}
			return math.Copysign(0, a)
		case RoundDown:
			if a < 0 {
				return math.Inf(-1)
			}
			return math.Copysign(0, a)
		}
		return math.Copysign(0, a)
	}
	q := a / b
	var r float64
	switch mode {
	case RoundUp:
		r = math.Ceil(q)
	case RoundDown:
		r = math.Floor(q)
	case RoundToZero:
		r = math.Trunc(q)
	default:
		lo := math.Floor(q)
		r = lo
		if q-lo >= 0.5 {
			r = lo + 1
		}
	}
	res := r * b
	if res == 0 {
		return math.Copysign(0, a)
	}
	return res
}

// ---------------------------------------------------------------------------
// simplification

// calcEnv is the information available to simplify a calculation tree:
// with lc nil only absolute units convert (specified values).
type calcEnv struct {
	lc          *lengthCtx
	provisional bool // parse time: tree-counting functions count as 1
	pctNumber   bool // percentages resolve against 1 (opacity, scale)
}

// simplify converts leaves to canonical units (px, deg, s, hz, dppx) using c
// and folds every subtree it can (percentages stay unresolved).
func (n *CalcNode) simplify(c *lengthCtx) *CalcNode {
	return simplifyCalc(n, calcEnv{lc: c}, 0)
}

func calcVal(v float64, u Unit) *CalcNode { return &CalcNode{Op: CalcValue, Value: v, Unit: u} }

// resultUnit is the unit of a folded function whose arguments have unit u.
func resultUnit(op CalcOp, u Unit) Unit {
	switch op {
	case CalcSign, CalcSin, CalcCos, CalcTan, CalcPow, CalcSqrt, CalcLog, CalcExp, CalcProgress:
		return UnitNumber
	case CalcAsin, CalcAcos, CalcAtan, CalcAtan2:
		return UnitDeg
	}
	return u
}

// simplifyCalc implements css-values-4 "simplify a calculation tree". It
// never mutates n (parsed trees are shared).
func simplifyCalc(n *CalcNode, env calcEnv, depth int) *CalcNode {
	if n == nil || depth > maxCalcDepth {
		return n
	}
	switch n.Op {
	case CalcValue:
		if n.Unit == UnitPercent && env.pctNumber {
			return calcVal(n.Value/100, UnitNumber)
		}
		if n.Unit == UnitPercent || n.Unit == UnitNumber || n.Unit == UnitFr {
			return n
		}
		if f, ok := canonicalFactor(n.Unit); ok {
			if f == 1 {
				return n
			}
			return calcVal(n.Value*f, canonicalUnit(n.Unit.cat()))
		}
		if env.lc != nil {
			if v, ok := env.lc.toCanonical(n.Value, n.Unit); ok {
				return calcVal(v, canonicalUnit(n.Unit.cat()))
			}
		}
		return n
	case CalcSiblingIndex, CalcSiblingCount:
		if env.provisional {
			return calcVal(1, UnitNumber)
		}
		if env.lc != nil && env.lc.el != nil {
			return calcVal(float64(treeCountCached(env.lc.sib, env.lc.el, n.Op)), UnitNumber)
		}
		return n
	case CalcKeyword:
		return n
	case CalcSize:
		return simplifyCalcSize(n, env, depth)
	case CalcAnchor, CalcAnchorSize:
		return simplifyAnchor(n, env, depth)
	}
	args := make([]*CalcNode, len(n.Args))
	for i, a := range n.Args {
		args[i] = simplifyCalc(a, env, depth+1)
	}
	switch n.Op {
	case CalcNegate:
		a := args[0]
		if a.isNum() {
			return calcVal(-a.Value, a.Unit)
		}
		if a != nil && a.Op == CalcNegate {
			return a.Args[0]
		}
		if a != nil && a.Op == CalcSum {
			// -(sum of values) distributes like -1 * sum
			terms := make([]*CalcNode, len(a.Args))
			for i, t := range a.Args {
				if !t.isNum() {
					return &CalcNode{Op: CalcNegate, Args: args}
				}
				terms[i] = calcVal(-t.Value, t.Unit)
			}
			return simplifySum(terms, depth)
		}
		return &CalcNode{Op: CalcNegate, Args: args}
	case CalcInvert:
		a := args[0]
		if a.isNum() && a.Unit == UnitNumber {
			return calcVal(1/a.Value, UnitNumber)
		}
		if a != nil && a.Op == CalcInvert {
			return a.Args[0]
		}
		return &CalcNode{Op: CalcInvert, Args: args}
	case CalcSum:
		return simplifySum(args, depth)
	case CalcProduct:
		return simplifyProduct(args, depth)
	case CalcClampNonNeg:
		if a := args[0]; a.isNum() && a.Unit != UnitPercent {
			if a.Value < 0 {
				return calcVal(0, a.Unit)
			}
			return a
		}
		return &CalcNode{Op: CalcClampNonNeg, Args: args}
	case CalcMin, CalcMax:
		if len(args) == 1 {
			return args[0]
		}
		if u, ok := foldableUnit(args); ok {
			vals := argValues(args)
			return calcVal(minMaxOp(n.Op, vals), u)
		}
		return &CalcNode{Op: n.Op, Args: args}
	case CalcClamp:
		lo, v, hi := args[0], args[1], args[2]
		switch {
		case lo == nil && hi == nil:
			return v
		case lo == nil:
			return simplifyCalc(&CalcNode{Op: CalcMin, Args: []*CalcNode{v, hi}}, calcEnv{}, maxCalcDepth)
		case hi == nil:
			return simplifyCalc(&CalcNode{Op: CalcMax, Args: []*CalcNode{lo, v}}, calcEnv{}, maxCalcDepth)
		}
		if u, ok := foldableUnit(args); ok {
			return calcVal(clampOp(lo.Value, v.Value, hi.Value), u)
		}
		return &CalcNode{Op: CalcClamp, Args: args}
	}
	// progress() is a ratio: same-unit percentages fold too
	if n.Op == CalcProgress && len(args) == 3 && args[0].isNum() && args[1].isNum() && args[2].isNum() &&
		args[0].Unit == UnitPercent && args[1].Unit == UnitPercent && args[2].Unit == UnitPercent {
		return calcVal(evalMathOp(n.Op, n.Mode, argValues(args)), UnitNumber)
	}
	// other functions: fold when every argument is a comparable value
	if u, ok := foldableUnit(args); ok {
		return calcVal(evalMathOp(n.Op, n.Mode, argValues(args)), resultUnit(n.Op, u))
	}
	return &CalcNode{Op: n.Op, Mode: n.Mode, Args: args}
}

func argValues(args []*CalcNode) []float64 {
	v := make([]float64, len(args))
	for i, a := range args {
		v[i] = a.Value
	}
	return v
}

// foldableUnit reports whether every arg is a numeric value of one
// canonical unit (or a number), so the function can be computed without
// context. Percentages never fold: they might resolve against a negative
// basis.
func foldableUnit(args []*CalcNode) (Unit, bool) {
	var u Unit
	for i, a := range args {
		if !a.isNum() || a.Unit == UnitPercent {
			return 0, false
		}
		if i == 0 {
			u = a.Unit
		} else if a.Unit != u {
			return 0, false
		}
	}
	if len(args) == 0 {
		return 0, false
	}
	if f, abs := canonicalFactor(u); !abs || f != 1 {
		return 0, false
	}
	return u, true
}

// simplifySum flattens nested sums and combines values of the same unit.
func simplifySum(args []*CalcNode, depth int) *CalcNode {
	var terms []*CalcNode
	// nums holds the positions of the numeric terms, one per unit: a
	// value merges into it in O(units), not by scanning every term
	// (quadratic in sums of many unresolved terms)
	var numBuf [8]int
	nums := numBuf[:0]
	var add func(t *CalcNode, d int)
	add = func(t *CalcNode, d int) {
		if t != nil && t.Op == CalcSum && d < maxCalcDepth {
			for _, x := range t.Args {
				add(x, d+1)
			}
			return
		}
		if t.isNum() {
			for _, i := range nums {
				if v := terms[i]; v.Unit == t.Unit {
					terms[i] = calcVal(v.Value+t.Value, v.Unit)
					return
				}
			}
			nums = append(nums, len(terms))
		}
		terms = append(terms, t)
	}
	for _, a := range args {
		add(a, depth)
	}
	if len(terms) == 1 {
		return terms[0]
	}
	return &CalcNode{Op: CalcSum, Args: terms}
}

// simplifyProduct flattens nested products, multiplies the numbers
// together, distributes a number over a sum of values and folds products
// of values whose units cancel down to one unit or none.
func simplifyProduct(args []*CalcNode, depth int) *CalcNode {
	var kids []*CalcNode
	var add func(t *CalcNode, d int)
	add = func(t *CalcNode, d int) {
		if t != nil && t.Op == CalcProduct && d < maxCalcDepth {
			for _, x := range t.Args {
				add(x, d+1)
			}
			return
		}
		kids = append(kids, t)
	}
	for _, a := range args {
		add(a, depth)
	}
	// combine numbers
	var num *CalcNode
	var rest []*CalcNode
	for _, k := range kids {
		if k.isNum() && k.Unit == UnitNumber {
			if num == nil {
				num = calcVal(k.Value, UnitNumber)
			} else {
				num.Value *= k.Value
			}
			continue
		}
		rest = append(rest, k)
	}
	if num == nil {
		kids = rest
	} else {
		kids = append([]*CalcNode{num}, rest...)
	}
	if len(kids) == 1 {
		return kids[0]
	}
	// number * sum of values: distribute
	if len(kids) == 2 && num != nil && rest[0] != nil && rest[0].Op == CalcSum {
		all := true
		for _, t := range rest[0].Args {
			if !t.isNum() {
				all = false
				break
			}
		}
		if all {
			terms := make([]*CalcNode, len(rest[0].Args))
			for i, t := range rest[0].Args {
				terms[i] = calcVal(t.Value*num.Value, t.Unit)
			}
			return simplifySum(terms, depth)
		}
	}
	// values and inverted values whose units cancel
	if v, ok := foldProduct(kids); ok {
		return v
	}
	// fold the numeric part alone: 2rad * pi * sibling-index() is
	// 360deg * sibling-index()
	var vals, others []*CalcNode
	for _, k := range kids {
		if k.isNum() || (k != nil && k.Op == CalcInvert && k.Args[0].isNum()) {
			vals = append(vals, k)
		} else {
			others = append(others, k)
		}
	}
	if len(vals) > 1 && len(others) > 0 {
		if v, ok := foldProduct(vals); ok {
			return &CalcNode{Op: CalcProduct, Args: append([]*CalcNode{v}, others...)}
		}
	}
	return &CalcNode{Op: CalcProduct, Args: kids}
}

func foldProduct(kids []*CalcNode) (*CalcNode, bool) {
	type ue struct {
		u Unit
		e int
	}
	var units []ue
	val := 1.0
	for i, k := range kids {
		inv := false
		if k != nil && k.Op == CalcInvert && k.Args[0].isNum() {
			k, inv = k.Args[0], true
		}
		if !k.isNum() {
			return nil, false
		}
		x := k.Value
		if inv {
			x = 1 / x
		}
		if i == 0 {
			val = x
		} else {
			val *= x
		}
		if k.Unit == UnitNumber {
			continue
		}
		e := 1
		if inv {
			e = -1
		}
		found := false
		for j := range units {
			if units[j].u == k.Unit {
				units[j].e += e
				found = true
			}
		}
		if !found {
			units = append(units, ue{k.Unit, e})
		}
	}
	res := UnitNumber
	for _, x := range units {
		switch x.e {
		case 0:
		case 1:
			if res != UnitNumber {
				return nil, false
			}
			res = x.u
		default:
			return nil, false
		}
	}
	return calcVal(val, res), true
}

// ---------------------------------------------------------------------------
// serialization (css-values-4 "serialize a math function")

var calcFuncNames = map[CalcOp]string{CalcMin: "min", CalcMax: "max", CalcClamp: "clamp", CalcRound: "round",
	CalcMod: "mod", CalcRem: "rem", CalcAbs: "abs", CalcSign: "sign", CalcSin: "sin", CalcCos: "cos",
	CalcTan: "tan", CalcAsin: "asin", CalcAcos: "acos", CalcAtan: "atan", CalcAtan2: "atan2",
	CalcPow: "pow", CalcSqrt: "sqrt", CalcHypot: "hypot", CalcLog: "log", CalcExp: "exp",
	CalcProgress: "progress", CalcSiblingIndex: "sibling-index", CalcSiblingCount: "sibling-count",
	CalcSize: "calc-size"}

// String serializes the expression as a math function.
func (n *CalcNode) String() string {
	var b strings.Builder
	n.writeFunc(&b, 0)
	return b.String()
}

// writeNumeric writes a numeric value; non-finite values are written as
// a product with 1 in the unit ("NaN * 1px").
func writeNumeric(b *strings.Builder, v float64, u Unit) {
	if v == 0 && math.Signbit(v) && u != UnitNumber && u != UnitPercent {
		// keep the sign of -0em: the serialization is re-parsed (style
		// attribute) and sign(-0em) must stay -0
		b.WriteByte('-')
	}
	b.WriteString(FormatNumber(v))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		if u != UnitNumber {
			b.WriteString(" * 1")
			b.WriteString(u.String())
		}
		return
	}
	b.WriteString(u.String())
}

func calcWrapped(op CalcOp) bool {
	switch op {
	case CalcSin, CalcCos, CalcTan, CalcAsin, CalcAcos, CalcAtan, CalcAtan2, CalcPow, CalcSqrt, CalcExp, CalcLog:
		return true
	}
	return false
}

// writeFunc serializes n as a top-level math function.
func (n *CalcNode) writeFunc(b *strings.Builder, depth int) {
	if n == nil {
		b.WriteString("none")
		return
	}
	switch n.Op {
	case CalcClampNonNeg:
		n.Args[0].writeFunc(b, depth)
		return
	case CalcAnchor, CalcAnchorSize:
		n.writeAnchor(b, depth)
		return
	case CalcValue:
		b.WriteString("calc(")
		writeNumeric(b, n.Value+0, n.Unit) // +0: a top-level -0 serializes as 0
		b.WriteByte(')')
		return
	case CalcSum, CalcProduct, CalcNegate, CalcInvert, CalcKeyword:
		b.WriteString("calc(")
		n.writeTree(b, depth+1, true)
		b.WriteByte(')')
		return
	}
	if depth == 0 && calcWrapped(n.Op) {
		// Chromium keeps calc() around a top-level trig/exponential
		// function (calc-complex-unresolved-serialize.html)
		b.WriteString("calc(")
		n.writeFunc(b, depth+1)
		b.WriteByte(')')
		return
	}
	b.WriteString(calcFuncNames[n.Op])
	b.WriteByte('(')
	if n.Op == CalcRound && n.Mode != RoundNearest {
		b.WriteString([...]string{"nearest", "up", "down", "to-zero"}[n.Mode])
		b.WriteString(", ")
	}
	if n.Op == CalcProgress && n.Mode == 1 {
		b.WriteString("no-clamp ")
	}
	for i, a := range n.Args {
		if i > 0 {
			b.WriteString(", ")
		}
		a.writeTree(b, depth+1, true)
	}
	b.WriteByte(')')
}

// writeTree implements "serialize a calculation tree"; bare drops the
// outer parentheses of a sum or product.
func (n *CalcNode) writeTree(b *strings.Builder, depth int, bare bool) {
	if n == nil {
		b.WriteString("none")
		return
	}
	if depth > maxCalcDepth {
		b.WriteString("0")
		return
	}
	open := func() {
		if !bare {
			b.WriteByte('(')
		}
	}
	closeP := func() {
		if !bare {
			b.WriteByte(')')
		}
	}
	switch n.Op {
	case CalcValue:
		writeNumeric(b, n.Value, n.Unit)
	case CalcKeyword:
		b.WriteString(n.Name)
	case CalcClampNonNeg:
		n.Args[0].writeTree(b, depth+1, bare)
	case CalcNegate:
		open()
		b.WriteString("-1 * ")
		n.Args[0].writeTree(b, depth+1, false)
		closeP()
	case CalcInvert:
		open()
		b.WriteString("1 / ")
		n.Args[0].writeTree(b, depth+1, false)
		closeP()
	case CalcSum:
		open()
		for i, a := range sortCalcChildren(n.Args) {
			switch {
			case i == 0:
				a.writeTree(b, depth+1, false)
			case a != nil && a.Op == CalcNegate:
				b.WriteString(" - ")
				a.Args[0].writeTree(b, depth+1, false)
			case a.isNum() && a.Value < 0:
				b.WriteString(" - ")
				writeNumeric(b, -a.Value, a.Unit)
			case a.isNum():
				b.WriteString(" + ")
				writeNumeric(b, a.Value+0, a.Unit) // the sign of a zero term is moot
			default:
				b.WriteString(" + ")
				a.writeTree(b, depth+1, false)
			}
		}
		closeP()
	case CalcProduct:
		open()
		for i, a := range sortCalcChildren(n.Args) {
			switch {
			case i == 0:
				a.writeTree(b, depth+1, false)
			case a != nil && a.Op == CalcInvert:
				b.WriteString(" / ")
				a.Args[0].writeTree(b, depth+1, false)
			default:
				b.WriteString(" * ")
				a.writeTree(b, depth+1, false)
			}
		}
		closeP()
	default:
		n.writeFunc(b, depth+1)
	}
}

// sortCalcChildren orders sum/product children: the number, the
// percentage, dimensions by unit, then everything else in order.
func sortCalcChildren(kids []*CalcNode) []*CalcNode {
	out := make([]*CalcNode, 0, len(kids))
	used := make([]bool, len(kids))
	pick := func(match func(k *CalcNode) bool, first bool) {
		for i, k := range kids {
			if !used[i] && match(k) {
				used[i] = true
				out = append(out, k)
				if first {
					return
				}
			}
		}
	}
	pick(func(k *CalcNode) bool { return k.isNum() && k.Unit == UnitNumber }, true)
	pick(func(k *CalcNode) bool { return k.isNum() && k.Unit == UnitPercent }, true)
	start := len(out)
	pick(func(k *CalcNode) bool { return k.isNum() && k.Unit != UnitNumber && k.Unit != UnitPercent }, false)
	dims := out[start:]
	for i := 1; i < len(dims); i++ { // stable insertion sort by unit name
		for j := i; j > 0 && dims[j].Unit.String() < dims[j-1].Unit.String(); j-- {
			dims[j], dims[j-1] = dims[j-1], dims[j]
		}
	}
	pick(func(k *CalcNode) bool { return true }, false)
	return out
}

// ---------------------------------------------------------------------------
// types (css-values-4 §10.7, css-typed-om "type" with percent hints)

const (
	tLength = iota
	tAngle
	tTime
	tFreq
	tRes
	tFlex
	tPercent
	nCalcBase
)

// calcType maps base types to exponents; hint is the percent hint plus
// one (0 = none).
type calcType struct {
	e    [nCalcBase]int8
	hint int8
}

func baseOfCat(c unitCat) int {
	switch c {
	case catLength:
		return tLength
	case catAngle:
		return tAngle
	case catTime:
		return tTime
	case catFreq:
		return tFreq
	case catResolution:
		return tRes
	case catFlex:
		return tFlex
	case catPercent:
		return tPercent
	}
	return -1
}

func (t calcType) applyHint(h int8) calcType {
	if h == 0 {
		return t
	}
	if int(h-1) != tPercent {
		t.e[h-1] += t.e[tPercent]
		t.e[tPercent] = 0
	}
	t.hint = h
	return t
}

func (t calcType) hasNonPercent() bool {
	for i := 0; i < nCalcBase; i++ {
		if i != tPercent && t.e[i] != 0 {
			return true
		}
	}
	return false
}

func addTypes(a, b calcType) (calcType, bool) {
	if a.hint != 0 && b.hint != 0 && a.hint != b.hint {
		return a, false
	}
	if a.hint != 0 && b.hint == 0 {
		b = b.applyHint(a.hint)
	} else if b.hint != 0 && a.hint == 0 {
		a = a.applyHint(b.hint)
	}
	if a.e == b.e {
		return a, true
	}
	if a.hint == 0 && (a.e[tPercent] != 0 || b.e[tPercent] != 0) && (a.hasNonPercent() || b.hasNonPercent()) {
		for h := 0; h < nCalcBase; h++ {
			if h == tPercent {
				continue
			}
			a2, b2 := a.applyHint(int8(h+1)), b.applyHint(int8(h+1))
			if a2.e == b2.e {
				return a2, true
			}
		}
	}
	return a, false
}

func mulTypes(a, b calcType) (calcType, bool) {
	if a.hint != 0 && b.hint != 0 && a.hint != b.hint {
		return a, false
	}
	if a.hint != 0 && b.hint == 0 {
		b = b.applyHint(a.hint)
	} else if b.hint != 0 && a.hint == 0 {
		a = a.applyHint(b.hint)
	}
	for i := range a.e {
		s := int(a.e[i]) + int(b.e[i])
		if s > 32 || s < -32 {
			return a, false
		}
		a.e[i] = int8(s)
	}
	return a, true
}

func (t calcType) invert() calcType {
	for i := range t.e {
		t.e[i] = -t.e[i]
	}
	return t
}

// isNumber reports a type with no base entries (percent hints allowed).
func (t calcType) isNumber() bool { return t.e == [nCalcBase]int8{} }

// cat maps a type to the unit category callers check.
func (t calcType) cat() unitCat {
	base, n := -1, 0
	for i, x := range t.e {
		if x == 0 {
			continue
		}
		if x != 1 {
			return catInvalid
		}
		base, n = i, n+1
	}
	switch {
	case n == 0:
		if t.hint == 0 {
			return catNumber
		}
		return catNumberPct
	case n > 1:
		return catInvalid
	case base == tPercent:
		return catPercent
	}
	if t.hint != 0 {
		if base == tLength && int(t.hint-1) == tLength {
			return catLengthPercent
		}
		return catInvalid
	}
	switch base {
	case tLength:
		return catLength
	case tAngle:
		return catAngle
	case tTime:
		return catTime
	case tFreq:
		return catFreq
	case tRes:
		return catResolution
	case tFlex:
		return catFlex
	}
	return catInvalid
}

// ---------------------------------------------------------------------------
// parsing

// Percentage typing contexts for calcParser.pctAs.
const (
	pctLoose  int8 = -1 // context unknown: % mixes with any one dimension
	pctStrict int8 = 0  // % resolves against a number (or is not allowed)
)

type calcParser struct {
	vars     map[string]float64 // relative color channel keywords (numbers)
	keywords []string           // symbolic <number> keywords kept as leaves
	sizeKw   bool               // the <length> keyword size (a calc-size() calculation)
	pctAs    int8               // pctLoose, pctStrict or base type + 1
	depth    int
	// anchor / anchorSize allow anchor() / anchor-size() (anchor.go)
	anchor, anchorSize bool
}

// parseCalcFunc parses a math function component value.
func parseCalcFunc(fn *ComponentValue, vars map[string]float64) (*CalcNode, unitCat, bool) {
	cp := &calcParser{vars: vars, pctAs: pctLoose}
	n, t, ok := cp.function(fn)
	if !ok {
		return nil, 0, false
	}
	c := t.cat()
	if c == catInvalid {
		return nil, 0, false
	}
	return n, c, true
}

// parseCalcFuncPct parses a math function where percentages resolve
// against the given category (catLength, ...; catNumber: strict).
func parseCalcFuncPct(fn *ComponentValue, pct unitCat) (*CalcNode, unitCat, bool) {
	return parseCalcFuncPctA(fn, pct, false, false)
}

// parseCalcFuncPctA is parseCalcFuncPct where anchor() / anchor-size()
// may be allowed (anchor.go).
func parseCalcFuncPctA(fn *ComponentValue, pct unitCat, anchor, anchorSize bool) (*CalcNode, unitCat, bool) {
	cp := &calcParser{pctAs: pctStrict, anchor: anchor, anchorSize: anchorSize}
	if b := baseOfCat(pct); b >= 0 && b != tPercent {
		cp.pctAs = int8(b + 1)
	}
	n, t, ok := cp.function(fn)
	if !ok {
		return nil, 0, false
	}
	c := t.cat()
	if c == catInvalid {
		return nil, 0, false
	}
	return n, c, true
}

var numberType = calcType{}

var calcFuncOps = map[string]CalcOp{"min": CalcMin, "max": CalcMax, "hypot": CalcHypot, "mod": CalcMod, "rem": CalcRem,
	"atan2": CalcAtan2, "sin": CalcSin, "cos": CalcCos, "tan": CalcTan, "asin": CalcAsin, "acos": CalcAcos,
	"atan": CalcAtan, "sqrt": CalcSqrt, "exp": CalcExp}

func (cp *calcParser) function(fn *ComponentValue) (*CalcNode, calcType, bool) {
	if cp.depth > maxCalcDepth {
		return nil, numberType, false
	}
	cp.depth++
	n, t, ok := cp.function1(fn)
	cp.depth--
	return n, t, ok
}

func (cp *calcParser) function1(fn *ComponentValue) (*CalcNode, calcType, bool) {
	name := asciiLower(fn.Value)
	args := splitCommas(fn.Children)
	fail := func() (*CalcNode, calcType, bool) { return nil, numberType, false }
	// sameArgs parses comma-separated sums that must share one type
	sameArgs := func(list [][]ComponentValue) ([]*CalcNode, calcType, bool) {
		var nodes []*CalcNode
		var t calcType
		for i, a := range list {
			n, ct, ok := cp.sum(trimWS(a))
			if !ok {
				return nil, t, false
			}
			if i == 0 {
				t = ct
			} else if t, ok = addTypes(t, ct); !ok {
				return nil, t, false
			}
			nodes = append(nodes, n)
		}
		return nodes, t, len(nodes) > 0
	}
	switch name {
	case "calc", "-webkit-calc", "-moz-calc":
		if len(args) != 1 {
			return fail()
		}
		return cp.sum(trimWS(args[0]))
	case "anchor", "anchor-size":
		if (name == "anchor" && !cp.anchor) || (name == "anchor-size" && !cp.anchorSize) {
			return fail()
		}
		return cp.anchorFunc(fn, name == "anchor-size")
	case "sibling-index", "sibling-count":
		if len(trimWS(fn.Children)) != 0 {
			return fail()
		}
		op := CalcSiblingIndex
		if name == "sibling-count" {
			op = CalcSiblingCount
		}
		return &CalcNode{Op: op}, numberType, true
	case "min", "max", "hypot":
		nodes, t, ok := sameArgs(args)
		if !ok {
			return fail()
		}
		op := calcFuncOps[name]
		return &CalcNode{Op: op, Args: nodes}, t, true
	case "clamp":
		if len(args) != 3 {
			return fail()
		}
		nodes := make([]*CalcNode, 3)
		var t calcType
		first := true
		for i, a := range args {
			a = trimWS(a)
			if (i == 0 || i == 2) && len(a) == 1 && a[0].Type == IdentToken && strings.EqualFold(a[0].Value, "none") {
				continue
			}
			n, ct, ok := cp.sum(a)
			if !ok {
				return fail()
			}
			if first {
				t, first = ct, false
			} else if t, ok = addTypes(t, ct); !ok {
				return fail()
			}
			nodes[i] = n
		}
		return &CalcNode{Op: CalcClamp, Args: nodes}, t, true
	case "round":
		mode := RoundNearest
		if len(args) > 0 {
			a := trimWS(args[0])
			if len(a) == 1 && a[0].Type == IdentToken {
				m := -1
				switch asciiLower(a[0].Value) {
				case "nearest":
					m = RoundNearest
				case "up":
					m = RoundUp
				case "down":
					m = RoundDown
				case "to-zero":
					m = RoundToZero
				}
				if m >= 0 {
					mode = m
					args = args[1:]
				}
			}
		}
		if len(args) < 1 || len(args) > 2 {
			return fail()
		}
		nodes, t, ok := sameArgs(args)
		if !ok || (len(nodes) == 1 && !t.isNumber()) {
			return fail() // the interval may only be omitted for numbers
		}
		return &CalcNode{Op: CalcRound, Mode: mode, Args: nodes}, t, true
	case "mod", "rem", "atan2":
		if len(args) != 2 {
			return fail()
		}
		nodes, t, ok := sameArgs(args)
		if !ok {
			return fail()
		}
		op := calcFuncOps[name]
		if op == CalcAtan2 {
			return &CalcNode{Op: op, Args: nodes}, calcType{e: [nCalcBase]int8{tAngle: 1}}, true
		}
		return &CalcNode{Op: op, Args: nodes}, t, true
	case "progress":
		mode := 0
		if len(args) > 0 {
			a := trimWS(args[0])
			if len(a) > 0 && a[0].Type == IdentToken && strings.EqualFold(a[0].Value, "no-clamp") {
				if len(a) < 2 || a[1].Type != WhitespaceToken {
					return fail()
				}
				mode = 1
				args = append([][]ComponentValue{a[1:]}, args[1:]...)
			}
		}
		if len(args) != 3 {
			return fail()
		}
		nodes, t, ok := sameArgs(args)
		if !ok {
			return fail()
		}
		rt := numberType
		rt.hint = t.hint
		if t.e[tPercent] != 0 && t.hint == 0 {
			rt.hint = int8(tPercent + 1)
		}
		return &CalcNode{Op: CalcProgress, Mode: mode, Args: nodes}, rt, true
	case "abs", "sign", "sin", "cos", "tan", "asin", "acos", "atan", "sqrt", "exp":
		if len(args) != 1 {
			return fail()
		}
		n, t, ok := cp.sum(trimWS(args[0]))
		if !ok {
			return fail()
		}
		num := t.isNumber()
		switch name {
		case "abs":
			return &CalcNode{Op: CalcAbs, Args: []*CalcNode{n}}, t, true
		case "sign":
			rt := numberType
			rt.hint = t.hint
			if t.e[tPercent] != 0 && t.hint == 0 {
				rt.hint = int8(tPercent + 1) // an unresolved % stays visible
			}
			return &CalcNode{Op: CalcSign, Args: []*CalcNode{n}}, rt, true
		case "sin", "cos", "tan":
			if !num && t.cat() != catAngle {
				return fail()
			}
			op := calcFuncOps[name]
			mode := 0
			if num {
				mode = 1 // a number argument is in radians
			}
			return &CalcNode{Op: op, Mode: mode, Args: []*CalcNode{n}}, numberType, true
		case "asin", "acos", "atan":
			if !num {
				return fail()
			}
			op := calcFuncOps[name]
			return &CalcNode{Op: op, Args: []*CalcNode{n}}, calcType{e: [nCalcBase]int8{tAngle: 1}}, true
		default:
			if !num {
				return fail()
			}
			op := calcFuncOps[name]
			return &CalcNode{Op: op, Args: []*CalcNode{n}}, t, true
		}
	case "pow", "log":
		if len(args) < 1 || len(args) > 2 || (name == "pow" && len(args) != 2) {
			return fail()
		}
		nodes, t, ok := sameArgs(args)
		if !ok || !t.isNumber() {
			return fail()
		}
		op := CalcPow
		if name == "log" {
			op = CalcLog
		}
		return &CalcNode{Op: op, Args: nodes}, t, true
	}
	return fail()
}

// sum parses <calc-sum>.
func (cp *calcParser) sum(v []ComponentValue) (*CalcNode, calcType, bool) {
	if len(v) == 0 {
		return nil, numberType, false
	}
	// split on top-level + / - delims surrounded by whitespace
	var nodes []*CalcNode
	var t calcType
	start := 0
	neg := false
	term := func(seg []ComponentValue, minus bool) bool {
		n, ct, ok := cp.product(trimWS(seg))
		if !ok {
			return false
		}
		if len(nodes) == 0 {
			t = ct
		} else if t, ok = addTypes(t, ct); !ok {
			return false
		}
		if minus {
			n = &CalcNode{Op: CalcNegate, Args: []*CalcNode{n}}
		}
		nodes = append(nodes, n)
		return true
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c.Type == DelimToken && (c.Value == "+" || c.Value == "-") {
			if i == 0 || i == len(v)-1 || v[i-1].Type != WhitespaceToken || v[i+1].Type != WhitespaceToken {
				return nil, t, false
			}
			if !term(v[start:i], neg) {
				return nil, t, false
			}
			neg = c.Value == "-"
			start = i + 1
		}
	}
	if !term(v[start:], neg) {
		return nil, t, false
	}
	if len(nodes) == 1 {
		return nodes[0], t, true
	}
	return &CalcNode{Op: CalcSum, Args: nodes}, t, true
}

// product parses <calc-product>.
func (cp *calcParser) product(v []ComponentValue) (*CalcNode, calcType, bool) {
	var nodes []*CalcNode
	var t calcType
	expectValue := true
	divide := false
	for i := 0; i < len(v); i++ {
		c := &v[i]
		if c.Type == WhitespaceToken {
			continue
		}
		if expectValue {
			n, ct, ok := cp.value(c)
			if !ok {
				return nil, t, false
			}
			if divide {
				n = &CalcNode{Op: CalcInvert, Args: []*CalcNode{n}}
				ct = ct.invert()
			}
			if len(nodes) == 0 {
				t = ct
			} else if t, ok = mulTypes(t, ct); !ok {
				return nil, t, false
			}
			nodes = append(nodes, n)
			expectValue = false
			continue
		}
		if c.Delim('*') {
			divide = false
		} else if c.Delim('/') {
			divide = true
		} else {
			return nil, t, false
		}
		expectValue = true
	}
	if expectValue || len(nodes) == 0 {
		return nil, t, false
	}
	if len(nodes) == 1 {
		return nodes[0], t, true
	}
	return &CalcNode{Op: CalcProduct, Args: nodes}, t, true
}

// value parses <calc-value>.
func (cp *calcParser) value(c *ComponentValue) (*CalcNode, calcType, bool) {
	switch c.Type {
	case NumberToken:
		return calcVal(c.Num, UnitNumber), numberType, true
	case PercentageToken:
		n := calcVal(c.Num, UnitPercent)
		switch {
		case cp.pctAs == pctLoose:
			return n, calcType{e: [nCalcBase]int8{tPercent: 1}}, true
		case cp.pctAs == pctStrict:
			return n, calcType{e: [nCalcBase]int8{tPercent: 1}, hint: tPercent + 1}, true
		}
		var t calcType
		t.e[cp.pctAs-1] = 1
		t.hint = cp.pctAs
		return n, t, true
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if !ok {
			return nil, numberType, false
		}
		b := baseOfCat(u.cat())
		if b < 0 || b == tFlex {
			return nil, numberType, false
		}
		var t calcType
		t.e[b] = 1
		return calcVal(c.Num, u), t, true
	case IdentToken:
		name := asciiLower(c.Value)
		if cp.vars != nil {
			if v, ok := cp.vars[name]; ok {
				return calcVal(v, UnitNumber), numberType, true
			}
		}
		if cp.sizeKw && name == "size" {
			return &CalcNode{Op: CalcKeyword, Name: "size"}, calcType{e: [nCalcBase]int8{tLength: 1}}, true
		}
		for _, k := range cp.keywords {
			if k == name {
				return &CalcNode{Op: CalcKeyword, Name: k}, numberType, true
			}
		}
		switch name {
		case "e":
			return calcVal(math.E, UnitNumber), numberType, true
		case "pi":
			return calcVal(math.Pi, UnitNumber), numberType, true
		case "infinity":
			return calcVal(math.Inf(1), UnitNumber), numberType, true
		case "-infinity":
			return calcVal(math.Inf(-1), UnitNumber), numberType, true
		case "nan":
			return calcVal(math.NaN(), UnitNumber), numberType, true
		}
		return nil, numberType, false
	case LeftParenToken:
		if cp.depth > maxCalcDepth {
			return nil, numberType, false
		}
		cp.depth++
		n, t, ok := cp.sum(trimWS(c.Children))
		cp.depth--
		return n, t, ok
	case FunctionToken:
		if !isMathFunction(c.Value) && !(cp.anchor && c.IsFunction("anchor")) && !(cp.anchorSize && c.IsFunction("anchor-size")) {
			return nil, numberType, false
		}
		return cp.function(c)
	}
	return nil, numberType, false
}

// ---------------------------------------------------------------------------
// math that needs the element: resolved at computed-value time

// relativeUnitToken reports a dimension token in a unit that needs the
// element's context (font, viewport or container relative).
func relativeUnitToken(c *ComponentValue) bool {
	if c.Type != DimensionToken {
		return false
	}
	u, ok := unitNames[asciiLower(c.Unit)]
	if !ok {
		return false
	}
	_, abs := canonicalFactor(u)
	return !abs
}

// mathScan reports whether v contains a relative-unit dimension or a
// tree-counting function.
func mathScan(v []ComponentValue, depth int) (rel, tree bool) {
	if depth > maxCalcDepth {
		return false, false
	}
	for i := range v {
		c := &v[i]
		if relativeUnitToken(c) {
			rel = true
		}
		if c.Type == FunctionToken {
			if n := asciiLower(c.Value); n == "sibling-index" || n == "sibling-count" {
				tree = true
			}
		}
		if len(c.Children) > 0 {
			r, t := mathScan(c.Children, depth+1)
			rel, tree = rel || r, tree || t
		}
		if rel && tree {
			return
		}
	}
	return
}

// needsComputeMath reports whether a declaration value contains a math
// function that property parsers would fold with placeholder context:
// tree-counting functions anywhere, or relative units in a math function
// whose result is not a length (sign(1em - 16px), atan2(1em, -1em)).
// Length-valued math keeps its tree and resolves in lengthCtx.absolutize.
func needsComputeMath(v []ComponentValue) bool {
	if rel, tree := mathScan(v, 0); tree {
		return true
	} else if !rel {
		return false
	}
	return needsComputeMathD(v, 0)
}

// needsComputeMathD finds a math function with relative units whose
// result is not a length (v is known to contain relative units).
func needsComputeMathD(v []ComponentValue, depth int) bool {
	if depth > maxCalcDepth {
		return false
	}
	for i := range v {
		c := &v[i]
		if len(c.Children) == 0 {
			continue
		}
		if c.Type == FunctionToken && isMathFunction(c.Value) {
			if rel, _ := mathScan(c.Children, depth); !rel {
				continue
			}
			cp := &calcParser{pctAs: pctLoose}
			n, t, ok := cp.function(c)
			if !ok {
				continue // percentages typed as lengths only: a length
			}
			switch t.cat() {
			case catLength, catLengthPercent, catPercent, catInvalid:
				continue
			}
			if n.hasContextLeaves() {
				return true
			}
			continue
		}
		if needsComputeMathD(c.Children, depth+1) {
			return true
		}
	}
	return false
}

// resolveComputeMath returns v with every math function that depends on
// the element simplified in lc (percentages stay), for re-parsing at
// computed-value time. v is not modified.
func resolveComputeMath(v []ComponentValue, lc *lengthCtx) []ComponentValue {
	return resolveComputeMathD(v, lc, 0)
}

func resolveComputeMathD(v []ComponentValue, lc *lengthCtx, depth int) []ComponentValue {
	if depth > maxCalcDepth {
		return v
	}
	var out []ComponentValue
	for i := range v {
		c := &v[i]
		var repl *ComponentValue
		switch {
		case c.Type == FunctionToken && isMathFunction(c.Value):
			if rel, tree := mathScan([]ComponentValue{*c}, depth); rel || tree {
				if n, ok := parseSpecifiedMath(c, nil); ok {
					s := simplifyCalc(n, calcEnv{lc: lc}, 0)
					if r := trimWS(ParseComponentValues(s.String())); len(r) == 1 {
						repl = &r[0]
					}
				}
			}
		case len(c.Children) > 0:
			ch := resolveComputeMathD(c.Children, lc, depth+1)
			if &ch[0] != &c.Children[0] {
				cc := *c
				cc.Children = ch
				repl = &cc
			}
		}
		if repl != nil && out == nil {
			out = make([]ComponentValue, len(v))
			copy(out, v)
		}
		if repl != nil {
			out[i] = *repl
		}
	}
	if out == nil {
		return v
	}
	return out
}

// withoutTreeCounting drops declarations using sibling-index() or
// sibling-count(): they are invalid outside element styles (@page,
// descriptors; csswg-drafts#10982).
func withoutTreeCounting(ds []Declaration) []Declaration {
	out := ds[:0:0]
	for _, d := range ds {
		if _, tree := mathScan(d.Value, 0); tree {
			continue
		}
		out = append(out, d)
	}
	return out
}

// computeMathLC is the length context for resolving math in property d at
// computed-value time: font-* properties resolve font-relative units
// against the parent's font (css-values-4 §6.1.1).
func computeMathLC(d *propDef, cx *computeCtx) *lengthCtx {
	if d != nil && strings.HasPrefix(d.name, "font") && cx.parent != nil {
		lc := cx.lc
		lc.fontSize = cx.parent.FontSize
		lc.fu = nil
		return &lc
	}
	return &cx.lc
}

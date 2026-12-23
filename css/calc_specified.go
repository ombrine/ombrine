package css

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Specified-value serialization of math functions (css-values-4 §10.12
// "serialize a math function" after "simplify a calculation tree", without
// a computation context): absolute units fold to their canonical unit (px,
// deg, s, hz, dppx), like-unit terms of sums combine, numeric factors
// distribute over sums, and sum terms are sorted (number, percentage, then
// dimensions by unit). Relative units (em, vw, %) stay as written.

const maxSpecCalcDepth = 64

// serializeSpecified serializes a declaration value as a specified value
// (CSSOM), normalized the way browsers re-serialize parsed values: math
// functions simplified, numbers in canonical form (no "+", exponent or
// trailing zeros), known units lowercased, url() quoted, one space after
// commas and none before.
func serializeSpecified(v []ComponentValue) string {
	var b strings.Builder
	var prev *Token
	writeCVsSpecified(&b, v, &prev, "", 0)
	return trimCSS(b.String())
}

// zeroUnitIn maps transform functions whose unitless-zero arguments
// serialize with a unit.
var zeroUnitIn = map[string]string{
	"translate": "px", "translatex": "px", "translatey": "px", "translatez": "px", "translate3d": "px",
	"perspective": "px", "rotate": "deg", "rotatex": "deg", "rotatey": "deg", "rotatez": "deg",
	"skew": "deg", "skewx": "deg", "skewy": "deg",
}

// writeCVsSpecified is writeCVs with specified-value normalization; fn is
// the ASCII-lowercased name of the enclosing function ("" at top level).
func writeCVsSpecified(b *strings.Builder, v []ComponentValue, prev **Token, fn string, depth int) {
	for i := range v {
		cv := &v[i]
		if cv.Type == WhitespaceToken {
			// no whitespace before a comma; exactly one after it
			if i+1 < len(v) && v[i+1].Type == CommaToken {
				continue
			}
			if i > 0 && v[i-1].Type == CommaToken {
				continue
			}
		}
		if *prev != nil && needsComment(**prev, cv.Token) {
			b.WriteString("/**/")
		}
		if cv.Type == FunctionToken && isMathFunction(cv.Value) {
			if s, ok := simplifiedMath(cv); ok {
				b.WriteString(s)
				closer := Token{Type: RightParenToken}
				*prev = &closer
				continue
			}
		}
		t := cv.Token
		switch cv.Type {
		case URLToken:
			// url(x) serializes with a quoted string, as browsers do
			b.WriteString("url(")
			writeString(b, cv.Value)
			b.WriteByte(')')
		case NumberToken:
			if u := zeroUnitIn[fn]; u != "" && cv.Num == 0 {
				b.WriteString("0" + u)
				t = Token{Type: DimensionToken, Num: 0, Unit: u}
				break
			}
			t.Repr = ""
			t.write(b)
		case PercentageToken, DimensionToken:
			t.Repr = ""
			if t.Type == DimensionToken {
				if _, known := unitNames[asciiLower(t.Unit)]; known {
					t.Unit = asciiLower(t.Unit)
				}
			}
			t.write(b)
		case CommaToken:
			t.write(b)
			if i+1 < len(v) {
				b.WriteByte(' ')
				t = Token{Type: WhitespaceToken, Value: " "}
			}
		default:
			t.write(b)
		}
		*prev = &t
		switch cv.Type {
		case FunctionToken, LeftParenToken, LeftBracketToken, LeftBraceToken:
			*prev = nil
			inner := ""
			if cv.Type == FunctionToken {
				inner = asciiLower(cv.Value)
			}
			if depth < maxSpecCalcDepth {
				writeCVsSpecified(b, trimWS(cv.Children), prev, inner, depth+1)
			} else {
				writeCVs(b, trimWS(cv.Children), prev)
			}
			closer := Token{Type: mirror(cv.Type)}
			closer.write(b)
			*prev = &closer
		}
	}
}

// simplifiedMath parses and simplifies one math function; ok=false leaves
// it to plain token serialization.
func simplifiedMath(fn *ComponentValue) (string, bool) {
	n, _, ok := parseCalcFunc(fn, nil)
	if !ok || n == nil {
		return "", false
	}
	n = specSimplify(n, 0)
	if n == nil || n.hasNonFinite() {
		return "", false
	}
	return n.String(), true
}

func (n *CalcNode) hasNonFinite() bool {
	if n == nil {
		return false
	}
	if n.Op == CalcValue {
		return math.IsNaN(n.Value) || math.IsInf(n.Value, 0)
	}
	for _, a := range n.Args {
		if a.hasNonFinite() {
			return true
		}
	}
	return false
}

func calcVal(v float64, u Unit) *CalcNode { return &CalcNode{Op: CalcValue, Value: v, Unit: u} }

// specSimplify simplifies a parsed calculation tree without context.
func specSimplify(n *CalcNode, depth int) *CalcNode {
	if n == nil || depth > maxSpecCalcDepth {
		return n
	}
	if n.Op == CalcValue {
		if n.Unit == UnitPercent || n.Unit == UnitNumber || n.Unit == UnitFr || n.Mode != 0 {
			return n
		}
		if f, ok := canonicalFactor(n.Unit); ok {
			return calcVal(n.Value*f, canonicalUnit(n.Unit.cat()))
		}
		return n
	}
	args := make([]*CalcNode, len(n.Args))
	for i, a := range n.Args {
		args[i] = specSimplify(a, depth+1)
	}
	switch n.Op {
	case CalcNegate:
		if len(args) != 1 || args[0] == nil {
			break
		}
		return negateNode(args[0])
	case CalcInvert:
		if len(args) == 1 && args[0] != nil && args[0].Op == CalcValue && args[0].Unit == UnitNumber && args[0].Value != 0 {
			return calcVal(1/args[0].Value, UnitNumber)
		}
	case CalcSum:
		return sumNodes(args)
	case CalcProduct:
		k := 1.0
		var rest []*CalcNode
		for _, a := range args {
			if a != nil && a.Op == CalcValue && a.Unit == UnitNumber && a.Mode == 0 {
				k *= a.Value
			} else {
				rest = append(rest, a)
			}
		}
		switch len(rest) {
		case 0:
			return calcVal(k, UnitNumber)
		case 1:
			return scaleNode(rest[0], k)
		}
		if k != 1 {
			rest = append([]*CalcNode{calcVal(k, UnitNumber)}, rest...)
		}
		return &CalcNode{Op: CalcProduct, Args: rest}
	case CalcMin, CalcMax, CalcClamp:
		if u, ok := sameUnitValues(args); ok {
			tmp := &CalcNode{Op: n.Op, Args: args}
			var lc lengthCtx
			return calcVal(tmp.eval(&lc, 100), u)
		}
	}
	return &CalcNode{Op: n.Op, Mode: n.Mode, Value: n.Value, Unit: n.Unit, Args: args}
}

// sameUnitValues reports whether every non-nil arg is a plain value and
// all share one unit.
func sameUnitValues(args []*CalcNode) (Unit, bool) {
	var u Unit
	seen := false
	for _, a := range args {
		if a == nil {
			continue
		}
		if a.Op != CalcValue || a.Mode != 0 {
			return 0, false
		}
		if seen && a.Unit != u {
			return 0, false
		}
		u, seen = a.Unit, true
	}
	return u, seen
}

func negateNode(a *CalcNode) *CalcNode {
	switch {
	case a.Op == CalcValue && a.Mode == 0:
		return calcVal(-a.Value, a.Unit)
	case a.Op == CalcSum:
		terms := make([]*CalcNode, len(a.Args))
		for i, t := range a.Args {
			terms[i] = negateNode(t)
		}
		return sumNodes(terms)
	case a.Op == CalcNegate && len(a.Args) == 1:
		return a.Args[0]
	}
	return &CalcNode{Op: CalcNegate, Args: []*CalcNode{a}}
}

// scaleNode multiplies a simplified node by the number k.
func scaleNode(a *CalcNode, k float64) *CalcNode {
	if k == 1 || a == nil {
		return a
	}
	switch {
	case a.Op == CalcValue && a.Mode == 0:
		return calcVal(a.Value*k, a.Unit)
	case a.Op == CalcSum:
		terms := make([]*CalcNode, len(a.Args))
		for i, t := range a.Args {
			terms[i] = scaleNode(t, k)
		}
		return sumNodes(terms)
	case a.Op == CalcNegate && len(a.Args) == 1:
		return scaleNode(a.Args[0], -k)
	}
	return &CalcNode{Op: CalcProduct, Args: []*CalcNode{calcVal(k, UnitNumber), a}}
}

// sumNodes flattens nested sums, combines like-unit values and sorts the
// terms.
func sumNodes(args []*CalcNode) *CalcNode {
	var vals []*CalcNode
	var others []*CalcNode
	var add func(t *CalcNode, depth int)
	add = func(t *CalcNode, depth int) {
		switch {
		case t == nil:
			others = append(others, t)
		case t.Op == CalcSum && depth < maxSpecCalcDepth:
			for _, x := range t.Args {
				add(x, depth+1)
			}
		case t.Op == CalcValue && t.Mode == 0:
			for _, v := range vals {
				if v.Unit == t.Unit {
					v.Value += t.Value
					return
				}
			}
			vals = append(vals, calcVal(t.Value, t.Unit))
		default:
			others = append(others, t)
		}
	}
	for _, a := range args {
		add(a, 0)
	}
	rank := func(u Unit) int {
		switch u {
		case UnitNumber:
			return 0
		case UnitPercent:
			return 1
		}
		return 2
	}
	sort.SliceStable(vals, func(i, j int) bool {
		ri, rj := rank(vals[i].Unit), rank(vals[j].Unit)
		if ri != rj {
			return ri < rj
		}
		return asciiLower(vals[i].Unit.String()) < asciiLower(vals[j].Unit.String())
	})
	terms := append(vals, others...)
	if len(terms) == 1 && terms[0] != nil {
		return terms[0]
	}
	return &CalcNode{Op: CalcSum, Args: terms}
}

// specifiedLonghandString serializes the specified value of longhand d:
// math functions simplified, and a lone unitless zero of a length-valued
// property written as 0px (as Chromium does).
func specifiedLonghandString(d *propDef, v []ComponentValue, base string) string {
	if d != nil && len(v) == 1 && v[0].Type == NumberToken && v[0].Num == 0 {
		if pd := compileOne(d.name, v, false, base); len(pd) == 1 {
			if l, ok := pd[0].value.(Length); ok && l.Unit == UnitPx {
				return "0px"
			}
		}
	}
	if d != nil && (d.name == "box-shadow" || d.name == "text-shadow") {
		v = reorderShadows(v)
	}
	if d != nil {
		switch d.name {
		case "grid-row-start", "grid-row-end", "grid-column-start", "grid-column-end",
			"grid-auto-flow", "grid-template-areas":
			// canonical component order and normalized strings
			if !hasFunctionToken(v) {
				if pd := compileOne(d.name, v, false, base); len(pd) == 1 && pd[0].global == gNone {
					if st, ok := pd[0].value.(fmt.Stringer); ok {
						return st.String()
					}
				}
			}
		case "grid-template-rows", "grid-template-columns":
			if len(v) == 0 || !v[0].IsIdent("subgrid") { // subgrid keeps its [] (one per line)
				v = canonTrackList(v, 0)
			}
		}
	}
	return serializeSpecified(v)
}

// hasFunctionToken reports a function (e.g. var() or calc()) in v.
func hasFunctionToken(v []ComponentValue) bool {
	for _, c := range v {
		if c.Type == FunctionToken {
			return true
		}
	}
	return false
}

// canonTrackList removes empty <line-names> ("[]") from a track list,
// including inside repeat() (they serialize to nothing), and writes a
// unitless zero breadth as 0px.
func canonTrackList(v []ComponentValue, depth int) []ComponentValue {
	if depth > 3 {
		return v
	}
	var out []ComponentValue
	changed := false
	for _, c := range v {
		if c.Type == LeftBracketToken && len(trimWS(c.Children)) == 0 {
			changed = true
			continue
		}
		if c.Type == NumberToken && c.Num == 0 {
			c = ComponentValue{Token: Token{Type: DimensionToken, Num: 0, Unit: "px", Repr: "0", IsInt: true}}
			changed = true
		}
		if c.Type == FunctionToken && (strings.EqualFold(c.Value, "repeat") || strings.EqualFold(c.Value, "minmax") || strings.EqualFold(c.Value, "fit-content")) {
			ch := canonTrackList(c.Children, depth+1)
			if !sameTokens(ch, c.Children) {
				c.Children = ch
				changed = true
			}
		}
		out = append(out, c)
	}
	if !changed {
		return v
	}
	return collapseWS(out)
}

// collapseWS trims v and merges runs of whitespace tokens.
func collapseWS(v []ComponentValue) []ComponentValue {
	var out []ComponentValue
	for _, c := range v {
		if c.Type == WhitespaceToken && (len(out) == 0 || out[len(out)-1].Type == WhitespaceToken) {
			continue
		}
		out = append(out, c)
	}
	for len(out) > 0 && out[len(out)-1].Type == WhitespaceToken {
		out = out[:len(out)-1]
	}
	return out
}

// reorderShadows puts each shadow's components in canonical order: color,
// lengths, inset (Chromium's specified-value serialization). Values it
// does not understand are returned unchanged.
func reorderShadows(v []ComponentValue) []ComponentValue {
	ws := ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}}
	var out []ComponentValue
	for k, item := range splitCommas(v) {
		var color, lengths []ComponentValue
		inset := false
		for _, c := range item {
			switch {
			case c.Type == WhitespaceToken:
			case c.Type == IdentToken && strings.EqualFold(c.Value, "inset"):
				if inset {
					return v
				}
				inset = true
			case c.Type == NumberToken || c.Type == DimensionToken ||
				c.Type == FunctionToken && isMathFunction(c.Value):
				lengths = append(lengths, c)
			case c.Type == FunctionToken && strings.EqualFold(c.Value, "var"):
				return v
			default:
				if color != nil {
					return v
				}
				color = []ComponentValue{c}
			}
		}
		if len(lengths) == 0 {
			return v
		}
		if k > 0 {
			out = append(out, ComponentValue{Token: Token{Type: CommaToken}}, ws)
		}
		parts := append(color, lengths...)
		if inset {
			parts = append(parts, ComponentValue{Token: Token{Type: IdentToken, Value: "inset"}})
		}
		for i, c := range parts {
			if i > 0 {
				out = append(out, ws)
			}
			out = append(out, c)
		}
	}
	return out
}

// sameTokens reports whether a and b are the same slice contents by
// identity of length and token type/value.
func sameTokens(a, b []ComponentValue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Value != b[i].Value || a[i].Unit != b[i].Unit || len(a[i].Children) != len(b[i].Children) {
			return false
		}
	}
	return true
}

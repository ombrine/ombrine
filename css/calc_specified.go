package css

import (
	"fmt"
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
		if (cv.Type == FunctionToken && isColorFunctionName(cv.Value)) || cv.Type == HashToken {
			// colors in their declared-value form (color_parse.go)
			if s, ok := specifiedColorString(cv); ok {
				b.WriteString(s)
				closer := Token{Type: RightParenToken}
				*prev = &closer
				continue
			}
		}
		if cv.IsFunction("calc-size") {
			if s, ok := specifiedCalcSize(cv); ok { // calc_size.go
				b.WriteString(s)
				closer := Token{Type: RightParenToken}
				*prev = &closer
				continue
			}
		}
		if cv.Type == FunctionToken && (isMathFunction(cv.Value) || cv.IsFunction("anchor") || cv.IsFunction("anchor-size")) {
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
	return simplifiedMathWithKeywords(fn, nil)
}

// simplifiedMathWithKeywords is simplifiedMath where the idents in
// keywords (lowercase; e.g. relative color channels) are symbolic <number>
// leaves, serialized as written in lowercase.
func simplifiedMathWithKeywords(fn *ComponentValue, keywords []string) (string, bool) {
	n, ok := parseSpecifiedMath(fn, keywords)
	if !ok {
		return "", false
	}
	n = simplifyCalc(n, calcEnv{}, 0)
	if n == nil {
		return "", false
	}
	return n.String(), true
}

// parseSpecifiedMath parses a math function without knowing the
// property: percentages first mix with any one dimension, then (if that
// fails) are typed as lengths, so calc(100% / 1px) still parses.
func parseSpecifiedMath(fn *ComponentValue, keywords []string) (*CalcNode, bool) {
	for _, pct := range [...]int8{pctLoose, tLength + 1} {
		cp := &calcParser{keywords: keywords, pctAs: pct, anchor: true, anchorSize: true}
		n, t, ok := cp.function(fn)
		if ok && n != nil && t.cat() != catInvalid {
			return n, true
		}
	}
	return nil, false
}

// specifiedLonghandString serializes the specified value of longhand d:
// math functions simplified, and a lone unitless zero of a length-valued
// property written as 0px (as Chromium does).
func specifiedLonghandString(d *propDef, v []ComponentValue, base string) string {
	if containsVar(v) {
		// pending-substitution value (var()/attr()/if()): serialized as
		// written, like a custom property (CSSOM, as Chromium)
		return serializeCustomValue(v)
	}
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
		v = lowerColorKeywords(d.name, v)
	}
	v = canonImageTokens(v) // gradients (gradient_specified.go)
	if d != nil && d.specCanon && !hasFunctionToken(v) {
		if pd := compileOne(d.name, v, false, base); len(pd) == 1 && pd[0].global == gNone {
			if s, ok := pd[0].value.(string); ok {
				return s // ignored_grammars.go
			}
		}
	}
	if d != nil {
		switch d.name {
		case "animation-range-start", "animation-range-end":
			v = canonAnimRangeTokens(v, d.name == "animation-range-end") // animrange.go
		case "background-repeat", "mask-repeat":
			v = canonRepeatTokens(v) // position_tokens.go
		case "box-shadow", "text-shadow":
			v = zeroLengthsPx(v, true)
		case "text-underline-position":
			v = canonUnderlinePosition(v)
		case "content":
			v = canonContentTokens(v)
		case "opacity", "fill-opacity", "stroke-opacity", "stop-opacity", "flood-opacity":
			// <alpha-value> percentages serialize as numbers (CSS Color 4
			// §5.1: "50%" -> "0.5")
			if len(v) == 1 && v[0].Type == PercentageToken {
				return FormatNumber(v[0].Num / 100)
			}
		case "clip-path", "shape-outside":
			v = zeroLengthsPx(v, false)
		case "grid-row-start", "grid-row-end", "grid-column-start", "grid-column-end",
			"grid-auto-flow", "grid-template-areas", "display", "text-decoration-line",
			"text-emphasis-style", "text-emphasis-position":
			// canonical component order and normalized strings
			if !hasFunctionToken(v) {
				if pd := compileOne(d.name, v, false, base); len(pd) == 1 && pd[0].global == gNone {
					if st, ok := pd[0].value.(fmt.Stringer); ok {
						return st.String()
					}
				}
			}
		case "position-area", "position-try-fallbacks", "position-visibility":
			if !hasFunctionToken(v) {
				if pd := compileOne(d.name, v, false, base); len(pd) == 1 && pd[0].global == gNone {
					if s, ok := anchorSpecifiedString(pd[0].value); ok { // anchor_props.go
						return s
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

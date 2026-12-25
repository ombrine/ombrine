package svg

import (
	"math"
	"strconv"
	"strings"
)

// scanner tokenizes SVG micro-syntaxes (number lists, path data, transform
// lists, points). It never allocates except for float parsing.
type scanner struct {
	s string
	i int
}

func isWsp(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func (p *scanner) eof() bool { return p.i >= len(p.s) }

func (p *scanner) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *scanner) skipWsp() {
	for p.i < len(p.s) && isWsp(p.s[p.i]) {
		p.i++
	}
}

// skipCommaWsp skips whitespace, at most one comma, then whitespace. It
// reports whether a comma was consumed.
func (p *scanner) skipCommaWsp() bool {
	p.skipWsp()
	if p.i < len(p.s) && p.s[p.i] == ',' {
		p.i++
		p.skipWsp()
		return true
	}
	return false
}

// numberLen returns the byte length of an SVG number at s[i:] (0 if none).
// Grammar: sign? ( digits ('.' digits?)? | '.' digits ) ([eE] sign? digits)?
func numberLen(s string, i int) int {
	j := i
	if j < len(s) && (s[j] == '+' || s[j] == '-') {
		j++
	}
	digits := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
		digits++
	}
	if j < len(s) && s[j] == '.' {
		k := j + 1
		frac := 0
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
			frac++
		}
		if digits > 0 || frac > 0 {
			j = k
			digits += frac
		}
	}
	if digits == 0 {
		return 0
	}
	if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < len(s) && (s[k] == '+' || s[k] == '-') {
			k++
		}
		e := 0
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
			e++
		}
		// "1em" / "1ex" are units, not exponents: only take the exponent
		// when digits follow.
		if e > 0 {
			j = k
		}
	}
	return j - i
}

// number parses an SVG number at the current position (no leading wsp skip).
func (p *scanner) number() (float64, bool) {
	n := numberLen(p.s, p.i)
	if n == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(p.s[p.i:p.i+n], 64)
	if err != nil {
		// Range errors: huge exponents give ±Inf, tiny give 0.
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return 0, false
		}
	}
	p.i += n
	return clampCoord(v), true
}

// clampCoord keeps coordinates in a range where float math stays finite.
func clampCoord(v float64) float64 {
	const big = 1e9
	if math.IsNaN(v) {
		return 0
	}
	if v > big {
		return big
	}
	if v < -big {
		return -big
	}
	return v
}

// flag parses an arc flag: a single '0' or '1'.
func (p *scanner) flag() (bool, bool) {
	if p.i < len(p.s) {
		switch p.s[p.i] {
		case '0':
			p.i++
			return false, true
		case '1':
			p.i++
			return true, true
		}
	}
	return false, false
}

// parseNumber parses a whole attribute as a single number.
func parseNumber(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	p := scanner{s: s}
	v, ok := p.number()
	if !ok || p.i != len(s) {
		return 0, false
	}
	return v, true
}

// parseNumberList parses "number (comma-wsp number)*". ok is false on a
// syntax error; the numbers parsed before the error are returned.
func parseNumberList(s string) ([]float64, bool) {
	p := scanner{s: s}
	p.skipWsp()
	var out []float64
	for !p.eof() {
		v, ok := p.number()
		if !ok {
			return out, false
		}
		out = append(out, v)
		if len(out) > maxListLen {
			return out, false
		}
		comma := p.skipCommaWsp()
		if comma && p.eof() {
			return out, false
		}
	}
	return out, true
}

// maxListLen caps number/length lists parsed from attributes.
const maxListLen = 1 << 20

// parseNumberOptionalNumber parses "n [n2]" (e.g. stdDeviation, radius).
func parseNumberOptionalNumber(s string) (a, b float64, ok bool) {
	l, ok := parseNumberList(s)
	if !ok || len(l) == 0 || len(l) > 2 {
		return 0, 0, false
	}
	if len(l) == 1 {
		return l[0], l[0], true
	}
	return l[0], l[1], true
}

// splitList splits on whitespace and commas (for systemLanguage, class
// lists, keyword lists).
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' })
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

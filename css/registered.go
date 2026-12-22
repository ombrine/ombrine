package css

import (
	"math"
	"strings"
)

// Typed computed values of registered custom properties (@property with a
// single-type syntax such as "<length>"): the value is validated against
// the syntax and converted to its computed form (absolute lengths in px,
// angles in deg, times in s, colors resolved), as Chromium does. Values
// that do not match are invalid at computed-value time. Other syntaxes
// ("*", combinations, lists) keep their tokens.

type regSyntax uint8

const (
	regAny regSyntax = iota
	regLength
	regLengthPercentage
	regPercentage
	regNumber
	regInteger
	regAngle
	regTime
	regColor
)

func registeredSyntaxKind(s string) regSyntax {
	switch strings.TrimSpace(s) {
	case "<length>":
		return regLength
	case "<length-percentage>":
		return regLengthPercentage
	case "<percentage>":
		return regPercentage
	case "<number>":
		return regNumber
	case "<integer>":
		return regInteger
	case "<angle>":
		return regAngle
	case "<time>":
		return regTime
	case "<color>":
		return regColor
	}
	return regAny
}

// computeRegisteredTyped converts the element's typed registered custom
// properties to computed values. Inherited values (shared with the parent)
// and unchanged initial values are already computed and skipped.
func (e *Engine) computeRegisteredTyped(cs, parent *ComputedStyle, cx *computeCtx) {
	if len(e.registered) == 0 || len(cs.Custom) == 0 {
		return
	}
	var m map[string][]ComponentValue
	for name, r := range e.registered {
		kind := registeredSyntaxKind(r.Syntax)
		if kind == regAny {
			continue
		}
		v, ok := cs.Custom[name]
		if !ok || len(v) == 0 {
			continue
		}
		if pv := parent.Custom[name]; len(pv) > 0 && &pv[0] == &v[0] {
			continue
		}
		if len(r.InitialValue) > 0 && &r.InitialValue[0] == &v[0] {
			continue
		}
		out, ok := computeTypedCustom(kind, v, cx)
		if m == nil {
			m = copyCustom(cs.Custom)
		}
		if ok {
			m[name] = out
			continue
		}
		// invalid at computed-value time: behaves as unset
		if pv, has := parent.Custom[name]; r.Inherits && has {
			m[name] = pv
		} else if r.HasInitial {
			m[name] = r.InitialValue
		} else {
			delete(m, name)
		}
	}
	if m != nil {
		cs.Custom = m
	}
}

func computeTypedCustom(kind regSyntax, v []ComponentValue, cx *computeCtx) ([]ComponentValue, bool) {
	v = trimWS(v)
	if len(v) != 1 {
		return nil, false
	}
	c := &v[0]
	var s string
	switch kind {
	case regLength, regLengthPercentage, regPercentage:
		f := fNeg
		if kind != regLength {
			f |= fPct
		}
		l, ok := parseLengthCV(c, f)
		if !ok {
			return nil, false
		}
		l = cx.length(l)
		if kind == regPercentage && l.Unit != UnitPercent {
			return nil, false
		}
		if kind == regLength && l.HasPercent() {
			return nil, false
		}
		s = l.String()
	case regNumber:
		n, ok := parseNumberCV(c)
		if !ok {
			return nil, false
		}
		s = FormatNumber(n)
	case regInteger:
		if c.Type == NumberToken && !c.IsInt {
			return nil, false
		}
		n, ok := parseNumberCV(c)
		if !ok {
			return nil, false
		}
		s = FormatNumber(math.Round(n))
	case regAngle:
		a, ok := parseAngleCV(c, false)
		if !ok {
			return nil, false
		}
		s = FormatNumber(a) + "deg"
	case regTime:
		t, ok := parseTimeCV(c)
		if !ok {
			return nil, false
		}
		s = FormatNumber(t) + "s"
	case regColor:
		if c.Type == IdentToken && strings.EqualFold(c.Value, "currentcolor") {
			return v, true
		}
		sc, ok := parseColorCV(c)
		if !ok {
			return nil, false
		}
		s = cx.color(sc).String()
	default:
		return v, true
	}
	return ParseComponentValues(s), true
}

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
	if strings.Contains(s, "|") {
		// "<length> | <percentage>" (either order) computes like
		// <length-percentage>: a unitless 0 becomes 0px (observablehq's
		// calc(var(--a) + var(--b)) otherwise adds two numbers)
		a, b, _ := strings.Cut(s, "|")
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a == "<percentage>" {
			a, b = b, a
		}
		if a == "<length>" && b == "<percentage>" {
			return regLengthPercentage
		}
		return regAny
	}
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

// computedInitial returns r with its initial value in computed form when
// the syntax is typed and the value context-free (initial-value: 0 of a
// <length> is 0px, so calc(var(--a) + var(--b)) stays a length). The
// sheet's rule is not modified (CSSOM serializes it as written).
func computedInitial(r *PropertyRule) *PropertyRule {
	kind := registeredSyntaxKind(r.Syntax)
	if kind == regAny || kind == regColor || !r.HasInitial {
		return r
	}
	t := trimWS(r.InitialValue)
	if len(t) != 1 || len(t[0].Children) != 0 || !typedContextFree(kind, &t[0].Token) {
		return r
	}
	out, ok := computeTypedCustom(kind, t, &computeCtx{})
	if !ok || len(out) == 0 || &out[0] == &t[0] {
		return r
	}
	rr := *r
	rr.InitialValue = out
	return &rr
}

// computeRegisteredTyped converts the element's typed registered custom
// properties to computed values. Inherited values (shared with the parent)
// and unchanged initial values are already computed and skipped. Only
// the names whose value can differ from the parent's are visited when
// the sets' layers tell them (registeredCandidates): every element
// otherwise paid O(number of @property rules).
func (e *Engine) computeRegisteredTyped(cs, parent *ComputedStyle, cx *computeCtx) {
	if len(e.registered) == 0 || cs.Custom.Len() == 0 || cs.Custom == parent.Custom {
		return
	}
	m := customEdit{src: cs.Custom}
	one := func(name string, r *PropertyRule) {
		kind := registeredSyntaxKind(r.Syntax)
		if kind == regAny {
			return
		}
		v, ok := cs.Custom.Get(name)
		if !ok || len(v) == 0 {
			return
		}
		if pv, _ := parent.Custom.Get(name); len(pv) > 0 && &pv[0] == &v[0] {
			return
		}
		if len(r.InitialValue) > 0 && &r.InitialValue[0] == &v[0] {
			return
		}
		out, ok := e.typedCustom(kind, v, cx)
		if ok {
			if len(out) > 0 && &out[0] != &v[0] && anyTainted(v, 0) {
				out = taintCopy(out, 0) // keep attr() taint (substfuncs.go)
			}
			m.set(name, out)
			return
		}
		// invalid at computed-value time: behaves as unset
		if pv, has := parent.Custom.Get(name); r.Inherits && has {
			m.set(name, pv)
		} else if r.HasInitial {
			m.set(name, r.InitialValue)
		} else {
			m.del(name)
		}
	}
	if own, pown, ok := registeredCandidates(cs.Custom, parent.Custom); ok && len(own)+len(pown) < len(e.registered) {
		for name := range own {
			if r := e.registered[name]; r != nil {
				one(name, r)
			}
		}
		for name := range pown {
			if _, dup := own[name]; !dup {
				if r := e.registered[name]; r != nil {
					one(name, r)
				}
			}
		}
	} else {
		for name, r := range e.registered {
			one(name, r)
		}
	}
	cs.Custom = m.result()
}

// registeredCandidates returns the own layers that hold every name whose
// value in c can differ from its value in p: c's own layer when c is
// layered over p, both own layers when c and p share a base. ok is false
// when the layers do not tell.
func registeredCandidates(c, p *CustomProps) (own, pown map[string]customVal, ok bool) {
	if c == nil || c.base == nil {
		return nil, nil, false
	}
	if c.base == p {
		return c.own, nil, true
	}
	if p != nil && c.base == p.base {
		return c.own, p.own, true
	}
	return nil, nil, false
}

// regDefaultsMemo remembers custom property sets that hold the defaults
// of the registered properties (applyRegisteredDefaults): every
// non-inherited one at its initial value (absent without one), every
// inherited one with an initial value present. Sets are immutable, so
// the answer only depends on the registry: the memo lives in the
// Engine's bloomCache, dropped when the index (and so the registry) is
// rebuilt.
type regDefaultsMemo struct {
	clean map[*CustomProps]bool
}

const maxRegDefaultsMemo = 4096

func (m *regDefaultsMemo) mark(c *CustomProps) {
	if m.clean == nil || len(m.clean) >= maxRegDefaultsMemo {
		m.clean = make(map[*CustomProps]bool, 16)
	}
	m.clean[c] = true
}

// registeredDefaultsFast applies the registered-property defaults to a
// non-root element's inherited set cs.Custom when that set, or the base
// it is layered over, is known to hold them: then only the names of its
// own layer can need a change. It reports false when it did nothing (the
// caller walks the whole registry).
func (e *Engine) registeredDefaultsFast(cs *ComputedStyle) bool {
	m := &e.bloom.reg
	src := cs.Custom
	if m.clean[src] {
		return true
	}
	if src == nil || src.base == nil || !m.clean[src.base] || len(src.own) >= len(e.registered) {
		return false
	}
	ed := customEdit{src: src}
	for name := range src.own {
		r := e.registered[name]
		if r == nil {
			continue
		}
		if r.Inherits {
			if _, ok := src.Get(name); !ok && r.HasInitial {
				ed.set(name, r.InitialValue)
			}
			continue
		}
		if r.HasInitial {
			ed.set(name, r.InitialValue)
		} else {
			ed.del(name)
		}
	}
	cs.Custom = ed.result()
	m.mark(cs.Custom)
	return true
}

// typedKey identifies a single-token typed value whose computed form does
// not depend on the element (see typedCustom).
type typedKey struct {
	kind regSyntax
	typ  TokenType
	val  string
	num  float64
	unit string
}

// maxTypedMemo bounds Engine.typedMemo (dropped whole when full).
const maxTypedMemo = 4096

// typedCustom is computeTypedCustom, memoized for plain tokens whose
// computed value is context-free (numbers, absolute lengths, percentages,
// angles, times, hex colors). Frameworks register dozens of typed
// properties and set them on every element and pseudo-element (Tailwind's
// "*, ::before, ::after { --tw-...: 0 }"), which reparsed each value per
// element. Memoized results are shared: values are immutable once stored.
func (e *Engine) typedCustom(kind regSyntax, v []ComponentValue, cx *computeCtx) ([]ComponentValue, bool) {
	t := trimWS(v)
	if len(t) != 1 || len(t[0].Children) != 0 || t[0].Tainted || !typedContextFree(kind, &t[0].Token) {
		return computeTypedCustom(kind, v, cx)
	}
	k := typedKey{kind, t[0].Type, t[0].Value, t[0].Num, t[0].Unit}
	if out, ok := e.typedMemo[k]; ok {
		return out, out != nil
	}
	out, ok := computeTypedCustom(kind, v, cx)
	if ok && len(out) > 0 && &out[0] == &v[0] {
		return out, ok // the value itself: nothing to share
	}
	if e.typedMemo == nil || len(e.typedMemo) >= maxTypedMemo {
		e.typedMemo = make(map[typedKey][]ComponentValue, 64)
	}
	if !ok {
		out = nil
	}
	e.typedMemo[k] = out
	return out, ok
}

// typedContextFree reports whether the computed value of token t for
// syntax kind is independent of the element (font size, viewport, colors).
func typedContextFree(kind regSyntax, t *Token) bool {
	switch kind {
	case regNumber, regInteger:
		return t.Type == NumberToken
	case regAngle, regTime:
		return t.Type == DimensionToken
	case regLength, regLengthPercentage, regPercentage:
		switch t.Type {
		case NumberToken, PercentageToken:
			return true
		case DimensionToken:
			switch strings.ToLower(t.Unit) {
			case "px", "cm", "mm", "q", "in", "pt", "pc":
				return true
			}
		}
	case regColor:
		return t.Type == HashToken
	}
	return false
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

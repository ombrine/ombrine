package css

import (
	"math"
	"strings"
)

// dynamic-range-limit (CSS Color HDR §3).

// DynamicRangeLimit is the computed dynamic-range-limit: the shares (in
// percent) of `standard` and `constrained`; `no-limit` has the rest. The
// zero value is the initial value, no-limit.
type DynamicRangeLimit struct {
	Standard, Constrained float32
}

func (d DynamicRangeLimit) noLimit() float64 {
	return 100 - float64(d.Standard) - float64(d.Constrained)
}

func (d DynamicRangeLimit) String() string {
	const eps = 1e-4
	parts := []struct {
		kw string
		v  float64
	}{{"standard", float64(d.Standard)}, {"constrained", float64(d.Constrained)}, {"no-limit", d.noLimit()}}
	var b strings.Builder
	n := 0
	for _, p := range parts {
		if p.v >= 100-eps {
			return p.kw
		}
		if p.v <= eps {
			continue
		}
		if n == 0 {
			b.WriteString("dynamic-range-limit-mix(")
		} else {
			b.WriteString(", ")
		}
		n++
		b.WriteString(p.kw)
		b.WriteByte(' ')
		b.WriteString(FormatNumber(p.v))
		b.WriteByte('%')
	}
	if n == 0 {
		return "no-limit"
	}
	b.WriteByte(')')
	return b.String()
}

// drlSpec is a specified dynamic-range-limit: a keyword or a mix.
type drlSpec struct {
	kw    string // "standard", "constrained" or "no-limit"; "" for a mix
	items []drlItem
}

type drlItem struct {
	v   *drlSpec
	pct float64         // literal percentage; NaN when pcv is set
	pcv *ComponentValue // calc() percentage resolved at compute time
}

const maxDRLDepth = 16

func dynamicRangeLimitP(p *vcur) (any, bool) {
	s, ok := parseDRL(p.next(), 0)
	if !ok || !p.done() {
		return nil, false
	}
	return s, true
}

func parseDRL(c *ComponentValue, depth int) (*drlSpec, bool) {
	if c == nil || depth > maxDRLDepth {
		return nil, false
	}
	if c.Type == IdentToken {
		switch k := asciiLower(c.Value); k {
		case "standard", "constrained", "no-limit":
			return &drlSpec{kw: k}, true
		}
		return nil, false
	}
	if c.Type != FunctionToken || asciiLower(c.Value) != "dynamic-range-limit-mix" {
		return nil, false
	}
	parts := splitCommas(c.Children)
	if len(parts) < 2 || len(parts) > 256 {
		return nil, false
	}
	s := &drlSpec{}
	sum, literal := 0.0, true
	for _, part := range parts {
		it := drlItem{pct: math.NaN()}
		pc := newCur(part)
		for !pc.done() {
			x := pc.next()
			switch {
			case x.Type == PercentageToken || (x.Type == FunctionToken && isMathFunction(x.Value)):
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
				if calcNeedsCtx(n, 0) {
					it.pcv = x
					literal = false
				} else if r := n.simplify(&lengthCtx{}); r != nil && r.Op == CalcValue {
					it.pct = math.Max(0, math.Min(100, nanTo0(r.Value)))
				} else {
					return nil, false
				}
			default:
				if it.v != nil {
					return nil, false
				}
				v, ok := parseDRL(x, depth+1)
				if !ok {
					return nil, false
				}
				it.v = v
			}
		}
		if it.v == nil || (math.IsNaN(it.pct) && it.pcv == nil) {
			return nil, false
		}
		if it.pcv == nil {
			sum += it.pct
		}
		s.items = append(s.items, it)
	}
	if literal && sum == 0 {
		return nil, false
	}
	return s, true
}

// eval returns the standard, constrained and no-limit shares (fractions
// summing to 1).
func (s *drlSpec) eval(lc *lengthCtx) [3]float64 {
	switch s.kw {
	case "standard":
		return [3]float64{1, 0, 0}
	case "constrained":
		return [3]float64{0, 1, 0}
	case "no-limit":
		return [3]float64{0, 0, 1}
	}
	var out [3]float64
	total := 0.0
	for _, it := range s.items {
		p := it.pct
		if it.pcv != nil {
			p = 0
			if n, _, ok := parseCalcFunc(it.pcv, nil); ok {
				if r := n.simplify(lc); r != nil && r.Op == CalcValue {
					p = math.Max(0, math.Min(100, nanTo0(r.Value)))
				}
			}
		}
		if p <= 0 {
			continue
		}
		v := it.v.eval(lc)
		for i := range out {
			out[i] += p * v[i]
		}
		total += p
	}
	if total <= 0 {
		return [3]float64{0, 0, 1}
	}
	for i := range out {
		out[i] /= total
	}
	return out
}

func computeDynamicRangeLimit(cx *computeCtx, v any) any {
	s, ok := v.(*drlSpec)
	if !ok {
		if d, ok := v.(DynamicRangeLimit); ok {
			return d
		}
		return DynamicRangeLimit{}
	}
	f := s.eval(&cx.lc)
	return DynamicRangeLimit{Standard: float32(f[0] * 100), Constrained: float32(f[1] * 100)}
}

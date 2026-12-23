package css

import (
	"math"
	"strings"
)

// Animation of properties whose computed value is kept as a string
// (storedProp, and the list forms of column-rule-width/color held in
// ComputedStyle.Extra): the gap decoration lists (CSS Gap Decorations 1
// §6) and rule insets interpolate, every other stored property animates
// discretely.

// usesExtra reports whether the longhand's value of a or b lives in Extra.
func usesExtra(d *propDef, a, b *ComputedStyle) bool {
	if d.stored {
		return true
	}
	if !d.extraOverride {
		return false
	}
	_, ok1 := a.Extra.get(d.id)
	_, ok2 := b.Extra.get(d.id)
	return ok1 || ok2
}

// gapKindOf returns the gap list kind of a gap decoration longhand.
func gapKindOf(name string) (uint8, bool) {
	switch name {
	case "row-rule-width", "column-rule-width":
		return gapWidth, true
	case "row-rule-color", "column-rule-color":
		return gapColor, true
	}
	return 0, false
}

// interpStored interpolates the string-valued longhand d of from and to;
// ok is false when the values do not interpolate.
func interpStored(d *propDef, from, to, out *ComputedStyle, t float64) (string, any, bool) {
	sa, sb := from.GetPropertyValue(d.name), to.GetPropertyValue(d.name)
	if kind, ok := gapKindOf(d.name); ok {
		a, ok1 := parseGapString(kind, sa, from)
		b, ok2 := parseGapString(kind, sb, to)
		if !ok1 || !ok2 {
			return "", nil, false
		}
		r, ok := interpGapLists(kind, a, b, t)
		if !ok {
			return "", nil, false
		}
		return r.String(kind), r.first(), true
	}
	if strings.Contains(d.name, "-rule-inset-") {
		a, ok1 := d.parseValue(ParseComponentValues(sa), "")
		b, ok2 := d.parseValue(ParseComponentValues(sb), "")
		la, ok3 := a.(Length)
		lb, ok4 := b.(Length)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return "", nil, false
		}
		l, ok := interpLength(la, lb, t)
		if !ok {
			return "", nil, false
		}
		return l.String(), nil, true
	}
	return "", nil, false
}

// setStored writes an interpolated string value s (and, for the
// column-rule-* fields, its first entry v) into out.
func setStored(d *propDef, out *ComputedStyle, s string, v any) {
	if d.stored {
		d.set(out, s)
		return
	}
	out.Extra = out.Extra.with(d.id, s, true)
	if v != nil {
		setField(outField(d, out), v)
	}
}

// gapList is a computed gap decoration list with its integer repeat()s
// expanded: lead values, then an optional repeat(auto, ...) group, then
// trail values. Entries are float64 (px widths) or Color.
type gapList struct {
	lead, auto, trail []any
	hasAuto           bool
}

func (g *gapList) first() any {
	switch {
	case len(g.lead) > 0:
		return g.lead[0]
	case len(g.auto) > 0:
		return g.auto[0]
	case len(g.trail) > 0:
		return g.trail[0]
	}
	return nil
}

// parseGapString parses the computed serialization s of a gap list.
func parseGapString(kind uint8, s string, cs *ComputedStyle) (*gapList, bool) {
	p := newCur(trimWS(ParseComponentValues(s)))
	l, ok := parseGapList(p, kind)
	if !ok {
		return nil, false
	}
	p.skipWS()
	if !p.done() {
		return nil, false
	}
	cx := &computeCtx{cs: cs}
	conv := func(v any) (any, bool) {
		switch x := v.(type) {
		case Length:
			if x.Unit != UnitPx {
				return nil, false
			}
			return x.Value, true
		case *specColor:
			return cx.color(x), true
		}
		return nil, false
	}
	g := &gapList{}
	n := 0
	for _, it := range l.items {
		reps := 1
		if it.repeat > 0 {
			reps = it.repeat
		}
		if it.repeat < 0 {
			g.hasAuto = true
		}
		n += reps * len(it.vals)
		if n > maxGapItems {
			return nil, false
		}
		var vals []any
		for _, v := range it.vals {
			c, ok := conv(v)
			if !ok {
				return nil, false
			}
			vals = append(vals, c)
		}
		switch {
		case it.repeat < 0:
			g.auto = vals
		case g.hasAuto:
			for range reps {
				g.trail = append(g.trail, vals...)
			}
		default:
			for range reps {
				g.lead = append(g.lead, vals...)
			}
		}
	}
	return g, true
}

// interpGapLists interpolates two gap lists: lists without auto repeaters
// repeat to their least common multiple length; lists with one need the
// same number of values before and after it, and their repeaters repeat to
// a common length. Others do not interpolate.
func interpGapLists(kind uint8, a, b *gapList, t float64) (*gapList, bool) {
	if a.hasAuto != b.hasAuto {
		return nil, false
	}
	r := &gapList{hasAuto: a.hasAuto}
	var ok bool
	if !a.hasAuto {
		r.lead, ok = interpGapValues(kind, a.lead, b.lead, t, true)
		return r, ok
	}
	if len(a.lead) != len(b.lead) || len(a.trail) != len(b.trail) {
		return nil, false
	}
	if r.lead, ok = interpGapValues(kind, a.lead, b.lead, t, false); !ok {
		return nil, false
	}
	if r.auto, ok = interpGapValues(kind, a.auto, b.auto, t, true); !ok {
		return nil, false
	}
	if r.trail, ok = interpGapValues(kind, a.trail, b.trail, t, false); !ok {
		return nil, false
	}
	return r, true
}

func interpGapValues(kind uint8, a, b []any, t float64, repeat bool) ([]any, bool) {
	n := len(a)
	if len(a) != len(b) {
		if !repeat || len(a) == 0 || len(b) == 0 {
			return nil, false
		}
		n = lcm(len(a), len(b))
		if n > maxGapItems {
			return nil, false
		}
	}
	out := make([]any, n)
	for i := range out {
		x, y := a[i%len(a)], b[i%len(b)]
		if kind == gapWidth {
			out[i] = snapBorderWidth(roundTiny(lerp(x.(float64), y.(float64), t)), nil)
		} else {
			out[i] = interpColor(x.(Color), y.(Color), t)
		}
	}
	return out, true
}

// String serializes the list as a computed value.
func (g *gapList) String(kind uint8) string {
	var b strings.Builder
	val := func(v any) {
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		if kind == gapWidth {
			b.WriteString(FormatNumber(v.(float64)) + "px")
		} else {
			b.WriteString(formatComputed(v))
		}
	}
	for _, v := range g.lead {
		val(v)
	}
	if g.hasAuto {
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString("repeat(auto")
		for _, v := range g.auto {
			b.WriteString(", ")
			if kind == gapWidth {
				b.WriteString(FormatNumber(v.(float64)) + "px")
			} else {
				b.WriteString(formatComputed(v))
			}
		}
		b.WriteByte(')')
	}
	for _, v := range g.trail {
		val(v)
	}
	return b.String()
}

// roundTiny rounds v to layout units (1/64 px, as browsers store widths)
// before it snaps down to whole pixels, dropping the noise of eased
// progress.
func roundTiny(v float64) float64 { return math.Round(v*64) / 64 }

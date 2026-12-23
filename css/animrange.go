package css

import "strings"

// animation-range-start / -end and the animation-range shorthand (Scroll-
// driven Animations §4.3): parsed and serialized for CSSOM only; they are
// unimplementedProps (no timelines yet), so they compute to their initial
// value.

// timelineRangeNames are the <timeline-range-name> keywords.
var timelineRangeNames = map[string]bool{
	"cover": true, "contain": true, "entry": true, "exit": true, "entry-crossing": true, "exit-crossing": true,
}

// animRangeItem parses one [ normal | <length-percentage> |
// <timeline-range-name> <length-percentage>? ] and reports whether it had
// a range name.
func animRangeItem(p *vcur) (named, ok bool) {
	c := p.peek()
	if c == nil {
		return false, false
	}
	if c.Type == IdentToken {
		k := asciiLower(c.Value)
		if k == "normal" {
			p.i++
			return false, true
		}
		if !timelineRangeNames[k] {
			return false, false
		}
		p.i++
		if l := p.peek(); l != nil {
			if _, ok := parseLengthCV(l, fNeg|fPct); ok {
				p.i++
			}
		}
		return true, true
	}
	if _, ok := parseLengthCV(c, fNeg|fPct); ok {
		p.i++
		return false, true
	}
	return false, false
}

// animRangeP parses an animation-range-start/-end list.
func animRangeP(p *vcur) (any, bool) {
	for {
		if _, ok := animRangeItem(p); !ok {
			return nil, false
		}
		if !p.comma() {
			return nil, true
		}
	}
}

// canonAnimRangeItem writes one range item canonically: a range name's
// default offset (0% for start, 100% for end) is omitted, a unitless zero
// gets px.
func canonAnimRangeItem(item []ComponentValue, end bool) []ComponentValue {
	item = nonWS(item)
	def := 0.0
	if end {
		def = 100
	}
	var out []ComponentValue
	for i, c := range item {
		if i == 1 && c.Type == PercentageToken && c.Num == def && item[0].Type == IdentToken {
			continue
		}
		if c.Type == IdentToken {
			c = identTok(asciiLower(c.Value))
		}
		if i > 0 {
			out = append(out, wsTok)
		}
		out = append(out, zeroWithUnit(c, "px"))
	}
	return out
}

// canonAnimRangeTokens canonicalizes a specified animation-range-start
// (end=false) or -end value.
func canonAnimRangeTokens(v []ComponentValue, end bool) []ComponentValue {
	parts := splitCommas(v)
	items := make([][]ComponentValue, len(parts))
	for i, part := range parts {
		items[i] = canonAnimRangeItem(part, end)
	}
	return joinCVs(items, commaTok, wsTok)
}

func defineAnimRangeProperties() {
	for _, n := range []string{"animation-range-start", "animation-range-end"} {
		propByName[n].parse = animRangeP
	}
}

// registerAnimRangeShorthand registers animation-range =
// [ <'animation-range-start'> <'animation-range-end'>? ]#. An omitted end
// is the start's range name at 100%, or normal.
func registerAnimRangeShorthand(reg func(name string, longhands []string, e expandFn)) {
	reg("animation-range", []string{"animation-range-start", "animation-range-end"}, func(p *vcur) (tokMap, bool) {
		var starts, ends [][]ComponentValue
		for _, part := range splitCommas(p.rest()) {
			sub := newCur(trimWS(part))
			sub.skipWS()
			s0 := sub.i
			named, ok := animRangeItem(sub)
			if !ok {
				return nil, false
			}
			start := trimWS(sub.v[s0:sub.i])
			var end []ComponentValue
			if !sub.done() {
				sub.skipWS()
				e0 := sub.i
				if _, ok := animRangeItem(sub); !ok || !sub.done() {
					return nil, false
				}
				end = trimWS(sub.v[e0:sub.i])
			} else if named {
				end = []ComponentValue{identTok(asciiLower(start[0].Value))}
			} else {
				end = []ComponentValue{identTok("normal")}
			}
			starts, ends = append(starts, start), append(ends, end)
		}
		if len(starts) == 0 {
			return nil, false
		}
		p.i = len(p.v)
		return tokMap{
			pid("animation-range-start"): joinCVs(starts, commaTok, wsTok),
			pid("animation-range-end"):   joinCVs(ends, commaTok, wsTok),
		}, true
	})
}

// serializeAnimRange serializes the animation-range shorthand from its
// longhands' values; "" when the lists differ in length.
func serializeAnimRange(start, end string) string {
	ss, es := splitTopCommas(start), splitTopCommas(end)
	if len(ss) != len(es) {
		return ""
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		e := es[i]
		name, _, _ := strings.Cut(s, " ")
		if !timelineRangeNames[name] {
			name = ""
		}
		if (name != "" && e == name) || (name == "" && (e == "normal" || e == "100%")) {
			out[i] = s
		} else {
			out[i] = s + " " + e
		}
	}
	return strings.Join(out, ", ")
}

// splitTopCommas splits a serialized value at top-level commas.
func splitTopCommas(s string) []string {
	parts := splitCommas(ParseComponentValues(s))
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = SerializeValue(trimWS(p))
	}
	return out
}

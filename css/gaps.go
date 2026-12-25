package css

import "strings"

// CSS Gap Decorations (css-gaps-1): the list forms of column-rule-width/
// style/color, the row-rule-* longhands, rule breaks, visibility, insets
// and overlap, and the rule-* shorthands. Only parsing, computation and
// serialization: layout paints multicol column rules from the first
// column-rule value (ColumnRuleWidth/Style/Color). The other longhands are
// storedProps; list values of column-rule-* are kept in ComputedStyle.Extra.

const (
	gapWidth = iota
	gapStyle
	gapColor
)

// maxGapItems bounds the entries of a gap decoration list (and of each
// repeat()).
const maxGapItems = 1000

// specGapList is a specified <gap-*-list> / <gap-auto-*-list>.
type specGapList struct {
	kind  uint8
	items []specGapItem
}

type specGapItem struct {
	repeat int   // 0: one value; -1: repeat(auto, ...); n > 0: repeat(n, ...)
	vals   []any // Length (width), BorderStyle (style), *specColor (color)
}

var gapStyleItem = enumItem[BorderStyle](borderStyleNames, nil, "auto")

// gapValueItem parses one <line-width>, <line-style> or <color>.
func gapValueItem(kind uint8, p *vcur) (any, bool) {
	switch kind {
	case gapWidth:
		if l, ok := borderWidthItem(p); ok {
			return l, true
		}
	case gapStyle:
		if s, ok := gapStyleItem(p); ok {
			return s, true
		}
	default:
		if sc, ok := parseColorCV(p.peek()); ok {
			p.i++
			return sc, true
		}
	}
	return nil, false
}

// parseGapRepeatCount parses the first repeat() argument: auto (-1) or an
// <integer [1,∞]>.
func parseGapRepeatCount(v []ComponentValue) (int, bool) {
	v = trimWS(v)
	if len(v) != 1 {
		return 0, false
	}
	if v[0].IsIdent("auto") {
		return -1, true
	}
	n, ok := parseIntegerCV(&v[0])
	if !ok || n < 1 {
		return 0, false
	}
	return n, true
}

// parseGapList parses a comma-separated list of values and repeat()s, with
// at most one repeat(auto, ...).
func parseGapList(p *vcur, kind uint8) (*specGapList, bool) {
	l := &specGapList{kind: kind}
	auto := false
	totalVals := 0
	for {
		c := p.peek()
		if c == nil || len(l.items) >= maxGapItems || totalVals >= maxGapItems {
			return nil, false
		}
		if c.Type == FunctionToken && strings.EqualFold(c.Value, "repeat") {
			parts := splitCommas(c.Children)
			if len(parts) < 2 || len(parts)-1 > maxGapItems-totalVals {
				return nil, false
			}
			n, ok := parseGapRepeatCount(parts[0])
			if !ok || (n < 0 && auto) {
				return nil, false
			}
			auto = auto || n < 0
			it := specGapItem{repeat: n}
			for _, part := range parts[1:] {
				sub := newCur(part)
				v, ok := gapValueItem(kind, sub)
				if !ok || !sub.done() {
					return nil, false
				}
				it.vals = append(it.vals, v)
				totalVals++
			}
			p.i++
			l.items = append(l.items, it)
		} else {
			v, ok := gapValueItem(kind, p)
			if !ok {
				return nil, false
			}
			l.items = append(l.items, specGapItem{vals: []any{v}})
			totalVals++
		}
		if !p.comma() {
			return l, true
		}
	}
}

// gapListP parses a gap decoration list; plainSingle returns a lone value
// as the plain item value (the column-rule-* fields' specified form).
func gapListP(kind uint8, plainSingle bool) parseFn {
	return func(p *vcur) (any, bool) {
		l, ok := parseGapList(p, kind)
		if !ok {
			return nil, false
		}
		if plainSingle && len(l.items) == 1 && l.items[0].repeat == 0 {
			return l.items[0].vals[0], true
		}
		return l, true
	}
}

// computeGapValue returns the computed value of one list entry.
func computeGapValue(cx *computeCtx, kind uint8, v any) any {
	switch kind {
	case gapWidth:
		return computeBorderWidth(cx, v)
	case gapColor:
		return computeColor(cx, v)
	}
	return v
}

func gapValueString(kind uint8, v any) string {
	if kind == gapWidth {
		return FormatNumber(v.(float64)) + "px"
	}
	return formatComputed(v)
}

// String computes the list and serializes it.
func (l *specGapList) computedString(cx *computeCtx) string {
	var b strings.Builder
	for i, it := range l.items {
		if i > 0 {
			b.WriteString(", ")
		}
		if it.repeat != 0 {
			b.WriteString("repeat(")
			if it.repeat < 0 {
				b.WriteString("auto")
			} else {
				b.WriteString(FormatNumber(float64(it.repeat)))
			}
			b.WriteString(", ")
		}
		for j, v := range it.vals {
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteString(gapValueString(l.kind, computeGapValue(cx, l.kind, v)))
		}
		if it.repeat != 0 {
			b.WriteByte(')')
		}
	}
	return b.String()
}

// computeGapStored computes a row-rule-width/style/color value.
func computeGapStored(kind uint8) computeFn {
	return func(cx *computeCtx, v any) any {
		return v.(*specGapList).computedString(cx)
	}
}

// computeColumnGap computes column-rule-width/style/color: a list is kept
// in Extra and its first value goes to the field (what layout paints).
func computeColumnGap(kind uint8, id func() PropID, single computeFn) computeFn {
	return func(cx *computeCtx, v any) any {
		if l, ok := v.(*specGapList); ok {
			cx.cs.Extra = cx.cs.Extra.with(id(), l.computedString(cx), true)
			return computeGapValue(cx, kind, l.items[0].vals[0])
		}
		cx.cs.Extra = cx.cs.Extra.with(id(), "", false)
		if single == nil {
			return v
		}
		return single(cx, v)
	}
}

// ruleInsetJoin is the specified overlap-join keyword of a rule inset.
type ruleInsetJoin struct{}

func ruleInsetP(p *vcur) (any, bool) {
	if _, ok := p.keyword("overlap-join"); ok {
		return ruleInsetJoin{}, true
	}
	l, ok := parseLengthCV(p.peek(), fNeg|fPct)
	if !ok {
		return nil, false
	}
	p.i++
	return l, true
}

func computeRuleInset(cx *computeCtx, v any) any {
	if l, ok := v.(Length); ok {
		return cx.length(l).String()
	}
	return "overlap-join"
}

func keywordStringP(kws ...string) parseFn {
	return func(p *vcur) (any, bool) {
		k, ok := p.keyword(kws...)
		return k, ok
	}
}

// defineGapProperties registers the gap decoration longhands and updates
// column-rule-width/style/color to accept lists.
func defineGapProperties() {
	cw := propByName["column-rule-width"]
	cw.parse = gapListP(gapWidth, true)
	cw.compute = computeColumnGap(gapWidth, func() PropID { return cw.id }, computeBorderWidth)
	cw.extraOverride = true
	cs := propByName["column-rule-style"]
	cs.parse = gapListP(gapStyle, true)
	cs.compute = computeColumnGap(gapStyle, func() PropID { return cs.id }, nil)
	cs.extraOverride = true
	cc := propByName["column-rule-color"]
	cc.parse = gapListP(gapColor, true)
	cc.compute = computeColumnGap(gapColor, func() PropID { return cc.id }, computeColor)
	cc.extraOverride = true

	storedProp("row-rule-width", "3px", gapListP(gapWidth, false), computeGapStored(gapWidth))
	storedProp("row-rule-style", "none", gapListP(gapStyle, false), computeGapStored(gapStyle))
	storedProp("row-rule-color", "currentcolor", gapListP(gapColor, false), computeGapStored(gapColor))
	for _, ax := range []string{"column", "row"} {
		storedProp(ax+"-rule-break", "normal", keywordStringP("none", "normal", "intersection"), nil)
		storedProp(ax+"-rule-visibility-items", "normal", keywordStringP("all", "around", "between", "normal"), nil)
		for _, n := range ruleInsetSuffixes {
			storedProp(ax+"-rule-inset-"+n, "0px", ruleInsetP, computeRuleInset)
		}
	}
	storedProp("rule-overlap", "row-over-column", keywordStringP("row-over-column", "column-over-row"), nil)
}

var ruleInsetSuffixes = []string{"cap-start", "cap-end", "junction-start", "junction-end"}

// ---------------------------------------------------------------------------
// shorthands

// joinCVs joins token lists with sep.
func joinCVs(parts [][]ComponentValue, sep ...ComponentValue) []ComponentValue {
	var out []ComponentValue
	for i, p := range parts {
		if i > 0 {
			out = append(out, sep...)
		}
		out = append(out, p...)
	}
	return out
}

// parseGapRule parses one <gap-rule> = <line-width> || <line-style> ||
// <line-color> from v, returning the tokens of each component (the
// initial value for omitted ones).
func parseGapRule(v []ComponentValue) (comp [3][]ComponentValue, ok bool) {
	p := newCur(trimWS(v))
	got := [3]bool{}
	for !p.done() {
		matched := false
		for k := uint8(0); k < 3; k++ {
			if got[k] {
				continue
			}
			start := p.i
			p.skipWS()
			s := p.i
			if _, ok := gapValueItem(k, p); ok {
				comp[k] = trimWS(p.v[s:p.i])
				got[k], matched = true, true
				break
			}
			p.i = start
		}
		if !matched {
			return comp, false
		}
	}
	if !got[0] && !got[1] && !got[2] {
		return comp, false
	}
	for k, init := range []string{"medium", "none", "currentcolor"} {
		if !got[k] {
			comp[k] = []ComponentValue{identTok(init)}
		}
	}
	return comp, true
}

// parseGapRuleList parses <gap-rule-list> | <gap-auto-rule-list> into one
// token list per component (width, style, color).
func parseGapRuleList(p *vcur) ([3][]ComponentValue, bool) {
	var lists [3][][]ComponentValue
	var out [3][]ComponentValue
	items := splitCommas(p.rest())
	if len(items) > maxGapItems {
		return out, false
	}
	auto := false
	comma := []ComponentValue{commaTok, wsTok}
	for _, item := range items {
		item = trimWS(item)
		if len(item) == 1 && item[0].Type == FunctionToken && strings.EqualFold(item[0].Value, "repeat") {
			parts := splitCommas(item[0].Children)
			if len(parts) < 2 || len(parts) > maxGapItems {
				return out, false
			}
			n, ok := parseGapRepeatCount(parts[0])
			if !ok || (n < 0 && auto) {
				return out, false
			}
			auto = auto || n < 0
			var args [3][][]ComponentValue
			for k := range args {
				args[k] = append(args[k], trimWS(parts[0]))
			}
			for _, part := range parts[1:] {
				comp, ok := parseGapRule(part)
				if !ok {
					return out, false
				}
				for k := range args {
					args[k] = append(args[k], comp[k])
				}
			}
			for k := range lists {
				fn := ComponentValue{Token: Token{Type: FunctionToken, Value: "repeat"}, Children: joinCVs(args[k], comma...)}
				lists[k] = append(lists[k], []ComponentValue{fn})
			}
			continue
		}
		comp, ok := parseGapRule(item)
		if !ok {
			return out, false
		}
		for k := range lists {
			lists[k] = append(lists[k], comp[k])
		}
	}
	if len(items) == 0 {
		return out, false
	}
	p.i = len(p.v)
	for k := range out {
		out[k] = joinCVs(lists[k], comma...)
	}
	return out, true
}

// ruleInsetValues parses 1..max rule inset values (stopping at '/').
func ruleInsetValues(p *vcur, max int) ([][]ComponentValue, bool) {
	var out [][]ComponentValue
	for len(out) < max && !p.done() && !isSlash(p.peek()) {
		p.skipWS()
		s := p.i
		if _, ok := ruleInsetP(p); !ok {
			return nil, false
		}
		out = append(out, trimWS(p.v[s:p.i]))
	}
	return out, len(out) > 0
}

// parseRuleInset4 parses <rule-inset> = a b? [/ c d?]? into cap-start,
// cap-end, junction-start, junction-end (b defaults to a, the junction
// pair to the cap pair, d to c).
func parseRuleInset4(p *vcur) ([4][]ComponentValue, bool) {
	var r [4][]ComponentValue
	caps, ok := ruleInsetValues(p, 2)
	if !ok {
		return r, false
	}
	if len(caps) == 1 {
		caps = append(caps, caps[0])
	}
	junc := caps
	if p.delim("/") {
		junc, ok = ruleInsetValues(p, 2)
		if !ok {
			return r, false
		}
		if len(junc) == 1 {
			junc = append(junc, junc[0])
		}
	}
	if !p.done() {
		return r, false
	}
	return [4][]ComponentValue{caps[0], caps[1], junc[0], junc[1]}, true
}

// registerGapShorthands registers the gap decoration shorthands.
func registerGapShorthands(reg func(name string, longhands []string, e expandFn)) {
	names := func(ax string, parts ...string) []string {
		out := make([]string, len(parts))
		for i, s := range parts {
			out[i] = ax + "-rule-" + s
		}
		return out
	}
	both := func(parts ...string) []string { return append(names("column", parts...), names("row", parts...)...) }
	ruleExpand := func(targets [][]string) expandFn {
		return func(p *vcur) (tokMap, bool) {
			comp, ok := parseGapRuleList(p)
			if !ok {
				return nil, false
			}
			m := tokMap{}
			for _, t := range targets {
				for k, n := range t {
					m[pid(n)] = comp[k]
				}
			}
			return m, true
		}
	}
	for _, ax := range []string{"column", "row"} {
		reg(ax+"-rule", names(ax, "width", "style", "color"), ruleExpand([][]string{names(ax, "width", "style", "color")}))
	}
	reg("rule", both("width", "style", "color"), ruleExpand([][]string{names("column", "width", "style", "color"), names("row", "width", "style", "color")}))

	// one value onto several longhands
	dup := func(name string, longhands []string) {
		reg(name, longhands, func(p *vcur) (tokMap, bool) {
			t, ok := tryLonghand(p, longhands[0])
			if !ok || !p.done() {
				return nil, false
			}
			m := tokMap{}
			for _, n := range longhands {
				m[pid(n)] = t
			}
			return m, true
		})
	}
	for _, s := range []string{"width", "style", "color", "break", "visibility-items"} {
		dup("rule-"+s, both(s))
	}
	for _, ax := range []string{"column", "row"} {
		dup(ax+"-rule-inset-start", names(ax, "inset-cap-start", "inset-junction-start"))
		dup(ax+"-rule-inset-end", names(ax, "inset-cap-end", "inset-junction-end"))
	}
	dup("rule-inset-start", both("inset-cap-start", "inset-junction-start"))
	dup("rule-inset-end", both("inset-cap-end", "inset-junction-end"))

	// a b? onto start/end pairs
	pairOnto := func(name string, pairs ...[]string) {
		var lh []string
		for _, pr := range pairs {
			lh = append(lh, pr...)
		}
		reg(name, lh, func(p *vcur) (tokMap, bool) {
			v, ok := ruleInsetValues(p, 2)
			if !ok || !p.done() {
				return nil, false
			}
			if len(v) == 1 {
				v = append(v, v[0])
			}
			m := tokMap{}
			for _, pr := range pairs {
				m[pid(pr[0])], m[pid(pr[1])] = v[0], v[1]
			}
			return m, true
		})
	}
	for _, ax := range []string{"column", "row"} {
		pairOnto(ax+"-rule-inset-cap", names(ax, "inset-cap-start", "inset-cap-end"))
		pairOnto(ax+"-rule-inset-junction", names(ax, "inset-junction-start", "inset-junction-end"))
	}
	pairOnto("rule-inset-cap", names("column", "inset-cap-start", "inset-cap-end"), names("row", "inset-cap-start", "inset-cap-end"))
	pairOnto("rule-inset-junction", names("column", "inset-junction-start", "inset-junction-end"), names("row", "inset-junction-start", "inset-junction-end"))

	// <rule-inset> onto the four insets of one or both axes
	insetOnto := func(name string, axes ...string) {
		var lh []string
		for _, ax := range axes {
			lh = append(lh, names(ax, "inset-cap-start", "inset-cap-end", "inset-junction-start", "inset-junction-end")...)
		}
		reg(name, lh, func(p *vcur) (tokMap, bool) {
			v, ok := parseRuleInset4(p)
			if !ok {
				return nil, false
			}
			m := tokMap{}
			for i, n := range lh {
				m[pid(n)] = v[i%4]
			}
			return m, true
		})
	}
	insetOnto("column-rule-inset", "column")
	insetOnto("row-rule-inset", "row")
	insetOnto("rule-inset", "column", "row")
}

// gapListEntry is one entry of a serialized gap list: a value (count "")
// or repeat(count, vals...).
type gapListEntry struct {
	count string
	vals  []string
}

// splitGapList splits the serialization of a gap decoration list.
func splitGapList(s string) []gapListEntry {
	var out []gapListEntry
	for _, part := range splitCommas(ParseComponentValues(s)) {
		part = trimWS(part)
		if len(part) == 1 && part[0].Type == FunctionToken && strings.EqualFold(part[0].Value, "repeat") {
			args := splitCommas(part[0].Children)
			e := gapListEntry{count: SerializeValue(trimWS(args[0]))}
			for _, a := range args[1:] {
				e.vals = append(e.vals, SerializeValue(trimWS(a)))
			}
			out = append(out, e)
			continue
		}
		out = append(out, gapListEntry{vals: []string{SerializeValue(part)}})
	}
	return out
}

// serializeGapRuleList zips width, style and color lists into a
// <gap-rule-list>; "" when their repeat structure differs. Specified
// values omit initial components; computed ones omit only style none.
func serializeGapRuleList(w, s, c string, computed bool) string {
	lw, ls, lc := splitGapList(w), splitGapList(s), splitGapList(c)
	if len(lw) != len(ls) || len(lw) != len(lc) {
		return ""
	}
	rule := func(w, s, c string) string {
		var parts []string
		if computed {
			parts = append(parts, w)
			if !strings.EqualFold(s, "none") {
				parts = append(parts, s)
			}
			return strings.Join(append(parts, c), " ")
		}
		if !strings.EqualFold(w, "medium") {
			parts = append(parts, w)
		}
		if !strings.EqualFold(s, "none") {
			parts = append(parts, s)
		}
		if !strings.EqualFold(c, "currentcolor") {
			parts = append(parts, c)
		}
		if len(parts) == 0 {
			return w
		}
		return strings.Join(parts, " ")
	}
	var out []string
	for i := range lw {
		a, b, d := lw[i], ls[i], lc[i]
		if a.count != b.count || a.count != d.count || len(a.vals) != len(b.vals) || len(a.vals) != len(d.vals) {
			return ""
		}
		var rs []string
		for j := range a.vals {
			rs = append(rs, rule(a.vals[j], b.vals[j], d.vals[j]))
		}
		if a.count == "" {
			out = append(out, rs[0])
		} else {
			out = append(out, "repeat("+a.count+", "+strings.Join(rs, ", ")+")")
		}
	}
	return strings.Join(out, ", ")
}

// serializeGapShorthand serializes a gap decoration shorthand from its
// longhand values (specified or computed); ok is false for other names.
func serializeGapShorthand(name string, v map[string]string, computed bool) (string, bool) {
	same := func(names ...string) string {
		for _, n := range names[1:] {
			if v[n] != v[names[0]] {
				return ""
			}
		}
		return v[names[0]]
	}
	inset4 := func(ax string) string {
		p := ax + "-rule-inset-"
		a, b, c, d := v[p+"cap-start"], v[p+"cap-end"], v[p+"junction-start"], v[p+"junction-end"]
		if a == b && b == c && c == d {
			return a
		}
		return a + " " + b + " / " + c + " " + d
	}
	min2 := func(a, b string) string {
		if a == b {
			return a
		}
		return a + " " + b
	}
	rule := func(ax string) string {
		return serializeGapRuleList(v[ax+"-rule-width"], v[ax+"-rule-style"], v[ax+"-rule-color"], computed)
	}
	switch name {
	case "column-rule", "row-rule":
		return rule(strings.TrimSuffix(name, "-rule")), true
	case "rule":
		if c := rule("column"); c == rule("row") {
			return c, true
		}
		return "", true
	case "rule-width", "rule-style", "rule-color", "rule-break", "rule-visibility-items":
		s := strings.TrimPrefix(name, "rule-")
		return same("column-rule-"+s, "row-rule-"+s), true
	case "column-rule-inset", "row-rule-inset":
		return inset4(strings.TrimSuffix(name, "-rule-inset")), true
	case "rule-inset":
		if c := inset4("column"); c == inset4("row") {
			return c, true
		}
		return "", true
	case "column-rule-inset-cap", "row-rule-inset-cap", "column-rule-inset-junction", "row-rule-inset-junction":
		return min2(v[name+"-start"], v[name+"-end"]), true
	case "rule-inset-cap", "rule-inset-junction":
		s := strings.TrimPrefix(name, "rule-inset-")
		c := min2(v["column-rule-inset-"+s+"-start"], v["column-rule-inset-"+s+"-end"])
		if c != min2(v["row-rule-inset-"+s+"-start"], v["row-rule-inset-"+s+"-end"]) {
			return "", true
		}
		return c, true
	case "column-rule-inset-start", "row-rule-inset-start", "column-rule-inset-end", "row-rule-inset-end":
		ax, se, _ := strings.Cut(name, "-rule-inset-")
		return same(ax+"-rule-inset-cap-"+se, ax+"-rule-inset-junction-"+se), true
	case "rule-inset-start", "rule-inset-end":
		se := strings.TrimPrefix(name, "rule-inset-")
		return same("column-rule-inset-cap-"+se, "column-rule-inset-junction-"+se,
			"row-rule-inset-cap-"+se, "row-rule-inset-junction-"+se), true
	}
	return "", false
}

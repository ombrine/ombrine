package css

import (
	"strings"
)

type tokMap = map[PropID][]ComponentValue

func pid(name string) PropID {
	d := propByName[name]
	if d == nil {
		panic("css: unknown property " + name)
	}
	return d.id
}

func span(p *vcur, start int) []ComponentValue { return trimWS(p.v[start:p.i]) }

// tryLonghand attempts the longhand's parser at the cursor; on success the
// consumed tokens are returned.
func tryLonghand(p *vcur, name string) ([]ComponentValue, bool) {
	d := propByName[name]
	save := p.i
	p.skipWS()
	start := p.i
	if _, ok := d.parse(p); ok && p.i > start {
		return span(p, start), true
	}
	p.i = save
	return nil, false
}

// anyOrder implements "a || b || c" over longhand parsers. stopAt ends the
// group (e.g. at a comma or '/').
func anyOrder(p *vcur, names []string, m tokMap, stopAt func(c *ComponentValue) bool) bool {
	used := make([]bool, len(names))
	any := false
	for !p.done() {
		c := p.peek()
		if stopAt != nil && stopAt(c) {
			break
		}
		matched := false
		for i, n := range names {
			if used[i] {
				continue
			}
			if t, ok := tryLonghand(p, n); ok {
				m[pid(n)] = t
				used[i] = true
				matched = true
				any = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return any
}

func isComma(c *ComponentValue) bool { return c.Type == CommaToken }
func isSlash(c *ComponentValue) bool { return c.Type == DelimToken && c.Value == "/" }

// box4 expands 1-4 values onto top/right/bottom/left longhands.
func box4(names [4]string) expandFn {
	return func(p *vcur) (tokMap, bool) {
		var parts [][]ComponentValue
		for !p.done() && len(parts) < 4 {
			t, ok := tryLonghand(p, names[0])
			if !ok {
				return nil, false
			}
			parts = append(parts, t)
		}
		if len(parts) == 0 || !p.done() {
			return nil, false
		}
		var e [4][]ComponentValue
		switch len(parts) {
		case 1:
			e = [4][]ComponentValue{parts[0], parts[0], parts[0], parts[0]}
		case 2:
			e = [4][]ComponentValue{parts[0], parts[1], parts[0], parts[1]}
		case 3:
			e = [4][]ComponentValue{parts[0], parts[1], parts[2], parts[1]}
		default:
			e = [4][]ComponentValue{parts[0], parts[1], parts[2], parts[3]}
		}
		m := tokMap{}
		for i, n := range names {
			m[pid(n)] = e[i]
		}
		return m, true
	}
}

// pair expands 1-2 values onto two longhands (second defaults to first).
func pair(a, b string) expandFn {
	return func(p *vcur) (tokMap, bool) {
		t1, ok := tryLonghand(p, a)
		if !ok {
			return nil, false
		}
		t2 := t1
		if !p.done() {
			if t2, ok = tryLonghand(p, b); !ok {
				return nil, false
			}
		}
		if !p.done() {
			return nil, false
		}
		return tokMap{pid(a): t1, pid(b): t2}, true
	}
}

// slashPair expands "a [/ b]?" (b defaults to a, or to dflt when set).
func slashPair(a, b string, copyFirst bool) expandFn {
	return func(p *vcur) (tokMap, bool) {
		t1, ok := tryLonghand(p, a)
		if !ok {
			return nil, false
		}
		m := tokMap{pid(a): t1}
		if p.delim("/") {
			t2, ok := tryLonghand(p, b)
			if !ok {
				return nil, false
			}
			m[pid(b)] = t2
		} else if copyFirst {
			m[pid(b)] = t1
		}
		if !p.done() {
			return nil, false
		}
		return m, true
	}
}

func joinLayers(layers [][]ComponentValue) []ComponentValue {
	var out []ComponentValue
	for i, l := range layers {
		if i > 0 {
			out = append(out, ComponentValue{Token: Token{Type: CommaToken, Value: ","}}, ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}})
		}
		out = append(out, l...)
	}
	return out
}

func identCV(s string) []ComponentValue {
	return []ComponentValue{{Token: Token{Type: IdentToken, Value: s}}}
}

func defineShorthands() {
	sides := [4]string{"top", "right", "bottom", "left"}
	sideNames := func(f func(s string) string) [4]string {
		var out [4]string
		for i, s := range sides {
			out[i] = f(s)
		}
		return out
	}
	reg := func(name string, longhands []string, e expandFn) { shorthandProp(name, longhands, e) }
	reg4 := func(name string, n [4]string) { reg(name, n[:], box4(n)) }

	reg4("margin", sideNames(func(s string) string { return "margin-" + s }))
	reg4("padding", sideNames(func(s string) string { return "padding-" + s }))
	reg4("inset", sides)
	reg4("border-width", sideNames(func(s string) string { return "border-" + s + "-width" }))
	reg4("border-style", sideNames(func(s string) string { return "border-" + s + "-style" }))
	reg4("border-color", sideNames(func(s string) string { return "border-" + s + "-color" }))
	reg4("scroll-margin", sideNames(func(s string) string { return "scroll-margin-" + s }))
	reg4("scroll-padding", sideNames(func(s string) string { return "scroll-padding-" + s }))
	reg("margin-block", []string{"margin-block-start", "margin-block-end"}, pair("margin-block-start", "margin-block-end"))
	reg("margin-inline", []string{"margin-inline-start", "margin-inline-end"}, pair("margin-inline-start", "margin-inline-end"))
	reg("padding-block", []string{"padding-block-start", "padding-block-end"}, pair("padding-block-start", "padding-block-end"))
	reg("padding-inline", []string{"padding-inline-start", "padding-inline-end"}, pair("padding-inline-start", "padding-inline-end"))
	for _, sp := range []string{"scroll-margin-block", "scroll-margin-inline", "scroll-padding-block", "scroll-padding-inline"} {
		reg(sp, []string{sp + "-start", sp + "-end"}, pair(sp+"-start", sp+"-end"))
	}
	reg("inset-block", []string{"inset-block-start", "inset-block-end"}, pair("inset-block-start", "inset-block-end"))
	reg("inset-inline", []string{"inset-inline-start", "inset-inline-end"}, pair("inset-inline-start", "inset-inline-end"))
	reg("border-block-width", []string{"border-block-start-width", "border-block-end-width"}, pair("border-block-start-width", "border-block-end-width"))
	reg("border-inline-width", []string{"border-inline-start-width", "border-inline-end-width"}, pair("border-inline-start-width", "border-inline-end-width"))
	reg("border-block-style", []string{"border-block-start-style", "border-block-end-style"}, pair("border-block-start-style", "border-block-end-style"))
	reg("border-inline-style", []string{"border-inline-start-style", "border-inline-end-style"}, pair("border-inline-start-style", "border-inline-end-style"))
	reg("border-block-color", []string{"border-block-start-color", "border-block-end-color"}, pair("border-block-start-color", "border-block-end-color"))
	reg("border-inline-color", []string{"border-inline-start-color", "border-inline-end-color"}, pair("border-inline-start-color", "border-inline-end-color"))

	// border sides
	sideExpand := func(w, s, c string) expandFn {
		return func(p *vcur) (tokMap, bool) {
			m := tokMap{}
			if !anyOrder(p, []string{w, s, c}, m, nil) {
				return nil, false
			}
			return m, true
		}
	}
	for _, s := range sides {
		w, st, c := "border-"+s+"-width", "border-"+s+"-style", "border-"+s+"-color"
		reg("border-"+s, []string{w, st, c}, sideExpand(w, st, c))
	}
	for _, logical := range []string{"border-block-start", "border-block-end", "border-inline-start", "border-inline-end"} {
		w, st, c := logical+"-width", logical+"-style", logical+"-color"
		reg(logical, []string{w, st, c}, sideExpand(w, st, c))
	}
	multiSide := func(ss []string) ([]string, expandFn) {
		var lh []string
		for _, s := range ss {
			lh = append(lh, "border-"+s+"-width", "border-"+s+"-style", "border-"+s+"-color")
		}
		return lh, func(p *vcur) (tokMap, bool) {
			m := tokMap{}
			w, st, c := "border-"+ss[0]+"-width", "border-"+ss[0]+"-style", "border-"+ss[0]+"-color"
			if !anyOrder(p, []string{w, st, c}, m, nil) {
				return nil, false
			}
			for _, x := range []string{w, st, c} {
				if _, ok := m[pid(x)]; !ok {
					m[pid(x)] = propByName[x].initialTokens
				}
			}
			for _, s := range ss[1:] {
				m[pid("border-"+s+"-width")] = m[pid(w)]
				m[pid("border-"+s+"-style")] = m[pid(st)]
				m[pid("border-"+s+"-color")] = m[pid(c)]
			}
			return m, true
		}
	}
	lh, e := multiSide([]string{"block-start", "block-end"})
	reg("border-block", lh, e)
	lh, e = multiSide([]string{"inline-start", "inline-end"})
	reg("border-inline", lh, e)
	// border also resets border-image
	borderLH, borderE := multiSide(sides[:])
	borderLH = append(borderLH, "border-image-source", "border-image-slice", "border-image-width", "border-image-outset", "border-image-repeat")
	reg("border", borderLH, borderE)

	corners := []string{"border-top-left-radius", "border-top-right-radius", "border-bottom-right-radius", "border-bottom-left-radius"}
	reg("border-radius", corners, func(p *vcur) (tokMap, bool) {
		var h, v [][]ComponentValue
		cur := &h
		for !p.done() {
			if p.delim("/") {
				if cur == &v || len(h) == 0 {
					return nil, false
				}
				cur = &v
				continue
			}
			c := p.next()
			if _, ok := parseLengthCV(c, fPct); !ok {
				return nil, false
			}
			if len(*cur) == 4 {
				return nil, false
			}
			*cur = append(*cur, []ComponentValue{*c})
		}
		if len(h) == 0 || (cur == &v && len(v) == 0) {
			return nil, false
		}
		expand := func(x [][]ComponentValue) [][]ComponentValue {
			switch len(x) {
			case 1:
				return [][]ComponentValue{x[0], x[0], x[0], x[0]}
			case 2:
				return [][]ComponentValue{x[0], x[1], x[0], x[1]}
			case 3:
				return [][]ComponentValue{x[0], x[1], x[2], x[1]}
			}
			return x
		}
		h = expand(h)
		if len(v) == 0 {
			v = h
		} else {
			v = expand(v)
		}
		m := tokMap{}
		for i, c := range corners {
			if SerializeValue(h[i]) == SerializeValue(v[i]) {
				m[pid(c)] = h[i] // a circular corner serializes once
				continue
			}
			t := append(append([]ComponentValue{}, h[i]...), ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}})
			m[pid(c)] = append(t, v[i]...)
		}
		return m, true
	})
	alias("-webkit-border-radius", "border-radius")

	reg("border-image", []string{"border-image-source", "border-image-slice", "border-image-width", "border-image-outset", "border-image-repeat"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		got := false
		for !p.done() {
			if _, ok := m[pid("border-image-source")]; !ok {
				if t, ok := tryLonghand(p, "border-image-source"); ok {
					m[pid("border-image-source")] = t
					got = true
					continue
				}
			}
			if _, ok := m[pid("border-image-repeat")]; !ok {
				if t, ok := tryLonghand(p, "border-image-repeat"); ok {
					m[pid("border-image-repeat")] = t
					got = true
					continue
				}
			}
			if _, ok := m[pid("border-image-slice")]; !ok {
				if t, ok := tryLonghand(p, "border-image-slice"); ok {
					m[pid("border-image-slice")] = t
					got = true
					if p.delim("/") {
						if t, ok := tryLonghand(p, "border-image-width"); ok {
							m[pid("border-image-width")] = t
						}
						if p.delim("/") {
							t, ok := tryLonghand(p, "border-image-outset")
							if !ok {
								return nil, false
							}
							m[pid("border-image-outset")] = t
						} else if _, ok := m[pid("border-image-width")]; !ok {
							return nil, false
						}
					}
					continue
				}
			}
			return nil, false
		}
		return m, got
	})
	alias("-webkit-border-image", "border-image")

	// outline, column-rule, text-decoration, -webkit-text-stroke
	reg("outline", []string{"outline-color", "outline-style", "outline-width"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"outline-width", "outline-style", "outline-color"}, m, nil)
	})
	registerGapShorthands(reg) // column-rule, row-rule, rule, rule-inset, ... (gaps.go)
	registerAnimRangeShorthand(reg)
	alias("-webkit-column-rule", "column-rule")
	reg("text-decoration", []string{"text-decoration-line", "text-decoration-thickness", "text-decoration-style", "text-decoration-color"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"text-decoration-line", "text-decoration-style", "text-decoration-color", "text-decoration-thickness"}, m, nil)
	})
	reg("-webkit-text-stroke", []string{"-webkit-text-stroke-width", "-webkit-text-stroke-color"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"-webkit-text-stroke-width", "-webkit-text-stroke-color"}, m, nil)
	})
	// text-emphasis: <'text-emphasis-style'> || <'text-emphasis-color'>
	reg("text-emphasis", []string{"text-emphasis-style", "text-emphasis-color"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"text-emphasis-style", "text-emphasis-color"}, m, nil)
	})
	alias("-webkit-text-emphasis", "text-emphasis")
	alias("-epub-text-emphasis", "text-emphasis")

	reg("overflow", []string{"overflow-x", "overflow-y"}, pair("overflow-x", "overflow-y"))
	reg("overscroll-behavior", []string{"overscroll-behavior-x", "overscroll-behavior-y"}, pair("overscroll-behavior-x", "overscroll-behavior-y"))
	reg("gap", []string{"row-gap", "column-gap"}, pair("row-gap", "column-gap"))
	alias("grid-gap", "gap")
	reg("place-content", []string{"align-content", "justify-content"}, func(p *vcur) (tokMap, bool) {
		t1, ok := tryLonghand(p, "align-content")
		if !ok {
			return nil, false
		}
		t2 := t1
		if !p.done() {
			if t2, ok = tryLonghand(p, "justify-content"); !ok {
				return nil, false
			}
		} else if SerializeValue(t1) == "baseline" || strings.HasSuffix(SerializeValue(t1), " baseline") {
			t2 = identCV("start")
		}
		return tokMap{pid("align-content"): t1, pid("justify-content"): t2}, p.done()
	})
	reg("place-items", []string{"align-items", "justify-items"}, pair("align-items", "justify-items"))
	reg("place-self", []string{"align-self", "justify-self"}, pair("align-self", "justify-self"))

	reg("flex-flow", []string{"flex-direction", "flex-wrap"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"flex-direction", "flex-wrap"}, m, nil)
	})
	alias("-webkit-flex-flow", "flex-flow")
	reg("flex", []string{"flex-grow", "flex-shrink", "flex-basis"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		saved := p.i
		if k, ok := p.keyword("none", "auto"); ok && p.done() {
			if k == "none" {
				m[pid("flex-grow")], m[pid("flex-shrink")] = identOrNum("0"), identOrNum("0")
			} else {
				m[pid("flex-grow")], m[pid("flex-shrink")] = identOrNum("1"), identOrNum("1")
			}
			m[pid("flex-basis")] = identCV("auto")
			return m, true
		} else if ok {
			if k == "none" {
				return nil, false
			}
			// "auto" may be followed by <flex-grow> [<flex-shrink>] (CSS Flexbox §7.1)
			p.i = saved
		}
		gotNums, gotBasis := false, false
		for !p.done() {
			c := p.peek()
			if !gotNums {
				if _, ok := parseNumberCV(c); ok && !(c.Type == NumberToken && c.Num == 0 && false) {
					t, ok := tryLonghand(p, "flex-grow")
					if !ok {
						return nil, false
					}
					m[pid("flex-grow")] = t
					if c2 := p.peek(); c2 != nil {
						if _, ok := parseNumberCV(c2); ok {
							t, ok := tryLonghand(p, "flex-shrink")
							if !ok {
								return nil, false
							}
							m[pid("flex-shrink")] = t
						}
					}
					gotNums = true
					continue
				}
			}
			if !gotBasis {
				if t, ok := tryLonghand(p, "flex-basis"); ok {
					m[pid("flex-basis")] = t
					gotBasis = true
					continue
				}
			}
			return nil, false
		}
		if !gotNums && !gotBasis {
			return nil, false
		}
		if _, ok := m[pid("flex-shrink")]; !ok {
			m[pid("flex-shrink")] = identOrNum("1")
		}
		if !gotNums {
			m[pid("flex-grow")] = identOrNum("1")
		}
		if !gotBasis {
			m[pid("flex-basis")] = []ComponentValue{{Token: Token{Type: PercentageToken, Num: 0, Repr: "0"}}}
		}
		return m, true
	})
	alias("-webkit-flex", "flex")

	reg("list-style", []string{"list-style-position", "list-style-image", "list-style-type"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		nones := 0
		for !p.done() {
			if _, ok := p.keyword("none"); ok {
				nones++
				continue
			}
			matched := false
			for _, n := range []string{"list-style-position", "list-style-image", "list-style-type"} {
				if _, ok := m[pid(n)]; ok {
					continue
				}
				if t, ok := tryLonghand(p, n); ok {
					m[pid(n)] = t
					matched = true
					break
				}
			}
			if !matched {
				return nil, false
			}
		}
		_, hasImg := m[pid("list-style-image")]
		_, hasType := m[pid("list-style-type")]
		switch nones {
		case 0:
		case 1:
			if !hasType {
				m[pid("list-style-type")] = identCV("none")
			} else if !hasImg {
				m[pid("list-style-image")] = identCV("none")
			} else {
				return nil, false
			}
		case 2:
			if hasImg || hasType {
				return nil, false
			}
			m[pid("list-style-type")] = identCV("none")
			m[pid("list-style-image")] = identCV("none")
		default:
			return nil, false
		}
		return m, len(m) > 0 || nones > 0
	})

	reg("columns", []string{"column-width", "column-count"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		autos := 0
		for !p.done() {
			if _, ok := p.keyword("auto"); ok {
				autos++
				continue
			}
			c := p.peek()
			if c.Type == NumberToken {
				if _, ok := m[pid("column-count")]; ok {
					return nil, false
				}
				t, ok := tryLonghand(p, "column-count")
				if !ok {
					return nil, false
				}
				m[pid("column-count")] = t
				continue
			}
			if _, ok := m[pid("column-width")]; ok {
				return nil, false
			}
			t, ok := tryLonghand(p, "column-width")
			if !ok {
				return nil, false
			}
			m[pid("column-width")] = t
		}
		return m, len(m)+autos > 0 && len(m)+autos <= 2
	})
	alias("-webkit-columns", "columns")

	reg("white-space", []string{"white-space-collapse", "text-wrap-mode"}, func(p *vcur) (tokMap, bool) {
		legacy := map[string][2]string{"normal": {"collapse", "wrap"}, "pre": {"preserve", "nowrap"},
			"nowrap": {"collapse", "nowrap"}, "pre-wrap": {"preserve", "wrap"}, "break-spaces": {"break-spaces", "wrap"},
			"pre-line": {"preserve-breaks", "wrap"}}
		save := p.i
		if id, ok := p.ident(); ok && p.done() {
			if v, ok := legacy[id]; ok {
				return tokMap{pid("white-space-collapse"): identCV(v[0]), pid("text-wrap-mode"): identCV(v[1])}, true
			}
		}
		p.i = save
		m := tokMap{}
		return m, anyOrder(p, []string{"white-space-collapse", "text-wrap-mode"}, m, nil)
	})
	reg("text-wrap", []string{"text-wrap-mode", "text-wrap-style"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		return m, anyOrder(p, []string{"text-wrap-mode", "text-wrap-style"}, m, nil)
	})

	// position-try: <'position-try-order'>? <'position-try-fallbacks'>
	reg("position-try", []string{"position-try-order", "position-try-fallbacks"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{pid("position-try-order"): identCV("normal")}
		if t, ok := tryLonghand(p, "position-try-order"); ok {
			m[pid("position-try-order")] = t
		}
		t, ok := tryLonghand(p, "position-try-fallbacks")
		if !ok || !p.done() {
			return nil, false
		}
		m[pid("position-try-fallbacks")] = t
		return m, true
	})
	reg("marker", []string{"marker-start", "marker-mid", "marker-end"}, func(p *vcur) (tokMap, bool) {
		t, ok := tryLonghand(p, "marker-start")
		if !ok || !p.done() {
			return nil, false
		}
		return tokMap{pid("marker-start"): t, pid("marker-mid"): t, pid("marker-end"): t}, true
	})
	reg("container", []string{"container-name", "container-type"}, slashPair("container-name", "container-type", false))
	reg("contain-intrinsic-size", []string{"contain-intrinsic-width", "contain-intrinsic-height"}, func(p *vcur) (tokMap, bool) {
		p.i = len(p.v)
		return tokMap{}, true
	})

	// page-break-* legacy shorthands
	pageBreak := func(name, target string, inside bool) {
		reg(name, []string{target}, func(p *vcur) (tokMap, bool) {
			k, ok := p.keyword("auto", "always", "avoid", "left", "right", "recto", "verso")
			if !ok || !p.done() {
				return nil, false
			}
			if inside && k != "auto" && k != "avoid" {
				return nil, false
			}
			if k == "always" {
				k = "page"
			}
			return tokMap{pid(target): identCV(k)}, true
		})
	}
	pageBreak("page-break-before", "break-before", false)
	pageBreak("page-break-after", "break-after", false)
	pageBreak("page-break-inside", "break-inside", true)
	alias("-webkit-column-break-before", "break-before")
	alias("-webkit-column-break-after", "break-after")
	alias("-webkit-column-break-inside", "break-inside")

	reg("background-position", []string{"background-position-x", "background-position-y"}, func(p *vcur) (tokMap, bool) {
		var xs, ys [][]ComponentValue
		for {
			start := p.i
			if _, ok := parsePosition(p); !ok {
				return nil, false
			}
			x, y := positionAxisTokens(p.v[start:p.i])
			xs, ys = append(xs, x), append(ys, y)
			if !p.comma() {
				break
			}
		}
		return tokMap{pid("background-position-x"): joinLayers(xs), pid("background-position-y"): joinLayers(ys)}, p.done()
	})

	reg("mask-position", []string{"mask-position-x", "mask-position-y"}, func(p *vcur) (tokMap, bool) {
		var xs, ys [][]ComponentValue
		for {
			start := p.i
			if _, ok := parseGradientPosition(p); !ok {
				return nil, false
			}
			x, y := positionAxisTokens(p.v[start:p.i])
			xs, ys = append(xs, x), append(ys, y)
			if !p.comma() {
				break
			}
		}
		return tokMap{pid("mask-position-x"): joinLayers(xs), pid("mask-position-y"): joinLayers(ys)}, p.done()
	})
	alias("-webkit-mask-position", "mask-position")
	reg("mask", []string{"mask-image", "mask-position-x", "mask-position-y", "mask-size", "mask-repeat",
		"mask-origin", "mask-clip", "mask-composite", "mask-mode"}, expandMask)
	alias("-webkit-mask", "mask")

	bgLonghands := []string{"background-image", "background-position-x", "background-position-y", "background-size",
		"background-repeat", "background-attachment", "background-origin", "background-clip", "background-color"}
	reg("background", bgLonghands, expandBackground)

	reg("font", []string{"font-style", "font-variant-caps", "font-weight", "font-stretch", "font-size", "line-height", "font-family",
		"font-variant-numeric", "font-variant-ligatures", "font-variant-east-asian", "font-variant-position",
		"font-size-adjust", "font-kerning", "font-feature-settings", "font-variation-settings", "font-optical-sizing"}, expandFont)
	reg("font-variant", []string{"font-variant-caps", "font-variant-numeric", "font-variant-ligatures", "font-variant-east-asian", "font-variant-position"}, func(p *vcur) (tokMap, bool) {
		m := tokMap{}
		if k, ok := p.keyword("normal", "none"); ok {
			if !p.done() {
				return nil, false
			}
			if k == "none" {
				m[pid("font-variant-ligatures")] = identCV("none")
			}
			return m, true
		}
		groups := map[string][][]string{"font-variant-numeric": numericGroups, "font-variant-ligatures": ligatureGroups, "font-variant-east-asian": eastAsianGroups}
		words := map[string][]string{}
		for !p.done() {
			c := p.peek()
			if c.Type != IdentToken {
				return nil, false
			}
			k := asciiLower(c.Value)
			found := false
			for prop, gs := range groups {
				for _, g := range gs {
					for _, w := range g {
						if w == k {
							words[prop] = append(words[prop], k)
							found = true
						}
					}
				}
			}
			if !found {
				if t, ok := tryLonghand(p, "font-variant-caps"); ok {
					if _, dup := m[pid("font-variant-caps")]; dup {
						return nil, false
					}
					m[pid("font-variant-caps")] = t
					continue
				}
				if t, ok := tryLonghand(p, "font-variant-position"); ok {
					m[pid("font-variant-position")] = t
					continue
				}
				return nil, false
			}
			p.i++
		}
		for prop, ws := range words {
			var toks []ComponentValue
			for i, w := range ws {
				if i > 0 {
					toks = append(toks, ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}})
				}
				toks = append(toks, identCV(w)...)
			}
			m[pid(prop)] = toks
		}
		return m, true
	})

	reg("transition", []string{"transition-property", "transition-duration", "transition-timing-function", "transition-delay", "transition-behavior"}, expandTransition)
	alias("-webkit-transition", "transition")
	reg("animation", []string{"animation-name", "animation-duration", "animation-timing-function", "animation-delay",
		"animation-iteration-count", "animation-direction", "animation-fill-mode", "animation-play-state"}, expandAnimation)
	alias("-webkit-animation", "animation")

	reg("grid-row", []string{"grid-row-start", "grid-row-end"}, gridLinePair("grid-row-start", "grid-row-end"))
	reg("grid-column", []string{"grid-column-start", "grid-column-end"}, gridLinePair("grid-column-start", "grid-column-end"))
	reg("grid-area", []string{"grid-row-start", "grid-column-start", "grid-row-end", "grid-column-end"}, expandGridArea)
	reg("grid-template", []string{"grid-template-rows", "grid-template-columns", "grid-template-areas"}, expandGridTemplate)
	reg("grid", []string{"grid-template-rows", "grid-template-columns", "grid-template-areas", "grid-auto-rows", "grid-auto-columns", "grid-auto-flow"}, expandGrid)

	// all: every property except direction and unicode-bidi
	var allLH []string
	for _, d := range propTable[1:] {
		if !d.isShorthand() && !d.ignored && d.name != "direction" && d.name != "unicode-bidi" {
			allLH = append(allLH, d.name)
		}
	}
	reg("all", allLH, func(p *vcur) (tokMap, bool) { return nil, false })
}

func identOrNum(s string) []ComponentValue {
	return ParseComponentValues(s)
}

func lengthTokens(l Length) []ComponentValue {
	return trimWS(ParseComponentValues(l.String()))
}

func expandBackground(p *vcur) (tokMap, bool) {
	type layer struct {
		img, posx, posy, size, repeat, attach, origin, clip []ComponentValue
	}
	var layers []layer
	var color []ComponentValue
	for {
		var l layer
		gotBoxes := 0
		for !p.done() {
			c := p.peek()
			if c.Type == CommaToken {
				break
			}
			if l.img == nil {
				start := p.i
				if _, ok := imageOrNoneItem(p); ok {
					l.img = trimWS(p.v[start:p.i])
					continue
				}
				p.i = start
			}
			if l.posx == nil {
				save := p.i
				if _, ok := parsePosition(p); ok {
					l.posx, l.posy = positionAxisTokens(p.v[save:p.i])
					if p.delim("/") {
						start := p.i
						if _, ok := bgSizeItem(p); !ok {
							return nil, false
						}
						l.size = trimWS(p.v[start:p.i])
					}
					continue
				}
				p.i = save
			}
			if l.repeat == nil {
				start := p.i
				if _, ok := bgRepeatItem(p); ok {
					l.repeat = trimWS(p.v[start:p.i])
					continue
				}
			}
			if l.attach == nil {
				if k, ok := p.keyword("scroll", "fixed", "local"); ok {
					l.attach = identCV(k)
					continue
				}
			}
			if gotBoxes < 2 {
				save := p.i
				if k, ok := p.keyword("border-box", "padding-box", "content-box", "text"); ok {
					if gotBoxes == 0 {
						l.origin = identCV(k)
						if k == "text" {
							l.origin = nil
						}
						l.clip = identCV(k)
					} else {
						l.clip = identCV(k)
					}
					gotBoxes++
					continue
				}
				p.i = save
			}
			if color == nil {
				if _, ok := parseColorCV(c); ok {
					p.i++
					color = []ComponentValue{*c}
					continue
				}
			}
			return nil, false
		}
		layers = append(layers, l)
		if !p.comma() {
			break
		}
		if color != nil {
			return nil, false // color only allowed in the final layer
		}
	}
	if !p.done() {
		return nil, false
	}
	m := tokMap{}
	collect := func(name string, get func(l layer) []ComponentValue) {
		var parts [][]ComponentValue
		for _, l := range layers {
			t := get(l)
			if t == nil {
				t = propByName[name].initialTokens
			}
			parts = append(parts, t)
		}
		m[pid(name)] = joinLayers(parts)
	}
	collect("background-image", func(l layer) []ComponentValue { return l.img })
	collect("background-position-x", func(l layer) []ComponentValue { return l.posx })
	collect("background-position-y", func(l layer) []ComponentValue { return l.posy })
	collect("background-size", func(l layer) []ComponentValue { return l.size })
	collect("background-repeat", func(l layer) []ComponentValue { return l.repeat })
	collect("background-attachment", func(l layer) []ComponentValue { return l.attach })
	collect("background-origin", func(l layer) []ComponentValue { return l.origin })
	collect("background-clip", func(l layer) []ComponentValue { return l.clip })
	if color != nil {
		m[pid("background-color")] = color
	}
	return m, true
}

// expandMask expands the mask shorthand (CSS Masking 1 §7.1): per layer
// <mask-reference> || <position> [/ <bg-size>]? || <repeat-style> ||
// <geometry-box> || [<geometry-box> | no-clip] || <compositing-operator> ||
// <masking-mode>.
func expandMask(p *vcur) (tokMap, bool) {
	type layer struct {
		img, posx, posy, size, repeat, origin, clip, comp, mode []ComponentValue
	}
	var layers []layer
	boxes := []string{"border-box", "padding-box", "content-box", "fill-box", "stroke-box", "view-box", "border", "padding", "content"}
	for {
		var l layer
		gotBoxes := 0
		for !p.done() {
			c := p.peek()
			if c.Type == CommaToken {
				break
			}
			if l.img == nil {
				start := p.i
				if _, ok := imageOrNoneItem(p); ok {
					l.img = trimWS(p.v[start:p.i])
					continue
				}
				p.i = start
			}
			if l.posx == nil {
				save := p.i
				if _, ok := parseGradientPosition(p); ok {
					l.posx, l.posy = positionAxisTokens(p.v[save:p.i])
					if p.delim("/") {
						start := p.i
						if _, ok := bgSizeItem(p); !ok {
							return nil, false
						}
						l.size = trimWS(p.v[start:p.i])
					}
					continue
				}
				p.i = save
			}
			if l.repeat == nil {
				start := p.i
				if _, ok := bgRepeatItem(p); ok {
					l.repeat = trimWS(p.v[start:p.i])
					continue
				}
				p.i = start
			}
			if gotBoxes < 2 {
				// one box sets origin and clip, two set origin then
				// clip; no-clip (a clip value only) may come first
				if k, ok := p.keyword(boxes...); ok {
					switch {
					case l.origin == nil:
						l.origin = identCV(k)
						if gotBoxes == 0 {
							l.clip = identCV(k)
						}
					default:
						l.clip = identCV(k)
					}
					gotBoxes++
					continue
				}
				if k, ok := p.keyword("no-clip"); ok && (gotBoxes == 0 || l.origin != nil) {
					l.clip = identCV(k)
					gotBoxes++
					continue
				}
			}
			if l.comp == nil {
				if k, ok := p.keyword("add", "subtract", "intersect", "exclude"); ok {
					l.comp = identCV(k)
					continue
				}
			}
			if l.mode == nil {
				if k, ok := p.keyword("alpha", "luminance", "match-source"); ok {
					l.mode = identCV(k)
					continue
				}
			}
			return nil, false
		}
		layers = append(layers, l)
		if !p.comma() {
			break
		}
	}
	if !p.done() {
		return nil, false
	}
	m := tokMap{}
	collect := func(name string, get func(l layer) []ComponentValue) {
		var parts [][]ComponentValue
		for _, l := range layers {
			t := get(l)
			if t == nil {
				t = propByName[name].initialTokens
			}
			parts = append(parts, t)
		}
		m[pid(name)] = joinLayers(parts)
	}
	collect("mask-image", func(l layer) []ComponentValue { return l.img })
	collect("mask-position-x", func(l layer) []ComponentValue { return l.posx })
	collect("mask-position-y", func(l layer) []ComponentValue { return l.posy })
	collect("mask-size", func(l layer) []ComponentValue { return l.size })
	collect("mask-repeat", func(l layer) []ComponentValue { return l.repeat })
	collect("mask-origin", func(l layer) []ComponentValue { return l.origin })
	collect("mask-clip", func(l layer) []ComponentValue { return l.clip })
	collect("mask-composite", func(l layer) []ComponentValue { return l.comp })
	collect("mask-mode", func(l layer) []ComponentValue { return l.mode })
	return m, true
}

func hasComma(v []ComponentValue) bool {
	for _, c := range v {
		if c.Type == CommaToken {
			return true
		}
	}
	return false
}

var systemFonts = map[string]bool{"caption": true, "icon": true, "menu": true, "message-box": true, "small-caption": true, "status-bar": true,
	"-webkit-small-control": true, "-webkit-control": true, "-webkit-mini-control": true}

func expandFont(p *vcur) (tokMap, bool) {
	m := tokMap{}
	save := p.i
	if id, ok := p.ident(); ok && p.done() && systemFonts[id] {
		m[pid("font-size")] = ParseComponentValues("13px")
		m[pid("font-family")] = identCV("system-ui")
		return m, true
	}
	p.i = save
	// [style || variant-css2 || weight || stretch-css3]? size [/ line-height]? family
	normals := 0
	for n := 0; n < 4 && !p.done(); n++ {
		c := p.peek()
		if c.Type == IdentToken && strings.EqualFold(c.Value, "normal") {
			p.i++
			normals++
			continue
		}
		if _, ok := m[pid("font-style")]; !ok {
			if t, ok := tryLonghand(p, "font-style"); ok {
				m[pid("font-style")] = t
				continue
			}
		}
		if _, ok := m[pid("font-variant-caps")]; !ok {
			if k, ok := p.keyword("small-caps"); ok {
				m[pid("font-variant-caps")] = identCV(k)
				continue
			}
		}
		if _, ok := m[pid("font-weight")]; !ok {
			if c.Type != NumberToken || (c.Num >= 1 && c.Num <= 1000) {
				// a number here is a weight (sizes need units)
				if t, ok := tryLonghand(p, "font-weight"); ok {
					m[pid("font-weight")] = t
					continue
				}
			}
		}
		if _, ok := m[pid("font-stretch")]; !ok {
			start := p.i
			if _, ok := fontStretchItem(p, true); ok {
				m[pid("font-stretch")] = trimWS(p.v[start:p.i])
				continue
			}
		}
		break
	}
	t, ok := tryLonghand(p, "font-size")
	if !ok {
		return nil, false
	}
	m[pid("font-size")] = t
	if p.delim("/") {
		t, ok := tryLonghand(p, "line-height")
		if !ok {
			return nil, false
		}
		m[pid("line-height")] = t
	}
	t, ok = tryLonghand(p, "font-family")
	if !ok || !p.done() {
		return nil, false
	}
	m[pid("font-family")] = t
	return m, true
}

func expandTransition(p *vcur) (tokMap, bool) {
	names := []string{"transition-property", "transition-duration", "transition-timing-function", "transition-delay", "transition-behavior"}
	lists := make([][][]ComponentValue, len(names))
	count := 0
	for {
		item := map[string][]ComponentValue{}
		for !p.done() && !isComma(p.peek()) {
			c := p.peek()
			if _, ok := parseTimeCV(c); ok {
				if item["transition-duration"] == nil {
					p.i++
					item["transition-duration"] = []ComponentValue{*c}
					continue
				}
				if item["transition-delay"] == nil {
					p.i++
					item["transition-delay"] = []ComponentValue{*c}
					continue
				}
				return nil, false
			}
			if item["transition-timing-function"] == nil {
				start := p.i
				if _, ok := timingItem(p); ok {
					item["transition-timing-function"] = trimWS(p.v[start:p.i])
					continue
				}
			}
			if item["transition-behavior"] == nil {
				if k, ok := p.keyword("normal", "allow-discrete"); ok {
					item["transition-behavior"] = identCV(k)
					continue
				}
			}
			if item["transition-property"] == nil {
				start := p.i
				if pr, ok := transitionPropertyItem(p); ok {
					if pr == "none" && count > 0 {
						return nil, false
					}
					item["transition-property"] = trimWS(p.v[start:p.i])
					continue
				}
			}
			return nil, false
		}
		if len(item) == 0 {
			return nil, false
		}
		for i, n := range names {
			t := item[n]
			if t == nil {
				t = propByName[n].initialTokens
			}
			lists[i] = append(lists[i], t)
		}
		count++
		if !p.comma() {
			break
		}
	}
	if count > 1 {
		for _, t := range lists[0] {
			if len(t) == 1 && t[0].IsIdent("none") {
				return nil, false
			}
		}
	}
	m := tokMap{}
	for i, n := range names {
		m[pid(n)] = joinLayers(lists[i])
	}
	return m, p.done()
}

func expandAnimation(p *vcur) (tokMap, bool) {
	names := []string{"animation-name", "animation-duration", "animation-timing-function", "animation-delay",
		"animation-iteration-count", "animation-direction", "animation-fill-mode", "animation-play-state"}
	lists := make([][][]ComponentValue, len(names))
	for {
		item := map[string][]ComponentValue{}
		for !p.done() && !isComma(p.peek()) {
			c := p.peek()
			if _, ok := parseTimeCV(c); ok {
				if item["animation-duration"] == nil {
					p.i++
					item["animation-duration"] = []ComponentValue{*c}
					continue
				}
				if item["animation-delay"] == nil {
					p.i++
					item["animation-delay"] = []ComponentValue{*c}
					continue
				}
				return nil, false
			}
			if item["animation-timing-function"] == nil {
				start := p.i
				if _, ok := timingItem(p); ok {
					item["animation-timing-function"] = trimWS(p.v[start:p.i])
					continue
				}
			}
			if item["animation-iteration-count"] == nil {
				start := p.i
				if _, ok := iterationItem(p); ok {
					item["animation-iteration-count"] = trimWS(p.v[start:p.i])
					continue
				}
			}
			matched := false
			for _, n := range []string{"animation-direction", "animation-fill-mode", "animation-play-state"} {
				if item[n] != nil {
					continue
				}
				d := propByName[n]
				start := p.i
				// parse a single keyword (the longhand parsers accept lists)
				if c.Type == IdentToken {
					sub := &vcur{v: []ComponentValue{*c}}
					if _, ok := d.parse(sub); ok && sub.done() {
						p.i++
						item[n] = trimWS(p.v[start:p.i])
						matched = true
						break
					}
				}
			}
			if matched {
				continue
			}
			if item["animation-name"] == nil {
				start := p.i
				if _, ok := animationNameItem(p); ok {
					item["animation-name"] = trimWS(p.v[start:p.i])
					continue
				}
			}
			return nil, false
		}
		if len(item) == 0 {
			return nil, false
		}
		for i, n := range names {
			t := item[n]
			if t == nil {
				t = propByName[n].initialTokens
			}
			lists[i] = append(lists[i], t)
		}
		if !p.comma() {
			break
		}
	}
	m := tokMap{}
	for i, n := range names {
		m[pid(n)] = joinLayers(lists[i])
	}
	return m, p.done()
}

func gridLineTokens(p *vcur) ([]ComponentValue, bool) {
	start := p.i
	p.skipWS()
	start = p.i
	if _, ok := gridLineItem(p); !ok {
		return nil, false
	}
	return trimWS(p.v[start:p.i]), true
}

// gridLineDefault: when the end is omitted it copies a custom-ident start,
// otherwise auto.
func gridLineDefault(t []ComponentValue) []ComponentValue {
	if len(t) == 1 && t[0].Type == IdentToken && !strings.EqualFold(t[0].Value, "auto") {
		return t
	}
	return identCV("auto")
}

func gridLinePair(a, b string) expandFn {
	return func(p *vcur) (tokMap, bool) {
		t1, ok := gridLineTokens(p)
		if !ok {
			return nil, false
		}
		m := tokMap{pid(a): t1, pid(b): gridLineDefault(t1)}
		if p.delim("/") {
			t2, ok := gridLineTokens(p)
			if !ok {
				return nil, false
			}
			m[pid(b)] = t2
		}
		return m, p.done()
	}
}

func expandGridArea(p *vcur) (tokMap, bool) {
	var parts [][]ComponentValue
	for {
		t, ok := gridLineTokens(p)
		if !ok {
			return nil, false
		}
		parts = append(parts, t)
		if !p.delim("/") {
			break
		}
		if len(parts) == 4 {
			return nil, false
		}
	}
	for len(parts) < 4 {
		switch len(parts) {
		case 1:
			parts = append(parts, gridLineDefault(parts[0]))
		case 2:
			parts = append(parts, gridLineDefault(parts[0]))
		case 3:
			parts = append(parts, gridLineDefault(parts[1]))
		}
	}
	return tokMap{pid("grid-row-start"): parts[0], pid("grid-column-start"): parts[1], pid("grid-row-end"): parts[2], pid("grid-column-end"): parts[3]}, p.done()
}

func splitSlash(v []ComponentValue) [][]ComponentValue {
	var out [][]ComponentValue
	start := 0
	for i, c := range v {
		if c.Type == DelimToken && c.Value == "/" {
			out = append(out, trimWS(v[start:i]))
			start = i + 1
		}
	}
	return append(out, trimWS(v[start:]))
}

func expandGridTemplate(p *vcur) (tokMap, bool) {
	rest := p.rest()
	p.i = len(p.v)
	m := tokMap{}
	if len(rest) == 1 && rest[0].IsIdent("none") {
		m[pid("grid-template-rows")] = identCV("none")
		m[pid("grid-template-columns")] = identCV("none")
		m[pid("grid-template-areas")] = identCV("none")
		return m, true
	}
	parts := splitSlash(rest)
	if len(parts) > 2 {
		return nil, false
	}
	hasString := false
	for _, c := range parts[0] {
		if c.Type == StringToken {
			hasString = true
		}
	}
	if !hasString {
		if len(parts) != 2 {
			return nil, false
		}
		if _, ok := propByName["grid-template-rows"].parseValue(parts[0], ""); !ok {
			return nil, false
		}
		if _, ok := propByName["grid-template-columns"].parseValue(parts[1], ""); !ok {
			return nil, false
		}
		m[pid("grid-template-rows")] = parts[0]
		m[pid("grid-template-columns")] = parts[1]
		m[pid("grid-template-areas")] = identCV("none")
		return m, true
	}
	// [ <line-names>? <string> <track-size>? <line-names>? ]+ [ / <explicit-track-list> ]?
	// Row states: 0 before a row, 1 after leading names, 2 after the string,
	// 3 after the size, 4 after trailing names. A size left out is "auto";
	// trailing names follow the size (lab fuzz finding: `"a" "b" []` put the
	// names between the rows, and junk inside [] or as a size was accepted,
	// so serialization was not stable).
	var rows []ComponentValue
	var areas []ComponentValue
	ws := ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}}
	state := 0
	for i := 0; i < len(parts[0]); i++ {
		c := parts[0][i]
		switch {
		case c.Type == WhitespaceToken:
			continue
		case c.Type == StringToken:
			if state == 2 { // previous row had no size
				rows = append(rows, ws, identCV("auto")[0])
			}
			areas = append(areas, c, ws)
			state = 2
		case c.Type == LeftBracketToken:
			for _, x := range c.Children {
				if x.Type == WhitespaceToken {
					continue
				}
				if _, ok := customIdentCV(&x, "span", "auto"); !ok {
					return nil, false
				}
			}
			prev := state
			switch state {
			case 0, 4:
				state = 1
			case 2:
				rows = append(rows, ws, identCV("auto")[0])
				state = 4
			case 3:
				state = 4
			default:
				return nil, false
			}
			// the names after a row and before the next one form one
			// <line-names>; empty ones serialize to nothing
			if len(trimWS(c.Children)) == 0 {
				continue
			}
			if prev == 4 && len(rows) > 0 && rows[len(rows)-1].Type == LeftBracketToken {
				last := rows[len(rows)-1]
				last.Children = append(append(append([]ComponentValue{}, last.Children...), ws), c.Children...)
				rows[len(rows)-1] = last
				continue
			}
			rows = append(rows, ws, c)
		default:
			if state != 2 || (c.Type == FunctionToken && strings.EqualFold(c.Value, "repeat")) || c.IsIdent("none") {
				return nil, false
			}
			rows = append(rows, ws, c)
			state = 3
		}
	}
	switch state {
	case 2:
		rows = append(rows, ws, identCV("auto")[0])
	case 1:
		return nil, false
	}
	if _, ok := propByName["grid-template-rows"].parseValue(trimWS(rows), ""); !ok {
		return nil, false
	}
	if _, ok := propByName["grid-template-areas"].parseValue(trimWS(areas), ""); !ok {
		return nil, false
	}
	m[pid("grid-template-rows")] = trimWS(rows)
	m[pid("grid-template-areas")] = trimWS(areas)
	if len(parts) == 2 {
		// an <explicit-track-list>: not none (nor auto repetition)
		if c := trimWS(parts[1]); len(c) == 1 && c[0].IsIdent("none") {
			return nil, false
		}
		m[pid("grid-template-columns")] = parts[1]
	} else {
		m[pid("grid-template-columns")] = identCV("none")
	}
	return m, true
}

func expandGrid(p *vcur) (tokMap, bool) {
	rest := p.rest()
	save := p.i
	if m, ok := expandGridTemplate(p); ok {
		m[pid("grid-auto-rows")] = identCV("auto")
		m[pid("grid-auto-columns")] = identCV("auto")
		m[pid("grid-auto-flow")] = identCV("row")
		return m, true
	}
	p.i = save
	parts := splitSlash(rest)
	if len(parts) != 2 {
		return nil, false
	}
	p.i = len(p.v)
	isAutoFlow := func(v []ComponentValue) (bool, bool) { // has auto-flow, dense
		af, dense := false, false
		for _, c := range v {
			if c.IsIdent("auto-flow") {
				af = true
			}
			if c.IsIdent("dense") {
				dense = true
			}
		}
		return af, dense
	}
	strip := func(v []ComponentValue) []ComponentValue {
		var out []ComponentValue
		for _, c := range v {
			if c.IsIdent("auto-flow") || c.IsIdent("dense") {
				continue
			}
			out = append(out, c)
		}
		return trimWS(out)
	}
	m := tokMap{pid("grid-template-areas"): identCV("none")}
	af0, d0 := isAutoFlow(parts[0])
	af1, d1 := isAutoFlow(parts[1])
	flow := "row"
	switch {
	case af0 && !af1:
		m[pid("grid-template-rows")] = identCV("none")
		m[pid("grid-template-columns")] = parts[1]
		m[pid("grid-auto-rows")] = strip(parts[0])
		m[pid("grid-auto-columns")] = identCV("auto")
		if d0 {
			flow += " dense"
		}
	case af1 && !af0:
		flow = "column"
		m[pid("grid-template-rows")] = parts[0]
		m[pid("grid-template-columns")] = identCV("none")
		m[pid("grid-auto-columns")] = strip(parts[1])
		m[pid("grid-auto-rows")] = identCV("auto")
		if d1 {
			flow += " dense"
		}
	default:
		return nil, false
	}
	m[pid("grid-auto-flow")] = ParseComponentValues(flow)
	for _, k := range []string{"grid-auto-rows", "grid-auto-columns"} {
		if len(m[pid(k)]) == 0 {
			m[pid(k)] = identCV("auto")
		}
	}
	return m, true
}

// ---------------------------------------------------------------------------
// shorthand serialization

// serializeShorthand reconstructs a shorthand from longhand values (already
// serialized). Returns "" when the longhands cannot be represented.
func serializeShorthand(name string, v map[string]string) string {
	d := propByName[name]
	if d == nil {
		return ""
	}
	// identical CSS-wide keyword on all longhands
	first := ""
	allSame := true
	for i, id := range d.longhands {
		s := v[propTable[id].name]
		if s == "" {
			return ""
		}
		if i == 0 {
			first = s
		} else if s != first {
			allSame = false
		}
	}
	if allSame && isWideKeyword(first) {
		return first
	}
	for _, s := range v {
		if isWideKeyword(s) {
			return ""
		}
	}
	g := func(n string) string { return v[n] }
	min4 := func(t, r, b, l string) string {
		switch {
		case t == r && r == b && b == l:
			return t
		case t == b && r == l:
			return t + " " + r
		case r == l:
			return t + " " + r + " " + b
		}
		return t + " " + r + " " + b + " " + l
	}
	min2 := func(a, b string) string {
		if a == b {
			return a
		}
		return a + " " + b
	}
	joinNonInitial := func(names ...string) string {
		var parts []string
		for _, n := range names {
			s := v[n]
			if s != propByName[n].initial && !(isInitialEquivalent(n, s)) {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			return v[names[0]]
		}
		return strings.Join(parts, " ")
	}
	if s, ok := serializeGapShorthand(name, v, false); ok {
		return s
	}
	if name == "animation-range" {
		return serializeAnimRange(v["animation-range-start"], v["animation-range-end"])
	}
	switch name {
	case "margin", "padding", "inset", "border-width", "border-style", "border-color", "scroll-margin", "scroll-padding":
		ln := d.longhands
		return min4(g(propTable[ln[0]].name), g(propTable[ln[1]].name), g(propTable[ln[2]].name), g(propTable[ln[3]].name))
	case "margin-block", "margin-inline", "padding-block", "padding-inline", "inset-block", "inset-inline",
		"scroll-margin-block", "scroll-margin-inline", "scroll-padding-block", "scroll-padding-inline",
		"overflow", "overscroll-behavior", "gap", "place-items", "place-self", "place-content",
		"border-block-width", "border-inline-width", "border-block-style", "border-inline-style", "border-block-color", "border-inline-color":
		return min2(g(propTable[d.longhands[0]].name), g(propTable[d.longhands[1]].name))
	case "border-top", "border-right", "border-bottom", "border-left", "border-block-start", "border-block-end", "border-inline-start", "border-inline-end":
		ln := d.longhands
		return joinNonInitial(propTable[ln[0]].name, propTable[ln[1]].name, propTable[ln[2]].name)
	case "border", "border-block", "border-inline":
		ss := []string{"top", "right", "bottom", "left"}
		if name == "border-block" {
			ss = []string{"block-start", "block-end"}
		} else if name == "border-inline" {
			ss = []string{"inline-start", "inline-end"}
		}
		var side string
		for i, s := range ss {
			x := joinNonInitial("border-"+s+"-width", "border-"+s+"-style", "border-"+s+"-color")
			if i == 0 {
				side = x
			} else if x != side {
				return ""
			}
		}
		if name == "border" {
			for _, n := range []string{"border-image-source", "border-image-slice", "border-image-width", "border-image-outset", "border-image-repeat"} {
				if v[n] != propByName[n].initial && !isInitialEquivalent(n, v[n]) {
					return ""
				}
			}
		}
		return side
	case "border-radius":
		var h, vv [4]string
		for i, c := range []string{"border-top-left-radius", "border-top-right-radius", "border-bottom-right-radius", "border-bottom-left-radius"} {
			parts := strings.Fields(g(c))
			h[i] = parts[0]
			vv[i] = parts[0]
			if len(parts) > 1 {
				vv[i] = parts[1]
			}
		}
		hs := min4(h[0], h[1], h[2], h[3])
		vs := min4(vv[0], vv[1], vv[2], vv[3])
		if hs == vs {
			return hs
		}
		return hs + " / " + vs
	case "outline":
		return joinNonInitial("outline-color", "outline-style", "outline-width")
	case "text-decoration":
		return joinNonInitial("text-decoration-line", "text-decoration-thickness", "text-decoration-style", "text-decoration-color")
	case "-webkit-text-stroke":
		return joinNonInitial("-webkit-text-stroke-width", "-webkit-text-stroke-color")
	case "text-emphasis":
		return joinNonInitial("text-emphasis-style", "text-emphasis-color")
	case "flex-flow":
		return joinNonInitial("flex-direction", "flex-wrap")
	case "flex":
		return g("flex-grow") + " " + g("flex-shrink") + " " + g("flex-basis")
	case "list-style":
		return joinNonInitial("list-style-position", "list-style-image", "list-style-type")
	case "columns":
		return joinNonInitial("column-width", "column-count")
	case "white-space":
		pairs := map[[2]string]string{{"collapse", "wrap"}: "normal", {"preserve", "nowrap"}: "pre", {"collapse", "nowrap"}: "nowrap",
			{"preserve", "wrap"}: "pre-wrap", {"break-spaces", "wrap"}: "break-spaces", {"preserve-breaks", "wrap"}: "pre-line"}
		if s, ok := pairs[[2]string{g("white-space-collapse"), g("text-wrap-mode")}]; ok {
			return s
		}
		return g("white-space-collapse") + " " + g("text-wrap-mode")
	case "text-wrap":
		return joinNonInitial("text-wrap-mode", "text-wrap-style")
	case "position-try":
		if o := g("position-try-order"); o != "normal" {
			return o + " " + g("position-try-fallbacks")
		}
		return g("position-try-fallbacks")
	case "marker":
		if g("marker-start") == g("marker-mid") && g("marker-mid") == g("marker-end") {
			return g("marker-start")
		}
		return ""
	case "container":
		if g("container-type") == "normal" {
			return g("container-name")
		}
		return g("container-name") + " / " + g("container-type")
	case "grid-row", "grid-column":
		a, b := g(propTable[d.longhands[0]].name), g(propTable[d.longhands[1]].name)
		if gridLineOmittable(a, b) {
			return a
		}
		return a + " / " + b
	case "grid-area":
		rs, cs, re, ce := g("grid-row-start"), g("grid-column-start"), g("grid-row-end"), g("grid-column-end")
		parts := []string{rs, cs, re, ce}
		if gridLineOmittable(cs, ce) {
			parts = parts[:3]
			if gridLineOmittable(rs, re) {
				parts = parts[:2]
				if gridLineOmittable(rs, cs) {
					parts = parts[:1]
				}
			}
		}
		return strings.Join(parts, " / ")
	case "grid-template":
		return serializeGridTemplate(g("grid-template-rows"), g("grid-template-columns"), g("grid-template-areas"))
	case "grid":
		if g("grid-auto-rows") != "auto" || g("grid-auto-columns") != "auto" || g("grid-auto-flow") != "row" {
			if g("grid-template-areas") != "none" {
				return ""
			}
			flow := strings.Fields(g("grid-auto-flow"))
			dense := len(flow) > 1 || (len(flow) == 1 && flow[0] == "dense")
			col := len(flow) > 0 && flow[0] == "column"
			af := "auto-flow"
			if dense {
				af += " dense"
			}
			if col && g("grid-template-columns") == "none" && g("grid-auto-rows") == "auto" {
				s := g("grid-template-rows") + " / " + af
				if g("grid-auto-columns") != "auto" {
					s += " " + g("grid-auto-columns")
				}
				return s
			}
			if !col && g("grid-template-rows") == "none" && g("grid-auto-columns") == "auto" {
				s := af
				if g("grid-auto-rows") != "auto" {
					s += " " + g("grid-auto-rows")
				}
				return s + " / " + g("grid-template-columns")
			}
			return ""
		}
		return serializeGridTemplate(g("grid-template-rows"), g("grid-template-columns"), g("grid-template-areas"))
	case "border-image":
		src, sl, w, o, rep := g("border-image-source"), g("border-image-slice"), g("border-image-width"), g("border-image-outset"), g("border-image-repeat")
		var parts []string
		if src != "none" {
			parts = append(parts, src)
		}
		wInit := isInitialEquivalent("border-image-width", w)
		oInit := isInitialEquivalent("border-image-outset", o)
		if !isInitialEquivalent("border-image-slice", sl) || !wInit || !oInit {
			s := sl
			if !wInit || !oInit {
				s += " / " + w
			}
			if !oInit {
				s += " / " + o
			}
			parts = append(parts, s)
		}
		if rep != "stretch" {
			parts = append(parts, rep)
		}
		if len(parts) == 0 {
			return "none"
		}
		return strings.Join(parts, " ")
	case "page-break-before", "page-break-after", "page-break-inside":
		s := g(propTable[d.longhands[0]].name)
		if s == "page" {
			return "always"
		}
		return s
	case "background-position":
		xs, ys := splitTop(g("background-position-x")), splitTop(g("background-position-y"))
		if len(xs) != len(ys) {
			return ""
		}
		var parts []string
		for i := range xs {
			parts = append(parts, xs[i]+" "+ys[i])
		}
		return strings.Join(parts, ", ")
	case "mask-position":
		xs, ys := splitTop(g("mask-position-x")), splitTop(g("mask-position-y"))
		if len(xs) != len(ys) {
			return ""
		}
		var parts []string
		for i := range xs {
			parts = append(parts, xs[i]+" "+ys[i])
		}
		return strings.Join(parts, ", ")
	case "background":
		return serializeBackground(v)
	case "mask":
		return serializeMask(v) // mask_serialize.go
	case "font":
		return serializeFont(v)
	case "font-variant":
		var parts []string
		for _, n := range []string{"font-variant-ligatures", "font-variant-caps", "font-variant-numeric", "font-variant-east-asian", "font-variant-position"} {
			if g(n) != "normal" {
				parts = append(parts, g(n))
			}
		}
		if len(parts) == 0 {
			return "normal"
		}
		return strings.Join(parts, " ")
	case "transition":
		return serializeComputedLists(v, []string{"transition-property", "transition-duration",
			"transition-timing-function", "transition-delay", "transition-behavior"}, "transition-property", "all")
	case "animation":
		// Chromium lists every component, name last.
		return serializeAllLists(v, []string{"animation-duration", "animation-timing-function", "animation-delay",
			"animation-iteration-count", "animation-direction", "animation-fill-mode", "animation-play-state", "animation-name"})
	}
	if allSame {
		return first
	}
	return ""
}

// isInitialEquivalent treats computed spellings of initial values as initial.
func isInitialEquivalent(name, s string) bool {
	switch name {
	case "border-top-width", "border-right-width", "border-bottom-width", "border-left-width", "outline-width", "column-rule-width":
		return s == "medium" || s == "3px"
	case "text-decoration-color", "border-top-color", "border-right-color", "border-bottom-color", "border-left-color",
		"outline-color", "column-rule-color", "-webkit-text-stroke-color", "text-emphasis-color":
		return s == "currentcolor"
	case "text-decoration-thickness":
		return s == "auto"
	case "-webkit-text-stroke-width":
		return s == "0" || s == "0px"
	case "border-image-slice":
		return s == "100%"
	case "border-image-width":
		return s == "1"
	case "border-image-outset":
		return s == "0" || s == "0px"
	case "column-width", "column-count":
		return s == "auto"
	}
	return false
}

// splitTop splits a list serialization on top-level commas.
func splitTop(s string) []string {
	var out []string
	depth := 0
	start := 0
	inStr := rune(0)
	for i, r := range s {
		switch {
		case inStr != 0:
			if r == inStr {
				inStr = 0
			}
		case r == '"' || r == '\'':
			inStr = r
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

// serializeAllLists serializes a coordinated list shorthand with every
// component of every item.
func serializeAllLists(v map[string]string, names []string) string {
	lists := make([][]string, len(names))
	n := -1
	for i, name := range names {
		lists[i] = splitTop(v[name])
		if n < 0 {
			n = len(lists[i])
		} else if len(lists[i]) != n {
			return ""
		}
	}
	items := make([]string, n)
	for k := range items {
		parts := make([]string, len(names))
		for i := range names {
			parts[i] = lists[i][k]
		}
		items[k] = strings.Join(parts, " ")
	}
	return strings.Join(items, ", ")
}

func serializeBackground(v map[string]string) string {
	names := []string{"background-image", "background-position-x", "background-position-y", "background-size",
		"background-repeat", "background-attachment", "background-origin", "background-clip"}
	lists := make([][]string, len(names))
	n := -1
	for i, name := range names {
		lists[i] = splitTop(v[name])
		if n < 0 {
			n = len(lists[i])
		} else if len(lists[i]) != n {
			return ""
		}
	}
	var layers []string
	for k := 0; k < n; k++ {
		var parts []string
		img, px, py, size, rep, att, org, clip := lists[0][k], lists[1][k], lists[2][k], lists[3][k], lists[4][k], lists[5][k], lists[6][k], lists[7][k]
		if img != "none" {
			parts = append(parts, img)
		}
		if px != "0%" || py != "0%" || size != "auto" {
			parts = append(parts, px+" "+py)
			if size != "auto" && size != "auto auto" {
				parts = append(parts, "/ "+size)
			}
		}
		if rep != "repeat" {
			parts = append(parts, rep)
		}
		if att != "scroll" {
			parts = append(parts, att)
		}
		if org != "padding-box" || clip != "border-box" {
			parts = append(parts, org)
			if clip != org {
				parts = append(parts, clip)
			}
		}
		if k == n-1 {
			if c := v["background-color"]; c != "transparent" && c != "rgba(0, 0, 0, 0)" {
				parts = append(parts, c)
			}
		}
		if len(parts) == 0 {
			parts = []string{"none"}
		}
		layers = append(layers, strings.Join(parts, " "))
	}
	return strings.Join(layers, ", ")
}

func serializeFont(v map[string]string) string {
	for _, n := range []string{"font-variant-numeric", "font-variant-ligatures", "font-variant-east-asian", "font-variant-position", "font-feature-settings", "font-variation-settings"} {
		if v[n] != "normal" {
			return ""
		}
	}
	if v["font-size-adjust"] != "none" || v["font-kerning"] != "auto" || v["font-optical-sizing"] != "auto" {
		return ""
	}
	if c := v["font-variant-caps"]; c != "normal" && c != "small-caps" {
		return ""
	}
	var parts []string
	if v["font-style"] != "normal" {
		parts = append(parts, v["font-style"])
	}
	if v["font-variant-caps"] == "small-caps" {
		parts = append(parts, "small-caps")
	}
	if w := v["font-weight"]; w != "normal" && w != "400" {
		parts = append(parts, w)
	}
	if s := v["font-stretch"]; s != "normal" && s != "100%" {
		kw := map[string]string{"50%": "ultra-condensed", "62.5%": "extra-condensed", "75%": "condensed", "87.5%": "semi-condensed",
			"112.5%": "semi-expanded", "125%": "expanded", "150%": "extra-expanded", "200%": "ultra-expanded"}
		k, ok := kw[s]
		if !ok {
			if _, isKW := stretchKeywords[s]; !isKW {
				return ""
			}
			k = s
		}
		parts = append(parts, k)
	}
	size := v["font-size"]
	if lh := v["line-height"]; lh != "normal" {
		size += " / " + lh
	}
	parts = append(parts, size, v["font-family"])
	return strings.Join(parts, " ")
}

// splitSpaces splits on top-level whitespace (respecting () [] and strings).
func splitSpaces(s string) []string {
	var out []string
	depth := 0
	inStr := rune(0)
	start := -1
	for i, r := range s {
		switch {
		case inStr != 0:
			if r == inStr {
				inStr = 0
			}
		case r == '"' || r == '\'':
			inStr = r
		case r == '(' || r == '[':
			depth++
		case r == ')' || r == ']':
			depth--
		case r == ' ' && depth == 0:
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

func serializeGridTemplate(rows, cols, areas string) string {
	if areas == "none" {
		if rows == "none" && cols == "none" {
			return "none"
		}
		return rows + " / " + cols
	}
	if rows == "none" || strings.Contains(cols, "repeat(auto-") {
		return "" // not representable with the string syntax
	}
	strs := splitSpaces(areas)
	parts := splitSpaces(rows)
	var out []string
	k := 0
	for _, p := range parts {
		if strings.HasPrefix(p, "[") {
			out = append(out, p)
			continue
		}
		if strings.HasPrefix(p, "repeat(") || k >= len(strs) {
			return ""
		}
		out = append(out, strs[k])
		if p != "auto" {
			out = append(out, p)
		}
		k++
	}
	if k != len(strs) {
		return ""
	}
	s := strings.Join(out, " ")
	if cols != "none" {
		s += " / " + cols
	}
	return s
}

// gridLineOmittable reports whether the grid line value v may be left out
// of a grid-row/grid-column/grid-area serialization after from: the
// omitted value is from when that is a <custom-ident>, else auto
// (CSS Grid §8.4).
func gridLineOmittable(from, v string) bool {
	if gridCustomIdent(from) {
		return v == from
	}
	return v == "auto"
}

// gridCustomIdent reports a grid line value that is a lone <custom-ident>.
func gridCustomIdent(v string) bool {
	if v == "" || v == "auto" || v == "span" || strings.ContainsAny(v, " \t") {
		return false
	}
	c := v[0]
	if c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-' && len(v) > 1 && v[1] >= '0' && v[1] <= '9' {
		return false
	}
	return true
}

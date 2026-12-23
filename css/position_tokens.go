package css

// positionAxisTokens splits the tokens of a parsed <bg-position> into its
// horizontal and vertical components as written (keywords kept, as
// Chromium stores background-position-x/y and mask-position-x/y): a
// one-value position is completed with center, keyword pairs and
// keyword-offset pairs are assigned to their axis.
func positionAxisTokens(v []ComponentValue) (x, y []ComponentValue) {
	items := nonWS(v)
	kw := func(i int) string {
		if i < len(items) && items[i].Type == IdentToken {
			return asciiLower(items[i].Value)
		}
		return ""
	}
	isX := func(k string) bool { return k == "left" || k == "right" || k == "x-start" || k == "x-end" }
	isY := func(k string) bool { return k == "top" || k == "bottom" || k == "y-start" || k == "y-end" }
	tok := func(i int) ComponentValue {
		if k := kw(i); k != "" {
			return identTok(k)
		}
		return items[i]
	}
	center := []ComponentValue{identTok("center")}
	switch len(items) {
	case 1:
		if isY(kw(0)) {
			return center, []ComponentValue{tok(0)}
		}
		return []ComponentValue{tok(0)}, center
	case 2:
		if kw(0) != "" && kw(1) != "" && (isY(kw(0)) || isX(kw(1))) {
			return []ComponentValue{tok(1)}, []ComponentValue{tok(0)}
		}
		return []ComponentValue{tok(0)}, []ComponentValue{tok(1)}
	}
	// 3 or 4 values: keyword [offset] groups
	var groups [][]ComponentValue
	for i := 0; i < len(items); i++ {
		g := []ComponentValue{tok(i)}
		if kw(i+1) == "" && i+1 < len(items) {
			g = append(g, wsTok, items[i+1])
			i++
		}
		groups = append(groups, g)
	}
	if len(groups) != 2 {
		return nil, nil
	}
	gk := func(g []ComponentValue) string { return asciiLower(g[0].Value) }
	if isY(gk(groups[0])) || isX(gk(groups[1])) {
		groups[0], groups[1] = groups[1], groups[0]
	}
	return groups[0], groups[1]
}

// canonRepeatTokens writes each <repeat-style> of background-repeat /
// mask-repeat in its shortest form: "repeat no-repeat" is repeat-x,
// "no-repeat repeat" repeat-y, and a doubled keyword is written once.
func canonRepeatTokens(v []ComponentValue) []ComponentValue {
	parts := splitCommas(v)
	out := make([][]ComponentValue, len(parts))
	changed := false
	for i, part := range parts {
		items := nonWS(part)
		out[i] = trimWS(part)
		if len(items) != 2 || items[0].Type != IdentToken || items[1].Type != IdentToken {
			continue
		}
		a, b := asciiLower(items[0].Value), asciiLower(items[1].Value)
		switch {
		case a == "repeat" && b == "no-repeat":
			out[i] = []ComponentValue{identTok("repeat-x")}
		case a == "no-repeat" && b == "repeat":
			out[i] = []ComponentValue{identTok("repeat-y")}
		case a == b:
			out[i] = []ComponentValue{identTok(a)}
		default:
			continue
		}
		changed = true
	}
	if !changed {
		return v
	}
	return joinCVs(out, commaTok, wsTok)
}

// zeroPxShapeFns are the basic shapes whose numeric arguments are all
// lengths.
var zeroPxShapeFns = map[string]bool{"inset": true, "circle": true, "ellipse": true, "polygon": true, "xywh": true, "rect": true}

// zeroLengthsPx writes unitless zeros as 0px where the grammar only takes
// lengths: at top level for shadows (top=true), and inside basic shape
// functions (clip-path, shape-outside), as browsers serialize them.
func zeroLengthsPx(v []ComponentValue, top bool) []ComponentValue {
	out, _ := zeroLengthsPxChanged(v, top)
	return out
}

func zeroLengthsPxChanged(v []ComponentValue, top bool) ([]ComponentValue, bool) {
	var out []ComponentValue
	for i := range v {
		c := v[i]
		switch {
		case top && c.Type == NumberToken && c.Num == 0:
			c = zeroWithUnit(c, "px")
		case c.Type == FunctionToken && zeroPxShapeFns[asciiLower(c.Value)]:
			ch, changed := zeroLengthsPxChanged(c.Children, true)
			if !changed {
				continue
			}
			c.Children = ch
		default:
			continue
		}
		if out == nil {
			out = append([]ComponentValue(nil), v...)
		}
		out[i] = c
	}
	if out == nil {
		return v, false
	}
	return out, true
}

// canonUnderlinePosition writes text-underline-position with the side
// keyword last ("right under" is "under right").
func canonUnderlinePosition(v []ComponentValue) []ComponentValue {
	items := nonWS(v)
	if len(items) == 2 && (items[0].IsIdent("left") || items[0].IsIdent("right")) {
		return []ComponentValue{items[1], wsTok, items[0]}
	}
	return v
}

// canonContentTokens drops the default decimal style from counter() and
// counters() in a specified content value.
func canonContentTokens(v []ComponentValue) []ComponentValue {
	var out []ComponentValue
	for i, c := range v {
		if c.Type != FunctionToken || !(c.IsFunction("counter") || c.IsFunction("counters")) {
			continue
		}
		parts := splitCommas(c.Children)
		min := 1
		if c.IsFunction("counters") {
			min = 2
		}
		if len(parts) != min+1 {
			continue
		}
		last := trimWS(parts[min])
		if len(last) != 1 || !last[0].IsIdent("decimal") {
			continue
		}
		if out == nil {
			out = append([]ComponentValue(nil), v...)
		}
		out[i].Children = joinCVs(parts[:min], commaTok)
	}
	if out == nil {
		return v
	}
	return out
}

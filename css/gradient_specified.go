package css

// Specified-value serialization of gradients (CSSOM, as Chromium does it):
// the prelude components are written in canonical order (shape, size,
// position, then the color interpolation method), defaults are omitted
// (to bottom / 180deg, ellipse, farthest-corner, at center, from 0deg,
// the default interpolation method, shorter hue), positions are written in
// x-then-y order with the implied center, double-position color stops are
// expanded into two stops and a unitless zero position gets its unit.
// Lengths, angles and colors keep their written form.

// maxCanonImageDepth bounds recursion through image-set()/cross-fade()/
// light-dark() wrappers.
const maxCanonImageDepth = 4

// canonImageTokens returns v with every valid unprefixed gradient function
// rewritten in canonical specified form; v itself is not modified.
func canonImageTokens(v []ComponentValue) []ComponentValue {
	out, _ := canonImageTokensDepth(v, 0)
	return out
}

func canonImageTokensDepth(v []ComponentValue, depth int) ([]ComponentValue, bool) {
	var out []ComponentValue // copy on first change
	for i := range v {
		c := &v[i]
		if c.Type != FunctionToken {
			continue
		}
		var nc []ComponentValue
		changed := false
		switch name := asciiLower(c.Value); name {
		case "linear-gradient", "repeating-linear-gradient", "radial-gradient", "repeating-radial-gradient",
			"conic-gradient", "repeating-conic-gradient":
			nc, changed = canonGradient(c)
		case "image-set", "-webkit-image-set", "cross-fade", "light-dark":
			if depth < maxCanonImageDepth {
				nc, changed = canonImageTokensDepth(c.Children, depth+1)
			}
		}
		if !changed {
			continue
		}
		if out == nil {
			out = append([]ComponentValue(nil), v...)
		}
		out[i].Children = nc
	}
	if out == nil {
		return v, false
	}
	return out, true
}

func identTok(s string) ComponentValue {
	return ComponentValue{Token: Token{Type: IdentToken, Value: s}}
}

var (
	wsTok    = ComponentValue{Token: Token{Type: WhitespaceToken, Value: " "}}
	commaTok = ComponentValue{Token: Token{Type: CommaToken}}
)

// zeroWithUnit returns c, or c written with unit u when c is a unitless 0.
func zeroWithUnit(c ComponentValue, u string) ComponentValue {
	if c.Type == NumberToken && c.Num == 0 {
		return ComponentValue{Token: Token{Type: DimensionToken, Num: 0, Unit: u, Repr: "0", IsInt: true}}
	}
	return c
}

// nonWS returns the non-whitespace values of v.
func nonWS(v []ComponentValue) []ComponentValue {
	out := make([]ComponentValue, 0, len(v))
	for _, c := range v {
		if c.Type != WhitespaceToken {
			out = append(out, c)
		}
	}
	return out
}

// canonGradient returns the canonical arguments of gradient function fn,
// or false when fn is not a valid gradient (left as written).
func canonGradient(fn *ComponentValue) ([]ComponentValue, bool) {
	cur := &vcur{v: []ComponentValue{*fn}}
	img, ok := parseImage(cur)
	if !ok || img == nil || !cur.done() || img.kind < 1 || img.kind > 3 {
		return nil, false
	}
	parts := splitCommas(fn.Children)
	if len(parts) == 0 {
		return nil, false
	}
	stopParts := parts
	var pre []ComponentValue
	if first := nonWS(parts[0]); len(first) > 0 {
		if _, isColor := parseColorCV(&first[0]); !isColor {
			stopParts = parts[1:]
			pre = canonGradientPrelude(img, first)
		}
	}
	posUnit := "px"
	if img.kind == 3 {
		posUnit = "deg"
	}
	out := make([]ComponentValue, 0, len(fn.Children)+8)
	out = append(out, pre...)
	for _, part := range stopParts {
		items := nonWS(part)
		var color *ComponentValue
		var pos []ComponentValue
		for i := range items {
			if color == nil && len(items) > 1 {
				if _, ok := parseColorCV(&items[i]); ok {
					color = &items[i]
					continue
				}
			}
			pos = append(pos, zeroWithUnit(items[i], posUnit))
		}
		if color == nil && len(items) == 1 {
			if _, ok := parseColorCV(&items[0]); ok {
				color, pos = &items[0], nil
			}
		}
		emit := func(p *ComponentValue) {
			if len(out) > 0 {
				out = append(out, commaTok)
			}
			if color != nil {
				out = append(out, *color)
				if p != nil {
					out = append(out, wsTok)
				}
			}
			if p != nil {
				out = append(out, *p)
			}
		}
		switch {
		case len(pos) == 0:
			emit(nil)
		case len(pos) == 2 && color != nil:
			emit(&pos[0])
			emit(&pos[1])
		default:
			emit(&pos[0])
		}
	}
	return out, true
}

// canonGradientPrelude writes the first argument of a parsed gradient.
// first holds its non-whitespace tokens (validated by the parser).
func canonGradientPrelude(img *specImage, first []ComponentValue) []ComponentValue {
	var angleTok *ComponentValue
	var sizeToks, posToks []ComponentValue
	toKw := false
	for i := 0; i < len(first); i++ {
		t := &first[i]
		if t.Type != IdentToken {
			if img.kind == 2 {
				sizeToks = append(sizeToks, zeroWithUnit(*t, "px"))
			} else if angleTok == nil {
				angleTok = t
			}
			continue
		}
		switch asciiLower(t.Value) {
		case "in":
			i++ // space
			if i+1 < len(first) && first[i+1].Type == IdentToken {
				switch asciiLower(first[i+1].Value) {
				case "shorter", "longer", "increasing", "decreasing":
					i += 2 // <hue> hue
				}
			}
		case "at":
			j := i + 1
			for j < len(first) && !first[j].IsIdent("in") {
				j++
			}
			posToks = first[i+1 : j]
			i = j - 1
		case "from":
			if i+1 < len(first) {
				angleTok = &first[i+1]
				i++
			}
		case "to":
			toKw = true
		}
	}

	var out []ComponentValue
	add := func(cs ...ComponentValue) {
		for _, c := range cs {
			if len(out) > 0 {
				out = append(out, wsTok)
			}
			out = append(out, c)
		}
	}
	isPlainDim := func(t *ComponentValue) bool { return t.Type == DimensionToken || t.Type == NumberToken }
	switch img.kind {
	case 1:
		switch {
		case toKw && img.toCorner:
			x, y := "left", "top"
			if img.cx > 0 {
				x = "right"
			}
			if img.cy > 0 {
				y = "bottom"
			}
			add(identTok("to"), identTok(x), identTok(y))
		case toKw:
			switch img.angle {
			case 0:
				add(identTok("to"), identTok("top"))
			case 90:
				add(identTok("to"), identTok("right"))
			case 270:
				add(identTok("to"), identTok("left"))
			}
		case angleTok != nil && !(isPlainDim(angleTok) && img.angle == 180):
			add(zeroWithUnit(*angleTok, "deg"))
		}
	case 2:
		if img.shape == RadialCircle && img.extent != ExtentExplicit {
			add(identTok("circle"))
		}
		if img.extent == ExtentExplicit {
			add(sizeToks...)
		} else if img.extent != ExtentFarthestCorner {
			add(identTok(extentNames[img.extent]))
		}
	case 3:
		if angleTok != nil && !(isPlainDim(angleTok) && img.from == 0) {
			add(identTok("from"), zeroWithUnit(*angleTok, "deg"))
		}
	}
	if img.kind != 1 && len(posToks) > 0 {
		if p := canonPositionTokens(posToks); p != nil {
			add(identTok("at"))
			add(p...)
		}
	}
	if img.space != "" && !specGradientDefaultSpace(img) {
		add(identTok("in"), identTok(img.space))
		if img.hue != "" {
			add(identTok(img.hue), identTok("hue"))
		}
	}
	return out
}

// specGradientDefaultSpace reports whether img's interpolation method is
// the default one for its specified colors: srgb when every color is
// legacy, else oklab. Only literal colors in a CSS Color 4 space (lab(),
// color(), ...) count as non-legacy at specified-value time.
func specGradientDefaultSpace(img *specImage) bool {
	if img.hue != "" || (img.space != "srgb" && img.space != "oklab") {
		return false
	}
	legacy := true
	for _, s := range img.stops {
		if !s.hint && s.color != nil && s.color.kind == scLiteral && !s.color.v.leg {
			legacy = false
			break
		}
	}
	return (img.space == "srgb") == legacy
}

// canonPositionTokens writes a 1, 2 or 4 value <position> in canonical
// specified form: horizontal component first, a one-value position
// completed with center. It returns the components (to be joined with
// spaces), or nil for the center position.
func canonPositionTokens(toks []ComponentValue) []ComponentValue {
	items := nonWS(toks)
	kw := func(i int) string {
		if items[i].Type == IdentToken {
			return asciiLower(items[i].Value)
		}
		return ""
	}
	isX := func(k string) bool { return k == "left" || k == "right" }
	isY := func(k string) bool { return k == "top" || k == "bottom" }
	centerish := func(i int) bool {
		return kw(i) == "center" || (items[i].Type == PercentageToken && items[i].Num == 50)
	}
	item := func(i int) ComponentValue {
		if k := kw(i); k != "" {
			return identTok(k)
		}
		return zeroWithUnit(items[i], "px")
	}
	switch len(items) {
	case 1:
		if centerish(0) {
			return nil
		}
		if isY(kw(0)) {
			return []ComponentValue{identTok("center"), item(0)}
		}
		return []ComponentValue{item(0), identTok("center")}
	case 2:
		if centerish(0) && centerish(1) {
			return nil
		}
		a, b := 0, 1
		if kw(0) != "" && kw(1) != "" && (isY(kw(0)) || isX(kw(1))) {
			a, b = 1, 0
		}
		return []ComponentValue{item(a), item(b)}
	case 4:
		a, b := 0, 2
		if isY(kw(0)) {
			a, b = 2, 0
		}
		return []ComponentValue{item(a), item(a + 1), item(b), item(b + 1)}
	}
	out := make([]ComponentValue, len(items))
	for i := range items {
		out[i] = item(i)
	}
	return out
}

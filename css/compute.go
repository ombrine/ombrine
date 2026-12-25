package css

import (
	"math"
	"strings"
)

// computeCtx carries what computing a value needs.
type computeCtx struct {
	cs      *ComputedStyle
	parent  *ComputedStyle // initial style for the root
	lc      lengthCtx
	env     *MediaEnv
	dark    bool
	baseURL string
	isRoot  bool
	el      Element // the element being styled (originating element for pseudos); may be nil
	fu      fontUnits
}

func (cx *computeCtx) length(l Length) Length {
	if l.Unit == UnitFitContent && l.Calc != nil && l.Calc.Op != CalcSize {
		a := cx.lc.absolutize(Length{Unit: UnitCalc, Calc: l.Calc})
		return Length{Unit: UnitFitContent, Calc: lengthToCalc(a)}
	}
	return cx.lc.absolutize(l)
}

// px resolves a length that cannot contain percentages to px.
func (cx *computeCtx) px(l Length) float64 {
	a := cx.lc.absolutize(l)
	return a.ResolvePx(0)
}

func (cx *computeCtx) color(sc *specColor) Color {
	if sc == nil {
		return Transparent
	}
	if sc.kind == scCurrent {
		c := cx.cs.Color
		c.Current = true
		return c
	}
	c := sc.resolveCtx(cx.cs.Color, cx.dark, &cx.lc)
	if sc.kind != scLiteral && sc.dependsOnCurrent(0) {
		c.ext.dep = internColorDep(sc, cx.dark)
	}
	return c
}

func (cx *computeCtx) resolveURL(u string) string {
	if cx.baseURL == "" || u == "" {
		return u
	}
	return ResolveURL(cx.baseURL, u)
}

// finalizeColors resolves currentcolor-derived colors against the
// element's computed color.
func finalizeColors(cs *ComputedStyle) {
	c := cs.Color
	c.Current = false
	fix := func(x *Color) {
		if x.Current {
			*x = c
			x.Current = true
		} else if x.ext.dep != 0 {
			*x = resolveColorDep(*x, c)
		}
	}
	fix(&cs.BorderTopColor)
	fix(&cs.BorderRightColor)
	fix(&cs.BorderBottomColor)
	fix(&cs.BorderLeftColor)
	fix(&cs.OutlineColor)
	fix(&cs.TextDecorationColor)
	fix(&cs.ColumnRuleColor)
	if bc := cs.BackgroundColor; bc.Current || bc.ext.dep != 0 {
		cs.ownReset(resBackground) // never write the shared initial group
		fix(&cs.BackgroundColor)
	}
	fix(&cs.CaretColor.Color)
	fix(&cs.AccentColor.Color)
	fix(&cs.WebkitTextFillColor)
	fix(&cs.WebkitTextStrokeColor)
	fix(&cs.TextEmphasisColor)
	if r := cs.RareResetStyle; r != nil && (r.StopColor.Current || r.StopColor.ext.dep != 0 ||
		r.FloodColor.Current || r.FloodColor.ext.dep != 0 || r.LightingColor.Current || r.LightingColor.ext.dep != 0) {
		cs.ownRare() // never write the shared initial group
		fix(&cs.StopColor)
		fix(&cs.FloodColor)
		fix(&cs.LightingColor)
	}
	fix(&cs.Fill.Color)
	fix(&cs.Stroke.Color)
	fixShadows := func(s []Shadow) []Shadow {
		need := false
		for i := range s {
			if x := s[i].Color; x.Current {
				x.Current = false
				if x == c {
					continue
				}
				need = true
			} else if x.ext.dep != 0 {
				need = true
			}
		}
		if !need {
			return s
		}
		out := make([]Shadow, len(s))
		copy(out, s)
		for i := range out {
			fix(&out[i].Color)
		}
		return out
	}
	cs.TextShadow = fixShadows(cs.TextShadow)
	if bs := fixShadows(cs.BoxShadow); len(bs) > 0 && &bs[0] != &cs.BoxShadow[0] {
		cs.ownRare() // never write the shared initial group
		cs.BoxShadow = bs
	}
}

// ---------------------------------------------------------------------------
// generic parse helpers

var lengthKeywordUnits = map[string]Unit{
	"auto": UnitAuto, "none": UnitNone, "normal": UnitNormal,
	"min-content": UnitMinContent, "max-content": UnitMaxContent, "fit-content": UnitFitContent,
	"content": UnitContent, "stretch": UnitStretch,
	"-webkit-fill-available": UnitStretch, "-moz-available": UnitStretch,
	"-webkit-min-content": UnitMinContent, "-moz-min-content": UnitMinContent,
	"-webkit-max-content": UnitMaxContent, "-moz-max-content": UnitMaxContent,
	"-webkit-fit-content": UnitFitContent, "-moz-fit-content": UnitFitContent,
}

// lengthItem parses a length with the given flags and allowed keywords.
func lengthItem(p *vcur, f numFlags, kws []string) (Length, bool) {
	c := p.peek()
	if c == nil {
		return Length{}, false
	}
	if c.Type == IdentToken {
		k := asciiLower(c.Value)
		for _, a := range kws {
			if k == a {
				p.i++
				return Length{Unit: lengthKeywordUnits[k]}, true
			}
		}
		return Length{}, false
	}
	l, ok := parseLengthCV(c, f)
	if ok {
		p.i++
	}
	return l, ok
}

func lengthP(f numFlags, kws ...string) parseFn {
	return func(p *vcur) (any, bool) {
		l, ok := lengthItem(p, f, kws)
		if !ok {
			return nil, false
		}
		return l, true
	}
}

var sizeKeywords = []string{"auto", "min-content", "max-content", "fit-content", "stretch",
	"-webkit-fill-available", "-moz-available", "-webkit-min-content", "-moz-min-content",
	"-webkit-max-content", "-moz-max-content", "-webkit-fit-content", "-moz-fit-content"}

func sizeP(noneInsteadOfAuto bool) parseFn { return sizePF(noneInsteadOfAuto, 0) }

// sizePF is sizeP with extra length flags (fAnchorSize for the sizing
// properties).
func sizePF(noneInsteadOfAuto bool, extra numFlags) parseFn {
	kws := sizeKeywords
	if noneInsteadOfAuto {
		kws = append([]string{"none"}, sizeKeywords[1:]...)
	}
	return func(p *vcur) (any, bool) {
		c := p.peek()
		if c != nil && c.IsFunction("fit-content") {
			a := trimWS(c.Children)
			if len(a) != 1 {
				return nil, false
			}
			l, ok := parseLengthCV(&a[0], fPct)
			if !ok {
				return nil, false
			}
			p.i++
			return Length{Unit: UnitFitContent, Calc: lengthToCalc(l)}, true
		}
		if c != nil && c.IsFunction("calc-size") {
			l, ok := parseCalcSizeLength(c, kws)
			if ok {
				p.i++
			}
			return l, ok
		}
		l, ok := lengthItem(p, fPct|extra, kws)
		if !ok {
			return nil, false
		}
		return l, true
	}
}

func computeLength(cx *computeCtx, v any) any { return cx.length(v.(Length)) }

func computePx(cx *computeCtx, v any) any { return cx.px(v.(Length)) }

func enumItem[T ~uint8](names []string, aliases map[string]string, exclude ...string) func(p *vcur) (T, bool) {
	idx := make(map[string]T, len(names))
	for i, n := range names {
		idx[strings.ToLower(n)] = T(i)
	}
	for _, e := range exclude {
		delete(idx, e)
	}
	return func(p *vcur) (T, bool) {
		c := p.peek()
		if c == nil || c.Type != IdentToken {
			return 0, false
		}
		id := asciiLower(c.Value)
		if a, ok := aliases[id]; ok {
			id = a
		}
		v, ok := idx[id]
		if !ok {
			return 0, false
		}
		p.i++
		return v, true
	}
}

func enumP[T ~uint8](names []string, aliases map[string]string, exclude ...string) parseFn {
	item := enumItem[T](names, aliases, exclude...)
	return func(p *vcur) (any, bool) {
		v, ok := item(p)
		if !ok {
			return nil, false
		}
		return v, true
	}
}

const maxCSSListItems = 512

func listP[T any](item func(p *vcur) (T, bool)) parseFn {
	return listPCap(maxCSSListItems, item)
}

func listPCap[T any](capN int, item func(p *vcur) (T, bool)) parseFn {
	return func(p *vcur) (any, bool) {
		var out []T
		for {
			if len(out) >= capN {
				return nil, false
			}
			v, ok := item(p)
			if !ok {
				return nil, false
			}
			out = append(out, v)
			if !p.comma() {
				break
			}
		}
		return out, true
	}
}

func colorP(p *vcur) (any, bool) {
	sc, ok := parseColorCV(p.peek())
	if !ok {
		return nil, false
	}
	p.i++
	return sc, true
}

func computeColor(cx *computeCtx, v any) any { return cx.color(v.(*specColor)) }

func numberItem(p *vcur, min float64) (float64, bool) {
	v, ok := parseNumberCV(p.peek())
	if !ok || v < min {
		return 0, false
	}
	p.i++
	return v, true
}

func numberP(min float64) parseFn {
	return func(p *vcur) (any, bool) {
		v, ok := numberItem(p, min)
		if !ok {
			return nil, false
		}
		return v, true
	}
}

// alphaP parses <number> | <percentage>, clamped to [0,1] (opacity-like).
func alphaP(p *vcur) (any, bool) {
	v, ok := parseNumberOrPercentCV(p.peek())
	if !ok {
		return nil, false
	}
	p.i++
	return clamp01(v), true
}

func intP(min int) parseFn {
	return func(p *vcur) (any, bool) {
		c := p.peek()
		v, ok := parseIntegerCV(c)
		if ok && v < min && c.Type == FunctionToken {
			v = min // math functions clamp to the range at computed-value time
		}
		if !ok || v < min {
			return nil, false
		}
		p.i++
		return v, true
	}
}

func urlItem(p *vcur) (string, bool) {
	c := p.peek()
	if c == nil {
		return "", false
	}
	if c.Type == URLToken {
		p.i++
		return p.resolve(c.Value), true
	}
	if c.IsFunction("url") || c.IsFunction("src") {
		a := trimWS(c.Children)
		if len(a) >= 1 && a[0].Type == StringToken {
			p.i++
			return p.resolve(a[0].Value), true
		}
	}
	return "", false
}

// borderWidthItem parses thin | medium | thick | <length [0,∞]>.
func borderWidthItem(p *vcur) (Length, bool) {
	if k, ok := p.keyword("thin", "medium", "thick"); ok {
		return Px(map[string]float64{"thin": 1, "medium": 3, "thick": 5}[k]), true
	}
	c := p.peek()
	l, ok := parseLengthCV(c, 0)
	if !ok {
		return Length{}, false
	}
	p.i++
	return l, true
}

func borderWidthP(p *vcur) (any, bool) {
	l, ok := borderWidthItem(p)
	if !ok {
		return nil, false
	}
	return l, true
}

// computeBorderWidth snaps widths to device pixels like browsers do.
func computeBorderWidth(cx *computeCtx, v any) any {
	w := cx.px(v.(Length))
	return snapBorderWidth(w, cx.env)
}

func snapBorderWidth(w float64, env *MediaEnv) float64 {
	if w <= 0 {
		return 0
	}
	dpr := 1.0
	if env != nil {
		dpr = env.dpr()
	}
	d := math.Floor(w*dpr) / dpr
	if d < 1/dpr {
		d = 1 / dpr
	}
	return d
}

package css

import (
	"math"
	"strings"
)

// ---------------------------------------------------------------------------
// display

var displayLegacy = map[string]Display{
	"block": DisplayBlock, "flow": DisplayBlock, "inline": DisplayInline, "inline-block": DisplayInlineBlock,
	"none": DisplayNone, "contents": DisplayContents, "flow-root": {Outer: DisplayOuterBlock, Inner: DisplayInnerFlowRoot},
	"flex": DisplayFlex, "inline-flex": {Outer: DisplayOuterInline, Inner: DisplayInnerFlex},
	"grid": DisplayGrid, "inline-grid": {Outer: DisplayOuterInline, Inner: DisplayInnerGrid},
	"table": DisplayTable, "inline-table": {Outer: DisplayOuterInline, Inner: DisplayInnerTable},
	"list-item": DisplayListItem, "run-in": {Outer: DisplayOuterRunIn},
	"ruby":                {Outer: DisplayOuterInline, Inner: DisplayInnerRuby},
	"math":                {Outer: DisplayOuterInline, Inner: DisplayInnerMath},
	"table-row-group":     {Outer: DisplayOuterInternal, Inner: DisplayTableRowGroup},
	"table-header-group":  {Outer: DisplayOuterInternal, Inner: DisplayTableHeaderGroup},
	"table-footer-group":  {Outer: DisplayOuterInternal, Inner: DisplayTableFooterGroup},
	"table-row":           {Outer: DisplayOuterInternal, Inner: DisplayTableRow},
	"table-cell":          {Outer: DisplayOuterInternal, Inner: DisplayTableCell},
	"table-column-group":  {Outer: DisplayOuterInternal, Inner: DisplayTableColumnGroup},
	"table-column":        {Outer: DisplayOuterInternal, Inner: DisplayTableColumn},
	"table-caption":       {Outer: DisplayOuterInternal, Inner: DisplayTableCaption},
	"ruby-base":           {Outer: DisplayOuterInternal, Inner: DisplayRubyBase},
	"ruby-text":           {Outer: DisplayOuterInternal, Inner: DisplayRubyText},
	"ruby-base-container": {Outer: DisplayOuterInternal, Inner: DisplayRubyBaseContainer},
	"ruby-text-container": {Outer: DisplayOuterInternal, Inner: DisplayRubyTextContainer},
	"-webkit-box":         {Outer: DisplayOuterBlock, Inner: DisplayInnerWebkitBox},
	"-webkit-inline-box":  {Outer: DisplayOuterInline, Inner: DisplayInnerWebkitBox},
	"-webkit-flex":        DisplayFlex, "-webkit-inline-flex": {Outer: DisplayOuterInline, Inner: DisplayInnerFlex},
}

func displayP(p *vcur) (any, bool) {
	first, ok := p.ident()
	if !ok {
		return nil, false
	}
	if p.done() {
		d, ok := displayLegacy[first]
		if !ok {
			return nil, false
		}
		return d, true
	}
	// multi-keyword: <display-outside> || <display-inside> [|| list-item]
	words := []string{first}
	for !p.done() {
		w, ok := p.ident()
		if !ok || len(words) >= 3 {
			return nil, false
		}
		words = append(words, w)
	}
	var d Display
	outer, inner, li := "", "", false
	for _, w := range words {
		switch w {
		case "block", "inline", "run-in":
			if outer != "" {
				return nil, false
			}
			outer = w
		case "flow", "flow-root", "table", "flex", "grid", "ruby", "math":
			if inner != "" {
				return nil, false
			}
			inner = w
		case "list-item":
			if li {
				return nil, false
			}
			li = true
		default:
			return nil, false
		}
	}
	switch outer {
	case "inline":
		d.Outer = DisplayOuterInline
	case "run-in":
		d.Outer = DisplayOuterRunIn
	default:
		d.Outer = DisplayOuterBlock
		if outer == "" && inner == "ruby" {
			d.Outer = DisplayOuterInline
		}
	}
	switch inner {
	case "flow-root":
		d.Inner = DisplayInnerFlowRoot
	case "table":
		d.Inner = DisplayInnerTable
	case "flex":
		d.Inner = DisplayInnerFlex
	case "grid":
		d.Inner = DisplayInnerGrid
	case "ruby":
		d.Inner = DisplayInnerRuby
	case "math":
		d.Inner = DisplayInnerMath
	}
	if li {
		if inner != "" && inner != "flow" && inner != "flow-root" {
			return nil, false
		}
		d.ListItem = true
	}
	return d, true
}

// ---------------------------------------------------------------------------
// fonts

var genericFamilies = map[string]bool{
	"serif": true, "sans-serif": true, "monospace": true, "cursive": true, "fantasy": true,
	"system-ui": true, "ui-serif": true, "ui-sans-serif": true, "ui-monospace": true,
	"ui-rounded": true, "math": true, "emoji": true, "fangsong": true,
	"-apple-system": true, "-webkit-body": true,
}

func fontFamilyItem(p *vcur) (string, bool) {
	c := p.peek()
	if c == nil {
		return "", false
	}
	if c.Type == StringToken {
		p.i++
		return c.Value, true
	}
	var words []string
	for {
		c := p.peek()
		if c == nil || c.Type != IdentToken {
			break
		}
		if len(words) == 0 && isWideKeyword(c.Value) {
			return "", false
		}
		words = append(words, c.Value)
		p.i++
	}
	if len(words) == 0 {
		return "", false
	}
	if len(words) == 1 {
		l := asciiLower(words[0])
		if genericFamilies[l] {
			return l, true
		}
	}
	return strings.Join(words, " "), true
}

func fontFamilyP(p *vcur) (any, bool) {
	return listP(fontFamilyItem)(p)
}

var fontSizeKeywords = []string{"xx-small", "x-small", "small", "medium", "large", "x-large", "xx-large", "xxx-large"}
var fontSizeTable = []float64{9, 10, 13, 16, 18, 24, 32, 48}

// monospace keyword sizes (16px default monospace = 13px)
var fontSizeTableMono = []float64{9, 9, 10, 13, 16, 20, 26, 39}

type fontSizeSpec struct {
	kw   int // 1-based keyword index
	rel  int // +1 larger, -1 smaller
	l    Length
	math bool
}

func fontSizeP(p *vcur) (any, bool) {
	if id, ok := p.keyword(append(fontSizeKeywords, "larger", "smaller", "math", "-webkit-xxx-large")...); ok {
		switch id {
		case "larger":
			return fontSizeSpec{rel: 1}, true
		case "smaller":
			return fontSizeSpec{rel: -1}, true
		case "math":
			return fontSizeSpec{math: true}, true
		case "-webkit-xxx-large":
			return fontSizeSpec{kw: 8}, true
		}
		for i, k := range fontSizeKeywords {
			if k == id {
				return fontSizeSpec{kw: i + 1}, true
			}
		}
	}
	l, ok := parseLengthCV(p.peek(), fPct)
	if !ok {
		return nil, false
	}
	p.i++
	return fontSizeSpec{l: l}, true
}

func isMonospaceOnly(f []string) bool { return len(f) == 1 && f[0] == "monospace" }

func keywordFontSize(kw int, mono bool) float64 {
	if kw < 1 || kw > len(fontSizeTable) {
		return 16
	}
	if mono {
		return fontSizeTableMono[kw-1]
	}
	return fontSizeTable[kw-1]
}

func computeFontSize(cx *computeCtx, v any) any {
	s := v.(fontSizeSpec)
	ps := cx.parent.FontSize
	if ps <= 0 {
		ps = 16
	}
	cs := cx.cs
	mono := isMonospaceOnly(cs.FontFamily)
	pkw, pf := cx.parent.fontSizeKW, cx.parent.fontSizeFactor
	if pf == 0 {
		pf = 1
	}
	if cx.isRoot {
		pkw, pf = 4, 1 // initial font-size is the keyword medium
	}
	setKW := func(kw int8, f float64) {
		cs.fontSizeKW, cs.fontSizeFactor = kw, f
	}
	switch {
	case s.kw > 0:
		setKW(int8(s.kw), 1)
		return keywordFontSize(s.kw, mono)
	case s.rel != 0:
		k := 1.2
		if s.rel < 0 {
			k = 1 / 1.2
		}
		if pkw > 0 {
			setKW(pkw, pf*k)
			return keywordFontSize(int(pkw), mono) * pf * k
		}
		setKW(0, 1)
		return ps * k
	case s.math:
		setKW(pkw, pf)
		return ps
	}
	l := s.l
	switch l.Unit {
	case UnitEm, UnitPercent:
		k := l.Value
		if l.Unit == UnitPercent {
			k /= 100
		}
		if k < 0 {
			k = 0
		}
		if pkw > 0 {
			setKW(pkw, pf*k)
			return keywordFontSize(int(pkw), mono) * pf * k
		}
		setKW(0, 1)
		return ps * k
	}
	setKW(0, 1)
	// font-relative units refer to the parent's font
	lc := cx.lc
	lc.fontSize = ps
	lc.lineHeight = cx.parent.LineHeight.Px(ps)
	a := lc.absolutize(l)
	r := a.Resolve(ps, ps, lc.rootFontSize, Viewport{lc.vw, lc.vh})
	if r < 0 {
		r = 0
	}
	return r
}

type fontWeightSpec struct {
	v   float64
	rel int // +1 bolder, -1 lighter
}

func fontWeightItem(p *vcur) (fontWeightSpec, bool) {
	if k, ok := p.keyword("normal", "bold", "bolder", "lighter"); ok {
		switch k {
		case "normal":
			return fontWeightSpec{v: 400}, true
		case "bold":
			return fontWeightSpec{v: 700}, true
		case "bolder":
			return fontWeightSpec{rel: 1}, true
		default:
			return fontWeightSpec{rel: -1}, true
		}
	}
	v, ok := parseNumberCV(p.peek())
	if !ok || v < 1 || v > 1000 {
		return fontWeightSpec{}, false
	}
	p.i++
	return fontWeightSpec{v: v}, true
}

func fontWeightP(p *vcur) (any, bool) {
	s, ok := fontWeightItem(p)
	if !ok {
		return nil, false
	}
	return s, true
}

func computeFontWeight(cx *computeCtx, v any) any {
	s := v.(fontWeightSpec)
	pw := cx.parent.FontWeight
	if pw == 0 {
		pw = 400
	}
	switch s.rel {
	case 1:
		switch {
		case pw < 350:
			return 400.0
		case pw < 550:
			return 700.0
		case pw < 900:
			return 900.0
		}
		return pw
	case -1:
		switch {
		case pw < 100:
			return pw
		case pw < 550:
			return 100.0
		case pw < 750:
			return 400.0
		}
		return 700.0
	}
	return s.v
}

func fontStyleItem(p *vcur) (FontStyle, bool) {
	k, ok := p.keyword("normal", "italic", "oblique")
	if !ok {
		return FontStyle{}, false
	}
	switch k {
	case "normal":
		return FontStyle{Kind: FontStyleKindNormal}, true
	case "italic":
		return FontStyle{Kind: FontStyleKindItalic}, true
	}
	fs := FontStyle{Kind: FontStyleKindOblique, Angle: 14}
	if a, ok := parseAngleCV(p.peek(), false); ok {
		if a < -90 || a > 90 {
			return FontStyle{}, false
		}
		p.i++
		fs.Angle = a
	}
	return fs, true
}

func fontStyleP(p *vcur) (any, bool) {
	fs, ok := fontStyleItem(p)
	if !ok {
		return nil, false
	}
	return fs, true
}

var stretchKeywords = map[string]float64{
	"normal": 100, "ultra-condensed": 50, "extra-condensed": 62.5, "condensed": 75,
	"semi-condensed": 87.5, "semi-expanded": 112.5, "expanded": 125,
	"extra-expanded": 150, "ultra-expanded": 200,
}

func fontStretchItem(p *vcur, keywordsOnly bool) (float64, bool) {
	c := p.peek()
	if c == nil {
		return 0, false
	}
	if c.Type == IdentToken {
		v, ok := stretchKeywords[asciiLower(c.Value)]
		if ok {
			p.i++
		}
		return v, ok
	}
	if keywordsOnly {
		return 0, false
	}
	if c.Type == PercentageToken && c.Num >= 0 {
		p.i++
		return c.Num, true
	}
	return 0, false
}

func fontStretchP(p *vcur) (any, bool) {
	v, ok := fontStretchItem(p, false)
	if !ok {
		return nil, false
	}
	return v, true
}

func fontFeatureP(variation bool) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("normal"); ok {
			return []FontFeature(nil), true
		}
		return listP(func(p *vcur) (FontFeature, bool) {
			c := p.peek()
			if c == nil || c.Type != StringToken || len(c.Value) != 4 {
				return FontFeature{}, false
			}
			p.i++
			f := FontFeature{Tag: c.Value, Value: 1}
			if variation {
				v, ok := parseNumberCV(p.peek())
				if !ok {
					return f, false
				}
				p.i++
				f.Value = v
				return f, true
			}
			if k, ok := p.keyword("on", "off"); ok {
				if k == "off" {
					f.Value = 0
				}
				return f, true
			}
			if v, ok := parseIntegerCV(p.peek()); ok && v >= 0 {
				p.i++
				f.Value = float64(v)
			}
			return f, true
		})(p)
	}
}

// keywordSetP parses "normal" (or none) or a set of keywords from the given
// groups (at most one per group), returning them joined by spaces.
func keywordSetP(allowNone bool, groups ...[]string) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("normal"); ok {
			return "normal", true
		}
		if allowNone {
			if _, ok := p.keyword("none"); ok {
				return "none", true
			}
		}
		used := make([]bool, len(groups))
		var words []string
		for !p.done() {
			c := p.peek()
			if c.Type != IdentToken {
				break
			}
			k := asciiLower(c.Value)
			found := false
			for gi, g := range groups {
				for _, w := range g {
					if w == k {
						if used[gi] {
							return nil, false
						}
						used[gi] = true
						found = true
					}
				}
			}
			if !found {
				break
			}
			p.i++
			words = append(words, k)
		}
		if len(words) == 0 {
			return nil, false
		}
		return strings.Join(words, " "), true
	}
}

var (
	numericGroups = [][]string{{"lining-nums", "oldstyle-nums"}, {"proportional-nums", "tabular-nums"},
		{"diagonal-fractions", "stacked-fractions"}, {"ordinal"}, {"slashed-zero"}}
	ligatureGroups = [][]string{{"common-ligatures", "no-common-ligatures"}, {"discretionary-ligatures", "no-discretionary-ligatures"},
		{"historical-ligatures", "no-historical-ligatures"}, {"contextual", "no-contextual"}}
	eastAsianGroups = [][]string{{"jis78", "jis83", "jis90", "jis04", "simplified", "traditional"},
		{"full-width", "proportional-width"}, {"ruby"}}
)

type lineHeightSpec struct {
	kind LineHeightKind
	num  float64
	l    Length
}

func lineHeightP(p *vcur) (any, bool) {
	if _, ok := p.keyword("normal"); ok {
		return lineHeightSpec{kind: LineHeightNormal}, true
	}
	c := p.peek()
	if v, ok := parseNumberCV(c); ok {
		if v < 0 {
			return nil, false
		}
		p.i++
		return lineHeightSpec{kind: LineHeightNumber, num: v}, true
	}
	l, ok := parseLengthCV(c, fPct)
	if !ok {
		return nil, false
	}
	p.i++
	return lineHeightSpec{kind: LineHeightLength, l: l}, true
}

func computeLineHeight(cx *computeCtx, v any) any {
	s := v.(lineHeightSpec)
	switch s.kind {
	case LineHeightNumber:
		return LineHeight{Kind: LineHeightNumber, Value: s.num}
	case LineHeightLength:
		lc := cx.lc
		lc.lineHeight = cx.parent.LineHeight.Px(cx.parent.FontSize)
		a := lc.absolutize(s.l)
		px := a.Resolve(cx.cs.FontSize, cx.cs.FontSize, lc.rootFontSize, Viewport{lc.vw, lc.vh})
		if px < 0 {
			px = 0
		}
		return LineHeight{Kind: LineHeightLength, Value: px}
	}
	return LineHeight{Kind: LineHeightNormal}
}

// ---------------------------------------------------------------------------
// text

type textIndentSpec struct {
	l                 Length
	hanging, eachLine bool
}

func textIndentP(p *vcur) (any, bool) {
	var s textIndentSpec
	got := false
	for !p.done() {
		if k, ok := p.keyword("hanging", "each-line"); ok {
			if k == "hanging" {
				if s.hanging {
					return nil, false
				}
				s.hanging = true
			} else {
				if s.eachLine {
					return nil, false
				}
				s.eachLine = true
			}
			continue
		}
		if got {
			return nil, false
		}
		l, ok := parseLengthCV(p.peek(), fNeg|fPct)
		if !ok {
			return nil, false
		}
		p.i++
		s.l = l
		got = true
	}
	if !got {
		return nil, false
	}
	return s, true
}

func computeTextIndent(cx *computeCtx, v any) any {
	s := v.(textIndentSpec)
	return TextIndent{Length: cx.length(s.l), Hanging: s.hanging, EachLine: s.eachLine}
}

type specShadow struct {
	l     [4]Length
	n     int
	color *specColor
	inset bool
}

func shadowItem(p *vcur, allowInset, allowSpread bool) (specShadow, bool) {
	var s specShadow
	gotLengths := false
	for !p.done() {
		c := p.peek()
		if c.Type == CommaToken {
			break
		}
		if allowInset && !s.inset {
			if _, ok := p.keyword("inset"); ok {
				s.inset = true
				continue
			}
		}
		if s.color == nil {
			if sc, ok := parseColorCV(c); ok {
				p.i++
				s.color = sc
				continue
			}
		}
		if !gotLengths {
			max := 3
			if allowSpread {
				max = 4
			}
			for s.n < max {
				c := p.peek()
				if c == nil {
					break
				}
				f := fNeg
				if s.n == 2 {
					f = 0 // blur radius is non-negative
				}
				l, ok := parseLengthCV(c, f)
				if !ok {
					break
				}
				p.i++
				s.l[s.n] = l
				s.n++
			}
			if s.n > 0 {
				gotLengths = true
				continue
			}
		}
		return s, false
	}
	if s.n < 2 {
		return s, false
	}
	for i := s.n; i < 4; i++ {
		s.l[i] = Px(0)
	}
	return s, true
}

const (
	maxShadowItems     = 256
	maxQuotePairs      = 128
	maxLineNames       = 256
	maxRepeatLineNames = 65536
	maxGridAreaRows    = 1000
	maxGridAreaCols    = 1000
	maxGridAreaCells   = 100_000
	maxContentItems    = 256
	maxFilterItems     = 128
)

func shadowListP(allowInset, allowSpread bool) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return []specShadow(nil), true
		}
		return listPCap(maxShadowItems, func(p *vcur) (specShadow, bool) { return shadowItem(p, allowInset, allowSpread) })(p)
	}
}

func computeShadows(cx *computeCtx, v any) any {
	ss := v.([]specShadow)
	if len(ss) == 0 {
		return []Shadow(nil)
	}
	out := make([]Shadow, len(ss))
	for i, s := range ss {
		sh := Shadow{OffsetX: cx.px(s.l[0]), OffsetY: cx.px(s.l[1]), Blur: cx.px(s.l[2]), Spread: cx.px(s.l[3]), Inset: s.inset}
		if s.color == nil {
			sh.Color = cx.color(&specColor{kind: scCurrent})
		} else {
			sh.Color = cx.color(s.color)
		}
		out[i] = sh
	}
	return out
}

func textDecorationLineItem(p *vcur) (TextDecorationLine, bool) {
	if _, ok := p.keyword("none"); ok {
		return 0, true
	}
	var t TextDecorationLine
	for {
		k, ok := p.keyword("underline", "overline", "line-through", "blink", "spelling-error", "grammar-error")
		if !ok {
			break
		}
		bit := map[string]TextDecorationLine{"underline": TextDecorationUnderline, "overline": TextDecorationOverline,
			"line-through": TextDecorationLineThrough, "blink": TextDecorationBlink,
			"spelling-error": TextDecorationSpellingError, "grammar-error": TextDecorationGrammarError}[k]
		if t&bit != 0 {
			return 0, false
		}
		t |= bit
	}
	return t, t != 0
}

func textDecorationLineP(p *vcur) (any, bool) {
	t, ok := textDecorationLineItem(p)
	if !ok {
		return nil, false
	}
	return t, true
}

type verticalAlignSpec struct {
	kw VerticalAlignKeyword
	l  Length
}

func verticalAlignP(p *vcur) (any, bool) {
	if k, ok := enumItem[VerticalAlignKeyword](verticalAlignKeywordNames, nil, "length")(p); ok {
		return verticalAlignSpec{kw: k}, true
	}
	l, ok := parseLengthCV(p.peek(), fNeg|fPct)
	if !ok {
		return nil, false
	}
	p.i++
	return verticalAlignSpec{kw: VerticalAlignKeywordLength, l: l}, true
}

func computeVerticalAlign(cx *computeCtx, v any) any {
	s := v.(verticalAlignSpec)
	if s.kw != VerticalAlignKeywordLength {
		return VerticalAlign{Keyword: s.kw}
	}
	l := cx.length(s.l)
	var spec Length
	if l.HasPercent() {
		spec = l
		lh := cx.cs.LineHeight.Px(cx.cs.FontSize)
		l = Px(l.ResolvePx(lh))
	}
	return VerticalAlign{Keyword: VerticalAlignKeywordLength, Length: l, Specified: spec}
}

// validSymbolsFn validates symbols() arguments: <symbols-type>? <string>+
// (the spec also allows <image>, which browsers reject), with at least two
// symbols for alphabetic and numeric (CSS Counter Styles 3 §6.1).
func validSymbolsFn(args []ComponentValue) bool {
	p := newCur(args)
	typ, _ := p.keyword("cyclic", "numeric", "alphabetic", "symbolic", "fixed")
	n := 0
	for !p.done() {
		if c := p.peek(); c.Type != StringToken {
			return false // images are not accepted (as in browsers)
		}
		p.i++
		n++
	}
	if typ == "alphabetic" || typ == "numeric" {
		return n >= 2
	}
	return n >= 1
}

func counterStyleItem(p *vcur) (CounterStyleRef, bool) {
	c := p.peek()
	if c == nil {
		return CounterStyleRef{}, false
	}
	switch c.Type {
	case IdentToken:
		n := asciiLower(c.Value)
		if n == "none" {
			p.i++
			return CounterStyleRef{None: true}, true
		}
		if isWideKeyword(n) {
			return CounterStyleRef{}, false
		}
		p.i++
		if _, predefined := predefinedCounterStyles[n]; predefined {
			return CounterStyleRef{Name: n}, true
		}
		return CounterStyleRef{Name: c.Value}, true
	case StringToken:
		p.i++
		return CounterStyleRef{Str: c.Value, IsString: true}, true
	case FunctionToken:
		if c.IsFunction("symbols") {
			if !validSymbolsFn(c.Children) {
				return CounterStyleRef{}, false
			}
			p.i++
			// approximate symbols() with its first string
			for _, a := range c.Children {
				if a.Type == StringToken {
					return CounterStyleRef{Str: a.Value, IsString: true}, true
				}
			}
			return CounterStyleRef{Name: "disc"}, true
		}
	}
	return CounterStyleRef{}, false
}

var predefinedCounterStyles = map[string]bool{
	"disc": true, "circle": true, "square": true, "decimal": true, "decimal-leading-zero": true,
	"lower-roman": true, "upper-roman": true, "lower-greek": true, "lower-alpha": true, "lower-latin": true,
	"upper-alpha": true, "upper-latin": true, "armenian": true, "georgian": true, "hebrew": true,
	"cjk-decimal": true, "hiragana": true, "katakana": true, "hiragana-iroha": true, "katakana-iroha": true,
	"disclosure-open": true, "disclosure-closed": true, "lower-armenian": true, "upper-armenian": true,
	"arabic-indic": true, "bengali": true, "devanagari": true, "persian": true, "thai": true,
	"cjk-earthly-branch": true, "cjk-heavenly-stem": true, "japanese-informal": true, "japanese-formal": true,
	"korean-hangul-formal": true, "simp-chinese-informal": true, "trad-chinese-informal": true,
	"ethiopic-numeric": true,
}

func listStyleTypeP(p *vcur) (any, bool) {
	r, ok := counterStyleItem(p)
	if !ok {
		return nil, false
	}
	return r, true
}

func imageOrNoneItem(p *vcur) (*specImage, bool) {
	if _, ok := p.keyword("none"); ok {
		return nil, true
	}
	return parseImage(p)
}

func imageOrNoneP(p *vcur) (any, bool) {
	img, ok := imageOrNoneItem(p)
	if !ok {
		return nil, false
	}
	return img, true
}

func computeImage(cx *computeCtx, v any) any {
	img, _ := v.(*specImage)
	if img == nil {
		return Image(nil)
	}
	return img.compute(cx)
}

func computeImageList(cx *computeCtx, v any) any {
	l := v.([]*specImage)
	out := make([]Image, len(l))
	for i, s := range l {
		if s != nil {
			out[i] = s.compute(cx)
		}
	}
	return out
}

type specCursor struct {
	images []CursorImage
	kind   CursorKind
}

func cursorP(p *vcur) (any, bool) {
	var s specCursor
	for {
		if u, ok := urlItem(p); ok {
			im := CursorImage{URL: u}
			if x, ok := parseNumberCV(p.peek()); ok {
				p.i++
				y, ok := parseNumberCV(p.peek())
				if !ok {
					return nil, false
				}
				p.i++
				im.X, im.Y, im.HasHotspot = x, y, true
			}
			s.images = append(s.images, im)
			if !p.comma() {
				return nil, false
			}
			continue
		}
		if c := p.peek(); c != nil && c.Type == FunctionToken && (c.IsFunction("image-set") || c.IsFunction("-webkit-image-set")) {
			p.i++
			if !p.comma() {
				return nil, false
			}
			continue
		}
		break
	}
	aliases := map[string]string{"-webkit-grab": "grab", "-webkit-grabbing": "grabbing",
		"-webkit-zoom-in": "zoom-in", "-webkit-zoom-out": "zoom-out"}
	k, ok := enumItem[CursorKind](cursorKindNames, aliases)(p)
	if !ok {
		return nil, false
	}
	s.kind = k
	return s, true
}

func computeCursor(cx *computeCtx, v any) any {
	s := v.(specCursor)
	return Cursor{Images: s.images, Kind: s.kind}
}

func quotesP(p *vcur) (any, bool) {
	if k, ok := p.keyword("auto", "none", "match-parent"); ok {
		return Quotes{Auto: k != "none"}, true
	}
	var q Quotes
	for !p.done() {
		if len(q.Pairs) >= maxQuotePairs {
			return nil, false
		}
		a := p.peek()
		if a.Type != StringToken {
			return nil, false
		}
		p.i++
		b := p.peek()
		if b == nil || b.Type != StringToken {
			return nil, false
		}
		p.i++
		q.Pairs = append(q.Pairs, [2]string{a.Value, b.Value})
	}
	if len(q.Pairs) == 0 {
		return nil, false
	}
	return q, true
}

func borderSpacingP(p *vcur) (any, bool) {
	a, ok := parseLengthCV(p.peek(), 0)
	if !ok {
		return nil, false
	}
	p.i++
	b := a
	if c := p.peek(); c != nil {
		if b, ok = parseLengthCV(c, 0); !ok {
			return nil, false
		}
		p.i++
	}
	return [2]Length{a, b}, true
}

func computeBorderSpacing(cx *computeCtx, v any) any {
	l := v.([2]Length)
	return Spacing{H: cx.px(l[0]), V: cx.px(l[1])}
}

type specAutoColor struct {
	auto bool
	c    *specColor
}

func autoColorP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return specAutoColor{auto: true}, true
	}
	sc, ok := parseColorCV(p.peek())
	if !ok {
		return nil, false
	}
	p.i++
	return specAutoColor{c: sc}, true
}

func computeAutoColor(cx *computeCtx, v any) any {
	s := v.(specAutoColor)
	if s.auto {
		return AutoColor{Auto: true, Color: cx.color(&specColor{kind: scCurrent})}
	}
	return AutoColor{Color: cx.color(s.c)}
}

func colorSchemeP(p *vcur) (any, bool) {
	if _, ok := p.keyword("normal"); ok {
		return ColorScheme{}, true
	}
	var cs ColorScheme
	for !p.done() {
		id, ok := p.ident()
		if !ok {
			return nil, false
		}
		if id == "only" {
			if cs.Only {
				return nil, false
			}
			cs.Only = true
			continue
		}
		if id == "normal" || isWideKeyword(id) {
			return nil, false
		}
		cs.Schemes = append(cs.Schemes, id)
	}
	if len(cs.Schemes) == 0 {
		return nil, false
	}
	return cs, true
}

type specPaint struct {
	kind     PaintKind
	c        *specColor
	url      string
	fallback bool
}

func paintP(p *vcur) (any, bool) {
	if k, ok := p.keyword("none", "context-fill", "context-stroke"); ok {
		return specPaint{kind: map[string]PaintKind{"none": PaintNone, "context-fill": PaintContextFill, "context-stroke": PaintContextStroke}[k]}, true
	}
	if u, ok := urlItem(p); ok {
		s := specPaint{kind: PaintURL, url: u}
		if _, ok := p.keyword("none"); ok {
			s.fallback = true
		} else if sc, ok := parseColorCV(p.peek()); ok {
			p.i++
			s.c, s.fallback = sc, true
		}
		return s, true
	}
	sc, ok := parseColorCV(p.peek())
	if !ok {
		return nil, false
	}
	p.i++
	return specPaint{kind: PaintColor, c: sc}, true
}

func computePaint(cx *computeCtx, v any) any {
	s := v.(specPaint)
	out := Paint{Kind: s.kind, URL: s.url, HasFallback: s.fallback}
	if s.c != nil {
		out.Color = cx.color(s.c)
	}
	return out
}

func dashArrayP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return []Length(nil), true
	}
	var out []Length
	for !p.done() {
		if p.comma() {
			continue
		}
		l, ok := parseLengthCV(p.peek(), fPct|fNum)
		if !ok {
			return nil, false
		}
		p.i++
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func computeLengthList(cx *computeCtx, v any) any {
	l := v.([]Length)
	if l == nil {
		return []Length(nil)
	}
	out := make([]Length, len(l))
	for i, x := range l {
		out[i] = cx.length(x)
	}
	return out
}

func urlOrNoneP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return "", true
	}
	u, ok := urlItem(p)
	if !ok {
		return nil, false
	}
	return u, true
}

func paintOrderP(p *vcur) (any, bool) {
	if _, ok := p.keyword("normal"); ok {
		return "normal", true
	}
	var words []string
	seen := map[string]bool{}
	for !p.done() {
		k, ok := p.keyword("fill", "stroke", "markers")
		if !ok || seen[k] {
			return nil, false
		}
		seen[k] = true
		words = append(words, k)
	}
	if len(words) == 0 {
		return nil, false
	}
	return paintOrderCanon(words), true
}

// paintOrderCanon is the shortest serialization of a paint-order list:
// omitted keywords paint afterwards in the default order (fill, stroke,
// markers), so "stroke fill" is "stroke" and "fill stroke" is "normal".
func paintOrderCanon(words []string) string {
	full := append([]string(nil), words...)
	for _, d := range []string{"fill", "stroke", "markers"} {
		if !strings.Contains(" "+strings.Join(full, " ")+" ", " "+d+" ") {
			full = append(full, d)
		}
	}
	if full[0] == "fill" && full[1] == "stroke" {
		return "normal"
	}
	// the last keyword is always implied; the second is implied when the
	// remaining two are in default order
	if full[1] == "fill" || (full[1] == "stroke" && full[2] == "markers") {
		return full[0]
	}
	return full[0] + " " + full[1]
}

func zIndexP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return ZIndex{Auto: true}, true
	}
	v, ok := parseIntegerCV(p.peek())
	if !ok {
		return nil, false
	}
	p.i++
	return ZIndex{Value: v}, true
}

// ---------------------------------------------------------------------------
// backgrounds

// bgPositionAxisItem parses one background-position-x/-y value.
func bgPositionAxisItem(horizontal bool) func(p *vcur) (Length, bool) {
	startKW, endKW := "left", "right"
	if !horizontal {
		startKW, endKW = "top", "bottom"
	}
	return func(p *vcur) (Length, bool) {
		if _, ok := p.keyword("center"); ok {
			return Pct(50), true
		}
		k, kwOK := p.keyword(startKW, endKW, "x-start", "x-end", "y-start", "y-end")
		var off Length
		hasOff := false
		if c := p.peek(); c != nil && c.Type != CommaToken {
			if l, ok := parseLengthCV(c, fNeg|fPct); ok {
				p.i++
				off, hasOff = l, true
			}
		}
		if !kwOK {
			if !hasOff {
				return Length{}, false
			}
			return off, true
		}
		end := k == endKW || k == "x-end" || k == "y-end"
		if !hasOff {
			if end {
				return Pct(100), true
			}
			return Pct(0), true
		}
		return edgeOffset(off, end), true
	}
}

type specBgSize struct {
	kind BgSizeKind
	w, h Length
}

func bgSizeItem(p *vcur) (specBgSize, bool) {
	if k, ok := p.keyword("cover", "contain"); ok {
		if k == "cover" {
			return specBgSize{kind: BgSizeCover}, true
		}
		return specBgSize{kind: BgSizeContain}, true
	}
	w, ok := lengthItem(p, fPct, []string{"auto"})
	if !ok {
		return specBgSize{}, false
	}
	h := LengthAuto
	if c := p.peek(); c != nil && c.Type != CommaToken {
		if l, ok := lengthItem(p, fPct, []string{"auto"}); ok {
			h = l
		}
	}
	return specBgSize{kind: BgSizeExplicit, w: w, h: h}, true
}

func computeBgSizes(cx *computeCtx, v any) any {
	l := v.([]specBgSize)
	out := make([]BgSize, len(l))
	for i, s := range l {
		out[i] = BgSize{Kind: s.kind, W: cx.length(s.w), H: cx.length(s.h)}
		if s.kind != BgSizeExplicit {
			out[i].W, out[i].H = LengthAuto, LengthAuto
		}
	}
	return out
}

func bgRepeatItem(p *vcur) (BgRepeat, bool) {
	if k, ok := p.keyword("repeat-x", "repeat-y"); ok {
		if k == "repeat-x" {
			return BgRepeat{RepeatStyleRepeat, RepeatStyleNoRepeat}, true
		}
		return BgRepeat{RepeatStyleNoRepeat, RepeatStyleRepeat}, true
	}
	item := enumItem[RepeatStyle](repeatStyleNames, nil)
	x, ok := item(p)
	if !ok {
		return BgRepeat{}, false
	}
	y := x
	if c := p.peek(); c != nil && c.Type == IdentToken {
		if v, ok := item(p); ok {
			y = v
		}
	}
	return BgRepeat{x, y}, true
}

func computeLengthsList(cx *computeCtx, v any) any {
	l := v.([]Length)
	out := make([]Length, len(l))
	for i, x := range l {
		out[i] = cx.length(x)
	}
	return out
}

// ---------------------------------------------------------------------------
// transforms

func transformP(p *vcur) (any, bool) {
	l, ok := parseTransformList(p)
	if !ok {
		return nil, false
	}
	return l, true
}

func computeTransform(cx *computeCtx, v any) any {
	l := v.([]specTransform)
	if len(l) == 0 {
		return TransformList(nil)
	}
	out := make(TransformList, len(l))
	for i, f := range l {
		out[i] = f.compute(cx)
	}
	return out
}

type specOrigin struct{ x, y, z Length }

func transformOriginP(p *vcur) (any, bool) {
	// try <position>-like 1-2 values then optional z length
	s := specOrigin{x: Pct(50), y: Pct(50), z: Px(0)}
	var items []*ComponentValue
	for !p.done() && len(items) < 3 {
		items = append(items, p.next())
	}
	if !p.done() || len(items) == 0 {
		return nil, false
	}
	isX := func(k string) bool { return k == "left" || k == "right" }
	isY := func(k string) bool { return k == "top" || k == "bottom" }
	kw := func(c *ComponentValue) string {
		if c.Type == IdentToken {
			return asciiLower(c.Value)
		}
		return ""
	}
	kwPct := map[string]Length{"left": Pct(0), "right": Pct(100), "top": Pct(0), "bottom": Pct(100), "center": Pct(50)}
	xy := items
	if len(items) == 3 {
		z, ok := parseLengthCV(items[2], fNeg)
		if !ok {
			return nil, false
		}
		s.z = z
		xy = items[:2]
	}
	if len(xy) == 1 {
		c := xy[0]
		if k := kw(c); k != "" {
			v, ok := kwPct[k]
			if !ok {
				return nil, false
			}
			if isY(k) {
				s.y = v
			} else {
				s.x = v
			}
			return s, true
		}
		l, ok := parseLengthCV(c, fNeg|fPct)
		if !ok {
			return nil, false
		}
		s.x = l
		return s, true
	}
	a, b := xy[0], xy[1]
	ka, kb := kw(a), kw(b)
	if ka != "" && kb != "" && (isY(ka) || isX(kb)) {
		a, b = b, a
		ka, kb = kb, ka
	}
	if ka != "" {
		v, ok := kwPct[ka]
		if !ok || isY(ka) {
			return nil, false
		}
		s.x = v
	} else {
		l, ok := parseLengthCV(a, fNeg|fPct)
		if !ok {
			return nil, false
		}
		s.x = l
	}
	if kb != "" {
		v, ok := kwPct[kb]
		if !ok || isX(kb) {
			return nil, false
		}
		s.y = v
	} else {
		l, ok := parseLengthCV(b, fNeg|fPct)
		if !ok {
			return nil, false
		}
		s.y = l
	}
	return s, true
}

func computeTransformOrigin(cx *computeCtx, v any) any {
	s := v.(specOrigin)
	return TransformOrigin{X: cx.length(s.x), Y: cx.length(s.y), Z: cx.px(s.z)}
}

type specTranslate struct {
	none bool
	x, y Length
	z    Length
}

func translateP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return specTranslate{none: true}, true
	}
	s := specTranslate{y: Px(0), z: Px(0)}
	var ok bool
	if s.x, ok = parseLengthCV(p.peek(), fNeg|fPct); !ok {
		return nil, false
	}
	p.i++
	if c := p.peek(); c != nil {
		if s.y, ok = parseLengthCV(c, fNeg|fPct); !ok {
			return nil, false
		}
		p.i++
		if c := p.peek(); c != nil {
			if s.z, ok = parseLengthCV(c, fNeg); !ok {
				return nil, false
			}
			p.i++
		}
	}
	return s, true
}

func computeTranslate(cx *computeCtx, v any) any {
	s := v.(specTranslate)
	if s.none {
		return Translate{None: true}
	}
	return Translate{X: cx.length(s.x), Y: cx.length(s.y), Z: cx.px(s.z)}
}

func rotateP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return Rotate{None: true}, true
	}
	r := Rotate{Z: 1}
	gotAngle, gotAxis := false, false
	for !p.done() {
		c := p.peek()
		// a unitless number followed by more components starts the axis
		// ("0 0 1 30deg"), not a zero angle
		axisFirst := !gotAxis && c.Type == NumberToken && len(p.rest()) > 1
		if !gotAngle && !axisFirst {
			if a, ok := parseAngleCV(c, true); ok {
				p.i++
				r.Angle = a
				gotAngle = true
				continue
			}
		}
		if !gotAxis {
			if k, ok := p.keyword("x", "y", "z"); ok {
				r.X, r.Y, r.Z = 0, 0, 0
				switch k {
				case "x":
					r.X = 1
				case "y":
					r.Y = 1
				default:
					r.Z = 1
				}
				gotAxis = true
				continue
			}
			if x, ok := parseNumberCV(c); ok {
				p.i++
				y, ok1 := parseNumberCV(p.next())
				z, ok2 := parseNumberCV(p.next())
				if !ok1 || !ok2 {
					return nil, false
				}
				r.X, r.Y, r.Z = x, y, z
				gotAxis = true
				continue
			}
		}
		return nil, false
	}
	if !gotAngle {
		return nil, false
	}
	return r, true
}

func scaleP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return Scale{None: true}, true
	}
	var v []float64
	for !p.done() && len(v) < 3 {
		x, ok := parseNumberOrPercentCV(p.peek())
		if !ok {
			return nil, false
		}
		p.i++
		v = append(v, x)
	}
	switch len(v) {
	case 1:
		return Scale{X: v[0], Y: v[0], Z: 1}, true
	case 2:
		return Scale{X: v[0], Y: v[1], Z: 1}, true
	case 3:
		return Scale{X: v[0], Y: v[1], Z: v[2]}, true
	}
	return nil, false
}

// positionP parses <position> (object-position, perspective-origin): the
// legacy 3-value form is only valid in background-position.
func positionP(p *vcur) (any, bool) {
	start := p.i
	pos, ok := parsePosition(p)
	if !ok {
		return nil, false
	}
	n := 0
	for _, c := range p.v[start:p.i] {
		if c.Type != WhitespaceToken {
			n++
		}
	}
	if n == 3 {
		return nil, false
	}
	return pos, true
}

func computePosition(cx *computeCtx, v any) any { return v.(specPosition).compute(cx) }

// ---------------------------------------------------------------------------
// alignment

func overflowPos(p *vcur) (safe, unsafe bool) {
	if k, ok := p.keyword("safe", "unsafe"); ok {
		return k == "safe", k == "unsafe"
	}
	return false, false
}

func baselinePos(p *vcur) (AlignKeyword, bool) {
	save := p.i
	if k, ok := p.keyword("first", "last"); ok {
		if _, ok := p.keyword("baseline"); !ok {
			p.i = save
			return 0, false
		}
		if k == "last" {
			return AlignKeywordLastBaseline, true
		}
		return AlignKeywordBaseline, true
	}
	if _, ok := p.keyword("baseline"); ok {
		return AlignKeywordBaseline, true
	}
	return 0, false
}

func alignKW(k string) AlignKeyword {
	for i, n := range alignKeywordNames {
		if n == k {
			return AlignKeyword(i)
		}
	}
	return AlignKeywordNormal
}

// alignP builds a parser for the box alignment properties.
// kind: "align-content", "justify-content", "align-items", "justify-items",
// "align-self", "justify-self".
func alignP(kind string) parseFn {
	selfPositions := []string{"center", "start", "end", "self-start", "self-end", "flex-start", "flex-end"}
	contentPositions := []string{"center", "start", "end", "flex-start", "flex-end"}
	return func(p *vcur) (any, bool) {
		var a Alignment
		if (kind == "align-self" || kind == "justify-self") && p.peekIdent("auto") {
			p.i++
			return Alignment{Keyword: AlignKeywordAuto}, true
		}
		if _, ok := p.keyword("normal"); ok {
			return Alignment{Keyword: AlignKeywordNormal}, true
		}
		if b, ok := baselinePos(p); ok {
			if kind == "justify-content" {
				return nil, false
			}
			return Alignment{Keyword: b}, true
		}
		switch kind {
		case "align-content", "justify-content":
			if k, ok := p.keyword("space-between", "space-around", "space-evenly", "stretch"); ok {
				return Alignment{Keyword: alignKW(k)}, true
			}
			a.Safe, a.Unsafe = overflowPos(p)
			pos := contentPositions
			if kind == "justify-content" {
				pos = append(pos, "left", "right")
			}
			k, ok := p.keyword(pos...)
			if !ok {
				return nil, false
			}
			a.Keyword = alignKW(k)
			return a, true
		default:
			if _, ok := p.keyword("stretch"); ok {
				return Alignment{Keyword: AlignKeywordStretch}, true
			}
			if kind == "justify-items" {
				save := p.i
				if _, ok := p.keyword("legacy"); ok {
					if k, ok := p.keyword("left", "right", "center"); ok {
						return Alignment{Keyword: alignKW(k), Legacy: true}, true
					}
					return Alignment{Keyword: AlignKeywordLegacy, Legacy: true}, true
				}
				if k, ok := p.keyword("left", "right", "center"); ok {
					if _, ok := p.keyword("legacy"); ok {
						return Alignment{Keyword: alignKW(k), Legacy: true}, true
					}
					p.i = save
				}
			}
			if kind == "align-items" && p.peekIdent("anchor-center") || kind != "align-items" && p.peekIdent("anchor-center") {
				p.i++
				return Alignment{Keyword: AlignKeywordAnchorCenter}, true
			}
			a.Safe, a.Unsafe = overflowPos(p)
			pos := selfPositions
			if strings.HasPrefix(kind, "justify") {
				pos = append(pos, "left", "right")
			}
			k, ok := p.keyword(pos...)
			if !ok {
				return nil, false
			}
			a.Keyword = alignKW(k)
			return a, true
		}
	}
}

func (p *vcur) peekIdent(k string) bool {
	c := p.peek()
	return c != nil && c.Type == IdentToken && strings.EqualFold(c.Value, k)
}

// ---------------------------------------------------------------------------
// grid

func trackBreadth(p *vcur, allowFlex bool) (Length, bool) {
	kws := []string{"auto", "min-content", "max-content"}
	f := fPct
	if allowFlex {
		f |= fFr
	}
	l, ok := lengthItem(p, f, kws)
	if !ok {
		return Length{}, false
	}
	if l.Unit == UnitFr && l.Value < 0 {
		return Length{}, false
	}
	return l, true
}

func trackSizeItem(p *vcur) (TrackSize, bool) {
	c := p.peek()
	if c == nil {
		return TrackSize{}, false
	}
	if c.IsFunction("minmax") {
		parts := splitCommas(c.Children)
		if len(parts) != 2 {
			return TrackSize{}, false
		}
		a := &vcur{v: trimWS(parts[0])}
		b := &vcur{v: trimWS(parts[1])}
		mn, ok1 := trackBreadth(a, false)
		mx, ok2 := trackBreadth(b, true)
		if !ok1 || !ok2 || !a.done() || !b.done() {
			return TrackSize{}, false
		}
		p.i++
		return TrackSize{Kind: TrackMinMax, Min: mn, Max: mx}, true
	}
	if c.IsFunction("fit-content") {
		a := trimWS(c.Children)
		if len(a) != 1 {
			return TrackSize{}, false
		}
		l, ok := parseLengthCV(&a[0], fPct)
		if !ok {
			return TrackSize{}, false
		}
		p.i++
		return TrackSize{Kind: TrackFitContent, Min: LengthAuto, Max: l}, true
	}
	l, ok := trackBreadth(p, true)
	if !ok {
		return TrackSize{}, false
	}
	return TrackSize{Kind: TrackBreadth, Min: l, Max: l}, true
}

func lineNames(p *vcur) ([]string, bool) {
	c := p.peek()
	if c == nil || c.Type != LeftBracketToken {
		return nil, false
	}
	p.i++
	var names []string
	for _, x := range c.Children {
		if x.Type == WhitespaceToken {
			continue
		}
		n, ok := customIdentCV(&x, "span", "auto")
		if !ok {
			p.i--
			return nil, false // not a valid <line-names>: the value is invalid
		}
		if len(names) >= maxLineNames {
			p.i--
			return nil, false
		}
		names = append(names, n)
	}
	if names == nil {
		names = []string{}
	}
	return names, true
}

// isFixedBreadth reports a <fixed-breadth>: a <length-percentage>.
func isFixedBreadth(l Length) bool {
	switch l.Unit {
	case UnitFr, UnitAuto, UnitMinContent, UnitMaxContent, UnitFitContent, UnitNone:
		return false
	}
	return true
}

// isFixedSize reports a <fixed-size> track, the only kind allowed in and
// next to an auto repetition (CSS Grid §7.2.3).
func isFixedSize(t TrackSize) bool {
	switch t.Kind {
	case TrackBreadth:
		return isFixedBreadth(t.Max)
	case TrackMinMax:
		return isFixedBreadth(t.Min) || t.Min.Unit != UnitFr && isFixedBreadth(t.Max)
	}
	return false
}

func trackListP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return GridTrackList{None: true}, true
	}
	if _, ok := p.keyword("masonry"); ok {
		return GridTrackList{Masonry: true}, true
	}
	var g GridTrackList
	if _, ok := p.keyword("subgrid"); ok {
		g.Subgrid = true
		autoFill := false
		for !p.done() {
			if c := p.peek(); c != nil && c.IsFunction("repeat") {
				// <name-repeat> = repeat( [ <integer [1,∞]> | auto-fill ], <line-names>+ )
				e, ok := parseNameRepeat(c)
				if !ok || autoFill && e.Repeat == RepeatAutoFill {
					return nil, false
				}
				autoFill = autoFill || e.Repeat == RepeatAutoFill
				p.i++
				g.Entries = append(g.Entries, e)
				continue
			}
			names, ok := lineNames(p)
			if !ok {
				return nil, false
			}
			g.Entries = append(g.Entries, GridTrackEntry{LineNames: [][]string{names}})
		}
		return g, true
	}
	var pending []string
	autoRepeats := 0
	afterNames := false
	for !p.done() {
		if c := p.peek(); c != nil && c.Type == LeftBracketToken {
			names, ok := lineNames(p)
			if !ok || afterNames {
				return nil, false // invalid names, or two <line-names> in a row
			}
			pending = append(pending, names...)
			afterNames = true
			continue
		}
		afterNames = false
		c := p.peek()
		if c.IsFunction("repeat") {
			e, ok := parseRepeat(c)
			if !ok {
				return nil, false
			}
			if e.Repeat == RepeatAutoFill || e.Repeat == RepeatAutoFit {
				autoRepeats++
			}
			p.i++
			if pending != nil {
				// names before repeat become a separate empty entry
				g.Entries = append(g.Entries, GridTrackEntry{LineNames: [][]string{pending}})
				pending = nil
			}
			g.Entries = append(g.Entries, e)
			continue
		}
		t, ok := trackSizeItem(p)
		if !ok {
			return nil, false
		}
		g.Entries = append(g.Entries, GridTrackEntry{Tracks: []TrackSize{t}, LineNames: [][]string{pending}})
		pending = nil
	}
	g.TrailingNames = pending
	if autoRepeats > 1 {
		return nil, false
	}
	if autoRepeats == 1 {
		// <auto-track-list>: every track is a <fixed-size>
		for _, e := range g.Entries {
			for _, t := range e.Tracks {
				if !isFixedSize(t) {
					return nil, false
				}
			}
		}
	}
	n := 0
	for _, e := range g.Entries {
		n += len(e.Tracks)
	}
	if n == 0 {
		return nil, false
	}
	return g, true
}

func parseRepeat(c *ComponentValue) (GridTrackEntry, bool) {
	parts := splitCommas(c.Children)
	if len(parts) != 2 {
		return GridTrackEntry{}, false
	}
	var e GridTrackEntry
	cnt := &vcur{v: trimWS(parts[0])}
	if k, ok := cnt.keyword("auto-fill", "auto-fit"); ok {
		if k == "auto-fill" {
			e.Repeat = RepeatAutoFill
		} else {
			e.Repeat = RepeatAutoFit
		}
	} else {
		n, ok := parseIntegerCV(cnt.peek())
		if !ok || n < 1 {
			return e, false
		}
		cnt.i++
		if n > 10000 {
			n = 10000
		}
		e.Repeat, e.Count = RepeatCount, n
	}
	if !cnt.done() {
		return e, false
	}
	body := &vcur{v: trimWS(parts[1])}
	var pending []string
	afterNames := false
	for !body.done() {
		if c := body.peek(); c != nil && c.Type == LeftBracketToken {
			names, ok := lineNames(body)
			if !ok || afterNames {
				return e, false
			}
			pending = append(pending, names...)
			afterNames = true
			continue
		}
		afterNames = false
		t, ok := trackSizeItem(body)
		if !ok {
			return e, false
		}
		e.Tracks = append(e.Tracks, t)
		e.LineNames = append(e.LineNames, pending)
		pending = nil
	}
	e.LineNames = append(e.LineNames, pending)
	if len(e.Tracks) == 0 {
		return e, false
	}
	if e.Repeat == RepeatCount {
		totalNames := 0
		for _, ln := range e.LineNames {
			totalNames += len(ln)
		}
		if totalNames > 0 && e.Count > maxRepeatLineNames/totalNames {
			return e, false
		}
	}
	return e, true
}

// parseNameRepeat parses a <name-repeat> of a subgrid <line-name-list>:
// an entry with Repeat (RepeatCount or RepeatAutoFill), its line names and
// no tracks.
func parseNameRepeat(c *ComponentValue) (GridTrackEntry, bool) {
	parts := splitCommas(c.Children)
	if len(parts) != 2 {
		return GridTrackEntry{}, false
	}
	var e GridTrackEntry
	cnt := &vcur{v: trimWS(parts[0])}
	if _, ok := cnt.keyword("auto-fill"); ok {
		e.Repeat = RepeatAutoFill
	} else {
		n, ok := parseIntegerCV(cnt.peek())
		if !ok || n < 1 {
			return e, false
		}
		cnt.i++
		e.Repeat, e.Count = RepeatCount, min(n, 10000)
	}
	if !cnt.done() {
		return e, false
	}
	body := &vcur{v: trimWS(parts[1])}
	totalNames := 0
	for !body.done() {
		names, ok := lineNames(body)
		if !ok {
			return e, false
		}
		totalNames += len(names)
		if e.Repeat == RepeatCount && totalNames > 0 && e.Count > maxRepeatLineNames/totalNames {
			return e, false
		}
		e.LineNames = append(e.LineNames, names)
	}
	return e, len(e.LineNames) > 0
}

func computeTrackSize(cx *computeCtx, t TrackSize) TrackSize {
	return TrackSize{Kind: t.Kind, Min: cx.length(t.Min), Max: cx.length(t.Max)}
}

func computeTrackList(cx *computeCtx, v any) any {
	g := v.(GridTrackList)
	if len(g.Entries) == 0 {
		return g
	}
	out := g
	out.Entries = make([]GridTrackEntry, len(g.Entries))
	for i, e := range g.Entries {
		ne := e
		ne.Tracks = make([]TrackSize, len(e.Tracks))
		for j, t := range e.Tracks {
			ne.Tracks[j] = computeTrackSize(cx, t)
		}
		out.Entries[i] = ne
	}
	return out
}

func trackSizeListP(p *vcur) (any, bool) {
	var out []TrackSize
	for !p.done() {
		t, ok := trackSizeItem(p)
		if !ok {
			return nil, false
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func computeTrackSizes(cx *computeCtx, v any) any {
	l := v.([]TrackSize)
	out := make([]TrackSize, len(l))
	for i, t := range l {
		out[i] = computeTrackSize(cx, t)
	}
	return out
}

// parseAreaStrings validates grid-template-areas strings.
func parseAreaStrings(rows []string) (GridTemplateAreas, bool) {
	g := GridTemplateAreas{Rows: rows, Areas: map[string]GridArea{}}
	if len(rows) > maxGridAreaRows {
		return g, false
	}
	g.NumRows = len(rows)
	grid := make([][]string, len(rows))
	for r, row := range rows {
		cells := tokenizeAreaRow(row)
		if r == 0 {
			g.NumCols = len(cells)
			if g.NumCols > maxGridAreaCols || g.NumRows*g.NumCols > maxGridAreaCells {
				return g, false
			}
		} else if len(cells) != g.NumCols {
			return g, false
		}
		if len(cells) == 0 {
			return g, false
		}
		grid[r] = cells
		for c, name := range cells {
			if name == "." {
				continue
			}
			a, ok := g.Areas[name]
			if !ok {
				g.Areas[name] = GridArea{RowStart: r + 1, RowEnd: r + 2, ColStart: c + 1, ColEnd: c + 2}
				continue
			}
			// extend: must stay rectangular
			if r+1 == a.RowEnd-1 || r+1 < a.RowEnd {
				if c+1 == a.ColEnd {
					if r+1 != a.RowStart {
						return g, false
					}
					a.ColEnd = c + 2
				} else if c+1 < a.ColStart || c+1 >= a.ColEnd {
					return g, false
				}
			} else if r+1 == a.RowEnd {
				if c+1 < a.ColStart || c+1 >= a.ColEnd {
					return g, false
				}
				if c+1 == a.ColStart {
					a.RowEnd = r + 2
				}
			} else {
				return g, false
			}
			g.Areas[name] = a
		}
	}
	// verify rectangles are fully filled
	for name, a := range g.Areas {
		for r := a.RowStart; r < a.RowEnd; r++ {
			cells := grid[r-1]
			for c := a.ColStart; c < a.ColEnd; c++ {
				if cells[c-1] != name {
					return g, false
				}
			}
		}
	}
	return g, true
}

func tokenizeAreaRow(s string) []string {
	var out []string
	rs := []rune(s)
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case r == ' ' || r == '\t' || r == '\n':
			i++
		case r == '.':
			for i < len(rs) && rs[i] == '.' {
				i++
			}
			out = append(out, ".")
		case isName(r):
			j := i
			for j < len(rs) && isName(rs[j]) {
				j++
			}
			out = append(out, string(rs[i:j]))
			i = j
		default:
			out = append(out, "\x00trash")
			i++
		}
	}
	for _, c := range out {
		if c == "\x00trash" {
			return nil
		}
	}
	return out
}

func areasP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return GridTemplateAreas{None: true}, true
	}
	var rows []string
	for !p.done() {
		c := p.peek()
		if c.Type != StringToken {
			return nil, false
		}
		p.i++
		rows = append(rows, c.Value)
	}
	g, ok := parseAreaStrings(rows)
	if !ok {
		return nil, false
	}
	return g, true
}

func gridAutoFlowP(p *vcur) (any, bool) {
	var g GridAutoFlow
	gotDir, gotDense := false, false
	for !p.done() {
		k, ok := p.keyword("row", "column", "dense")
		if !ok {
			return nil, false
		}
		if k == "dense" {
			if gotDense {
				return nil, false
			}
			gotDense, g.Dense = true, true
			continue
		}
		if gotDir {
			return nil, false
		}
		gotDir = true
		g.Column = k == "column"
	}
	if !gotDir && !gotDense {
		return nil, false
	}
	return g, true
}

func gridLineItem(p *vcur) (GridLine, bool) {
	if _, ok := p.keyword("auto"); ok {
		return GridLine{Auto: true}, true
	}
	var g GridLine
	gotInt, gotName := false, false
	before := 0 // components before span: span may not sit between them
	for !p.done() {
		c := p.peek()
		if c.Type == DelimToken && c.Value == "/" {
			break
		}
		if !g.Span && c.Type == IdentToken && strings.EqualFold(c.Value, "span") {
			g.Span = true
			if gotInt {
				before++
			}
			if gotName {
				before++
			}
			p.i++
			continue
		}
		if g.Span && before > 0 {
			return g, false // "first span 1"
		}
		if !gotInt {
			if n, ok := parseIntegerCV(c); ok {
				if n == 0 {
					return g, false
				}
				p.i++
				g.Line, gotInt = n, true
				continue
			}
		}
		if !gotName {
			if n, ok := customIdentCV(c, "span", "auto"); ok {
				p.i++
				g.Name, gotName = n, true
				continue
			}
		}
		return g, false
	}
	if !gotInt && !gotName {
		return g, false
	}
	if g.Span && g.Line < 0 {
		return g, false
	}
	if g.Span && !gotInt {
		g.Line = 1
	}
	return g, true
}

func gridLineP(p *vcur) (any, bool) {
	g, ok := gridLineItem(p)
	if !ok {
		return nil, false
	}
	return g, true
}

// ---------------------------------------------------------------------------
// generated content

type specContent struct {
	kind  ContentKind
	items []specContentItem
	alt   []specContentItem
}

type specContentItem struct {
	ContentItem
	img *specImage
}

func contentItem(p *vcur) (specContentItem, bool) {
	c := p.peek()
	if c == nil {
		return specContentItem{}, false
	}
	switch c.Type {
	case StringToken:
		p.i++
		return specContentItem{ContentItem: ContentItem{Kind: ContentString, Text: c.Value}}, true
	case IdentToken:
		k := asciiLower(c.Value)
		m := map[string]ContentItemKind{"open-quote": ContentOpenQuote, "close-quote": ContentCloseQuote,
			"no-open-quote": ContentNoOpenQuote, "no-close-quote": ContentNoCloseQuote}
		if kind, ok := m[k]; ok {
			p.i++
			return specContentItem{ContentItem: ContentItem{Kind: kind}}, true
		}
		return specContentItem{}, false
	case FunctionToken:
		name := asciiLower(c.Value)
		switch name {
		case "counter", "counters":
			parts := splitCommas(c.Children)
			want := 1
			if name == "counters" {
				want = 2
			}
			if len(parts) < want || len(parts) > want+1 {
				return specContentItem{}, false
			}
			nc := trimWS(parts[0])
			if len(nc) != 1 {
				return specContentItem{}, false
			}
			n, ok := customIdentCV(&nc[0], "none")
			if !ok {
				return specContentItem{}, false
			}
			it := ContentItem{Kind: ContentCounter, Name: n, Style: CounterStyleRef{Name: "decimal"}}
			idx := 1
			if name == "counters" {
				it.Kind = ContentCounters
				sc := trimWS(parts[1])
				if len(sc) != 1 || sc[0].Type != StringToken {
					return specContentItem{}, false
				}
				it.Text = sc[0].Value
				idx = 2
			}
			if len(parts) > idx {
				sp := &vcur{v: trimWS(parts[idx])}
				st, ok := counterStyleItem(sp)
				if !ok || !sp.done() || (st.IsString && !sp.v[0].IsFunction("symbols")) {
					return specContentItem{}, false
				}
				it.Style = st
			}
			p.i++
			return specContentItem{ContentItem: it}, true
		case "attr":
			a := trimWS(c.Children)
			if len(a) < 1 || a[0].Type != IdentToken {
				return specContentItem{}, false
			}
			p.i++
			return specContentItem{ContentItem: ContentItem{Kind: ContentAttr, Text: a[0].Value}}, true
		}
		if img, ok := parseImage(p); ok {
			return specContentItem{ContentItem: ContentItem{Kind: ContentImage}, img: img}, true
		}
	case URLToken:
		if img, ok := parseImage(p); ok {
			return specContentItem{ContentItem: ContentItem{Kind: ContentImage}, img: img}, true
		}
	}
	return specContentItem{}, false
}

func contentP(p *vcur) (any, bool) {
	if k, ok := p.keyword("normal", "none"); ok {
		if k == "normal" {
			return specContent{kind: ContentNormal}, true
		}
		return specContent{kind: ContentNone}, true
	}
	s := specContent{kind: ContentList}
	for !p.done() {
		if p.delim("/") {
			for !p.done() {
				if len(s.alt) >= maxContentItems {
					return nil, false
				}
				// alt text: strings, counters and attr() only
				it, ok := contentItem(p)
				if !ok || (it.Kind != ContentString && it.Kind != ContentCounter && it.Kind != ContentCounters && it.Kind != ContentAttr) {
					return nil, false
				}
				s.alt = append(s.alt, it)
			}
			if len(s.alt) == 0 {
				return nil, false
			}
			break
		}
		if len(s.items) >= maxContentItems {
			return nil, false
		}
		it, ok := contentItem(p)
		if !ok {
			return nil, false
		}
		s.items = append(s.items, it)
	}
	if len(s.items) == 0 {
		return nil, false
	}
	return s, true
}

func computeContent(cx *computeCtx, v any) any {
	s := v.(specContent)
	c := Content{Kind: s.kind}
	conv := func(in []specContentItem) []ContentItem {
		out := make([]ContentItem, len(in))
		for i, it := range in {
			out[i] = it.ContentItem
			if it.img != nil {
				out[i].Image = it.img.compute(cx)
			}
			if out[i].Kind == ContentAttr && cx.el != nil {
				if cx.cs != cx.parent { // (not a context that styles another element)
					cx.cs.attrDep = true // UsesAttr; no matched-properties cache entry
				}
				out[i].AttrValue, _ = cx.el.Attr(out[i].Text)
				out[i].AttrResolved = true
			}
		}
		return out
	}
	c.Items = conv(s.items)
	if len(s.alt) > 0 {
		c.Alt = conv(s.alt)
	}
	return c
}

func counterOpsP(def int, allowReversed bool) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return []CounterOp(nil), true
		}
		var out []CounterOp
		for !p.done() {
			c := p.peek()
			var op CounterOp
			if allowReversed && c.IsFunction("reversed") {
				a := trimWS(c.Children)
				if len(a) != 1 {
					return nil, false
				}
				n, ok := customIdentCV(&a[0], "none")
				if !ok {
					return nil, false
				}
				op.Name, op.Reversed = n, true
			} else {
				n, ok := customIdentCV(c, "none")
				if !ok {
					return nil, false
				}
				op.Name = n
			}
			p.i++
			op.Value = def
			if v, ok := parseIntegerCV(p.peek()); ok {
				p.i++
				op.Value, op.HasValue = v, true
			}
			out = append(out, op)
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	}
}

// ---------------------------------------------------------------------------
// filters, clip, shapes

type specFilter struct {
	kind   FilterKind
	amount float64
	l      Length
	shadow specShadow
	url    string
}

func filterListP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return []specFilter(nil), true
	}
	var out []specFilter
	for !p.done() {
		if len(out) >= maxFilterItems {
			return nil, false
		}
		if u, ok := urlItem(p); ok {
			out = append(out, specFilter{kind: FilterURL, url: u})
			continue
		}
		c := p.peek()
		if c.Type != FunctionToken {
			return nil, false
		}
		name := asciiLower(c.Value)
		idx := -1
		for i, n := range filterNames {
			if n == name && n != "url" {
				idx = i
			}
		}
		if idx < 0 {
			return nil, false
		}
		f := specFilter{kind: FilterKind(idx)}
		args := &vcur{v: trimWS(c.Children)}
		switch f.kind {
		case FilterBlur:
			f.l = Px(0)
			if !args.done() {
				l, ok := parseLengthCV(args.next(), 0)
				if !ok {
					return nil, false
				}
				f.l = l
			}
		case FilterHueRotate:
			if !args.done() {
				a, ok := parseAngleCV(args.next(), true)
				if !ok {
					return nil, false
				}
				f.amount = a
			}
		case FilterDropShadow:
			s, ok := shadowItem(args, false, false)
			if !ok {
				return nil, false
			}
			f.shadow = s
		default:
			f.amount = 1
			if f.kind == FilterGrayscale || f.kind == FilterInvert || f.kind == FilterSepia || f.kind == FilterOpacity {
				f.amount = 1
			}
			if !args.done() {
				v, ok := parseNumberOrPercentCV(args.next())
				if !ok || v < 0 {
					return nil, false
				}
				f.amount = v
				switch f.kind {
				case FilterGrayscale, FilterInvert, FilterSepia, FilterOpacity:
					f.amount = math.Min(v, 1)
				}
			}
		}
		if !args.done() {
			return nil, false
		}
		p.i++
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func computeFilters(cx *computeCtx, v any) any {
	l := v.([]specFilter)
	if len(l) == 0 {
		return []FilterFunc(nil)
	}
	out := make([]FilterFunc, len(l))
	for i, f := range l {
		ff := FilterFunc{Kind: f.kind, Amount: f.amount, URL: cx.resolveURL(f.url)}
		if f.kind == FilterBlur {
			ff.Amount = cx.px(f.l)
		}
		if f.kind == FilterDropShadow {
			sh := computeShadows(cx, []specShadow{f.shadow}).([]Shadow)
			ff.Shadow = sh[0]
		}
		out[i] = ff
	}
	return out
}

type specClip struct {
	auto  bool
	sides [4]Length
}

func clipP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return specClip{auto: true}, true
	}
	c := p.peek()
	if c == nil || !c.IsFunction("rect") {
		return nil, false
	}
	var vals []Length
	for _, x := range c.Children {
		if x.Type == WhitespaceToken || x.Type == CommaToken {
			continue
		}
		x := x
		if x.Type == IdentToken && strings.EqualFold(x.Value, "auto") {
			vals = append(vals, LengthAuto)
			continue
		}
		l, ok := parseLengthCV(&x, fNeg)
		if !ok {
			return nil, false
		}
		vals = append(vals, l)
	}
	if len(vals) != 4 {
		return nil, false
	}
	p.i++
	return specClip{sides: [4]Length{vals[0], vals[1], vals[2], vals[3]}}, true
}

func computeClip(cx *computeCtx, v any) any {
	s := v.(specClip)
	if s.auto {
		return ClipRect{Auto: true}
	}
	return ClipRect{Top: cx.length(s.sides[0]), Right: cx.length(s.sides[1]), Bottom: cx.length(s.sides[2]), Left: cx.length(s.sides[3])}
}

type specShape struct {
	BasicShape
	args     []Length
	points   []Length
	center   specPosition
	radii    [4][2]Length
	hasRadii bool
}

var shapeBoxes = []string{"margin-box", "border-box", "padding-box", "content-box", "fill-box", "stroke-box", "view-box"}

func shapeP(allowImage bool) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return specShape{BasicShape: BasicShape{Kind: ShapeNone}}, true
		}
		if u, ok := urlItem(p); ok {
			return specShape{BasicShape: BasicShape{Kind: ShapeURL, URL: u}}, true
		}
		if allowImage {
			if c := p.peek(); c != nil && c.Type == FunctionToken && strings.Contains(asciiLower(c.Value), "gradient") {
				if _, ok := parseImage(p); ok {
					return specShape{BasicShape: BasicShape{Kind: ShapeNone}}, true
				}
			}
		}
		var s specShape
		gotShape, gotBox := false, false
		for !p.done() {
			if !gotBox {
				if k, ok := p.keyword(shapeBoxes...); ok {
					s.HasBox = true
					s.Box = map[string]BoxArea{"margin-box": BoxAreaMarginBox, "border-box": BoxAreaBorderBox,
						"padding-box": BoxAreaPaddingBox, "content-box": BoxAreaContentBox, "fill-box": BoxAreaFillBox,
						"stroke-box": BoxAreaStrokeBox, "view-box": BoxAreaViewBox}[k]
					gotBox = true
					continue
				}
			}
			if !gotShape {
				c := p.peek()
				if c.Type == FunctionToken {
					if !parseBasicShape(c, &s) {
						return nil, false
					}
					p.i++
					gotShape = true
					continue
				}
			}
			return nil, false
		}
		if !gotShape {
			if !gotBox {
				return nil, false
			}
			s.Kind = ShapeBox
		}
		return s, true
	}
}

func parseBasicShape(c *ComponentValue, s *specShape) bool {
	name := asciiLower(c.Value)
	a := &vcur{v: trimWS(c.Children)}
	s.center = specPosition{Pct(50), Pct(50)}
	radius := func() (Length, bool) {
		if k, ok := a.keyword("closest-side", "farthest-side"); ok {
			if k == "closest-side" {
				return LengthAuto, true
			}
			return LengthNone, true
		}
		l, ok := parseLengthCV(a.peek(), fPct)
		if ok {
			a.i++
		}
		return l, ok
	}
	parseRound := func() bool {
		if _, ok := a.keyword("round"); ok {
			var hs []Length
			for !a.done() {
				l, ok := parseLengthCV(a.peek(), fPct)
				if !ok {
					break
				}
				a.i++
				hs = append(hs, l)
			}
			if len(hs) == 0 || len(hs) > 4 {
				return false
			}
			hs = expandBox(hs)
			vs := hs
			if a.delim("/") {
				vs = nil
				for !a.done() {
					l, ok := parseLengthCV(a.peek(), fPct)
					if !ok {
						return false
					}
					a.i++
					vs = append(vs, l)
				}
				if len(vs) == 0 || len(vs) > 4 {
					return false
				}
				vs = expandBox(vs)
			}
			for i := 0; i < 4; i++ {
				s.radii[i] = [2]Length{hs[i], vs[i]}
			}
			s.hasRadii = true
		}
		return true
	}
	switch name {
	case "inset":
		s.Kind = ShapeInset
		for !a.done() && len(s.args) < 4 {
			l, ok := parseLengthCV(a.peek(), fNeg|fPct)
			if !ok {
				break
			}
			a.i++
			s.args = append(s.args, l)
		}
		if len(s.args) == 0 {
			return false
		}
		s.args = expandBox(s.args)
		if !parseRound() {
			return false
		}
	case "circle", "ellipse":
		s.Kind = ShapeCircle
		n := 1
		if name == "ellipse" {
			s.Kind = ShapeEllipse
			n = 2
		}
		for len(s.args) < n && !a.done() && !a.peekIdent("at") {
			r, ok := radius()
			if !ok {
				return false
			}
			s.args = append(s.args, r)
		}
		if len(s.args) != 0 && len(s.args) != n {
			return false
		}
		for len(s.args) < n {
			s.args = append(s.args, LengthAuto)
		}
		if _, ok := a.keyword("at"); ok {
			pos, ok := parsePosition(a)
			if !ok {
				return false
			}
			s.center = pos
		}
	case "polygon":
		s.Kind = ShapePolygon
		parts := splitCommas(a.v)
		if len(parts) > 0 {
			fp := &vcur{v: trimWS(parts[0])}
			if k, ok := fp.keyword("nonzero", "evenodd"); ok && fp.done() {
				if k == "evenodd" {
					s.FillRule = FillRuleEvenodd
				}
				parts = parts[1:]
			}
		}
		for _, part := range parts {
			pp := &vcur{v: trimWS(part)}
			x, ok1 := parseLengthCV(pp.next(), fNeg|fPct)
			y, ok2 := parseLengthCV(pp.next(), fNeg|fPct)
			if !ok1 || !ok2 || !pp.done() {
				return false
			}
			s.points = append(s.points, x, y)
		}
		if len(s.points) == 0 {
			return false
		}
		a.i = len(a.v)
	case "path":
		s.Kind = ShapePath
		parts := splitCommas(a.v)
		if len(parts) == 2 {
			fp := &vcur{v: trimWS(parts[0])}
			k, ok := fp.keyword("nonzero", "evenodd")
			if !ok || !fp.done() {
				return false
			}
			if k == "evenodd" {
				s.FillRule = FillRuleEvenodd
			}
			parts = parts[1:]
		}
		sp := trimWS(parts[0])
		if len(sp) != 1 || sp[0].Type != StringToken {
			return false
		}
		s.Path = sp[0].Value
		a.i = len(a.v)
	case "rect", "xywh":
		// approximate as inset of the reference box
		s.Kind = ShapeInset
		var vals []Length
		for !a.done() {
			if a.peekIdent("round") {
				break
			}
			if a.peekIdent("auto") {
				a.i++
				vals = append(vals, LengthAuto)
				continue
			}
			l, ok := parseLengthCV(a.peek(), fNeg|fPct)
			if !ok {
				return false
			}
			a.i++
			vals = append(vals, l)
		}
		if len(vals) != 4 {
			return false
		}
		if name == "rect" {
			// rect(top right bottom left) edges from top-left: convert right/bottom to insets
			s.args = []Length{vals[0], edgeOffset(vals[1], true), edgeOffset(vals[2], true), vals[3]}
		} else {
			// xywh(x y w h)
			s.args = []Length{vals[1], Length{Unit: UnitCalc, Calc: &CalcNode{Op: CalcSum, Args: []*CalcNode{
				{Op: CalcValue, Value: 100, Unit: UnitPercent},
				{Op: CalcNegate, Args: []*CalcNode{lengthToCalc(vals[0])}},
				{Op: CalcNegate, Args: []*CalcNode{lengthToCalc(vals[2])}}}}},
				Length{Unit: UnitCalc, Calc: &CalcNode{Op: CalcSum, Args: []*CalcNode{
					{Op: CalcValue, Value: 100, Unit: UnitPercent},
					{Op: CalcNegate, Args: []*CalcNode{lengthToCalc(vals[1])}},
					{Op: CalcNegate, Args: []*CalcNode{lengthToCalc(vals[3])}}}}}, vals[0]}
		}
		for i := range s.args {
			if s.args[i].Unit == UnitAuto {
				s.args[i] = Px(0)
			}
		}
		if !parseRound() {
			return false
		}
	default:
		return false
	}
	return a.done()
}

func expandBox(v []Length) []Length {
	switch len(v) {
	case 1:
		return []Length{v[0], v[0], v[0], v[0]}
	case 2:
		return []Length{v[0], v[1], v[0], v[1]}
	case 3:
		return []Length{v[0], v[1], v[2], v[1]}
	}
	return v[:4]
}

func computeShape(cx *computeCtx, v any) any {
	s := v.(specShape)
	out := s.BasicShape
	out.URL = cx.resolveURL(s.URL)
	for _, l := range s.args {
		out.Args = append(out.Args, cx.length(l))
	}
	for _, l := range s.points {
		out.Points = append(out.Points, cx.length(l))
	}
	out.Center = s.center.compute(cx)
	if s.hasRadii {
		for i := 0; i < 4; i++ {
			out.Radii[i] = Radius{cx.length(s.radii[i][0]), cx.length(s.radii[i][1])}
		}
	} else {
		for i := 0; i < 4; i++ {
			out.Radii[i] = Radius{Px(0), Px(0)}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// transitions & animations

func timingItem(p *vcur) (TimingFunction, bool) {
	c := p.peek()
	if c == nil {
		return TimingFunction{}, false
	}
	if c.Type == IdentToken {
		k := asciiLower(c.Value)
		m := map[string]TimingFunction{"linear": EaseLinear, "ease": Ease, "ease-in": EaseIn, "ease-out": EaseOut,
			"ease-in-out": EaseInOut, "step-start": {Kind: TimingSteps, Steps: 1, StepPos: StepJumpStart, Spelled: true},
			"step-end": {Kind: TimingSteps, Steps: 1, StepPos: StepJumpEnd}}
		if t, ok := m[k]; ok {
			p.i++
			return t, true
		}
		return TimingFunction{}, false
	}
	if c.Type != FunctionToken {
		return TimingFunction{}, false
	}
	args := splitCommas(c.Children)
	switch asciiLower(c.Value) {
	case "cubic-bezier":
		if len(args) != 4 {
			return TimingFunction{}, false
		}
		var v [4]float64
		for i, a := range args {
			a = trimWS(a)
			if len(a) != 1 {
				return TimingFunction{}, false
			}
			x, ok := parseNumberCV(&a[0])
			if !ok {
				return TimingFunction{}, false
			}
			v[i] = x
		}
		if v[0] < 0 || v[0] > 1 || v[2] < 0 || v[2] > 1 {
			return TimingFunction{}, false
		}
		p.i++
		return TimingFunction{Kind: TimingCubicBezier, X1: v[0], Y1: v[1], X2: v[2], Y2: v[3], Spelled: true}, true
	case "steps":
		if len(args) < 1 || len(args) > 2 {
			return TimingFunction{}, false
		}
		a := trimWS(args[0])
		if len(a) != 1 {
			return TimingFunction{}, false
		}
		n, ok := parseIntegerCV(&a[0])
		if !ok || n < 1 {
			return TimingFunction{}, false
		}
		t := TimingFunction{Kind: TimingSteps, Steps: n}
		if len(args) == 2 {
			b := &vcur{v: trimWS(args[1])}
			k, ok := b.keyword("jump-start", "jump-end", "jump-none", "jump-both", "start", "end")
			if !ok || !b.done() {
				return TimingFunction{}, false
			}
			t.StepPos = map[string]int{"jump-start": StepJumpStart, "start": StepJumpStart, "jump-end": StepJumpEnd,
				"end": StepJumpEnd, "jump-none": StepJumpNone, "jump-both": StepJumpBoth}[k]
			if t.StepPos == StepJumpNone && n < 2 {
				return TimingFunction{}, false
			}
			t.Spelled = k == "start"
		}
		p.i++
		return t, true
	case "linear":
		t := TimingFunction{Kind: TimingLinear}
		for _, a := range args {
			ap := &vcur{v: trimWS(a)}
			out, ok := parseNumberCV(ap.next())
			if !ok {
				return TimingFunction{}, false
			}
			var ins []float64
			for !ap.done() {
				c := ap.next()
				if c.Type != PercentageToken {
					return TimingFunction{}, false
				}
				ins = append(ins, c.Num/100)
			}
			if len(ins) > 2 {
				return TimingFunction{}, false
			}
			if len(ins) == 0 {
				t.Points = append(t.Points, LinearStop{Output: out, Input: math.NaN()})
			}
			for _, in := range ins {
				t.Points = append(t.Points, LinearStop{Output: out, Input: in})
			}
		}
		if len(t.Points) < 2 {
			return TimingFunction{}, false
		}
		fixLinearInputs(t.Points)
		p.i++
		return t, true
	}
	return TimingFunction{}, false
}

func fixLinearInputs(pts []LinearStop) {
	if math.IsNaN(pts[0].Input) {
		pts[0].Input = 0
	}
	if n := len(pts); math.IsNaN(pts[n-1].Input) {
		pts[n-1].Input = 1
	}
	maxSoFar := pts[0].Input
	for i := range pts {
		if !math.IsNaN(pts[i].Input) {
			if pts[i].Input < maxSoFar {
				pts[i].Input = maxSoFar
			}
			maxSoFar = pts[i].Input
		}
	}
	for i := 0; i < len(pts); i++ {
		if math.IsNaN(pts[i].Input) {
			j := i
			for j < len(pts) && math.IsNaN(pts[j].Input) {
				j++
			}
			a, b := pts[i-1].Input, pts[j].Input
			n := j - i + 1
			for k := i; k < j; k++ {
				pts[k].Input = a + (b-a)*float64(k-i+1)/float64(n)
			}
			i = j
		}
	}
}

func timeItem(min float64) func(p *vcur) (float64, bool) {
	return func(p *vcur) (float64, bool) {
		t, ok := parseTimeCV(p.peek())
		if !ok || t < min {
			return 0, false
		}
		p.i++
		return t, true
	}
}

func transitionPropertyItem(p *vcur) (string, bool) {
	c := p.peek()
	if c == nil || c.Type != IdentToken {
		return "", false
	}
	k := asciiLower(c.Value)
	if isWideKeyword(k) && k != "default" {
		return "", false
	}
	p.i++
	if k == "all" || k == "none" {
		return k, true
	}
	if isCustomPropertyName(c.Value) {
		return c.Value, true
	}
	return k, true
}

func transitionPropertyP(p *vcur) (any, bool) {
	v, ok := listP(transitionPropertyItem)(p)
	if !ok {
		return nil, false
	}
	l := v.([]string)
	if len(l) > 1 {
		for _, x := range l {
			if x == "none" {
				return nil, false
			}
		}
	}
	return l, true
}

func animationNameItem(p *vcur) (string, bool) {
	c := p.peek()
	if c == nil {
		return "", false
	}
	if c.Type == StringToken {
		p.i++
		return c.Value, true
	}
	if c.Type == IdentToken {
		if strings.EqualFold(c.Value, "none") {
			p.i++
			return "none", true
		}
		n, ok := customIdentCV(c)
		if ok {
			p.i++
		}
		return n, ok
	}
	return "", false
}

func iterationItem(p *vcur) (float64, bool) {
	if _, ok := p.keyword("infinite"); ok {
		return math.Inf(1), true
	}
	return numberItem(p, 0)
}

func durationItem(p *vcur) (float64, bool) {
	if _, ok := p.keyword("auto"); ok {
		return 0, true
	}
	return timeItem(0)(p)
}

// ---------------------------------------------------------------------------
// misc

func willChangeP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return WillChange(nil), true
	}
	v, ok := listP(func(p *vcur) (string, bool) {
		c := p.peek()
		if c == nil || c.Type != IdentToken {
			return "", false
		}
		k := asciiLower(c.Value)
		if k == "auto" || k == "will-change" || k == "none" || isWideKeyword(k) {
			return "", false
		}
		p.i++
		return k, true
	})(p)
	if !ok {
		return nil, false
	}
	return WillChange(v.([]string)), true
}

func containP(p *vcur) (any, bool) {
	if k, ok := p.keyword("none", "strict", "content"); ok {
		switch k {
		case "strict":
			return ContainSize | ContainLayout | ContainStyle | ContainPaint, true
		case "content":
			return ContainLayout | ContainStyle | ContainPaint, true
		}
		return Containment(0), true
	}
	var c Containment
	for !p.done() {
		k, ok := p.keyword("size", "inline-size", "layout", "style", "paint")
		if !ok {
			return nil, false
		}
		bit := map[string]Containment{"size": ContainSize, "inline-size": ContainInlineSize, "layout": ContainLayout, "style": ContainStyle, "paint": ContainPaint}[k]
		if c&bit != 0 {
			return nil, false
		}
		c |= bit
	}
	if c == 0 || c&ContainSize != 0 && c&ContainInlineSize != 0 {
		return nil, false
	}
	return c, true
}

func containerNameP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return []string(nil), true
	}
	var out []string
	for !p.done() {
		c := p.peek()
		if c.Type == DelimToken && c.Value == "/" {
			break // container shorthand separator
		}
		n, ok := customIdentCV(c, "none", "and", "or", "not")
		if !ok {
			return nil, false
		}
		p.i++
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func intOrAutoP(kw string, min int) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword(kw); ok {
			return IntOrAuto{Auto: true}, true
		}
		v, ok := parseIntegerCV(p.peek())
		if !ok || v < min {
			return nil, false
		}
		p.i++
		return IntOrAuto{Value: v}, true
	}
}

func touchActionP(p *vcur) (any, bool) {
	if k, ok := p.keyword("auto", "none", "manipulation"); ok {
		return TouchActions(k), true
	}
	var words []string
	for !p.done() {
		k, ok := p.keyword("pan-x", "pan-left", "pan-right", "pan-y", "pan-up", "pan-down", "pinch-zoom")
		if !ok {
			return nil, false
		}
		words = append(words, k)
	}
	if len(words) == 0 {
		return nil, false
	}
	return TouchActions(strings.Join(words, " ")), true
}

func aspectRatioP(p *vcur) (any, bool) {
	var a AspectRatio
	gotAuto, gotRatio := false, false
	for !p.done() {
		if !gotAuto {
			if _, ok := p.keyword("auto"); ok {
				a.Auto, gotAuto = true, true
				continue
			}
		}
		if !gotRatio {
			w, ok := parseNumberCV(p.peek())
			if !ok || w < 0 {
				return nil, false
			}
			p.i++
			h := 1.0
			if p.delim("/") {
				h, ok = parseNumberCV(p.peek())
				if !ok || h < 0 {
					return nil, false
				}
				p.i++
			}
			a.W, a.H = w, h
			if w > 0 && h > 0 {
				a.Ratio = w / h
			}
			gotRatio = true
			continue
		}
		return nil, false
	}
	if !gotAuto && !gotRatio {
		return nil, false
	}
	if !gotRatio {
		a.Auto = true
	}
	return a, true
}

func zoomP(p *vcur) (any, bool) {
	if _, ok := p.keyword("normal", "reset"); ok {
		return 1.0, true
	}
	v, ok := parseNumberOrPercentCV(p.peek())
	if !ok || v < 0 {
		return nil, false
	}
	p.i++
	if v == 0 {
		v = 1
	}
	return v, true
}

func pathP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return "", true
	}
	c := p.peek()
	if c == nil || !c.IsFunction("path") {
		return nil, false
	}
	a := trimWS(c.Children)
	if len(a) != 1 || a[0].Type != StringToken {
		return nil, false
	}
	p.i++
	return a[0].Value, true
}

type specRadius struct{ h, v Length }

func radiusP(p *vcur) (any, bool) {
	h, ok := parseLengthCV(p.peek(), fPct)
	if !ok {
		return nil, false
	}
	p.i++
	v := h
	if c := p.peek(); c != nil {
		if v, ok = parseLengthCV(c, fPct); !ok {
			return nil, false
		}
		p.i++
	}
	return specRadius{h, v}, true
}

func computeRadius(cx *computeCtx, v any) any {
	s := v.(specRadius)
	return Radius{cx.length(s.h), cx.length(s.v)}
}

func boxFourP(item func(p *vcur) (Length, bool)) func(p *vcur) ([4]Length, bool) {
	return func(p *vcur) ([4]Length, bool) {
		var v []Length
		for !p.done() && len(v) < 4 {
			c := p.peek()
			if c.Type == DelimToken {
				break
			}
			l, ok := item(p)
			if !ok {
				break
			}
			v = append(v, l)
		}
		if len(v) == 0 {
			return [4]Length{}, false
		}
		e := expandBox(v)
		return [4]Length{e[0], e[1], e[2], e[3]}, true
	}
}

func numOrLengthItem(allowAuto, allowPct bool) func(p *vcur) (Length, bool) {
	return func(p *vcur) (Length, bool) {
		c := p.peek()
		if c == nil {
			return Length{}, false
		}
		if allowAuto && c.Type == IdentToken && strings.EqualFold(c.Value, "auto") {
			p.i++
			return LengthAuto, true
		}
		if c.Type == NumberToken {
			if c.Num < 0 {
				return Length{}, false
			}
			p.i++
			return Length{Value: c.Num, Unit: UnitNumber}, true
		}
		f := numFlags(0)
		if allowPct {
			f = fPct
		}
		l, ok := parseLengthCV(c, f|fNoZeroNum)
		if !ok {
			return Length{}, false
		}
		p.i++
		return l, true
	}
}

type specBorderImageSlice struct {
	v    [4]Length
	fill bool
}

func borderImageSliceItem(p *vcur) (specBorderImageSlice, bool) {
	var s specBorderImageSlice
	if _, ok := p.keyword("fill"); ok {
		s.fill = true
	}
	var v []Length
	for !p.done() && len(v) < 4 {
		c := p.peek()
		if c.Type == NumberToken && c.Num >= 0 {
			p.i++
			v = append(v, Length{Value: c.Num, Unit: UnitNumber})
			continue
		}
		if c.Type == PercentageToken && c.Num >= 0 {
			p.i++
			v = append(v, Pct(c.Num))
			continue
		}
		break
	}
	if len(v) == 0 {
		return s, false
	}
	if !s.fill {
		if _, ok := p.keyword("fill"); ok {
			s.fill = true
		}
	}
	e := expandBox(v)
	s.v = [4]Length{e[0], e[1], e[2], e[3]}
	return s, true
}

func borderImageRepeatItem(p *vcur) ([2]BorderImageRepeat, bool) {
	item := enumItem[BorderImageRepeat](borderImageRepeatNames, nil)
	a, ok := item(p)
	if !ok {
		return [2]BorderImageRepeat{}, false
	}
	b := a
	if v, ok := item(p); ok {
		b = v
	}
	return [2]BorderImageRepeat{a, b}, true
}

func computeBox4(cx *computeCtx, v any) any {
	b := v.([4]Length)
	for i := range b {
		if b[i].Unit != UnitNumber && b[i].Unit != UnitAuto {
			b[i] = cx.length(b[i])
		}
	}
	return b
}

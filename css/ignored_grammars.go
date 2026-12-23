package css

import "strings"

// Grammars for properties that are parsed but have no effect (ignoredProp
// with no parser accepted any value). Each parser validates the property's
// grammar and returns the canonical specified serialization as a string;
// specifiedLonghandString uses it when the propDef has specCanon set.

func defineIgnoredGrammars() {
	set := func(name string, f parseFn) {
		if d := propByName[name]; d != nil {
			d.parse = f
			d.specCanon = true
		}
	}
	set("scrollbar-gutter", scrollbarGutterP)
	set("scroll-snap-type", scrollSnapTypeP)
	set("scroll-snap-align", scrollSnapAlignP)
	set("scroll-snap-stop", oneKeywordP("normal", "always", "before")) // before: tentative (Scroll Snap 2)
	set("field-sizing", oneKeywordP("fixed", "content"))
	set("overflow-anchor", oneKeywordP("auto", "none"))
	set("ruby-position", rubyPositionP)
	set("ruby-align", oneKeywordP("start", "center", "space-between", "space-around"))
	set("text-size-adjust", textSizeAdjustP)
	set("hyphenate-character", hyphenateCharacterP)
	set("view-transition-name", viewTransitionNameP)
	set("view-transition-class", viewTransitionClassP)
	set("page", pageP)
	set("text-spacing-trim", oneKeywordP("normal", "auto", "space-all", "space-first", "trim-all", "trim-both", "trim-start"))
	set("text-autospace", textAutospaceP)
	set("font-language-override", fontLanguageOverrideP)
	set("text-emphasis-position", textEmphasisPositionP)
}

// rawCanon marks a parse result whose canonical form is the input tokens
// (used where a value contains functions such as calc()).
type rawCanon struct{}

// oneKeywordP accepts exactly one of the keywords.
func oneKeywordP(kws ...string) parseFn {
	return func(p *vcur) (any, bool) {
		k, ok := p.keyword(kws...)
		return k, ok
	}
}

// keywordsOnly reads the remaining tokens as lowercased identifiers; ok is
// false if any token is not an identifier or there are more than max.
func keywordsOnly(p *vcur, max int) ([]string, bool) {
	var out []string
	for !p.done() {
		c := p.next()
		if c.Type != IdentToken || len(out) == max {
			return nil, false
		}
		out = append(out, asciiLower(c.Value))
	}
	return out, len(out) > 0
}

// scrollbar-gutter: auto | stable && both-edges?
func scrollbarGutterP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 2)
	if !ok {
		return nil, false
	}
	switch {
	case len(ks) == 1 && (ks[0] == "auto" || ks[0] == "stable"):
		return ks[0], true
	case len(ks) == 2 && (ks[0] == "stable" && ks[1] == "both-edges" || ks[0] == "both-edges" && ks[1] == "stable"):
		return "stable both-edges", true
	}
	return nil, false
}

// scroll-snap-type: none | [ x | y | block | inline | both ]
// [ mandatory | proximity ]?
func scrollSnapTypeP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return "none", true
	}
	axis, ok := p.keyword("x", "y", "block", "inline", "both", "pair") // pair: tentative
	if !ok {
		return nil, false
	}
	if s, ok := p.keyword("mandatory", "proximity"); ok && s == "mandatory" {
		return axis + " mandatory", true
	}
	return axis, true
}

// scroll-snap-align: [ none | start | end | center ]{1,2}
func scrollSnapAlignP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 2)
	if !ok {
		return nil, false
	}
	for _, k := range ks {
		if k != "none" && k != "start" && k != "end" && k != "center" {
			return nil, false
		}
	}
	if len(ks) == 2 && ks[0] == ks[1] {
		ks = ks[:1]
	}
	return strings.Join(ks, " "), true
}

// ruby-position: [ alternate || [ over | under ] ] | inter-character
func rubyPositionP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 2)
	if !ok {
		return nil, false
	}
	if len(ks) == 1 && ks[0] == "inter-character" {
		return ks[0], true
	}
	alt, side := false, ""
	for _, k := range ks {
		switch {
		case k == "alternate" && !alt:
			alt = true
		case (k == "over" || k == "under") && side == "":
			side = k
		default:
			return nil, false
		}
	}
	switch {
	case alt && side != "":
		return "alternate " + side, true
	case alt:
		return "alternate", true
	}
	return side, true
}

// text-size-adjust: none | auto | <percentage [0,inf]>
func textSizeAdjustP(p *vcur) (any, bool) {
	if k, ok := p.keyword("none", "auto"); ok {
		return k, true
	}
	c := p.next()
	if c == nil {
		return nil, false
	}
	if c.Type == PercentageToken {
		if c.Num < 0 {
			return nil, false
		}
		return rawCanon{}, true
	}
	if c.Type == FunctionToken && isMathFunction(asciiLower(c.Value)) && !containsDimension(c.Children, 0) {
		if l, ok := parseLengthCV(c, fPct); ok && (l.Unit == UnitCalc || l.Unit == UnitPercent) {
			return rawCanon{}, true
		}
	}
	return nil, false
}

// containsDimension reports a dimension token in v (bounded depth).
func containsDimension(v []ComponentValue, depth int) bool {
	if depth > 32 {
		return true
	}
	for i := range v {
		if v[i].Type == DimensionToken || containsDimension(v[i].Children, depth+1) {
			return true
		}
	}
	return false
}

// hyphenate-character: auto | <string>
func hyphenateCharacterP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return "auto", true
	}
	if c := p.next(); c != nil && c.Type == StringToken {
		return SerializeString(c.Value), true
	}
	return nil, false
}

// view-transition-name: none | auto | match-element | <custom-ident>
func viewTransitionNameP(p *vcur) (any, bool) {
	if k, ok := p.keyword("none", "auto", "match-element"); ok {
		return k, true
	}
	n, ok := customIdentCV(p.next(), "none", "auto", "match-element")
	return n, ok
}

// view-transition-class: none | <custom-ident>+
func viewTransitionClassP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return "none", true
	}
	var out []string
	for !p.done() {
		n, ok := customIdentCV(p.next(), "none")
		if !ok || len(out) == 64 {
			return nil, false
		}
		out = append(out, n)
	}
	return strings.Join(out, " "), len(out) > 0
}

// anchor-scope: none | all | <dashed-ident>#
func anchorScopeP(p *vcur) (any, bool) {
	if k, ok := p.keyword("none", "all"); ok {
		return k, true
	}
	var out []string
	for {
		c := p.next()
		if c == nil || c.Type != IdentToken || !strings.HasPrefix(c.Value, "--") || len(c.Value) < 3 {
			return nil, false
		}
		out = append(out, c.Value)
		if !p.comma() {
			break
		}
	}
	if !p.done() {
		return nil, false
	}
	return strings.Join(out, ", "), true
}

// page: auto | <custom-ident>
func pageP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return "auto", true
	}
	n, ok := customIdentCV(p.next(), "auto")
	return n, ok
}

// position-visibility: always | [ anchors-valid || anchors-visible ||
// no-overflow ], serialized in that order.
func positionVisibilityP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 3)
	if !ok {
		return nil, false
	}
	if len(ks) == 1 && ks[0] == "always" {
		return "always", true
	}
	order := []string{"anchors-valid", "anchors-visible", "no-overflow"}
	seen := make([]bool, len(order))
	for _, k := range ks {
		i := indexOf(order, k)
		if i < 0 || seen[i] {
			return nil, false
		}
		seen[i] = true
	}
	var out []string
	for i, k := range order {
		if seen[i] {
			out = append(out, k)
		}
	}
	return strings.Join(out, " "), true
}

// text-autospace: normal | auto | no-autospace |
// [ ideograph-alpha || ideograph-numeric || punctuation ] || [ insert | replace ]
func textAutospaceP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 4)
	if !ok {
		return nil, false
	}
	if len(ks) == 1 && (ks[0] == "normal" || ks[0] == "auto" || ks[0] == "no-autospace") {
		return ks[0], true
	}
	order := []string{"ideograph-alpha", "ideograph-numeric", "punctuation"}
	seen := make([]bool, len(order))
	mode := ""
	for _, k := range ks {
		if k == "insert" || k == "replace" {
			if mode != "" {
				return nil, false
			}
			mode = k
			continue
		}
		i := indexOf(order, k)
		if i < 0 || seen[i] {
			return nil, false
		}
		seen[i] = true
	}
	var out []string
	for i, k := range order {
		if seen[i] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	if mode != "" {
		out = append(out, mode)
	}
	return strings.Join(out, " "), true
}

// font-language-override: normal | <string> (an OpenType language tag: 1-4
// printable ASCII characters, trailing spaces dropped).
func fontLanguageOverrideP(p *vcur) (any, bool) {
	if _, ok := p.keyword("normal"); ok {
		return "normal", true
	}
	c := p.next()
	if c == nil || c.Type != StringToken || len(c.Value) == 0 || len(c.Value) > 4 {
		return nil, false
	}
	for i := 0; i < len(c.Value); i++ {
		if c.Value[i] < 0x20 || c.Value[i] > 0x7e {
			return nil, false
		}
	}
	t := strings.TrimRight(c.Value, " ")
	if t == "" {
		return nil, false
	}
	return SerializeString(t), true
}

// text-emphasis-position: auto | [ over | under ] && [ right | left ]?
// ("right" is the default and omitted).
func textEmphasisPositionP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 2)
	if !ok {
		return nil, false
	}
	if len(ks) == 1 && ks[0] == "auto" {
		return "auto", true
	}
	vert, side := "", ""
	for _, k := range ks {
		switch {
		case (k == "over" || k == "under") && vert == "":
			vert = k
		case (k == "left" || k == "right") && side == "":
			side = k
		default:
			return nil, false
		}
	}
	if vert == "" {
		return nil, false
	}
	if side == "left" {
		return vert + " left", true
	}
	return vert, true
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

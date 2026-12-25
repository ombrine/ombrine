package css

import "strings"

// Arbitrary substitution functions (css-values-5 §7): var(), env(), attr()
// and if(), substituted at computed-value time.
//
//   - attr(name type?, fallback?) reads an attribute of the element being
//     styled (the originating element for pseudo-elements). Without a type
//     (or with raw-string) the value is a <string>; with a unit or number
//     it must be a single <number-token>; with type(<syntax>) it is parsed
//     as component values, its own substitution functions are substituted,
//     and the result must match the syntax. Anything that fails takes the
//     fallback (or makes the property invalid at computed-value time).
//     attr() inside an attribute value naming an attribute that is already
//     being expanded is a cycle: every expansion above the repeated name
//     fails and the outermost one takes its fallback.
//   - if(cond: value; ...; else: value) picks the first branch whose
//     condition (style(), media(), supports(), combined with not/and/or)
//     holds; none makes the property invalid at computed-value time. A
//     condition is substituted (var() etc.) only when it is evaluated, and
//     a value only when its branch is taken, so unused branches create no
//     dependencies.
//
// attr() security: tokens an attr() produces are marked Tainted (they keep
// the mark through custom properties); a property value whose URL (url(),
// src(), image(), or an image-set() option's URL, resolution or type) has
// tainted tokens is invalid at computed-value time (taintedURL).
//
// Declarations using attr() or if() depend on the element (and media()
// on the viewport), so they are resolved without the per-declaration and
// per-set caches of var() (propDecl.elemDep). In custom properties their
// references are resolved on demand (computeCustom): a dependency exists
// only where a substitution actually happens.

const (
	maxAttrNesting = 32  // attr() expansions inside attribute values
	maxIfBranches  = 256 // branches of one if()
	maxBoolDepth   = 32  // nesting of not/and/or groups
)

// containsElemSubst reports whether v uses attr() or if().
func containsElemSubst(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return false
	}
	for i := range v {
		c := &v[i]
		if c.Type == FunctionToken && (strings.EqualFold(c.Value, "attr") || strings.EqualFold(c.Value, "if")) {
			return true
		}
		if len(c.Children) > 0 && containsElemSubst(c.Children, depth+1) {
			return true
		}
	}
	return false
}

// substCtx is the state of one substitution of a declaration value.
type substCtx struct {
	custom     customLookup
	budget     *int
	byteBudget *int
	reg        map[string]*PropertyRule
	e          *Engine     // media(); may be nil
	cx         *computeCtx // typed comparisons in style(); may be nil
	el         Element     // attr() source; nil: every attribute is missing
	parent     *CustomProps
	attrs      []string // attr() names being expanded
	cycle      int      // >= 0 while an attr() cycle unwinds to attrs[cycle]
	// sawTaint records that an if() condition read attr()-tainted data:
	// the branch it picks is tainted too
	sawTaint  bool
	condDepth int // nesting depth of the if() condition being evaluated
}

func newSubstCtx(e *Engine, custom customLookup, budget *int, cx *computeCtx, el Element, parent *CustomProps) *substCtx {
	bb := maxVarBytes
	sc := &substCtx{custom: custom, budget: budget, byteBudget: &bb, cx: cx, el: el, parent: parent, cycle: -1}
	if e != nil {
		sc.e = e
		sc.reg = e.registered
	}
	if el != nil && isNilElement(el) {
		sc.el = nil
	}
	return sc
}

// subst replaces the arbitrary substitution functions in v. It fails when
// one is invalid without usable fallback or the budget is exhausted.
func (sc *substCtx) subst(v []ComponentValue, depth int) ([]ComponentValue, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	out := make([]ComponentValue, 0, len(v))
	for i := range v {
		c := v[i]
		*sc.budget--
		if *sc.budget < 0 {
			return nil, false
		}
		if sc.byteBudget != nil {
			*sc.byteBudget -= len(c.Value) + len(c.Unit) + 1
			if *sc.byteBudget < 0 {
				return nil, false
			}
		}
		if c.Type == FunctionToken {
			var r []ComponentValue
			ok, handled := false, true
			switch asciiLower(c.Value) {
			case "var", "env":
				r, ok = sc.varFn(&c, depth)
			case "attr":
				r, ok = sc.attrFn(&c, depth)
			case "if":
				r, ok = sc.ifFn(&c, depth)
			default:
				handled = false
			}
			if handled {
				if !ok {
					return nil, false
				}
				out = append(out, r...)
				continue
			}
		}
		if len(c.Children) > 0 {
			ch, ok := sc.subst(c.Children, depth+1)
			if !ok {
				return nil, false
			}
			c.Children = ch
		}
		out = append(out, c)
	}
	return out, true
}

// varFn substitutes var() / env().
func (sc *substCtx) varFn(c *ComponentValue, depth int) ([]ComponentValue, bool) {
	isEnv := strings.EqualFold(c.Value, "env")
	args := c.Children
	j := 0
	for j < len(args) && args[j].Type == WhitespaceToken {
		j++
	}
	if j >= len(args) || args[j].Type != IdentToken {
		return nil, false
	}
	ref := args[j].Value
	j++
	for j < len(args) && args[j].Type == WhitespaceToken {
		j++
	}
	var fallback []ComponentValue
	hasFallback := false
	if j < len(args) {
		if args[j].Type != CommaToken {
			if isEnv {
				// env() may have integer indices; ignore
				for j < len(args) && args[j].Type != CommaToken {
					j++
				}
			}
			if j >= len(args) || args[j].Type != CommaToken {
				return nil, false
			}
		}
		fallback = args[j+1:]
		hasFallback = true
	}
	var val []ComponentValue
	found := false
	if !isEnv {
		if !isCustomPropertyName(ref) {
			return nil, false
		}
		val, found = sc.custom.get(ref)
	} else if s, ok := envDefaults[asciiLower(ref)]; ok {
		val, found = ParseComponentValues(s), true
	}
	if found {
		if depth+cvTreeDepth(val, 0) > maxCVDepth {
			return nil, false
		}
		toks, bytes := countTokensAndBytes(val, 0)
		*sc.budget -= toks
		if *sc.budget < 0 {
			return nil, false
		}
		if sc.byteBudget != nil {
			*sc.byteBudget -= bytes
			if *sc.byteBudget < 0 {
				return nil, false
			}
		}
		return val, true
	}
	if !hasFallback {
		return nil, false
	}
	fb, ok := sc.subst(fallback, depth+1)
	if !ok {
		return nil, false
	}
	return trimWS(fb), true
}

// ---------------------------------------------------------------------------
// attr()

type attrKind uint8

const (
	attrRaw attrKind = iota
	attrNumber
	attrUnit
	attrType
)

type attrSpec struct {
	name string
	kind attrKind
	unit string // attrUnit: the dimension unit, or "%"
	syn  *cssSyntax
	// explicit: raw-string was written (a missing attribute then has no
	// empty-string default)
	explicit bool
}

// splitFirstComma splits v at its first top-level comma.
func splitFirstComma(v []ComponentValue) (head, rest []ComponentValue, comma bool) {
	for i := range v {
		if v[i].Type == CommaToken {
			return v[:i], v[i+1:], true
		}
	}
	return v, nil, false
}

// parseAttrHead parses "<attr-name> <attr-type>?".
func parseAttrHead(v []ComponentValue) (attrSpec, bool) {
	var s attrSpec
	p := &vcur{v: trimWS(v)}
	c := p.next()
	if c == nil {
		return s, false
	}
	// [ <ident-token>? '|' ]? <ident-token>: only the null namespace is
	// supported ("|name" is "name"); other prefixes never match
	if c.Delim('|') {
		if p.i >= len(p.v) || p.v[p.i].Type != IdentToken {
			return s, false
		}
		c = &p.v[p.i]
		p.i++
	} else if c.Type == IdentToken && p.i < len(p.v) && p.v[p.i].Delim('|') {
		return s, false
	}
	if c.Type != IdentToken {
		return s, false
	}
	s.name = c.Value
	t := p.next()
	if t == nil {
		return s, true
	}
	switch {
	case t.Type == FunctionToken && strings.EqualFold(t.Value, "type"):
		syn, ok := parseCSSSyntax(t.Children)
		if !ok || syn.hasURL {
			return s, false
		}
		s.kind, s.syn = attrType, syn
	case t.Type == IdentToken && strings.EqualFold(t.Value, "raw-string"):
		s.kind, s.explicit = attrRaw, true
	case t.Type == IdentToken && strings.EqualFold(t.Value, "number"):
		s.kind = attrNumber
	case t.Type == IdentToken:
		u, ok := unitNames[asciiLower(t.Value)]
		if !ok || u.cat() == catInvalid || u.cat() == catKeyword || u.cat() == catNumber {
			return s, false
		}
		s.kind, s.unit = attrUnit, asciiLower(t.Value)
	case t.Delim('%'):
		s.kind, s.unit = attrUnit, "%"
	default:
		return s, false
	}
	if p.next() != nil {
		return s, false
	}
	return s, true
}

func (sc *substCtx) attrFallback(fb []ComponentValue, has bool, depth int) ([]ComponentValue, bool) {
	if !has {
		return nil, false
	}
	fb = unwrapBraces(fb)
	r, ok := sc.subst(fb, depth+1)
	if !ok {
		return nil, false
	}
	return trimWS(r), true
}

// attrFn substitutes attr().
func (sc *substCtx) attrFn(c *ComponentValue, depth int) ([]ComponentValue, bool) {
	head, fb, hasFB := splitFirstComma(c.Children)
	// substitution functions in the name and type are substituted first
	head, ok := sc.subst(head, depth+1)
	if !ok {
		return nil, false
	}
	for i := range head {
		if head[i].Type == CommaToken {
			return nil, false
		}
	}
	spec, ok := parseAttrHead(head)
	if !ok {
		return sc.attrFallback(fb, hasFB, depth)
	}
	for i, n := range sc.attrs {
		if strings.EqualFold(n, spec.name) {
			// cycle: unwind to the expansion of n, which takes its fallback
			if sc.cycle < 0 || i < sc.cycle {
				sc.cycle = i
			}
			return nil, false
		}
	}
	var val string
	found := false
	if sc.el != nil {
		val, found = attrValue(sc.el, spec.name)
	}
	if !found {
		if spec.kind == attrRaw && !spec.explicit && !hasFB {
			// a raw-string attr() defaults to the empty string
			return []ComponentValue{{Token: Token{Type: StringToken, Tainted: true}}}, true
		}
		return sc.attrFallback(fb, hasFB, depth)
	}
	*sc.budget -= len(val) / 4
	if *sc.budget < 0 {
		return nil, false
	}
	switch spec.kind {
	case attrRaw:
		return []ComponentValue{{Token: Token{Type: StringToken, Value: val, Tainted: true}}}, true
	case attrNumber, attrUnit:
		toks := trimWS(ParseComponentValues(val))
		if len(toks) != 1 || toks[0].Type != NumberToken {
			return sc.attrFallback(fb, hasFB, depth)
		}
		t := toks[0].Token
		t.Tainted = true
		if spec.kind == attrUnit {
			if spec.unit == "%" {
				t.Type = PercentageToken
			} else {
				t.Type, t.Unit = DimensionToken, spec.unit
			}
		}
		return []ComponentValue{{Token: t}}, true
	}
	if len(sc.attrs) >= maxAttrNesting {
		return nil, false
	}
	idx := len(sc.attrs)
	sc.attrs = append(sc.attrs, spec.name)
	r, ok := sc.subst(ParseComponentValues(val), depth+1)
	sc.attrs = sc.attrs[:idx]
	if sc.cycle >= 0 {
		if sc.cycle < idx {
			return nil, false
		}
		sc.cycle = -1
		return sc.attrFallback(fb, hasFB, depth)
	}
	if !ok {
		return sc.attrFallback(fb, hasFB, depth)
	}
	r = trimWS(r)
	if !validDeclValue(r) {
		return sc.attrFallback(fb, hasFB, depth)
	}
	if spec.syn.universal {
		if len(r) == 0 {
			return sc.attrFallback(fb, hasFB, depth)
		}
	} else if !spec.syn.match(r, sc.cx) {
		return sc.attrFallback(fb, hasFB, depth)
	}
	r = taintCopy(r, 0)
	if !spec.syn.universal {
		lowerUnits(r, 0) // typed values serialize canonically (3EM is 3em)
	}
	return r, true
}

// lowerUnits ASCII-lowercases the units of the dimensions in v (in place).
func lowerUnits(v []ComponentValue, depth int) {
	if depth > maxCVDepth {
		return
	}
	for i := range v {
		if v[i].Type == DimensionToken {
			v[i].Unit = asciiLower(v[i].Unit)
		}
		lowerUnits(v[i].Children, depth+1)
	}
}

// unwrapBraces returns the contents of an argument written as a {} block
// (css-values-5 comma-containing productions), else v.
func unwrapBraces(v []ComponentValue) []ComponentValue {
	if t := trimWS(v); len(t) == 1 && t[0].Type == LeftBraceToken {
		return t[0].Children
	}
	return v
}

// validSubstArgs reports whether the attr() functions in v are well-formed
// enough to be kept as a specified value: the attribute name is present
// and a fallback containing a {} block is just that block.
func validSubstArgs(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return true
	}
	for i := range v {
		c := &v[i]
		if c.Type == FunctionToken && strings.EqualFold(c.Value, "attr") {
			head, fb, has := splitFirstComma(c.Children)
			// the attribute name (or a substitution producing it) must be there
			if h := trimWS(head); len(h) == 0 || h[0].Type != IdentToken && h[0].Type != FunctionToken && !h[0].Delim('|') && !h[0].Delim('*') {
				return false
			}
			if has {
				t := trimWS(fb)
				for k := range t {
					if t[k].Type == LeftBraceToken && len(t) != 1 {
						return false
					}
				}
			}
		}
		if len(c.Children) > 0 && !validSubstArgs(c.Children, depth+1) {
			return false
		}
	}
	return true
}

// attrValue reads attribute name in the null namespace (HTML elements in
// HTML documents match it ASCII case-insensitively).
func attrValue(el Element, name string) (string, bool) {
	if ae, ok := el.(AttrNSElement); ok {
		if isHTML(el) {
			name = asciiLower(name)
		}
		return ae.AttrNS("", name)
	}
	return el.Attr(name)
}

// validDeclValue reports whether v can be a <declaration-value>: no bad
// tokens, unmatched closing brackets, top-level semicolons or "!".
func validDeclValue(v []ComponentValue) bool {
	for i := range v {
		switch v[i].Type {
		case BadStringToken, BadURLToken, RightParenToken, RightBracketToken, RightBraceToken, SemicolonToken:
			return false
		case DelimToken:
			if v[i].Value == "!" {
				return false
			}
		}
	}
	return true
}

// taintCopy returns a deep copy of v with every token marked Tainted.
func taintCopy(v []ComponentValue, depth int) []ComponentValue {
	out := make([]ComponentValue, len(v))
	copy(out, v)
	for i := range out {
		out[i].Tainted = true
		if len(out[i].Children) > 0 && depth < maxCVDepth {
			out[i].Children = taintCopy(out[i].Children, depth+1)
		}
	}
	return out
}

func anyTainted(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return true // fail closed past maxCVDepth
	}
	for i := range v {
		if v[i].Tainted || len(v[i].Children) > 0 && anyTainted(v[i].Children, depth+1) {
			return true
		}
	}
	return false
}

// taintedURL reports whether attr()-tainted tokens in a property value end
// up in a URL or select an image-set() option (css-values-5 attr()
// security).
func taintedURL(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return true // fail closed past maxCVDepth
	}
	for i := range v {
		c := &v[i]
		switch c.Type {
		case URLToken:
			if c.Tainted {
				return true
			}
		case FunctionToken:
			switch asciiLower(c.Value) {
			case "url", "src", "image", "-webkit-image":
				if c.Tainted || anyTainted(c.Children, depth+1) {
					return true
				}
				continue
			case "image-set", "-webkit-image-set":
				if c.Tainted || taintedSetOption(c.Children, depth+1) {
					return true
				}
				continue
			}
		}
		if len(c.Children) > 0 && taintedURL(c.Children, depth+1) {
			return true
		}
	}
	return false
}

// taintedSetOption reports tainted tokens in image-set() arguments outside
// the generated images (gradients) the options name.
func taintedSetOption(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return true // fail closed past maxCVDepth
	}
	for i := range v {
		c := &v[i]
		if c.Type == FunctionToken && !c.Tainted && strings.HasSuffix(asciiLower(c.Value), "gradient") {
			if taintedURL(c.Children, depth+1) {
				return true
			}
			continue
		}
		if c.Tainted || len(c.Children) > 0 && taintedSetOption(c.Children, depth+1) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// <syntax> (css-properties-values-api) for attr() type()

type syntaxComp struct {
	typ   string // data type name ("length"), or "" for a keyword
	ident string // keyword
	mult  byte   // 0, '+' or '#'
}

type cssSyntax struct {
	universal bool
	hasURL    bool
	comps     []syntaxComp
}

var syntaxTypes = map[string]bool{
	"length": true, "number": true, "percentage": true, "length-percentage": true, "color": true,
	"image": true, "url": true, "integer": true, "angle": true, "time": true, "resolution": true,
	"transform-function": true, "custom-ident": true, "transform-list": true, "string": true,
}

// parseCSSSyntax parses a syntax definition given as tokens (type(<length> | auto)).
func parseCSSSyntax(v []ComponentValue) (*cssSyntax, bool) {
	v = trimWS(v)
	if len(v) == 1 && v[0].Delim('*') {
		return &cssSyntax{universal: true}, true
	}
	s := &cssSyntax{}
	i := 0
	for {
		for i < len(v) && v[i].Type == WhitespaceToken {
			i++
		}
		if i >= len(v) || len(s.comps) > 64 {
			return nil, false
		}
		var comp syntaxComp
		switch {
		case v[i].Delim('<'):
			if i+2 >= len(v) || v[i+1].Type != IdentToken || !v[i+2].Delim('>') {
				return nil, false
			}
			name := v[i+1].Value
			if !syntaxTypes[name] {
				return nil, false
			}
			comp.typ = name
			if name == "url" {
				s.hasURL = true
			}
			i += 3
		case v[i].Type == IdentToken:
			if isWideKeyword(v[i].Value) {
				return nil, false
			}
			comp.ident = v[i].Value
			i++
		default:
			return nil, false
		}
		if i < len(v) && (v[i].Delim('+') || v[i].Delim('#')) {
			if comp.typ == "transform-list" {
				return nil, false
			}
			comp.mult = v[i].Value[0]
			i++
		}
		s.comps = append(s.comps, comp)
		for i < len(v) && v[i].Type == WhitespaceToken {
			i++
		}
		if i >= len(v) {
			return s, true
		}
		if !v[i].Delim('|') {
			return nil, false
		}
		i++
	}
}

// match reports whether v (trimmed) matches the syntax.
func (s *cssSyntax) match(v []ComponentValue, cx *computeCtx) bool {
	if s.universal {
		return true
	}
	if len(v) == 0 {
		return false
	}
	for _, c := range s.comps {
		if c.matchValue(v, cx) {
			return true
		}
	}
	return false
}

func (c syntaxComp) matchValue(v []ComponentValue, cx *computeCtx) bool {
	var items [][]ComponentValue
	switch {
	case c.mult == '#':
		items = splitCommas(v)
	case c.mult == '+' || c.typ == "transform-list":
		for i := range v {
			if v[i].Type != WhitespaceToken {
				items = append(items, v[i:i+1])
			}
		}
	default:
		items = [][]ComponentValue{v}
	}
	if len(items) == 0 {
		return false
	}
	for _, it := range items {
		it = trimWS(it)
		if len(it) != 1 || !c.matchOne(&it[0]) {
			return false
		}
	}
	return true
}

func mathCat(c *ComponentValue) (unitCat, bool) {
	if c.Type != FunctionToken || !isMathFunction(c.Value) {
		return 0, false
	}
	_, cat, ok := parseCalcFunc(c, nil)
	return cat, ok
}

func dimCat(c *ComponentValue) (unitCat, bool) {
	switch c.Type {
	case DimensionToken:
		u, ok := unitNames[asciiLower(c.Unit)]
		if !ok {
			return 0, false
		}
		return u.cat(), true
	case PercentageToken:
		return catPercent, true
	case NumberToken:
		return catNumber, true
	}
	return mathCat(c)
}

func (c syntaxComp) matchOne(v *ComponentValue) bool {
	if c.typ == "" {
		return v.Type == IdentToken && v.Value == c.ident
	}
	switch c.typ {
	case "custom-ident":
		_, ok := customIdentCV(v)
		return ok
	case "string":
		return v.Type == StringToken
	case "color":
		_, ok := parseColorCV(v)
		return ok
	case "image":
		p := &vcur{v: []ComponentValue{*v}}
		_, ok := parseImage(p)
		return ok && p.done()
	case "transform-function", "transform-list":
		_, ok := parseTransformFunc(v)
		return ok
	case "integer":
		if v.Type == NumberToken {
			return v.IsInt
		}
		cat, ok := mathCat(v)
		return ok && cat == catNumber
	case "length":
		if v.Type == NumberToken {
			return v.Num == 0
		}
	}
	cat, ok := dimCat(v)
	if !ok {
		return false
	}
	switch c.typ {
	case "length":
		return cat == catLength
	case "number":
		return cat == catNumber
	case "percentage":
		return cat == catPercent
	case "length-percentage":
		return cat == catLength || cat == catPercent || cat == catLengthPercent || v.Type == NumberToken && v.Num == 0
	case "angle":
		return cat == catAngle
	case "time":
		return cat == catTime
	case "resolution":
		return cat == catResolution
	}
	return false
}

// ---------------------------------------------------------------------------
// if()

// ifFn substitutes if().
func (sc *substCtx) ifFn(c *ComponentValue, depth int) ([]ComponentValue, bool) {
	type branch struct{ cond, val []ComponentValue }
	var parts [][]ComponentValue
	args := c.Children
	start := 0
	for i := 0; i <= len(args); i++ {
		if i == len(args) || args[i].Type == SemicolonToken {
			if len(parts) > maxIfBranches {
				return nil, false
			}
			parts = append(parts, args[start:i])
			start = i + 1
		}
	}
	if n := len(parts); n > 1 && len(trimWS(parts[n-1])) == 0 {
		parts = parts[:n-1] // trailing ";"
	}
	var brs []branch
	for _, part := range parts {
		if len(trimWS(part)) == 0 {
			return nil, false
		}
		colon := -1
		for k := range part {
			switch {
			case part[k].Type == ColonToken && colon < 0:
				colon = k
			case part[k].Delim('!'):
				return nil, false
			}
		}
		if colon < 0 {
			return nil, false
		}
		val := part[colon+1:]
		for len(val) > 0 && val[0].Type == WhitespaceToken {
			val = val[1:]
		}
		brs = append(brs, branch{cond: part[:colon], val: val})
	}
	if len(brs) == 0 {
		return nil, false
	}
	saw := sc.sawTaint
	sc.sawTaint = false
	defer func() { sc.sawTaint = sc.sawTaint || saw }()
	for _, b := range brs {
		if sc.ifCondition(b.cond, depth) {
			r, ok := sc.subst(b.val, depth+1)
			if ok && sc.sawTaint {
				r = taintCopy(r, 0)
			}
			return r, ok
		}
	}
	return nil, false // no branch: guaranteed-invalid
}

// ifCondition evaluates <if-condition>: else, or a boolean combination
// of style() / media() / supports() tests. Invalid conditions are false.
func (sc *substCtx) ifCondition(cond []ComponentValue, depth int) bool {
	v, ok := sc.substCond(cond, depth+1)
	if !ok {
		return false
	}
	v = trimWS(v)
	if len(v) == 1 && v[0].IsIdent("else") {
		return true
	}
	saved := sc.condDepth
	sc.condDepth = depth
	r, ok := evalBool(v, 0, sc.ifTest, nil)
	sc.condDepth = saved
	return ok && r == triTrue
}

// substCond substitutes an if() condition outside its style(), media()
// and supports() tests, whose arguments are substituted when evaluated
// (so that an invalid reference only makes its own test false).
func (sc *substCtx) substCond(v []ComponentValue, depth int) ([]ComponentValue, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	out := make([]ComponentValue, 0, len(v))
	for i := range v {
		c := v[i]
		switch {
		case c.Type == FunctionToken:
			switch asciiLower(c.Value) {
			case "style", "media", "supports":
			default:
				r, ok := sc.subst(v[i:i+1], depth)
				if !ok {
					return nil, false
				}
				if anyTainted(r, 0) {
					sc.sawTaint = true
				}
				out = append(out, r...)
				continue
			}
		case len(c.Children) > 0:
			ch, ok := sc.substCond(c.Children, depth+1)
			if !ok {
				return nil, false
			}
			c.Children = ch
		}
		out = append(out, c)
	}
	return out, true
}

// substTest substitutes the argument of an if() test (or one style
// feature); false when that fails.
func (sc *substCtx) substTest(v []ComponentValue) ([]ComponentValue, bool) {
	r, ok := sc.subst(v, sc.condDepth+1)
	if ok && anyTainted(r, 0) {
		sc.sawTaint = true
	}
	return r, ok
}

// evalBool evaluates <boolean-expr[T]>: "not X", "X [and X]*" or
// "X [or X]*", where X is a function test (fn), a parenthesized
// expression, a parenthesized test (paren, may be nil) or another
// parenthesized / function form (unknown). ok is false on a syntax error.
func evalBool(v []ComponentValue, depth int, fn func(*ComponentValue) tri, paren func([]ComponentValue) (tri, bool)) (tri, bool) {
	if depth > maxBoolDepth {
		return triUnknown, false
	}
	var items []*ComponentValue
	for i := range v {
		if v[i].Type != WhitespaceToken {
			items = append(items, &v[i])
		}
	}
	if len(items) == 0 {
		return triUnknown, false
	}
	group := func(c *ComponentValue) (tri, bool) {
		switch c.Type {
		case FunctionToken:
			return fn(c), true
		case LeftParenToken:
			if r, ok := evalBool(c.Children, depth+1, fn, paren); ok {
				return r, true
			}
			if paren != nil {
				if r, ok := paren(c.Children); ok {
					return r, true
				}
			}
			return triUnknown, true // <general-enclosed>
		}
		return triUnknown, false
	}
	if items[0].IsIdent("not") {
		if len(items) != 2 {
			return triUnknown, false
		}
		r, ok := group(items[1])
		if !ok {
			return triUnknown, false
		}
		switch r {
		case triTrue:
			return triFalse, true
		case triFalse:
			return triTrue, true
		}
		return triUnknown, true
	}
	res, ok := group(items[0])
	if !ok {
		return triUnknown, false
	}
	op := ""
	for k := 1; k < len(items); k += 2 {
		if items[k].Type != IdentToken || k+1 >= len(items) {
			return triUnknown, false
		}
		o := asciiLower(items[k].Value)
		if o != "and" && o != "or" || op != "" && o != op {
			return triUnknown, false
		}
		op = o
		r, ok := group(items[k+1])
		if !ok {
			return triUnknown, false
		}
		if op == "and" {
			switch {
			case res == triFalse || r == triFalse:
				res = triFalse
			case res == triUnknown || r == triUnknown:
				res = triUnknown
			}
		} else {
			switch {
			case res == triTrue || r == triTrue:
				res = triTrue
			case res == triUnknown || r == triUnknown:
				res = triUnknown
			default:
				res = triFalse
			}
		}
	}
	return res, true
}

// ifTest evaluates style(), media() and supports().
func (sc *substCtx) ifTest(c *ComponentValue) tri {
	switch asciiLower(c.Value) {
	case "style":
		return sc.styleQuery(c.Children)
	case "media":
		args, ok := sc.substTest(c.Children)
		if !ok {
			return triFalse
		}
		mq := ParseMediaQueryListCV([]ComponentValue{{Token: Token{Type: LeftParenToken}, Children: args}})
		if len(mq) == 0 {
			return triFalse
		}
		var env *MediaEnv
		if sc.e != nil {
			env = &sc.e.media
		}
		return boolTri(mq.Matches(env))
	case "supports":
		args, ok := sc.substTest(c.Children)
		if !ok {
			return triFalse
		}
		cond, ok := parseSupportsCondition([]ComponentValue{{Token: Token{Type: LeftParenToken}, Children: args}})
		return boolTri(ok && cond.Eval())
	}
	return triUnknown
}

// styleQuery evaluates the argument of style(): a style feature or a
// boolean combination of parenthesized ones. Invalid queries are false.
func (sc *substCtx) styleQuery(v []ComponentValue) tri {
	v = trimWS(v)
	if len(v) == 0 {
		return triFalse
	}
	if !v[0].IsIdent("not") && v[0].Type != LeftParenToken {
		r, ok := sc.styleFeature(v)
		if !ok {
			return triFalse
		}
		return r
	}
	r, ok := evalBool(v, 0, func(*ComponentValue) tri { return triUnknown }, sc.styleFeature)
	if !ok {
		return triFalse
	}
	return r
}

// styleFeature evaluates "--name", "--name: value" or a range
// ("a < b", "a <= b < c"); ok is false when v is not a style feature.
func (sc *substCtx) styleFeature(v []ComponentValue) (tri, bool) {
	v = trimWS(v)
	if len(v) == 0 {
		return triUnknown, false
	}
	if containsVar(v) {
		r, ok := sc.substTest(v)
		if !ok {
			return triFalse, true // an invalid reference: the feature is false
		}
		v = trimWS(r)
		if len(v) == 0 {
			return triUnknown, false
		}
	}
	for i := range v {
		if v[i].Delim('<') || v[i].Delim('>') || v[i].Delim('=') {
			return sc.styleRange(v)
		}
	}
	if v[0].Type != IdentToken {
		return triUnknown, false
	}
	name := v[0].Value
	rest := trimWS(v[1:])
	if len(rest) == 0 {
		if !isCustomPropertyName(name) {
			return triFalse, true
		}
		cur, has := sc.lookup(name)
		if r := sc.reg[name]; r != nil && r.HasInitial {
			return boolTri(has && !sc.sameValue(name, cur, r.InitialValue)), true
		}
		return boolTri(has), true
	}
	if rest[0].Type != ColonToken {
		return triUnknown, false
	}
	val := trimWS(rest[1:])
	for i := range val {
		if val[i].Delim('!') || val[i].Type == SemicolonToken {
			return triUnknown, false
		}
	}
	if !isCustomPropertyName(name) {
		return triFalse, true // only custom properties (as Chromium)
	}
	cur, has := sc.lookup(name)
	reg := sc.reg[name]
	g := parseGlobal(val)
	if g == gUnset {
		if reg != nil && !reg.Inherits {
			g = gInitial
		} else {
			g = gInherit
		}
	}
	switch g {
	case gInitial:
		if reg != nil && reg.HasInitial {
			return boolTri(has && sc.sameValue(name, cur, reg.InitialValue)), true
		}
		return boolTri(!has), true
	case gInherit:
		pv, phas := sc.parent.Get(name)
		if phas && anyTainted(pv, 0) {
			sc.sawTaint = true
		}
		if !has || !phas {
			return boolTri(has == phas), true
		}
		return boolTri(sc.sameValue(name, cur, pv)), true
	case gRevert, gRevertLayer:
		return triFalse, true
	}
	if !has {
		return triFalse, true
	}
	return boolTri(sc.sameValue(name, cur, val)), true
}

// lookup reads a custom property for a style() query.
func (sc *substCtx) lookup(name string) ([]ComponentValue, bool) {
	v, ok := sc.custom.get(name)
	if ok && anyTainted(v, 0) {
		sc.sawTaint = true
	}
	return v, ok
}

// sameValue compares two values of custom property name: as computed
// values for typed registered properties, else as token sequences.
func (sc *substCtx) sameValue(name string, a, b []ComponentValue) bool {
	ta, ba := countTokensAndBytes(a, 0)
	tb, bb := countTokensAndBytes(b, 0)
	*sc.budget -= ta + tb
	if *sc.budget < 0 {
		return false
	}
	if sc.byteBudget != nil {
		*sc.byteBudget -= ba + bb
		if *sc.byteBudget < 0 {
			return false
		}
	}
	if r := sc.reg[name]; r != nil && sc.cx != nil {
		if kind := registeredSyntaxKind(r.Syntax); kind != regAny {
			ca, ok1 := computeTypedCustom(kind, a, sc.cx)
			cb, ok2 := computeTypedCustom(kind, b, sc.cx)
			return ok1 && ok2 && serializeCustomValue(ca) == serializeCustomValue(cb)
		}
	}
	return serializeCustomValue(a) == serializeCustomValue(b)
}

// styleRange evaluates a range style feature. Operands are custom
// property names or single numeric values of one type.
func (sc *substCtx) styleRange(v []ComponentValue) (tri, bool) {
	var operands []*ComponentValue
	var ops []string
	for i := 0; i < len(v); i++ {
		c := &v[i]
		switch {
		case c.Type == WhitespaceToken:
		case c.Delim('<') || c.Delim('>') || c.Delim('='):
			op := c.Value
			if op != "=" && i+1 < len(v) && v[i+1].Delim('=') {
				op += "="
				i++
			}
			if len(ops) != len(operands)-1 {
				return triUnknown, false
			}
			ops = append(ops, op)
		default:
			if len(operands) != len(ops) {
				return triUnknown, false
			}
			operands = append(operands, c)
		}
	}
	if len(operands) != len(ops)+1 || len(ops) < 1 || len(ops) > 2 {
		return triUnknown, false
	}
	if len(ops) == 2 && (ops[0][0] != ops[1][0] || ops[0] == "=" || ops[1] == "=") {
		return triUnknown, false
	}
	vals := make([]float64, len(operands))
	cats := make([]unitCat, len(operands))
	for i, c := range operands {
		n, cat, ok := sc.rangeOperand(c)
		if !ok {
			return triFalse, true
		}
		vals[i], cats[i] = n, cat
	}
	for i := range ops {
		ca, cb := cats[i], cats[i+1]
		if ca != cb {
			// a literal 0 is also a length
			if ca == catNumber && vals[i] == 0 && cb == catLength {
				ca = catLength
			} else if cb == catNumber && vals[i+1] == 0 && ca == catLength {
				cb = catLength
			}
		}
		if ca != cb || !compareNum(vals[i], ops[i], vals[i+1]) {
			return triFalse, true
		}
	}
	return triTrue, true
}

// rangeOperand resolves a range operand to a canonical number.
func (sc *substCtx) rangeOperand(c *ComponentValue) (float64, unitCat, bool) {
	if c.Type == IdentToken && isCustomPropertyName(c.Value) {
		v, ok := sc.lookup(c.Value)
		if !ok {
			return 0, 0, false
		}
		v = trimWS(v)
		if len(v) != 1 {
			return 0, 0, false
		}
		c = &v[0]
	}
	cat, ok := dimCat(c)
	if !ok {
		return 0, 0, false
	}
	switch cat {
	case catNumber:
		n, ok := parseNumberCV(c)
		return n, cat, ok
	case catPercent:
		if c.Type == PercentageToken {
			return c.Num, cat, true
		}
		return 0, 0, false
	case catLength:
		l, ok := parseLengthCV(c, fNeg)
		if !ok {
			return 0, 0, false
		}
		var lc lengthCtx
		if sc.cx != nil {
			lc = sc.cx.lc
		} else {
			lc = lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 16 * 1.2, rootLineHeight: 16 * 1.2}
		}
		return lc.absolutize(l).ResolvePx(0), cat, true
	case catAngle, catTime, catResolution, catFreq:
		n, ok := parseDimensionCV(c, cat, false)
		return n, cat, ok
	}
	return 0, 0, false
}

// UsesAttr reports whether the style applied a declaration using attr()
// (or if()): it must be recomputed when the element's attributes change,
// even where the element's other styles do not (pseudo-elements).
func (cs *ComputedStyle) UsesAttr() bool { return cs != nil && cs.attrDep }

// lazyCustom reads custom properties for computeCustom's on-demand
// resolution: ensure resolves a name first and reports whether it is
// usable (not invalid, not part of a cycle).
type lazyCustom struct {
	m      *customEdit
	ensure func(name string) bool
}

func (l *lazyCustom) get(name string) ([]ComponentValue, bool) {
	if !l.ensure(name) {
		return nil, false
	}
	return l.m.get(name)
}

// provisionalCtx is a computeCtx for typed comparisons while custom
// properties are computed (before the element's own font metrics are
// known: relative lengths resolve against the parent's).
func (e *Engine) provisionalCtx(parent *ComputedStyle, el Element) *computeCtx {
	if parent == nil {
		parent = initialStyle
	}
	cx := &computeCtx{cs: parent, parent: parent, env: &e.media, baseURL: e.BaseURL, el: el}
	cx.dark = parent.ColorScheme.UsedDark(e.media.PrefersDark)
	cx.lc = lengthCtx{fontSize: parent.FontSize, rootFontSize: parent.RootFontSize(), lineHeight: parent.LineHeightPx(),
		rootLineHeight: parent.rootLineHeightPx(), vw: e.media.Width, vh: e.media.Height,
		vertical: parent.WritingMode != WritingModeHorizontalTb}
	return cx
}

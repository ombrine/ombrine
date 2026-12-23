package css

import "strings"

// CSS Anchor Positioning properties: anchor-name, anchor-scope,
// position-anchor, position-area, position-try-fallbacks,
// position-try-order, position-visibility (and the position-try
// shorthand in shorthands.go).

// PositionAnchorKind is the keyword of position-anchor.
type PositionAnchorKind uint8

const (
	PositionAnchorNormal PositionAnchorKind = iota // none without position-area, else auto
	PositionAnchorNone
	PositionAnchorAuto // the implicit anchor element
	PositionAnchorMatchParent
	PositionAnchorName // Name
)

// PositionAnchor is the computed value of position-anchor.
type PositionAnchor struct {
	Kind PositionAnchorKind
	Name string // PositionAnchorName: a <dashed-ident>
}

func (p PositionAnchor) String() string {
	switch p.Kind {
	case PositionAnchorNone:
		return "none"
	case PositionAnchorAuto:
		return "auto"
	case PositionAnchorMatchParent:
		return "match-parent"
	case PositionAnchorName:
		return p.Name
	}
	return "normal"
}

func positionAnchorP(p *vcur) (any, bool) {
	if k, ok := p.keyword("normal", "none", "auto", "match-parent"); ok {
		return PositionAnchor{Kind: PositionAnchorKind(indexOf([]string{"normal", "none", "auto", "match-parent"}, k))}, true
	}
	c := p.next()
	if c == nil || !isDashedIdent(c) {
		return nil, false
	}
	return PositionAnchor{Kind: PositionAnchorName, Name: c.Value}, true
}

func isDashedIdent(c *ComponentValue) bool {
	return c.Type == IdentToken && strings.HasPrefix(c.Value, "--") && len(c.Value) > 2
}

// dashedListP parses none | <dashed-ident>#, plus all when withAll
// (anchor-scope). The computed value is nil for none, else the names
// (["all"] for all).
func dashedListP(withAll bool) parseFn {
	return func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return []string(nil), true
		}
		if withAll {
			if _, ok := p.keyword("all"); ok {
				return []string{"all"}, true
			}
		}
		var out []string
		for {
			c := p.next()
			if c == nil || !isDashedIdent(c) || len(out) == 256 {
				return nil, false
			}
			out = append(out, c.Value)
			if !p.comma() {
				break
			}
		}
		return out, true
	}
}

// ---------------------------------------------------------------------------
// position-area

// position-area keywords. Each selects tracks of the 3x3 position-area
// grid on one axis family.
const (
	paNone uint8 = iota
	paCenter
	paSpanAll
	paLeft
	paRight
	paSpanLeft
	paSpanRight
	paXStart
	paXEnd
	paSpanXStart
	paSpanXEnd
	paSelfXStart
	paSelfXEnd
	paSpanSelfXStart
	paSpanSelfXEnd
	paTop
	paBottom
	paSpanTop
	paSpanBottom
	paYStart
	paYEnd
	paSpanYStart
	paSpanYEnd
	paSelfYStart
	paSelfYEnd
	paSpanSelfYStart
	paSpanSelfYEnd
	paBlockStart
	paBlockEnd
	paSpanBlockStart
	paSpanBlockEnd
	paInlineStart
	paInlineEnd
	paSpanInlineStart
	paSpanInlineEnd
	paSelfBlockStart
	paSelfBlockEnd
	paSpanSelfBlockStart
	paSpanSelfBlockEnd
	paSelfInlineStart
	paSelfInlineEnd
	paSpanSelfInlineStart
	paSpanSelfInlineEnd
	paStart
	paEnd
	paSpanStart
	paSpanEnd
	paSelfStart
	paSelfEnd
	paSpanSelfStart
	paSpanSelfEnd
	paCount
)

var paNames = [paCount]string{"none", "center", "span-all",
	"left", "right", "span-left", "span-right", "x-start", "x-end", "span-x-start", "span-x-end",
	"self-x-start", "self-x-end", "span-self-x-start", "span-self-x-end",
	"top", "bottom", "span-top", "span-bottom", "y-start", "y-end", "span-y-start", "span-y-end",
	"self-y-start", "self-y-end", "span-self-y-start", "span-self-y-end",
	"block-start", "block-end", "span-block-start", "span-block-end",
	"inline-start", "inline-end", "span-inline-start", "span-inline-end",
	"self-block-start", "self-block-end", "span-self-block-start", "span-self-block-end",
	"self-inline-start", "self-inline-end", "span-self-inline-start", "span-self-inline-end",
	"start", "end", "span-start", "span-end", "self-start", "self-end", "span-self-start", "span-self-end"}

// Axis families of position-area keywords.
const (
	paFamAny = iota // center, span-all
	paFamX
	paFamY
	paFamBlock
	paFamInline
	paFamSelfBlock
	paFamSelfInline
	paFamAmb     // start, end, span-start, span-end
	paFamAmbSelf // self-start, ...
)

func paFamily(k uint8) int {
	switch {
	case k <= paSpanAll:
		return paFamAny
	case k <= paSpanSelfXEnd:
		return paFamX
	case k <= paSpanSelfYEnd:
		return paFamY
	case k <= paSpanBlockEnd:
		return paFamBlock
	case k <= paSpanInlineEnd:
		return paFamInline
	case k <= paSpanSelfBlockEnd:
		return paFamSelfBlock
	case k <= paSpanSelfInlineEnd:
		return paFamSelfInline
	case k <= paSpanEnd:
		return paFamAmb
	}
	return paFamAmbSelf
}

func paUnambiguous(k uint8) bool {
	f := paFamily(k)
	return f != paFamAny && f != paFamAmb && f != paFamAmbSelf
}

// PositionArea is the computed value of position-area: a keyword per
// axis. The first is the horizontal or block-axis keyword (or the first
// of two ambiguous ones), the second the vertical or inline-axis one;
// both zero for none.
type PositionArea struct{ A, B uint8 }

// IsNone reports position-area: none.
func (a PositionArea) IsNone() bool { return a.A == paNone }

func positionAreaP(p *vcur) (any, bool) {
	a, ok := positionAreaItem(p)
	if !ok {
		return nil, false
	}
	return a, true
}

// positionAreaItem parses <position-area> (or none).
func positionAreaItem(p *vcur) (PositionArea, bool) {
	kw := func() (uint8, bool) {
		c := p.peek()
		if c == nil || c.Type != IdentToken {
			return 0, false
		}
		i := indexOf(paNames[:], asciiLower(c.Value))
		if i < 0 {
			return 0, false
		}
		p.i++
		return uint8(i), true
	}
	k1, ok := kw()
	if !ok {
		return PositionArea{}, false
	}
	if k1 == paNone {
		return PositionArea{}, true
	}
	save := p.i
	k2, ok := kw()
	if ok && k2 == paNone {
		return PositionArea{}, false
	}
	if !ok {
		p.i = save
		// a single keyword: span-all on the other axis, or repeated
		switch f := paFamily(k1); f {
		case paFamX, paFamBlock, paFamSelfBlock:
			return PositionArea{k1, paSpanAll}, true
		case paFamY, paFamInline, paFamSelfInline:
			return PositionArea{paSpanAll, k1}, true
		}
		return PositionArea{k1, k1}, true
	}
	f1, f2 := paFamily(k1), paFamily(k2)
	switch {
	case f1 == paFamAny && f2 == paFamAny:
		return PositionArea{k1, k2}, true
	case f1 == paFamAny || f2 == paFamAny:
		any, k, f := k1, k2, f2
		if f2 == paFamAny {
			any, k, f = k2, k1, f1
		}
		switch f {
		case paFamX, paFamBlock, paFamSelfBlock:
			return PositionArea{k, any}, true
		case paFamY, paFamInline, paFamSelfInline:
			return PositionArea{any, k}, true
		}
		return PositionArea{k1, k2}, true // ambiguous: as written
	case f1 == paFamX && f2 == paFamY, f1 == paFamBlock && f2 == paFamInline, f1 == paFamSelfBlock && f2 == paFamSelfInline:
		return PositionArea{k1, k2}, true
	case f1 == paFamY && f2 == paFamX, f1 == paFamInline && f2 == paFamBlock, f1 == paFamSelfInline && f2 == paFamSelfBlock:
		return PositionArea{k2, k1}, true
	case f1 == paFamAmb && f2 == paFamAmb, f1 == paFamAmbSelf && f2 == paFamAmbSelf:
		return PositionArea{k1, k2}, true
	}
	return PositionArea{}, false
}

// specifiedString is the specified-value serialization.
func (a PositionArea) specifiedString() string {
	switch {
	case a.A == paNone:
		return "none"
	case a.A == a.B:
		return paNames[a.A]
	case a.B == paSpanAll && paUnambiguous(a.A):
		return paNames[a.A]
	case a.A == paSpanAll && paUnambiguous(a.B):
		return paNames[a.B]
	}
	return paNames[a.A] + " " + paNames[a.B]
}

// paShort maps the long logical keywords to their short forms
// (block-start -> start, span-self-inline-end -> span-self-end).
func paShort(k uint8) uint8 {
	switch f := paFamily(k); f {
	case paFamBlock:
		return paStart + (k - paBlockStart)
	case paFamInline:
		return paStart + (k - paInlineStart)
	case paFamSelfBlock:
		return paSelfStart + (k - paSelfBlockStart)
	case paFamSelfInline:
		return paSelfStart + (k - paSelfInlineStart)
	}
	return k
}

// String is the computed-value serialization: two logical keywords take
// their short forms, an ambiguous keyword with span-all its long form.
func (a PositionArea) String() string {
	switch {
	case a.A == paNone:
		return "none"
	case a.A == a.B:
		return paNames[a.A]
	case a.B == paSpanAll && paUnambiguous(a.A):
		return paNames[a.A]
	case a.A == paSpanAll && paUnambiguous(a.B):
		return paNames[a.B]
	case a.B == paSpanAll && (paFamily(a.A) == paFamAmb || paFamily(a.A) == paFamAmbSelf):
		return paNames[paLong(a.A, true)]
	case a.A == paSpanAll && (paFamily(a.B) == paFamAmb || paFamily(a.B) == paFamAmbSelf):
		return paNames[paLong(a.B, false)]
	}
	x, y := paShort(a.A), paShort(a.B)
	if x == y {
		return paNames[x]
	}
	return paNames[x] + " " + paNames[y]
}

// paLong maps an ambiguous keyword to the long form of the block (or
// inline) axis.
func paLong(k uint8, block bool) uint8 {
	switch paFamily(k) {
	case paFamAmb:
		if block {
			return paBlockStart + (k - paStart)
		}
		return paInlineStart + (k - paStart)
	case paFamAmbSelf:
		if block {
			return paSelfBlockStart + (k - paSelfStart)
		}
		return paSelfInlineStart + (k - paSelfStart)
	}
	return k
}

// PositionAreaAxis tells layout which axis a position-area keyword
// selects tracks on and how: Physical (X / Y), Logical against the
// containing block's writing mode, Self against the box's own.
type PositionAreaAxis uint8

const (
	PAAxisAny        PositionAreaAxis = iota // center / span-all: the axis the other keyword leaves
	PAAxisX                                  // physical horizontal
	PAAxisY                                  // physical vertical
	PAAxisXLogical                           // x-start / x-end: horizontal, direction from the containing block's writing mode
	PAAxisYLogical                           // y-start / y-end
	PAAxisXSelf                              // self-x-*: horizontal, direction from the box's writing mode
	PAAxisYSelf                              // self-y-*
	PAAxisBlock                              // the containing block's block axis
	PAAxisInline                             // its inline axis
	PAAxisSelfBlock                          // the box's block axis
	PAAxisSelfInline                         // the box's inline axis
)

// PositionAreaTracks is one axis of a position-area: First..Last are the
// selected tracks (0 start, 1 center (the anchor), 2 end) counted from the
// axis's start side (the physical left / top for PAAxisX / PAAxisY).
type PositionAreaTracks struct {
	Axis        PositionAreaAxis
	First, Last int8
}

// Tracks resolves the two keywords of a (not none) position-area. For two
// ambiguous keywords the first is the block axis, the second the inline
// axis; layout maps them to physical axes.
func (a PositionArea) Tracks() (PositionAreaTracks, PositionAreaTracks) {
	t1, t2 := paTracks(a.A), paTracks(a.B)
	if t1.Axis == PAAxisAny && t2.Axis == PAAxisAny || isAmbig(a.A) || isAmbig(a.B) {
		self := paFamily(a.A) == paFamAmbSelf || paFamily(a.B) == paFamAmbSelf
		if self {
			t1.Axis, t2.Axis = PAAxisSelfBlock, PAAxisSelfInline
		} else {
			t1.Axis, t2.Axis = PAAxisBlock, PAAxisInline
		}
		return t1, t2
	}
	if t1.Axis == PAAxisAny {
		t1.Axis = otherAxis(t2.Axis)
	}
	if t2.Axis == PAAxisAny {
		t2.Axis = otherAxis(t1.Axis)
	}
	return t1, t2
}

func isAmbig(k uint8) bool { f := paFamily(k); return f == paFamAmb || f == paFamAmbSelf }

func otherAxis(a PositionAreaAxis) PositionAreaAxis {
	switch a {
	case PAAxisX, PAAxisXLogical, PAAxisXSelf:
		return PAAxisY
	case PAAxisY, PAAxisYLogical, PAAxisYSelf:
		return PAAxisX
	case PAAxisBlock:
		return PAAxisInline
	case PAAxisInline:
		return PAAxisBlock
	case PAAxisSelfBlock:
		return PAAxisSelfInline
	case PAAxisSelfInline:
		return PAAxisSelfBlock
	}
	return PAAxisAny
}

func paTracks(k uint8) PositionAreaTracks {
	// the four keywords of every family, in the order start, end,
	// span-start, span-end
	var axis PositionAreaAxis
	var base uint8
	switch {
	case k == paCenter:
		return PositionAreaTracks{PAAxisAny, 1, 1}
	case k == paSpanAll || k == paNone:
		return PositionAreaTracks{PAAxisAny, 0, 2}
	case k >= paLeft && k <= paSpanRight:
		axis, base = PAAxisX, paLeft
	case k >= paXStart && k <= paSpanXEnd:
		axis, base = PAAxisXLogical, paXStart
	case k >= paSelfXStart && k <= paSpanSelfXEnd:
		axis, base = PAAxisXSelf, paSelfXStart
	case k >= paTop && k <= paSpanBottom:
		axis, base = PAAxisY, paTop
	case k >= paYStart && k <= paSpanYEnd:
		axis, base = PAAxisYLogical, paYStart
	case k >= paSelfYStart && k <= paSpanSelfYEnd:
		axis, base = PAAxisYSelf, paSelfYStart
	case k >= paBlockStart && k <= paSpanBlockEnd:
		axis, base = PAAxisBlock, paBlockStart
	case k >= paInlineStart && k <= paSpanInlineEnd:
		axis, base = PAAxisInline, paInlineStart
	case k >= paSelfBlockStart && k <= paSpanSelfBlockEnd:
		axis, base = PAAxisSelfBlock, paSelfBlockStart
	case k >= paSelfInlineStart && k <= paSpanSelfInlineEnd:
		axis, base = PAAxisSelfInline, paSelfInlineStart
	case k >= paStart && k <= paSpanEnd:
		axis, base = PAAxisAny, paStart
	default:
		axis, base = PAAxisAny, paSelfStart
	}
	switch k - base {
	case 0:
		return PositionAreaTracks{axis, 0, 0}
	case 1:
		return PositionAreaTracks{axis, 2, 2}
	case 2:
		return PositionAreaTracks{axis, 0, 1}
	}
	return PositionAreaTracks{axis, 1, 2}
}

// ---------------------------------------------------------------------------
// position-try-fallbacks, position-try-order, position-visibility

// TryTactic is a <try-tactic> keyword.
type TryTactic uint8

const (
	TryFlipBlock TryTactic = iota + 1
	TryFlipInline
	TryFlipStart
	TryFlipX
	TryFlipY
)

var tryTacticNames = []string{"", "flip-block", "flip-inline", "flip-start", "flip-x", "flip-y"}

func (t TryTactic) String() string {
	if int(t) < len(tryTacticNames) {
		return tryTacticNames[t]
	}
	return ""
}

// PositionTryOption is one entry of position-try-fallbacks: an
// @position-try rule name and / or try tactics (applied in order), or a
// position-area.
type PositionTryOption struct {
	Name    string // @position-try rule ("" for none)
	Tactics []TryTactic
	Area    PositionArea // not none: a <position-area> option
}

func (o PositionTryOption) String() string {
	if !o.Area.IsNone() {
		return o.Area.String()
	}
	var parts []string
	if o.Name != "" {
		parts = append(parts, o.Name)
	}
	for _, t := range o.Tactics {
		parts = append(parts, t.String())
	}
	return strings.Join(parts, " ")
}

// maxTryOptions bounds the entries of position-try-fallbacks.
const maxTryOptions = 64

func positionTryFallbacksP(p *vcur) (any, bool) {
	if _, ok := p.keyword("none"); ok {
		return []PositionTryOption(nil), true
	}
	var out []PositionTryOption
	for {
		o, ok := tryOptionItem(p)
		if !ok || len(out) == maxTryOptions {
			return nil, false
		}
		out = append(out, o)
		if !p.comma() {
			break
		}
	}
	return out, true
}

func tryOptionItem(p *vcur) (PositionTryOption, bool) {
	var o PositionTryOption
	c := p.peek()
	if c == nil || c.Type != IdentToken {
		return o, false
	}
	if indexOf(paNames[1:], asciiLower(c.Value)) >= 0 {
		a, ok := positionAreaItem(p)
		if !ok || a.IsNone() {
			return o, false
		}
		o.Area = a
		return o, true
	}
	seen := 0
	for {
		c := p.peek()
		if c == nil || c.Type != IdentToken {
			break
		}
		if isDashedIdent(c) {
			if o.Name != "" {
				return o, false
			}
			o.Name = c.Value
			p.i++
			continue
		}
		k := indexOf(tryTacticNames[1:], asciiLower(c.Value))
		if k < 0 {
			return o, false
		}
		if seen&(1<<k) != 0 {
			return o, false
		}
		if o.Name != "" && len(o.Tactics) > 0 {
			// <dashed-ident> || <try-tactic>: the tactics are one group
			if p.i > 0 && prevNonWSIsDashed(p) {
				return o, false
			}
		}
		seen |= 1 << k
		o.Tactics = append(o.Tactics, TryTactic(k+1))
		p.i++
	}
	if o.Name == "" && len(o.Tactics) == 0 {
		return o, false
	}
	return o, true
}

// prevNonWSIsDashed reports whether the token before the cursor (skipping
// whitespace) is a dashed ident.
func prevNonWSIsDashed(p *vcur) bool {
	for i := p.i - 1; i >= 0; i-- {
		if p.v[i].Type == WhitespaceToken {
			continue
		}
		return isDashedIdent(&p.v[i])
	}
	return false
}

// PositionTryOrder is the position-try-order keyword.
type PositionTryOrder uint8

const (
	PositionTryOrderNormal PositionTryOrder = iota
	PositionTryOrderMostWidth
	PositionTryOrderMostHeight
	PositionTryOrderMostBlockSize
	PositionTryOrderMostInlineSize
)

var positionTryOrderNames = []string{"normal", "most-width", "most-height", "most-block-size", "most-inline-size"}

func (v PositionTryOrder) String() string {
	if int(v) < len(positionTryOrderNames) {
		return positionTryOrderNames[v]
	}
	return "normal"
}

// PositionVisibility is the position-visibility value: 0 for always, else
// a set of flags.
type PositionVisibility uint8

const (
	PositionVisibilityAnchorValid PositionVisibility = 1 << iota
	PositionVisibilityAnchorVisible
	PositionVisibilityNoOverflow
)

func (v PositionVisibility) String() string {
	if v == 0 {
		return "always"
	}
	var parts []string
	for i, n := range []string{"anchors-valid", "anchors-visible", "no-overflow"} {
		if v&(1<<i) != 0 {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " ")
}

func positionVisibilityTypedP(p *vcur) (any, bool) {
	ks, ok := keywordsOnly(p, 3)
	if !ok {
		return nil, false
	}
	if len(ks) == 1 && ks[0] == "always" {
		return PositionVisibility(0), true
	}
	var v PositionVisibility
	for _, k := range ks {
		var f PositionVisibility
		switch k {
		case "anchor-valid", "anchors-valid":
			f = PositionVisibilityAnchorValid
		case "anchor-visible", "anchors-visible":
			f = PositionVisibilityAnchorVisible
		case "no-overflow":
			f = PositionVisibilityNoOverflow
		default:
			return nil, false
		}
		if v&f != 0 {
			return nil, false
		}
		v |= f
	}
	return v, true
}

// anchorSpecifiedString is the specified serialization of the anchor
// positioning properties (canonical keyword order); ok false: as written.
func anchorSpecifiedString(v any) (string, bool) {
	switch x := v.(type) {
	case PositionArea:
		return x.specifiedString(), true
	case []PositionTryOption:
		if len(x) == 0 {
			return "none", true
		}
		parts := make([]string, len(x))
		for i, o := range x {
			if !o.Area.IsNone() {
				parts[i] = o.Area.specifiedString()
			} else {
				parts[i] = o.String()
			}
		}
		return strings.Join(parts, ", "), true
	case PositionVisibility:
		return x.String(), true
	}
	return "", false
}

// ---------------------------------------------------------------------------
// @position-try

// PositionTryRule is @position-try <dashed-ident> { <declaration-list> }.
// Decls holds the accepted declarations only (positionTryAccepted, not
// !important, valid).
type PositionTryRule struct {
	Name   string
	Decls  []Declaration
	parsed []propDecl
}

func (r *PositionTryRule) Type() RuleType { return PositionTryRuleType }
func (r *PositionTryRule) CSSText() string {
	var b strings.Builder
	b.WriteString("@position-try ")
	writeIdent(&b, r.Name)
	b.WriteString(" { ")
	if s := serializeDecls(r.Decls); s != "" {
		b.WriteString(s)
		b.WriteByte(' ')
	}
	b.WriteByte('}')
	return b.String()
}

// positionTryAccepted reports the properties an @position-try rule may
// set: insets, margins, sizes, self-alignment, position-anchor and
// position-area.
func positionTryAccepted(name string) bool {
	switch name {
	case "top", "right", "bottom", "left", "inset", "inset-block", "inset-inline",
		"inset-block-start", "inset-block-end", "inset-inline-start", "inset-inline-end",
		"margin", "margin-top", "margin-right", "margin-bottom", "margin-left", "margin-block", "margin-inline",
		"margin-block-start", "margin-block-end", "margin-inline-start", "margin-inline-end",
		"width", "height", "min-width", "min-height", "max-width", "max-height",
		"block-size", "inline-size", "min-block-size", "min-inline-size", "max-block-size", "max-inline-size",
		"justify-self", "align-self", "place-self", "position-anchor", "position-area":
		return true
	}
	return false
}

// newPositionTryRule builds the rule from its parsed declarations.
func newPositionTryRule(name string, ds []Declaration) *PositionTryRule {
	r := &PositionTryRule{Name: name}
	for i := range ds {
		d := ds[i]
		if d.Important || !positionTryAccepted(d.Name) {
			continue
		}
		if d.compile(); d.valid != 1 {
			continue
		}
		r.Decls = append(r.Decls, d)
	}
	r.parsed = compileDeclsBase(r.Decls, "")
	return r
}

// PositionTry returns the @position-try rule named name (nil if none).
// Like @keyframes, the last rule of a name wins.
func (e *Engine) PositionTry(name string) *PositionTryRule {
	e.ensureIndex()
	return e.positionTry[name]
}

// ComputeTry computes the style of el (as Compute) with the declarations
// of an @position-try rule added in the position fallback origin, between
// author normal and author !important declarations
// (css-anchor-position-1 §6.4).
func (e *Engine) ComputeTry(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement, r *PositionTryRule) *ComputedStyle {
	if r == nil {
		return e.Compute(el, inline, parent, pseudo)
	}
	cs := e.compute(el, inline, parent, pseudo, r.parsed, nil)
	cs.mpc = nil // (a try style is not el's style: no matched-properties cache entry)
	return cs
}

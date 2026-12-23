package css

import "strings"

// CSS Anchor Positioning (css-anchor-position-1): the anchor() and
// anchor-size() functions.
//
// Both are leaves of a calculation tree (CalcAnchor, CalcAnchorSize). They
// are only valid in some properties: anchor() in the inset properties,
// anchor-size() in the inset, margin and sizing properties (calcParser
// anchor / anchorSize). Computed values keep the leaves: they resolve
// against the layout of the anchor, which layout does when it positions
// the box (Length.SubstituteAnchors, ComputedStyle.ResolveAnchorFunctions).
// For boxes that are not absolutely positioned the functions are invalid
// at computed-value time (fixup: the fallback, or the initial value).

// AnchorSide is the <anchor-side> argument of anchor().
type AnchorSide uint8

const (
	AnchorSideInside AnchorSide = iota
	AnchorSideOutside
	AnchorSideTop
	AnchorSideLeft
	AnchorSideRight
	AnchorSideBottom
	AnchorSideStart
	AnchorSideEnd
	AnchorSideSelfStart
	AnchorSideSelfEnd
	AnchorSideCenter
	AnchorSidePercent // AnchorQuery.Percent
)

var anchorSideNames = [...]string{"inside", "outside", "top", "left", "right", "bottom", "start", "end",
	"self-start", "self-end", "center"}

// AnchorSizeKind is the <anchor-size> argument of anchor-size().
type AnchorSizeKind uint8

const (
	AnchorSizeImplicit AnchorSizeKind = iota // the axis of the property
	AnchorSizeWidth
	AnchorSizeHeight
	AnchorSizeBlock
	AnchorSizeInline
	AnchorSizeSelfBlock
	AnchorSizeSelfInline
)

var anchorSizeNames = [...]string{"", "width", "height", "block", "inline", "self-block", "self-inline"}

// CalcNode.Mode of the anchor leaves: the side / size keyword in the low
// byte, plus flags.
const (
	anchorKindMask    = 0xff
	anchorHasFallback = 0x100 // Args[0] is the fallback
	anchorPctFunc     = 0x200 // the percentage side was a math function (serialized as calc(p%))
)

// AnchorQuery describes one anchor() or anchor-size() reference.
type AnchorQuery struct {
	Name     string // anchor name (<dashed-ident>); "" = the default anchor
	Size     bool   // anchor-size()
	Side     AnchorSide
	Percent  float64 // AnchorSidePercent: 0 = start, 100 = end
	SizeKind AnchorSizeKind
}

func (n *CalcNode) isAnchor() bool {
	return n != nil && (n.Op == CalcAnchor || n.Op == CalcAnchorSize)
}

// hasAnchor reports an anchor leaf in the tree.
func (n *CalcNode) hasAnchor(depth int) bool {
	if n == nil || depth > maxCalcDepth {
		return false
	}
	if n.isAnchor() {
		return true
	}
	for _, a := range n.Args {
		if a.hasAnchor(depth + 1) {
			return true
		}
	}
	return false
}

func (n *CalcNode) anchorFallback() *CalcNode {
	if n.Mode&anchorHasFallback != 0 && len(n.Args) > 0 {
		return n.Args[0]
	}
	return nil
}

func (n *CalcNode) anchorQuery() AnchorQuery {
	q := AnchorQuery{Name: n.Name}
	if n.Op == CalcAnchorSize {
		q.Size = true
		q.SizeKind = AnchorSizeKind(n.Mode & anchorKindMask)
		return q
	}
	q.Side = AnchorSide(n.Mode & anchorKindMask)
	switch q.Side {
	case AnchorSidePercent:
		q.Percent = n.Value
	case AnchorSideCenter:
		q.Percent = 50
	}
	return q
}

// anchorFunc parses anchor() (size false) or anchor-size() (size true):
//
//	anchor( <anchor-name>? && <anchor-side>, <length-percentage>? )
//	anchor-size( [ <anchor-name> || <anchor-size> ]? , <length-percentage>? )
func (cp *calcParser) anchorFunc(fn *ComponentValue, size bool) (*CalcNode, calcType, bool) {
	lenType := calcType{e: [nCalcBase]int8{tLength: 1}}
	fail := func() (*CalcNode, calcType, bool) { return nil, numberType, false }
	args := splitCommas(fn.Children)
	if len(args) > 2 {
		return fail()
	}
	first := trimWS(args[0])
	var fb []ComponentValue
	hasFB := len(args) == 2
	if hasFB {
		fb = trimWS(args[1])
		if len(fb) == 0 {
			return fail()
		}
	}
	var toks []*ComponentValue
	for i := range first {
		if first[i].Type != WhitespaceToken {
			toks = append(toks, &first[i])
		}
	}
	if size && !hasFB && len(toks) > 0 && toks[0].Type != IdentToken {
		// anchor-size(<length-percentage>): the fallback alone
		fb, hasFB, toks = first, true, nil
	} else if hasFB && len(toks) == 0 && !size {
		return fail()
	}
	if hasFB && size && len(toks) == 0 && len(args) == 2 {
		return fail() // anchor-size(, 10px)
	}
	if len(toks) > 2 {
		return fail()
	}
	n := &CalcNode{Op: CalcAnchor}
	if size {
		n.Op = CalcAnchorSize
	}
	haveName, haveKind := false, false
	for _, t := range toks {
		if t.Type == IdentToken && strings.HasPrefix(t.Value, "--") && len(t.Value) > 2 {
			if haveName {
				return fail()
			}
			n.Name, haveName = t.Value, true
			continue
		}
		if haveKind {
			return fail()
		}
		haveKind = true
		if size {
			if t.Type != IdentToken {
				return fail()
			}
			k := indexOf(anchorSizeNames[1:], asciiLower(t.Value))
			if k < 0 {
				return fail()
			}
			n.Mode = k + 1
			continue
		}
		switch t.Type {
		case IdentToken:
			k := indexOf(anchorSideNames[:], asciiLower(t.Value))
			if k < 0 {
				return fail()
			}
			n.Mode = k
		case PercentageToken:
			n.Mode, n.Value = int(AnchorSidePercent), t.Num
		case FunctionToken:
			if !isMathFunction(t.Value) {
				return fail()
			}
			sub := &calcParser{pctAs: pctLoose, depth: cp.depth + 1}
			sn, st, ok := sub.function(t)
			if !ok || st.cat() != catPercent {
				return fail()
			}
			n.Mode, n.Value = int(AnchorSidePercent)|anchorPctFunc, clampFinite(nanTo0(sn.Eval(100)))
		default:
			return fail()
		}
	}
	if !size && !haveKind {
		return fail()
	}
	if hasFB {
		var f *CalcNode
		if len(fb) == 1 && fb[0].Type == NumberToken && fb[0].Num == 0 {
			f = calcVal(0, UnitPx)
		} else {
			if cp.depth > maxCalcDepth {
				return fail()
			}
			cp.depth++
			fn, ft, ok := cp.sum(fb)
			cp.depth--
			if !ok {
				return fail()
			}
			switch ft.cat() {
			case catLength, catLengthPercent, catPercent:
			default:
				return fail()
			}
			f = fn
		}
		n.Mode |= anchorHasFallback
		n.Args = []*CalcNode{f}
	}
	return n, lenType, true
}

// writeAnchor serializes an anchor leaf.
func (n *CalcNode) writeAnchor(b *strings.Builder, depth int) {
	if n.Op == CalcAnchorSize {
		b.WriteString("anchor-size(")
	} else {
		b.WriteString("anchor(")
	}
	sep := false
	if n.Name != "" {
		writeIdent(b, n.Name)
		sep = true
	}
	k := n.Mode & anchorKindMask
	if n.Op == CalcAnchorSize {
		if k > 0 && k < len(anchorSizeNames) {
			if sep {
				b.WriteByte(' ')
			}
			b.WriteString(anchorSizeNames[k])
			sep = true
		}
	} else {
		if sep {
			b.WriteByte(' ')
		}
		switch {
		case AnchorSide(k) == AnchorSidePercent && n.Mode&anchorPctFunc != 0:
			b.WriteString("calc(")
			writeNumeric(b, n.Value, UnitPercent)
			b.WriteByte(')')
		case AnchorSide(k) == AnchorSidePercent:
			writeNumeric(b, n.Value, UnitPercent)
		case k < len(anchorSideNames):
			b.WriteString(anchorSideNames[k])
		}
		sep = true
	}
	if f := n.anchorFallback(); f != nil {
		if sep {
			b.WriteString(", ")
		}
		if f.Op == CalcValue {
			writeNumeric(b, f.Value+0, f.Unit)
		} else {
			f.writeFunc(b, depth+1)
		}
	}
	b.WriteByte(')')
}

// simplifyAnchor simplifies the fallback of an anchor leaf (a copy).
func simplifyAnchor(n *CalcNode, env calcEnv, depth int) *CalcNode {
	f := n.anchorFallback()
	if f == nil {
		return n
	}
	c := *n
	c.Args = []*CalcNode{simplifyCalc(f, env, depth+1)}
	return &c
}

// substAnchors replaces the anchor leaves of n by the px values f gives,
// or by their (substituted) fallbacks; ok is false when a leaf resolves
// to neither.
func substAnchors(n *CalcNode, f func(AnchorQuery) (float64, bool), depth int) (*CalcNode, bool) {
	if n == nil {
		return nil, true
	}
	if depth > maxCalcDepth {
		return nil, false
	}
	if n.isAnchor() {
		if v, ok := f(n.anchorQuery()); ok {
			return calcVal(clampFinite(nanTo0(v)), UnitPx), true
		}
		if fb := n.anchorFallback(); fb != nil {
			return substAnchors(fb, f, depth+1)
		}
		return nil, false
	}
	if !n.hasAnchor(depth) {
		return n, true
	}
	args := make([]*CalcNode, len(n.Args))
	for i, a := range n.Args {
		s, ok := substAnchors(a, f, depth+1)
		if !ok {
			return nil, false
		}
		args[i] = s
	}
	c := *n
	c.Args = args
	return &c, true
}

// HasAnchor reports whether l contains anchor() or anchor-size().
func (l Length) HasAnchor() bool { return l.Calc != nil && l.Calc.hasAnchor(0) }

// SubstituteAnchors resolves the anchor() and anchor-size() functions of
// l with f (px; ok false: the reference cannot be resolved, so its
// fallback is used). ok is false when a function resolves to neither: the
// declaration is then invalid at computed-value time.
func (l Length) SubstituteAnchors(f func(AnchorQuery) (float64, bool)) (Length, bool) {
	if !l.HasAnchor() {
		return l, true
	}
	n, ok := substAnchors(l.Calc, f, 0)
	if !ok || n == nil {
		return Length{}, false
	}
	n = simplifyCalc(n, calcEnv{}, 0)
	if n.Op == CalcValue {
		if n.Unit == UnitPercent {
			return Pct(clampFinite(nanTo0(n.Value))), true
		}
		return Px(clampFinite(nanTo0(n.Value))), true
	}
	return Length{Unit: UnitCalc, Calc: n}, true
}

// AnchorProp names the properties that accept anchor functions, for
// ComputedStyle.ResolveAnchorFunctions.
type AnchorProp uint8

const (
	AnchorPropTop AnchorProp = iota
	AnchorPropRight
	AnchorPropBottom
	AnchorPropLeft
	AnchorPropWidth
	AnchorPropHeight
	AnchorPropMinWidth
	AnchorPropMinHeight
	AnchorPropMaxWidth
	AnchorPropMaxHeight
	AnchorPropMarginTop
	AnchorPropMarginRight
	AnchorPropMarginBottom
	AnchorPropMarginLeft
	numAnchorProps
)

// Horizontal reports whether the property is on the horizontal axis.
func (p AnchorProp) Horizontal() bool {
	switch p {
	case AnchorPropRight, AnchorPropLeft, AnchorPropWidth, AnchorPropMinWidth, AnchorPropMaxWidth,
		AnchorPropMarginRight, AnchorPropMarginLeft:
		return true
	}
	return false
}

// IsInset reports the inset properties.
func (p AnchorProp) IsInset() bool { return p <= AnchorPropLeft }

var anchorPropInitial = [numAnchorProps]Length{
	LengthAuto, LengthAuto, LengthAuto, LengthAuto,
	LengthAuto, LengthAuto, LengthAuto, LengthAuto, LengthNone, LengthNone,
	LengthZero, LengthZero, LengthZero, LengthZero,
}

func (cs *ComputedStyle) anchorLengths() [numAnchorProps]*Length {
	return [numAnchorProps]*Length{&cs.Top, &cs.Right, &cs.Bottom, &cs.Left,
		&cs.Width, &cs.Height, &cs.MinWidth, &cs.MinHeight, &cs.MaxWidth, &cs.MaxHeight,
		&cs.MarginTop, &cs.MarginRight, &cs.MarginBottom, &cs.MarginLeft}
}

// HasAnchorFunctions reports whether an inset, margin or sizing property
// uses anchor() or anchor-size().
func (cs *ComputedStyle) HasAnchorFunctions() bool {
	for _, l := range cs.anchorLengths() {
		if l.Calc != nil && l.HasAnchor() {
			return true
		}
	}
	return false
}

// ResolveAnchorFunctions returns cs with the anchor functions of its
// inset, margin and sizing properties resolved by f (see
// Length.SubstituteAnchors; a property whose functions resolve to
// nothing takes its initial value). It returns cs itself when there are
// none, else a copy.
func (cs *ComputedStyle) ResolveAnchorFunctions(f func(p AnchorProp, q AnchorQuery) (float64, bool)) *ComputedStyle {
	if !cs.HasAnchorFunctions() {
		return cs
	}
	c := cs.Clone()
	c.resolveAnchors(f)
	return c
}

func (cs *ComputedStyle) resolveAnchors(f func(p AnchorProp, q AnchorQuery) (float64, bool)) {
	for i, l := range cs.anchorLengths() {
		if l.Calc == nil || !l.HasAnchor() {
			continue
		}
		p := AnchorProp(i)
		v, ok := l.SubstituteAnchors(func(q AnchorQuery) (float64, bool) {
			if f == nil {
				return 0, false
			}
			return f(p, q)
		})
		if !ok {
			v = anchorPropInitial[i]
		}
		*l = v
	}
}

// fixupAnchors makes the anchor functions of a box that is not absolutely
// positioned invalid at computed-value time (they resolve only for
// absolutely positioned boxes): their fallbacks or the initial values.
func fixupAnchors(cs *ComputedStyle) {
	if cs.Position == PositionAbsolute || cs.Position == PositionFixed {
		return
	}
	cs.resolveAnchors(nil)
}

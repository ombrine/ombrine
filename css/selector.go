package css

import (
	"errors"
	"strconv"
	"strings"
	"sync"
)

// Namespace URIs used by selector matching.
const (
	NamespaceHTML   = "http://www.w3.org/1999/xhtml"
	NamespaceSVG    = "http://www.w3.org/2000/svg"
	NamespaceMathML = "http://www.w3.org/1998/Math/MathML"
)

// ElementState is a dynamic element state queried through Element.State.
type ElementState int

const (
	StateHover ElementState = iota
	StateActive
	StateFocus
	StateFocusVisible
	StateFocusWithin
	StateChecked
	StateIndeterminate
	StateDisabled
	StateEnabled
	StateLink
	StateVisited
	StateTarget
	StateTargetWithin
	StatePlaceholderShown
	StateRequired
	StateOptional
	StateReadOnly
	StateReadWrite
	StateDefined
	StateDefault
	StateValid
	StateInvalid
	StateUserValid
	StateUserInvalid
	StateInRange
	StateOutOfRange
	StateOpen
	StateModal
	StateFullscreen
	StatePopoverOpen
	StateAutofill
	StatePlaying
	StatePaused
)

// Element is the view of a DOM element that selector matching needs.
// Implementations must be comparable (pointer types) so that identity
// comparisons (:scope, :has) work.
type Element interface {
	LocalName() string
	Namespace() string
	ID() string
	HasClass(name string) bool
	Attr(name string) (string, bool) // case per HTML rules
	Parent() Element                 // nil at root
	PrevElementSibling() Element
	NextElementSibling() Element
	FirstElementChild() Element
	LastElementChild() Element
	IsRoot() bool
	IsEmpty() bool
	State(s ElementState) bool
	Lang() string
}

// ShadowElement is implemented by Elements that take part in shadow trees
// (style's dom adapter). The Engine uses it to scope author rules to tree
// scopes and to apply :host, ::slotted() and ::part() rules.
type ShadowElement interface {
	Element
	// TreeScope returns an opaque comparable key of the shadow tree the
	// element is in, or nil (untyped) for the document tree.
	TreeScope() any
	// ScopeHost returns the host of the element's shadow tree (nil in the
	// document tree).
	ScopeHost() Element
	// ShadowScope returns the key of the element's own shadow root, or nil
	// if the element is not a shadow host.
	ShadowScope() any
	// AssignedSlot returns the slot the element is assigned to, or nil.
	AssignedSlot() Element
}

// CustomStateElement may be implemented to support :state().
type CustomStateElement interface{ HasCustomState(name string) bool }

// DirElement may be implemented by an Element to answer :dir() (returns
// "ltr" or "rtl"). Otherwise the dir attribute of ancestors is consulted.
type DirElement interface{ Dir() string }

// AttrNSElement may be implemented to support namespaced attribute
// selectors ([xlink|href]).
type AttrNSElement interface {
	AttrNS(namespace, local string) (string, bool)
}

// Combinator between compound selectors.
type Combinator uint8

const (
	CombNone Combinator = iota
	CombDescendant
	CombChild
	CombNextSibling
	CombSubsequentSibling
)

// PseudoElement identifies a pseudo-element.
type PseudoElement uint8

const (
	PseudoNone PseudoElement = iota
	PseudoBefore
	PseudoAfter
	PseudoFirstLine
	PseudoFirstLetter
	PseudoMarker
	PseudoPlaceholder
	PseudoSelection
	PseudoBackdrop
	PseudoFileSelectorButton
	// the ::-webkit-scrollbar parts of an element's scrollbars
	// (webkitscrollbar.go): the bar, its thumb, its track, the corner
	PseudoScrollbar
	PseudoScrollbarThumb
	PseudoScrollbarTrack
	PseudoScrollbarCorner
	PseudoUnsupported // e.g. ::-webkit-scrollbar-button: valid, never matches
)

var pseudoElementNames = map[string]PseudoElement{
	"before": PseudoBefore, "after": PseudoAfter, "first-line": PseudoFirstLine,
	"first-letter": PseudoFirstLetter, "marker": PseudoMarker,
	"placeholder": PseudoPlaceholder, "selection": PseudoSelection,
	"backdrop": PseudoBackdrop, "file-selector-button": PseudoFileSelectorButton,
	"-webkit-input-placeholder": PseudoPlaceholder, "-moz-placeholder": PseudoPlaceholder,
	"-moz-selection": PseudoSelection, "-webkit-file-upload-button": PseudoFileSelectorButton,
}

// view-transition pseudo-element kinds (Selector.vtPseudo).
const (
	vtRoot  = 1
	vtNamed = 2
)

// validPTNameAndClass validates the argument of a named view-transition
// pseudo-element: <pt-name-selector> <pt-class-selector>? |
// <pt-class-selector>, where <pt-name-selector> is * or a <custom-ident>
// and <pt-class-selector> is ['.' <custom-ident>]+ with no whitespace
// inside (css-view-transitions-2 §3).
func validPTNameAndClass(args []ComponentValue) bool {
	v := trimWS(args)
	if len(v) == 0 {
		return false
	}
	i := 0
	switch {
	case v[0].Delim('*'):
		i = 1
	case v[0].Type == IdentToken:
		if _, ok := customIdentCV(&v[0], "default"); !ok {
			return false
		}
		i = 1
	}
	for i < len(v) {
		if !v[i].Delim('.') || i+1 >= len(v) || v[i+1].Type != IdentToken {
			return false
		}
		if _, ok := customIdentCV(&v[i+1], "default"); !ok {
			return false
		}
		i += 2
	}
	return true
}

func (p PseudoElement) String() string {
	if s := scrollbarPseudoName(p); s != "" {
		return s
	}
	for k, v := range pseudoElementNames {
		if v == p && !strings.HasPrefix(k, "-") {
			return "::" + k
		}
	}
	return ""
}

// Specificity packs (a, b, c) as a<<20 | b<<10 | c, each saturating at 1023.
type Specificity uint32

// MakeSpecificity builds a Specificity.
func MakeSpecificity(a, b, c int) Specificity {
	sat := func(x int) uint32 {
		if x > 1023 {
			return 1023
		}
		if x < 0 {
			return 0
		}
		return uint32(x)
	}
	return Specificity(sat(a)<<20 | sat(b)<<10 | sat(c))
}

// Parts returns (ids, classes/attrs/pseudo-classes, types/pseudo-elements).
func (s Specificity) Parts() (a, b, c int) {
	return int(s >> 20), int(s>>10) & 1023, int(s) & 1023
}

func (s Specificity) add(o Specificity) Specificity {
	a1, b1, c1 := s.Parts()
	a2, b2, c2 := o.Parts()
	return MakeSpecificity(a1+a2, b1+b2, c1+c2)
}

type simpleKind uint8

const (
	skType simpleKind = iota
	skUniversal
	skID
	skClass
	skAttr
	skPseudoClass
	skNesting
	skHasAnchor
	skNever // unsupported -webkit- pseudo-element or similar
)

type nsMode uint8

const (
	nsAny  nsMode = iota // no namespace constraint
	nsNone               // |E: elements without namespace
	nsURI                // specific URI
)

type attrOp uint8

const (
	attrExists   attrOp = iota
	attrEquals          // =
	attrIncludes        // ~=
	attrDash            // |=
	attrPrefix          // ^=
	attrSuffix          // $=
	attrSubstr          // *=
)

type caseFlag uint8

const (
	caseDefault caseFlag = iota
	caseInsensitive
	caseSensitive
)

type pseudoClass uint8

const (
	pcRoot pseudoClass = iota
	pcFirstChild
	pcLastChild
	pcOnlyChild
	pcNthChild
	pcNthLastChild
	pcNthOfType
	pcNthLastOfType
	pcFirstOfType
	pcLastOfType
	pcOnlyOfType
	pcEmpty
	pcNot
	pcIs
	pcWhere
	pcHas
	pcLink
	pcVisited
	pcAnyLink
	pcState // generic Element.State
	pcLang
	pcDir
	pcScope
	pcHost // :host
	pcBlank
	pcHostFn      // :host(<compound>)
	pcHostContext // :host-context(<compound>)
	pcCustomState // :state(<ident>)
)

var simpleStatePseudo = map[string]ElementState{
	"hover": StateHover, "active": StateActive, "focus": StateFocus,
	"focus-visible": StateFocusVisible, "focus-within": StateFocusWithin,
	"checked": StateChecked, "indeterminate": StateIndeterminate,
	"disabled": StateDisabled, "enabled": StateEnabled, "target": StateTarget,
	"target-within":     StateTargetWithin,
	"placeholder-shown": StatePlaceholderShown, "required": StateRequired,
	"optional": StateOptional, "read-only": StateReadOnly, "read-write": StateReadWrite,
	"defined": StateDefined, "default": StateDefault, "valid": StateValid,
	"invalid": StateInvalid, "user-valid": StateUserValid, "user-invalid": StateUserInvalid,
	"in-range": StateInRange, "out-of-range": StateOutOfRange, "open": StateOpen,
	"modal": StateModal, "fullscreen": StateFullscreen, "popover-open": StatePopoverOpen,
	"autofill": StateAutofill, "-webkit-autofill": StateAutofill, "playing": StatePlaying,
	"paused": StatePaused, "-moz-focusring": StateFocusVisible,
	"-moz-read-only": StateReadOnly, "-moz-read-write": StateReadWrite,
	"-webkit-full-screen": StateFullscreen, "-moz-full-screen": StateFullscreen,
	"-moz-placeholder-shown": StatePlaceholderShown,
}

var simplePseudo = map[string]pseudoClass{
	"root": pcRoot, "first-child": pcFirstChild, "last-child": pcLastChild,
	"only-child": pcOnlyChild, "first-of-type": pcFirstOfType, "last-of-type": pcLastOfType,
	"only-of-type": pcOnlyOfType, "empty": pcEmpty, "link": pcLink, "visited": pcVisited,
	"any-link": pcAnyLink, "-webkit-any-link": pcAnyLink, "scope": pcScope,
	"host": pcHost, "blank": pcBlank,
}

// simple is a simple selector. A large sheet has tens of thousands of
// them, nearly all a class, an id or a type: what only the others need
// is behind x (TestRuleStructSizes).
type simple struct {
	kind   simpleKind
	pc     pseudoClass
	nsMode nsMode
	op     attrOp
	cf     caseFlag
	st     uint8        // the ElementState of a pcState (elState)
	name   string       // type name lowercased / id / class / attr name lowercased
	sub    SelectorList // selector list argument; parent list of a nesting selector
	x      *simpleExtra
}

// simpleExtra holds the rarely used parts of a simple selector.
type simpleExtra struct {
	nameRaw string // type and attribute names as written, when not the same as name
	ns      string // namespace URI (nsURI)
	value   string // attribute value
	a, b    int    // an+b
	args    []string
}

type compound struct {
	simples []simple
	comb    Combinator // relation to compounds[i+1] (the compound to the left)
}

// Selector is a complex selector. Compounds are stored right-to-left.
type Selector struct {
	compounds     []compound
	Specificity   Specificity
	cost          int32 // expanded size (computeCost)
	PseudoElement PseudoElement
	relative      bool // :has() argument: leftmost compound is the anchor
	hasNesting    bool
	// webkitScrollbar: the pseudo-element is a ::-webkit-scrollbar part
	// (webkitscrollbar.go), which takes the scrollbar pseudo-classes
	webkitScrollbar bool
	// vtPseudo marks a view-transition pseudo-element (PseudoUnsupported:
	// valid and supported, never generated): vtRoot for ::view-transition,
	// vtNamed for the functional ones (which may be followed by
	// :only-child).
	vtPseudo uint8

	// shadow is set for a ::slotted() or ::part() selector (few are).
	shadow *shadowSel
}

// shadowSel holds the ::slotted() or ::part() of a selector.
type shadowSel struct {
	// slotted is the argument of a ::slotted() pseudo-element (one
	// compound selector per entry); the compounds then describe the slot.
	slotted SelectorList
	// parts holds the names of a ::part() pseudo-element; the compounds
	// then describe the shadow host.
	parts []string
	// partSimples are pseudo-classes written after ::part(); they apply
	// to the part element.
	partSimples []simple
}

// IsShadowPseudo reports whether the selector uses ::slotted() or ::part().
func (s *Selector) IsShadowPseudo() bool {
	return s.shadow != nil && (s.shadow.slotted != nil || s.shadow.parts != nil)
}

// Accessors of the parts of simple and Selector that few selectors have.

// ext returns s.x, allocating it.
func (s *simple) ext() *simpleExtra {
	if s.x == nil {
		s.x = &simpleExtra{}
	}
	return s.x
}

// setRaw sets the name of a type or attribute selector as written (name
// is its ASCII lowercase form).
func (s *simple) setRaw(raw string) {
	s.name = asciiLower(raw)
	if raw != s.name {
		s.ext().nameRaw = raw
	} else if s.x != nil {
		s.x.nameRaw = ""
	}
}

// setNS sets the namespace constraint.
func (s *simple) setNS(mode nsMode, uri string) {
	s.nsMode = mode
	if uri != "" {
		s.ext().ns = uri
	} else if s.x != nil {
		s.x.ns = ""
	}
}

func (s *simple) setVal(v string)          { s.ext().value = v }
func (s *simple) setNth(a, b int)          { e := s.ext(); e.a, e.b = a, b }
func (s *simple) addArg(arg string)        { e := s.ext(); e.args = append(e.args, arg) }
func (s *simple) setState(st ElementState) { s.st = uint8(st) }

// raw returns the name of a type or attribute selector as written.
func (s *simple) raw() string {
	if s.x != nil && s.x.nameRaw != "" {
		return s.x.nameRaw
	}
	return s.name
}

// nsURI returns the namespace URI of an nsURI constraint.
func (s *simple) nsURI() string {
	if s.x != nil {
		return s.x.ns
	}
	return ""
}

// val returns the value of an attribute selector.
func (s *simple) val() string {
	if s.x != nil {
		return s.x.value
	}
	return ""
}

// nth returns a and b of an :nth-*() pseudo-class.
func (s *simple) nth() (a, b int) {
	if s.x != nil {
		return s.x.a, s.x.b
	}
	return 0, 0
}

// argList returns the arguments of :lang(), :dir() and :state().
func (s *simple) argList() []string {
	if s.x != nil {
		return s.x.args
	}
	return nil
}

// elState returns the element state of a pcState pseudo-class.
func (s *simple) elState() ElementState { return ElementState(s.st) }

// slotted returns the argument of the ::slotted() pseudo-element of s
// (nil without one), parts the names of its ::part() pseudo-element and
// partSimples the pseudo-classes written after ::part().
func (s *Selector) slotted() SelectorList {
	if s.shadow != nil {
		return s.shadow.slotted
	}
	return nil
}

func (s *Selector) parts() []string {
	if s.shadow != nil {
		return s.shadow.parts
	}
	return nil
}

func (s *Selector) partSimples() []simple {
	if s.shadow != nil {
		return s.shadow.partSimples
	}
	return nil
}

func (s *Selector) shadowPart() *shadowSel {
	if s.shadow == nil {
		s.shadow = &shadowSel{}
	}
	return s.shadow
}

func (s *Selector) setSlotted(l SelectorList) { s.shadowPart().slotted = l }
func (s *Selector) setParts(names []string)   { s.shadowPart().parts = names }
func (s *Selector) addPartSimple(x simple) {
	p := s.shadowPart()
	p.partSimples = append(p.partSimples, x)
}
func (s *Selector) costN() int    { return int(s.cost) }
func (s *Selector) setCost(n int) { s.cost = int32(n) }

// SelectorList is a comma-separated list of complex selectors.
type SelectorList []*Selector

// ErrInvalidSelector is returned for unparsable selectors.
var ErrInvalidSelector = errors.New("css: invalid selector")

// ParseSelector parses a selector list (as used by querySelector/matches).
func ParseSelector(src string) (SelectorList, error) {
	cvs := ParseComponentValues(src)
	return parseSelectorList(trimWS(cvs), nil, nil)
}

type selParseCtx struct {
	namespaces map[string]string
	defaultNS  string
	hasDefault bool
}

type nestCtx struct {
	parent SelectorList // resolved parent selectors (nil at top level)
	nested bool         // relative selectors allowed (nested style rule)
}

type selParser struct {
	v       []ComponentValue
	pos     int
	ctx     *selParseCtx
	nest    *nestCtx
	depth   int
	sawNest bool
	inHas   bool // :has() may not be nested inside :has()
	sc      *selScratch
}

// selScratch is the buffer in which the simple selectors of the compounds
// of a selector list are collected: complex copies them into one array of
// the exact size, so that a parsed selector keeps no append slack. The
// parsers of a list (its complex selectors and their nested lists) share
// it as a stack.
type selScratch struct {
	s   []simple
	max int // high-water mark of len(s): what to clear before reuse
}

// maxSelScratch: a larger buffer is not kept for reuse.
const maxSelScratch = 256

var selScratchPool = sync.Pool{New: func() any { return new(selScratch) }}

// push adds a simple selector to the compound being parsed.
func (sp *selParser) push(x simple) {
	if sp.sc == nil {
		sp.sc = new(selScratch)
	}
	sp.sc.s = append(sp.sc.s, x)
}

// mark returns the current top of the scratch stack, and popTo drops what
// was pushed after a mark.
func (sp *selParser) mark() int {
	if sp.sc == nil {
		return 0
	}
	return len(sp.sc.s)
}

func (sp *selParser) popTo(mark int) {
	if sc := sp.sc; sc != nil && len(sc.s) >= mark {
		sc.max = max(sc.max, len(sc.s))
		sc.s = sc.s[:mark]
	}
}

// pushed returns the simple selectors pushed since mark. The slice stays
// valid (and is not written to) when more are pushed, until popTo(mark).
func (sp *selParser) pushed(mark int) []simple {
	if sp.sc == nil || len(sp.sc.s) <= mark {
		return nil
	}
	n := len(sp.sc.s)
	return sp.sc.s[mark:n:n]
}

const maxSelectorDepth = 32

func parseSelectorList(v []ComponentValue, ctx *selParseCtx, nest *nestCtx) (SelectorList, error) {
	sc := selScratchPool.Get().(*selScratch)
	sp := &selParser{ctx: ctx, nest: nest, sc: sc}
	l, err := sp.list(v, false, false)
	// the buffer holds no live selector (complex pops what it pushed)
	sc.max = max(sc.max, len(sc.s))
	if cap(sc.s) > maxSelScratch {
		sc.s = nil
	} else {
		clear(sc.s[:sc.max])
		sc.s = sc.s[:0]
	}
	sc.max = 0
	selScratchPool.Put(sc)
	if err == nil && nest != nil && listCost(l) > maxSelectorCost {
		return nil, ErrInvalidSelector
	}
	return l, err
}

// list parses a comma-separated selector list. forgiving drops invalid
// entries; relative parses relative selectors (for :has).
func (sp *selParser) list(v []ComponentValue, forgiving, relative bool) (SelectorList, error) {
	if sp.depth > maxSelectorDepth {
		return nil, ErrInvalidSelector
	}
	var out SelectorList
	for _, part := range splitCommas(v) {
		part = trimWS(part)
		sub := &selParser{v: part, ctx: sp.ctx, nest: sp.nest, depth: sp.depth, inHas: sp.inHas, sc: sp.sc}
		sel, err := sub.complex(relative)
		if err != nil {
			if forgiving {
				continue
			}
			return nil, err
		}
		out = append(out, sel)
	}
	if len(out) == 0 && !forgiving {
		return nil, ErrInvalidSelector
	}
	return out, nil
}

func (sp *selParser) peek() *ComponentValue {
	if sp.pos < len(sp.v) {
		return &sp.v[sp.pos]
	}
	return nil
}

func (sp *selParser) skipWS() bool {
	had := false
	for sp.pos < len(sp.v) && sp.v[sp.pos].Type == WhitespaceToken {
		sp.pos++
		had = true
	}
	return had
}

func (sp *selParser) combinator() (Combinator, bool) {
	ws := sp.skipWS()
	c := sp.peek()
	if c == nil {
		return CombNone, false
	}
	if c.Type == DelimToken {
		switch c.Value {
		case ">":
			sp.pos++
			sp.skipWS()
			return CombChild, true
		case "+":
			sp.pos++
			sp.skipWS()
			return CombNextSibling, true
		case "~":
			sp.pos++
			sp.skipWS()
			return CombSubsequentSibling, true
		}
	}
	if ws {
		return CombDescendant, true
	}
	return CombNone, false
}

// complex parses a complex (or relative) selector.
func (sp *selParser) complex(relative bool) (*Selector, error) {
	if len(sp.v) == 0 {
		return nil, ErrInvalidSelector
	}
	sel := &Selector{}
	// the compounds are collected in the scratch buffer and copied below
	top := sp.mark()
	defer sp.popTo(top)
	var leftToRight []compound
	var combs []Combinator
	leading := CombNone
	if relative || (sp.nest != nil && sp.nest.nested) {
		sp.skipWS()
		if c := sp.peek(); c != nil && c.Type == DelimToken && (c.Value == ">" || c.Value == "+" || c.Value == "~") {
			leading, _ = sp.combinator()
		}
	}
	for {
		comp, pe, err := sp.compound(sel)
		if err != nil {
			return nil, err
		}
		leftToRight = append(leftToRight, comp)
		if pe != PseudoNone {
			sel.PseudoElement = pe
		}
		comb, ok := sp.combinator()
		if !ok {
			break
		}
		if sp.peek() == nil {
			if comb == CombDescendant {
				break
			}
			return nil, ErrInvalidSelector
		}
		if sel.PseudoElement != PseudoNone || sel.IsShadowPseudo() {
			return nil, ErrInvalidSelector // nothing may follow a pseudo-element
		}
		combs = append(combs, comb)
	}
	if sp.pos != len(sp.v) {
		return nil, ErrInvalidSelector
	}
	// relative selectors: prepend anchor / nesting compound
	if relative {
		if leading == CombNone {
			leading = CombDescendant
		}
		m := sp.mark()
		sp.push(simple{kind: skHasAnchor})
		leftToRight = append([]compound{{simples: sp.pushed(m)}}, leftToRight...)
		combs = append([]Combinator{leading}, combs...)
		sel.relative = true
	} else if sp.nest != nil && sp.nest.nested && !sp.sawNest {
		if leading == CombNone {
			leading = CombDescendant
		}
		m := sp.mark()
		sp.push(simple{kind: skNesting, sub: sp.nest.parent})
		leftToRight = append([]compound{{simples: sp.pushed(m)}}, leftToRight...)
		combs = append([]Combinator{leading}, combs...)
		sp.sawNest = true
	} else if leading != CombNone {
		return nil, ErrInvalidSelector
	}
	sel.hasNesting = sp.sawNest
	n := len(leftToRight)
	sel.compounds = make([]compound, n)
	// the simple selectors of all the compounds go into one array of the
	// exact size
	total := 0
	for i := range leftToRight {
		total += len(leftToRight[i].simples)
	}
	all := make([]simple, total)
	k := 0
	for i := 0; i < n; i++ {
		m := copy(all[k:], leftToRight[n-1-i].simples)
		sel.compounds[i].simples = all[k : k+m : k+m]
		k += m
		if i < n-1 {
			sel.compounds[i].comb = combs[n-2-i]
		}
	}
	sel.Specificity = computeSpecificity(sel)
	sel.setCost(computeCost(sel))
	return sel, nil
}

// maxSelectorCost caps the expanded size of a nested rule's selector
// list. Nesting selectors (&) share the parent rule's list by pointer, so
// "&,&{&,&{...}}" parses in linear time into a list whose expansion
// doubles per level. Matching memoizes nesting lists (matchNesting), but
// other walks may not; a nested rule whose list would expand past this
// many simple selectors is dropped as invalid. Real style sheets stay
// orders of magnitude below it.
const maxSelectorCost = 1 << 16

// computeCost returns the number of simple selectors of sel with every
// nesting selector and selector-list argument expanded, saturating at
// maxSelectorCost+1. Argument lists are already costed.
func computeCost(sel *Selector) int {
	n := 0
	add := func(l SelectorList) {
		n = satAdd(n, listCost(l))
	}
	for i := range sel.compounds {
		for j := range sel.compounds[i].simples {
			n = satAdd(n, 1)
			add(sel.compounds[i].simples[j].sub)
		}
	}
	add(sel.slotted())
	return n
}

// listCost is the expanded size of a selector list (see computeCost).
func listCost(l SelectorList) int {
	n := 0
	for _, s := range l {
		n = satAdd(n, s.costN())
	}
	return n
}

func satAdd(a, b int) int {
	if a+b > maxSelectorCost {
		return maxSelectorCost + 1
	}
	return a + b
}

func (sp *selParser) resolveNS(prefix string) (string, bool) {
	if sp.ctx == nil || sp.ctx.namespaces == nil {
		return "", false
	}
	u, ok := sp.ctx.namespaces[prefix]
	return u, ok
}

// compound parses one compound selector (possibly ending in a pseudo-element
// followed by user-action pseudo-classes).
func (sp *selParser) compound(sel *Selector) (compound, PseudoElement, error) {
	var c compound
	pe := PseudoNone
	start := sp.pos
	base := sp.mark()
	// type selector / universal with optional namespace prefix
	if s, ok, err := sp.typeSelector(); err != nil {
		return c, pe, err
	} else if ok {
		sp.push(s)
	}
	for {
		cv := sp.peek()
		if cv == nil {
			break
		}
		switch {
		case cv.Type == HashToken:
			if !cv.HashID {
				return c, pe, ErrInvalidSelector
			}
			if pe != PseudoNone || sel.IsShadowPseudo() {
				return c, pe, ErrInvalidSelector
			}
			sp.pos++
			sp.push(simple{kind: skID, name: cv.Value})
			continue
		case cv.Delim('.'):
			if pe != PseudoNone || sel.IsShadowPseudo() {
				return c, pe, ErrInvalidSelector
			}
			sp.pos++
			n := sp.peek()
			if n == nil || n.Type != IdentToken {
				return c, pe, ErrInvalidSelector
			}
			sp.pos++
			sp.push(simple{kind: skClass, name: n.Value})
			continue
		case cv.Type == LeftBracketToken:
			if pe != PseudoNone || sel.IsShadowPseudo() {
				return c, pe, ErrInvalidSelector
			}
			sp.pos++
			s, err := sp.attribute(cv.Children)
			if err != nil {
				return c, pe, err
			}
			sp.push(s)
			continue
		case cv.Delim('&'):
			sp.pos++
			sp.sawNest = true
			var parent SelectorList
			if sp.nest != nil {
				parent = sp.nest.parent
			}
			sp.push(simple{kind: skNesting, sub: parent})
			continue
		case cv.Type == ColonToken:
			sp.pos++
			n := sp.peek()
			if n == nil {
				return c, pe, ErrInvalidSelector
			}
			if n.Type == ColonToken {
				// pseudo-element
				sp.pos++
				n = sp.peek()
				if n == nil || pe != PseudoNone {
					return c, pe, ErrInvalidSelector
				}
				sp.pos++
				if n.Type == FunctionToken && !sel.IsShadowPseudo() {
					switch asciiLower(n.Value) {
					case "slotted":
						sub := sp.subParser()
						list, err := sub.list(trimWS(n.Children), false, false)
						if err != nil || len(list) != 1 {
							return c, pe, ErrInvalidSelector
						}
						for _, x := range list {
							if len(x.compounds) != 1 || x.PseudoElement != PseudoNone || x.IsShadowPseudo() {
								return c, pe, ErrInvalidSelector
							}
						}
						sel.setSlotted(list)
						continue
					case "part":
						var names []string
						for _, a := range n.Children {
							switch a.Type {
							case WhitespaceToken:
							case IdentToken:
								names = append(names, a.Value)
							default:
								return c, pe, ErrInvalidSelector
							}
						}
						if len(names) == 0 {
							return c, pe, ErrInvalidSelector
						}
						sel.setParts(names)
						continue
					}
				}
				if n.Type == IdentToken {
					name := asciiLower(n.Value)
					if p, ok := pseudoElementNames[name]; ok {
						pe = p
					} else if name == "view-transition" && !sel.IsShadowPseudo() {
						pe = PseudoUnsupported
						sel.vtPseudo = vtRoot
					} else if strings.HasPrefix(name, "-webkit-") || strings.HasPrefix(name, "-moz-") {
						// unknown prefixed ones never match; the scrollbar
						// parts style the element's scrollbars
						// (webkitscrollbar.go)
						pe = webkitScrollbarPseudo(name)
						sel.webkitScrollbar = strings.HasPrefix(name, "-webkit-scrollbar") || name == "-webkit-resizer"
					} else {
						return c, pe, ErrInvalidSelector
					}
					continue
				}
				if n.Type == FunctionToken {
					name := asciiLower(n.Value)
					switch name {
					case "highlight", "cue":
						pe = PseudoUnsupported
						continue
					case "view-transition-group", "view-transition-image-pair", "view-transition-old", "view-transition-new":
						if sel.IsShadowPseudo() || !validPTNameAndClass(n.Children) {
							return c, pe, ErrInvalidSelector
						}
						pe = PseudoUnsupported
						sel.vtPseudo = vtNamed
						continue
					}
				}
				return c, pe, ErrInvalidSelector
			}
			if n.Type == IdentToken {
				sp.pos++
				name := asciiLower(n.Value)
				// legacy single-colon pseudo-elements
				switch name {
				case "before", "after", "first-line", "first-letter":
					if pe != PseudoNone {
						return c, pe, ErrInvalidSelector
					}
					pe = pseudoElementNames[name]
					continue
				}
				if sel.vtPseudo != 0 {
					// view-transition pseudo-elements take no user-action
					// pseudo-classes; the named ones accept :only-child
					// (which never matches: the pseudo-element is never
					// generated)
					if sel.vtPseudo == vtNamed && name == "only-child" {
						continue
					}
					return c, pe, ErrInvalidSelector
				}
				if pe != PseudoNone && sel.webkitScrollbar {
					// the scrollbar pseudo-classes (webkitscrollbar.go)
					ok, never := scrollbarPseudoClass(name)
					if !ok {
						return c, pe, ErrInvalidSelector
					}
					if never {
						pe = PseudoUnsupported
					}
					continue
				}
				if pe != PseudoNone || sel.IsShadowPseudo() {
					// only user-action pseudo-classes may follow a pseudo-element
					switch name {
					case "hover", "active", "focus", "focus-visible", "focus-within":
					default:
						if pe != PseudoNone || sel.slotted() != nil {
							return c, pe, ErrInvalidSelector
						}
					}
				}
				if st, ok := simpleStatePseudo[name]; ok {
					x := simple{kind: skPseudoClass, pc: pcState, name: name}
					x.setState(st)
					if sel.parts() != nil && pe == PseudoNone {
						sel.addPartSimple(x)
						continue
					}
					sp.push(x)
					continue
				}
				if pc, ok := simplePseudo[name]; ok {
					if sel.parts() != nil {
						return c, pe, ErrInvalidSelector
					}
					sp.push(simple{kind: skPseudoClass, pc: pc, name: name})
					continue
				}
				return c, pe, ErrInvalidSelector
			}
			if n.Type == FunctionToken {
				if pe != PseudoNone || sel.slotted() != nil {
					return c, pe, ErrInvalidSelector
				}
				sp.pos++
				s, err := sp.functionalPseudo(n)
				if err != nil {
					return c, pe, err
				}
				if sel.parts() != nil {
					if s.pc != pcCustomState && s.pc != pcNot && s.pc != pcIs && s.pc != pcWhere {
						return c, pe, ErrInvalidSelector
					}
					sel.addPartSimple(s)
					continue
				}
				sp.push(s)
				continue
			}
			return c, pe, ErrInvalidSelector
		}
		break
	}
	if sp.pos == start {
		return c, pe, ErrInvalidSelector
	}
	c.simples = sp.pushed(base)
	return c, pe, nil
}

// typeSelector parses [ns|]name or [ns|]* if present.
func (sp *selParser) typeSelector() (simple, bool, error) {
	cv := sp.peek()
	if cv == nil {
		return simple{}, false, nil
	}
	var s simple
	// default namespace applies to type and universal selectors
	if sp.ctx != nil && sp.ctx.hasDefault {
		s.setNS(nsURI, sp.ctx.defaultNS)
	}
	readName := func(c *ComponentValue) (string, bool, bool) { // name, isUniversal, ok
		if c == nil {
			return "", false, false
		}
		if c.Type == IdentToken {
			return c.Value, false, true
		}
		if c.Delim('*') {
			return "", true, true
		}
		return "", false, false
	}
	next := func(i int) *ComponentValue {
		if sp.pos+i < len(sp.v) {
			return &sp.v[sp.pos+i]
		}
		return nil
	}
	if cv.Delim('|') {
		// |name : no namespace
		name, univ, ok := readName(next(1))
		if !ok {
			return s, false, ErrInvalidSelector
		}
		sp.pos += 2
		s.setNS(nsNone, "")
		return finishType(s, name, univ), true, nil
	}
	name, univ, ok := readName(cv)
	if !ok {
		return s, false, nil
	}
	if n := next(1); n != nil && n.Delim('|') {
		if n2 := next(2); n2 != nil && (n2.Type == IdentToken || n2.Delim('*')) {
			// ns|name
			if univ {
				s.setNS(nsAny, "")
			} else {
				uri, ok := sp.resolveNS(name)
				if !ok {
					return s, false, ErrInvalidSelector
				}
				s.setNS(nsURI, uri)
			}
			lname, luniv, _ := readName(n2)
			sp.pos += 3
			return finishType(s, lname, luniv), true, nil
		}
		// "a|" followed by something else (e.g. attribute selector context) - invalid here
		return s, false, ErrInvalidSelector
	}
	sp.pos++
	return finishType(s, name, univ), true, nil
}

func finishType(s simple, name string, univ bool) simple {
	if univ {
		s.kind = skUniversal
		return s
	}
	s.kind = skType
	s.setRaw(name)
	return s
}

func (sp *selParser) attribute(v []ComponentValue) (simple, error) {
	s := simple{kind: skAttr}
	v = trimWS(v)
	i := 0
	at := func(k int) *ComponentValue {
		if k < len(v) {
			return &v[k]
		}
		return nil
	}
	// [ns|attr], [|attr], [*|attr], [attr]
	c := at(0)
	if c == nil {
		return s, ErrInvalidSelector
	}
	if c.Delim('|') {
		n := at(1)
		if n == nil || n.Type != IdentToken {
			return s, ErrInvalidSelector
		}
		s.nsMode = nsNone
		s.setRaw(n.Value)
		i = 2
	} else if (c.Type == IdentToken || c.Delim('*')) && at(1) != nil && at(1).Delim('|') && at(2) != nil && at(2).Type == IdentToken {
		if c.Delim('*') {
			s.nsMode = nsAny
		} else {
			uri, ok := sp.resolveNS(c.Value)
			if !ok {
				return s, ErrInvalidSelector
			}
			s.setNS(nsURI, uri)
		}
		s.setRaw(at(2).Value)
		i = 3
	} else if c.Type == IdentToken {
		s.nsMode = nsNone // unprefixed attribute selectors match null namespace
		s.setRaw(c.Value)
		i = 1
	} else {
		return s, ErrInvalidSelector
	}
	for i < len(v) && v[i].Type == WhitespaceToken {
		i++
	}
	if i == len(v) {
		s.op = attrExists
		return s, nil
	}
	op := at(i)
	if op.Type != DelimToken {
		return s, ErrInvalidSelector
	}
	switch op.Value {
	case "=":
		s.op = attrEquals
		i++
	case "~", "|", "^", "$", "*":
		if n := at(i + 1); n == nil || !n.Delim('=') {
			return s, ErrInvalidSelector
		}
		s.op = map[string]attrOp{"~": attrIncludes, "|": attrDash, "^": attrPrefix, "$": attrSuffix, "*": attrSubstr}[op.Value]
		i += 2
	default:
		return s, ErrInvalidSelector
	}
	for i < len(v) && v[i].Type == WhitespaceToken {
		i++
	}
	val := at(i)
	if val == nil || (val.Type != IdentToken && val.Type != StringToken) {
		return s, ErrInvalidSelector
	}
	s.setVal(val.Value)
	i++
	for i < len(v) && v[i].Type == WhitespaceToken {
		i++
	}
	if f := at(i); f != nil {
		if f.Type != IdentToken {
			return s, ErrInvalidSelector
		}
		switch asciiLower(f.Value) {
		case "i":
			s.cf = caseInsensitive
		case "s":
			s.cf = caseSensitive
		default:
			return s, ErrInvalidSelector
		}
		i++
		for i < len(v) && v[i].Type == WhitespaceToken {
			i++
		}
	}
	if i != len(v) {
		return s, ErrInvalidSelector
	}
	return s, nil
}

func (sp *selParser) subParser() *selParser {
	var n *nestCtx
	if sp.nest != nil {
		n = &nestCtx{parent: sp.nest.parent}
	}
	return &selParser{ctx: sp.ctx, nest: n, depth: sp.depth + 1, inHas: sp.inHas, sc: sp.sc}
}

func (sp *selParser) functionalPseudo(fn *ComponentValue) (simple, error) {
	name := asciiLower(fn.Value)
	args := trimWS(fn.Children)
	s := simple{kind: skPseudoClass, name: name}
	if sp.depth+1 > maxSelectorDepth {
		return s, ErrInvalidSelector
	}
	switch name {
	case "not", "is", "where", "matches", "-webkit-any", "-moz-any", "has":
		sub := sp.subParser()
		var list SelectorList
		var err error
		switch name {
		case "not":
			s.pc = pcNot
			list, err = sub.list(args, false, false)
		case "has":
			if sp.inHas {
				return s, ErrInvalidSelector
			}
			s.pc = pcHas
			sub.inHas = true
			list, err = sub.list(args, false, true)
		case "where":
			s.pc = pcWhere
			list, err = sub.list(args, true, false)
		default:
			s.pc = pcIs
			list, err = sub.list(args, true, false)
		}
		if err != nil {
			return s, err
		}
		if sub.sawNest {
			sp.sawNest = true
		}
		// pseudo-elements are not valid inside these
		for _, x := range list {
			if x.PseudoElement != PseudoNone {
				if name == "is" || name == "where" || name == "matches" {
					continue
				}
				return s, ErrInvalidSelector
			}
			if x.hasNesting {
				sp.sawNest = true
			}
		}
		s.sub = list
		return s, nil
	case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type":
		a, b, rest, ok := parseANB(args)
		if !ok {
			return s, ErrInvalidSelector
		}
		s.setNth(a, b)
		s.pc = map[string]pseudoClass{"nth-child": pcNthChild, "nth-last-child": pcNthLastChild, "nth-of-type": pcNthOfType, "nth-last-of-type": pcNthLastOfType}[name]
		rest = trimWS(rest)
		if len(rest) > 0 {
			if s.pc != pcNthChild && s.pc != pcNthLastChild {
				return s, ErrInvalidSelector
			}
			if rest[0].Type != IdentToken || !strings.EqualFold(rest[0].Value, "of") {
				return s, ErrInvalidSelector
			}
			sub := sp.subParser()
			list, err := sub.list(trimWS(rest[1:]), false, false)
			if err != nil {
				return s, err
			}
			s.sub = list
		}
		return s, nil
	case "lang":
		s.pc = pcLang
		for _, part := range splitCommas(args) {
			part = trimWS(part)
			if len(part) != 1 || (part[0].Type != IdentToken && part[0].Type != StringToken) {
				return s, ErrInvalidSelector
			}
			s.addArg(part[0].Value)
		}
		if len(s.argList()) == 0 {
			return s, ErrInvalidSelector
		}
		return s, nil
	case "dir":
		s.pc = pcDir
		if len(args) != 1 || args[0].Type != IdentToken {
			return s, ErrInvalidSelector
		}
		d := asciiLower(args[0].Value)
		if d != "ltr" && d != "rtl" {
			// unknown directions are valid but never match
			d = "?"
		}
		s.addArg(d)
		return s, nil
	case "host", "host-context":
		sub := sp.subParser()
		list, err := sub.list(args, false, false)
		if err != nil || len(list) != 1 || len(list[0].compounds) != 1 || list[0].PseudoElement != PseudoNone || list[0].IsShadowPseudo() {
			return s, ErrInvalidSelector
		}
		s.sub = list
		if name == "host" {
			s.pc = pcHostFn
		} else {
			s.pc = pcHostContext
		}
		return s, nil
	case "state":
		if len(args) != 1 || args[0].Type != IdentToken {
			return s, ErrInvalidSelector
		}
		s.pc = pcCustomState
		s.addArg(args[0].Value)
		return s, nil
	}
	return s, ErrInvalidSelector
}

// parseANB parses the An+B microsyntax; rest holds the remaining values.
func parseANB(v []ComponentValue) (a, b int, rest []ComponentValue, ok bool) {
	i := 0
	skip := func() {
		for i < len(v) && v[i].Type == WhitespaceToken {
			i++
		}
	}
	at := func() *ComponentValue {
		if i < len(v) {
			return &v[i]
		}
		return nil
	}
	clampInt := func(f float64) int {
		if f > 1e9 {
			return 1e9
		}
		if f < -1e9 {
			return -1e9
		}
		return int(f)
	}
	// trailing "[+-] B" or signed integer
	tail := func(a int) (int, int, []ComponentValue, bool) {
		save := i
		skip()
		c := at()
		if c == nil {
			return a, 0, nil, true
		}
		if c.Type == NumberToken && c.IsInt && (strings.HasPrefix(c.Repr, "+") || strings.HasPrefix(c.Repr, "-")) {
			i++
			return a, clampInt(c.Num), v[i:], true
		}
		if c.Delim('+') || c.Delim('-') {
			sign := 1
			if c.Delim('-') {
				sign = -1
			}
			i++
			skip()
			n := at()
			if n == nil || n.Type != NumberToken || !n.IsInt || strings.HasPrefix(n.Repr, "+") || strings.HasPrefix(n.Repr, "-") {
				return 0, 0, nil, false
			}
			i++
			return a, sign * clampInt(n.Num), v[i:], true
		}
		i = save
		return a, 0, v[i:], true
	}
	signless := func() (int, bool) {
		skip()
		n := at()
		if n == nil || n.Type != NumberToken || !n.IsInt || strings.HasPrefix(n.Repr, "+") || strings.HasPrefix(n.Repr, "-") {
			return 0, false
		}
		i++
		return clampInt(n.Num), true
	}
	// parse "n..." ident patterns (lowercased) with given A
	identForm := func(id string, a int) (int, int, []ComponentValue, bool) {
		switch {
		case id == "n":
			return tail(a)
		case id == "n-":
			b, ok := signless()
			if !ok {
				return 0, 0, nil, false
			}
			return a, -b, v[i:], true
		case strings.HasPrefix(id, "n-"):
			d := id[2:]
			for _, r := range d {
				if !isDigit(r) {
					return 0, 0, nil, false
				}
			}
			n, err := strconv.Atoi(d)
			if err != nil {
				n = 1e9
			}
			return a, -clampInt(float64(n)), v[i:], true
		}
		return 0, 0, nil, false
	}
	skip()
	c := at()
	if c == nil {
		return 0, 0, nil, false
	}
	switch c.Type {
	case IdentToken:
		id := asciiLower(c.Value)
		i++
		switch id {
		case "odd":
			return 2, 1, v[i:], true
		case "even":
			return 2, 0, v[i:], true
		}
		if strings.HasPrefix(id, "-") {
			return identForm(id[1:], -1)
		}
		return identForm(id, 1)
	case DelimToken:
		if c.Value == "+" && i+1 < len(v) && v[i+1].Type == IdentToken {
			id := asciiLower(v[i+1].Value)
			i += 2
			if strings.HasPrefix(id, "-") {
				return 0, 0, nil, false
			}
			return identForm(id, 1)
		}
		return 0, 0, nil, false
	case NumberToken:
		if !c.IsInt {
			return 0, 0, nil, false
		}
		i++
		return 0, clampInt(c.Num), v[i:], true
	case DimensionToken:
		if !c.IsInt {
			return 0, 0, nil, false
		}
		i++
		return identForm(asciiLower(c.Unit), clampInt(c.Num))
	}
	return 0, 0, nil, false
}

func computeSpecificity(sel *Selector) Specificity {
	var sp Specificity
	for i := range sel.compounds {
		for j := range sel.compounds[i].simples {
			sp = sp.add(simpleSpecificity(&sel.compounds[i].simples[j]))
		}
	}
	if sel.PseudoElement != PseudoNone {
		sp = sp.add(MakeSpecificity(0, 0, 1))
	}
	if sel.slotted() != nil {
		sp = sp.add(MakeSpecificity(0, 0, 1)).add(maxSpecificity(sel.slotted()))
	}
	if sel.parts() != nil {
		sp = sp.add(MakeSpecificity(0, 0, 1))
		ps := sel.partSimples()
		for i := range ps {
			sp = sp.add(simpleSpecificity(&ps[i]))
		}
	}
	return sp
}

func maxSpecificity(l SelectorList) Specificity {
	var m Specificity
	for _, s := range l {
		if s.Specificity > m {
			m = s.Specificity
		}
	}
	return m
}

func simpleSpecificity(s *simple) Specificity {
	switch s.kind {
	case skID:
		return MakeSpecificity(1, 0, 0)
	case skClass, skAttr:
		return MakeSpecificity(0, 1, 0)
	case skType:
		return MakeSpecificity(0, 0, 1)
	case skNesting:
		return maxSpecificity(s.sub)
	case skPseudoClass:
		switch s.pc {
		case pcWhere:
			return 0
		case pcIs, pcNot, pcHas:
			return maxSpecificity(s.sub)
		case pcNthChild, pcNthLastChild, pcHostFn, pcHostContext:
			return MakeSpecificity(0, 1, 0).add(maxSpecificity(s.sub))
		}
		return MakeSpecificity(0, 1, 0)
	}
	return 0
}

// String returns a debug serialization of the selector.
func (s *Selector) String() string {
	var b strings.Builder
	for i := len(s.compounds) - 1; i >= 0; i-- {
		c := s.compounds[i]
		for _, x := range c.simples {
			b.WriteString(x.String())
		}
		if i > 0 {
			// compounds[i-1].comb relates it to compounds[i] (its left).
			switch s.compounds[i-1].comb {
			case CombDescendant:
				b.WriteString(" ")
			case CombChild:
				b.WriteString(" > ")
			case CombNextSibling:
				b.WriteString(" + ")
			case CombSubsequentSibling:
				b.WriteString(" ~ ")
			}
		}
	}
	if s.slotted() != nil {
		b.WriteString("::slotted(" + s.slotted().String() + ")")
	}
	if s.parts() != nil {
		b.WriteString("::part(" + strings.Join(s.parts(), " ") + ")")
	}
	if s.PseudoElement != PseudoNone {
		b.WriteString(s.PseudoElement.String())
	}
	if s.relative {
		// the anchor compound of a :has() argument is empty
		return strings.TrimPrefix(b.String(), " ")
	}
	return b.String()
}

func (l SelectorList) String() string {
	parts := make([]string, len(l))
	for i, s := range l {
		parts[i] = s.String()
	}
	return strings.Join(parts, ", ")
}

// TestsAttr reports whether any selector in l tests an attribute with the
// given name (ASCII case-insensitive), at any depth inside functional
// pseudo-classes, ::slotted(), ::part() pseudo-classes or nesting lists.
// The walk is bounded (depth and node count); when a bound is hit it
// answers true (conservative).
func (l SelectorList) TestsAttr(name string) bool {
	low := asciiLower(name)
	budget := 1 << 16
	return listTestsAttr(l, low, 0, &budget)
}

func listTestsAttr(l SelectorList, low string, depth int, budget *int) bool {
	if depth > maxSelectorDepth+2 {
		return true
	}
	for _, s := range l {
		if s == nil {
			continue
		}
		for i := range s.compounds {
			for j := range s.compounds[i].simples {
				if simpleTestsAttr(&s.compounds[i].simples[j], low, depth, budget) {
					return true
				}
			}
		}
		for j := range s.partSimples() {
			if simpleTestsAttr(&s.partSimples()[j], low, depth, budget) {
				return true
			}
		}
		if listTestsAttr(s.slotted(), low, depth+1, budget) {
			return true
		}
	}
	return false
}

func simpleTestsAttr(x *simple, low string, depth int, budget *int) bool {
	if *budget--; *budget < 0 {
		return true
	}
	if x.kind == skAttr && x.name == low {
		return true
	}
	if x.sub != nil {
		return listTestsAttr(x.sub, low, depth+1, budget)
	}
	return false
}

func (s simple) String() string {
	switch s.kind {
	case skType:
		return s.raw()
	case skUniversal:
		return "*"
	case skID:
		return "#" + SerializeIdent(s.name)
	case skClass:
		return "." + SerializeIdent(s.name)
	case skAttr:
		ops := [...]string{"", "=", "~=", "|=", "^=", "$=", "*="}
		r := "[" + s.raw()
		if s.op != attrExists {
			r += ops[s.op] + SerializeString(s.val())
		}
		if s.cf == caseInsensitive {
			r += " i"
		} else if s.cf == caseSensitive {
			r += " s"
		}
		return r + "]"
	case skNesting:
		return "&"
	case skHasAnchor:
		return ""
	case skPseudoClass:
		switch s.pc {
		case pcNot, pcIs, pcWhere, pcHas, pcHostFn, pcHostContext:
			return ":" + s.name + "(" + s.sub.String() + ")"
		case pcNthChild, pcNthLastChild, pcNthOfType, pcNthLastOfType:
			na, nb := s.nth()
			r := ":" + s.name + "(" + strconv.Itoa(na) + "n"
			if nb >= 0 {
				r += "+"
			}
			r += strconv.Itoa(nb)
			if s.sub != nil {
				r += " of " + s.sub.String()
			}
			return r + ")"
		case pcLang, pcDir, pcCustomState:
			return ":" + s.name + "(" + strings.Join(s.argList(), ", ") + ")"
		}
		return ":" + s.name
	}
	return ""
}

var stateNameList = [...]string{
	StateHover: "hover", StateActive: "active", StateFocus: "focus", StateFocusVisible: "focus-visible",
	StateFocusWithin: "focus-within", StateChecked: "checked", StateIndeterminate: "indeterminate",
	StateDisabled: "disabled", StateEnabled: "enabled", StateLink: "link", StateVisited: "visited",
	StateTarget: "target", StateTargetWithin: "target-within", StatePlaceholderShown: "placeholder-shown",
	StateRequired: "required", StateOptional: "optional", StateReadOnly: "read-only", StateReadWrite: "read-write",
	StateDefined: "defined", StateDefault: "default", StateValid: "valid", StateInvalid: "invalid",
	StateUserValid: "user-valid", StateUserInvalid: "user-invalid", StateInRange: "in-range",
	StateOutOfRange: "out-of-range", StateOpen: "open", StateModal: "modal", StateFullscreen: "fullscreen",
	StatePopoverOpen: "popover-open", StateAutofill: "autofill", StatePlaying: "playing", StatePaused: "paused",
}

// String returns the pseudo-class name of the state (without ':'), suitable
// for mapping onto the DOM's own state constants.
func (s ElementState) String() string {
	if int(s) < len(stateNameList) {
		return stateNameList[s]
	}
	return ""
}

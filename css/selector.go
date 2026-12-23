package css

import (
	"errors"
	"strconv"
	"strings"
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
	PseudoUnsupported // e.g. ::-webkit-scrollbar: valid, never matches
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
	pcHost        // :host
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

type simple struct {
	kind    simpleKind
	name    string // type name lowercased / id / class / attr name lowercased
	nameRaw string // as written (type & attribute names)
	ns      string
	nsMode  nsMode
	op      attrOp
	value   string
	cf      caseFlag
	pc      pseudoClass
	state   ElementState
	a, b    int
	sub     SelectorList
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
	PseudoElement PseudoElement
	relative      bool // :has() argument: leftmost compound is the anchor
	hasNesting    bool
	cost          int // expanded size (computeCost)
	// webkitScrollbar: the pseudo-element is ::-webkit-scrollbar
	// (PseudoUnsupported; see webkitscrollbar.go)
	webkitScrollbar bool
	// vtPseudo marks a view-transition pseudo-element (PseudoUnsupported:
	// valid and supported, never generated): vtRoot for ::view-transition,
	// vtNamed for the functional ones (which may be followed by
	// :only-child).
	vtPseudo uint8

	// Slotted is the argument of a ::slotted() pseudo-element (one
	// compound selector per entry); the compounds then describe the slot.
	Slotted SelectorList
	// Parts holds the names of a ::part() pseudo-element; the compounds
	// then describe the shadow host.
	Parts []string
	// PartSimples are pseudo-classes written after ::part(); they apply
	// to the part element.
	PartSimples []simple
}

// IsShadowPseudo reports whether the selector uses ::slotted() or ::part().
func (s *Selector) IsShadowPseudo() bool { return s.Slotted != nil || s.Parts != nil }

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
}

const maxSelectorDepth = 32

func parseSelectorList(v []ComponentValue, ctx *selParseCtx, nest *nestCtx) (SelectorList, error) {
	sp := &selParser{ctx: ctx, nest: nest}
	l, err := sp.list(v, false, false)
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
		sub := &selParser{v: part, ctx: sp.ctx, nest: sp.nest, depth: sp.depth, inHas: sp.inHas}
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
		leftToRight = append([]compound{{simples: []simple{{kind: skHasAnchor}}}}, leftToRight...)
		combs = append([]Combinator{leading}, combs...)
		sel.relative = true
	} else if sp.nest != nil && sp.nest.nested && !sp.sawNest {
		if leading == CombNone {
			leading = CombDescendant
		}
		leftToRight = append([]compound{{simples: []simple{{kind: skNesting, sub: sp.nest.parent}}}}, leftToRight...)
		combs = append([]Combinator{leading}, combs...)
		sp.sawNest = true
	} else if leading != CombNone {
		return nil, ErrInvalidSelector
	}
	sel.hasNesting = sp.sawNest
	n := len(leftToRight)
	sel.compounds = make([]compound, n)
	for i := 0; i < n; i++ {
		sel.compounds[i] = leftToRight[n-1-i]
		if i < n-1 {
			sel.compounds[i].comb = combs[n-2-i]
		}
	}
	sel.Specificity = computeSpecificity(sel)
	sel.cost = computeCost(sel)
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
	add(sel.Slotted)
	return n
}

// listCost is the expanded size of a selector list (see computeCost).
func listCost(l SelectorList) int {
	n := 0
	for _, s := range l {
		n = satAdd(n, s.cost)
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
	// type selector / universal with optional namespace prefix
	if s, ok, err := sp.typeSelector(); err != nil {
		return c, pe, err
	} else if ok {
		c.simples = append(c.simples, s)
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
			c.simples = append(c.simples, simple{kind: skID, name: cv.Value})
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
			c.simples = append(c.simples, simple{kind: skClass, name: n.Value})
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
			c.simples = append(c.simples, s)
			continue
		case cv.Delim('&'):
			sp.pos++
			sp.sawNest = true
			var parent SelectorList
			if sp.nest != nil {
				parent = sp.nest.parent
			}
			c.simples = append(c.simples, simple{kind: skNesting, sub: parent})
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
						sel.Slotted = list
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
						sel.Parts = names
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
						pe = PseudoUnsupported
						// never matches, but hiding it hides the originating
						// element's scrollbars (webkitscrollbar.go)
						sel.webkitScrollbar = name == "-webkit-scrollbar"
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
				if pe != PseudoNone || sel.IsShadowPseudo() {
					// only user-action pseudo-classes may follow a pseudo-element
					switch name {
					case "hover", "active", "focus", "focus-visible", "focus-within":
					default:
						if pe != PseudoNone || sel.Slotted != nil {
							return c, pe, ErrInvalidSelector
						}
					}
				}
				if st, ok := simpleStatePseudo[name]; ok {
					x := simple{kind: skPseudoClass, pc: pcState, state: st, name: name}
					if sel.Parts != nil && pe == PseudoNone {
						sel.PartSimples = append(sel.PartSimples, x)
						continue
					}
					c.simples = append(c.simples, x)
					continue
				}
				if pc, ok := simplePseudo[name]; ok {
					if sel.Parts != nil {
						return c, pe, ErrInvalidSelector
					}
					c.simples = append(c.simples, simple{kind: skPseudoClass, pc: pc, name: name})
					continue
				}
				return c, pe, ErrInvalidSelector
			}
			if n.Type == FunctionToken {
				if pe != PseudoNone || sel.Slotted != nil {
					return c, pe, ErrInvalidSelector
				}
				sp.pos++
				s, err := sp.functionalPseudo(n)
				if err != nil {
					return c, pe, err
				}
				if sel.Parts != nil {
					if s.pc != pcCustomState && s.pc != pcNot && s.pc != pcIs && s.pc != pcWhere {
						return c, pe, ErrInvalidSelector
					}
					sel.PartSimples = append(sel.PartSimples, s)
					continue
				}
				c.simples = append(c.simples, s)
				continue
			}
			return c, pe, ErrInvalidSelector
		}
		break
	}
	if sp.pos == start {
		return c, pe, ErrInvalidSelector
	}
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
		s.nsMode = nsURI
		s.ns = sp.ctx.defaultNS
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
		s.nsMode, s.ns = nsNone, ""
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
				s.nsMode, s.ns = nsAny, ""
			} else {
				uri, ok := sp.resolveNS(name)
				if !ok {
					return s, false, ErrInvalidSelector
				}
				s.nsMode, s.ns = nsURI, uri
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
	s.nameRaw = name
	s.name = asciiLower(name)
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
		s.nameRaw = n.Value
		i = 2
	} else if (c.Type == IdentToken || c.Delim('*')) && at(1) != nil && at(1).Delim('|') && at(2) != nil && at(2).Type == IdentToken {
		if c.Delim('*') {
			s.nsMode = nsAny
		} else {
			uri, ok := sp.resolveNS(c.Value)
			if !ok {
				return s, ErrInvalidSelector
			}
			s.nsMode, s.ns = nsURI, uri
		}
		s.nameRaw = at(2).Value
		i = 3
	} else if c.Type == IdentToken {
		s.nsMode = nsNone // unprefixed attribute selectors match null namespace
		s.nameRaw = c.Value
		i = 1
	} else {
		return s, ErrInvalidSelector
	}
	s.name = asciiLower(s.nameRaw)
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
	s.value = val.Value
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
	return &selParser{ctx: sp.ctx, nest: n, depth: sp.depth + 1, inHas: sp.inHas}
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
		s.a, s.b = a, b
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
			s.args = append(s.args, part[0].Value)
		}
		if len(s.args) == 0 {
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
		s.args = []string{d}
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
		s.args = []string{args[0].Value}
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
	if sel.Slotted != nil {
		sp = sp.add(MakeSpecificity(0, 0, 1)).add(maxSpecificity(sel.Slotted))
	}
	if sel.Parts != nil {
		sp = sp.add(MakeSpecificity(0, 0, 1))
		for i := range sel.PartSimples {
			sp = sp.add(simpleSpecificity(&sel.PartSimples[i]))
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
	if s.Slotted != nil {
		b.WriteString("::slotted(" + s.Slotted.String() + ")")
	}
	if s.Parts != nil {
		b.WriteString("::part(" + strings.Join(s.Parts, " ") + ")")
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

func (s simple) String() string {
	switch s.kind {
	case skType:
		return s.nameRaw
	case skUniversal:
		return "*"
	case skID:
		return "#" + SerializeIdent(s.name)
	case skClass:
		return "." + SerializeIdent(s.name)
	case skAttr:
		ops := [...]string{"", "=", "~=", "|=", "^=", "$=", "*="}
		r := "[" + s.nameRaw
		if s.op != attrExists {
			r += ops[s.op] + SerializeString(s.value)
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
			r := ":" + s.name + "(" + strconv.Itoa(s.a) + "n"
			if s.b >= 0 {
				r += "+"
			}
			r += strconv.Itoa(s.b)
			if s.sub != nil {
				r += " of " + s.sub.String()
			}
			return r + ")"
		case pcLang, pcDir, pcCustomState:
			return ":" + s.name + "(" + strings.Join(s.args, ", ") + ")"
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

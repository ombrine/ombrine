package css

import (
	"reflect"
	"strings"
)

// MatchContext carries state for selector matching.
type MatchContext struct {
	// Scope is the :scope element (nil: :scope matches the root).
	Scope Element
	// Quirks enables quirks-mode matching (case-insensitive class and ID).
	Quirks bool
	// ScopeHost is the shadow host of the tree scope the selector belongs
	// to (nil for the document scope). It is featureless: only :host,
	// :host() and :host-context() match it, and combinators do not leave
	// the shadow tree through it.
	ScopeHost Element

	// Interrupt, if set, is polled every few thousand matching steps; once
	// it reports true every match in progress fails fast (the caller is
	// abandoning the work: the script that asked for it was interrupted).
	Interrupt func() bool

	hasAnchor Element
	steps     int     // steps of the current top-level match (budget)
	total     int     // steps over the context's lifetime (Interrupt polling)
	stopped   bool    // Interrupt reported true
	scopeRoot Element // @scope root for the rule being matched
	nthCache  map[nthKey]int
	nthShared *nthMemo // plain sibling indexes shared across contexts (nil: none)
	nthPlain  *nthMemo // plain sibling indexes of this context (when nthShared is nil)
	nestMemo  map[nestKey]bool
	hasMemo   *hasMemo // negative :has() results (hasmemo.go); nil: none

	// Engine.OnHas, and the element whose rules are being matched
	onHas  func(anchor, styled Element, arg *Selector)
	styled Element
}

// nthKey caches sibling indexes. An "of S" count depends on S's matching
// context, so the @scope root and :has() anchor are part of the key.
type nthKey struct {
	el            Element
	last, ofType  bool
	of            *Selector
	scope, anchor Element
	host          Element
}

// nestKey memoizes the result of matching a nesting selector's parent
// list against an element (see matchNesting).
type nestKey struct {
	list              *Selector // first selector of the parent list
	el, scope, anchor Element
	host              Element
}

// maxMatchSteps bounds the work for a single top-level match (pathological
// :has / nth-of selectors on large trees).
const maxMatchSteps = 4 << 20

// step counts one matching step, polling Interrupt every 4096 steps of the
// context's lifetime (not of one top-level match: callers reset steps per
// rule, and a cheap rule must not keep the poll from ever firing). After an
// interrupt the step budget stays exhausted.
func (ctx *MatchContext) step() {
	ctx.steps++
	ctx.total++
	if ctx.total&0xfff == 0 && ctx.Interrupt != nil && !ctx.stopped && ctx.Interrupt() {
		ctx.stopped = true
	}
	if ctx.stopped {
		ctx.steps = maxMatchSteps + 1
	}
}

// sub returns a context for an auxiliary match (an @scope root or limit,
// a ::slotted() argument) that shares ctx's interrupt state and poll
// counter; fold it back with join.
func (ctx *MatchContext) sub(quirks bool, host Element) *MatchContext {
	return &MatchContext{Quirks: quirks, ScopeHost: host, Interrupt: ctx.Interrupt, total: ctx.total, stopped: ctx.stopped, onHas: ctx.onHas, styled: ctx.styled}
}

// join folds the poll counter and interrupt state of a sub context back
// into ctx (reporting whether matching was interrupted). Steps ctx took
// while s was in use may be lost, which only delays a poll.
func (ctx *MatchContext) join(s *MatchContext) bool {
	if s.total > ctx.total {
		ctx.total = s.total
	}
	if s.stopped {
		ctx.stopped = true
		ctx.steps = maxMatchSteps + 1
	}
	return ctx.stopped
}

// Interrupted reports whether Interrupt stopped matching with this context.
func (ctx *MatchContext) Interrupted() bool { return ctx != nil && ctx.stopped }

func isNilElement(e Element) bool {
	if e == nil {
		return true
	}
	v := reflect.ValueOf(e)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		return v.IsNil()
	}
	return false
}

func norm(e Element) Element {
	if isNilElement(e) {
		return nil
	}
	return e
}

func parentOf(e Element) Element { return norm(e.Parent()) }
func prevOf(e Element) Element   { return norm(e.PrevElementSibling()) }
func nextOf(e Element) Element   { return norm(e.NextElementSibling()) }
func firstOf(e Element) Element  { return norm(e.FirstElementChild()) }

func sameElement(a, b Element) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta := reflect.TypeOf(a)
	if ta != reflect.TypeOf(b) || !ta.Comparable() {
		return false
	}
	return a == b
}

// Matches reports whether e matches any selector of the list. Selectors with
// pseudo-elements never match elements.
func (l SelectorList) Matches(e Element) bool {
	return l.MatchesContext(e, &MatchContext{})
}

// MatchesContext is Matches with an explicit context.
func (l SelectorList) MatchesContext(e Element, ctx *MatchContext) bool {
	if isNilElement(e) {
		return false
	}
	if ctx == nil {
		ctx = &MatchContext{}
	}
	ctx.steps = 0
	for _, s := range l {
		if s.PseudoElement != PseudoNone {
			continue
		}
		if s.matches(e, ctx) {
			return true
		}
	}
	return false
}

// MatchesElement reports whether the selector matches e as its subject,
// ignoring any pseudo-element (the caller handles pseudo-element routing).
func (s *Selector) MatchesElement(e Element, ctx *MatchContext) bool {
	if ctx == nil {
		ctx = &MatchContext{}
	}
	return s.matches(e, ctx)
}

func (s *Selector) matches(e Element, ctx *MatchContext) bool {
	return matchComplex(s, 0, e, ctx) == mrMatched
}

type matchResult uint8

const (
	mrMatched matchResult = iota
	mrRestartLaterSibling
	mrRestartDescendant
	mrNotMatchedGlobally
)

// matchComplex implements right-to-left matching with the failure-status
// pruning used by Servo/WebKit to avoid exponential backtracking.
func matchComplex(s *Selector, idx int, e Element, ctx *MatchContext) matchResult {
	ctx.step()
	if ctx.steps > maxMatchSteps {
		return mrNotMatchedGlobally
	}
	c := &s.compounds[idx]
	if !matchCompound(c, e, ctx) {
		return mrRestartLaterSibling
	}
	if idx == len(s.compounds)-1 {
		return mrMatched
	}
	comb := c.comb
	notFound := mrNotMatchedGlobally
	if comb == CombNextSibling || comb == CombSubsequentSibling {
		notFound = mrRestartDescendant
	}
	up := comb == CombChild || comb == CombDescendant
	cand := nextCandidate(e, up, ctx)
	for {
		if cand == nil {
			return notFound
		}
		r := matchComplex(s, idx+1, cand, ctx)
		switch {
		case r == mrMatched || r == mrNotMatchedGlobally || comb == CombNextSibling:
			return r
		case comb == CombChild:
			return mrRestartDescendant
		case r == mrRestartDescendant && comb == CombSubsequentSibling:
			return r
		}
		cand = nextCandidate(cand, up, ctx)
	}
}

// nextCandidate steps from x to the next element a combinator can reach:
// the parent (up) or the previous sibling. Combinators do not leave the
// shadow tree through the featureless scope host.
func nextCandidate(x Element, up bool, ctx *MatchContext) Element {
	if ctx.ScopeHost != nil && sameElement(x, ctx.ScopeHost) {
		return nil
	}
	if up {
		return parentOf(x)
	}
	return prevOf(x)
}

func matchCompound(c *compound, e Element, ctx *MatchContext) bool {
	if ctx.ScopeHost != nil && sameElement(e, ctx.ScopeHost) {
		return matchFeatureless(c, e, ctx)
	}
	for i := range c.simples {
		if !matchSimple(&c.simples[i], e, ctx) {
			return false
		}
	}
	return true
}

// HTMLElementInDocument may be implemented by an Element to report whether
// it is an HTML element in an HTML document (XHTML documents use
// case-sensitive matching). Without it, the HTML namespace decides.
type HTMLElementInDocument interface{ IsHTML() bool }

func isHTML(e Element) bool {
	if h, ok := e.(HTMLElementInDocument); ok {
		return h.IsHTML()
	}
	return e.Namespace() == NamespaceHTML
}

func matchNS(s *simple, e Element) bool {
	switch s.nsMode {
	case nsNone:
		return e.Namespace() == ""
	case nsURI:
		return e.Namespace() == s.nsURI()
	}
	return true
}

func matchSimple(s *simple, e Element, ctx *MatchContext) bool {
	switch s.kind {
	case skUniversal:
		return matchNS(s, e)
	case skType:
		ln := e.LocalName()
		if ln != s.name && ln != s.raw() {
			return false // cheap reject before the namespace and HTML checks
		}
		if !matchNS(s, e) {
			return false
		}
		if isHTML(e) {
			return ln == s.name
		}
		return ln == s.raw()
	case skID:
		id := e.ID()
		if ctx.Quirks {
			return id != "" && strings.EqualFold(id, s.name)
		}
		return id == s.name
	case skClass:
		if ctx.Quirks {
			for _, c := range elementClasses(e) {
				if strings.EqualFold(c, s.name) {
					return true
				}
			}
			return false
		}
		return e.HasClass(s.name)
	case skAttr:
		return matchAttr(s, e)
	case skNesting:
		if s.sub == nil {
			return matchScope(e, ctx)
		}
		return matchNesting(s.sub, e, ctx)
	case skHasAnchor:
		return sameElement(e, ctx.hasAnchor)
	case skNever:
		return false
	case skPseudoClass:
		return matchPseudo(s, e, ctx)
	}
	return false
}

func matchScope(e Element, ctx *MatchContext) bool {
	if ctx.scopeRoot != nil {
		return sameElement(e, ctx.scopeRoot)
	}
	if ctx.Scope != nil {
		return sameElement(e, ctx.Scope)
	}
	return e.IsRoot()
}

func matchSubList(l SelectorList, e Element, ctx *MatchContext) bool {
	saved := ctx.hasAnchor
	defer func() { ctx.hasAnchor = saved }()
	for _, s := range l {
		if s.PseudoElement != PseudoNone {
			continue
		}
		if matchComplex(s, 0, e, ctx) == mrMatched {
			return true
		}
	}
	return false
}

// nestMemoCost is the expanded size (Selector.cost) of a parent list from
// which nesting-selector results are memoized.
const nestMemoCost = 64

// matchNesting matches a nesting selector (&), i.e. its parent rule's
// selector list. Nested rules share the parent list by pointer, so
// "&,&{&,&{...}}" is a DAG whose expansion doubles per level; matching it
// naively is exponential in the nesting depth. The result for (list,
// element) only depends on the context's scope root, :has() anchor and
// shadow host, so for non-trivial lists it is memoized per context: each
// (list, element) pair is then matched once and the work is polynomial.
func matchNesting(l SelectorList, e Element, ctx *MatchContext) bool {
	if len(l) == 0 || listCost(l) < nestMemoCost || !memoizable(e, ctx) {
		return matchSubList(l, e, ctx)
	}
	k := nestKey{list: l[0], el: e, scope: ctx.scopeRoot, anchor: ctx.hasAnchor, host: ctx.ScopeHost}
	if v, ok := ctx.nestMemo[k]; ok {
		return v
	}
	v := matchSubList(l, e, ctx)
	if ctx.steps <= maxMatchSteps && !ctx.stopped {
		if ctx.nestMemo == nil {
			ctx.nestMemo = map[nestKey]bool{}
		}
		if len(ctx.nestMemo) < 1<<16 {
			ctx.nestMemo[k] = v
		}
	}
	return v
}

// memoizable reports whether e and the context's elements can key a map.
func memoizable(e Element, ctx *MatchContext) bool {
	for _, x := range [...]Element{e, ctx.scopeRoot, ctx.hasAnchor, ctx.ScopeHost} {
		if x != nil && !reflect.TypeOf(x).Comparable() {
			return false
		}
	}
	return true
}

// HTML attributes whose values match ASCII case-insensitively in selectors.
var htmlCaseInsensitiveAttrs = map[string]bool{
	"accept": true, "accept-charset": true, "align": true, "alink": true, "axis": true,
	"bgcolor": true, "charset": true, "checked": true, "clear": true, "codetype": true,
	"color": true, "compact": true, "declare": true, "defer": true, "dir": true,
	"direction": true, "disabled": true, "enctype": true, "face": true, "frame": true,
	"hreflang": true, "http-equiv": true, "lang": true, "language": true, "link": true,
	"media": true, "method": true, "multiple": true, "nohref": true, "noresize": true,
	"noshade": true, "nowrap": true, "readonly": true, "rel": true, "rev": true,
	"rules": true, "scope": true, "scrolling": true, "selected": true, "shape": true,
	"target": true, "text": true, "type": true, "valign": true, "valuetype": true,
	"vlink": true,
}

func matchAttr(s *simple, e Element) bool {
	html := isHTML(e)
	var val string
	var ok bool
	switch s.nsMode {
	case nsURI:
		if ae, isNS := e.(AttrNSElement); isNS {
			val, ok = ae.AttrNS(s.nsURI(), s.raw())
		} else {
			return false
		}
	default:
		name := s.name
		if !html {
			name = s.raw()
		}
		val, ok = e.Attr(name)
		if !ok && s.nsMode == nsAny {
			if ae, isNS := e.(AttrNSElement); isNS {
				for _, ns := range []string{"http://www.w3.org/1999/xlink", "http://www.w3.org/XML/1998/namespace"} {
					if val, ok = ae.AttrNS(ns, s.raw()); ok {
						break
					}
				}
			}
		}
	}
	if !ok {
		return false
	}
	if s.op == attrExists {
		return true
	}
	ci := s.cf == caseInsensitive || (s.cf == caseDefault && html && htmlCaseInsensitiveAttrs[s.name])
	want := s.val()
	if ci {
		val = asciiLower(val)
		want = asciiLower(want)
	}
	switch s.op {
	case attrEquals:
		return val == want
	case attrIncludes:
		if want == "" || strings.ContainsAny(want, " \t\n\r\f") {
			return false
		}
		for _, f := range asciiFields(val) {
			if f == want {
				return true
			}
		}
		return false
	case attrDash:
		return val == want || strings.HasPrefix(val, want+"-")
	case attrPrefix:
		return want != "" && strings.HasPrefix(val, want)
	case attrSuffix:
		return want != "" && strings.HasSuffix(val, want)
	case attrSubstr:
		return want != "" && strings.Contains(val, want)
	}
	return false
}

// asciiFields splits s on ASCII whitespace (class lists and the like are
// ASCII-whitespace separated; strings.Fields would also split on U+00A0).
// ClassListElement may be implemented by an Element to list its classes
// without parsing the class attribute on every call (the slice must not
// be modified by the caller and may contain no duplicates).
type ClassListElement interface {
	Classes() []string
}

// elementClasses returns the classes of e.
func elementClasses(e Element) []string {
	if c, ok := e.(ClassListElement); ok {
		return c.Classes()
	}
	cls, ok := e.Attr("class")
	if !ok {
		return nil
	}
	return asciiFields(cls)
}

func asciiFields(s string) []string {
	return strings.FieldsFunc(s, isASCIIWhitespace)
}

func isASCIIWhitespace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
}

func sameType(a, b Element) bool {
	return a.LocalName() == b.LocalName() && a.Namespace() == b.Namespace()
}

// nthMemo caches plain sibling indexes (:nth-child() without "of S",
// :nth-of-type() and the like) across the contexts of a style pass. It
// lives in the ancestor-filter cache (bloomCache) and is dropped with it
// whenever elements change. Indexes "of S" stay per context: they match
// selectors, whose side effects (:has() tracking) must not be skipped.
type nthMemo struct {
	m [2][2]map[Element]int32 // [last][ofType]
}

// maxNthMemo bounds the entries of a plain index cache (past it, the map
// starts again: answers stay exact).
const maxNthMemo = 1 << 20

// nthIndex returns the 1-based index of e among siblings (from the end when
// last), counting only same-type siblings or those matching of.
//
// Plain indexes (no "of S") are cached per element (ctx.nthShared during
// a style pass, else per context) and computed like Blink's NthIndexCache:
// the walk from e stops at the first sibling (of e's type, for ofType)
// whose index is cached, and records the index of every sibling it
// walked over, so N siblings cost O(N) steps in total in any order
// (40000 siblings with p:nth-child(2n+1) used to take ~20 s).
func nthIndex(e Element, last, ofType bool, of SelectorList, ctx *MatchContext) int {
	if len(of) == 0 && comparableElement(e) {
		memo := ctx.nthShared
		if memo == nil {
			if ctx.nthPlain == nil {
				ctx.nthPlain = &nthMemo{}
			}
			memo = ctx.nthPlain
		}
		return memo.index(e, last, ofType, ctx)
	}
	cacheable := reflect.TypeOf(e).Comparable()
	var key nthKey
	if cacheable && len(of) > 0 {
		cacheable = memoizable(e, ctx)
	}
	if cacheable {
		key = nthKey{el: e, last: last, ofType: ofType}
		if len(of) > 0 {
			key.of = of[0]
			key.scope, key.anchor, key.host = ctx.scopeRoot, ctx.hasAnchor, ctx.ScopeHost
		}
		if v, ok := ctx.nthCache[key]; ok {
			return v
		}
	}
	n := nthIndexUncached(e, last, ofType, of, ctx)
	if cacheable && ctx.steps <= maxMatchSteps {
		if ctx.nthCache == nil {
			ctx.nthCache = map[nthKey]int{}
		}
		if len(ctx.nthCache) < 1<<16 {
			ctx.nthCache[key] = n
		}
	}
	return n
}

// index is nthIndex without "of S", from the cache.
func (memo *nthMemo) index(e Element, last, ofType bool, ctx *MatchContext) int {
	m := memo.m[b2i(last)][b2i(ofType)]
	if v, ok := m[e]; ok {
		return int(v)
	}
	step := prevOf
	if last {
		step = nextOf
	}
	// counted: siblings walked over that count (same type for ofType)
	// before reaching the list's end or a counting sibling with a cached
	// index (base)
	counted, base, walked := 0, 0, 0
	for x := step(e); x != nil; x = step(x) {
		ctx.step()
		if ctx.steps > maxMatchSteps {
			return 1 + counted // budget spent: a partial count, not cached
		}
		if ofType && !sameType(x, e) {
			// many siblings of other types (distinct tag names) would make
			// every walk run to the list's end: index all types at once
			if walked++; walked == nthFillAfter {
				if n, ok := memo.fillTypes(e, last, ctx); ok {
					return n
				}
			}
			continue
		}
		if comparableElement(x) {
			if v, ok := m[x]; ok {
				base = int(v)
				break
			}
		}
		counted++
	}
	n := base + counted + 1
	if m == nil || len(m)+counted+1 > maxNthMemo {
		m = make(map[Element]int32, 64)
		memo.m[b2i(last)][b2i(ofType)] = m
	}
	// record e and the counting siblings walked over (the walk above
	// took as many steps)
	m[e] = int32(n)
	k := n
	for x := step(e); x != nil && k > base+1; x = step(x) {
		if ofType && !sameType(x, e) {
			continue
		}
		k--
		if comparableElement(x) {
			m[x] = int32(k)
		}
	}
	return n
}

// nthFillAfter is the number of other-type siblings an :nth-of-type()
// walk passes before fillTypes indexes the whole sibling list.
const nthFillAfter = 64

// fillTypes records the of-type index (from the end when last) of every
// element in e's sibling list, in one pass, and returns e's. ok is false
// when the list is too long for the cache or the step budget ran out
// (nothing usable recorded).
func (memo *nthMemo) fillTypes(e Element, last bool, ctx *MatchContext) (int, bool) {
	back, fwd := prevOf, nextOf // towards the counting start, away from it
	if last {
		back, fwd = nextOf, prevOf
	}
	start, size := e, 1
	for x := back(e); x != nil; x = back(x) {
		ctx.step()
		if ctx.steps > maxMatchSteps || size >= maxNthMemo/2 {
			return 0, false
		}
		start = x
		size++
	}
	for x := fwd(e); x != nil; x = fwd(x) {
		ctx.step()
		if ctx.steps > maxMatchSteps || size >= maxNthMemo/2 {
			return 0, false
		}
		size++
	}
	m := memo.m[b2i(last)][1]
	if m == nil || len(m)+size > maxNthMemo {
		m = make(map[Element]int32, size)
		memo.m[b2i(last)][1] = m
	}
	type typeKey struct{ local, ns string }
	counts := make(map[typeKey]int32)
	n := 0
	for x := start; x != nil; x = fwd(x) {
		k := typeKey{x.LocalName(), x.Namespace()}
		c := counts[k] + 1
		counts[k] = c
		if comparableElement(x) {
			m[x] = c
		}
		if x == e {
			n = int(c)
		}
	}
	return n, n > 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nthIndexUncached(e Element, last, ofType bool, of SelectorList, ctx *MatchContext) int {
	n := 1
	step := prevOf
	if last {
		step = nextOf
	}
	for x := step(e); x != nil; x = step(x) {
		ctx.step()
		if ctx.steps > maxMatchSteps {
			break
		}
		switch {
		case ofType:
			if sameType(x, e) {
				n++
			}
		case of != nil:
			if matchSubList(of, x, ctx) {
				n++
			}
		default:
			n++
		}
	}
	return n
}

func nthMatches(a, b, idx int) bool {
	if a == 0 {
		return idx == b
	}
	d := idx - b
	if d%a != 0 {
		return false
	}
	return d/a >= 0
}

// matchFeatureless matches a compound against the featureless shadow host:
// only :host-family pseudo-classes (possibly inside :is()/:where()) match.
func matchFeatureless(c *compound, e Element, ctx *MatchContext) bool {
	if len(c.simples) == 0 {
		return false
	}
	for i := range c.simples {
		s := &c.simples[i]
		if s.kind != skPseudoClass {
			return false
		}
		switch s.pc {
		case pcHost, pcHostFn, pcHostContext, pcIs, pcWhere:
			if !matchPseudo(s, e, ctx) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// matchUnscoped matches l against e as a plain element (the :host()
// argument is evaluated in the host's own context).
func matchUnscoped(l SelectorList, e Element, ctx *MatchContext) bool {
	saved := ctx.ScopeHost
	ctx.ScopeHost = nil
	defer func() { ctx.ScopeHost = saved }()
	return matchSubList(l, e, ctx)
}

func matchPseudo(s *simple, e Element, ctx *MatchContext) bool {
	switch s.pc {
	case pcState:
		if s.elState() == StateDefined {
			if _, ok := e.(ShadowElement); ok {
				return e.State(StateDefined)
			}
			return e.State(StateDefined) || !strings.Contains(e.LocalName(), "-")
		}
		return e.State(s.elState())
	case pcHost:
		return ctx.ScopeHost != nil && sameElement(e, ctx.ScopeHost)
	case pcHostFn:
		return ctx.ScopeHost != nil && sameElement(e, ctx.ScopeHost) && matchUnscoped(s.sub, e, ctx)
	case pcHostContext:
		if ctx.ScopeHost == nil || !sameElement(e, ctx.ScopeHost) {
			return false
		}
		for x, i := e, 0; x != nil && i < 1<<16; x, i = parentOf(x), i+1 {
			if matchUnscoped(s.sub, x, ctx) {
				return true
			}
		}
		return false
	case pcCustomState:
		if cs, ok := e.(CustomStateElement); ok {
			return cs.HasCustomState(s.argList()[0])
		}
		return false
	case pcRoot:
		return e.IsRoot()
	case pcFirstChild:
		return prevOf(e) == nil
	case pcLastChild:
		return nextOf(e) == nil
	case pcOnlyChild:
		return prevOf(e) == nil && nextOf(e) == nil
	case pcFirstOfType:
		return nthIndex(e, false, true, nil, ctx) == 1
	case pcLastOfType:
		return nthIndex(e, true, true, nil, ctx) == 1
	case pcOnlyOfType:
		return nthIndex(e, false, true, nil, ctx) == 1 && nthIndex(e, true, true, nil, ctx) == 1
	case pcNthChild, pcNthLastChild:
		if s.sub != nil && !matchSubList(s.sub, e, ctx) {
			return false
		}
		a, b := s.nth()
		return nthMatches(a, b, nthIndex(e, s.pc == pcNthLastChild, false, s.sub, ctx))
	case pcNthOfType, pcNthLastOfType:
		a, b := s.nth()
		return nthMatches(a, b, nthIndex(e, s.pc == pcNthLastOfType, true, nil, ctx))
	case pcEmpty:
		return e.IsEmpty()
	case pcBlank:
		return e.IsEmpty()
	case pcNot:
		return !matchSubList(s.sub, e, ctx)
	case pcIs, pcWhere:
		return matchSubList(s.sub, e, ctx)
	case pcHas:
		return matchHas(s.sub, e, ctx)
	case pcLink:
		return e.State(StateLink)
	case pcVisited:
		return e.State(StateVisited)
	case pcAnyLink:
		return e.State(StateLink) || e.State(StateVisited)
	case pcScope:
		return matchScope(e, ctx)
	case pcLang:
		lang := elementLang(e, ctx)
		if ctx.stopped || ctx.steps > maxMatchSteps {
			return false
		}
		for _, r := range s.argList() {
			if langMatches(lang, r) {
				return true
			}
		}
		return false
	case pcDir:
		dir := elementDir(e, ctx)
		if ctx.stopped || ctx.steps > maxMatchSteps {
			return false
		}
		return dir == s.argList()[0]
	}
	return false
}

const namespaceXML = "http://www.w3.org/XML/1998/namespace"

func elementLang(e Element, ctx *MatchContext) string {
	for x := e; x != nil; x = parentOf(x) {
		ctx.step()
		if ctx.stopped || ctx.steps > maxMatchSteps {
			return ""
		}
		if ae, ok := x.(AttrNSElement); ok {
			if v, ok := ae.AttrNS(namespaceXML, "lang"); ok {
				return v
			}
			ns := x.Namespace()
			if ns == NamespaceHTML || ns == NamespaceSVG {
				if v, ok := ae.AttrNS("", "lang"); ok {
					return v
				}
			}
			continue
		}
		if v, ok := x.Attr("xml:lang"); ok {
			return v
		}
		ns := x.Namespace()
		if ns == "" || ns == NamespaceHTML || ns == NamespaceSVG {
			if v, ok := x.Attr("lang"); ok {
				return v
			}
		}
	}
	return ""
}

// langMatches implements extended filtering of BCP 47 language ranges.
func langMatches(tag, rng string) bool {
	if rng == "" {
		return tag == ""
	}
	if tag == "" {
		return false
	}
	t := strings.Split(asciiLower(tag), "-")
	r := strings.Split(asciiLower(rng), "-")
	if r[0] != "*" && r[0] != t[0] {
		return false
	}
	ti := 1
	for ri := 1; ri < len(r); ri++ {
		if r[ri] == "*" {
			continue
		}
		for {
			if ti >= len(t) {
				return false
			}
			if t[ti] == r[ri] {
				ti++
				break
			}
			if len(t[ti]) == 1 {
				return false
			}
			ti++
		}
	}
	return true
}

func elementDir(e Element, ctx *MatchContext) string {
	if d, ok := e.(DirElement); ok {
		ctx.step()
		if ctx.stopped || ctx.steps > maxMatchSteps {
			return ""
		}
		if v := d.Dir(); v != "" {
			return v
		}
	}
	for x := e; x != nil; x = parentOf(x) {
		ctx.step()
		if ctx.stopped || ctx.steps > maxMatchSteps {
			return ""
		}
		if v, ok := x.Attr("dir"); ok {
			switch asciiLower(v) {
			case "rtl":
				return "rtl"
			case "ltr":
				return "ltr"
			}
		}
	}
	return "ltr"
}

func matchHas(list SelectorList, e Element, ctx *MatchContext) bool {
	if ctx.onHas != nil && len(list) > 0 {
		ctx.onHas(e, ctx.styled, list[0])
	}
	saved := ctx.hasAnchor
	defer func() { ctx.hasAnchor = saved }()
	for _, s := range list {
		ctx.hasAnchor = e
		if len(s.compounds) < 2 {
			continue
		}
		// the combinator joining the anchor is stored on the compound just
		// right of the anchor
		anchorComb := s.compounds[len(s.compounds)-2].comb
		siblingMode := anchorComb == CombNextSibling || anchorComb == CombSubsequentSibling
		if siblingMode {
			// with only sibling combinators the subject is a sibling, not
			// a sibling's descendant. Leading "+" combinators from the
			// anchor fix the exact sibling offset even when child or
			// descendant combinators follow (":has(+ .a .b)" only looks
			// inside the 1st sibling; ":has(+ .a + .b .c)" inside the 2nd).
			deep := !onlySiblingCombs(s, false)
			hops := 0
			for idx := len(s.compounds) - 2; idx >= 0; idx-- {
				switch s.compounds[idx].comb {
				case CombNextSibling:
					hops++
				case CombSubsequentSibling:
					hops = 0
					idx = 0 // break
				default:
					idx = 0 // break: remaining combinators stay inside this sibling's subtree
				}
			}
			for sib, i := nextOf(e), 1; sib != nil; sib, i = nextOf(sib), i+1 {
				if hops == 0 || i == hops {
					if hasSearch(s, sib, ctx, deep) {
						return true
					}
					if hops != 0 {
						break
					}
				} else {
					ctx.step()
				}
				if ctx.steps > maxMatchSteps {
					return false
				}
			}
			continue
		}
		deep := !(anchorComb == CombChild && len(s.compounds) == 2)
		if ctx.memoUsable(e) && monotoneHas(s) {
			if ctx.hasMemo.knownNo(s, e) {
				continue
			}
			for c := firstOf(e); c != nil; c = nextOf(c) {
				if hasSearch(s, c, ctx, deep) {
					return true
				}
				if ctx.steps > maxMatchSteps {
					return false
				}
			}
			ctx.hasMemo.noteNo(s, e)
			continue
		}
		for c := firstOf(e); c != nil; c = nextOf(c) {
			if hasSearch(s, c, ctx, deep) {
				return true
			}
			if ctx.steps > maxMatchSteps {
				return false
			}
		}
	}
	return false
}

// onlySiblingCombs reports whether every combinator of s is a sibling
// combinator ("+" only when nextOnly).
func onlySiblingCombs(s *Selector, nextOnly bool) bool {
	for i := 0; i < len(s.compounds)-1; i++ {
		switch s.compounds[i].comb {
		case CombNextSibling:
		case CombSubsequentSibling:
			if nextOnly {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// hasSearch tests root and (if deep) its descendants, in tree order, as
// the subject. The walk is iterative: script can build arbitrarily deep
// trees.
func hasSearch(s *Selector, root Element, ctx *MatchContext, deep bool) bool {
	x, depth := root, 0
	for {
		ctx.step()
		if ctx.steps > maxMatchSteps {
			return false
		}
		if matchComplex(s, 0, x, ctx) == mrMatched {
			return true
		}
		if !deep {
			return false
		}
		if c := firstOf(x); c != nil {
			x, depth = c, depth+1
			continue
		}
		for {
			if depth == 0 {
				return false
			}
			if n := nextOf(x); n != nil {
				x = n
				break
			}
			x, depth = parentOf(x), depth-1
			if x == nil {
				return false
			}
		}
	}
}

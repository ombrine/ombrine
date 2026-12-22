package css

import (
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Engine computes styles for elements from a set of style sheets. It holds
// the UA sheet, user and author sheets, the media environment and a rule
// index. An Engine is not safe for concurrent use.
type Engine struct {
	// PresentationalHints, when set, returns declarations derived from
	// presentational attributes of el (SVG presentation attributes, HTML
	// bgcolor/width/align/...). They cascade at author level with
	// specificity zero, below all other author rules.
	PresentationalHints func(el Element) []Declaration

	ua     *Stylesheet
	user   []*Stylesheet
	author []*Stylesheet
	media  MediaEnv
	quirks bool

	// BaseURL resolves relative URLs in inline style declarations.
	BaseURL string
	// ContainerQuery, if set, evaluates @container rules for an element
	// (overrides the evaluation through Containers).
	ContainerQuery func(el Element, rule *ContainerRule) bool
	// Containers provides container styles and layout sizes for
	// @container rules and cq units (container.go). When both it and
	// ContainerQuery are nil, rules inside @container never apply and cq
	// units resolve against the viewport.
	Containers ContainerHost

	index      map[PseudoElement]*ruleSet
	dirty      bool
	docSet     *indexSet // document scope: index + ::part() rules
	uaSet      *indexSet // UA and user rules only (for elements in shadow trees)
	targets    []*indexSet
	scoped     bool // building a shadow tree scope's index
	scopes     map[any][]*Stylesheet
	scopeSets  map[string]*indexSet
	scopeVer   uint64
	keyframes  map[string]*KeyframesRule
	fontFaces  []*FontFaceRule
	registered map[string]*PropertyRule
	pages      []*PageRule

	// Interrupt, if set, is polled while matching rules (see
	// MatchContext.Interrupt): long matching stops early, with rules left
	// unmatched, once the host work is being abandoned.
	Interrupt func() bool

	// scratch
	winners []winner
	touched []PropID
	bloom   bloomCache
	epoch   uint64

	// container queries (container.go)
	curPseudo        PseudoElement // pseudo-element being matched
	usesContainers   bool
	containerPending bool
}

// MediaEnv returns the current media environment.
func (e *Engine) Media() MediaEnv { return e.media }

// NewEngine creates an engine with the given UA style sheet (may be nil).
func NewEngine(ua *Stylesheet) *Engine {
	ensureInit()
	return &Engine{ua: ua, media: MediaEnv{Width: 1024, Height: 768, DPR: 1}, dirty: true}
}

// SetSheets replaces the author style sheets (document order).
func (e *Engine) SetSheets(s []*Stylesheet) {
	e.author = s
	e.dirty = true
}

// SetUserSheets replaces the user style sheets.
func (e *Engine) SetUserSheets(s []*Stylesheet) {
	e.user = s
	e.dirty = true
}

// SetMedia changes the media environment (re-evaluates media queries).
func (e *Engine) SetMedia(m MediaEnv) {
	if m.DPR <= 0 {
		m.DPR = 1
	}
	e.media = m
	e.dirty = true
}

// SetQuirks enables quirks-mode selector matching.
func (e *Engine) SetQuirks(q bool) {
	if q != e.quirks {
		e.quirks = q
		e.dirty = true
	}
}

// Invalidate must be called after a sheet was mutated (CSSOM) or an
// imported sheet finished loading.
func (e *Engine) Invalidate() { e.dirty = true; e.bloom = bloomCache{} }

// Keyframes returns the @keyframes rule for name (nil if none).
func (e *Engine) Keyframes(name string) *KeyframesRule {
	e.ensureIndex()
	return e.keyframes[name]
}

// FontFaces returns the applicable @font-face rules in order.
func (e *Engine) FontFaces() []*FontFaceRule {
	e.ensureIndex()
	return e.fontFaces
}

// PageRules returns applicable @page rules.
func (e *Engine) PageRules() []*PageRule {
	e.ensureIndex()
	return e.pages
}

// HasPseudoRules reports whether any rule targets the pseudo-element.
func (e *Engine) HasPseudoRules(p PseudoElement) bool {
	e.ensureIndex()
	rs := e.index[p]
	if rs != nil && rs.count > 0 {
		return true
	}
	return e.scopedPseudoRules(p)
}

// ---------------------------------------------------------------------------
// rule index

type scopeInfo struct {
	root, limit SelectorList
	parent      *scopeInfo
}

type ruleEntry struct {
	sel        *Selector
	decls      []propDecl
	origin     Origin
	layer      *layerNode
	order      int
	scope      *scopeInfo
	containers []*ContainerRule
	hashes     []uint32
	seen       uint64 // collect epoch (dedupe)
}

type ruleSet struct {
	byID      map[string][]*ruleEntry
	byClass   map[string][]*ruleEntry
	byTag     map[string][]*ruleEntry
	universal []*ruleEntry
	count     int
}

func newRuleSet() *ruleSet {
	return &ruleSet{byID: map[string][]*ruleEntry{}, byClass: map[string][]*ruleEntry{}, byTag: map[string][]*ruleEntry{}}
}

type layerNode struct {
	name     string
	children []*layerNode
	byName   map[string]*layerNode
	rank     int
}

func (l *layerNode) child(name string) *layerNode {
	if l.byName == nil {
		l.byName = map[string]*layerNode{}
	}
	if c, ok := l.byName[name]; ok {
		return c
	}
	c := &layerNode{name: name}
	l.byName[name] = c
	l.children = append(l.children, c)
	return c
}

func (l *layerNode) assignRanks(n *int) {
	for _, c := range l.children {
		c.assignRanks(n)
	}
	*n++
	l.rank = *n
}

type buildCtx struct {
	origin     Origin
	layer      *layerNode
	scope      *scopeInfo
	containers []*ContainerRule
	anon       *int
}

func (e *Engine) ensureIndex() {
	if !e.dirty && e.index != nil {
		return
	}
	e.dirty = false
	e.index = map[PseudoElement]*ruleSet{}
	e.docSet = &indexSet{byPseudo: e.index}
	e.uaSet = newIndexSet()
	e.scopeSets = nil
	e.scoped = false
	e.keyframes = map[string]*KeyframesRule{}
	e.fontFaces = nil
	e.registered = map[string]*PropertyRule{}
	e.pages = nil
	e.bloom = bloomCache{}
	order := 0
	anon := 0
	addSheets := func(origin Origin, sheets []*Stylesheet) {
		root := &layerNode{}
		for _, s := range sheets {
			if s == nil || s.Disabled || !s.Media.Matches(&e.media) {
				continue
			}
			e.addRules(s.Rules, buildCtx{origin: origin, layer: root, anon: &anon}, &order, 0)
		}
		n := 0
		root.assignRanks(&n)
	}
	e.targets = []*indexSet{e.docSet, e.uaSet}
	if e.ua != nil {
		uas := []*Stylesheet{e.ua}
		if e.quirks {
			uas = append(uas, QuirksUAStylesheet())
		}
		addSheets(OriginUA, uas)
	}
	addSheets(OriginUser, e.user)
	e.targets = []*indexSet{e.docSet}
	addSheets(OriginAuthor, e.author)
	e.targets = nil
}

func (e *Engine) addRules(rules []Rule, bc buildCtx, order *int, depth int) {
	if depth > maxRuleDepth*2 {
		return
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *StyleRule:
			e.addStyle(r.Selectors, r.parsed, bc, order)
			if len(r.Rules) > 0 {
				e.addRules(r.Rules, bc, order, depth+1)
			}
		case *NestedDeclarationsRule:
			if r.Parent != nil {
				e.addStyle(r.Parent.Selectors, r.parsed, bc, order)
			}
		case *MediaRule:
			if r.Media.Matches(&e.media) {
				e.addRules(r.Rules, bc, order, depth+1)
			}
		case *SupportsRule:
			if r.Condition.Eval() {
				e.addRules(r.Rules, bc, order, depth+1)
			}
		case *ImportRule:
			if r.Sheet == nil || r.Sheet.Disabled || !r.Media.Matches(&e.media) {
				continue
			}
			if r.Supports != nil && !r.Supports.Eval() {
				continue
			}
			nbc := bc
			if r.HasLayer {
				nbc.layer = e.layerFor(bc, r.Layer)
			}
			e.addRules(r.Sheet.Rules, nbc, order, depth+1)
		case *LayerBlockRule:
			nbc := bc
			nbc.layer = e.layerFor(bc, r.Name)
			e.addRules(r.Rules, nbc, order, depth+1)
		case *LayerStatementRule:
			for _, n := range r.Names {
				e.layerFor(bc, n)
			}
		case *ContainerRule:
			if e.ContainerQuery == nil && e.Containers == nil {
				continue
			}
			nbc := bc
			nbc.containers = append(append([]*ContainerRule{}, bc.containers...), r)
			e.addRules(r.Rules, nbc, order, depth+1)
		case *ScopeRule:
			nbc := bc
			nbc.scope = &scopeInfo{root: r.Root, limit: r.Limit, parent: bc.scope}
			e.addRules(r.Rules, nbc, order, depth+1)
		case *KeyframesRule:
			if _, exists := e.keyframes[r.Name]; !e.scoped || !exists {
				e.keyframes[r.Name] = r
			}
		case *FontFaceRule:
			if !e.scoped {
				e.fontFaces = append(e.fontFaces, r)
			}
		case *PropertyRule:
			if e.scoped {
				continue
			}
			if _, exists := e.registered[r.Name]; !exists || bc.origin == OriginAuthor {
				e.registered[r.Name] = r
			}
		case *PageRule:
			if !e.scoped {
				e.pages = append(e.pages, r)
			}
		}
	}
}

func (e *Engine) layerFor(bc buildCtx, name []string) *layerNode {
	l := bc.layer
	if name == nil {
		*bc.anon++
		return l.child("\x00anon" + strconv.Itoa(*bc.anon))
	}
	for _, part := range name {
		l = l.child(part)
	}
	return l
}

func (e *Engine) addStyle(sels SelectorList, decls []propDecl, bc buildCtx, order *int) {
	if len(decls) == 0 {
		return
	}
	*order++
	for _, sel := range sels {
		ent := &ruleEntry{sel: sel, decls: decls, origin: bc.origin, layer: bc.layer, order: *order,
			scope: bc.scope, containers: bc.containers}
		if !e.quirks {
			ent.hashes = ancestorHashes(sel)
		}
		targets := e.targets
		if targets == nil {
			targets = []*indexSet{e.docSet}
		}
		for _, t := range targets {
			t.add(ent, e.quirks)
		}
	}
}

// addToRuleSet buckets ent by the rightmost compound of its selector.
func addToRuleSet(rs *ruleSet, ent *ruleEntry, quirks bool) {
	sel := ent.sel
	{
		rs.count++
		// bucket by the rightmost compound
		var id, class, tag string
		for _, s := range sel.compounds[0].simples {
			switch s.kind {
			case skID:
				id = s.name
			case skClass:
				if class == "" {
					class = s.name
				}
			case skType:
				tag = s.name
			}
		}
		switch {
		case id != "":
			k := id
			if quirks {
				k = asciiLower(k)
			}
			rs.byID[k] = append(rs.byID[k], ent)
		case class != "":
			k := class
			if quirks {
				k = asciiLower(k)
			}
			rs.byClass[k] = append(rs.byClass[k], ent)
		case tag != "":
			rs.byTag[tag] = append(rs.byTag[tag], ent)
		default:
			rs.universal = append(rs.universal, ent)
		}
	}
}

// ---------------------------------------------------------------------------
// ancestor bloom filter

const bloomBits = 2048

type bloomFilter [bloomBits / 64]uint64

func hashStr(kind byte, s string) uint32 {
	h := uint32(2166136261) ^ uint32(kind)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

func (b *bloomFilter) add(h uint32) {
	b[(h%bloomBits)/64] |= 1 << ((h % bloomBits) % 64)
	h2 := h >> 16
	b[(h2%bloomBits)/64] |= 1 << ((h2 % bloomBits) % 64)
}

func (b *bloomFilter) has(h uint32) bool {
	if b[(h%bloomBits)/64]&(1<<((h%bloomBits)%64)) == 0 {
		return false
	}
	h2 := h >> 16
	return b[(h2%bloomBits)/64]&(1<<((h2%bloomBits)%64)) != 0
}

// ancestorHashes lists hashes of type/class/ID simple selectors that some
// ancestor of the subject must carry. Compound i+1 matches an ancestor of
// the subject exactly when the combinator between compounds i and i+1 is a
// descendant or child combinator: compound i matches the subject, an
// ancestor of it, or a sibling of one of those (whose parent is again an
// ancestor or the subject's parent). A compound reached through a sibling
// combinator (+, ~) is only a sibling of the subject or of an ancestor and
// must not be required in the ancestor filter: "A ~ B C" requires B, not A.
// Only plain simple selectors are used; pseudo-classes (:is(), :not(),
// :has(), :host-context(), nesting &) are ignored, which is conservative.
// ::slotted()/::part()/:host rules bypass the filter (scoping.go).
func ancestorHashes(sel *Selector) []uint32 {
	var out []uint32
	for i := 0; i < len(sel.compounds)-1 && len(out) < 8; i++ {
		if c := sel.compounds[i].comb; c != CombDescendant && c != CombChild {
			continue
		}
		for _, s := range sel.compounds[i+1].simples {
			switch s.kind {
			case skID:
				out = append(out, hashStr('#', s.name))
			case skClass:
				out = append(out, hashStr('.', s.name))
			case skType:
				out = append(out, hashStr('t', s.name))
			}
		}
	}
	return out
}

// bloomCache keeps the ancestor filters of recently seen parents, keyed by
// element, in two generations (a lookup in the old one promotes). The
// filter of an element is its parent's filter plus the element itself, so
// resolving a tree top-down costs O(1) per element; walking every ancestor
// for every element made getComputedStyle O(depth^2) on script-built deep
// trees (SECURITY_STATUS top 9: 22-36 s for one call). Filters are
// immutable once stored. ResetAncestorCache must be called when the tree
// or the attributes of elements change (style.Resolver does).
type bloomCache struct {
	cur, old map[Element]*bloomFilter
}

// bloomGen is the size of one generation of the bloom cache.
const bloomGen = 4096

func (c *bloomCache) get(el Element) *bloomFilter {
	if f, ok := c.cur[el]; ok {
		return f
	}
	if f, ok := c.old[el]; ok {
		c.put(el, f)
		return f
	}
	return nil
}

func (c *bloomCache) put(el Element, f *bloomFilter) {
	if c.cur == nil || len(c.cur) >= bloomGen {
		c.old, c.cur = c.cur, make(map[Element]*bloomFilter, 64)
	}
	c.cur[el] = f
}

// ResetAncestorCache drops the cached ancestor filters. Call it whenever
// elements were inserted, removed or had their id/class changed.
func (e *Engine) ResetAncestorCache() { e.bloom = bloomCache{} }

// comparableElement reports whether el can key a map.
func comparableElement(el Element) bool {
	t := reflect.TypeOf(el)
	return t != nil && t.Comparable()
}

func addAncestor(f *bloomFilter, a Element) {
	f.add(hashStr('t', a.LocalName()))
	if id := a.ID(); id != "" {
		f.add(hashStr('#', id))
	}
	if cls, ok := a.Attr("class"); ok {
		for _, c := range strings.Fields(cls) {
			f.add(hashStr('.', c))
		}
	}
}

// maxBloomWalk bounds the ancestors visited to build one filter when no
// cached ancestor is found (deeper ancestors are then left out, which can
// only make the filter reject a rule that needed them).
const maxBloomWalk = 10000

// bloomKeep is how many of the deepest walked ancestors get their own
// cache entry after a miss.
const bloomKeep = 64

func (e *Engine) ancestorFilter(el Element) *bloomFilter {
	p := parentOf(el)
	if p == nil {
		return &bloomFilter{}
	}
	if !comparableElement(p) {
		f := &bloomFilter{}
		n := 0
		for a := p; a != nil && n < maxBloomWalk; a = parentOf(a) {
			n++
			addAncestor(f, a)
		}
		return f
	}
	if f := e.bloom.get(p); f != nil {
		return f
	}
	var path []Element
	var base *bloomFilter
	for a := p; a != nil && len(path) < maxBloomWalk; a = parentOf(a) {
		if !comparableElement(a) {
			break
		}
		if f := e.bloom.get(a); f != nil {
			base = f
			break
		}
		path = append(path, a)
	}
	var f bloomFilter
	if base != nil {
		f = *base
	}
	var out *bloomFilter
	for i := len(path) - 1; i >= 0; i-- {
		addAncestor(&f, path[i])
		if i < bloomKeep {
			g := new(bloomFilter)
			*g = f
			e.bloom.put(path[i], g)
			out = g
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// matching

type matched struct {
	ent *ruleEntry
	ctx int // tree context rank (see scoping.go)
}

// collectSet returns the entries of rs matching el (appended to out with
// context rank ctxRank).
func (e *Engine) collectSet(rs *ruleSet, el Element, ctx *MatchContext, ctxRank int, out []matched) []matched {
	if rs == nil {
		return out
	}
	var cands []*ruleEntry
	if id := el.ID(); id != "" {
		k := id
		if e.quirks {
			k = asciiLower(k)
		}
		cands = append(cands, rs.byID[k]...)
	}
	if len(rs.byClass) > 0 {
		if cls, ok := el.Attr("class"); ok {
			seen := 0
			for _, c := range strings.Fields(cls) {
				if e.quirks {
					c = asciiLower(c)
				}
				if l, ok := rs.byClass[c]; ok {
					cands = append(cands, l...)
				}
				seen++
				if seen > 1000 {
					break
				}
			}
		}
	}
	tag := el.LocalName()
	if !isHTML(el) {
		tag = asciiLower(tag)
	}
	cands = append(cands, rs.byTag[tag]...)
	cands = append(cands, rs.universal...)
	if len(cands) == 0 {
		return out
	}
	var filter *bloomFilter
	e.epoch++
	for _, ent := range cands {
		if ent.seen == e.epoch {
			continue
		}
		ent.seen = e.epoch
		if len(ent.hashes) > 0 {
			if filter == nil {
				filter = e.ancestorFilter(el)
			}
			ok := true
			for _, h := range ent.hashes {
				if !filter.has(h) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		if !e.entryMatches(ent, el, ctx) {
			continue
		}
		out = append(out, matched{ent: ent, ctx: ctxRank})
	}
	return out
}

func (e *Engine) entryMatches(ent *ruleEntry, el Element, ctx *MatchContext) bool {
	if ent.scope != nil {
		if !e.scopedMatch(ent, el, ctx) {
			return false
		}
	} else {
		ctx.steps = 0
		ctx.scopeRoot = nil
		if !ent.sel.matches(el, ctx) {
			return false
		}
	}
	// container conditions last: they walk ancestors and need layout
	for _, c := range ent.containers {
		if e.ContainerQuery != nil {
			if !e.ContainerQuery(el, c) {
				return false
			}
		} else if !e.containerMatches(el, e.curPseudo, c) {
			return false
		}
	}
	return true
}

func (e *Engine) scopedMatch(ent *ruleEntry, el Element, ctx *MatchContext) bool {
	sc := ent.scope
	explicit := selectorReferencesScope(ent.sel)
	for r := el; r != nil; r = parentOf(r) {
		ctx.steps = 0
		ctx.scopeRoot = nil
		if ctx.step(); ctx.stopped {
			return false
		}
		isRoot := false
		if sc.root == nil {
			isRoot = r.IsRoot()
		} else {
			isRoot = sc.root.MatchesContext(r, &MatchContext{Quirks: e.quirks})
		}
		if !isRoot {
			continue
		}
		if !explicit && sameElement(r, el) {
			continue
		}
		// limit: an element between root (exclusive) and el (inclusive)
		limited := false
		if sc.limit != nil {
			for x := el; x != nil && !sameElement(x, r); x = parentOf(x) {
				lc := &MatchContext{Quirks: e.quirks, scopeRoot: r}
				if matchSubListScoped(sc.limit, x, lc) {
					limited = true
					break
				}
			}
		}
		if limited {
			continue
		}
		ctx.scopeRoot = r
		ok := ent.sel.matches(el, ctx)
		if ok && !explicit {
			// implicit ":scope " prefix: el must be a descendant of r
			ok = isAncestor(r, el)
		}
		ctx.scopeRoot = nil
		if ok {
			return true
		}
	}
	return false
}

func matchSubListScoped(l SelectorList, e Element, ctx *MatchContext) bool {
	for _, s := range l {
		if s.matches(e, ctx) {
			return true
		}
	}
	return false
}

func isAncestor(a, el Element) bool {
	for x := parentOf(el); x != nil; x = parentOf(x) {
		if sameElement(x, a) {
			return true
		}
	}
	return false
}

func selectorReferencesScope(s *Selector) bool {
	for _, c := range s.compounds {
		for _, x := range c.simples {
			if x.kind == skNesting || (x.kind == skPseudoClass && x.pc == pcScope) {
				return true
			}
			for _, sub := range x.sub {
				if selectorReferencesScope(sub) {
					return true
				}
			}
		}
	}
	return false
}

// MatchedSelectors returns, for debugging/devtools, the selectors of rules
// matching el in cascade order.
func (e *Engine) MatchedSelectors(el Element, pseudo PseudoElement) []string {
	e.ensureIndex()
	ents := e.collect(el, pseudo)
	sortEntries(ents)
	out := make([]string, len(ents))
	for i, m := range ents {
		out[i] = m.ent.sel.String()
	}
	return out
}

func sortEntries(ents []matched) {
	sort.SliceStable(ents, func(i, j int) bool {
		a, b := ents[i].ent, ents[j].ent
		if ents[i].ctx != ents[j].ctx {
			return ents[i].ctx > ents[j].ctx
		}
		if a.origin != b.origin {
			return a.origin < b.origin
		}
		if a.layer.rank != b.layer.rank {
			return a.layer.rank < b.layer.rank
		}
		if a.sel.Specificity != b.sel.Specificity {
			return a.sel.Specificity < b.sel.Specificity
		}
		return a.order < b.order
	})
}

// ---------------------------------------------------------------------------
// cascade

// cascadeKey orders declarations; larger wins.
type cascadeKey struct {
	level  int // origin & importance
	ctx    int // tree context rank: smaller is earlier in shadow-including tree order
	inline bool
	layer  int
	spec   Specificity
	order  int
	sub    int // position within the declaration block
}

func (a cascadeKey) less(b cascadeKey) bool {
	if a.level != b.level {
		return a.level < b.level
	}
	if a.ctx != b.ctx {
		// CSS Scoping "context": for normal declarations the outer
		// context wins, for !important ones the inner context wins
		if a.level >= 4 {
			return a.ctx < b.ctx
		}
		return a.ctx > b.ctx
	}
	if a.inline != b.inline {
		return !a.inline
	}
	if a.layer != b.layer {
		return a.layer < b.layer
	}
	if a.spec != b.spec {
		return a.spec < b.spec
	}
	if a.order != b.order {
		return a.order < b.order
	}
	return a.sub < b.sub
}

func levelOf(o Origin, important bool) int {
	if !important {
		return int(o) + 1 // 1 UA, 2 user, 3 author
	}
	return 7 - int(o) // author 5, user 6, UA 7
}

type candidate struct {
	key    cascadeKey
	decl   *propDecl
	origin Origin
	layer  int
}

type winner struct {
	set       bool
	hasRevert bool
	cand      candidate
}

const inlineLayerRank = math.MaxInt32

// hintLayerRank orders presentational hints below every author layer and
// all unlayered author rules (CSS Cascade 5 §6.4.4; HTML "presentational
// hints": author level, specificity zero, before all other author styles).
const hintLayerRank = math.MinInt32 + 1

// Compute returns the computed style of el. inline holds the element's
// style attribute declarations (may be nil). parent is the parent element's
// computed style (nil for the root). For pseudo != PseudoNone the style of
// that pseudo-element is computed, with parent being el's computed style.
func (e *Engine) Compute(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement) *ComputedStyle {
	e.ensureIndex()
	if isNilElement(el) {
		return InitialStyle()
	}
	ents := e.collect(el, pseudo)
	sortEntries(ents)

	n := len(propTable)
	if len(e.winners) != n {
		e.winners = make([]winner, n)
	}
	for _, id := range e.touched {
		e.winners[id] = winner{}
	}
	e.touched = e.touched[:0]
	var customWin map[string]candidate
	var customRevert []candidate
	anyRevert := false

	consider := func(c candidate) {
		d := c.decl
		if d.id == 0 {
			if customWin == nil {
				customWin = map[string]candidate{}
			}
			if d.global == gRevert || d.global == gRevertLayer {
				customRevert = append(customRevert, c)
			}
			if old, ok := customWin[d.custom]; !ok || !c.key.less(old.key) {
				customWin[d.custom] = c
			}
			return
		}
		w := &e.winners[d.id]
		if !w.set {
			e.touched = append(e.touched, d.id)
			w.set = true
			w.cand = c
		} else if !c.key.less(w.cand.key) {
			w.cand = c
		}
		if d.global == gRevert || d.global == gRevertLayer {
			w.hasRevert = true
			anyRevert = true
		}
	}
	var hints []Declaration
	if pseudo != PseudoNone {
		inline = nil
	} else if e.PresentationalHints != nil {
		hints = e.PresentationalHints(el)
	}
	forEach := func(f func(c candidate)) {
		for _, m := range ents {
			ent := m.ent
			lr := ent.layer.rank
			for i := range ent.decls {
				d := &ent.decls[i]
				lk := lr
				if d.important {
					lk = -lr
				}
				f(candidate{key: cascadeKey{level: levelOf(ent.origin, d.important), ctx: m.ctx, layer: lk, spec: ent.sel.Specificity, order: ent.order, sub: i},
					decl: d, origin: ent.origin, layer: lr})
			}
		}
		for i := range hints {
			hints[i].compile()
			for j := range hints[i].compiled {
				d := &hints[i].compiled[j]
				if d.important {
					continue // presentational hints are never !important
				}
				f(candidate{key: cascadeKey{level: levelOf(OriginAuthor, false), layer: hintLayerRank, order: -1, sub: i<<16 | j},
					decl: d, origin: OriginAuthor, layer: hintLayerRank})
			}
		}
		for i := range inline {
			inline[i].compile()
			for j := range inline[i].compiled {
				d := &inline[i].compiled[j]
				f(candidate{key: cascadeKey{level: levelOf(OriginAuthor, d.important), inline: true, order: math.MaxInt32, sub: i<<16 | j},
					decl: d, origin: OriginAuthor, layer: inlineLayerRank})
			}
		}
	}
	forEach(consider)
	var all []candidate // built only when revert is used
	if anyRevert || len(customRevert) > 0 {
		forEach(func(c candidate) { all = append(all, c) })
	}
	if anyRevert {
		e.resolveReverts(all)
	}
	if len(customRevert) > 0 {
		customWin = resolveCustomReverts(all)
	}
	return e.build(el, parent, pseudo, customWin)
}

// resolveReverts recomputes winners for properties whose candidates
// include revert / revert-layer.
func (e *Engine) resolveReverts(all []candidate) {
	byProp := map[PropID][]candidate{}
	for _, c := range all {
		if c.decl.id != 0 && e.winners[c.decl.id].hasRevert {
			byProp[c.decl.id] = append(byProp[c.decl.id], c)
		}
	}
	for id, cands := range byProp {
		w, ok := pickWithRevert(cands)
		if ok {
			e.winners[id].cand = w
		} else {
			e.winners[id].set = false
		}
	}
}

func pickWithRevert(cands []candidate) (candidate, bool) {
	sort.SliceStable(cands, func(i, j int) bool { return cands[j].key.less(cands[i].key) })
	excludedOrigins := map[Origin]bool{}
	type ll struct {
		level, layer int
	}
	excludedLayers := map[ll]bool{}
	for _, c := range cands {
		if excludedOrigins[c.origin] || excludedLayers[ll{c.key.level, c.layer}] {
			continue
		}
		switch c.decl.global {
		case gRevert:
			excludedOrigins[c.origin] = true
			continue
		case gRevertLayer:
			excludedLayers[ll{c.key.level, c.layer}] = true
			continue
		}
		return c, true
	}
	return candidate{}, false
}

func resolveCustomReverts(all []candidate) map[string]candidate {
	by := map[string][]candidate{}
	for _, c := range all {
		if c.decl.id == 0 {
			by[c.decl.custom] = append(by[c.decl.custom], c)
		}
	}
	out := map[string]candidate{}
	for n, cs := range by {
		if w, ok := pickWithRevert(cs); ok {
			out[n] = w
		}
	}
	return out
}

func (e *Engine) build(el Element, parent *ComputedStyle, pseudo PseudoElement, customWin map[string]candidate) *ComputedStyle {
	isRoot := parent == nil
	if parent == nil {
		parent = initialStyle
	}
	cs := &ComputedStyle{}
	cs.InheritedStyle = parent.InheritedStyle
	cs.ResetStyle = initialStyle.ResetStyle
	cs.Custom = parent.Custom
	if isRoot {
		cs.Custom = nil
	}
	e.applyRegisteredDefaults(cs, parent, isRoot)
	if len(customWin) > 0 {
		cs.Custom = e.computeCustom(cs.Custom, parent, customWin)
	}
	cx := &computeCtx{cs: cs, parent: parent, env: &e.media, baseURL: e.BaseURL, isRoot: isRoot, el: el}
	rfs := parent.RootFontSize()
	rlh := parent.rootLineHeightPx()
	cx.lc = lengthCtx{fontSize: parent.FontSize, rootFontSize: rfs, lineHeight: parent.LineHeightPx(), rootLineHeight: rlh,
		vw: e.media.Width, vh: e.media.Height}
	if e.Containers != nil && !isRoot {
		cx.lc.cq = &cqCtx{e: e, el: el, pseudo: pseudo}
	}
	if isRoot {
		cx.lc.rootFontSize = 16
		cx.lc.rootLineHeight = 16 * 1.2
	}
	stage := uint8(0)
	advance := func(to uint8) {
		for stage < to {
			stage++
			switch stage {
			case 2: // after font-family, writing-mode, color-scheme
				cx.dark = e.media.PrefersDark && cs.ColorScheme.HasDark()
				cx.lc.vertical = cs.WritingMode != WritingModeHorizontalTb
			case 3: // after font-size
				if cs.fontSizeKW > 0 {
					f := cs.fontSizeFactor
					if f == 0 {
						f = 1
					}
					cs.FontSize = keywordFontSize(int(cs.fontSizeKW), isMonospaceOnly(cs.FontFamily)) * f
				}
				cx.lc.fontSize = cs.FontSize
				if isRoot {
					cs.rootFontSize = cs.FontSize
					cx.lc.rootFontSize = cs.FontSize
				}
			case 4: // after line-height, color
				cx.lc.lineHeight = cs.LineHeight.Px(cs.FontSize)
				if isRoot {
					cs.rootLineHeight = cx.lc.lineHeight
					cx.lc.rootLineHeight = cx.lc.lineHeight
				}
			}
		}
	}
	budget := maxVarBudget
	mapped := false
	for _, d := range propsByPriority() {
		if d.priority > 1 {
			if !mapped {
				// direction and writing-mode are known: resolve logical
				// properties to physical ones
				mapped = true
				e.mapLogical(cs)
			}
			advance(uint8(minInt(int(d.priority), 4)))
		}
		w := &e.winners[d.id]
		if !w.set {
			continue
		}
		e.apply(d, w.cand.decl, cs, parent, cx, &budget)
	}
	advance(4)
	fixup(cs, parent, isRoot, pseudo)
	e.computeRegisteredTyped(cs, parent, cx)
	return cs
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (cs *ComputedStyle) rootLineHeightPx() float64 {
	if cs.rootLineHeight == 0 {
		return cs.RootFontSize() * 1.2
	}
	return cs.rootLineHeight
}

func (e *Engine) apply(d *propDef, decl *propDecl, cs, parent *ComputedStyle, cx *computeCtx, budget *int) {
	if d.ignored {
		return
	}
	g := decl.global
	val := decl.value
	if decl.pending != nil {
		toks, ok := substituteVars(decl.pending, cs.Custom, budget, e.registered)
		if ok {
			toks = trimWS(toks)
			if decl.shorthand != 0 {
				sd := propTable[decl.shorthand]
				if g2 := parseGlobal(toks); g2 != gNone {
					g = g2
				} else if vals, ok2 := expandShorthand(sd, toks, decl.base); ok2 {
					val = vals[decl.id] // decl.id may be a logical longhand mapped onto d
				} else {
					ok = false
				}
			} else if g2 := parseGlobal(toks); g2 != gNone {
				g = g2
			} else {
				val, ok = d.parseValue(toks, decl.base)
			}
		}
		if !ok {
			g = gUnset
		}
	}
	switch g {
	case gNone:
		v := val
		if d.compute != nil {
			v = d.compute(cx, val)
		}
		d.set(cs, v)
		return
	case gInitial:
		d.copyFrom(cs, initialStyle)
		if d.name == "font-size" {
			cs.fontSizeKW, cs.fontSizeFactor = 4, 1
		}
		return
	case gRevert, gRevertLayer, gUnset:
		if !d.inherited {
			d.copyFrom(cs, initialStyle)
			return
		}
	}
	// inherit
	d.copyFrom(cs, parent)
	if d.name == "font-size" {
		cs.fontSizeKW, cs.fontSizeFactor = parent.fontSizeKW, parent.fontSizeFactor
	}
	if d.name == "border-image-slice" {
		cs.BorderImageFill = parent.BorderImageFill
	}
}

// fixup applies the cross-property adjustments of CSS 2 §9.7 and friends.
func fixup(cs, parent *ComputedStyle, isRoot bool, pseudo PseudoElement) {
	if cs.Position == PositionAbsolute || cs.Position == PositionFixed {
		cs.Float = FloatNone
	}
	blockify := isRoot || cs.Float != FloatNone || cs.Position == PositionAbsolute || cs.Position == PositionFixed
	if !isRoot && parent != nil && (pseudo == PseudoNone || pseudo == PseudoBefore || pseudo == PseudoAfter) {
		pd := parent.Display
		if pd.IsContents() {
			pd = parent.contentsParent
		}
		if (pd.Inner == DisplayInnerFlex || pd.Inner == DisplayInnerGrid || pd.Inner == DisplayInnerWebkitBox) && !pd.IsInternal() && !pd.IsNone() && !pd.IsContents() {
			blockify = true
		}
	}
	cs.origInline = cs.Display.IsInlineLevel()
	if blockify && !cs.Display.IsNone() {
		if cs.Display.IsContents() {
			if isRoot {
				cs.Display = DisplayBlock
			}
		} else {
			cs.Display = cs.Display.Blockify()
		}
	}
	if pseudo == PseudoMarker {
		cs.Display = DisplayInline
	}
	if cs.Display.IsContents() && !isRoot && parent != nil {
		cs.contentsParent = parent.Display
		if parent.Display.IsContents() {
			cs.contentsParent = parent.contentsParent
		}
	}
	zeroIf := func(w *float64, s BorderStyle) {
		if s == BorderStyleNone || s == BorderStyleHidden {
			*w = 0
		}
	}
	zeroIf(&cs.BorderTopWidth, cs.BorderTopStyle)
	zeroIf(&cs.BorderRightWidth, cs.BorderRightStyle)
	zeroIf(&cs.BorderBottomWidth, cs.BorderBottomStyle)
	zeroIf(&cs.BorderLeftWidth, cs.BorderLeftStyle)
	// outline-width and column-rule-width are not zeroed by style none
	// (css-ui-4 / css-multicol-1 as implemented by Chromium); consumers
	// check the style.
	// overflow: visible/clip pair with a scrollable value
	vis := func(o Overflow) bool { return o == OverflowVisible || o == OverflowClip }
	if vis(cs.OverflowX) != vis(cs.OverflowY) {
		fix := func(o *Overflow) {
			switch *o {
			case OverflowVisible:
				*o = OverflowAuto
			case OverflowClip:
				*o = OverflowHidden
			}
		}
		fix(&cs.OverflowX)
		fix(&cs.OverflowY)
	}
	// justify-items: legacy inherits the parent's legacy alignment
	if cs.JustifyItems.Keyword == AlignKeywordLegacy && cs.JustifyItems.Legacy {
		if parent != nil && parent.JustifyItems.Legacy && parent.JustifyItems.Keyword != AlignKeywordLegacy {
			cs.JustifyItems = parent.JustifyItems
		}
	}
	if pseudo == PseudoBefore || pseudo == PseudoAfter {
		if cs.Content.Kind == ContentNormal {
			cs.Content.Kind = ContentNone
		}
	}
	finalizeColors(cs)
}

// ---------------------------------------------------------------------------
// custom properties

const (
	maxVarBudget    = 1 << 20 // tokens produced by var() substitution per element
	maxCustomTokens = 1 << 16 // size cap for one substituted value
	maxCustomProps  = 4096
)

// applyRegisteredDefaults resets non-inherited registered properties to
// their initial value (and gives inherited ones their initial value at the
// root or where nothing is inherited). Values are compared by identity, so
// a child of an element that did not set them shares its parent's set: no
// per-element copy (github.com's @property {inherits:false} used to copy
// thousands of :root variables into every element).
func (e *Engine) applyRegisteredDefaults(cs, parent *ComputedStyle, isRoot bool) {
	if len(e.registered) == 0 {
		return
	}
	ed := customEdit{src: cs.Custom}
	for name, r := range e.registered {
		if r.Inherits && !isRoot {
			if _, ok := cs.Custom.Get(name); ok {
				continue
			}
		}
		if !r.HasInitial {
			if !r.Inherits {
				ed.del(name)
			}
			continue
		}
		ed.set(name, r.InitialValue)
	}
	cs.Custom = ed.result()
}

func (e *Engine) computeCustom(inherited *CustomProps, parent *ComputedStyle, wins map[string]candidate) *CustomProps {
	m := &customEdit{src: inherited}
	raw := map[string][]ComponentValue{}
	for name, c := range wins {
		d := c.decl
		switch d.global {
		case gInherit:
			if v, ok := parent.Custom.Get(name); ok {
				m.set(name, v)
			} else {
				m.del(name)
			}
			continue
		case gInitial:
			if r, ok := e.registered[name]; ok && r.HasInitial {
				m.set(name, r.InitialValue)
			} else {
				m.del(name)
			}
			continue
		case gUnset, gRevert, gRevertLayer:
			if r, ok := e.registered[name]; ok && !r.Inherits {
				if r.HasInitial {
					m.set(name, r.InitialValue)
				} else {
					m.del(name)
				}
			} else if v, ok := parent.Custom.Get(name); ok {
				m.set(name, v)
			} else {
				m.del(name)
			}
			continue
		}
		if g := parseGlobal(d.pending); g != gNone {
			// var-free global keyword handled above; here only raw tokens
		}
		raw[name] = d.pending
		if len(raw) > maxCustomProps {
			break
		}
	}
	// resolve with cycle detection
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	invalid := map[string]bool{}
	var stack []string
	budget := maxVarBudget
	var resolve func(name string, depth int)
	resolve = func(name string, depth int) {
		switch state[name] {
		case done:
			return
		case visiting:
			// cycle: everything on the stack from name onwards
			for i := len(stack) - 1; i >= 0; i-- {
				invalid[stack[i]] = true
				if stack[i] == name {
					break
				}
			}
			return
		}
		if depth > 256 {
			invalid[name] = true
			return
		}
		state[name] = visiting
		stack = append(stack, name)
		toks := raw[name]
		for _, ref := range varRefs(toks, nil, 0) {
			if _, isRaw := raw[ref]; isRaw {
				resolve(ref, depth+1)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
		if invalid[name] {
			m.del(name)
			return
		}
		if !containsVar(toks) {
			m.set(name, toks)
			return
		}
		out, ok := substituteVars(toks, m, &budget, e.registered)
		if !ok || countTokens(out) > maxCustomTokens {
			m.del(name)
			invalid[name] = true
			return
		}
		m.set(name, trimWS(out))
	}
	// deterministic order
	names := make([]string, 0, len(raw))
	for n := range raw {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		resolve(n, 0)
	}
	return m.result()
}

func countTokens(v []ComponentValue) int {
	n := 0
	for i := range v {
		n++
		if len(v[i].Children) > 0 {
			n += countTokens(v[i].Children)
		}
	}
	return n
}

// varRefs lists custom property names referenced by var() in v.
func varRefs(v []ComponentValue, out []string, depth int) []string {
	if depth > maxCVDepth {
		return out
	}
	for i := range v {
		c := &v[i]
		if c.IsFunction("var") {
			args := trimWS(c.Children)
			if len(args) > 0 && args[0].Type == IdentToken {
				out = append(out, args[0].Value)
			}
		}
		if len(c.Children) > 0 {
			out = varRefs(c.Children, out, depth+1)
		}
	}
	return out
}

var envDefaults = map[string]string{
	"safe-area-inset-top": "0px", "safe-area-inset-right": "0px", "safe-area-inset-bottom": "0px",
	"safe-area-inset-left": "0px", "safe-area-max-inset-top": "0px", "safe-area-max-inset-right": "0px",
	"safe-area-max-inset-bottom": "0px", "safe-area-max-inset-left": "0px",
	"titlebar-area-x": "0px", "titlebar-area-y": "0px", "titlebar-area-width": "0px", "titlebar-area-height": "0px",
	"keyboard-inset-top": "0px", "keyboard-inset-right": "0px", "keyboard-inset-bottom": "0px", "keyboard-inset-left": "0px",
	"keyboard-inset-width": "0px", "keyboard-inset-height": "0px",
}

// substituteVars replaces var()/env() references. It fails when a
// reference is invalid without fallback or the budget is exhausted.
// customLookup reads custom property values (*CustomProps, *customEdit).
type customLookup interface {
	get(name string) ([]ComponentValue, bool)
}

func (c *CustomProps) get(name string) ([]ComponentValue, bool) { return c.Get(name) }

func substituteVars(v []ComponentValue, custom customLookup, budget *int, reg map[string]*PropertyRule) ([]ComponentValue, bool) {
	return substDepth(v, custom, budget, 0)
}

func substDepth(v []ComponentValue, custom customLookup, budget *int, depth int) ([]ComponentValue, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	out := make([]ComponentValue, 0, len(v))
	for i := range v {
		c := v[i]
		*budget--
		if *budget < 0 {
			return nil, false
		}
		if c.Type == FunctionToken {
			name := asciiLower(c.Value)
			if name == "var" || name == "env" {
				args := c.Children
				// name, optional comma + fallback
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
						if name == "env" {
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
				if name == "var" {
					if !isCustomPropertyName(ref) {
						return nil, false
					}
					val, found = custom.get(ref)
				} else if s, ok := envDefaults[asciiLower(ref)]; ok {
					val, found = ParseComponentValues(s), true
				}
				if found {
					*budget -= countTokens(val)
					if *budget < 0 {
						return nil, false
					}
					out = append(out, val...)
					continue
				}
				if !hasFallback {
					return nil, false
				}
				fb, ok := substDepth(fallback, custom, budget, depth+1)
				if !ok {
					return nil, false
				}
				out = append(out, trimWS(fb)...)
				continue
			}
		}
		if len(c.Children) > 0 {
			ch, ok := substDepth(c.Children, custom, budget, depth+1)
			if !ok {
				return nil, false
			}
			c.Children = ch
		}
		out = append(out, c)
	}
	return out, true
}

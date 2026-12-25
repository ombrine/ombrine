package css

import (
	"cmp"
	"math"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"sync/atomic"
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

	// FontRatios, when set, measures the primary font of a style for the
	// ex, ch, cap and ic units (fontunits.go); without it they use fixed
	// ratios of the font size.
	FontRatios    func(cs *ComputedStyle) FontRatios
	fontUnitsUsed bool

	// Warn, when set, receives a one-line diagnostic when the engine
	// drops part of a page's style at a resource limit (customcap.go),
	// once per kind of limit; the page shows it as a console warning.
	Warn       func(msg string)
	warnedCaps uint8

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
	docSet     *indexSet         // document scope: index + ::part() rules
	attrLists  [][]ruleRef       // attrBuckets scratch (ruleindex.go)
	attrRS     *ruleSet          // attrBuckets: the rule set being looked up
	attrFn     func(name string) // attrBuckets callback, made once
	calc       calcMemo          // stable computed calc nodes (values.go absolutize)
	matchedBuf []matched         // collect result scratch (Compute; taken while in use)
	rankBuf    []int32           // buildCustom scratch
	inhScratch []*InheritedStyle // scratch inherited groups (inhshare.go)
	resScratch []*resetGroups    // scratch reset sub-groups (resetshare.go)
	uaSet      *indexSet         // UA and user rules only (for elements in shadow trees)
	targets    []*indexSet
	scoped     bool // building a shadow tree scope's index
	scopes     map[any]*scopeEntry
	scopeSets  map[string]*sharedIndex
	scopeVer   uint64
	indexGen   uint64 // incremented by every index rebuild (scopeEntry.gen)
	// rulesGen changes with every rebuild and every incremental rule
	// change (ruleincr.go): IndexGeneration.
	rulesGen uint64
	// children's inherited groups by parent group and reset sub-groups
	// by cascade inputs, for sharing (inhshare.go, resetshare.go)
	inhShare map[*InheritedStyle][inhSharePerParent]*InheritedStyle
	resShare map[uint64]*resetShareEntry
	// authorRoot is the author origin's unlayered layer of the document
	// index, and sheetBase the order before each author sheet's first
	// entry (-1: the sheet is listed twice), for incremental rule
	// changes (ruleincr.go); sheetLive records the sheets whose rules
	// were indexed (enabled, media matching).
	authorRoot *layerNode
	sheetBase  map[*Stylesheet]int
	sheetLive  map[*Stylesheet]bool
	// the author part of the last build, continued by appendSheets
	// (ruleincr.go): what the build read of each sheet besides its rules,
	// the next order and anonymous layer numbers, the imported sheets
	// added, and the largest order given to an entry since
	authorSnap []sheetSnap
	// rare reset groups by matched entries, for sharing (raresharing.go)
	rareShare   map[uint64]*RareResetStyle
	buildOrder  int
	buildAnon   int
	buildImport map[*Stylesheet]bool
	orderHi     int
	keyframes   map[string]*KeyframesRule
	fontFaces   []*FontFaceRule
	registered  map[string]*PropertyRule
	pages       []*PageRule

	positionTry map[string]*PositionTryRule // @position-try rules by name (anchor_props.go)

	// scopedPseudoRules cache: 1 yes, -1 no, 0 unknown; valid for
	// {scopeVer, rulesGen} = pseudoScopedVer
	pseudoScoped    [PseudoUnsupported + 1]int8
	pseudoScopedVer [2]uint64
	// pseudoDoc memoizes the document index part of HasPseudoRules
	// (1 yes, -1 no, 0 unknown) for rulesGen pseudoDocGen-1
	pseudoDoc    [PseudoUnsupported + 1]int8
	pseudoDocGen uint64
	noScopeMemo  bool                          // tests: match @scope by the ancestor walk only
	typedMemo    map[typedKey][]ComponentValue // context-free typed custom values (registered.go)

	// Interrupt, if set, is polled while matching rules (see
	// MatchContext.Interrupt): long matching stops early, with rules left
	// unmatched, once the host work is being abandoned.
	Interrupt func() bool

	// OnHas, if set, is called with the anchor element, the element
	// being styled and the first selector of the argument list (see
	// HasRule.Sels) every time a :has() pseudo-class is evaluated while
	// rules are matched for Compute (before any memo short-cut). A style
	// computed by the engine can depend on :has() only at the anchors
	// reported while it was computed: invalidation needs to consider no
	// other element (Blink's "affected by :has()" flags), only the
	// anchor's own style when the anchor was the element styled, and
	// only the :has() groups reported.
	OnHas func(anchor, styled Element, arg *Selector)

	// NoMatchCache disables the matched-properties cache (ComputeReusing
	// always computes; tests compare against it).
	NoMatchCache bool

	// elemDeps collects the element-dependent inputs (depSiblingIndex,
	// ...) read while a style is built (matchcache.go)
	elemDeps uint8
	// matched-properties cache (matchcache.go): statistics
	// (MatchCacheStats), entry identities, compute environment
	mpcHits, mpcMisses uint64
	entIntern          map[entIdent]uint64
	envGen             uint64
	envMedia           MediaEnv
	envQuirks          bool
	envReg             map[string]*PropertyRule

	// scratch
	winners []winner
	touched []PropID
	bloom   bloomCache
	epoch   uint64

	customLive *atomic.Int64 // fresh custom-property tokens alive (retainCustom)
	cc         customCache   // shared computed custom-property sets (customcache.go)

	// container queries (container.go)
	curPseudo        PseudoElement // pseudo-element being matched
	usesContainers   bool
	containerPending bool
	styleQueries     bool // a container style() query was evaluated (CustomRebaseSafe)
}

// MediaEnv returns the current media environment.
func (e *Engine) Media() MediaEnv { return e.media }

// NewEngine creates an engine with the given UA style sheet (may be nil).
func NewEngine(ua *Stylesheet) *Engine {
	ensureInit()
	return &Engine{ua: ua, media: MediaEnv{Width: 1024, Height: 768, DPR: 1}, dirty: true}
}

// SetSheets replaces the author style sheets (document order). The rule
// index is rebuilt at the next match, except for the same sheets again
// (nothing changed) and sheets appended after the current ones, whose
// rules are added to the index (ruleincr.go appendSheets).
func (e *Engine) SetSheets(s []*Stylesheet) {
	if !e.dirty && e.index != nil && e.appendSheets(s) {
		return
	}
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

// IndexGeneration brings the rule index up to date and returns its
// generation, which changes with every rebuild: after the sheets, their
// rules (CSSOM, via Invalidate), the media environment or quirks mode
// changed. Callers use it to cache data derived from the sheets.
func (e *Engine) IndexGeneration() uint64 {
	e.ensureIndex()
	return e.rulesGen
}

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
	if p >= 0 && int(p) < len(e.pseudoDoc) {
		// layout asks several times per box: memoized per index
		// generation (the map lookup was a visible cost)
		if e.pseudoDocGen != e.rulesGen+1 {
			e.pseudoDoc = [len(e.pseudoDoc)]int8{}
			e.pseudoDocGen = e.rulesGen + 1
		}
		switch e.pseudoDoc[p] {
		case 1:
			return true
		case -1:
			return e.scopedPseudoRules(p)
		}
		rs := e.index[p]
		if rs != nil && rs.count > 0 {
			e.pseudoDoc[p] = 1
			return true
		}
		e.pseudoDoc[p] = -1
		return e.scopedPseudoRules(p)
	}
	rs := e.index[p]
	if rs != nil && rs.count > 0 {
		return true
	}
	return e.scopedPseudoRules(p)
}

// ---------------------------------------------------------------------------
// rule index

type scopeInfo struct {
	root, limit       SelectorList
	parent            *scopeInfo
	rootRef, limitRef bool // the root / limit selector references :scope or &
}

type ruleEntry struct {
	sel        *Selector
	decls      []propDecl
	origin     Origin
	layer      *layerNode
	order      int
	scope      *scopeInfo
	scopeRef   bool // sel references :scope or & (inside @scope)
	containers []*ContainerRule
	hashes     []uint32
	seen       uint64     // collect epoch (dedupe of multi entries)
	multi      bool       // in more than one bucket of its rule sets (ruleindex.go)
	lazy       declSource // decls not fetched yet (compiled on first match)
	custom     int8       // declares custom properties: 0 unknown, 1 no, 2 yes (customcache.go)
	id         uint64     // cascade identity, assigned when first keyed (matchcache.go entID)
}

// AttrNamesElement may be implemented by an Element to list its attribute
// local names (any case); the rule index then only tries the attribute
// bucketed rules of attributes the element has. Without it every such
// rule is tried.
type AttrNamesElement interface {
	EachAttrName(fn func(name string))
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
	imported   map[*Stylesheet]bool // imported sheets already added (cycles, shared DAGs)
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
	e.indexGen++
	e.rulesGen++
	e.scoped = false
	e.keyframes = map[string]*KeyframesRule{}
	e.positionTry = map[string]*PositionTryRule{}
	e.fontFaces = nil
	e.registered = map[string]*PropertyRule{}
	e.pages = nil
	e.bloom = bloomCache{}
	// the sharing tables keep nothing of the old rules alive
	e.rareShare, e.inhShare, e.resShare = nil, nil, nil
	order := 0
	anon := 0
	// An imported sheet is added once per index build: @import graphs are
	// trees when the loader parses every import afresh, but a sheet
	// object reachable twice (a cycle or a shared DAG) would otherwise be
	// walked once per path, 2^depth times.
	imported := map[*Stylesheet]bool{}
	e.authorRoot, e.sheetBase, e.sheetLive = nil, nil, nil
	addSheets := func(origin Origin, sheets []*Stylesheet) {
		root := &layerNode{}
		if origin == OriginAuthor {
			e.authorRoot = root
			e.sheetBase = make(map[*Stylesheet]int, len(sheets))
			e.sheetLive = make(map[*Stylesheet]bool, len(sheets))
		}
		for _, s := range sheets {
			if origin == OriginAuthor && s != nil {
				// a gap before each sheet: rules inserted at its start
				// (ruleincr.go) order after the previous sheet's
				order += orderStride
				if _, dup := e.sheetBase[s]; dup {
					e.sheetBase[s] = -1
				} else {
					e.sheetBase[s] = order
				}
			}
			if s == nil || s.Disabled || !s.Media.Matches(&e.media) {
				continue
			}
			if origin == OriginAuthor {
				e.sheetLive[s] = true
			}
			e.addRules(s.Rules, buildCtx{origin: origin, layer: root, anon: &anon, imported: imported}, &order, 0)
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
	e.authorSnap = snapSheets(e.author)
	e.buildOrder, e.buildAnon, e.buildImport, e.orderHi = order, anon, imported, order
	e.noteEnv() // matchcache.go
}

func (e *Engine) addRules(rules []Rule, bc buildCtx, order *int, depth int) {
	if depth > maxRuleDepth*2 {
		return
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *StyleRule:
			e.addStyleLazy(r.Selectors, r, r.Decls, &r.lazy, r.parsed, bc, order)
			if len(r.Rules) > 0 {
				e.addRules(r.Rules, bc, order, depth+1)
			}
		case *NestedDeclarationsRule:
			if r.Parent != nil {
				e.addStyleLazy(r.Parent.Selectors, r, r.Decls, &r.lazy, r.parsed, bc, order)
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
			if r.Sheet == nil || r.Sheet.Disabled || !r.Media.Matches(&e.media) || bc.imported[r.Sheet] {
				continue
			}
			if r.Supports != nil && !r.Supports.Eval() {
				continue
			}
			if bc.imported != nil {
				bc.imported[r.Sheet] = true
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
			nbc.scope = &scopeInfo{root: r.Root, limit: r.Limit, parent: bc.scope,
				rootRef: listReferencesScope(r.Root), limitRef: listReferencesScope(r.Limit)}
			e.addRules(r.Rules, nbc, order, depth+1)
		case *KeyframesRule:
			if _, exists := e.keyframes[r.Name]; !e.scoped || !exists {
				e.keyframes[r.Name] = r
			}
		case *PositionTryRule:
			if _, exists := e.positionTry[r.Name]; !e.scoped || !exists {
				e.positionTry[r.Name] = r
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
				e.registered[r.Name] = computedInitial(r) // registered.go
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

// fetchDecls compiles the entry's declarations if they are pending.
func (ent *ruleEntry) fetchDecls() {
	if ent.lazy != nil {
		ent.decls = ent.lazy.compiledDecls()
		ent.lazy = nil
	}
}

// declSource is a rule whose declarations may still be uncompiled
// (lazyDecls).
type declSource interface{ compiledDecls() []propDecl }

// addStyleLazy is addStyle for a rule whose declarations may be compiled
// lazily: the entries compile them when they first match.
func (e *Engine) addStyleLazy(sels SelectorList, src declSource, raw []Declaration, l *lazyDecls, decls []propDecl, bc buildCtx, order *int) {
	if !l.pending.Load() {
		e.addStyle(sels, src.compiledDecls(), bc, order)
		return
	}
	if len(raw) == 0 && l.src == "" { // (compact rule: source text only)
		return
	}
	e.addStyleSrc(sels, nil, src, bc, order)
}

func (e *Engine) addStyle(sels SelectorList, decls []propDecl, bc buildCtx, order *int) {
	if len(decls) == 0 {
		return
	}
	e.addStyleSrc(sels, decls, nil, bc, order)
}

func (e *Engine) addStyleSrc(sels SelectorList, decls []propDecl, src declSource, bc buildCtx, order *int) {
	*order += orderStride
	for _, sel := range sels {
		ent := &ruleEntry{sel: sel, decls: decls, lazy: src, origin: bc.origin, layer: bc.layer, order: *order,
			scope: bc.scope, containers: bc.containers}
		if bc.scope != nil {
			ent.scopeRef = selectorReferencesScope(sel)
		}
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
	if h == 0 {
		h = 1 // 0 marks "no hash" in ruleRef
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
// trees (docs/security-status.md top 9: 22-36 s for one call). Filters are
// immutable once stored. ResetAncestorCache must be called when the tree
// or the attributes of elements change (style.Resolver does).
type bloomCache struct {
	cur, old map[Element]*bloomFilter
	scopes   scopeMemo       // @scope roots per element (scopememo.go)
	has      hasMemo         // negative :has() results (hasmemo.go)
	sib      siblingCache    // sibling-index() / sibling-count() (sibindex.go)
	reg      regDefaultsMemo // sets holding the registered-property defaults (registered.go)
	nth      nthMemo         // plain sibling indexes (match.go)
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
	for _, c := range elementClasses(a) {
		f.add(hashStr('.', c))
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

// maxElementSteps bounds the matching work for one element (all rules
// together; each rule also has its own maxMatchSteps budget). Rules left
// when it is spent stay unmatched.
const maxElementSteps = 16 << 20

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

// scopedMatch matches a rule inside @scope: el must match the selector
// with some scoping root r (an inclusive ancestor of el matching the root
// selector, and itself in scope of the enclosing @scope, if any) such that
// no scoping limit lies between r (exclusive) and el (inclusive). The
// ancestors are walked once, bottom-up: a selector that does not reference
// :scope matches independently of r and is tested first, and a limit
// selector that does not reference :scope is tested once per ancestor, so
// the walk is O(depth) per element (it used to be O(depth^2), cubic over a
// deep tree). For a top-level @scope the live roots are memoized per
// element (scopememo.go), so the walk is O(1) amortized per element over
// a top-down style pass. Auxiliary matches share ctx's step counter and
// interrupt.
func (e *Engine) scopedMatch(ent *ruleEntry, el Element, ctx *MatchContext) bool {
	aux := ctx.sub(e.quirks, nil)
	ok := e.scopedMatchAux(ent, el, ctx, aux)
	return !ctx.join(aux) && ok
}

func (e *Engine) scopedMatchAux(ent *ruleEntry, el Element, ctx, aux *MatchContext) bool {
	sc := ent.scope
	explicit := ent.scopeRef
	if !explicit {
		ctx.steps = 0
		ctx.scopeRoot = nil
		if !ent.sel.matches(el, ctx) {
			return false
		}
	}
	if roots, ok := e.liveRoots(sc, el, aux); ok {
		// memoized roots (scopememo.go), nearest first
		for i, r := range roots {
			if i > 0 && sameElement(r, roots[i-1]) {
				continue // a nested scope's root, listed once per parent root
			}
			if !explicit {
				if !sameElement(r, el) { // the implicit ":scope " prefix needs a proper ancestor
					return !aux.stopped
				}
				continue
			}
			ctx.steps = 0
			ctx.scopeRoot = r
			ok := ent.sel.matches(el, ctx)
			ctx.scopeRoot = nil
			if ok {
				return true
			}
			if ctx.stopped {
				return false
			}
		}
		return false
	}
	var prev Element // child of r on the path to el
	for r, n := el, 0; r != nil; r, n = parentOf(r), n+1 {
		ctx.steps = 0
		ctx.scopeRoot = nil
		if ctx.step(); ctx.stopped || aux.stopped || n > maxScopeWalk {
			return false
		}
		if sc.limit != nil && !sc.limitRef && prev != nil {
			// prev now lies between r and el: a limit there cuts off r
			// and every root above it
			if scopeSelMatches(sc.limit, prev, nil, aux) {
				return false
			}
		}
		prev = r
		if !explicit && sameElement(r, el) {
			continue // the implicit ":scope " prefix needs a proper ancestor
		}
		if !isScopeRoot(sc, r, el, aux, 0) {
			continue
		}
		if sc.limit != nil && sc.limitRef && limitedBetween(sc, r, el, aux) {
			continue
		}
		if !explicit {
			return !aux.stopped
		}
		ctx.steps = 0
		ctx.scopeRoot = r
		ok := ent.sel.matches(el, ctx)
		ctx.scopeRoot = nil
		if ok {
			return true
		}
	}
	return false
}

// maxScopeWalk bounds the ancestors visited by one @scope walk.
const maxScopeWalk = 1 << 16

// scopeSelMatches matches an @scope root or limit selector list against x
// with :scope = root, using the auxiliary context aux.
func scopeSelMatches(l SelectorList, x, root Element, aux *MatchContext) bool {
	aux.steps = 0
	aux.scopeRoot = root
	ok := matchSubList(l, x, aux)
	aux.scopeRoot = nil
	return ok && !aux.stopped
}

// isScopeRoot reports whether r is a scoping root of sc for the subject
// el (a descendant of r): r matches the root selector (no selector: the
// document root) and, for a nested @scope, lies in the scope of an
// enclosing root R (the inner root selector is relative to R: ":scope
// .inner" unless it uses :scope / &) with no limit of R between R and el
// (Chromium 156: an element past the outer limit is out of the inner
// scope too).
func isScopeRoot(sc *scopeInfo, r, el Element, aux *MatchContext, depth int) bool {
	if sc.parent == nil {
		if sc.root == nil {
			return r.IsRoot()
		}
		return scopeSelMatches(sc.root, r, nil, aux)
	}
	if depth > maxRuleDepth {
		return false
	}
	if sc.root != nil && !sc.rootRef && !scopeSelMatches(sc.root, r, nil, aux) {
		return false // the root selector does not depend on R: test it first
	}
	start := parentOf(r)
	if sc.rootRef {
		start = r
	}
	for R, n := start, 0; R != nil; R, n = parentOf(R), n+1 {
		if aux.step(); aux.stopped || n > maxScopeWalk {
			return false
		}
		if !isScopeRoot(sc.parent, R, el, aux, depth+1) {
			continue
		}
		if sc.parent.limit != nil && limitedBetween(sc.parent, R, el, aux) {
			// el is past a limit of R; unless the limit references
			// :scope, it is also past it for every root above R
			if !sc.parent.limitRef {
				return false
			}
			continue
		}
		if sc.root == nil || scopeSelMatches(sc.root, r, R, aux) {
			return true
		}
	}
	return false
}

// limitedBetween reports whether an element between root (exclusive) and
// el (inclusive) matches sc's limit selector with :scope = root.
func limitedBetween(sc *scopeInfo, root, el Element, aux *MatchContext) bool {
	for x, n := el, 0; x != nil && !sameElement(x, root); x, n = parentOf(x), n+1 {
		if aux.step(); aux.stopped || n > maxScopeWalk {
			return true
		}
		if scopeSelMatches(sc.limit, x, root, aux) {
			return true
		}
	}
	return false
}

func listReferencesScope(l SelectorList) bool {
	for _, s := range l {
		if selectorReferencesScope(s) {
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

// HasMatchingRules reports whether any rule matches el (or its
// pseudo-element): len(MatchedSelectors(el, pseudo)) > 0 without
// building the list.
func (e *Engine) HasMatchingRules(el Element, pseudo PseudoElement) bool {
	e.ensureIndex()
	ents := e.collect(el, pseudo)
	e.putMatched(ents)
	return len(ents) > 0
}

// sortEntries orders matched rules by cascade precedence (stable).
// slices.SortStableFunc, not sort.SliceStable: the latter allocates a
// reflection-based swapper on every call (once per element styled).
func sortEntries(ents []matched) {
	slices.SortStableFunc(ents, func(x, y matched) int {
		a, b := x.ent, y.ent
		if x.ctx != y.ctx {
			return cmp.Compare(y.ctx, x.ctx)
		}
		if a.origin != b.origin {
			return cmp.Compare(a.origin, b.origin)
		}
		if a.layer.rank != b.layer.rank {
			return cmp.Compare(a.layer.rank, b.layer.rank)
		}
		if a.sel.Specificity != b.sel.Specificity {
			return cmp.Compare(a.sel.Specificity, b.sel.Specificity)
		}
		return cmp.Compare(a.order, b.order)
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
// The result may share its rare reset group with the initial style (see
// ResetStyle.RareResetStyle): callers that modify it must Clone it first.
func (e *Engine) Compute(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement) *ComputedStyle {
	return e.compute(el, inline, parent, pseudo, nil, nil)
}

// ComputeReusing is Compute (pseudo PseudoNone) for an element whose
// previous computed style is old (nil: none): when the matched-properties
// cache finds that old was computed by this engine from the same inputs
// (matchcache.go), it returns old itself without running the cascade.
// old must be el's own style, never another element's.
func (e *Engine) ComputeReusing(el Element, inline []Declaration, parent, old *ComputedStyle) *ComputedStyle {
	return e.compute(el, inline, parent, PseudoNone, nil, old)
}

// compute is Compute; try holds the declarations of an @position-try rule
// (ComputeTry), which win over author normal declarations; old, if not
// nil, is el's previous style (ComputeReusing).
func (e *Engine) compute(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement, try []propDecl, old *ComputedStyle) *ComputedStyle {
	e.ensureIndex()
	if isNilElement(el) {
		return InitialStyle()
	}
	ents := e.collect(el, pseudo)
	defer e.putMatched(ents)
	sortEntries(ents)
	var hints []Declaration
	if pseudo != PseudoNone {
		inline = nil
	} else if e.PresentationalHints != nil {
		hints = e.PresentationalHints(el)
	}
	keyed := pseudo == PseudoNone && try == nil
	if keyed && old != nil && !e.NoMatchCache {
		if old.mpc.reusable(old, e, parent, inline, hints, ents) {
			e.mpcHits++
			return old
		}
		e.mpcMisses++
	}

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
	var ck customKey
	ckOK, customHit := false, false // customcache.go

	var refs NameBloom // custom properties the matched declarations read (customdep.go)
	consider := func(c candidate) {
		d := c.decl
		if d.refs != nil {
			refs.or(d.refs)
		}
		if d.id == 0 {
			if customHit {
				return // the computed set comes from the cache
			}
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
		for i := range try {
			// the position fallback origin: above author normal, below
			// author !important (level 4 is otherwise unused)
			f(candidate{key: cascadeKey{level: 4, order: i}, decl: &try[i], origin: OriginAuthor})
		}
	}
	var cached customCacheVal
	if ck, ckOK = e.customCacheKey(ents, parent, inline, hints); ckOK {
		cached, customHit = e.customCacheGet(ck)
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
		ckOK = false
	}
	// element-dependent inputs read while building (matchcache.go);
	// a nested compute (container queries) adds its own to the caller's
	savedDeps, savedSib := e.elemDeps, e.bloom.sib.used
	e.elemDeps, e.bloom.sib.used = 0, false
	var cs *ComputedStyle
	switch {
	case customHit:
		cs = e.buildCustom(el, parent, pseudo, nil, cached, true, nil)
	case ckOK:
		cs = e.buildCustom(el, parent, pseudo, customWin, customCacheVal{}, false, &ck)
	default:
		cs = e.build(el, parent, pseudo, customWin)
	}
	deps := e.elemDeps
	if e.bloom.sib.used {
		deps |= depSiblingIndex
	}
	e.elemDeps, e.bloom.sib.used = savedDeps|deps, savedSib || deps&depSiblingIndex != 0
	cs.varRefs = refs
	cs.fontDep = deps&depFontUnits != 0
	if keyed && deps == 0 && !cs.attrDep && !cs.namesAnimation() {
		cs.mpc = e.newMatchKey(cs, parent, inline, hints, ents)
	}
	e.shareGroups(cs, ents, inline, hints) // raresharing.go
	return cs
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
	return e.buildCustom(el, parent, pseudo, customWin, customCacheVal{}, false, nil)
}

// buildCustom is build; with useCached the computed custom-property set
// (before typed registered properties are computed) and the names the
// element declares are cached, otherwise they are computed from customWin
// and, when store is set, cached under it.
func (e *Engine) buildCustom(el Element, parent *ComputedStyle, pseudo PseudoElement, customWin map[string]candidate, cached customCacheVal, useCached bool, store *customKey) *ComputedStyle {
	isRoot := parent == nil
	if parent == nil {
		parent = initialStyle
	}
	cs := &ComputedStyle{}
	e.beginInherited(cs, parent) // inhshare.go
	cs.ResetStyle = initialStyle.ResetStyle
	rg := e.beginReset(cs) // resetshare.go
	if useCached {
		cs.Custom, cs.customDecl = cached.set, cached.decl
	} else {
		if !isRoot {
			// (the root never takes a parent's set: RebaseCustom)
			cs.customDecl = newCustomDecls(customWin)
		}
		cs.Custom = parent.Custom
		if isRoot {
			cs.Custom = nil
		}
		e.applyRegisteredDefaults(cs, parent, isRoot)
		e.cc.degraded = false
		if len(customWin) > 0 {
			cs.Custom = e.computeCustomEl(cs.Custom, parent, customWin, el)
			for _, c := range customWin {
				if c.decl.elemDep {
					cs.attrDep = true
					break
				}
			}
		}
		if store != nil && !e.cc.degraded {
			e.customCachePut(*store, customCacheVal{cs.Custom, cs.customDecl})
		}
	}
	cx := &computeCtx{cs: cs, parent: parent, env: &e.media, baseURL: e.BaseURL, isRoot: isRoot, el: el}
	rfs := parent.RootFontSize()
	rlh := parent.rootLineHeightPx()
	cx.lc = lengthCtx{fontSize: parent.FontSize, rootFontSize: rfs, lineHeight: parent.LineHeightPx(), rootLineHeight: rlh,
		vw: e.media.Width, vh: e.media.Height, el: el, sib: &e.bloom.sib, calcMemo: &e.calc}
	if e.Containers != nil && !isRoot {
		cx.lc.cq = &cqCtx{e: e, el: el, pseudo: pseudo}
	}
	if e.FontRatios != nil {
		cx.fu = fontUnits{e: e, cs: parent}
		cx.lc.fu = &cx.fu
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
				cx.dark = cs.ColorScheme.UsedDark(e.media.PrefersDark)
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
				if cx.lc.fu != nil {
					cx.lc.fu.reset(cs)
				}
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
	// Visit only the properties with a winner (e.touched), in priority
	// order: the ones of priority <= 1 first, then (once direction and
	// writing-mode are known) the logical properties are mapped to
	// physical ones, which can add winners, and the rest follow.
	order := propsByPriority()
	ranks := e.touchedRanks(e.rankBuf[:0], e.touched)
	e.rankBuf = nil
	i := 0
	for ; i < len(ranks) && order[ranks[i]].priority <= 1; i++ {
		if i > 0 && ranks[i] == ranks[i-1] {
			continue
		}
		d := order[ranks[i]]
		e.applyWinner(d, cs, parent, cx, &budget)
	}
	n0 := len(e.touched)
	e.mapLogical(cs)
	if len(e.touched) > n0 {
		ranks = e.touchedRanks(ranks, e.touched[n0:])
	}
	for ; i < len(ranks); i++ {
		if i > 0 && ranks[i] == ranks[i-1] {
			continue
		}
		d := order[ranks[i]]
		advance(uint8(minInt(int(d.priority), 4)))
		e.applyWinner(d, cs, parent, cx, &budget)
	}
	e.rankBuf = ranks[:0]
	advance(4)
	fixup(cs, parent, isRoot, pseudo)
	e.computeRegisteredTyped(cs, parent, cx)
	e.endInherited(cs, parent)
	e.endReset(cs, rg)
	return cs
}

// applyWinner applies the cascade winner of d, if any.
func (e *Engine) applyWinner(d *propDef, cs, parent *ComputedStyle, cx *computeCtx, budget *int) {
	w := &e.winners[d.id]
	if !w.set {
		return
	}
	if w.cand.decl.elemDep {
		cs.attrDep = true
	}
	e.apply(d, w.cand.decl, cs, parent, cx, budget)
}

// touchedRanks adds the priority ranks of ids to the sorted rank list
// ranks (insertion sort: the lists are short) and returns it.
func (e *Engine) touchedRanks(ranks []int32, ids []PropID) []int32 {
	for _, id := range ids {
		r := int32(-1)
		if int(id) < len(priorityRank) {
			r = priorityRank[id]
		}
		if r < 0 {
			continue
		}
		j := len(ranks)
		ranks = append(ranks, r)
		for j > 0 && ranks[j-1] > r {
			ranks[j] = ranks[j-1]
			j--
		}
		ranks[j] = r
	}
	return ranks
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
		if pg, pv, hit := e.pendingGet(d, decl, cs.Custom); hit {
			g, val = pg, pv
		} else {
			g, val = e.pendingSubst(d, decl, cs, parent, cx, budget)
		}
	} else if decl.mathToks != nil && g == gNone {
		if v, ok := d.parseValue(resolveComputeMath(decl.mathToks, computeMathLC(d, cx)), decl.base); ok {
			val = v // math depending on the element (calc.go)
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
	if !d.inherited {
		cs.inheritsReset = true
	}
	d.copyFrom(cs, parent)
	if d.name == "font-size" {
		cs.fontSizeKW, cs.fontSizeFactor = parent.fontSizeKW, parent.fontSizeFactor
	}
	if d.name == "border-image-slice" && cs.BorderImageFill != parent.BorderImageFill {
		cs.ownRare() // (rare group: never write the shared initial one)
		cs.BorderImageFill = parent.BorderImageFill
	}
}

// fixup applies the cross-property adjustments of CSS 2 §9.7 and friends.
// It runs inside buildCustom, while cs's inherited group and reset
// sub-groups are its scratch ones (written without ownInherited /
// ownReset).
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
		// children of the legacy -webkit-box are not blockified (Blink):
		// layout wraps inline-level runs into anonymous items
		if (pd.Inner == DisplayInnerFlex || pd.Inner == DisplayInnerGrid) && !pd.IsInternal() && !pd.IsNone() && !pd.IsContents() {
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
	// text-align: match-parent computes to the parent's value, with an
	// inherited start/end resolved against the parent's direction (css-text-3)
	if cs.TextAlign == TextAlignMatchParent {
		pa, rtl := TextAlignStart, false
		if parent != nil {
			pa, rtl = parent.TextAlign, parent.Direction == DirectionRtl
		}
		switch pa {
		case TextAlignStart, TextAlignMatchParent:
			pa = TextAlignLeft
			if rtl {
				pa = TextAlignRight
			}
		case TextAlignEnd:
			pa = TextAlignRight
			if rtl {
				pa = TextAlignLeft
			}
		}
		cs.TextAlign = pa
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
	fixupAnchors(cs) // anchor.go
	finalizeColors(cs)
}

// ---------------------------------------------------------------------------
// custom properties

const (
	maxVarBudget    = 1 << 18 // tokens produced by var() substitution per element
	maxCustomTokens = 1 << 16 // size cap for one substituted value (tokens)
	maxVarBytes     = 2 << 20 // token bytes produced by var() substitution per element
	maxCustomBytes  = 1 << 20 // token byte cap for one substituted custom property value
	// maxCustomProps bounds the custom properties one element declares
	// (distinct names whose winning declaration applies to it). Design
	// systems put thousands on :root (Discord: ~4900, from theme classes
	// stacked on <html>); beyond the cap the last declared are dropped
	// (customcap.go). Memory is bounded separately: unsubstituted values
	// share the stylesheet's tokens, substituted ones are charged to
	// maxVarBudget per element and maxRetainedCustomTokens per Engine,
	// and children share their parent's set (customprops.go).
	maxCustomProps = 1 << 16

	// Custom properties whose value needed var() substitution own a fresh
	// token slice (104 bytes a token), kept for as long as the element's
	// style is cached. A few bytes of CSS can make every element keep
	// megabytes ("--x: var(--big) a", with --big a 2^16-token doubling
	// chain), so beyond customFreeTokens per element the fresh tokens are
	// charged to a budget per Engine (customLive), released by a runtime
	// cleanup when the tokens are garbage collected. A value that does not
	// fit is invalid at computed-value time (as over-long values are in
	// Chromium). A value that is a single var() shares the referenced
	// slice and costs nothing.
	customFreeTokens        = 64
	maxRetainedCustomTokens = 1 << 20
)

// retainCustom charges n fresh custom-property tokens held by toks to the
// engine's budget; false if they do not fit.
func (e *Engine) retainCustom(toks []ComponentValue, n int) bool {
	if n <= 0 || len(toks) == 0 {
		return true
	}
	if e.customLive == nil {
		e.customLive = new(atomic.Int64)
	}
	live := e.customLive
	if live.Add(int64(n)) > maxRetainedCustomTokens {
		live.Add(-int64(n))
		return false
	}
	runtime.AddCleanup(&toks[0], func(n int64) { live.Add(-n) }, int64(n))
	return true
}

// soleVarRef returns the value referenced by toks when toks (trimmed) is a
// single var() whose custom property is set: the value can then share the
// referenced slice instead of copying it.
func soleVarRef(toks []ComponentValue, custom customLookup) ([]ComponentValue, bool) {
	toks = trimWS(toks)
	if len(toks) != 1 || !toks[0].IsFunction("var") {
		return nil, false
	}
	args := trimWS(toks[0].Children)
	if len(args) == 0 || args[0].Type != IdentToken || !isCustomPropertyName(args[0].Value) {
		return nil, false
	}
	if len(args) > 1 && args[1].Type != CommaToken && args[1].Type != WhitespaceToken {
		return nil, false
	}
	return custom.get(args[0].Value)
}

// applyRegisteredDefaults resets non-inherited registered properties to
// their initial value (and gives inherited ones their initial value at the
// root or where nothing is inherited). Values are compared by identity, so
// a child of an element that did not set them shares its parent's set: no
// per-element copy (github.com's @property {inherits:false} used to copy
// thousands of :root variables into every element).
func (e *Engine) applyRegisteredDefaults(cs, parent *ComputedStyle, isRoot bool) {
	if len(e.registered) == 0 || !isRoot && e.registeredDefaultsFast(cs) {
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
	e.bloom.reg.mark(cs.Custom) // (registered.go)
}

func (e *Engine) computeCustom(inherited *CustomProps, parent *ComputedStyle, wins map[string]candidate) *CustomProps {
	return e.computeCustomEl(inherited, parent, wins, nil)
}

// computeCustomEl is computeCustom for element el (read by attr(); nil
// when unknown).
func (e *Engine) computeCustomEl(inherited *CustomProps, parent *ComputedStyle, wins map[string]candidate, el Element) *CustomProps {
	m := &customEdit{src: inherited}
	// scratch maps (the Engine is not reentrant; the guard covers the
	// animation path calling in from an Override)
	var raw map[string]*propDecl
	var state map[string]uint8
	names := []string(nil)
	if !e.cc.busy {
		e.cc.busy = true
		defer func() { e.cc.busy = false }()
		if e.cc.raw == nil {
			e.cc.raw = map[string]*propDecl{}
			e.cc.state = map[string]uint8{}
		}
		raw, state, names = e.cc.raw, e.cc.state, e.cc.names[:0]
		defer func() {
			if len(raw) > 512 {
				// do not keep clearing a huge map for every element
				e.cc.raw, e.cc.state, e.cc.names = nil, nil, nil
				return
			}
			clear(raw)
			clear(state)
			e.cc.names = names[:0]
		}()
	} else {
		raw, state = map[string]*propDecl{}, map[string]uint8{}
	}
	// applyGlobal applies a CSS-wide keyword (also one an attr() or if()
	// substituted)
	applyGlobal := func(name string, g globalKW) {
		switch g {
		case gInherit:
			if v, ok := parent.Custom.Get(name); ok {
				m.set(name, v)
			} else {
				m.del(name)
			}
		case gInitial:
			if r, ok := e.registered[name]; ok && r.HasInitial {
				m.set(name, r.InitialValue)
			} else {
				m.del(name)
			}
		default: // unset, revert, revert-layer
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
		}
	}
	anyDep := false
	if len(wins) > maxCustomProps {
		wins = e.capCustomWins(wins) // customcap.go: deterministic overflow
	}
	for name, c := range wins {
		d := c.decl
		if d.global != gNone {
			applyGlobal(name, d.global)
			continue
		}
		raw[name] = d
		anyDep = anyDep || d.elemDep
	}
	// resolve with cycle detection
	const (
		visiting = 1 << iota
		done
		invalid
	)
	var stack []string
	budget := maxVarBudget
	byteBudget := maxVarBytes
	fresh := 0 // fresh tokens kept by this element (see retainCustom)
	var resolve func(name string, depth int)
	var store func(name string, d *propDecl, mo *substMemo, out []ComponentValue, ok, memo bool)
	var sc *substCtx
	if anyDep {
		// lazy lookups for attr() / if(): resolve a reference on first use;
		// a property on the resolution stack (a cycle) or invalid reads as
		// missing
		look := &lazyCustom{m: m, ensure: func(n string) bool {
			if _, isRaw := raw[n]; isRaw {
				resolve(n, len(stack))
			}
			return state[n]&(visiting|invalid) == 0
		}}
		sc = newSubstCtx(e, look, &budget, e.provisionalCtx(parent, el), el, parent.Custom)
		sc.byteBudget = &byteBudget
	}
	resolve = func(name string, depth int) {
		st := state[name]
		switch {
		case st&done != 0:
			return
		case st&visiting != 0:
			// cycle: everything on the stack from name onwards
			for i := len(stack) - 1; i >= 0; i-- {
				state[stack[i]] |= invalid
				if stack[i] == name {
					break
				}
			}
			return
		}
		if depth > 256 {
			state[name] = st | invalid
			return
		}
		d := raw[name]
		toks := d.pending
		hasVar := containsVar(toks)
		if hasVar && d.elemDep {
			// attr() / if(): references are resolved as the substitution
			// meets them (lazy), so unused fallbacks and branches add no
			// dependencies
			state[name] = st | visiting
			stack = append(stack, name)
			attrs, cyc := sc.attrs, sc.cycle // attr() cycles are per property
			sc.attrs, sc.cycle = nil, -1
			out, ok := sc.subst(toks, 0)
			sc.attrs, sc.cycle = attrs, cyc
			stack = stack[:len(stack)-1]
			st = state[name]&^visiting | done
			state[name] = st
			if st&invalid == 0 && ok {
				if g := parseGlobal(trimWS(out)); g != gNone {
					applyGlobal(name, g)
					return
				}
			}
			store(name, d, nil, out, ok && st&invalid == 0, false)
			return
		}
		if hasVar {
			state[name] = st | visiting
			stack = append(stack, name)
			var refs []string
			if mo := e.cc.memo[d]; mo != nil && e.cc.index == e.docSet {
				refs = mo.refs
			} else {
				refs = varRefs(toks, nil, 0)
			}
			for _, ref := range refs {
				if _, isRaw := raw[ref]; isRaw {
					resolve(ref, depth+1)
				}
			}
			stack = stack[:len(stack)-1]
		}
		st = state[name]&^visiting | done
		state[name] = st
		if st&invalid != 0 {
			m.del(name)
			return
		}
		if !hasVar {
			m.set(name, toks)
			return
		}
		if v, ok := soleVarRef(toks, m); ok {
			m.set(name, v) // shared, not copied
			return
		}
		v, mo, hit := e.memoLookup(d, m)
		if hit {
			m.set(name, v) // same inputs as the last substitution: share its result
			return
		}
		out, ok := substituteVarsBytes(toks, m, &budget, &byteBudget, e.registered)
		store(name, d, mo, out, ok, true)
	}
	// store records the substitution out of d (ok=false: invalid at
	// computed-value time), memoizing it when memo is set.
	store = func(name string, d *propDecl, mo *substMemo, out []ComponentValue, ok, memo bool) {
		if ok {
			if iv, had := inherited.Get(name); had && tokensEqual(iv, trimWS(out), 0) {
				// the parent computed the same value: share it, so an
				// unchanged child keeps its parent's set
				if memo {
					e.memoStore(d, mo, m, iv)
				}
				m.set(name, iv)
				return
			}
			n, nb := countTokensAndBytes(out, 0)
			fresh += n
			if n > maxCustomTokens || nb > maxCustomBytes || cvTreeDepth(out, 0) > maxCVDepth {
				ok = false
			} else if fresh > customFreeTokens && !e.retainCustom(out, n) {
				ok = false
				e.cc.degraded = true // depends on the engine-wide budget
			}
		}
		if !ok {
			m.del(name)
			state[name] |= invalid
			return
		}
		out = trimWS(out)
		if memo {
			e.memoStore(d, mo, m, out)
		}
		m.set(name, out)
	}
	// deterministic order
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
	n, _ := countTokensAndBytes(v, 0)
	return n
}

func countTokensAndBytes(v []ComponentValue, depth int) (toks, bytes int) {
	if depth > maxCVDepth {
		return 0, 0
	}
	for i := range v {
		toks++
		bytes += len(v[i].Value) + len(v[i].Unit) + 1
		if len(v[i].Children) > 0 {
			ct, cb := countTokensAndBytes(v[i].Children, depth+1)
			toks += ct
			bytes += cb
		}
	}
	return toks, bytes
}

func cvTreeDepth(v []ComponentValue, depth int) int {
	if depth > maxCVDepth {
		return depth
	}
	best := depth
	for i := range v {
		if len(v[i].Children) > 0 {
			if d := cvTreeDepth(v[i].Children, depth+1); d > best {
				best = d
				if best > maxCVDepth {
					return best
				}
			}
		}
	}
	return best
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
	bb := maxVarBytes
	return substituteVarsBytes(v, custom, budget, &bb, reg)
}

func substituteVarsBytes(v []ComponentValue, custom customLookup, budget, byteBudget *int, reg map[string]*PropertyRule) ([]ComponentValue, bool) {
	sc := substCtx{custom: custom, budget: budget, byteBudget: byteBudget, reg: reg, cycle: -1}
	return sc.subst(v, 0)
}

func hasUpperASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

// putMatched returns a collect result to the scratch buffer once Compute is
// done with it (matched entries are not retained past Compute).
func (e *Engine) putMatched(ents []matched) {
	if cap(ents) <= 1<<12 {
		clear(ents)
		e.matchedBuf = ents[:0]
	}
}

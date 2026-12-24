package css

import (
	"strconv"
	"strings"
	"unsafe"
)

// CSS Scoping (shadow DOM) support in the cascade.
//
// Author sheets belong to a tree scope: the document (SetSheets) or a
// shadow tree (SetScopeSheets, keyed by an opaque value such as the shadow
// root node). Elements implementing ShadowElement are matched against
//   - the UA/user rules and the rules of their own scope (context rank 0),
//   - :host rules of their own shadow root (rank hostRank),
//   - ::slotted() rules of the scopes of the slots they are assigned to
//     (rank 1, 2, ... along the chain of slots),
//   - ::part() rules of the scopes enclosing their host (rank -1, -2, ...,
//     following exportparts).
// The rank orders tree contexts in shadow-including tree order; the cascade
// compares it right after origin and importance.

const (
	hostRank      = 1 << 20
	maxScopeChain = 64
)

// indexSet is the rule index of one tree scope.
type indexSet struct {
	byPseudo map[PseudoElement]*ruleSet
	host     []*ruleEntry // rightmost compound contains :host / :host() / :host-context()
	slotted  []*ruleEntry // ::slotted()
	parts    []*ruleEntry // ::part()
}

func newIndexSet() *indexSet { return &indexSet{byPseudo: map[PseudoElement]*ruleSet{}} }

func (s *indexSet) add(ent *ruleEntry, quirks bool) {
	sel := ent.sel
	switch {
	case sel.parts() != nil:
		s.parts = append(s.parts, ent)
	case sel.slotted() != nil:
		s.slotted = append(s.slotted, ent)
	case compoundHasHost(&sel.compounds[0], 0):
		s.host = append(s.host, ent)
		if !compoundHasDirectHost(&sel.compounds[0]) {
			// :where(:root, :host): the other arguments match ordinary
			// elements of this scope too (:host never matches there)
			s.addNormal(ent, quirks)
		}
	default:
		s.addNormal(ent, quirks)
	}
}

// addNormal adds ent to the per-pseudo-element rule sets.
func (s *indexSet) addNormal(ent *ruleEntry, quirks bool) {
	rs := s.byPseudo[ent.sel.PseudoElement]
	if rs == nil {
		rs = newRuleSet()
		s.byPseudo[ent.sel.PseudoElement] = rs
	}
	addToRuleSet(rs, ent, quirks)
}

func (s *indexSet) hasPseudo(p PseudoElement) bool {
	if rs := s.byPseudo[p]; rs != nil && rs.count > 0 {
		return true
	}
	for _, l := range [][]*ruleEntry{s.host, s.slotted, s.parts} {
		for _, ent := range l {
			if ent.sel.PseudoElement == p {
				return true
			}
		}
	}
	return false
}

// compoundHasDirectHost reports whether c itself (not an :is()/:where()
// argument) contains :host, :host() or :host-context().
func compoundHasDirectHost(c *compound) bool {
	for i := range c.simples {
		x := &c.simples[i]
		if x.kind == skPseudoClass && (x.pc == pcHost || x.pc == pcHostFn || x.pc == pcHostContext) {
			return true
		}
	}
	return false
}

// compoundHasHost reports whether c contains :host, :host() or
// :host-context(), directly or in an :is()/:where() argument's subject.
func compoundHasHost(c *compound, depth int) bool {
	if depth > 8 {
		return false
	}
	for i := range c.simples {
		x := &c.simples[i]
		if x.kind != skPseudoClass {
			continue
		}
		switch x.pc {
		case pcHost, pcHostFn, pcHostContext:
			return true
		case pcIs, pcWhere:
			for _, sub := range x.sub {
				if len(sub.compounds) > 0 && compoundHasHost(&sub.compounds[0], depth+1) {
					return true
				}
			}
		}
	}
	return false
}

// scopeEntry is a registered shadow tree scope: its sheets and the index
// built for them (valid while gen equals the engine's indexGen). Looking a
// scope up is a map access on the key; the sheet-list key that shares one
// index between scopes with identical sheets is only built when the index
// of the scope is (re)built.
type scopeEntry struct {
	sheets []*Stylesheet
	set    *indexSet
	gen    uint64
}

// sharedIndex is an index shared by scopes with identical sheet lists. It
// keeps the sheets alive, so the addresses in its key cannot be reused by
// other sheets while it exists.
type sharedIndex struct {
	sheets []*Stylesheet
	set    *indexSet
}

// SetScopeSheets sets the author style sheets of a shadow tree scope (in
// order: <style>/<link> elements of the shadow tree, then its adopted
// sheets). key identifies the scope; it must be the value the elements'
// ShadowElement.TreeScope/ShadowScope methods return. nil or empty sheets
// remove the scope.
func (e *Engine) SetScopeSheets(key any, sheets []*Stylesheet) {
	if key == nil {
		return
	}
	if e.scopes == nil {
		e.scopes = map[any]*scopeEntry{}
	}
	old, had := e.scopes[key]
	if len(sheets) == 0 {
		if had {
			delete(e.scopes, key)
			e.scopeVer++
		}
		return
	}
	if had && sameSheets(old.sheets, sheets) {
		return
	}
	e.scopes[key] = &scopeEntry{sheets: append([]*Stylesheet(nil), sheets...)}
	e.scopeVer++
}

// ClearScopes removes all shadow tree scopes.
func (e *Engine) ClearScopes() {
	if len(e.scopes) > 0 {
		e.scopes = nil
		e.scopeVer++
	}
}

// ScopeKeys returns the keys of the registered shadow tree scopes.
func (e *Engine) ScopeKeys() []any {
	out := make([]any, 0, len(e.scopes))
	for k := range e.scopes {
		out = append(out, k)
	}
	return out
}

func sameSheets(a, b []*Stylesheet) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sheetsKey identifies a sheet list by the sheets' addresses (built only
// when a scope index is built; see scopeEntry).
func sheetsKey(sheets []*Stylesheet) string {
	b := make([]byte, 0, len(sheets)*13)
	for _, s := range sheets {
		b = strconv.AppendUint(b, uint64(uintptr(unsafe.Pointer(s))), 36)
		b = append(b, ',')
	}
	return string(b)
}

// scope returns the (lazily built) index of a shadow tree scope. Scopes with
// identical sheet lists share one index.
func (e *Engine) scope(key any) *indexSet {
	if key == nil {
		return e.docSet
	}
	ent := e.scopes[key]
	if ent == nil {
		return nil
	}
	if ent.set != nil && ent.gen == e.indexGen {
		return ent.set
	}
	sheets := ent.sheets
	k := sheetsKey(sheets)
	if sh := e.scopeSets[k]; sh != nil && sameSheets(sh.sheets, sheets) {
		ent.set, ent.gen = sh.set, e.indexGen
		return sh.set
	}
	if e.scopeSets == nil || len(e.scopeSets) > 4096 {
		e.scopeSets = map[string]*sharedIndex{}
	}
	set := newIndexSet()
	e.scopeSets[k] = &sharedIndex{sheets: sheets, set: set}
	ent.set, ent.gen = set, e.indexGen
	savedTargets, savedScoped := e.targets, e.scoped
	e.targets = []*indexSet{set}
	e.scoped = true
	order := 0
	anon := 0
	root := &layerNode{}
	imported := map[*Stylesheet]bool{}
	for _, s := range sheets {
		if s == nil || s.Disabled || !s.Media.Matches(&e.media) {
			continue
		}
		e.addRules(s.Rules, buildCtx{origin: OriginAuthor, layer: root, anon: &anon, imported: imported}, &order, 0)
	}
	n := 0
	root.assignRanks(&n)
	e.targets, e.scoped = savedTargets, savedScoped
	return set
}

// scopedPseudoRules reports whether a ::part() rule of the document or a
// rule of a shadow tree scope targets pseudo-element p. Layout asks once
// per box, so the answer is cached per pseudo-element until the scopes or
// the index change (walking every scope per box was O(boxes x shadow
// roots): reddit spent half its CPU here).
func (e *Engine) scopedPseudoRules(p PseudoElement) bool {
	if p < 0 || int(p) >= len(e.pseudoScoped) {
		return e.scanScopedPseudoRules(p)
	}
	if e.pseudoScopedVer != [2]uint64{e.scopeVer, e.rulesGen} {
		e.pseudoScoped = [len(e.pseudoScoped)]int8{}
		e.pseudoScopedVer = [2]uint64{e.scopeVer, e.rulesGen}
	}
	switch e.pseudoScoped[p] {
	case 1:
		return true
	case -1:
		return false
	}
	has := e.scanScopedPseudoRules(p)
	e.pseudoScoped[p] = -1
	if has {
		e.pseudoScoped[p] = 1
	}
	return has
}

func (e *Engine) scanScopedPseudoRules(p PseudoElement) bool {
	if e.docSet != nil {
		for _, ent := range e.docSet.parts {
			if ent.sel.PseudoElement == p {
				return true
			}
		}
	}
	for k := range e.scopes {
		if s := e.scope(k); s != nil && s.hasPseudo(p) {
			return true
		}
	}
	return false
}

// collect returns the rules matching el (or its pseudo-element), with their
// tree context ranks.
func (e *Engine) collect(el Element, pseudo PseudoElement) []matched {
	e.curPseudo = pseudo
	se, _ := el.(ShadowElement)
	var scopeKey any
	if se != nil {
		scopeKey = se.TreeScope()
	}
	ctx := &MatchContext{Quirks: e.quirks, Interrupt: e.Interrupt, hasMemo: &e.bloom.has, nthShared: &e.bloom.nth, onHas: e.OnHas, styled: el}
	// reuse Compute's result buffer (nil while a Compute up the stack
	// holds it: container-query callbacks re-enter)
	out := e.matchedBuf[:0]
	e.matchedBuf = nil
	if scopeKey == nil {
		out = e.collectSet(e.index[pseudo], el, ctx, 0, out)
	} else {
		out = e.collectSet(e.uaSet.byPseudo[pseudo], el, ctx, 0, out)
		if set := e.scope(scopeKey); set != nil {
			ctx.ScopeHost = norm(se.ScopeHost())
			out = e.collectSet(set.byPseudo[pseudo], el, ctx, 0, out)
		}
	}
	if se == nil || (len(e.scopes) == 0 && len(e.docSet.parts) == 0) {
		return out
	}
	// :host rules of el's own shadow tree
	if k := se.ShadowScope(); k != nil {
		if set := e.scope(k); set != nil && len(set.host) > 0 {
			hctx := ctx.sub(e.quirks, el)
			for _, ent := range set.host {
				if ent.sel.PseudoElement == pseudo && e.entryMatches(ent, el, hctx) {
					ent.fetchDecls()
					out = append(out, matched{ent: ent, ctx: hostRank})
				}
			}
			if ctx.join(hctx) {
				return out
			}
		}
	}
	// ::slotted() rules along the chain of assigned slots
	slot := norm(se.AssignedSlot())
	for rank := 1; slot != nil && rank < maxScopeChain; rank++ {
		sse, ok := slot.(ShadowElement)
		if !ok {
			break
		}
		if set := e.scope(sse.TreeScope()); set != nil && set != e.docSet && len(set.slotted) > 0 {
			sctx := ctx.sub(e.quirks, norm(sse.ScopeHost()))
			for _, ent := range set.slotted {
				if ent.sel.PseudoElement != pseudo {
					continue
				}
				pctx := sctx.sub(e.quirks, nil)
				ok := matchSubList(ent.sel.slotted(), el, pctx)
				sctx.join(pctx)
				if ok && e.entryMatches(ent, slot, sctx) {
					ent.fetchDecls()
					out = append(out, matched{ent: ent, ctx: rank})
				}
			}
			if ctx.join(sctx) {
				return out
			}
		}
		slot = norm(sse.AssignedSlot())
	}
	// ::part() rules of the enclosing scopes
	names := partNames(el)
	host := norm(se.ScopeHost())
	for rank := -1; host != nil && len(names) > 0 && rank > -maxScopeChain; rank-- {
		hse, ok := host.(ShadowElement)
		if !ok {
			break
		}
		if set := e.scope(hse.TreeScope()); set != nil && len(set.parts) > 0 {
			hctx := ctx.sub(e.quirks, norm(hse.ScopeHost()))
			for _, ent := range set.parts {
				if ent.sel.PseudoElement != pseudo || !containsAll(names, ent.sel.parts()) {
					continue
				}
				if !e.entryMatches(ent, host, hctx) || !matchPartSimples(ent.sel, el, hctx) {
					continue
				}
				ent.fetchDecls()
				out = append(out, matched{ent: ent, ctx: rank})
			}
			if ctx.join(hctx) {
				return out
			}
		}
		names = exportParts(host, names)
		host = norm(hse.ScopeHost())
	}
	return out
}

func matchPartSimples(sel *Selector, el Element, parent *MatchContext) bool {
	if len(sel.partSimples()) == 0 {
		return true
	}
	ctx := parent.sub(parent.Quirks, nil)
	defer parent.join(ctx)
	for i := range sel.partSimples() {
		if !matchSimple(&sel.partSimples()[i], el, ctx) {
			return false
		}
	}
	return true
}

func partNames(el Element) []string {
	v, ok := el.Attr("part")
	if !ok {
		return nil
	}
	return asciiFields(v)
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		found := false
		for _, h := range have {
			if h == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// exportParts maps the part names of an element inside host's shadow tree
// to the names exposed outside host by its exportparts attribute
// ("inner:outer, name" pairs).
func exportParts(host Element, names []string) []string {
	v, ok := host.Attr("exportparts")
	if !ok || v == "" {
		return nil
	}
	var out []string
	for _, item := range strings.Split(v, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		inner, outer := item, item
		if i := strings.IndexByte(item, ':'); i >= 0 {
			inner, outer = strings.TrimSpace(item[:i]), strings.TrimSpace(item[i+1:])
		}
		if inner == "" || outer == "" || strings.ContainsAny(inner, " \t\n") || strings.ContainsAny(outer, " \t\n") {
			continue
		}
		for _, n := range names {
			if n == inner {
				out = append(out, outer)
				break
			}
		}
		if len(out) > 256 {
			break
		}
	}
	return out
}

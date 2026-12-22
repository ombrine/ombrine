package css

import (
	"fmt"
	"strings"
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
	case sel.Parts != nil:
		s.parts = append(s.parts, ent)
	case sel.Slotted != nil:
		s.slotted = append(s.slotted, ent)
	case compoundHasHost(&sel.compounds[0], 0):
		s.host = append(s.host, ent)
	default:
		rs := s.byPseudo[sel.PseudoElement]
		if rs == nil {
			rs = newRuleSet()
			s.byPseudo[sel.PseudoElement] = rs
		}
		addToRuleSet(rs, ent, quirks)
	}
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
		e.scopes = map[any][]*Stylesheet{}
	}
	old, had := e.scopes[key]
	if len(sheets) == 0 {
		if had {
			delete(e.scopes, key)
			e.scopeVer++
		}
		return
	}
	if had && sameSheets(old, sheets) {
		return
	}
	e.scopes[key] = append([]*Stylesheet(nil), sheets...)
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

func sheetsKey(sheets []*Stylesheet) string {
	var b strings.Builder
	for _, s := range sheets {
		fmt.Fprintf(&b, "%p,", s)
	}
	return b.String()
}

// scope returns the (lazily built) index of a shadow tree scope. Scopes with
// identical sheet lists share one index.
func (e *Engine) scope(key any) *indexSet {
	if key == nil {
		return e.docSet
	}
	sheets, ok := e.scopes[key]
	if !ok {
		return nil
	}
	k := sheetsKey(sheets)
	if s := e.scopeSets[k]; s != nil {
		return s
	}
	if e.scopeSets == nil {
		e.scopeSets = map[string]*indexSet{}
	}
	if len(e.scopeSets) > 4096 {
		e.scopeSets = map[string]*indexSet{}
	}
	set := newIndexSet()
	e.scopeSets[k] = set
	savedTargets, savedScoped := e.targets, e.scoped
	e.targets = []*indexSet{set}
	e.scoped = true
	order := 0
	anon := 0
	root := &layerNode{}
	for _, s := range sheets {
		if s == nil || s.Disabled || !s.Media.Matches(&e.media) {
			continue
		}
		e.addRules(s.Rules, buildCtx{origin: OriginAuthor, layer: root, anon: &anon}, &order, 0)
	}
	n := 0
	root.assignRanks(&n)
	e.targets, e.scoped = savedTargets, savedScoped
	return set
}

func (e *Engine) scopedPseudoRules(p PseudoElement) bool {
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
	ctx := &MatchContext{Quirks: e.quirks, Interrupt: e.Interrupt}
	var out []matched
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
			hctx := &MatchContext{Quirks: e.quirks, ScopeHost: el}
			for _, ent := range set.host {
				if ent.sel.PseudoElement == pseudo && e.entryMatches(ent, el, hctx) {
					out = append(out, matched{ent: ent, ctx: hostRank})
				}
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
			sctx := &MatchContext{Quirks: e.quirks, ScopeHost: norm(sse.ScopeHost())}
			pctx := &MatchContext{Quirks: e.quirks}
			for _, ent := range set.slotted {
				if ent.sel.PseudoElement == pseudo && matchSubList(ent.sel.Slotted, el, pctx) && e.entryMatches(ent, slot, sctx) {
					out = append(out, matched{ent: ent, ctx: rank})
				}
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
			hctx := &MatchContext{Quirks: e.quirks, ScopeHost: norm(hse.ScopeHost())}
			for _, ent := range set.parts {
				if ent.sel.PseudoElement != pseudo || !containsAll(names, ent.sel.Parts) {
					continue
				}
				if !e.entryMatches(ent, host, hctx) || !matchPartSimples(ent.sel, el) {
					continue
				}
				out = append(out, matched{ent: ent, ctx: rank})
			}
		}
		names = exportParts(host, names)
		host = norm(hse.ScopeHost())
	}
	return out
}

func matchPartSimples(sel *Selector, el Element) bool {
	if len(sel.PartSimples) == 0 {
		return true
	}
	ctx := &MatchContext{}
	for i := range sel.PartSimples {
		if !matchSimple(&sel.PartSimples[i], el, ctx) {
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
	return strings.Fields(v)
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

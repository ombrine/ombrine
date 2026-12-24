package css

import (
	"math"
	"slices"
)

// Incremental rule index updates for CSSOM insertRule/deleteRule.
//
// CSS-in-JS libraries (styled-components, emotion) insert every rule of a
// page through insertRule, one call at a time, into a few sheets. Rebuilding
// the whole index (all sheets plus the UA sheet) after each batch costs
// O(all rules) per frame; UpdateRules instead adds the entries of inserted
// rules to the index and removes those of deleted rules.
//
// Cascade order: entries are numbered orderStride apart (and each author
// sheet starts after a gap), so a rule inserted between two rules gets
// order numbers strictly between those of its neighbours' entries without
// renumbering. When the gap is used up, or for rule kinds whose effect is
// not just their own entries (@import, @layer, @keyframes, @font-face,
// @property, @container, @scope, ...), UpdateRules reports false and the
// caller invalidates the index (full rebuild on the next match).

// orderStride is the step between the order numbers of consecutive rule
// entries in a full index build.
const orderStride = 1 << 10

// maxNeighbourScan bounds the rules looked at to find the order of an
// inserted rule's neighbours.
const maxNeighbourScan = 64

// UpdateRules applies to the rule index rules that were just inserted into
// or removed from the top-level rule list of sheet (a document author
// sheet; CSSOM insertRule/deleteRule, or a rule replaced by another). A
// rule present in sheet.Rules counts as inserted, one absent from the
// sheet as removed. It reports whether the index is up to date; false
// means nothing was done and the caller must Invalidate.
func (e *Engine) UpdateRules(sheet *Stylesheet, rules []Rule) bool {
	if e.dirty || e.index == nil {
		return true // the next match rebuilds the index anyway
	}
	if sheet == nil {
		return false
	}
	base, ok := e.sheetBase[sheet]
	if !ok || base < 0 || e.authorRoot == nil {
		return false
	}
	live := !sheet.Disabled && sheet.Media.Matches(&e.media)
	if live != e.sheetLive[sheet] {
		return false // the sheet itself was enabled/disabled or its media changed
	}
	if !live {
		return true // the sheet has no entries and gets none
	}
	// classify first (no change before every rule is known to be handled)
	type change struct {
		r   Rule
		pos int // top-level position (inserted), -1 removed
	}
	changes := make([]change, 0, len(rules))
	for _, r := range rules {
		if !incrementalKind(r, 0) {
			return false
		}
		pos := -1
		for i, x := range sheet.Rules {
			if x == r {
				pos = i
				break
			}
		}
		if pos < 0 && containsRule(sheet.Rules, r, 0) {
			return false // inside a group rule: not handled here
		}
		if pos >= 0 {
			if _, _, has := e.ruleOrders(r); has {
				return false // already indexed (changed in place)
			}
		}
		changes = append(changes, change{r, pos})
	}
	for _, c := range changes {
		if c.pos < 0 {
			e.removeRuleEntries(c.r, 0)
		}
	}
	for _, c := range changes {
		if c.pos < 0 {
			continue
		}
		if !e.insertRuleEntries(sheet, base, c.pos, c.r) {
			// earlier changes were applied: the caller rebuilds
			return false
		}
	}
	e.dropScopeIndexes(sheet)
	e.rulesGen++
	return true
}

// dropScopeIndexes drops the indexes of the shadow tree scopes that use
// sheet (a constructed sheet adopted by the document and by shadow roots):
// UpdateRules only updates the document's index, so they would keep the
// old rules. The next match in those scopes rebuilds them.
func (e *Engine) dropScopeIndexes(sheet *Stylesheet) {
	for _, ent := range e.scopes {
		if ent.set != nil && slices.Contains(ent.sheets, sheet) {
			ent.set = nil
		}
	}
	for k, sh := range e.scopeSets {
		if slices.Contains(sh.sheets, sheet) {
			delete(e.scopeSets, k)
		}
	}
}

// incrementalKind reports whether r only contributes style rule entries
// that UpdateRules can find and order (style rules, possibly nested, inside
// @media/@supports), or nothing at all.
func incrementalKind(r Rule, depth int) bool {
	if depth > 16 {
		return false
	}
	switch r := r.(type) {
	case *StyleRule:
		for _, c := range r.Rules {
			switch c.(type) {
			case *StyleRule, *NestedDeclarationsRule:
				if !incrementalKind(c, depth+1) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case *NestedDeclarationsRule:
		return true
	case *MediaRule:
		for _, c := range r.Rules {
			if !incrementalKind(c, depth+1) {
				return false
			}
		}
		return true
	case *SupportsRule:
		for _, c := range r.Rules {
			if !incrementalKind(c, depth+1) {
				return false
			}
		}
		return true
	case *NamespaceRule, *CounterStyleRule, *UnknownAtRule:
		return true
	}
	return false
}

// neutralKind reports whether r adds no entries and no other index data:
// its neighbours' order can be looked for past it.
func neutralKind(r Rule) bool {
	switch r.(type) {
	case *NamespaceRule, *CounterStyleRule, *UnknownAtRule, *KeyframesRule, *FontFaceRule, *PageRule, *PropertyRule, *LayerStatementRule:
		return true
	}
	return false
}

// containsRule reports whether r is nested somewhere in rules.
func containsRule(rules []Rule, r Rule, depth int) bool {
	if depth > maxRuleDepth*2 {
		return true // too deep to tell: treat as nested (full path)
	}
	for _, x := range rules {
		if x == r {
			return true
		}
		var sub []Rule
		switch x := x.(type) {
		case *StyleRule:
			sub = x.Rules
		case *MediaRule:
			sub = x.Rules
		case *SupportsRule:
			sub = x.Rules
		case *LayerBlockRule:
			sub = x.Rules
		case *ContainerRule:
			sub = x.Rules
		case *ScopeRule:
			sub = x.Rules
		case *StartingStyleRule:
			sub = x.Rules
		}
		if len(sub) > 0 && containsRule(sub, r, depth+1) {
			return true
		}
	}
	return false
}

// otherList returns the host/slotted/parts list of the document index
// set holding entries for sel, with a function storing an updated list
// back, or ok false for a selector of the rule sets (as indexSet.add
// places them).
func (e *Engine) otherList(sel *Selector) (list []*ruleEntry, store func([]*ruleEntry), ok bool) {
	s := e.docSet
	switch {
	case sel.parts() != nil:
		return s.parts, func(l []*ruleEntry) { s.parts = l }, true
	case sel.slotted() != nil:
		return s.slotted, func(l []*ruleEntry) { s.slotted = l }, true
	case compoundHasHost(&sel.compounds[0], 0):
		return s.host, func(l []*ruleEntry) { s.host = l }, true
	}
	return nil, nil, false
}

// eachSelEntry calls fn for the document index entries of selector sel
// (an entry in several buckets once per bucket).
func (e *Engine) eachSelEntry(sel *Selector, fn func(*ruleEntry)) {
	if list, _, ok := e.otherList(sel); ok {
		for _, ent := range list {
			if ent.sel == sel {
				fn(ent)
			}
		}
		return
	}
	rs := e.docSet.byPseudo[sel.PseudoElement]
	if rs == nil {
		return
	}
	var buf [4]bucketKey
	keys, _ := lookupKeys(sel, e.quirks, buf[:0])
	for _, k := range keys {
		for _, r := range rs.bucket(k) {
			if r.ent.sel == sel {
				fn(r.ent)
			}
		}
	}
}

// removeSelEntries drops the document index entries of selector sel.
func (e *Engine) removeSelEntries(sel *Selector) {
	if list, store, ok := e.otherList(sel); ok {
		kept := list[:0:0]
		for _, ent := range list {
			if ent.sel != sel {
				kept = append(kept, ent)
			}
		}
		if len(kept) != len(list) {
			store(kept) // a fresh slice: nothing else sees the old one change
		}
		return
	}
	rs := e.docSet.byPseudo[sel.PseudoElement]
	if rs == nil {
		return
	}
	var buf [4]bucketKey
	keys, alt := lookupKeys(sel, e.quirks, buf[:0])
	for i, k := range keys {
		list := rs.bucket(k)
		kept := list[:0:0]
		for _, r := range list {
			if r.ent.sel != sel {
				kept = append(kept, r)
			}
		}
		if removed := len(list) - len(kept); removed > 0 {
			rs.setBucket(k, kept) // a fresh slice (see above)
			if i == 0 || alt {
				// each entry is in every bucket of its keys once, or
				// (alt) in one of them
				rs.count -= removed
			}
		}
	}
}

// insertEntry adds ent to the document index set.
func (e *Engine) insertEntry(ent *ruleEntry) {
	if list, store, ok := e.otherList(ent.sel); ok {
		store(append(list, ent))
		return
	}
	s := e.docSet
	rs := s.byPseudo[ent.sel.PseudoElement]
	if rs == nil {
		rs = newRuleSet()
		s.byPseudo[ent.sel.PseudoElement] = rs
	}
	addToRuleSet(rs, ent, e.quirks)
}

// ruleOrders returns the smallest and largest order of the index entries
// of r (and of its nested rules); has is false when it has none.
func (e *Engine) ruleOrders(r Rule) (lo, hi int, has bool) {
	lo, hi = math.MaxInt, math.MinInt
	var walk func(r Rule, depth int)
	walk = func(r Rule, depth int) {
		if depth > 16 {
			return
		}
		var sels SelectorList
		var sub []Rule
		switch r := r.(type) {
		case *StyleRule:
			sels, sub = r.Selectors, r.Rules
		case *MediaRule:
			sub = r.Rules
		case *SupportsRule:
			sub = r.Rules
		}
		for _, sel := range sels {
			if sel == nil || len(sel.compounds) == 0 {
				continue
			}
			e.eachSelEntry(sel, func(ent *ruleEntry) {
				has = true
				lo, hi = min(lo, ent.order), max(hi, ent.order)
			})
		}
		for _, c := range sub {
			walk(c, depth+1)
		}
	}
	walk(r, 0)
	return lo, hi, has
}

// removeRuleEntries drops the index entries of r and its nested rules.
func (e *Engine) removeRuleEntries(r Rule, depth int) {
	if depth > 16 {
		return
	}
	var sels SelectorList
	var sub []Rule
	switch r := r.(type) {
	case *StyleRule:
		sels, sub = r.Selectors, r.Rules
	case *MediaRule:
		sub = r.Rules
	case *SupportsRule:
		sub = r.Rules
	}
	for _, sel := range sels {
		if sel == nil || len(sel.compounds) == 0 {
			continue
		}
		e.removeSelEntries(sel)
	}
	for _, c := range sub {
		e.removeRuleEntries(c, depth+1)
	}
}

// insertRuleEntries adds the entries of r, found at top-level position pos
// of sheet (whose entries follow order base), between the entries of its
// neighbours. It reports false, with nothing added, when the order gap
// between them is too small or the neighbours cannot be determined.
func (e *Engine) insertRuleEntries(sheet *Stylesheet, base, pos int, r Rule) bool {
	prev, next := base, math.MaxInt
	for i, n := pos-1, 0; i >= 0; i, n = i-1, n+1 {
		if n >= maxNeighbourScan {
			return false
		}
		x := sheet.Rules[i]
		if _, hi, has := e.ruleOrders(x); has {
			prev = hi
			break
		}
		if !incrementalKind(x, 0) && !neutralKind(x) {
			return false // its entries (if any) cannot be found
		}
	}
	found := false
	for i, n := pos+1, 0; i < len(sheet.Rules); i, n = i+1, n+1 {
		if n >= maxNeighbourScan {
			return false
		}
		x := sheet.Rules[i]
		if lo, _, has := e.ruleOrders(x); has {
			next, found = lo, true
			break
		}
		if !incrementalKind(x, 0) && !neutralKind(x) {
			return false
		}
	}
	if !found {
		// the first entry of a later author sheet
		after := false
		for _, s := range e.author {
			if s == sheet {
				after = true
				continue
			}
			if after {
				if b, ok := e.sheetBase[s]; ok && b > 0 {
					next = b
					break
				}
			}
		}
	}
	// build the entries into a scratch set, then renumber them into the gap
	tmp := newIndexSet()
	saved := e.targets
	e.targets = []*indexSet{tmp}
	order := 0
	anon := 0
	e.addRules([]Rule{r}, buildCtx{origin: OriginAuthor, layer: e.authorRoot, anon: &anon}, &order, 0)
	e.targets = saved
	k := order / orderStride // entries' distinct order numbers: 1..k
	if k == 0 {
		return true
	}
	step := orderStride
	if next != math.MaxInt {
		if gap := (next - prev) / (k + 1); gap < step {
			step = gap
		}
	}
	if step < 1 || prev > math.MaxInt-(k+1)*orderStride {
		return false
	}
	var all []*ruleEntry
	for _, rs := range tmp.byPseudo {
		rs.eachEntry(func(ent *ruleEntry) { all = append(all, ent) })
	}
	all = append(append(append(all, tmp.host...), tmp.slotted...), tmp.parts...)
	for _, ent := range all {
		ent.order = prev + ent.order/orderStride*step
		e.orderHi = max(e.orderHi, ent.order)
	}
	for _, ent := range all {
		e.insertEntry(ent)
	}
	return true
}

// sheetSnap is what an index build reads of an author sheet besides its
// rules: whether it is disabled and its media list (a new list, or one
// grown or shrunk in place, has another header).
type sheetSnap struct {
	disabled bool
	media    *MediaQuery
	nmedia   int
}

func snapOf(s *Stylesheet) sheetSnap {
	if s == nil {
		return sheetSnap{}
	}
	sn := sheetSnap{disabled: s.Disabled, nmedia: len(s.Media)}
	if len(s.Media) > 0 {
		sn.media = s.Media[0]
	}
	return sn
}

func snapSheets(sheets []*Stylesheet) []sheetSnap {
	out := make([]sheetSnap, len(sheets))
	for i, s := range sheets {
		out[i] = snapOf(s)
	}
	return out
}

// appendSheets brings the up-to-date index to the author sheets cur
// when they are the current ones (with the same disabled flags and media
// lists) followed by new sheets: the new sheets' rules are added as a
// rebuild would add them, after every entry so far (a page loading its
// style sheets one at a time, CSS-in-JS appending <style> elements, ...).
// It reports false, with nothing done, for any other change.
func (e *Engine) appendSheets(cur []*Stylesheet) bool {
	old := e.author
	if len(cur) < len(old) || len(e.authorSnap) != len(old) || e.authorRoot == nil {
		return false
	}
	for i, s := range old {
		if cur[i] != s || snapOf(s) != e.authorSnap[i] {
			return false
		}
	}
	if len(cur) == len(old) {
		e.author = cur
		return true // the same sheets
	}
	order := max(e.buildOrder, e.orderHi)
	anon := e.buildAnon
	e.targets = []*indexSet{e.docSet}
	for _, s := range cur[len(old):] {
		if s != nil {
			order += orderStride // a gap before each sheet (as in ensureIndex)
			if _, dup := e.sheetBase[s]; dup {
				e.sheetBase[s] = -1
			} else {
				e.sheetBase[s] = order
			}
		}
		if s == nil || s.Disabled || !s.Media.Matches(&e.media) {
			continue
		}
		e.sheetLive[s] = true
		e.addRules(s.Rules, buildCtx{origin: OriginAuthor, layer: e.authorRoot, anon: &anon, imported: e.buildImport}, &order, 0)
	}
	e.targets = nil
	n := 0
	e.authorRoot.assignRanks(&n) // new layers order after the existing ones
	e.author = cur
	e.authorSnap = append(e.authorSnap[:len(old):len(old)], snapSheets(cur[len(old):])...)
	e.buildOrder, e.buildAnon = order, anon
	e.orderHi = max(e.orderHi, order)
	e.rulesGen++
	e.bloom = bloomCache{}
	e.noteEnv() // @property rules may have been added (matchcache.go)
	return true
}

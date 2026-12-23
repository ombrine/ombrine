package css

import "math"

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
	e.rulesGen++
	return true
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
		if webkitScrollbarHiders(r) != nil {
			return false
		}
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

// bucketOf returns the index list holding entries for sel in the document
// index set (as indexSet.add/addToRuleSet place them) and a function that
// stores an updated list back. rs is the pseudo-element's rule set (nil for
// the host/slotted/parts lists or when absent and create is false).
func (e *Engine) bucketOf(sel *Selector, create bool) (list []*ruleEntry, rs *ruleSet, store func([]*ruleEntry)) {
	s := e.docSet
	switch {
	case sel.Parts != nil:
		return s.parts, nil, func(l []*ruleEntry) { s.parts = l }
	case sel.Slotted != nil:
		return s.slotted, nil, func(l []*ruleEntry) { s.slotted = l }
	case compoundHasHost(&sel.compounds[0], 0):
		return s.host, nil, func(l []*ruleEntry) { s.host = l }
	}
	rs = s.byPseudo[sel.PseudoElement]
	if rs == nil {
		if !create {
			return nil, nil, nil
		}
		rs = newRuleSet()
		s.byPseudo[sel.PseudoElement] = rs
	}
	var id, class, tag, attr string
	for _, x := range sel.compounds[0].simples {
		switch x.kind {
		case skID:
			id = x.name
		case skClass:
			if class == "" {
				class = x.name
			}
		case skType:
			tag = x.name
		case skAttr:
			if attr == "" && x.name != "" {
				attr = asciiLower(x.name)
			}
		}
	}
	var m map[string][]*ruleEntry
	var k string
	switch {
	case id != "":
		m, k = rs.byID, id
		if e.quirks {
			k = asciiLower(k)
		}
	case class != "":
		m, k = rs.byClass, class
		if e.quirks {
			k = asciiLower(k)
		}
	case tag != "":
		m, k = rs.byTag, tag
	case attr != "":
		m, k = rs.byAttr, attr
	default:
		return rs.universal, rs, func(l []*ruleEntry) { rs.universal = l }
	}
	return m[k], rs, func(l []*ruleEntry) {
		if len(l) == 0 {
			delete(m, k)
		} else {
			m[k] = l
		}
	}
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
			list, _, _ := e.bucketOf(sel, false)
			for _, ent := range list {
				if ent.sel == sel {
					has = true
					lo, hi = min(lo, ent.order), max(hi, ent.order)
				}
			}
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
		list, rs, store := e.bucketOf(sel, false)
		if store == nil {
			continue
		}
		kept := list[:0:0]
		removed := 0
		for _, ent := range list {
			if ent.sel == sel {
				removed++
				continue
			}
			kept = append(kept, ent)
		}
		if removed == 0 {
			continue
		}
		store(kept) // a fresh slice: nothing else sees the old one change

		if rs != nil {
			rs.count -= removed
		}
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
		for _, l := range rs.byID {
			all = append(all, l...)
		}
		for _, l := range rs.byClass {
			all = append(all, l...)
		}
		for _, l := range rs.byTag {
			all = append(all, l...)
		}
		for _, l := range rs.byAttr {
			all = append(all, l...)
		}
		all = append(all, rs.universal...)
	}
	all = append(append(append(all, tmp.host...), tmp.slotted...), tmp.parts...)
	for _, ent := range all {
		ent.order = prev + ent.order/orderStride*step
	}
	for _, ent := range all {
		list, rs, store := e.bucketOf(ent.sel, true)
		store(append(list, ent))
		if rs != nil {
			rs.count++
		}
	}
	return true
}

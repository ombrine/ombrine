package style

import (
	"browser/css"
	"browser/dom"
)

// Rule-level invalidation for style sheet changes.
//
// A rule inserted into or removed from a sheet in effect (CSSOM
// insertRule/deleteRule, a rule replaced through selectorText or its
// style declaration), or a whole sheet added or removed (<style>
// inserted, removed or its text changed, a <link> sheet loaded or
// dropped, adoptedStyleSheets), can only change the matched rules of the
// elements its selectors can match: css.RuleSubjectsOf describes those
// (the features of each selector's subject compound, or of the compound
// left of a featureless subject; for @keyframes, the elements animated
// with them). Instead of dropping every cached style, those cached
// elements are restyled at the next sync through the usual restyle path
// (flushRestyle): unchanged styles keep their pointers, and changes are
// reported to the owner as paint-only or layout changes (Settle).
//
// The rules' selector features are added to the invalidation sets of the
// sheet (conservatively: removed rules keep theirs until the sheet is
// scanned again), so later class/attribute/state changes see them.
// Rule kinds whose effect is not limited to their subjects (@import,
// named layers, @property, ...; see css.RuleSubjectsOf) take
// the full path, as do changes while the cache is not tracked
// incrementally.

// ruleInval is a pending restyle of the cached elements that are subjects
// of changed rules (one entry per value of Pseudo: the elements' pseudo-
// element styles are dropped only for rules with pseudo-elements).
type ruleInval struct {
	subj css.RuleSubjects
}

// sheetDiffState records the sheet sets of the last collection, so the
// next one can tell which sheets were added or removed.
type sheetDiffState struct {
	valid   bool
	quirks  bool
	doc     []*css.Stylesheet
	scopes  map[any][]*css.Stylesheet
	changed []*css.Stylesheet // sheets whose media changed in place since the last collection
	tooMany bool              // changed overflowed
}

// tracking reports whether the cache follows the document incrementally
// right now (every change since the last full flush was accounted for).
func (r *Resolver) tracking() bool {
	return r.incr && r.clean && r.sheetsVersion != 0 && r.Doc.UnrecordedVersion() == r.unrec &&
		!r.feat.full && !r.fs.full && !r.postPass()
}

// NoteRulesChanged must be called right after rules were inserted into or
// removed from sheet's rule list (or a rule list of one of its group
// rules) through the CSSOM, with the inserted and removed rules. It
// reports whether the change was taken incrementally; it then bumps
// Doc.Version itself (accounted for, so the cache stays tracked). When it
// returns false nothing was done: the caller invalidates the usual way
// (Doc.BumpVersion and Invalidate).
func (r *Resolver) NoteRulesChanged(sheet *css.Stylesheet, rules []css.Rule) bool {
	if sheet == nil || !r.tracking() {
		return false
	}
	e := r.featCache[sheet]
	if e == nil {
		return false // not a sheet in effect (or an imported one): full path
	}
	subj, ok := css.RuleSubjectsOf(rules)
	if !ok {
		return false
	}
	// keep the invalidation sets complete for later changes
	tmp := &css.Stylesheet{Rules: rules}
	var sf selFeatures
	sf.scanSheet(tmp)
	if sf.full {
		return false
	}
	e.feat.or(sf)
	r.feat.or(sf)
	if r.noteRuleEdit(e, sheet, rules) {
		e.rf.AddSheet(tmp)
	}
	r.fs.refresh()
	// the flattened rule list goes stale: the next collection rescans the
	// sheet (re-flattening it here made N inserts into one sheet O(N^2))
	e.rules = nil
	if !r.Engine.UpdateRules(sheet, rules) {
		r.Engine.Invalidate() // the rule index is rebuilt on the next match
	}
	r.Doc.BumpVersion()
	r.unrec = r.Doc.UnrecordedVersion() // accounted for by the pending restyle
	r.addRuleInval(&subj)
	return true
}

// Edits noted incrementally keep the features of removed rules in the
// sheet's feature set, and with them the rule objects (the set records
// the throwaway sheet of each edit): insertRule/deleteRule churn held
// every removed rule for the life of the sheet. Once the weight of the
// noted rules outgrows the sheet's own (plus ruleEditSlack), the set is
// rebuilt from the sheet as it is, which drops them; each rebuild costs
// at most the weight noted since the last one.
var ruleEditSlack = 4096 // (a variable for tests)

// noteRuleEdit accounts for an incremental edit of sheet (e its features)
// with rules. It reports whether the caller must add the rules'
// features to e.rf; false when it rebuilt e.rf from the sheet instead
// (the rules already in it are included, the removed ones gone).
func (r *Resolver) noteRuleEdit(e *sheetFeat, sheet *css.Stylesheet, rules []css.Rule) bool {
	if e.weight == 0 {
		e.weight = 1 + ruleWeight(sheet.Rules, 0, map[*css.Stylesheet]bool{})
	}
	e.edits += 1 + ruleWeight(rules, 0, map[*css.Stylesheet]bool{})
	if e.edits <= ruleEditSlack+2*e.weight {
		return true
	}
	rf := css.NewRuleFeatureSet()
	rf.AddSheet(sheet)
	*e.rf = *rf // the same set stays in r.fs
	var sf selFeatures
	sf.scanSheet(sheet)
	e.feat = sf
	r.feat.or(sf)
	e.edits, e.weight = 0, 1+ruleWeight(sheet.Rules, 0, map[*css.Stylesheet]bool{})
	return false
}

// ruleWeight approximates the memory of rules: rule objects, selectors
// and declarations, nested and imported ones included (bounded depth;
// an imported sheet counts once).
func ruleWeight(rules []css.Rule, depth int, seen map[*css.Stylesheet]bool) int {
	if depth > maxScanDepth {
		return 0
	}
	n := 0
	for _, r := range rules {
		n++
		var sub []css.Rule
		switch r := r.(type) {
		case *css.StyleRule:
			n += len(r.Selectors) + r.NumDeclarations()
			sub = r.Rules
		case *css.MediaRule:
			sub = r.Rules
		case *css.SupportsRule:
			sub = r.Rules
		case *css.LayerBlockRule:
			sub = r.Rules
		case *css.ContainerRule:
			sub = r.Rules
		case *css.ScopeRule:
			sub = r.Rules
		case *css.StartingStyleRule:
			sub = r.Rules
		case *css.ImportRule:
			if r.Sheet != nil && !seen[r.Sheet] {
				seen[r.Sheet] = true
				sub = r.Sheet.Rules
			}
		}
		if len(sub) > 0 {
			n += ruleWeight(sub, depth+1, seen)
		}
	}
	return n
}

func (r *Resolver) addRuleInval(subj *css.RuleSubjects) {
	if subj.Empty() {
		return
	}
	for i := range r.ruleInval {
		if r.ruleInval[i].subj.Pseudo == subj.Pseudo {
			r.ruleInval[i].subj.Merge(subj)
			return
		}
	}
	r.ruleInval = append(r.ruleInval, ruleInval{subj: *subj})
}

// refresh recomputes the aggregated flags after a set in all changed.
func (fs *featSets) refresh() {
	all := fs.all
	*fs = featSets{}
	for _, f := range all {
		fs.add(f)
	}
}

// applyRuleInval marks the cached elements selected by the pending rule
// invalidations for restyling.
func (r *Resolver) applyRuleInval() {
	pend := r.ruleInval
	r.ruleInval = nil
	if len(pend) == 0 || len(r.cache) == 0 {
		return
	}
	var under map[*dom.Node]uint8 // bit i: an ancestor has a feature of pend[i].subj.Desc
	for i := range pend {
		if !pend[i].subj.Desc.Empty() {
			under = map[*dom.Node]uint8{}
		}
	}
	poll := dom.NewPoller(r.Doc)
	r.Doc.WalkShadowIncluding(func(x *dom.Node) bool {
		if x.Type != dom.ElementNode {
			return x.Type == dom.DocumentNode || x.Type == dom.DocumentFragmentNode
		}
		cs, ok := r.cache[x]
		if !ok {
			return false // no cached descendants (invariant)
		}
		if poll.TickN(16) {
			// abandoned: drop the subtree instead of filtering it
			r.dropSubtree(x)
			return false
		}
		p := x.Parent
		if p != nil && p.Type != dom.ElementNode {
			p = nil
		}
		mark, pseudo := false, false
		var bits uint8
		for i := range pend {
			s := &pend[i].subj
			hit := r.matchesFilter(x, &s.Subj) ||
				p != nil && !s.Child.Empty() && r.matchesFilter(p, &s.Child)
			if under != nil && p != nil && !s.Desc.Empty() {
				if under[p]&(1<<i) != 0 || r.matchesFilter(p, &s.Desc) {
					bits |= 1 << i
					hit = true
				}
			}
			if hit {
				mark = true
				pseudo = pseudo || s.Pseudo
			}
			if len(s.Keyframes) > 0 {
				if animates(cs, s.Keyframes) {
					mark = true
				}
				if ps := r.pseudo[x]; ps != nil {
					for _, pcs := range ps {
						if pcs != nil && animates(pcs, s.Keyframes) {
							mark, pseudo = true, true
							break
						}
					}
				}
			}
		}
		if bits != 0 {
			under[x] = bits
		}
		if mark {
			r.markRestyle(x, pseudo)
		}
		return r.clean
	})
}

// animates reports whether cs names one of the @keyframes in names.
func animates(cs *css.ComputedStyle, names []string) bool {
	for _, a := range cs.AnimationName {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}

// recordChangedSheet notes a sheet whose media changed in place (its
// rules apply or stop applying as a whole).
func (r *Resolver) recordChangedSheet(s *css.Stylesheet) {
	r.Engine.Invalidate() // the rule index read the old media
	d := &r.sheetDiff
	if len(d.changed) >= 64 {
		d.tooMany = true
		return
	}
	d.changed = append(d.changed, s)
}

// collectIncremental re-collects the style sheets after a sheet change
// and, when only whole sheets were added or removed (or changed media),
// queues the restyle of their rules' subjects instead of dropping every
// cached style. It reports whether that worked; either way the sheets
// are collected (r.sheetsVersion is set to the current version).
func (r *Resolver) collectIncremental() bool {
	old := r.sheetDiff
	r.sheetDiff = sheetDiffState{}
	r.collectSheets()
	r.sheetsVersion, r.sheetsDirty = r.Doc.Version, false
	cur := &r.sheetDiff
	pending := append(old.changed, cur.changed...)
	tooMany := old.tooMany || cur.tooMany
	cur.changed, cur.tooMany = nil, false
	if !old.valid || !cur.valid || tooMany || old.quirks != cur.quirks || r.postPass() {
		return false
	}
	changed, ok := diffSheets(old.doc, cur.doc, pending)
	if !ok {
		return false
	}
	for k, l := range cur.scopes {
		if changed, ok = diffSheets(old.scopes[k], l, changed); !ok {
			return false
		}
	}
	for k, l := range old.scopes {
		if _, live := cur.scopes[k]; !live {
			if changed, ok = diffSheets(l, nil, changed); !ok {
				return false
			}
		}
	}
	seen := map[*css.Stylesheet]bool{}
	for _, s := range changed {
		if s == nil || seen[s] {
			continue
		}
		seen[s] = true
		subj, ok := css.RuleSubjectsOf(s.Rules)
		if !ok {
			return false
		}
		r.addRuleInval(&subj)
	}
	return true
}

// diffSheets appends to changed the sheets present in only one of old and
// cur. ok is false when the sheets in both changed their relative order.
func diffSheets(old, cur, changed []*css.Stylesheet) ([]*css.Stylesheet, bool) {
	if len(old) == len(cur) {
		same := true
		for i := range old {
			if old[i] != cur[i] {
				same = false
				break
			}
		}
		if same {
			return changed, true
		}
	}
	inOld := make(map[*css.Stylesheet]bool, len(old))
	for _, s := range old {
		inOld[s] = true
	}
	inCur := make(map[*css.Stylesheet]bool, len(cur))
	for _, s := range cur {
		inCur[s] = true
	}
	var a, b []*css.Stylesheet
	for _, s := range old {
		if inCur[s] {
			a = append(a, s)
		} else {
			changed = append(changed, s)
		}
	}
	for _, s := range cur {
		if inOld[s] {
			b = append(b, s)
		} else {
			changed = append(changed, s)
		}
	}
	if len(a) != len(b) {
		return nil, false
	}
	for i := range a {
		if a[i] != b[i] {
			return nil, false
		}
	}
	return changed, true
}

// SheetInEffect reports whether s is one of the sheets (document or
// shadow tree, not imported ones) collected for the document at the last
// sync.
func (r *Resolver) SheetInEffect(s *css.Stylesheet) bool {
	_, ok := r.featCache[s]
	return ok
}

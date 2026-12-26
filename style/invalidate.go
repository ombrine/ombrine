package style

import (
	"slices"
	"sort"
	"strings"
	"sync"

	"browser/css"
	"browser/dom"
)

// Incremental style invalidation.
//
// Without it every Doc.Version change drops every cached style (and
// re-collects the style sheets), so appending one node to a large
// document restyles all of it. When the owner of the resolver feeds it
// the document's mutation records (NoteMutation, called synchronously
// from a dom.Document observer) and element state changes (NoteState,
// from a state observer), each change drops or restyles only the styles
// it can affect:
//
//   - inserted and removed subtrees;
//   - class, id and attribute changes and :hover/:focus/:active/... state
//     changes go through the invalidation sets of the sheets in effect
//     (css.RuleFeatureSet, after Blink): the element itself, those of
//     its descendants and following siblings that have the subject
//     features of the selectors involved, or whole subtrees;
//   - :has(): a change of a feature that occurs in a :has() argument (or
//     the insertion/removal of an element carrying one) restyles the
//     possible anchors among the ancestors and, for sibling arguments,
//     preceding siblings;
//   - attributes behind element states (form state, links, lang/dir) and
//     table attributes drop the element's subtree (and following
//     siblings with sibling combinators);
//   - siblings, depending on the structural selectors in use: the
//     following siblings for sibling combinators and :first-child/
//     :nth-child/:*-of-type, the preceding ones for :nth-last-*, the
//     previous element sibling for :last-child/:only-child when the
//     change is at the end (appending, as the HTML parser does,
//     invalidates only that one sibling);
//   - the parent when its :empty state flips.
//
// Restyled elements (markRestyle) keep their cached style until the next
// sync, which recomputes them parents first (flushRestyle): an unchanged
// style keeps its pointer and its descendants; a change that children
// can inherit drops the subtree; other changes are reported to the owner
// as paint-only or layout changes (Settle, PaintChanges), so a :hover
// that changes only colors needs no relayout.
//
// Anything that cannot be scoped falls back to the old full flush: a
// change no record describes (dom.Document.UnrecordedVersion moved: form
// values, slot assignment, CSSOM edits), changes of <style>/<link>/
// <base>/<meta> elements (the sheets are re-collected; each sheet's
// feature sets are cached and reused while its rule objects are
// unchanged), ::slotted()
// selectors around the changed feature, :nth-child(An+B of S), form
// owner, radio group and control type changes when sheets use form-state
// pseudo-classes (other form state changes are targeted: formstate.go),
// and subtrees containing <slot> elements (assigned nodes inherit from
// the slot).
//
// Invariant: a cached element style implies cached styles for its
// flat-tree ancestors (style() computes chains top-down), so a subtree
// walk can stop at the first uncached element.

// selFeatures records which invalidation-relevant selector features the
// style sheets in effect use (conservatively: a substring scan of the
// selector text).
type selFeatures struct {
	full    bool // the scan gave up (too deep, too many rules): full invalidation
	empty   bool // :empty, :blank
	first   bool // counting from the start: :first-child, :nth-child, :*-of-type, :only-*
	last    bool // :last-child, :only-child, :last-of-type, :only-of-type
	ofType  bool // :last-of-type, :only-of-type
	nthLast bool // :nth-last-child, :nth-last-of-type
	sibling bool // + and ~ combinators (also matches inside :nth-child(2n+1) etc.)
	nthOf   bool // :nth-child(An+B of S)
	forms   bool // form state that depends on other elements (:valid, :default, ...)
	// formsCross: the form pseudo-classes whose match on an element moves
	// when another control is inserted or removed (form and fieldset
	// validity, default buttons, radio groups); checked: :checked (an
	// option's selectedness depends on the other options of its select)
	formsCross bool
	checked    bool
	// nth: what the S lists of :nth-child(An+B of S) test (nthOf is set
	// whenever nth.Any is; nth.All when the text scan saw an nth-of the
	// selector walk did not summarize)
	nth css.NthOfDeps
}

func (f *selFeatures) or(o selFeatures) {
	f.full = f.full || o.full
	f.empty = f.empty || o.empty
	f.first = f.first || o.first
	f.last = f.last || o.last
	f.ofType = f.ofType || o.ofType
	f.nthLast = f.nthLast || o.nthLast
	f.sibling = f.sibling || o.sibling
	f.nthOf = f.nthOf || o.nthOf
	f.forms = f.forms || o.forms
	f.formsCross = f.formsCross || o.formsCross
	f.checked = f.checked || o.checked
	f.nth = f.nth.Merge(o.nth)
}

func (f *selFeatures) scanSelector(sel string) {
	if sel == "" {
		return
	}
	if strings.IndexByte(sel, ':') < 0 && strings.IndexByte(sel, '+') < 0 && strings.IndexByte(sel, '~') < 0 {
		return
	}
	for i := 0; i < len(sel); i++ {
		if c := sel[i]; c >= 'A' && c <= 'Z' {
			sel = strings.ToLower(sel)
			break
		}
	}
	if strings.IndexByte(sel, '+') >= 0 || strings.IndexByte(sel, '~') >= 0 {
		f.sibling = true
	}
	if strings.IndexByte(sel, ':') < 0 {
		return
	}
	if strings.Contains(sel, ":empty") || strings.Contains(sel, ":blank") {
		f.empty = true
	}
	if strings.Contains(sel, ":first-") || strings.Contains(sel, ":nth-child") || strings.Contains(sel, ":nth-of-type") || strings.Contains(sel, ":only-") {
		f.first = true
	}
	if strings.Contains(sel, ":last-") || strings.Contains(sel, ":only-") {
		f.last = true
	}
	if strings.Contains(sel, ":last-of-type") || strings.Contains(sel, ":only-of-type") {
		f.ofType = true
	}
	if strings.Contains(sel, ":nth-last-") {
		f.nthLast = true
	}
	if strings.Contains(sel, ":nth-") && strings.Contains(sel, " of ") {
		f.nthOf = true
	}
	for _, p := range [...]string{":valid", ":invalid", ":default", ":indeterminate", ":user-", ":in-range", ":out-of-range", ":required", ":optional", ":checked", ":placeholder-shown", ":autofill"} {
		if strings.Contains(sel, p) {
			f.forms = true
			break
		}
	}
	for _, p := range [...]string{":valid", ":invalid", ":default", ":indeterminate"} {
		if strings.Contains(sel, p) {
			f.formsCross = true
			break
		}
	}
	if strings.Contains(sel, ":checked") {
		f.checked = true
	}
}

const (
	maxScanDepth = 64
	// maxScanRules bounds the rules one feature scan visits; past it the
	// scan gives up (full invalidation), as for too deep nesting.
	maxScanRules = 1 << 20
)

// featScan is the state of one feature scan: the sheets already visited
// (an @import graph may share sheets or contain cycles; without the set
// a chain of sheets importing the next one twice is walked 2^depth times)
// and the remaining rule budget.
type featScan struct {
	f      *selFeatures
	seen   map[*css.Stylesheet]bool
	budget int
}

func (sc *featScan) sheet(s *css.Stylesheet, depth int) {
	if s == nil {
		return
	}
	if sc.seen == nil {
		sc.seen = map[*css.Stylesheet]bool{}
	}
	if sc.seen[s] {
		return
	}
	sc.seen[s] = true
	sc.rules(s.Rules, depth)
}

func (sc *featScan) rules(rules []css.Rule, depth int) {
	f := sc.f
	if depth > maxScanDepth {
		f.full = true // give up: full invalidation
		return
	}
	for _, r := range rules {
		if sc.budget--; sc.budget < 0 {
			f.full = true
			return
		}
		switch r := r.(type) {
		case *css.StyleRule:
			f.scanSelector(r.SelectorText)
			if f.nth.AddSelectors(r.Selectors) {
				f.nthOf = true
				if len(r.Rules) > 0 {
					f.nth.Desc = true // nested rules: & stands for these selectors
				}
			} else if textNthOf(r.SelectorText) {
				f.nth.Any, f.nth.All = true, true
			}
			if len(r.Rules) > 0 {
				sc.rules(r.Rules, depth+1)
			}
		case *css.MediaRule:
			sc.rules(r.Rules, depth+1)
		case *css.SupportsRule:
			sc.rules(r.Rules, depth+1)
		case *css.LayerBlockRule:
			sc.rules(r.Rules, depth+1)
		case *css.ContainerRule:
			sc.rules(r.Rules, depth+1)
		case *css.ScopeRule:
			f.scanSelector(r.RootText)
			f.scanSelector(r.LimitText)
			root, limit := f.nth.AddSelectors(r.Root), f.nth.AddSelectors(r.Limit)
			if root || limit {
				f.nthOf = true
				f.nth.Desc = true // the scoped elements depend on the root/limit match
			} else if textNthOf(r.RootText) || textNthOf(r.LimitText) {
				f.nth.Any, f.nth.All = true, true
			}
			sc.rules(r.Rules, depth+1)
		case *css.StartingStyleRule:
			sc.rules(r.Rules, depth+1)
		case *css.ImportRule:
			sc.sheet(r.Sheet, depth+1)
		}
	}
}

// textNthOf is scanSelector's (conservative) text test for nth-of.
func textNthOf(sel string) bool {
	return strings.Contains(sel, ":nth-") && strings.Contains(strings.ToLower(sel), " of ")
}

func (f *selFeatures) scanSheet(s *css.Stylesheet) {
	if s != nil {
		sc := &featScan{f: f, budget: maxScanRules}
		sc.sheet(s, 0)
	}
}

var (
	uaFeatOnce sync.Once
	uaFeat     selFeatures
	uaRF       *css.RuleFeatureSet
)

// uaFeatures are the features of the UA sheets (fixed).
func uaFeatures() (selFeatures, *css.RuleFeatureSet) {
	uaFeatOnce.Do(func() {
		uaFeat.scanSheet(css.DefaultUAStylesheet())
		uaFeat.scanSheet(css.QuirksUAStylesheet())
		uaRF = css.NewRuleFeatureSet()
		uaRF.AddSheet(css.DefaultUAStylesheet())
		uaRF.AddSheet(css.QuirksUAStylesheet())
	})
	return uaFeat, uaRF
}

// sheetFeat caches the features of one style sheet (with its imports),
// so a re-collection after a <style> insertion only scans the new sheets.
// CSSOM edits and import loads change a sheet in place, always by
// inserting, removing or replacing rule objects (or setting
// ImportRule.Sheet): rules, the sheet's rule objects in tree order, tells
// whether the cached features are still those of the sheet.
type sheetFeat struct {
	feat  selFeatures
	rf    *css.RuleFeatureSet
	rules []css.Rule // nil: too large to check, never reused
	// rule edits noted incrementally since rf was built and the weight
	// of the sheet then (rulechange.go noteRuleEdit; 0: not measured yet)
	edits, weight int
}

// maxFlatRules bounds the rule objects recorded per cached sheet.
const maxFlatRules = 1 << 18

// flattenRules appends the rule objects of rules (nested and imported
// ones included) to out; ok is false past the bounds.
func flattenRules(rules []css.Rule, out []css.Rule, depth int, seen map[*css.Stylesheet]bool) ([]css.Rule, bool) {
	if depth > maxScanDepth {
		return out, false
	}
	for _, r := range rules {
		if len(out) >= maxFlatRules {
			return out, false
		}
		out = append(out, r)
		var sub []css.Rule
		switch r := r.(type) {
		case *css.StyleRule:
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
			} else {
				out = append(out, nil) // marks a missing or repeated import
			}
		}
		if len(sub) > 0 {
			var ok bool
			if out, ok = flattenRules(sub, out, depth+1, seen); !ok {
				return out, false
			}
		}
	}
	return out, true
}

// sameRules reports whether the sheet still has exactly the rule objects
// recorded in e.
func (e *sheetFeat) sameRules(s *css.Stylesheet) bool {
	if e.rules == nil {
		return false
	}
	cur, ok := flattenRules(s.Rules, make([]css.Rule, 0, len(e.rules)), 0, map[*css.Stylesheet]bool{})
	if !ok || len(cur) != len(e.rules) {
		return false
	}
	for i := range cur {
		if cur[i] != e.rules[i] {
			return false
		}
	}
	return true
}

// featSets is the list of feature sets in effect (UA first, then one per
// sheet) with their aggregated :has() flags.
type featSets struct {
	all    []*css.RuleFeatureSet
	has    []*css.RuleFeatureSet // the ones using :has()
	full   bool
	anyMut bool // some :has() can flip on any mutation
	// insertion conditions (css.HasRule.Ins): insAny, some :has() can
	// flip on any inserted or removed subtree; insStates, the states
	// that make an inserted element matter
	insAny    bool
	insStates []css.ElementState
	// the :has() groups: merged, sheets that could not keep groups
	// (their merged sets apply to every change); rules, every group;
	// for insertions and removals, insAlways (any can flip them),
	// insState (state conditions) and insFeat (feature conditions
	// only)
	merged                       []*css.RuleFeatureSet
	rules                        []*css.HasRule
	insAlways, insState, insFeat []*css.HasRule
	// insIdx indexes insFeat by the features of their Ins filters
	insIdx map[featKey][]*css.HasRule
	// ruleBits holds the hasMark bits of the groups (hasGroupBits),
	// hasBits those of the :has() argument lists (css.HasRule.Sels)
	ruleBits map[*css.HasRule][2]uint64
	hasBits  map[*css.Selector][2]uint64
	scratch  []anchorSet // hasAnchors
}

// featKey is a feature (css.FeatureTag... and name) of insIdx.
type featKey struct {
	kind int
	name string
}

func (r *Resolver) beginFeatures() {
	ua, uaSet := uaFeatures()
	r.feat = ua
	r.fs = featSets{}
	r.fs.add(uaSet)
	old := r.featCache
	r.featCache = make(map[*css.Stylesheet]*sheetFeat, len(old))
	r.oldFeat = old
}

func (r *Resolver) endFeatures() { r.oldFeat = nil }

// addSheetFeatures adds the features of s (once per collection).
func (r *Resolver) addSheetFeatures(s *css.Stylesheet) {
	if s == nil {
		return
	}
	if _, done := r.featCache[s]; done {
		return // shared by several trees
	}
	e := r.oldFeat[s]
	if e == nil || !e.sameRules(s) {
		e = &sheetFeat{rf: css.NewRuleFeatureSet()}
		if flat, ok := flattenRules(s.Rules, nil, 0, map[*css.Stylesheet]bool{}); ok {
			e.rules = flat
		}
		e.feat.scanSheet(s)
		e.rf.AddSheet(s)
	}
	r.featCache[s] = e
	r.feat.or(e.feat)
	r.fs.add(e.rf)
}

func (fs *featSets) add(f *css.RuleFeatureSet) {
	fs.all = append(fs.all, f)
	fs.full = fs.full || f.Full()
	if f.UsesHas() {
		fs.has = append(fs.has, f)
		fs.anyMut = fs.anyMut || f.HasAnyMutation()
		fs.insAny = fs.insAny || f.HasInsertAny()
		for st := range f.HasInsertStates() {
			if !slices.Contains(fs.insStates, st) {
				fs.insStates = append(fs.insStates, st)
			}
		}
		rules, ok := f.HasRules()
		if !ok {
			fs.merged = append(fs.merged, f)
		}
		for _, h := range rules {
			fs.rules = append(fs.rules, h)
			if fs.hasBits == nil {
				fs.ruleBits = map[*css.HasRule][2]uint64{}
				fs.hasBits = map[*css.Selector][2]uint64{}
			}
			b := hasGroupBits(h)
			if b != ([2]uint64{}) {
				fs.ruleBits[h] = b
			}
			for _, s := range h.Sels {
				// (zero bits: known, nothing beyond the anchor)
				x := fs.hasBits[s]
				fs.hasBits[s] = [2]uint64{x[0] | b[0], x[1] | b[1]}
			}
			switch {
			case h.InsAny || h.AnyMut:
				fs.insAlways = append(fs.insAlways, h)
			case len(h.InsStates) > 0:
				fs.insState = append(fs.insState, h)
			case !h.Ins.Empty():
				fs.insFeat = append(fs.insFeat, h)
				if fs.insIdx == nil {
					fs.insIdx = map[featKey][]*css.HasRule{}
				}
				h.Ins.Each(func(kind int, name string) {
					k := featKey{kind, name}
					fs.insIdx[k] = append(fs.insIdx[k], h)
				})
			}
		}
	}
}

func (fs *featSets) usesHas() bool { return len(fs.has) > 0 }

// hasArgClass and friends report whether a feature occurs in a :has()
// argument of some sheet.
func (fs *featSets) hasArg(match func(*css.FeatureFilter) bool) bool {
	for _, f := range fs.has {
		if match(f.HasArgFeatures()) {
			return true
		}
	}
	return false
}

func (fs *featSets) hasArgState(s css.ElementState) bool {
	for _, f := range fs.has {
		if f.HasArgState(s) {
			return true
		}
	}
	return false
}

// NoteMutation must be called with every mutation record of the
// resolver's document, synchronously, right after the mutation (from a
// dom.Document observer). It enables incremental invalidation (see the
// comment at the top of invalidate.go); resolvers that never get records
// drop all cached styles on every Doc.Version change.
func (r *Resolver) NoteMutation(rec dom.MutationRecord) {
	if !r.incr {
		r.noteAllChanged() // nothing was recorded before
	}
	r.incr = true
	if rec.Target != nil {
		r.noteChanged(rec.Target) // changes.go
	}
	r.layoutChanged()
	if !r.clean {
		return
	}
	if r.Doc.UnrecordedVersion() != r.unrec || r.feat.full || r.fs.full {
		r.clean = false // unexplained changes in between: full flush
		return
	}
	switch rec.Type {
	case dom.MutationChildList:
		r.childListChanged(&rec)
	case dom.MutationAttributes:
		r.attrChanged(&rec)
	case dom.MutationCharacterData:
		r.charDataChanged(rec.Target, rec.OldValue)
	}
}

// sheetNode reports whether n affects style sheet collection: <style>,
// <link rel=stylesheet>, <base> (URLs) and <meta name=color-scheme>
// (forced dark mode).
func sheetNode(n *dom.Node) bool {
	if n.Type != dom.ElementNode {
		return false
	}
	switch n.Namespace {
	case dom.NamespaceHTML:
		switch n.LocalName {
		case "style", "base":
			return true
		case "link":
			return IsStylesheetLink(n)
		case "meta":
			v, _ := n.GetAttribute("name")
			return strings.EqualFold(strings.TrimSpace(v), "color-scheme")
		}
	case dom.NamespaceSVG:
		return n.LocalName == "style"
	}
	return false
}

// sheetNodeChanged notes a change of a sheet node (sheetNode): <style>
// and <link> changes re-collect the sheets at the next sync, which
// restyles only what added and removed sheets can affect
// (collectIncremental); <base> (sheet URLs) and <meta name=color-scheme>
// (forced dark) changes take the full path.
func (r *Resolver) sheetNodeChanged(n *dom.Node) {
	r.sheetNodesGen++ // SheetNodes
	if n.Namespace == dom.NamespaceHTML && (n.LocalName == "base" || n.LocalName == "meta") {
		r.clean = false
		return
	}
	r.sheetsDirty = true
}

// sheetAttr reports whether changing attribute name of n can change the
// style sheets in effect.
func sheetAttr(n *dom.Node, name string) bool {
	if sheetNode(n) {
		return true
	}
	if n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "link":
		return name == "rel"
	case "meta":
		return name == "name"
	}
	return false
}

// formNode reports whether n takes part in form state that other
// elements' pseudo-classes depend on.
// insertMovesForms reports whether inserting or removing form node n
// may change which form pseudo-classes other elements match: the
// pseudo-classes of the inserted element itself are matched when it is
// styled (amazon's result pages insert buttons and inputs styled by
// `:checked + .a-icon-radio` and `option:checked` rules: no flush).
func (r *Resolver) insertMovesForms(n *dom.Node) bool {
	if r.feat.formsCross {
		return true
	}
	if !r.feat.checked {
		return false
	}
	switch n.LocalName {
	case "option", "optgroup", "select", "datalist":
		return true // the selected option of a select
	case "input":
		return n.InputType() == "radio" // radio groups
	}
	return false
}

func formNode(n *dom.Node) bool {
	if n.Type != dom.ElementNode || n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "input", "select", "textarea", "button", "option", "optgroup", "form", "fieldset", "output", "object", "datalist":
		return true
	}
	return false
}

// content reports whether n makes its parent non-:empty.
func content(n *dom.Node) bool {
	return n.Type == dom.ElementNode || n.IsText() && n.Data != ""
}

// scanInserted inspects an inserted or removed subtree for nodes that
// need a full flush. It also keeps the change log (changes.go): the
// elements of a connected inserted subtree are recorded, the nodes of a
// removed one forgotten.
func (r *Resolver) scanInserted(root *dom.Node) {
	count := 0
	connected := root.IsConnected()
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		count++
		if count > 100000 {
			r.clean = false
			r.noteAllChanged() // also releases the log's entries
			return false
		}
		if !connected {
			r.forgetChanged(n)
			delete(r.hasEval, n) // its dependents are dropped with it
		} else if n.Type == dom.ElementNode {
			r.tagChanged(n)
		}
		if n.Type != dom.ElementNode {
			return n.Type == dom.DocumentFragmentNode
		}
		switch {
		case sheetNode(n):
			r.sheetNodeChanged(n)
		case r.feat.forms && formNode(n) && r.insertMovesForms(n):
			// the controls depending on it are restyled by childListChanged
			// (formstate.go formMoved)
			if len(r.formMoves) >= maxFormRelated {
				r.clean = false
			}
			r.formMoves = append(r.formMoves, n)
		}
		return r.clean
	})
}

func (r *Resolver) childListChanged(rec *dom.MutationRecord) {
	t := rec.Target
	if t == nil {
		r.clean = false
		return
	}
	if sheetNode(t) {
		r.sheetNodeChanged(t) // <style> text
		if !r.clean {
			return
		}
		// element children still match selectors
	}
	elems, removedElems := false, false
	addedContent, removedContent := false, false
	r.formMoves = r.formMoves[:0]
	for _, n := range rec.AddedNodes {
		r.scanInserted(n)
		r.dropSubtree(n)
		if n.Type == dom.ElementNode {
			elems = true
		}
		if content(n) {
			addedContent = true
		}
	}
	for _, n := range rec.RemovedNodes {
		r.scanInserted(n)
		r.dropSubtree(n)
		if n.Type == dom.ElementNode {
			elems, removedElems = true, true
		}
		if content(n) {
			removedContent = true
		}
	}
	if !r.clean || t.Type != dom.ElementNode && t.Type != dom.DocumentFragmentNode {
		return
	}
	for _, m := range r.formMoves {
		if r.clean {
			r.formMoved(m, t) // formstate.go
		}
	}
	r.formMoves = r.formMoves[:0]
	if !r.clean {
		return
	}
	if r.fs.usesHas() && (elems || r.fs.anyMut) {
		// the inserted or removed elements can flip :has() of t, its
		// ancestors and (sibling arguments) preceding siblings: only
		// when the subtrees carry what a :has() argument needs
		// (css.HasRule.Ins; text alone flips only the arguments any
		// mutation can flip, :empty)
		hc := hasChange{child: true, removed: removedElems}
		if r.insArgNodes(rec.AddedNodes) || r.insArgNodes(rec.RemovedNodes) {
			hc.nodes = r.nodeFeatures(rec.AddedNodes, rec.RemovedNodes)
		}
		if len(r.fs.insStates) > 0 && !hc.removed {
			hc.insStates = r.insertedStates(rec.AddedNodes)
		}
		if r.fs.insAny || hc.nodes != nil || len(hc.insStates) > 0 || hc.removed && len(r.fs.insStates) > 0 {
			r.hasAnchors(t, rec.PreviousSibling, &hc)
		}
	}
	if r.feat.empty && t.Type == dom.ElementNode && (addedContent || removedContent) {
		if r.emptyFlipped(t, rec.AddedNodes, addedContent) {
			r.emptyChanged(t)
		}
	}
	if !elems {
		return
	}
	next, prev := rec.NextSibling, rec.PreviousSibling
	if r.feat.sibling {
		// sibling combinators: the following siblings and their subtrees
		for s := next; s != nil && r.clean; s = s.NextSibling {
			r.dropSubtree(s)
		}
	} else if r.feat.first {
		r.applyPositional(css.PosForward, next, rec)
	}
	if r.feat.last || r.feat.nthLast {
		r.applyPositional(css.PosBackward, prev, rec)
	}
}

// applyPositional applies the structural pseudo-class invalidation sets
// of direction dir to the siblings from start on (following siblings for
// css.PosForward, preceding ones for css.PosBackward) after elements were
// inserted or removed next to start: their :nth-child()/:last-child/...
// results may have changed. Only elements whose features a positional
// compound requires are restyled (recomputed and compared, not dropped
// with their subtrees); when no sheet uses :nth-*() or :*-of-type in that
// direction only the nearest element sibling can change.
//
// When only :*-of-type selectors reach past the nearest element (as the
// UA sheet's details > summary:first-of-type, in every document), only the
// siblings of the inserted or removed elements' types (rec) can change
// beyond it, and when the sets require tags none of those types has, the
// walk stops there: emptying a list one child at a time is then not
// quadratic.
func (r *Resolver) applyPositional(dir int, start *dom.Node, rec *dom.MutationRecord) {
	var sets []*css.StateInvalidation
	all, ofType := false, true
	for _, f := range r.fs.all {
		if st, a := f.ForPosition(dir); st != nil {
			sets = append(sets, st)
			all = all || a
			if a && !f.PosOfTypeOnly(dir) {
				ofType = false
			}
		}
	}
	if len(sets) == 0 {
		return
	}
	var types map[string]bool // ofType: the changed elements' types
	if all && ofType && rec != nil {
		types = map[string]bool{}
		for _, l := range [2][]*dom.Node{rec.AddedNodes, rec.RemovedNodes} {
			for _, n := range l {
				if n.Type == dom.ElementNode {
					types[asciiLower(n.LocalName)] = true
				}
			}
		}
		if !posTagsMeet(sets, types) {
			all = false // the nearest element only (:first-child etc.)
		}
	}
	steps := 0
	first := true
	for s := start; s != nil && r.clean; {
		if s.Type == dom.ElementNode {
			if steps++; steps > maxAnchorWalk {
				r.clean = false
				return
			}
			if first || types == nil || types[asciiLower(s.LocalName)] {
				for _, st := range sets {
					r.applyState(s, st)
				}
			}
			first = false
			if !all {
				return
			}
		}
		if dir == css.PosForward {
			s = s.NextSibling
		} else {
			s = s.PrevSibling
		}
	}
}

// posTagsMeet reports whether an element of one of types could be in the
// invalidation sets: false only when every set requires a tag (no Any,
// ID, class or attribute entries) and none of types is one.
func posTagsMeet(sets []*css.StateInvalidation, types map[string]bool) bool {
	for _, st := range sets {
		if st.Any != nil || len(st.ByID) > 0 || len(st.ByClass) > 0 || len(st.ByAttr) > 0 {
			return true
		}
		for tag := range types {
			if st.ByTag[tag] != nil {
				return true
			}
		}
	}
	return false
}

// emptyChanged handles a flip of t's :empty state: t's own style changes,
// and so do styles that test it through sibling combinators (:empty + x,
// :empty ~ x) or :nth-child(An+B of :empty) (any sibling: full flush).
func (r *Resolver) emptyChanged(t *dom.Node) {
	if r.feat.nthOf && r.feat.nth.All { // (:empty inside S makes it All)
		r.clean = false
		return
	}
	r.dropSubtree(t)
	if r.feat.sibling {
		for s := t.NextSibling; s != nil && r.clean; s = s.NextSibling {
			r.dropSubtree(s)
		}
	}
}

// emptyFlipped reports whether t's :empty state changed with this record.
func (r *Resolver) emptyFlipped(t *dom.Node, added []*dom.Node, addedContent bool) bool {
	isAdded := func(n *dom.Node) bool {
		for _, a := range added {
			if a == n {
				return true
			}
		}
		return false
	}
	// content children now, other than the added ones
	other, now := false, false
	steps := 0
	for c := t.FirstChild; c != nil; c = c.NextSibling {
		if steps++; steps > 4096 {
			return true
		}
		if content(c) {
			now = true
			if !addedContent || !isAdded(c) {
				other = true
				break
			}
		}
	}
	if addedContent && !other {
		return true // was empty, now has the added content
	}
	return !now // content removed and nothing left
}

func (r *Resolver) attrChanged(rec *dom.MutationRecord) {
	n, name := rec.Target, rec.AttributeName
	if n == nil || n.Type != dom.ElementNode {
		r.clean = false
		return
	}
	if sheetAttr(n, name) {
		// the sheet set is re-collected (and diffed) at the next sync;
		// the attribute can still matter for selectors
		r.sheetNodeChanged(n)
		if !r.clean {
			return
		}
	}
	if r.feat.nthOf && r.nthOfAttr(rec) {
		r.nthOfChanged(n)
		if !r.clean {
			return
		}
	}
	if r.feat.forms && formNode(n) && (stateAttr(name) || name == "id") {
		// form state that depends on other elements (:valid of a form,
		// radio groups, a select's options) moves with the attributes
		// behind pseudo-classes: those elements are restyled
		// (formstate.go), n's subtree is dropped below; for name and
		// type also the radio groups n left and joined. Form owner
		// changes (form attributes, form ids) take the full flush.
		switch {
		case name == "form" || name == "id" && n.LocalName == "form":
			r.clean = false
			return
		case name == "name" || name == "type":
			r.formRelated(n, false)
			old := ""
			if name == "name" && rec.HasOldValue {
				old = rec.OldValue
			}
			r.radiosNamed(n, old) // the radio groups it left and joined
		case name != "id":
			r.formRelated(n, false)
		}
		if !r.clean {
			return
		}
	}
	// (slot and slot name changes reassign slottables: dom reports the
	// slots whose assigned nodes changed, NoteState StateFlatTree)
	fs := &r.fs
	hasArg := false // the change can flip :has() anchors
	var hc hasChange
	switch {
	case rec.AttributeNamespace != "" || stateAttr(name) || n.Namespace == dom.NamespaceHTML && n.LocalName == "table":
		// xml:lang, xlink:href, attributes behind pseudo-classes (form
		// state, links, :lang/:dir) and table attributes that cells'
		// presentational hints read: the element's subtree and, with
		// sibling combinators, its following siblings
		r.dropSubtree(n)
		if r.feat.sibling {
			for s := n.NextSibling; s != nil && r.clean; s = s.NextSibling {
				r.dropSubtree(s)
			}
		}
		hasArg, hc.all = true, true
	case name == "class":
		old := ""
		if rec.HasOldValue {
			old = rec.OldValue
		}
		cur := n.ClassList()
		forEachChanged(splitClasses(old), cur, func(c string) {
			lc := asciiLower(c)
			for _, f := range fs.all {
				r.applySet(n, f.ForClass(c))
				if r.quirks() && lc != c {
					r.applySet(n, f.ForClass(lc))
				}
			}
			if p := func(h *css.FeatureFilter) bool { return h.HasClass(c) || h.HasClass(lc) }; fs.hasArg(p) {
				hasArg = true
				hc.preds = append(hc.preds, p)
			}
		})
		r.applyAttrSets(n, "class")
		hc.attr(fs, "class", &hasArg)
	case name == "id":
		old := ""
		if rec.HasOldValue {
			old = rec.OldValue
		}
		cur, _ := n.GetAttribute("id")
		for _, id := range [2]string{old, cur} {
			if id == "" || old == cur {
				continue
			}
			lid := asciiLower(id)
			for _, f := range fs.all {
				r.applySet(n, f.ForID(id))
				if r.quirks() && lid != id {
					r.applySet(n, f.ForID(lid))
				}
			}
			if p := func(h *css.FeatureFilter) bool { return h.HasID(id) || h.HasID(lid) }; fs.hasArg(p) {
				hasArg = true
				hc.preds = append(hc.preds, p)
			}
		}
		r.applyAttrSets(n, "id")
		hc.attr(fs, "id", &hasArg)
	default:
		// style, presentational hints, attributes read by the UA sheet:
		// the element itself, plus whatever attribute selectors say
		r.markRestyle(n, false)
		lname := asciiLower(name)
		r.applyAttrSets(n, lname)
		hc.attr(fs, lname, &hasArg)
	}
	if r.usesAttr(n) {
		// attr() in the element's or its pseudo-elements' styles
		r.markRestyle(n, true)
	}
	if fs.usesHas() && (hasArg || fs.anyMut) {
		hc.self = n
		r.hasAnchors(n.Parent, n.PrevSibling, &hc)
	}
}

// usesAttr reports whether the cached style of n or of one of its
// pseudo-elements applied attr() (css.ComputedStyle.UsesAttr).
func (r *Resolver) usesAttr(n *dom.Node) bool {
	if r.cache[n].UsesAttr() {
		return true
	}
	if set := r.pseudo[n]; set != nil {
		for _, cs := range set {
			if cs.UsesAttr() {
				return true
			}
		}
	}
	return false
}

// applyAttrSets applies the attribute sets of every sheet for attribute
// lname (ASCII lowercase).
func (r *Resolver) applyAttrSets(n *dom.Node, lname string) {
	for _, f := range r.fs.all {
		r.applySet(n, f.ForAttr(lname))
	}
}

// stateAttr reports whether attribute name feeds element states that
// selectors test (form state, links, :lang(), :dir(), :open, ...) or
// presentational hints of other elements.
func stateAttr(name string) bool {
	switch name {
	case "checked", "selected", "disabled", "href", "required", "open", "placeholder",
		"readonly", "contenteditable", "value", "type", "multiple", "min", "max", "step",
		"pattern", "minlength", "maxlength", "lang", "dir", "name", "form", "popover",
		"inert", "label", "for", "list":
		return true
	}
	return false
}

func (r *Resolver) quirks() bool { return r.Doc.Mode == dom.Quirks }

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

// splitClasses splits a class attribute value (ASCII whitespace).
func splitClasses(v string) []string {
	if v == "" {
		return nil
	}
	return strings.FieldsFunc(v, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
	})
}

// forEachChanged calls fn for every class in exactly one of a and b.
func forEachChanged(a, b []string, fn func(string)) {
	in := func(l []string, c string) bool {
		for _, x := range l {
			if x == c {
				return true
			}
		}
		return false
	}
	if len(a)*len(b) > 4096 {
		ma := make(map[string]bool, len(a))
		for _, c := range a {
			ma[c] = true
		}
		mb := make(map[string]bool, len(b))
		for _, c := range b {
			mb[c] = true
		}
		for c := range ma {
			if !mb[c] {
				fn(c)
			}
		}
		for c := range mb {
			if !ma[c] {
				fn(c)
			}
		}
		return
	}
	for i, c := range a {
		if !in(b, c) && !in(a[:i], c) {
			fn(c)
		}
	}
	for i, c := range b {
		if !in(a, c) && !in(b[:i], c) {
			fn(c)
		}
	}
}

func (r *Resolver) charDataChanged(n *dom.Node, old string) {
	if n == nil {
		return
	}
	p := n.Parent
	if p == nil || p.Type != dom.ElementNode {
		return
	}
	if sheetNode(p) {
		r.sheetNodeChanged(p)
		if !r.clean {
			return
		}
	}
	if r.fs.usesHas() && r.fs.anyMut {
		r.hasAnchors(p, n.PrevSibling, &hasChange{self: p})
	}
	if !n.IsText() || !r.feat.empty {
		return
	}
	if (old == "") == (n.Data == "") {
		return
	}
	// the text flipped between empty and non-empty: p's :empty state
	// changes unless another child has content
	steps := 0
	for c := p.FirstChild; c != nil; c = c.NextSibling {
		if steps++; steps > 4096 {
			break
		}
		if c != n && content(c) {
			return
		}
	}
	r.emptyChanged(p)
}

// dropSubtree drops the cached styles of n and its shadow-including
// descendants. Elements without a cached style end the walk (see the
// invariant above). The nodes assigned to a <slot> in the subtree inherit
// from it but live elsewhere: their subtrees are dropped too (a full
// flush past maxSlotDrop nested slots).
func (r *Resolver) dropSubtree(n *dom.Node) {
	if r.dropTree(n) {
		r.clean = false
	}
}

// maxSlotDrop bounds the slots whose assigned nodes one drop follows.
const maxSlotDrop = 4096

// dropTree is dropSubtree; it reports whether it gave up on the nodes
// assigned to a dropped <slot> (too many slots).
func (r *Resolver) dropTree(n *dom.Node) (slot bool) {
	budget := maxSlotDrop
	return r.dropTreeSlots(n, &budget)
}

func (r *Resolver) dropTreeSlots(n *dom.Node, budget *int) (gaveUp bool) {
	dropped := false
	var slots []*dom.Node
	if n == nil || len(r.cache) == 0 {
		return false
	}
	switch n.Type {
	case dom.ElementNode:
		if _, ok := r.cache[n]; !ok {
			return false
		}
	case dom.DocumentNode, dom.DocumentFragmentNode:
	default:
		return false
	}
	// styles of a removed subtree are not kept for reuse (see prev):
	// that would keep the detached nodes alive
	keep := n.IsConnected()
	n.WalkShadowIncluding(func(x *dom.Node) bool {
		if x.Type != dom.ElementNode {
			return x.Type == dom.DocumentFragmentNode || x.Type == dom.DocumentNode
		}
		cs, ok := r.cache[x]
		if !ok {
			return false
		}
		if x.LocalName == "slot" && x.Namespace == dom.NamespaceHTML {
			slots = append(slots, x)
		}
		if keep {
			r.notePrev(x, cs)
		}
		delete(r.cache, x)
		delete(r.pseudo, x)
		r.noteChanged(x)
		dropped = true
		return true
	})
	if dropped {
		r.layoutChanged()
	}
	for _, sl := range slots {
		if *budget--; *budget < 0 {
			return true
		}
		for _, a := range sl.AssignedNodes() {
			if r.dropTreeSlots(a, budget) {
				return true
			}
		}
	}
	return false
}

// InvalidateElements drops the cached styles of the given elements and
// their flat-tree descendants (cheaper than InvalidateStyles when few
// elements changed, e.g. animated values).
func (r *Resolver) InvalidateElements(nodes []*dom.Node) {
	for _, n := range nodes {
		if r.dropTree(n) {
			// a slot: its assigned nodes inherit from it
			r.InvalidateStyles()
			return
		}
	}
}

// RestyleElements queues the given elements for recomputation at the
// next sync, like a targeted restyle after a record: each new style is
// compared with the cached one (css.DiffStyles), unchanged elements keep
// theirs, descendants are dropped only when they can inherit the
// difference, and a change of paint-level properties only is reported
// through PaintChanges instead of moving the layout generation. For
// changes the document's records do not describe, such as animated
// values (Override results) moving on every frame. Without incremental
// invalidation it is InvalidateElements.
func (r *Resolver) RestyleElements(nodes []*dom.Node) {
	if !r.incr || !r.clean {
		r.InvalidateElements(nodes)
		return
	}
	for _, n := range nodes {
		if n != nil && n.Type == dom.ElementNode {
			r.markRestyle(n, false)
		}
	}
}

// ---------------------------------------------------------------------------
// Invalidation sets (css.RuleFeatureSet) and targeted restyles

// NoteState must be called with every change of stored element state
// flags of the resolver's document, synchronously (a
// dom.Document.AddStateObserver observer). With it, :hover, :focus,
// :active, ... changes restyle only the elements whose matched rules
// depend on them; without it every such change drops every cached style.
// dom also reports custom element state changes (StateDefined: restyled
// like the stored states) and shadow root attachment (StateFlatTree: the
// host's flat-tree children change, so its boxes do; no style changes
// until the shadow tree gets content, whose insertions are recorded).
func (r *Resolver) NoteState(n *dom.Node, changed dom.ElementState) {
	if !r.incr {
		r.noteAllChanged() // nothing was recorded before
	}
	r.incr = true
	if changed&dom.StateFormControl != 0 {
		r.noteFormState(n) // formstate.go
		return
	}
	if changed&dom.StateFlatTree != 0 && n != nil {
		r.noteChanged(n) // changes.go (detached hosts have no boxes)
		r.layoutChanged()
		if n.Namespace == dom.NamespaceHTML && n.LocalName == "slot" && r.clean {
			// the slot's assigned nodes changed: the host's light children
			// (assigned or no longer assigned: they inherit from the slot
			// or are not rendered) and the slot's subtree; a detached
			// slot's former nodes are out of reach
			if h := n.Root().ShadowHost(); h != nil && n.IsConnected() {
				r.dropSubtree(h)
			} else if n.IsConnected() {
				r.dropSubtree(n)
			} else {
				r.clean = false
			}
		}
	}
	if !r.clean {
		return
	}
	if r.Doc.UnrecordedVersion() != r.unrec || r.feat.full || r.fs.full {
		r.clean = false
		return
	}
	if n == nil || n.Type != dom.ElementNode || changed&^dom.StateFlatTree == 0 {
		return
	}
	if changed&^(dom.StateDefined|dom.StateFlatTree) == 0 && !n.IsConnected() {
		return // (:defined of a detached element: nothing of it is cached)
	}
	if r.feat.nthOf && r.nthOfStates(changed) {
		r.nthOfChanged(n) // :nth-child(An+B of S): siblings' indexes can change
		if !r.clean {
			return
		}
	}
	fs := &r.fs
	hasArg := false
	var hc hasChange
	for _, m := range stateMap {
		if changed&m.dom == 0 {
			continue
		}
		for _, s := range m.css {
			for _, f := range fs.all {
				r.applyState(n, f.ForState(s))
			}
			if fs.hasArgState(s) {
				hasArg = true
				hc.states = append(hc.states, s)
			}
		}
		if m.dom == dom.StateTarget {
			// :target-within of the ancestors
			for _, f := range fs.all {
				st := f.ForState(css.StateTargetWithin)
				if st == nil {
					continue
				}
				if !n.IsConnected() {
					// removed with its subtree: the old ancestors are
					// out of reach
					r.clean = false
					return
				}
				for a, i := n, 0; a != nil && r.clean; a, i = a.ParentElement(), i+1 {
					if i > maxAnchorWalk {
						r.clean = false
						break
					}
					r.applyState(a, st)
				}
			}
			if fs.hasArgState(css.StateTargetWithin) {
				hasArg = true
				hc.states = append(hc.states, css.StateTargetWithin)
			}
		}
	}
	if fs.usesHas() && (hasArg || fs.anyMut) {
		hc.self = n
		r.hasAnchors(n.Parent, n.PrevSibling, &hc)
	}
}

// nthOfAttr reports whether attribute change rec can change which
// elements match the S of some :nth-child(An+B of S).
func (r *Resolver) nthOfAttr(rec *dom.MutationRecord) bool {
	d := &r.feat.nth
	if d.All || !d.Any {
		return true
	}
	name := rec.AttributeName
	if d.States != 0 && stateAttr(name) {
		return true // attributes behind pseudo-classes (:disabled, :checked, ...)
	}
	if rec.AttributeNamespace != "" {
		return d.AttrMatters(name)
	}
	switch name {
	case "class":
		old := ""
		if rec.HasOldValue {
			old = rec.OldValue
		}
		hit := false
		forEachChanged(splitClasses(old), rec.Target.ClassList(), func(c string) {
			hit = hit || d.ClassMatters(c)
		})
		return hit
	case "id":
		cur, _ := rec.Target.GetAttribute("id")
		return d.IDMatters(cur) || rec.HasOldValue && d.IDMatters(rec.OldValue) || !rec.HasOldValue && len(d.IDs) > 0
	}
	return d.AttrMatters(name)
}

// nthOfStates reports whether a change of the given element states can
// change which elements match the S of some :nth-child(An+B of S).
func (r *Resolver) nthOfStates(changed dom.ElementState) bool {
	d := &r.feat.nth
	if d.All || !d.Any {
		return true
	}
	rest := changed &^ dom.StateFlatTree
	for _, m := range stateMap {
		if rest&m.dom == 0 {
			continue
		}
		rest &^= m.dom
		for _, s := range m.css {
			if d.StatesMatter(s) {
				return true
			}
		}
	}
	return rest != 0 && d.States != 0 // states without a selector mapping here
}

// nthOfChanged restyles what depends on whether element n matches the S of
// a :nth-child(An+B of S): n and its siblings (their indexes among the
// siblings matching S), their subtrees when the pseudo-class is outside
// the subject compound, and the whole sibling subtrees when S has
// combinators (n's descendants may match S differently too). Without a
// summary (nth.All) it falls back to a full flush.
func (r *Resolver) nthOfChanged(n *dom.Node) {
	d := &r.feat.nth
	if d.All || !d.Any {
		r.clean = false
		return
	}
	p := n.Parent
	if p == nil {
		r.dropSubtree(n)
		return
	}
	if d.Complex {
		r.dropSubtree(p)
		return
	}
	for s := p.FirstChild; s != nil && r.clean; s = s.NextSibling {
		if s.Type != dom.ElementNode {
			continue
		}
		if d.Desc {
			r.dropSubtree(s)
		} else {
			r.markRestyle(s, d.Pseudo)
		}
	}
}

var stateMap = [...]struct {
	dom dom.ElementState
	css []css.ElementState
}{
	{dom.StateHover, []css.ElementState{css.StateHover}},
	{dom.StateActive, []css.ElementState{css.StateActive}},
	{dom.StateFocus, []css.ElementState{css.StateFocus}},
	{dom.StateFocusVisible, []css.ElementState{css.StateFocusVisible}},
	{dom.StateFocusWithin, []css.ElementState{css.StateFocusWithin}},
	{dom.StateVisited, []css.ElementState{css.StateVisited, css.StateLink}},
	{dom.StateTarget, []css.ElementState{css.StateTarget}},
	{dom.StateDefined, []css.ElementState{css.StateDefined}},
	{dom.StateModal, []css.ElementState{css.StateModal}},
	{dom.StateAutofill, []css.ElementState{css.StateAutofill}},
	{dom.StateFullscreen, []css.ElementState{css.StateFullscreen}},
}

// applyState applies the sets of a state change on element e: the ones
// whose compound e can match (by the feature they are indexed by).
func (r *Resolver) applyState(e *dom.Node, st *css.StateInvalidation) {
	if st == nil {
		return
	}
	r.applySet(e, st.Any)
	q := r.quirks()
	if len(st.ByTag) > 0 {
		r.applySet(e, st.ByTag[asciiLower(e.LocalName)])
	}
	if len(st.ByID) > 0 {
		if id := e.ID(); id != "" {
			r.applySet(e, st.ByID[id])
			if q {
				r.applySet(e, st.ByID[asciiLower(id)])
			}
		}
	}
	if len(st.ByClass) > 0 {
		for _, c := range e.ClassList() {
			r.applySet(e, st.ByClass[c])
			if q {
				r.applySet(e, st.ByClass[asciiLower(c)])
			}
		}
	}
	if len(st.ByAttr) > 0 {
		for i := range e.Attrs {
			r.applySet(e, st.ByAttr[asciiLower(e.Attrs[i].Name)])
		}
	}
}

// maxAnchorWalk bounds the elements one :has() anchor walk visits.
const maxAnchorWalk = 1 << 16

// insArgNodes reports whether one of the subtrees has an element whose
// features can make its insertion or removal flip a :has() anchor
// (css.HasRule.Ins).
func (r *Resolver) insArgNodes(nodes []*dom.Node) bool {
	found := false
	count := 0
	for _, root := range nodes {
		root.WalkShadowIncluding(func(x *dom.Node) bool {
			if count++; count > 100000 {
				found = true // too large to scan: assume so
				return false
			}
			if x.Type != dom.ElementNode {
				return x.Type == dom.DocumentFragmentNode
			}
			for _, f := range r.fs.has {
				if r.matchesFilter(x, f.HasInsertFeatures()) {
					found = true
					break
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// insertedStates returns the states of r.fs.insStates that an element of
// the inserted subtrees is in.
func (r *Resolver) insertedStates(nodes []*dom.Node) []css.ElementState {
	var out []css.ElementState
	count := 0
	for _, root := range nodes {
		root.WalkShadowIncluding(func(x *dom.Node) bool {
			if count++; count > 100000 {
				out = r.fs.insStates // too large to scan: assume all
				return false
			}
			if x.Type != dom.ElementNode {
				return x.Type == dom.DocumentFragmentNode
			}
			e := Element(x)
			for _, st := range r.fs.insStates {
				if !slices.Contains(out, st) && e.State(st) {
					out = append(out, st)
				}
			}
			return len(out) < len(r.fs.insStates)
		})
		if len(out) == len(r.fs.insStates) {
			break
		}
	}
	return out
}

// hasChange describes a change for :has() invalidation by the argument
// features it touched. A :has() group (css.HasRule) is concerned when
// its argument mentions one of them, when any mutation can flip it, or
// when all is set.
type hasChange struct {
	all    bool                            // every group (features not tracked)
	preds  []func(*css.FeatureFilter) bool // feature tests on an argument filter
	states []css.ElementState              // changed element states
	child  bool                            // an element was inserted or removed
	nodes  *featureBag                     // features of inserted/removed subtrees
	// child records: removed, elements were removed; insStates, the
	// css.HasRule.InsStates states found in the inserted subtrees
	removed   bool
	insStates []css.ElementState
	// self is the element whose attributes, state or text changed:
	// css.HasRule.Outer anchors can lie at and below it
	self *dom.Node
}

// attr adds a change of attribute name (ASCII lowercase) and sets
// *hasArg when a :has() argument of some sheet mentions it.
func (hc *hasChange) attr(fs *featSets, name string, hasArg *bool) {
	p := func(h *css.FeatureFilter) bool { return h.HasAttr(name) }
	if fs.hasArg(p) {
		*hasArg = true
		hc.preds = append(hc.preds, p)
	}
}

func (hc *hasChange) concerns(h *css.HasRule) bool {
	if hc.all || h.AnyMut {
		return true
	}
	if hc.child {
		if h.InsAny || hc.nodes != nil && hc.nodes.selectedBy(&h.Ins) {
			return true
		}
		for s := range h.InsStates {
			if hc.removed || slices.Contains(hc.insStates, s) {
				return true
			}
		}
		return false
	}
	for _, p := range hc.preds {
		if p(&h.Args) {
			return true
		}
	}
	for _, s := range hc.states {
		if h.States[s] {
			return true
		}
	}
	return false
}

// featureBag holds the features (tags, ids, classes, attribute names) of
// the elements of some subtrees, in the forms matchesFilter looks up.
type featureBag struct {
	all                       bool // too many to keep: every filter selects them
	tags, ids, classes, attrs map[string]struct{}
}

// maxBagFeatures bounds a featureBag.
const maxBagFeatures = 1024

func (b *featureBag) add(m *map[string]struct{}, k string, n *int) {
	if *m == nil {
		*m = map[string]struct{}{}
	}
	if _, ok := (*m)[k]; !ok {
		(*m)[k] = struct{}{}
		*n++
	}
}

func (b *featureBag) selectedBy(f *css.FeatureFilter) bool {
	if b.all || f.All() {
		return true
	}
	if f.Empty() {
		return false
	}
	if f.UsesTags() {
		for k := range b.tags {
			if f.MayHave(k) && f.HasTag(k) {
				return true
			}
		}
	}
	if f.UsesIDs() {
		for k := range b.ids {
			if f.MayHave(k) && f.HasID(k) {
				return true
			}
		}
	}
	if f.UsesClasses() {
		for k := range b.classes {
			if f.MayHave(k) && f.HasClass(k) {
				return true
			}
		}
	}
	if f.UsesAttrs() {
		for k := range b.attrs {
			if f.MayHave(k) && f.HasAttr(k) {
				return true
			}
		}
	}
	return false
}

// nodeFeatures collects the features of the elements of the subtrees.
func (r *Resolver) nodeFeatures(lists ...[]*dom.Node) *featureBag {
	b := &featureBag{}
	q := r.quirks()
	count, n := 0, 0
	for _, nodes := range lists {
		for _, root := range nodes {
			root.WalkShadowIncluding(func(x *dom.Node) bool {
				if count++; count > 100000 || n > maxBagFeatures {
					b.all = true
					return false
				}
				if x.Type != dom.ElementNode {
					return x.Type == dom.DocumentFragmentNode
				}
				b.add(&b.tags, asciiLower(x.LocalName), &n)
				if id := x.ID(); id != "" {
					b.add(&b.ids, id, &n)
					if q {
						b.add(&b.ids, asciiLower(id), &n)
					}
				}
				for _, c := range x.ClassList() {
					b.add(&b.classes, c, &n)
					if q {
						b.add(&b.classes, asciiLower(c), &n)
					}
				}
				for i := range x.Attrs {
					b.add(&b.attrs, asciiLower(x.Attrs[i].Name), &n)
				}
				return true
			})
			if b.all {
				return b
			}
		}
	}
	return b
}

// hasAnchors invalidates the possible :has() anchors affected by change
// hc below parent (an element, or nil): parent and its ancestors and,
// when a concerned :has() argument has sibling relations, the preceding
// siblings of sib (inclusive) and of every ancestor. Only the :has()
// groups hc concerns are applied (all of a sheet's :has() when it could
// not keep groups), on preceding siblings only the groups with sibling
// arguments (other anchors are ancestors of the change), and only at
// elements where a :has() was evaluated for a cached style
// (noteHasEval), for the dependents it was evaluated for.
func (r *Resolver) hasAnchors(parent, sib *dom.Node, hc *hasChange) {
	if len(r.hasEval) == 0 {
		return // no cached style depends on a :has()
	}
	if parent == nil && sib == nil {
		// (a change in a detached tree: no anchors but at hc.self)
		if _, ok := r.cache[hc.self]; !ok || hc.self == nil {
			return
		}
	}
	sets := r.fs.scratch[:0]
	sibling, outer := false, false
	addSet := func(anchors *css.FeatureFilter, set *css.InvalidationSet, sib, out bool, bits [2]uint64) {
		sets = append(sets, anchorSet{anchors, set, sib, out, bits})
		sibling = sibling || sib
		outer = outer || out
	}
	add := func(h *css.HasRule) {
		addSet(&h.Anchors, &h.Set, h.Sibling, h.Outer, r.fs.ruleBits[h])
	}
	for _, f := range r.fs.merged {
		addSet(f.HasAnchors(), f.HasInvalidation(), f.HasSibling(), f.HasOuter(), allHasBits)
	}
	if hc.child && !hc.all {
		// insertions and removals: only the groups whose insertion
		// conditions can hold (css.HasRule.Ins)
		for _, h := range r.fs.insAlways {
			add(h)
		}
		if b := hc.nodes; b != nil && b.all {
			for _, h := range r.fs.insFeat {
				add(h)
			}
		} else if b != nil {
			// the groups whose Ins filter has a feature of the bag
			// (featureBag.selectedBy, through the index)
			first := len(sets)
			look := func(kind int, m map[string]struct{}) {
				for name := range m {
					for _, h := range r.fs.insIdx[featKey{kind, name}] {
						dup := false
						for _, a := range sets[first:] {
							if a.set == &h.Set {
								dup = true
								break
							}
						}
						if !dup {
							add(h)
						}
					}
				}
			}
			look(css.FeatureTag, b.tags)
			look(css.FeatureID, b.ids)
			look(css.FeatureClass, b.classes)
			look(css.FeatureAttr, b.attrs)
		}
		for _, h := range r.fs.insState {
			if (hc.removed || len(hc.insStates) > 0 || hc.nodes != nil) && hc.concerns(h) {
				add(h)
			}
		}
	} else {
		for _, h := range r.fs.rules {
			if hc.concerns(h) {
				add(h)
			}
		}
	}
	r.fs.scratch = sets[:0]
	if len(sets) == 0 {
		return
	}
	if outer {
		// the anchors can lie at and below the changed element; after an
		// insertion or removal, in the subtrees of its siblings too
		// (":has(.d:not(.a ~ .p .d))"): no targeted path for those
		if hc.self == nil {
			r.clean = false
			return
		}
		if !r.outerAnchors(hc.self, func(x *dom.Node) {
			m, ok := r.hasEval[x]
			if !ok {
				return
			}
			for _, a := range sets {
				if a.outer && r.matchesFilter(x, a.anchors) {
					r.applyHasSet(x, a.set, m.self, m.otherOf(a.bits), true)
				}
			}
		}) {
			return
		}
	}
	steps := 0
	check := func(x *dom.Node) bool {
		if steps++; steps > maxAnchorWalk {
			r.clean = false
			return false
		}
		if x.Type != dom.ElementNode {
			return true
		}
		m, ok := r.hasEval[x]
		if !ok {
			return true
		}
		for _, a := range sets {
			if a.sibling && r.matchesFilter(x, a.anchors) {
				r.applyHasSet(x, a.set, m.self, m.otherOf(a.bits), true)
			}
		}
		return r.clean
	}
	if sibling {
		for s := sib; s != nil; s = s.PrevSibling {
			if !check(s) {
				return
			}
		}
	}
	// On the ancestor chain, the descendants of an anchor are descendants
	// of every anchor above it: each set's descendant part is applied
	// once, at its topmost matching ancestor (with anchors that select
	// every element, applying it at each ancestor walked the document
	// once per ancestor, or dropped it whole once per ancestor).
	var topBuf [8]*dom.Node
	top := topBuf[:]
	if len(sets) > len(top) {
		top = make([]*dom.Node, len(sets))
	}
	top = top[:len(sets)]
	for a := parent; a != nil && a.Type == dom.ElementNode; a = a.Parent {
		if steps++; steps > maxAnchorWalk {
			r.clean = false
			return
		}
		if m, ok := r.hasEval[a]; ok {
			for i, as := range sets {
				if r.matchesFilter(a, as.anchors) {
					other := m.otherOf(as.bits)
					r.applyHasSet(a, as.set, m.self, other, false)
					if other {
						top[i] = a
					}
				}
			}
			if !r.clean {
				return
			}
		}
		if sibling {
			for s := a.PrevSibling; s != nil; s = s.PrevSibling {
				if !check(s) {
					return
				}
			}
		}
	}
	for i, as := range sets {
		if top[i] != nil && r.clean {
			r.applyDesc(top[i], &as.set.Desc, as.set.Pseudo)
		}
	}
}

// anchorSet is one :has() group (or a sheet's merged :has() sets) to
// apply in hasAnchors; bits are the group's hasMark bits.
type anchorSet struct {
	anchors *css.FeatureFilter
	set     *css.InvalidationSet
	sibling bool
	outer   bool
	bits    [2]uint64
}

// hasMark (Resolver.hasEval) records the :has() evaluations at an
// element: self, one was evaluated for the element's own style; other,
// the groups (css.HasRule, by hasGroupBits) evaluated there for other
// elements' styles (descendants, following siblings and their
// descendants).
type hasMark struct {
	self  bool
	other [2]uint64
}

func (m hasMark) otherOf(bits [2]uint64) bool {
	return m.other[0]&bits[0] != 0 || m.other[1]&bits[1] != 0
}

// allHasBits stands for any :has() group.
var allHasBits = [2]uint64{^uint64(0), ^uint64(0)}

// hasGroupBits returns the hasMark bit of a :has() group whose
// invalidation set reaches beyond the anchor (descendant or sibling
// parts; none for the others: a flip invalidates only the anchor). The
// bit hashes the group's key, so that it stays the same across sheet
// collections (marks outlive them); groups may share a bit.
func hasGroupBits(h *css.HasRule) [2]uint64 {
	s := &h.Set
	if !s.Full && s.Desc.Empty() && s.SibMax == 0 {
		return [2]uint64{}
	}
	x := uint64(14695981039346656037) // FNV-1a
	k := h.Key()
	for i := 0; i < len(k); i++ {
		x ^= uint64(k[i])
		x *= 1099511628211
	}
	var b [2]uint64
	b[(x>>6)&1] = 1 << (x & 63)
	return b
}

// noteHasEval is the css.Engine.OnHas hook: a :has() (argument list
// starting with arg) was evaluated at anchor while the style of element
// styled was computed. Only such anchors can have cached styles
// depending on their :has() matches (an element whose :has() was never
// evaluated, because the rest of the selectors failed first, flips no
// cached style): hasAnchors skips the rest, applies the anchor part of
// the invalidation sets only when the anchor was the element styled,
// and the parts reaching other elements only for the groups evaluated
// for them. Marks live until the cache is emptied or the element is
// removed.
func (r *Resolver) noteHasEval(anchor, styled css.Element, arg *css.Selector) {
	n := Node(anchor)
	if n == nil {
		return
	}
	m, ok := r.hasEval[n]
	if Node(styled) == n {
		if m.self {
			return
		}
		m.self = true
	} else {
		b, known := r.fs.hasBits[arg]
		if !known {
			b = allHasBits // (a sheet whose groups are not kept)
		}
		if b == ([2]uint64{}) || ok && m.other[0]&b[0] == b[0] && m.other[1]&b[1] == b[1] {
			return // (nothing beyond the anchor, or known)
		}
		m.other[0] |= b[0]
		m.other[1] |= b[1]
	}
	if r.hasEval == nil {
		r.hasEval = map[*dom.Node]hasMark{}
	}
	r.hasEval[n] = m
}

// applyHasSet applies the invalidation set s of a :has() flip at anchor
// e: its Self part when a :has() was evaluated for e's own style (self),
// the rest when for other elements' (other; desc false leaves out the
// descendant part: the caller applies it at an ancestor of e).
func (r *Resolver) applyHasSet(e *dom.Node, s *css.InvalidationSet, self, other, desc bool) {
	if s == nil || !r.clean || !self && !other {
		return
	}
	if s.Full {
		r.clean = false
		return
	}
	if s.Self && self {
		r.markRestyle(e, s.Pseudo)
	}
	if !other {
		return
	}
	if desc {
		r.applyDesc(e, &s.Desc, s.Pseudo)
	}
	r.applySibs(e, s)
}

// outerAnchors calls fn for e and its cached shadow-including
// descendants (uncached ones have no style that could depend on a
// :has()); past maxAnchorWalk elements it gives up with a full flush and
// reports false.
func (r *Resolver) outerAnchors(e *dom.Node, fn func(x *dom.Node)) bool {
	count := 0
	e.WalkShadowIncluding(func(x *dom.Node) bool {
		if x.Type != dom.ElementNode {
			return x.Type == dom.DocumentFragmentNode
		}
		if _, ok := r.cache[x]; !ok {
			return false
		}
		if count++; count > maxAnchorWalk {
			r.clean = false
			return false
		}
		fn(x)
		return r.clean
	})
	return r.clean
}

// matchesFilter reports whether element x has a feature selected by f.
func (r *Resolver) matchesFilter(x *dom.Node, f *css.FeatureFilter) bool {
	if f.All() {
		return true
	}
	if f.Empty() {
		return false
	}
	// f.MayHave rejects most names before the map lookups (it ignores
	// ASCII case, as the lowercase lookups below)
	q := r.quirks()
	if f.UsesTags() && f.MayHave(x.LocalName) && f.HasTag(asciiLower(x.LocalName)) {
		return true
	}
	if f.UsesIDs() {
		if id := x.ID(); id != "" && f.MayHave(id) && (f.HasID(id) || q && f.HasID(asciiLower(id))) {
			return true
		}
	}
	if f.UsesClasses() {
		for _, c := range x.ClassList() {
			if f.MayHave(c) && (f.HasClass(c) || q && f.HasClass(asciiLower(c))) {
				return true
			}
		}
	}
	if f.UsesAttrs() {
		for i := range x.Attrs {
			if n := x.Attrs[i].Name; f.MayHave(n) && f.HasAttr(asciiLower(n)) {
				return true
			}
		}
	}
	return false
}

// applySet applies an invalidation set for a feature change on element e.
func (r *Resolver) applySet(e *dom.Node, s *css.InvalidationSet) {
	r.applySetParts(e, s, true)
}

// applySetParts is applySet; desc false leaves out the set's descendant
// part (the caller applies it at an ancestor of e).
func (r *Resolver) applySetParts(e *dom.Node, s *css.InvalidationSet, desc bool) {
	if s == nil || !r.clean {
		return
	}
	if s.Full {
		r.clean = false
		return
	}
	if s.Self {
		r.markRestyle(e, s.Pseudo)
	}
	if desc {
		r.applyDesc(e, &s.Desc, s.Pseudo)
	}
	r.applySibs(e, s)
}

// applySibs applies the sibling parts of set s for a change on e.
func (r *Resolver) applySibs(e *dom.Node, s *css.InvalidationSet) {
	if s.SibMax == 0 {
		return
	}
	for sib, k := e.NextSibling, 0; sib != nil && r.clean; sib = sib.NextSibling {
		if sib.Type != dom.ElementNode {
			continue
		}
		if k++; s.SibMax != css.SibAll && k > s.SibMax {
			break
		}
		if r.matchesFilter(sib, &s.Sib) {
			r.markRestyle(sib, s.Pseudo)
		}
		r.applyDesc(sib, &s.SibDesc, s.Pseudo)
	}
}

// applyDesc restyles the descendants of e selected by f (all of them:
// their cached styles are dropped).
func (r *Resolver) applyDesc(e *dom.Node, f *css.FeatureFilter, pseudo bool) {
	if f.Empty() {
		return
	}
	if _, ok := r.cache[e]; !ok {
		return // no cached descendants (invariant)
	}
	if d := f.MaxDepth(); d > 0 {
		r.restyleLevels(e, d, pseudo, 0) // "x:first-child > *"
		return
	}
	if f.All() {
		r.dropDescendants(e)
		return
	}
	count := 0
	e.WalkShadowIncluding(func(x *dom.Node) bool {
		if x == e {
			return true
		}
		if x.Type != dom.ElementNode {
			return x.Type == dom.DocumentFragmentNode
		}
		if _, ok := r.cache[x]; !ok {
			return false
		}
		if count++; count&1023 == 0 && r.Doc.Interrupted() {
			// abandoned: drop the rest instead of filtering it
			r.dropDescendants(e)
			return false
		}
		if r.matchesFilter(x, f) {
			r.markRestyle(x, pseudo)
		}
		return r.clean
	})
}

// restyleLevels restyles (recomputes and compares) the cached elements
// down to levels below e in the shadow-including tree, as matched by a
// depth-limited descendant filter (css.FeatureFilter.MaxDepth).
func (r *Resolver) restyleLevels(e *dom.Node, levels int, pseudo bool, steps int) int {
	visit := func(c *dom.Node) {
		if !r.clean {
			return
		}
		if c.Type == dom.DocumentFragmentNode { // (shadow root)
			for x := c.FirstChild; x != nil && r.clean; x = x.NextSibling {
				if x.Type == dom.ElementNode {
					steps = r.restyleLevel(x, levels, pseudo, steps)
				}
			}
			return
		}
		if c.Type == dom.ElementNode {
			steps = r.restyleLevel(c, levels, pseudo, steps)
		}
	}
	if sr := e.ShadowRoot(); sr != nil {
		visit(sr)
	}
	for c := e.FirstChild; c != nil && r.clean; c = c.NextSibling {
		visit(c)
	}
	return steps
}

func (r *Resolver) restyleLevel(x *dom.Node, levels int, pseudo bool, steps int) int {
	if _, ok := r.cache[x]; !ok {
		return steps // no cached descendants (invariant)
	}
	if steps++; steps > maxAnchorWalk {
		r.dropSubtree(x) // past the budget: no filtering
		return steps
	}
	r.markRestyle(x, pseudo)
	if levels > 1 {
		steps = r.restyleLevels(x, levels-1, pseudo, steps)
	}
	return steps
}

// dropDescendants drops the cached styles of e's shadow-including
// descendants (not e's own).
func (r *Resolver) dropDescendants(e *dom.Node) {
	if sr := e.ShadowRoot(); sr != nil {
		r.dropSubtree(sr)
	}
	for c := e.FirstChild; c != nil && r.clean; c = c.NextSibling {
		r.dropSubtree(c)
	}
	if e.Namespace == dom.NamespaceHTML && e.LocalName == "slot" {
		for _, a := range e.AssignedNodes() { // they inherit from the slot
			if !r.clean {
				break
			}
			r.dropSubtree(a)
		}
	}
}

// markRestyle records that the matched rules of cached element e may
// have changed: flushRestyle recomputes its style and keeps its
// descendants' styles when nothing they inherit changed.
func (r *Resolver) markRestyle(e *dom.Node, pseudo bool) {
	if _, ok := r.cache[e]; !ok {
		return
	}
	if r.restyle == nil {
		r.restyle = map[*dom.Node]bool{}
	}
	if len(r.restyle) > maxRestyle {
		r.dropSubtree(e)
		return
	}
	r.restyle[e] = r.restyle[e] || pseudo
}

// maxRestyle bounds the pending restyle set; past it elements are
// dropped (with their subtrees) instead.
const maxRestyle = 1 << 18

// flushRestyle recomputes the styles of the elements marked by
// markRestyle, parents first. An element whose new style equals the old
// keeps the old (pointer-identical) style and its descendants; otherwise
// the change is recorded for the owner (paint-only or layout) and its
// descendants are dropped when they can inherit the difference.
func (r *Resolver) flushRestyle() {
	type item struct {
		n      *dom.Node
		depth  int
		pseudo bool
	}
	list := make([]item, 0, len(r.restyle))
	steps := 0
	for n, ps := range r.restyle {
		d := 0
		for p := n.StyleParent(); p != nil && d < 1<<16; p = p.StyleParent() {
			d++
		}
		steps += d
		list = append(list, item{n, d, ps})
	}
	r.restyle = nil
	if steps > 1<<22 {
		// pathological depth: drop instead
		for _, it := range list {
			r.dropSubtree(it.n)
		}
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].depth < list[j].depth })
	poll := dom.NewPoller(r.Doc)
	for i, it := range list {
		e := it.n
		old, ok := r.cache[e]
		if !ok {
			continue // dropped with an ancestor
		}
		if poll.TickN(64) {
			for _, rest := range list[i:] {
				r.dropSubtree(rest.n)
			}
			break
		}
		var parent *css.ComputedStyle
		if p := e.StyleParent(); p != nil {
			if parent, ok = r.cache[p]; !ok {
				r.dropSubtree(e)
				continue
			}
		}
		cs := r.computeOne(e, parent, old)
		if it.pseudo {
			// a rule with a pseudo-element depends on the change: its
			// boxes may appear, disappear or change in any way
			delete(r.pseudo, e)
			r.layoutChanged()
			r.noteChanged(e)
		}
		ch := css.DiffStyles(old, cs)
		if ch == 0 {
			old.KeepDeps(cs) // the new matched rules' var()/attr() dependencies
			continue
		}
		delete(r.pseudo, e) // they inherit from e's style
		r.cache[e] = cs
		r.noteChanged(e)
		if ch&css.StyleInherited != 0 || r.postPass() && parent == nil {
			if names, ok := css.CustomOnlyChange(old, cs); ok && !r.postPass() && r.Engine.CustomRebaseSafe(&names) {
				r.reinheritCustom(e, old.Custom, cs.Custom, &names) // reinherit.go
			} else {
				r.dropDescendants(e)
			}
		} else {
			r.dropInheritingChildren(e)
		}
		if ch&css.StyleLayout != 0 {
			r.layoutChanged()
		} else {
			r.paintChanged(e)
		}
	}
}

// dropInheritingChildren drops the flat-tree children of e (with their
// subtrees) whose style took a non-inherited property from e.
func (r *Resolver) dropInheritingChildren(e *dom.Node) {
	check := func(c *dom.Node) {
		if c.Type != dom.ElementNode {
			return
		}
		if cs, ok := r.cache[c]; ok && cs.InheritsReset() {
			r.dropSubtree(c)
		}
	}
	if sr := e.ShadowRoot(); sr != nil {
		for c := sr.FirstChild; c != nil; c = c.NextSibling {
			check(c)
		}
	}
	for c := e.FirstChild; c != nil; c = c.NextSibling {
		check(c)
	}
	if e.Namespace == dom.NamespaceHTML && e.LocalName == "slot" {
		for _, a := range e.AssignedNodes() { // they inherit from the slot
			check(a)
		}
	}
}

// layoutChanged records a change that may affect layout (Settle).
func (r *Resolver) layoutChanged() {
	r.layoutGen++
	clear(r.paintNodes) // the backing array must not keep removed elements alive
	r.paintNodes = r.paintNodes[:0]
}

// maxPaintNodes bounds PaintChanges; past it a layout change is reported.
const maxPaintNodes = 4096

func (r *Resolver) paintChanged(e *dom.Node) {
	if len(r.paintNodes) >= maxPaintNodes {
		r.layoutChanged()
		return
	}
	r.paintGen++
	r.paintNodes = append(r.paintNodes, e)
}

// Settle brings the style cache up to date with the document and returns
// two generation counters. layout changes whenever something since the
// previous value may affect layout: a mutation record, a full flush, a
// restyle that changed geometry-affecting properties or dropped
// subtrees, any Invalidate* call. paint changes when restyles changed
// only paint-level properties (see css.StylePaint) of the elements
// PaintChanges lists. When neither changed, a layout tree built from the
// resolver's styles is still valid, whatever Doc.Version did (element
// state changes that affect no style).
func (r *Resolver) Settle() (layout, paint uint64) {
	r.sync()
	return r.layoutGen, r.paintGen
}

// PaintChanges returns the elements whose computed style changed in
// paint-level properties only since the layout generation last changed
// (in order; may repeat). Their pseudo-element styles inherit the change
// (callers re-read PseudoStyle); pseudo-element rules that depend on the
// change itself are reported as a layout change.
func (r *Resolver) PaintChanges() []*dom.Node { return r.paintNodes }

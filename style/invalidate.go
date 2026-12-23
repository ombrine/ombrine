package style

import (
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
// Version bump without a record (form values, slot assignment, CSSOM
// edits), several bumps for one record, changes of <style>/<link>/
// <base>/<meta> elements (the sheets are re-collected), ::slotted()
// selectors around the changed feature, :nth-child(An+B of S), form
// controls when sheets use form-state pseudo-classes, and subtrees
// containing <slot> elements (assigned nodes inherit from the slot).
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
			if !f.nthOf && css.SelectorsUseNthOf(r.Selectors) {
				f.nthOf = true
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
			if !f.nthOf && (css.SelectorsUseNthOf(r.Root) || css.SelectorsUseNthOf(r.Limit)) {
				f.nthOf = true
			}
			sc.rules(r.Rules, depth+1)
		case *css.StartingStyleRule:
			sc.rules(r.Rules, depth+1)
		case *css.ImportRule:
			sc.sheet(r.Sheet, depth+1)
		}
	}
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
	all      []*css.RuleFeatureSet
	has      []*css.RuleFeatureSet // the ones using :has()
	full     bool
	anyChild bool // some :has() can flip on any inserted/removed element
	anyMut   bool // some :has() can flip on any mutation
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
		fs.anyChild = fs.anyChild || f.HasAnyChild()
		fs.anyMut = fs.anyMut || f.HasAnyMutation()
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
	r.incr = true
	r.layoutChanged()
	if !r.clean {
		return
	}
	v := r.Doc.Version
	if v != r.acc+1 || r.feat.full || r.fs.full {
		r.clean = false // unexplained bumps in between: full flush
		return
	}
	r.acc = v
	if r.sheetsDirty {
		return // full flush pending anyway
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
// need a full flush.
func (r *Resolver) scanInserted(root *dom.Node) {
	count := 0
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		count++
		if count > 100000 {
			r.clean = false
			return false
		}
		if n.Type != dom.ElementNode {
			return n.Type == dom.DocumentFragmentNode
		}
		switch {
		case sheetNode(n):
			r.sheetsDirty = true
		case r.feat.forms && formNode(n):
			r.clean = false
		}
		return r.clean && !r.sheetsDirty
	})
}

func (r *Resolver) childListChanged(rec *dom.MutationRecord) {
	t := rec.Target
	if t == nil {
		r.clean = false
		return
	}
	if sheetNode(t) {
		r.sheetsDirty = true // <style> text
		return
	}
	elems := false
	addedContent, removedContent := false, false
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
			elems = true
		}
		if content(n) {
			removedContent = true
		}
	}
	if !r.clean || r.sheetsDirty || t.Type != dom.ElementNode && t.Type != dom.DocumentFragmentNode {
		return
	}
	if r.fs.usesHas() && (r.fs.anyChild || r.hasArgNodes(rec.AddedNodes) || r.hasArgNodes(rec.RemovedNodes)) {
		// the inserted or removed elements can flip :has() of t, its
		// ancestors and (sibling arguments) preceding siblings
		r.hasAnchors(t, rec.PreviousSibling)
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
	if r.feat.first || r.feat.sibling {
		for s := next; s != nil && r.clean; s = s.NextSibling {
			r.dropSubtree(s)
		}
	}
	switch {
	case r.feat.nthLast:
		for s := prev; s != nil && r.clean; s = s.PrevSibling {
			r.dropSubtree(s)
		}
	case r.feat.last:
		if !elementAtOrAfter(next) {
			// the change is at the end (only text or comments follow):
			// the previous element sibling was or becomes the last child
			for s := prev; s != nil; s = s.PrevSibling {
				if s.Type == dom.ElementNode {
					r.dropSubtree(s)
					break
				}
			}
		}
		if r.feat.ofType {
			// the nearest preceding sibling of each changed element's
			// type was or becomes the last of its type (wherever the
			// change is: other types may follow)
			r.dropPrevOfType(prev, rec.AddedNodes)
			r.dropPrevOfType(prev, rec.RemovedNodes)
		}
	}
}

// elementAtOrAfter reports whether n or one of its following siblings is
// an element (the DOM siblings of a mutation record may be text or
// comments; :last-child counts elements only).
func elementAtOrAfter(n *dom.Node) bool {
	for ; n != nil; n = n.NextSibling {
		if n.Type == dom.ElementNode {
			return true
		}
	}
	return false
}

// emptyChanged handles a flip of t's :empty state: t's own style changes,
// and so do styles that test it through sibling combinators (:empty + x,
// :empty ~ x) or :nth-child(An+B of :empty) (any sibling: full flush).
func (r *Resolver) emptyChanged(t *dom.Node) {
	if r.feat.nthOf {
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

// dropPrevOfType drops, for each element of nodes, the nearest sibling at
// or before from with the same type (:last-of-type, :only-of-type).
func (r *Resolver) dropPrevOfType(from *dom.Node, nodes []*dom.Node) {
	for _, n := range nodes {
		if n.Type != dom.ElementNode {
			continue
		}
		for s := from; s != nil; s = s.PrevSibling {
			if s.Type == dom.ElementNode && s.LocalName == n.LocalName && s.Namespace == n.Namespace {
				r.dropSubtree(s)
				break
			}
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
		r.sheetsDirty = true
		return
	}
	if r.feat.nthOf || r.feat.forms && formNode(n) {
		r.clean = false
		return
	}
	if n.Namespace == dom.NamespaceHTML && n.LocalName == "slot" || name == "slot" {
		r.clean = false
		return
	}
	fs := &r.fs
	hasArg := false // the change can flip :has() anchors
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
		hasArg = true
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
			if !hasArg && fs.hasArg(func(h *css.FeatureFilter) bool { return h.HasClass(c) || h.HasClass(lc) }) {
				hasArg = true
			}
		})
		r.applyAttrSets(n, "class")
		hasArg = hasArg || fs.hasArg(func(h *css.FeatureFilter) bool { return h.HasAttr("class") })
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
			if !hasArg && fs.hasArg(func(h *css.FeatureFilter) bool { return h.HasID(id) || h.HasID(lid) }) {
				hasArg = true
			}
		}
		r.applyAttrSets(n, "id")
		hasArg = hasArg || fs.hasArg(func(h *css.FeatureFilter) bool { return h.HasAttr("id") })
	default:
		// style, presentational hints, attributes read by the UA sheet:
		// the element itself, plus whatever attribute selectors say
		r.markRestyle(n, false)
		lname := asciiLower(name)
		r.applyAttrSets(n, lname)
		hasArg = fs.hasArg(func(h *css.FeatureFilter) bool { return h.HasAttr(lname) })
	}
	if fs.usesHas() && (hasArg || fs.anyMut) {
		r.hasAnchors(n.Parent, n.PrevSibling)
	}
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
		r.sheetsDirty = true
		return
	}
	if r.fs.usesHas() && r.fs.anyMut {
		r.hasAnchors(p, n.PrevSibling)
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
// invariant above). A <slot> in the subtree forces a full flush: the
// nodes assigned to it inherit from it but live elsewhere.
func (r *Resolver) dropSubtree(n *dom.Node) {
	if r.dropTree(n) {
		r.clean = false
	}
}

// dropTree is dropSubtree; it reports whether a <slot> was dropped.
func (r *Resolver) dropTree(n *dom.Node) (slot bool) {
	dropped := false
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
	n.WalkShadowIncluding(func(x *dom.Node) bool {
		if x.Type != dom.ElementNode {
			return x.Type == dom.DocumentFragmentNode || x.Type == dom.DocumentNode
		}
		if _, ok := r.cache[x]; !ok {
			return false
		}
		if x.LocalName == "slot" && x.Namespace == dom.NamespaceHTML {
			slot = true
		}
		delete(r.cache, x)
		delete(r.pseudo, x)
		dropped = true
		return true
	})
	if dropped {
		r.layoutChanged()
	}
	return slot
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

// ---------------------------------------------------------------------------
// Invalidation sets (css.RuleFeatureSet) and targeted restyles

// NoteState must be called with every change of stored element state
// flags of the resolver's document, synchronously (a
// dom.Document.AddStateObserver observer). With it, :hover, :focus,
// :active, ... changes restyle only the elements whose matched rules
// depend on them; without it every such change drops every cached style.
func (r *Resolver) NoteState(n *dom.Node, changed dom.ElementState) {
	r.incr = true
	if !r.clean {
		return
	}
	v := r.Doc.Version
	if v != r.acc+1 || r.feat.full || r.fs.full {
		r.clean = false
		return
	}
	r.acc = v
	if r.sheetsDirty || n == nil || n.Type != dom.ElementNode {
		return
	}
	if r.feat.nthOf {
		r.clean = false // :nth-child(An+B of S): siblings' indexes can change
		return
	}
	fs := &r.fs
	hasArg := false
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
			hasArg = hasArg || fs.hasArgState(css.StateTargetWithin)
		}
	}
	if fs.usesHas() && (hasArg || fs.anyMut) {
		r.hasAnchors(n.Parent, n.PrevSibling)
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

// hasArgNodes reports whether one of the subtrees has an element whose
// features occur in :has() arguments.
func (r *Resolver) hasArgNodes(nodes []*dom.Node) bool {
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
				if r.matchesFilter(x, f.HasArgFeatures()) {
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

// hasAnchors invalidates the possible :has() anchors affected by a change
// below parent (an element, or nil): parent and its ancestors and, when a
// :has() argument has sibling relations, the preceding siblings of sib
// (inclusive) and of every ancestor.
func (r *Resolver) hasAnchors(parent, sib *dom.Node) {
	sibling := false
	for _, f := range r.fs.has {
		sibling = sibling || f.HasSibling()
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
		for _, f := range r.fs.has {
			if r.matchesFilter(x, f.HasAnchors()) {
				r.applySet(x, f.HasInvalidation())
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
	for a := parent; a != nil && a.Type == dom.ElementNode; a = a.Parent {
		if !check(a) {
			return
		}
		if sibling {
			for s := a.PrevSibling; s != nil; s = s.PrevSibling {
				if !check(s) {
					return
				}
			}
		}
	}
}

// matchesFilter reports whether element x has a feature selected by f.
func (r *Resolver) matchesFilter(x *dom.Node, f *css.FeatureFilter) bool {
	if f.All() {
		return true
	}
	if f.Empty() {
		return false
	}
	q := r.quirks()
	if f.UsesTags() && f.HasTag(asciiLower(x.LocalName)) {
		return true
	}
	if f.UsesIDs() {
		if id := x.ID(); id != "" && (f.HasID(id) || q && f.HasID(asciiLower(id))) {
			return true
		}
	}
	if f.UsesClasses() {
		for _, c := range x.ClassList() {
			if f.HasClass(c) || q && f.HasClass(asciiLower(c)) {
				return true
			}
		}
	}
	if f.UsesAttrs() {
		for i := range x.Attrs {
			if f.HasAttr(asciiLower(x.Attrs[i].Name)) {
				return true
			}
		}
	}
	return false
}

// applySet applies an invalidation set for a feature change on element e.
func (r *Resolver) applySet(e *dom.Node, s *css.InvalidationSet) {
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
	r.applyDesc(e, &s.Desc, s.Pseudo)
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
		r.clean = false // assigned nodes inherit from the slot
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
		cs := r.computeOne(e, parent)
		if it.pseudo {
			// a rule with a pseudo-element depends on the change: its
			// boxes may appear, disappear or change in any way
			delete(r.pseudo, e)
			r.layoutChanged()
		}
		ch := css.DiffStyles(old, cs)
		if ch == 0 {
			continue
		}
		delete(r.pseudo, e) // they inherit from e's style
		r.cache[e] = cs
		if ch&css.StyleInherited != 0 || r.ForcedDark && parent == nil {
			r.dropDescendants(e)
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
		r.clean = false
	}
}

// layoutChanged records a change that may affect layout (Settle).
func (r *Resolver) layoutChanged() {
	r.layoutGen++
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

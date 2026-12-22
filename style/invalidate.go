package style

import (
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
// from a dom.Document observer), each record drops only the styles it
// can affect:
//
//   - inserted and removed subtrees;
//   - the element whose attribute changed, with its subtree (descendant
//     combinators, inheritance);
//   - siblings, depending on the selectors in use: the following
//     siblings for sibling combinators and :first-child/:nth-child/
//     :*-of-type, the preceding ones for :nth-last-*, the previous
//     element sibling for :last-child/:only-child when the change is at
//     the end (appending, as the HTML parser does, invalidates only that
//     one sibling);
//   - the parent when its :empty state flips.
//
// Anything that cannot be scoped falls back to the old full flush: a
// Version bump without a record (element state such as :hover, form
// values, slot assignment, CSSOM edits), several bumps for one record,
// style sheets that use :has(), changes of <style>/<link>/<base>/<meta>
// elements (the sheets are re-collected), form controls when sheets use
// form-state pseudo-classes, and subtrees containing <slot> elements
// (assigned nodes inherit from the slot).
//
// Invariant: a cached element style implies cached styles for its
// flat-tree ancestors (style() computes chains top-down), so a subtree
// walk can stop at the first uncached element.

// selFeatures records which invalidation-relevant selector features the
// style sheets in effect use (conservatively: a substring scan of the
// selector text).
type selFeatures struct {
	has     bool // :has()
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
	f.has = f.has || o.has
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
	if strings.Contains(sel, ":has(") {
		f.has = true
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

const maxScanDepth = 64

func (f *selFeatures) scanRules(rules []css.Rule, depth int) {
	if depth > maxScanDepth {
		f.has = true // give up: full invalidation
		return
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *css.StyleRule:
			f.scanSelector(r.SelectorText)
			if len(r.Rules) > 0 {
				f.scanRules(r.Rules, depth+1)
			}
		case *css.MediaRule:
			f.scanRules(r.Rules, depth+1)
		case *css.SupportsRule:
			f.scanRules(r.Rules, depth+1)
		case *css.LayerBlockRule:
			f.scanRules(r.Rules, depth+1)
		case *css.ContainerRule:
			f.scanRules(r.Rules, depth+1)
		case *css.ScopeRule:
			f.scanSelector(r.RootText)
			f.scanSelector(r.LimitText)
			f.scanRules(r.Rules, depth+1)
		case *css.StartingStyleRule:
			f.scanRules(r.Rules, depth+1)
		case *css.ImportRule:
			if r.Sheet != nil {
				f.scanRules(r.Sheet.Rules, depth+1)
			}
		}
	}
}

func (f *selFeatures) scanSheet(s *css.Stylesheet) {
	if s != nil {
		f.scanRules(s.Rules, 0)
	}
}

var (
	uaFeatOnce sync.Once
	uaFeat     selFeatures
)

// uaFeatures are the features of the UA sheets (fixed).
func uaFeatures() selFeatures {
	uaFeatOnce.Do(func() {
		uaFeat.scanSheet(css.DefaultUAStylesheet())
		uaFeat.scanSheet(css.QuirksUAStylesheet())
	})
	return uaFeat
}

// NoteMutation must be called with every mutation record of the
// resolver's document, synchronously, right after the mutation (from a
// dom.Document observer). It enables incremental invalidation (see the
// comment at the top of invalidate.go); resolvers that never get records
// drop all cached styles on every Doc.Version change.
func (r *Resolver) NoteMutation(rec dom.MutationRecord) {
	r.incr = true
	if !r.clean {
		return
	}
	v := r.Doc.Version
	if v != r.acc+1 || r.feat.has {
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
		r.attrChanged(rec.Target, rec.AttributeName)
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
	if r.feat.empty && t.Type == dom.ElementNode && (addedContent || removedContent) {
		if r.emptyFlipped(t, rec.AddedNodes, addedContent) {
			r.dropSubtree(t)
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
	case r.feat.last && next == nil:
		// the change is at the end: the previous element sibling was or
		// becomes the last child
		for s := prev; s != nil; s = s.PrevSibling {
			if s.Type == dom.ElementNode {
				r.dropSubtree(s)
				break
			}
		}
		if r.feat.ofType {
			// ... and the last sibling of each changed element's type
			r.dropPrevOfType(prev, rec.AddedNodes)
			r.dropPrevOfType(prev, rec.RemovedNodes)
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

func (r *Resolver) attrChanged(n *dom.Node, name string) {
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
	r.dropSubtree(n)
	if r.feat.sibling {
		for s := n.NextSibling; s != nil && r.clean; s = s.NextSibling {
			r.dropSubtree(s)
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
	r.dropSubtree(p)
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
		return true
	})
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

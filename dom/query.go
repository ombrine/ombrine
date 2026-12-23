package dom

import "strings"

// GetElementsByTagName implements getElementsByTagName(qualifiedName)
// (snapshot; see Collection for a live, cached variant).
func (n *Node) GetElementsByTagName(qname string) []*Node {
	return n.collectDesc(TagNameFilter(n.OwnerDocument, qname))
}

// TagNameFilter returns the element filter of getElementsByTagName.
func TagNameFilter(doc *Document, qname string) func(*Node) bool {
	if qname == "*" {
		return func(*Node) bool { return true }
	}
	lower := asciiLower(qname)
	isHTMLDoc := doc != nil && doc.IsHTML
	return func(x *Node) bool {
		if isHTMLDoc && x.Namespace == NamespaceHTML {
			return x.QualifiedName() == lower
		}
		return x.QualifiedName() == qname
	}
}

// GetElementsByTagNameNS implements getElementsByTagNameNS ("*" wildcards).
func (n *Node) GetElementsByTagNameNS(ns, local string) []*Node {
	return n.collectDesc(func(x *Node) bool {
		return (ns == "*" || x.Namespace == ns) && (local == "*" || x.LocalName == local)
	})
}

// GetElementsByClassName implements getElementsByClassName.
func (n *Node) GetElementsByClassName(names string) []*Node {
	return n.collectDesc(ClassNameFilter(n.OwnerDocument, names))
}

// ClassNameFilter returns the element filter of getElementsByClassName.
func ClassNameFilter(doc *Document, names string) func(*Node) bool {
	classes := orderedSetParse(names)
	if len(classes) == 0 {
		return func(*Node) bool { return false }
	}
	quirks := doc != nil && doc.Mode == Quirks
	return func(x *Node) bool {
		have := x.ClassList()
		for _, c := range classes {
			found := false
			for _, h := range have {
				if h == c || quirks && asciiLower(h) == asciiLower(c) {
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
}

func (n *Node) collectDesc(pred func(*Node) bool) []*Node {
	var out []*Node
	poll := NewPoller(n.OwnerDocument)
	n.Descendants(func(x *Node) bool {
		if poll.Tick() {
			return false // interrupted
		}
		if x.Type == ElementNode && pred(x) {
			out = append(out, x)
		}
		return true
	})
	return out
}

// ---------------------------------------------------------------------------
// Selector hook

// Selector is a compiled selector able to match elements.
type Selector interface {
	Match(el *Node) bool
}

// SelectorFunc adapts a function to Selector.
type SelectorFunc func(el *Node) bool

// Match implements Selector.
func (f SelectorFunc) Match(el *Node) bool { return f(el) }

// CompileSelector parses a selector list. It is nil until the engine/webapi
// wires it to the css package (css.ParseSelector + ElementAdapter); the
// error must be a *DOMException SyntaxError for invalid selectors.
// scope is the element for :scope (may be nil). ParseSelectorHook, when
// set, is used instead.
var CompileSelector func(selectors string, scope *Node) (Selector, error)

// ParsedSelector is a parsed selector list that does not depend on the
// :scope element, so that it can be cached per document.
type ParsedSelector interface {
	// Bind returns a matcher for one query whose :scope element is scope
	// (may be nil).
	Bind(scope *Node) Selector
}

// QueryHints may be implemented by the Selector returned by Bind to let
// queries skip the tree walk.
type QueryHints interface {
	// QueryID returns an ID that every element the selector matches
	// carries (compared case-sensitively), or "".
	QueryID() string
}

// ParseSelectorHook parses a selector list for the querySelector family
// (set by the style package). The error must be a *DOMException
// SyntaxError for invalid selectors. Results are cached per document.
var ParseSelectorHook func(selectors string) (ParsedSelector, error)

type selCacheEntry struct {
	p   ParsedSelector
	err error
}

// maxSelCache bounds a document's selector cache (it is cleared when full).
const maxSelCache = 256

// maxCachedSelectorLen is the longest selector text that is cached.
const maxCachedSelectorLen = 1024

func compile(sel string, scope *Node) (Selector, error) {
	if ParseSelectorHook != nil {
		var d *Document
		if scope != nil {
			d = scope.OwnerDocument
		}
		p, err := parseSelectorCached(d, sel)
		if err != nil {
			return nil, err
		}
		return p.Bind(scope), nil
	}
	if CompileSelector == nil {
		return nil, newErr("NotSupportedError", "selector engine not available")
	}
	return CompileSelector(sel, scope)
}

func parseSelectorCached(d *Document, sel string) (ParsedSelector, error) {
	if d == nil || len(sel) > maxCachedSelectorLen {
		return ParseSelectorHook(sel)
	}
	if e, ok := d.selCache[sel]; ok {
		return e.p, e.err
	}
	p, err := ParseSelectorHook(sel)
	if d.selCache == nil || len(d.selCache) >= maxSelCache {
		d.selCache = make(map[string]selCacheEntry)
	}
	d.selCache[sel] = selCacheEntry{p, err}
	return p, err
}

// queryRootDoc returns the document whose ID map covers root's
// descendants: root's node document when root is in its document tree
// (not in a shadow tree or a disconnected subtree), else nil.
func queryRootDoc(root *Node) *Document {
	d := root.OwnerDocument
	if d == nil {
		return nil
	}
	if root.Type == DocumentNode {
		if root == &d.Node {
			return d
		}
		return nil
	}
	if root.Root() != &d.Node {
		return nil
	}
	return d
}

// idCandidate returns, for a selector whose matches all carry one ID, the
// single element of root's subtree that can match (nil if none); ok is
// false when the ID map cannot answer (several elements with that ID, or
// root outside its document tree).
func idCandidate(root *Node, s Selector) (cand *Node, ok bool) {
	h, isH := s.(QueryHints)
	if !isH {
		return nil, false
	}
	id := h.QueryID()
	if id == "" {
		return nil, false
	}
	d := queryRootDoc(root)
	if d == nil {
		return nil, false
	}
	if !d.ids.usable(d) {
		// Building the index costs more than one walk: build it only
		// when a second ID query comes before the next mutation.
		if d.ids.queryMiss != d.Version+1 {
			d.ids.queryMiss = d.Version + 1
			return nil, false
		}
	}
	n, ok := d.ids.unique(d, id)
	if !ok {
		return nil, false
	}
	if n == nil || n == root || !root.IsInclusiveAncestorOf(n) {
		return nil, true
	}
	return n, true
}

// QuerySelector implements ParentNode.querySelector.
func (n *Node) QuerySelector(sel string) (*Node, error) {
	s, err := compile(sel, n)
	if err != nil {
		return nil, err
	}
	if c, ok := idCandidate(n, s); ok {
		if c != nil && s.Match(c) {
			return c, nil
		}
		return nil, nil
	}
	return n.QuerySelectorFunc(s.Match), nil
}

// QuerySelectorAll implements ParentNode.querySelectorAll (static list).
func (n *Node) QuerySelectorAll(sel string) ([]*Node, error) {
	s, err := compile(sel, n)
	if err != nil {
		return nil, err
	}
	if c, ok := idCandidate(n, s); ok {
		if c != nil && s.Match(c) {
			return []*Node{c}, nil
		}
		return nil, nil
	}
	return n.collectDesc(s.Match), nil
}

// Matches implements Element.matches.
func (n *Node) Matches(sel string) (bool, error) {
	s, err := compile(sel, n)
	if err != nil {
		return false, err
	}
	return s.Match(n), nil
}

// Closest implements Element.closest.
func (n *Node) Closest(sel string) (*Node, error) {
	s, err := compile(sel, n)
	if err != nil {
		return nil, err
	}
	for x := n; x != nil && x.Type == ElementNode; x = x.Parent {
		if s.Match(x) {
			return x, nil
		}
	}
	return nil, nil
}

// QuerySelectorFunc returns the first descendant element matching pred.
func (n *Node) QuerySelectorFunc(pred func(*Node) bool) *Node {
	var found *Node
	poll := NewPoller(n.OwnerDocument)
	n.Descendants(func(x *Node) bool {
		if poll.Tick() {
			return false // interrupted
		}
		if x.Type == ElementNode && pred(x) {
			found = x
			return false
		}
		return true
	})
	return found
}

// QuerySelectorAllFunc returns all descendant elements matching pred.
func (n *Node) QuerySelectorAllFunc(pred func(*Node) bool) []*Node { return n.collectDesc(pred) }

// ---------------------------------------------------------------------------
// Live collections

// Collection is a live, lazily recomputed list of nodes (HTMLCollection /
// live NodeList). It caches its items until the document Version changes.
type Collection struct {
	Root *Node
	// Filter selects nodes; nil means "all children of Root".
	Filter func(*Node) bool
	// ChildrenOnly restricts the collection to Root's children (childNodes,
	// children) instead of descendants.
	ChildrenOnly bool
	// IncludeNonElements makes the collection include non-element nodes
	// (childNodes).
	IncludeNonElements bool

	items   []*Node
	version uint64
	valid   bool
	doc     *Document
}

// NewCollection returns a live collection of descendant elements of root
// matching filter.
func NewCollection(root *Node, filter func(*Node) bool) *Collection {
	return &Collection{Root: root, Filter: filter}
}

// ChildNodesCollection returns the live childNodes list of n.
func (n *Node) ChildNodesCollection() *Collection {
	return &Collection{Root: n, ChildrenOnly: true, IncludeNonElements: true}
}

// ChildrenCollection returns the live children (HTMLCollection) of n.
func (n *Node) ChildrenCollection() *Collection {
	return &Collection{Root: n, ChildrenOnly: true}
}

func (c *Collection) refresh() {
	d := c.Root.OwnerDocument
	if c.valid && c.doc == d && c.version == d.Version {
		return
	}
	old := c.items
	c.items = c.items[:0]
	keep := func(x *Node) bool {
		if !c.IncludeNonElements && x.Type != ElementNode {
			return false
		}
		return c.Filter == nil || c.Filter(x)
	}
	if c.ChildrenOnly {
		for x := c.Root.FirstChild; x != nil; x = x.NextSibling {
			if keep(x) {
				c.items = append(c.items, x)
			}
		}
	} else {
		c.Root.Descendants(func(x *Node) bool {
			if keep(x) {
				c.items = append(c.items, x)
			}
			return true
		})
	}
	if len(c.items) < len(old) {
		clear(old[len(c.items):]) // the nodes that left must not stay reachable
	}
	c.doc = d
	c.version = d.Version
	c.valid = true
}

// Len returns the number of items.
func (c *Collection) Len() int { c.refresh(); return len(c.items) }

// Item returns the i-th item or nil.
func (c *Collection) Item(i int) *Node {
	c.refresh()
	if i < 0 || i >= len(c.items) {
		return nil
	}
	return c.items[i]
}

// Items returns a snapshot of the items.
func (c *Collection) Items() []*Node { c.refresh(); return append([]*Node(nil), c.items...) }

// NamedItem implements HTMLCollection.namedItem: first element with id or
// (for HTML elements) name equal to name.
func (c *Collection) NamedItem(name string) *Node {
	if name == "" {
		return nil
	}
	c.refresh()
	for _, x := range c.items {
		if x.Type != ElementNode {
			continue
		}
		if x.ID() == name {
			return x
		}
		if x.Namespace == NamespaceHTML {
			if v, ok := x.getAttrNoNS("name"); ok && v == name {
				return x
			}
		}
	}
	return nil
}

// SupportedNames returns the names supported by NamedItem in order.
func (c *Collection) SupportedNames() []string {
	c.refresh()
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, x := range c.items {
		if x.Type != ElementNode {
			continue
		}
		add(x.ID())
		if x.Namespace == NamespaceHTML {
			add(x.GetAttr("name"))
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Debug dump

// DebugString returns an indented dump of the subtree (for tests/debugging).
func (n *Node) DebugString() string {
	var sb strings.Builder
	depth := map[*Node]int{n: 0}
	n.Walk(func(x *Node) bool {
		d := 0
		if x != n {
			d = depth[x.Parent] + 1
		}
		depth[x] = d
		sb.WriteString(strings.Repeat("  ", d))
		switch x.Type {
		case ElementNode:
			sb.WriteString("<" + x.QualifiedName())
			for _, a := range x.Attrs {
				sb.WriteString(" " + a.QualifiedName() + "=\"" + a.Value + "\"")
			}
			sb.WriteString(">")
		case TextNode, CDATASectionNode:
			sb.WriteString("\"" + x.Data + "\"")
		case CommentNode:
			sb.WriteString("<!-- " + x.Data + " -->")
		default:
			sb.WriteString(x.NodeName())
		}
		sb.WriteString("\n")
		return true
	})
	return sb.String()
}

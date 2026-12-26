package dom

import "strings"

// This file implements the DOM Standard tree mutation algorithms.

func isParentType(n *Node) bool {
	return n.Type == DocumentNode || n.Type == DocumentFragmentNode || n.Type == ElementNode
}

func isInsertableType(n *Node) bool {
	switch n.Type {
	case DocumentFragmentNode, DocumentTypeNode, ElementNode,
		TextNode, CDATASectionNode, CommentNode, ProcessingInstructionNode:
		return true
	}
	return false
}

func hierarchyErr(msg string) error { return newErr("HierarchyRequestError", msg) }

func (n *Node) hasElementChild() bool { return n.FirstElementChild() != nil }

func (n *Node) hasDoctypeChild() bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == DocumentTypeNode {
			return true
		}
	}
	return false
}

func doctypeFollowing(child *Node) bool {
	for c := child.NextSibling; c != nil; c = c.NextSibling {
		if c.Type == DocumentTypeNode {
			return true
		}
	}
	return false
}

func elementPreceding(child *Node) bool {
	for c := child.PrevSibling; c != nil; c = c.PrevSibling {
		if c.Type == ElementNode {
			return true
		}
	}
	return false
}

// EnsurePreInsertValidity implements "ensure pre-insert validity" of node
// into parent before child.
func EnsurePreInsertValidity(node, parent, child *Node) error {
	if node == nil {
		return newErr("TypeError", "node is null")
	}
	if !isParentType(parent) {
		return hierarchyErr("parent cannot have children")
	}
	if node.isHostIncludingInclusiveAncestorOf(parent) {
		return hierarchyErr("the new child is an ancestor of the parent")
	}
	if child != nil && child.Parent != parent {
		return newErr("NotFoundError", "the reference child is not a child of this node")
	}
	if !isInsertableType(node) {
		return hierarchyErr("node cannot be inserted")
	}
	if (node.IsText() && parent.Type == DocumentNode) ||
		(node.Type == DocumentTypeNode && parent.Type != DocumentNode) {
		return hierarchyErr("node cannot be a child of this parent")
	}
	if parent.Type == DocumentNode {
		switch node.Type {
		case DocumentFragmentNode:
			elems := 0
			for c := node.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == ElementNode {
					elems++
				} else if c.IsText() {
					return hierarchyErr("document cannot have text children")
				}
			}
			if elems > 1 {
				return hierarchyErr("document can have only one element child")
			}
			if elems == 1 && (parent.hasElementChild() ||
				(child != nil && (child.Type == DocumentTypeNode || doctypeFollowing(child)))) {
				return hierarchyErr("document can have only one element child")
			}
		case ElementNode:
			if parent.hasElementChild() ||
				(child != nil && (child.Type == DocumentTypeNode || doctypeFollowing(child))) {
				return hierarchyErr("document can have only one element child")
			}
		case DocumentTypeNode:
			if parent.hasDoctypeChild() ||
				(child != nil && elementPreceding(child)) ||
				(child == nil && parent.hasElementChild()) {
				return hierarchyErr("misplaced doctype")
			}
		}
	}
	return nil
}

// preInsert implements "pre-insert".
func (n *Node) preInsert(node, child *Node) error {
	if err := EnsurePreInsertValidity(node, n, child); err != nil {
		return err
	}
	ref := child
	if ref == node {
		ref = node.NextSibling
	}
	return abandoned(n.insert(node, ref, false))
}

// InsertBefore implements Node.insertBefore.
func (n *Node) InsertBefore(node, child *Node) error { return n.preInsert(node, child) }

// AppendChild implements Node.appendChild.
func (n *Node) AppendChild(node *Node) error { return n.preInsert(node, nil) }

// RemoveChild implements Node.removeChild.
func (n *Node) RemoveChild(child *Node) error {
	if child == nil || child.Parent != n {
		return newErr("NotFoundError", "the node to be removed is not a child of this node")
	}
	child.remove(false)
	return nil
}

// Remove implements ChildNode.remove.
func (n *Node) Remove() {
	if n.Parent != nil {
		n.remove(false)
	}
}

// ReplaceChild implements Node.replaceChild(node, child).
func (n *Node) ReplaceChild(node, child *Node) error {
	if node == nil || child == nil {
		return newErr("TypeError", "null argument")
	}
	if !isParentType(n) {
		return hierarchyErr("parent cannot have children")
	}
	if node.isHostIncludingInclusiveAncestorOf(n) {
		return hierarchyErr("the new child is an ancestor of the parent")
	}
	if child.Parent != n {
		return newErr("NotFoundError", "the node to be replaced is not a child of this node")
	}
	if !isInsertableType(node) {
		return hierarchyErr("node cannot be inserted")
	}
	if (node.IsText() && n.Type == DocumentNode) ||
		(node.Type == DocumentTypeNode && n.Type != DocumentNode) {
		return hierarchyErr("node cannot be a child of this parent")
	}
	if n.Type == DocumentNode {
		otherElement := func() bool {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == ElementNode && c != child {
					return true
				}
			}
			return false
		}
		switch node.Type {
		case DocumentFragmentNode:
			elems := 0
			for c := node.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == ElementNode {
					elems++
				} else if c.IsText() {
					return hierarchyErr("document cannot have text children")
				}
			}
			if elems > 1 {
				return hierarchyErr("document can have only one element child")
			}
			if elems == 1 && (otherElement() || doctypeFollowing(child)) {
				return hierarchyErr("document can have only one element child")
			}
		case ElementNode:
			if otherElement() || doctypeFollowing(child) {
				return hierarchyErr("document can have only one element child")
			}
		case DocumentTypeNode:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == DocumentTypeNode && c != child {
					return hierarchyErr("document can have only one doctype")
				}
			}
			if elementPreceding(child) {
				return hierarchyErr("misplaced doctype")
			}
		}
	}
	ref := child.NextSibling
	if ref == node {
		ref = node.NextSibling
	}
	prev := child.PrevSibling
	if prev == node {
		prev = node.PrevSibling
	}
	var removed []*Node
	if child.Parent != nil {
		removed = []*Node{child}
		child.remove(true)
	}
	var added []*Node
	if node.Type == DocumentFragmentNode {
		added = node.ChildNodes()
	} else {
		added = []*Node{node}
	}
	err := n.insert(node, ref, true)
	if err != nil {
		added = nil // nothing was inserted; the removal of child stands
	}
	n.OwnerDocument.queueChildList(n, added, removed, prev, ref)
	return abandoned(err)
}

// replaceAll implements "replace all" with node (may be nil).
func (n *Node) replaceAll(node *Node) error {
	removed := n.ChildNodes()
	var added []*Node
	if node != nil {
		if node.Type == DocumentFragmentNode {
			added = node.ChildNodes()
		} else {
			added = []*Node{node}
		}
	}
	for _, c := range removed {
		c.remove(true)
	}
	var err error
	if node != nil {
		if err = n.insert(node, nil, true); err != nil {
			added = nil
		}
	}
	if len(added) > 0 || len(removed) > 0 {
		n.OwnerDocument.queueChildList(n, added, removed, nil, nil)
	}
	return abandoned(err)
}

// insert implements the DOM "insert" algorithm (no validity checks).
//
// The removal half of the operation (taking the fragment's children out, or
// node out of its old parent when it is moved) delivers a mutation record
// synchronously, and the embedder may run script from it (a not-yet-run
// inline script whose child was removed, the unload handlers of a removed
// frame). That script can re-insert the nodes, move child elsewhere, or put
// the parent inside the node being inserted. As Chromium does after
// CollectChildrenAndRemoveFromOldParent (RecheckNodeInsertionStructuralPrereq),
// the insertion is validated again once the removal is done: linking a node
// that already has a parent or before a child of another parent would
// corrupt the sibling lists (a cycle that turns every later tree walk into
// an endless loop). The error is errInsertAbandoned (callers report success,
// nothing is inserted) or a DOMException.
func (n *Node) insert(node, child *Node, suppress bool) error {
	if node.Type != DocumentFragmentNode {
		return n.insertSingle(node, child, suppress)
	}
	doc := n.OwnerDocument
	nodes := node.ChildNodes()
	if len(nodes) == 0 {
		return nil
	}
	for _, c := range nodes {
		c.remove(true)
	}
	node.OwnerDocument.queueChildList(node, nil, nodes, nil, nil)
	if err := n.recheckInsert(nodes, child); err != nil {
		return err
	}
	doc = n.OwnerDocument
	if child != nil && len(doc.ranges) > 0 {
		doc.rangesInsert(n, child.Index(), len(nodes))
	}
	prev := n.LastChild
	if child != nil {
		prev = child.PrevSibling
	}
	for _, c := range nodes {
		// c has no parent now, so adopt removes nothing and delivers no
		// record: no script runs between the re-validation and the last
		// link (custom element reactions are only enqueued).
		doc.adopt(c)
		if c.Parent != nil || (child != nil && child.Parent != n) {
			continue // unreachable, kept as a backstop against cycles
		}
		n.link(c, child)
		doc.baseTreeChanged(c)
		optionListChanged(n, c)
		slotInsertionSteps(n, c)
	}
	doc.bump()
	if (doc.CustomElements != nil || doc.ceDefsAnywhere) && doc.ceAny {
		var cands []*Node
		for _, c := range nodes {
			if c.Parent == n && hasCECandidate(c, false) {
				cands = append(cands, c)
			}
		}
		if len(cands) > 0 && n.IsConnected() {
			for _, c := range cands {
				ceConnected(doc, c)
			}
		}
	}
	if !suppress {
		doc.queueChildList(n, nodes, nil, prev, child)
	}
	return nil
}

// insertSingle is the single-node path of insert; it avoids allocating a
// one-element []*Node slice when no mutation observers are registered.
func (n *Node) insertSingle(node, child *Node, suppress bool) error {
	doc := n.OwnerDocument
	shifted := false
	if child != nil && len(doc.ranges) > 0 {
		doc.rangesInsert(n, child.Index(), 1)
		shifted = true
	}
	prev := n.LastChild
	if child != nil {
		prev = child.PrevSibling
	}
	if node.Parent != nil {
		// "adopt" step 2: remove node from its old parent. Done here rather
		// than inside adopt so that the insertion can be re-validated
		// before anything is linked.
		node.remove(false)
		one := [1]*Node{node}
		if err := n.recheckInsert(one[:], child); err != nil {
			if shifted {
				n.OwnerDocument.rangesClamp(n)
			}
			return err
		}
		doc = n.OwnerDocument
		if prev != nil && prev != node && prev.Parent != n {
			// script moved the previous sibling: describe the current one
			prev = n.LastChild
			if child != nil {
				prev = child.PrevSibling
			}
		}
	}
	if node.OwnerDocument != doc {
		doc.adopt(node)
	}
	if node.Parent == nil && (child == nil || child.Parent == n) {
		n.link(node, child)
		doc.baseTreeChanged(node)
		optionListChanged(n, node)
		slotInsertionSteps(n, node)
	}
	doc.bump()
	if (doc.CustomElements != nil || doc.ceDefsAnywhere) && doc.ceAny {
		if node.Parent == n && hasCECandidate(node, false) && n.IsConnected() {
			ceConnected(doc, node)
		}
	}
	if !suppress {
		doc.queueChildAdded(n, node, prev, child)
	}
	return nil
}

// errInsertAbandoned reports an insertion given up because script that ran
// during its removal half inserted one of the nodes somewhere else. Like
// Chromium (and Firefox), the DOM methods do not throw for it: the node
// simply stays where the script put it.
var errInsertAbandoned = newErr("HierarchyRequestError", "the node was inserted elsewhere while it was being moved")

// abandoned maps errInsertAbandoned to success for the DOM methods.
func abandoned(err error) error {
	if err == errInsertAbandoned {
		return nil
	}
	return err
}

// recheckInsert re-validates the insertion of nodes (all removed from their
// old parents) into n before child, after script may have run (see insert).
func (n *Node) recheckInsert(nodes []*Node, child *Node) error {
	for _, c := range nodes {
		if c.Parent != nil {
			return errInsertAbandoned
		}
	}
	if n.Type == DocumentNode {
		// the document's doctype and element child may have changed
		for _, c := range nodes {
			switch c.Type {
			case ElementNode:
				if n.hasElementChild() ||
					(child != nil && child.Parent == n && (child.Type == DocumentTypeNode || doctypeFollowing(child))) {
					return hierarchyErr("document can have only one element child")
				}
			case DocumentTypeNode:
				if n.hasDoctypeChild() ||
					(child != nil && child.Parent == n && elementPreceding(child)) ||
					(child == nil && n.hasElementChild()) {
					return hierarchyErr("misplaced doctype")
				}
			}
		}
	} else {
		// The nodes have no parent, so one of them can only be a
		// host-including inclusive ancestor of n by being the root of
		// n's host-including chain.
		root := n
		for {
			if root.Parent != nil {
				root = root.Parent
			} else if root.Type == DocumentFragmentNode && root.Host != nil {
				root = root.Host
			} else {
				break
			}
		}
		for _, c := range nodes {
			if c == root {
				return hierarchyErr("the new child is an ancestor of the parent")
			}
		}
	}
	if child != nil && child.Parent != n {
		return newErr("NotFoundError", "the reference child is no longer a child of this node")
	}
	return nil
}

// rangesClamp keeps the live ranges' offsets in n within its length after
// an insertion that shifted them was abandoned.
func (d *Document) rangesClamp(n *Node) {
	if len(d.ranges) == 0 {
		return
	}
	l := n.Length()
	d.eachRange(func(r *Range) {
		if r.startNode == n && r.startOffset > l {
			r.startOffset = l
		}
		if r.endNode == n && r.endOffset > l {
			r.endOffset = l
		}
	})
}

// link inserts c (which has no parent) into n before child (nil = append).
func (n *Node) link(c, child *Node) {
	c.Parent = n
	if child == nil {
		c.PrevSibling = n.LastChild
		c.NextSibling = nil
		if n.LastChild != nil {
			n.LastChild.NextSibling = c
		} else {
			n.FirstChild = c
		}
		n.LastChild = c
		return
	}
	c.NextSibling = child
	c.PrevSibling = child.PrevSibling
	if child.PrevSibling != nil {
		child.PrevSibling.NextSibling = c
	} else {
		n.FirstChild = c
	}
	child.PrevSibling = c
}

func (n *Node) unlink() {
	p := n.Parent
	if n.PrevSibling != nil {
		n.PrevSibling.NextSibling = n.NextSibling
	} else {
		p.FirstChild = n.NextSibling
	}
	if n.NextSibling != nil {
		n.NextSibling.PrevSibling = n.PrevSibling
	} else {
		p.LastChild = n.PrevSibling
	}
	n.Parent, n.PrevSibling, n.NextSibling = nil, nil, nil
}

// appendChildFast appends c (which must have no parent and the same node
// document) without checks, records or adoption. Used when building fresh
// subtrees (clones, createHTMLDocument).
func (n *Node) appendChildFast(c *Node) {
	n.link(c, nil)
	n.OwnerDocument.baseTreeChanged(c)
	n.OwnerDocument.bump()
}

// remove implements the DOM "remove" algorithm.
func (n *Node) remove(suppress bool) {
	parent := n.Parent
	if parent == nil {
		return
	}
	doc := parent.OwnerDocument
	if len(doc.ranges) > 0 {
		doc.rangesRemove(n, parent, n.Index())
	}
	if len(doc.iterators) > 0 {
		doc.iteratorsPreRemove(n)
	}
	prev, next := n.PrevSibling, n.NextSibling
	wasConnected := (doc.CustomElements != nil || doc.ceDefsAnywhere) && doc.ceAny && hasCECandidate(n, true) && parent.IsConnected()
	n.unlink()
	doc.baseTreeChanged(n)
	optionListChanged(parent, n)
	slotRemovalSteps(parent, n)
	doc.removedSubtreeState(n, parent)
	doc.bump()
	if wasConnected {
		ceDisconnected(doc, n)
	}
	if !suppress {
		doc.queueChildRemoved(parent, n, prev, next)
	}
}

// adopt implements "adopt node into document". The removal from the old
// parent delivers a record that may run script; if that script inserted
// node somewhere again, the adoption is refused (as Chromium's
// Document::adoptNode does): changing the node document of a subtree that
// sits in another document's tree would break the tree invariants.
func (d *Document) adopt(node *Node) error {
	if node.Parent != nil {
		node.remove(false)
		if node.Parent != nil {
			return hierarchyErr("unable to remove the node from its original parent")
		}
	}
	old := node.OwnerDocument
	if old == d {
		return nil
	}
	if old != nil && old.inertAttr {
		d.inertAttr = true // (toplayer.go)
	}
	var customs []*Node
	node.WalkShadowIncluding(func(x *Node) bool {
		x.OwnerDocument = d
		if x.rare != nil && x.rare.shadow != nil {
			d.hasShadowRoots = true
		}
		if x.rare != nil && x.rare.ce != nil {
			d.ceAny = true
		}
		if x.Type == ElementNode && x.CEState() == CECustom {
			customs = append(customs, x)
			d.ceDefsAnywhere = true
		}
		if x.Type == ElementNode && x.LocalName == "base" && x.Namespace == NamespaceHTML {
			d.hasBase = true
		}
		if x.TemplateContent != nil {
			owner := d.templateContentsOwner()
			x.TemplateContent.Walk(func(y *Node) bool {
				y.OwnerDocument = owner
				if y.rare != nil && y.rare.ce != nil {
					owner.ceAny = true
				}
				return true
			})
		}
		return true
	})
	if old != nil {
		old.bump()
		// Live ranges inside the adopted (detached) subtree now live in d's
		// tree: d's mutations must update them (lab fuzz finding: a range
		// left registered with old ended up spanning two trees).
		if len(old.ranges) > 0 {
			var moved []*Range
			old.eachRange(func(r *Range) {
				if node.IsShadowIncludingInclusiveAncestorOf(r.startNode) || node.IsShadowIncludingInclusiveAncestorOf(r.endNode) {
					moved = append(moved, r)
				}
			})
			for _, r := range moved {
				r.doc = d
				d.registerRange(r)
			}
		}
	}
	d.bump()
	if len(customs) > 0 {
		for _, x := range customs {
			if h := ceHooks(x, old); h != nil {
				h.Adopted(x, old, d)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ParentNode / ChildNode mixins.
//
// Items are *Node or string values (strings become Text nodes), as in the
// JS variadic (Node or DOMString) arguments.

func (n *Node) convertNodes(items []any) (*Node, error) {
	doc := n.OwnerDocument
	nodes := make([]*Node, 0, len(items))
	for _, it := range items {
		switch v := it.(type) {
		case *Node:
			if v == nil {
				return nil, newErr("TypeError", "null node")
			}
			nodes = append(nodes, v)
		case string:
			nodes = append(nodes, doc.CreateTextNode(v))
		default:
			return nil, newErr("TypeError", "argument is not a Node or string")
		}
	}
	if len(nodes) == 1 {
		return nodes[0], nil
	}
	frag := doc.CreateDocumentFragment()
	for _, c := range nodes {
		if err := frag.AppendChild(c); err != nil {
			return nil, err
		}
	}
	return frag, nil
}

func containsNode(items []any, x *Node) bool {
	for _, it := range items {
		if v, ok := it.(*Node); ok && v == x {
			return true
		}
	}
	return false
}

// Prepend implements ParentNode.prepend.
func (n *Node) Prepend(items ...any) error {
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	return n.preInsert(node, n.FirstChild)
}

// Append implements ParentNode.append.
func (n *Node) Append(items ...any) error {
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	return n.preInsert(node, nil)
}

// ReplaceChildren implements ParentNode.replaceChildren.
func (n *Node) ReplaceChildren(items ...any) error {
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	if err := EnsurePreInsertValidity(node, n, nil); err != nil {
		return err
	}
	return n.replaceAll(node)
}

// Before implements ChildNode.before.
func (n *Node) Before(items ...any) error {
	parent := n.Parent
	if parent == nil {
		return nil
	}
	viablePrev := n.PrevSibling
	for viablePrev != nil && containsNode(items, viablePrev) {
		viablePrev = viablePrev.PrevSibling
	}
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	var ref *Node
	if viablePrev == nil {
		ref = parent.FirstChild
	} else {
		ref = viablePrev.NextSibling
	}
	return parent.preInsert(node, ref)
}

// After implements ChildNode.after.
func (n *Node) After(items ...any) error {
	parent := n.Parent
	if parent == nil {
		return nil
	}
	viableNext := n.NextSibling
	for viableNext != nil && containsNode(items, viableNext) {
		viableNext = viableNext.NextSibling
	}
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	return parent.preInsert(node, viableNext)
}

// ReplaceWith implements ChildNode.replaceWith.
func (n *Node) ReplaceWith(items ...any) error {
	parent := n.Parent
	if parent == nil {
		return nil
	}
	viableNext := n.NextSibling
	for viableNext != nil && containsNode(items, viableNext) {
		viableNext = viableNext.NextSibling
	}
	node, err := n.convertNodes(items)
	if err != nil {
		return err
	}
	if n.Parent == parent {
		return parent.ReplaceChild(node, n)
	}
	return parent.preInsert(node, viableNext)
}

// InsertAdjacent implements insertAdjacentElement/insertAdjacentText's
// "insert adjacent" with where = beforebegin/afterbegin/beforeend/afterend
// (ASCII case-insensitive). It returns false if nothing was inserted
// (beforebegin/afterend without a parent).
func (n *Node) InsertAdjacent(where string, node *Node) (bool, error) {
	switch asciiLower(where) {
	case "beforebegin":
		if n.Parent == nil {
			return false, nil
		}
		return true, n.Parent.preInsert(node, n)
	case "afterbegin":
		return true, n.preInsert(node, n.FirstChild)
	case "beforeend":
		return true, n.preInsert(node, nil)
	case "afterend":
		if n.Parent == nil {
			return false, nil
		}
		return true, n.Parent.preInsert(node, n.NextSibling)
	}
	return false, newErr("SyntaxError", "invalid position "+where)
}

// ---------------------------------------------------------------------------
// Normalize

// Normalize implements Node.normalize.
func (n *Node) Normalize() {
	doc := n.OwnerDocument
	var texts []*Node
	n.Descendants(func(x *Node) bool {
		if x.Type == TextNode {
			texts = append(texts, x)
		}
		return true
	})
	poll := NewPoller(doc)
	for _, node := range texts {
		if poll.Tick() {
			return // interrupted: every merge so far is complete
		}
		if node.Parent == nil && node != n {
			// already merged into a previous node and removed
			continue
		}
		length := node.Length()
		if length == 0 {
			node.remove(false)
			continue
		}
		// (a strings.Builder: += was quadratic for many adjacent nodes)
		var sb strings.Builder
		for c := node.NextSibling; c != nil && c.Type == TextNode; c = c.NextSibling {
			sb.WriteString(c.Data)
		}
		data := sb.String()
		if data == "" {
			// may still have empty contiguous text nodes to remove
			if node.NextSibling == nil || node.NextSibling.Type != TextNode {
				continue
			}
		}
		node.ReplaceData(length, 0, data)
		cur := node.NextSibling
		for cur != nil && cur.Type == TextNode {
			if len(doc.ranges) > 0 {
				doc.rangesMerge(node, cur, length)
			}
			length += cur.Length()
			cur = cur.NextSibling
		}
		for c := node.NextSibling; c != nil && c.Type == TextNode; {
			next := c.NextSibling
			c.remove(false)
			if next != nil && next.PrevSibling != node {
				break // script run by the removal record moved things around
			}
			c = next
		}
	}
}

// ---------------------------------------------------------------------------
// Clone

// CloneNode implements Node.cloneNode.
func (n *Node) CloneNode(deep bool) (*Node, error) {
	if n.IsShadowRoot() {
		return nil, newErr("NotSupportedError", "shadow roots cannot be cloned")
	}
	return cloneNode(n, nil, deep, nil), nil
}

// Clone is CloneNode without the error result.
func (n *Node) Clone(deep bool) *Node { return cloneNode(n, nil, deep, nil) }

func cloneSingle(n *Node, doc *Document) *Node {
	var c *Node
	switch n.Type {
	case DocumentNode:
		od := n.OwnerDocument
		nd := NewDocument()
		nd.URL = od.URL
		nd.ContentType = od.ContentType
		nd.IsHTML = od.IsHTML
		nd.Mode = od.Mode
		nd.CharacterSet = od.CharacterSet
		nd.SetBudget(od.budget)
		return &nd.Node
	case ElementNode:
		c = doc.NewElementPrefix(n.Namespace, n.Prefix, n.LocalName)
		if len(n.Attrs) > 0 {
			c.Attrs = append([]Attr(nil), n.Attrs...)
			doc.charge(0, attrsWeight(c.Attrs)) // budget.go
			if n.OwnerDocument != nil && n.OwnerDocument.inertAttr {
				doc.inertAttr = true // (toplayer.go)
			}
		}
		// cloning steps
		if n.rare != nil {
			if n.rare.form != nil {
				f := *n.rare.form
				c.rareData().form = &f
			}
			if n.rare.scriptAlreadyStarted {
				c.rareData().scriptAlreadyStarted = true
			}
			if is := n.IsValue(); is != "" {
				c.SetIsValue(is)
			}
		}
		if c.CEState() != CEUncustomized && doc.CustomElements != nil {
			doc.CustomElements.Cloned(c)
		}
	default:
		c = doc.newNode(n.Type)
		c.Data = n.Data
		c.Target = n.Target
		c.Name = n.Name
		c.PublicID = n.PublicID
		c.SystemID = n.SystemID
		doc.charge(0, int64(len(c.Data)+len(c.Target)+len(c.Name)+len(c.PublicID)+len(c.SystemID))) // budget.go
	}
	return c
}

// maxCloneTemplateDepth bounds nested <template> cloning recursion.
const maxCloneTemplateDepth = 512

// cloneNode implements "clone a node". doc nil means n's node document.
// The deep clone is iterative so that very deep trees cannot overflow the stack.
func cloneNode(n *Node, doc *Document, deep bool, _ *Node) *Node {
	if doc == nil {
		doc = n.OwnerDocument
	}
	root := cloneSingle(n, doc)
	if n.Type == DocumentNode {
		doc = root.OwnerDocument
	}
	if n.TemplateContent != nil && deep && root.TemplateContent != nil {
		cloneChildrenInto(n.TemplateContent, root.TemplateContent, root.TemplateContent.OwnerDocument, 0, 1)
	}
	cloneShadowInto(n, root, doc, 0, 0)
	if !deep {
		return root
	}
	cloneChildrenInto(n, root, doc, 0, 0)
	return root
}

// cloneShadowInto clones src's shadow root into dst if it is clonable.
// shadowDepth bounds recursion explicitly because dst is not yet linked into
// its parent tree when called from cloneChildrenInto (so dst.ShadowDepth() is 0).
func cloneShadowInto(src, dst *Node, doc *Document, shadowDepth, tplDepth int) {
	if shadowDepth >= MaxShadowDepth {
		return
	}
	sr := src.ShadowRoot()
	if sr == nil || dst.Type != ElementNode {
		return
	}
	s := sr.rare.shadow
	if !s.Clonable {
		return
	}
	nsr, err := dst.AttachShadow(ShadowRootInit{Mode: s.Mode, DelegatesFocus: s.DelegatesFocus,
		SlotAssignment: s.SlotAssignment, Clonable: true, Serializable: s.Serializable})
	if err != nil {
		return
	}
	nsr.rare.shadow.Declarative = s.Declarative
	cloneChildrenInto(sr, nsr, doc, shadowDepth+1, tplDepth)
	if nsr.FirstChild != nil {
		assignSlottablesForTree(nsr)
	}
}

func cloneChildrenInto(src, dstRoot *Node, doc *Document, shadowDepth, tplDepth int) {
	x := src.FirstChild
	dst := dstRoot
	poll := NewPoller(src.OwnerDocument)
	for x != nil {
		if poll.Tick() || doc.BudgetExceeded() {
			break // interrupted or over the DOM budget: the clone so far is a well-formed partial tree
		}
		c := cloneSingle(x, doc)
		if x.TemplateContent != nil && c.TemplateContent != nil && tplDepth < maxCloneTemplateDepth {
			cloneChildrenInto(x.TemplateContent, c.TemplateContent, c.TemplateContent.OwnerDocument, shadowDepth, tplDepth+1)
		}
		cloneShadowInto(x, c, doc, shadowDepth, tplDepth)
		dst.link(c, nil)
		if dst.rare != nil && dst.rare.shadowRoot != nil && c.IsSlottable() {
			assignASlot(c)
		}
		if x.FirstChild != nil {
			x = x.FirstChild
			dst = c
			continue
		}
		for x != src && x.NextSibling == nil {
			x = x.Parent
			dst = dst.Parent
		}
		if x == src {
			break
		}
		x = x.NextSibling
	}
	doc.bump()
}

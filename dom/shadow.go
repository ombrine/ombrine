package dom

import (
	"iter"
	"slices"
)

// This file implements shadow trees (DOM Standard §4.2.2 and §4.8): shadow
// roots, slots and slottables, slot assignment, the composed/flat tree and
// shadow-including traversal.
//
// A ShadowRoot is a DocumentFragment node whose Host field points to its
// host element and whose Shadow() data is non-nil. It is not a child of the
// host: host.ShadowRoot() returns it and tree walks (Walk, Descendants,
// FirstChild/NextSibling) never enter it. Use WalkShadowIncluding or
// FlatTreeChildren to cross shadow boundaries.

// ShadowRootMode is a shadow root's mode.
type ShadowRootMode uint8

const (
	ShadowOpen ShadowRootMode = iota
	ShadowClosed
)

func (m ShadowRootMode) String() string {
	if m == ShadowClosed {
		return "closed"
	}
	return "open"
}

// SlotAssignmentMode is a shadow root's slot assignment.
type SlotAssignmentMode uint8

const (
	SlotNamed SlotAssignmentMode = iota
	SlotManual
)

func (m SlotAssignmentMode) String() string {
	if m == SlotManual {
		return "manual"
	}
	return "named"
}

// MaxShadowDepth bounds the nesting of shadow trees (a host inside a shadow
// tree inside a shadow tree ...). attachShadow fails with NotSupportedError
// beyond it, which keeps every shadow-crossing algorithm's recursion bounded.
const MaxShadowDepth = 128

// ShadowRoot holds the shadow-root-specific state of a shadow root node.
// The fields mirror the DOM Standard's shadow root concepts; other packages
// may read them. Change them only through dom/webapi APIs.
type ShadowRoot struct {
	Host                        *Node
	Mode                        ShadowRootMode
	DelegatesFocus              bool
	SlotAssignment              SlotAssignmentMode
	Clonable                    bool
	Serializable                bool
	Declarative                 bool
	AvailableToElementInternals bool

	slotGen  uint64           // bumped when the set/order/names of slots may have changed
	cacheGen uint64           // slotGen the cache below corresponds to (0 = invalid)
	byName   map[string]*Node // first slot in tree order per name
}

// ShadowRootInit is the attachShadow() dictionary.
type ShadowRootInit struct {
	Mode           ShadowRootMode
	DelegatesFocus bool
	SlotAssignment SlotAssignmentMode
	Clonable       bool
	Serializable   bool
}

type slotData struct {
	assigned []*Node // assigned nodes
	manual   []*Node // manually assigned nodes
	signaled bool    // in the document's signal slots list
}

// Shadow returns the shadow root data if n is a shadow root, else nil.
func (n *Node) Shadow() *ShadowRoot {
	if n == nil || n.rare == nil {
		return nil
	}
	return n.rare.shadow
}

// IsShadowRoot reports whether n is a shadow root.
func (n *Node) IsShadowRoot() bool { return n.Shadow() != nil }

// ShadowRoot returns the shadow root attached to element n (regardless of
// its mode), or nil. The JS shadowRoot getter must hide closed roots.
func (n *Node) ShadowRoot() *Node {
	if n == nil || n.rare == nil {
		return nil
	}
	return n.rare.shadowRoot
}

// IsShadowHost reports whether n has a shadow root.
func (n *Node) IsShadowHost() bool { return n.ShadowRoot() != nil }

// ShadowHost returns the host of a shadow root node (nil otherwise).
func (n *Node) ShadowHost() *Node {
	if s := n.Shadow(); s != nil {
		return s.Host
	}
	return nil
}

// ContainingShadowRoot returns the shadow root n is in (n's root, if that is
// a shadow root), or nil.
func (n *Node) ContainingShadowRoot() *Node {
	d := n.OwnerDocument
	if d != nil && !d.hasShadowRoots {
		return nil // no shadow root was ever attached in this document
	}
	if d != nil && d.scopeHint.node != nil && d.scopeHint.version == d.Version {
		if h := &d.scopeHint; n == h.node {
			return h.scope
		} else if n.Parent == h.node {
			h.node = n
			return h.scope
		}
	}
	r := n.Root()
	if r.IsShadowRoot() {
		return r
	}
	return nil
}

// scopeHint caches the containing shadow root of one node during a
// read-only top-down pass (SetScopeHint), so that the query for each
// child is O(1) instead of a walk to the root: style resolution asks for
// the tree scope of every element of a chain, which made getComputedStyle
// O(depth^2) on deep trees.
type scopeHint struct {
	node, scope *Node
	version     uint64
}

// SetScopeHint tells ContainingShadowRoot that n is in no tree mutation
// will happen until ClearScopeHint (the hint is also void after any
// Version bump). It computes n's containing shadow root once; queries for
// n and then for each child of the last node answered follow the hint.
func (d *Document) SetScopeHint(n *Node) {
	if d == nil || n == nil || !d.hasShadowRoots {
		return
	}
	d.scopeHint = scopeHint{}
	sr := n.ContainingShadowRoot()
	d.scopeHint = scopeHint{node: n, scope: sr, version: d.Version}
}

// ClearScopeHint ends a SetScopeHint pass.
func (d *Document) ClearScopeHint() {
	if d != nil {
		d.scopeHint = scopeHint{}
	}
}

// IsValidShadowHostName reports whether an HTML element with this local name
// may host a shadow root (besides valid custom element names).
func IsValidShadowHostName(local string) bool {
	switch local {
	case "article", "aside", "blockquote", "body", "div", "footer", "h1", "h2", "h3",
		"h4", "h5", "h6", "header", "main", "nav", "p", "section", "span":
		return true
	}
	return false
}

// ShadowDepth returns the number of shadow roots among n's shadow-including
// ancestors (0 for nodes in a document or plain fragment tree).
func (n *Node) ShadowDepth() int {
	d := 0
	for r := n.Root(); r.IsShadowRoot() && d <= MaxShadowDepth+1; r = r.rare.shadow.Host.Root() {
		d++
	}
	return d
}

// AttachShadow implements "attach a shadow root" (attachShadow without the
// custom element definition checks, which webapi performs). It returns the
// shadow root node.
func (n *Node) AttachShadow(init ShadowRootInit) (*Node, error) {
	if n.Type != ElementNode || n.Namespace != NamespaceHTML {
		return nil, newErr("NotSupportedError", "this element does not support attachShadow")
	}
	if !IsValidCustomElementName(n.LocalName) && !IsValidShadowHostName(n.LocalName) {
		return nil, newErr("NotSupportedError", "this element does not support attachShadow")
	}
	if sr := n.ShadowRoot(); sr != nil {
		s := sr.rare.shadow
		if s.Declarative && s.Mode == init.Mode {
			sr.replaceAll(nil)
			s.Declarative = false
			return sr, nil
		}
		return nil, newErr("NotSupportedError", "Shadow root cannot be created on a host which already hosts a shadow tree.")
	}
	if n.ShadowDepth() >= MaxShadowDepth {
		return nil, newErr("NotSupportedError", "shadow trees are nested too deeply")
	}
	doc := n.OwnerDocument
	sr := doc.newNode(DocumentFragmentNode)
	sr.Host = n
	sr.rareData().shadow = &ShadowRoot{
		Host:           n,
		Mode:           init.Mode,
		DelegatesFocus: init.DelegatesFocus,
		SlotAssignment: init.SlotAssignment,
		Clonable:       init.Clonable,
		Serializable:   init.Serializable,
		slotGen:        1,
	}
	n.rareData().shadowRoot = sr
	doc.hasShadowRoots = true
	if !doc.notifyState(n, StateFlatTree) {
		doc.bumpUnrecorded()
	}
	return sr, nil
}

// HasShadowRoots reports whether a shadow root was ever attached to an
// element of this document (lets style skip shadow-tree scans).
func (d *Document) HasShadowRoots() bool { return d.hasShadowRoots }

// ---------------------------------------------------------------------------
// Shadow-including tree relations

// maxShadowWalk bounds shadow-host ancestor walks against cycles even
// when detached shadow trees are composed deeper than MaxShadowDepth.
const maxShadowWalk = 1 << 20

// ShadowIncludingRoot returns n's shadow-including root: the root of n's
// tree, or, if that is a shadow root, its host's shadow-including root.
func (n *Node) ShadowIncludingRoot() *Node {
	r := n.Root()
	for i := 0; r.IsShadowRoot() && i < maxShadowWalk; i++ {
		r = r.rare.shadow.Host.Root()
	}
	return r
}

// GetRootNode implements Node.getRootNode({composed}).
func (n *Node) GetRootNode(composed bool) *Node {
	if composed {
		return n.ShadowIncludingRoot()
	}
	return n.Root()
}

// ShadowIncludingParent returns n's parent, or the host if n is a shadow root.
func (n *Node) ShadowIncludingParent() *Node {
	if n.Parent != nil {
		return n.Parent
	}
	if s := n.Shadow(); s != nil {
		return s.Host
	}
	return nil
}

// IsShadowIncludingInclusiveAncestorOf reports whether n is other or one of
// other's shadow-including ancestors.
func (n *Node) IsShadowIncludingInclusiveAncestorOf(other *Node) bool {
	for x, i := other, 0; x != nil && i < 1<<24; i++ {
		if x == n {
			return true
		}
		x = x.ShadowIncludingParent()
	}
	return false
}

// rootChain returns the roots of the trees n is a shadow-including
// descendant of, innermost first (n's root, its host's root, ...).
func rootChain(n *Node, buf []*Node) []*Node {
	r := n.Root()
	buf = append(buf, r)
	for i := 0; r.IsShadowRoot() && i < maxShadowWalk; i++ {
		r = r.rare.shadow.Host.Root()
		buf = append(buf, r)
	}
	return buf
}

// Retarget implements "retarget A against B": A itself, unless A is in a
// shadow tree that does not contain B, in which case A's host is retargeted.
func Retarget(a, b *Node) *Node {
	if a == nil {
		return nil
	}
	var chain []*Node
	var chainSet map[*Node]struct{}
	for i := 0; i < maxShadowWalk; i++ {
		r := a.Root()
		if !r.IsShadowRoot() {
			return a
		}
		if b != nil {
			if chain == nil {
				chain = rootChain(b, make([]*Node, 0, 4))
				if len(chain) > 16 {
					chainSet = make(map[*Node]struct{}, len(chain))
					for _, c := range chain {
						chainSet[c] = struct{}{}
					}
				}
			}
			if chainSet != nil {
				if _, ok := chainSet[r]; ok {
					return a
				}
			} else {
				for _, c := range chain {
					if c == r {
						return a
					}
				}
			}
		}
		a = r.rare.shadow.Host
	}
	return a
}

// WalkShadowIncluding visits n and its shadow-including descendants in
// shadow-including tree order (an element's shadow root and its tree come
// before the element's children). Shadow roots are visited too. If fn
// returns false, the node's children (and shadow root) are skipped. The walk
// is iterative.
func (n *Node) WalkShadowIncluding(fn func(*Node) bool) {
	if n == nil {
		return
	}
	sr := n.ShadowRoot()
	if n.FirstChild == nil && sr == nil {
		fn(n)
		return
	}
	var buf [16]*Node
	stack := buf[:0]
	if fn(n) {
		for c := n.LastChild; c != nil; c = c.PrevSibling {
			stack = append(stack, c)
		}
		if sr != nil {
			stack = append(stack, sr)
		}
	}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !fn(x) {
			continue
		}
		for c := x.LastChild; c != nil; c = c.PrevSibling {
			stack = append(stack, c)
		}
		if xsr := x.ShadowRoot(); xsr != nil {
			stack = append(stack, xsr)
		}
	}
}

// ---------------------------------------------------------------------------
// Slots and slottables

// IsSlot reports whether n is an HTML slot element.
func (n *Node) IsSlot() bool { return n.IsHTMLElement("slot") }

// IsSlottable reports whether n is an element or a Text node.
func (n *Node) IsSlottable() bool {
	return n != nil && (n.Type == ElementNode || n.Type == TextNode)
}

func (n *Node) slotData() *slotData {
	r := n.rareData()
	if r.slot == nil {
		r.slot = &slotData{}
	}
	return r.slot
}

// SlotName returns a slot's name (its name attribute).
func (n *Node) SlotName() string { v, _ := n.getAttrNoNS("name"); return v }

// SlottableName returns a slottable's name (an element's slot attribute; ""
// for text).
func (n *Node) SlottableName() string {
	if n.Type != ElementNode {
		return ""
	}
	v, _ := n.getAttrNoNS("slot")
	return v
}

// AssignedSlot returns the slot n is assigned to (regardless of the shadow
// root's mode), or nil. The JS assignedSlot getter uses AssignedSlotOpen.
func (n *Node) AssignedSlot() *Node {
	if n == nil || n.rare == nil {
		return nil
	}
	return n.rare.assignedSlot
}

// AssignedSlotOpen implements Slottable.assignedSlot: find a slot with the
// open flag set.
func (n *Node) AssignedSlotOpen() *Node {
	if !n.IsSlottable() {
		return nil
	}
	return findSlot(n, true)
}

// AssignedNodes returns a slot's assigned nodes (a copy).
func (n *Node) AssignedNodes() []*Node {
	if n == nil || n.rare == nil || n.rare.slot == nil {
		return nil
	}
	return append([]*Node(nil), n.rare.slot.assigned...)
}

// HasAssignedNodes reports whether the slot has assigned nodes.
func (n *Node) HasAssignedNodes() bool {
	return n != nil && n.rare != nil && n.rare.slot != nil && len(n.rare.slot.assigned) > 0
}

// FlattenedAssignedNodes implements "find flattened slottables" (the
// flatten: true variant of assignedNodes()).
func (n *Node) FlattenedAssignedNodes() []*Node {
	var out []*Node
	findFlattened(n, &out, 0)
	return out
}

func findFlattened(slot *Node, out *[]*Node, depth int) {
	if depth > MaxShadowDepth || !slot.Root().IsShadowRoot() {
		return
	}
	list := findSlottables(slot)
	if len(list) == 0 {
		for c := slot.FirstChild; c != nil; c = c.NextSibling {
			if c.IsSlottable() {
				list = append(list, c)
			}
		}
	}
	for _, x := range list {
		if x.IsSlot() && x.Root().IsShadowRoot() {
			findFlattened(x, out, depth+1)
		} else {
			*out = append(*out, x)
		}
	}
}

// slotsByName returns the shadow root's name -> first slot map (cached).
func (s *ShadowRoot) slotsByName(root *Node) map[string]*Node {
	if s.cacheGen == s.slotGen && s.byName != nil {
		return s.byName
	}
	m := map[string]*Node{}
	root.Descendants(func(x *Node) bool {
		if x.IsSlot() {
			name := x.SlotName()
			if _, ok := m[name]; !ok {
				m[name] = x
			}
		}
		return true
	})
	s.byName = m
	s.cacheGen = s.slotGen
	return m
}

// findSlot implements "find a slot".
func findSlot(s *Node, openOnly bool) *Node {
	p := s.Parent
	if p == nil || p.Type != ElementNode {
		return nil
	}
	sr := p.ShadowRoot()
	if sr == nil {
		return nil
	}
	sh := sr.rare.shadow
	if openOnly && sh.Mode != ShadowOpen {
		return nil
	}
	if sh.SlotAssignment == SlotManual {
		if s.rare == nil {
			return nil
		}
		if m := s.rare.manualSlot; m != nil && m.Root() == sr && m.rare != nil && m.rare.slot != nil {
			for _, x := range m.rare.slot.manual {
				if x == s {
					return m
				}
			}
		}
		return nil
	}
	return sh.slotsByName(sr)[s.SlottableName()]
}

// findSlottables implements "find slottables".
func findSlottables(slot *Node) []*Node {
	root := slot.Root()
	sh := root.Shadow()
	if sh == nil {
		return nil
	}
	host := sh.Host
	var out []*Node
	if sh.SlotAssignment == SlotManual {
		if slot.rare != nil && slot.rare.slot != nil {
			for _, x := range slot.rare.slot.manual {
				if x.Parent == host {
					out = append(out, x)
				}
			}
		}
		return out
	}
	m := sh.slotsByName(root)
	for c := host.FirstChild; c != nil; c = c.NextSibling {
		if c.IsSlottable() && m[c.SlottableName()] == slot {
			out = append(out, c)
		}
	}
	return out
}

func sameNodes(a, b []*Node) bool {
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

// assignSlottables implements "assign slottables" for slot.
func assignSlottables(slot *Node) {
	list := findSlottables(slot)
	var old []*Node
	if slot.rare != nil && slot.rare.slot != nil {
		old = slot.rare.slot.assigned
	}
	if sameNodes(list, old) {
		return
	}
	signalSlotChange(slot)
	slot.slotData().assigned = list
	for _, x := range old {
		if x.rare != nil && x.rare.assignedSlot == slot {
			x.rare.assignedSlot = nil
		}
	}
	for _, x := range list {
		x.rareData().assignedSlot = slot
	}
	if d := slot.OwnerDocument; d != nil && !d.notifyState(slot, StateFlatTree) {
		d.bumpUnrecorded()
	}
}

// assignSlottablesForTree runs "assign slottables" for every slot that is an
// inclusive descendant of root.
func assignSlottablesForTree(root *Node) {
	root.Walk(func(x *Node) bool {
		if x.IsSlot() {
			assignSlottables(x)
		}
		return true
	})
}

// assignASlot implements "assign a slot" for slottable s.
func assignASlot(s *Node) {
	if slot := findSlot(s, false); slot != nil {
		assignSlottables(slot)
	}
}

// signalSlotChange implements "signal a slot change": the slot is added to
// the document's signal slots, and Document.OnSlotChange (if set) is told
// so that it can queue the slotchange microtask.
func signalSlotChange(slot *Node) {
	sd := slot.slotData()
	if sd.signaled {
		return
	}
	d := slot.OwnerDocument
	if d == nil {
		return
	}
	sd.signaled = true
	first := len(d.signalSlots) == 0
	d.signalSlots = append(d.signalSlots, slot)
	if first && d.OnSlotChange != nil {
		d.OnSlotChange()
	}
}

// TakeSignalSlots returns and clears the document's signal slots (slots
// that need a slotchange event, in signal order).
func (d *Document) TakeSignalSlots() []*Node {
	s := d.signalSlots
	d.signalSlots = nil
	for _, x := range s {
		if x.rare != nil && x.rare.slot != nil {
			x.rare.slot.signaled = false
		}
	}
	return s
}

// AssignSlot implements HTMLSlotElement.assign(...nodes) (manual slot
// assignment). Non-slottable nodes are ignored.
func (n *Node) AssignSlot(nodes []*Node) {
	if !n.IsSlot() {
		return
	}
	sd := n.slotData()
	for _, x := range sd.manual {
		if x.rare != nil && x.rare.manualSlot == n {
			x.rare.manualSlot = nil
		}
	}
	var set []*Node
	seen := map[*Node]bool{}
	for _, x := range nodes {
		if !x.IsSlottable() || seen[x] {
			continue
		}
		seen[x] = true
		if prev := x.rareData().manualSlot; prev != nil && prev != n && prev.rare != nil && prev.rare.slot != nil {
			ps := prev.rare.slot
			for i, y := range ps.manual {
				if y == x {
					ps.manual = slices.Delete(slices.Clone(ps.manual), i, i+1) // fresh array without x
					break
				}
			}
		}
		x.rare.manualSlot = n
		set = append(set, x)
	}
	sd.manual = set
	if root := n.Root(); root.IsShadowRoot() {
		assignSlottablesForTree(root) // (notifies the slots whose assigned nodes changed)
	}
	if d := n.OwnerDocument; d != nil && !d.notifyState(n, StateFlatTree) {
		d.bumpUnrecorded()
	}
}

// ManuallyAssignedNodes returns a slot's manually assigned nodes.
func (n *Node) ManuallyAssignedNodes() []*Node {
	if n == nil || n.rare == nil || n.rare.slot == nil {
		return nil
	}
	return append([]*Node(nil), n.rare.slot.manual...)
}

func hasInclusiveDescendantSlot(n *Node) bool {
	if n.Type != ElementNode && n.Type != DocumentFragmentNode {
		return false
	}
	if n.FirstChild == nil {
		return n.IsSlot()
	}
	found := false
	n.Walk(func(x *Node) bool {
		if found {
			return false
		}
		if x.IsSlot() {
			found = true
		}
		return x.Type == ElementNode || x.Type == DocumentFragmentNode
	})
	return found
}

func bumpSlotGen(root *Node) {
	if s := root.Shadow(); s != nil {
		s.slotGen++
	}
}

// slotInsertionSteps runs the slot-related steps of the insert algorithm
// for node, which was just inserted into parent.
func slotInsertionSteps(parent, node *Node) {
	if parent.Type == ElementNode && parent.rare != nil && parent.rare.shadowRoot != nil &&
		parent.rare.shadowRoot.rare.shadow.SlotAssignment == SlotNamed && node.IsSlottable() {
		assignASlot(node)
	}
	isSlot, hasSlot := parent.IsSlot(), hasInclusiveDescendantSlot(node)
	if !isSlot && !hasSlot {
		return // fast path: Root() is O(depth)
	}
	root := parent.Root()
	if !root.IsShadowRoot() {
		return
	}
	if isSlot && !parent.HasAssignedNodes() {
		signalSlotChange(parent)
	}
	if hasSlot {
		bumpSlotGen(root)
		assignSlottablesForTree(root)
	}
}

// slotRemovalSteps runs the slot-related steps of the remove algorithm for
// node, which was just removed from parent.
func slotRemovalSteps(parent, node *Node) {
	if s := node.AssignedSlot(); s != nil {
		assignSlottables(s)
		if node.rare != nil && node.rare.assignedSlot == s {
			node.rare.assignedSlot = nil
		}
	}
	isSlot, hasSlot := parent.IsSlot(), hasInclusiveDescendantSlot(node)
	if !isSlot && !hasSlot {
		return
	}
	root := parent.Root()
	if root.IsShadowRoot() && isSlot && !parent.HasAssignedNodes() {
		signalSlotChange(parent)
	}
	if hasSlot {
		if root.IsShadowRoot() {
			bumpSlotGen(root)
			assignSlottablesForTree(root)
		}
		assignSlottablesForTree(node)
	}
}

// slotAttributeChanged handles changes of the slot element's name attribute
// and of a slottable's slot attribute.
func (n *Node) slotAttributeChanged(local string) {
	switch local {
	case "name":
		if !n.IsSlot() {
			return
		}
		root := n.Root()
		if root.IsShadowRoot() {
			bumpSlotGen(root)
			assignSlottablesForTree(root)
		}
	case "slot":
		if s := n.AssignedSlot(); s != nil {
			assignSlottables(s)
		}
		assignASlot(n)
	}
}

// ---------------------------------------------------------------------------
// Flat tree

// FlatTreeChildren iterates over n's children in the flat tree: the
// children of its shadow root for a shadow host; the assigned nodes (or,
// when there are none, the fallback children) for a slot in a shadow tree;
// the ordinary children otherwise. Children of a shadow host are not part of
// the flat tree unless they are assigned to a slot.
func FlatTreeChildren(n *Node) iter.Seq[*Node] {
	return func(yield func(*Node) bool) {
		if n == nil {
			return
		}
		if sr := n.ShadowRoot(); sr != nil {
			for c := sr.FirstChild; c != nil; c = c.NextSibling {
				if !yield(c) {
					return
				}
			}
			return
		}
		if n.rare != nil && n.rare.slot != nil && len(n.rare.slot.assigned) > 0 && n.IsSlot() {
			for _, c := range n.rare.slot.assigned {
				if !yield(c) {
					return
				}
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if !yield(c) {
				return
			}
		}
	}
}

// FlatTreeChildList is FlatTreeChildren as a slice.
func FlatTreeChildList(n *Node) []*Node {
	var out []*Node
	for c := range FlatTreeChildren(n) {
		out = append(out, c)
	}
	return out
}

// HasFlatTreeChildren reports whether FlatTreeChildren(n) is non-empty
// without allocating.
func HasFlatTreeChildren(n *Node) bool {
	if sr := n.ShadowRoot(); sr != nil {
		return sr.FirstChild != nil
	}
	if n.HasAssignedNodes() && n.IsSlot() {
		return true
	}
	return n.FirstChild != nil
}

// FlatTreeParent returns n's parent in the flat tree: its assigned slot if
// it is assigned; the host if its parent is a shadow root; nil if its parent
// is a shadow host and n is not assigned (n is then not in the flat tree);
// otherwise its parent.
func (n *Node) FlatTreeParent() *Node {
	if n == nil {
		return nil
	}
	if s := n.AssignedSlot(); s != nil {
		return s
	}
	p := n.Parent
	if p == nil {
		return nil
	}
	if sh := p.Shadow(); sh != nil {
		return sh.Host
	}
	if p.Type == ElementNode && p.IsShadowHost() {
		return nil
	}
	return p
}

// StyleParent returns the element n inherits styles from: its flat tree
// parent element, or (for unassigned children of a shadow host) the host.
func (n *Node) StyleParent() *Node {
	if n == nil {
		return nil
	}
	if s := n.AssignedSlot(); s != nil {
		return s
	}
	p := n.Parent
	if p == nil {
		return nil
	}
	if sh := p.Shadow(); sh != nil {
		return sh.Host
	}
	if p.Type == ElementNode {
		return p
	}
	return nil
}

// InFlatTree reports whether n takes part in the flat tree (rendering): no
// ancestor on the way to the shadow-including root is a shadow host whose
// child n (or the ancestor) is but that is not assigned to a slot.
func (n *Node) InFlatTree() bool {
	x := n
	for i := 0; x != nil && i < 1<<24; i++ {
		if x.AssignedSlot() != nil {
			x = x.rare.assignedSlot
			continue
		}
		p := x.Parent
		if p == nil {
			if sh := x.Shadow(); sh != nil {
				x = sh.Host
				continue
			}
			return x.Type == DocumentNode
		}
		if p.Type == ElementNode && p.IsShadowHost() {
			return false
		}
		x = p
	}
	return false
}

// ---------------------------------------------------------------------------
// Focus delegation

// FocusDelegate implements the "focus delegate" of a shadow host (or any
// element): with delegatesFocus, the first focusable element of its shadow
// tree in shadow-including tree order (an autofocus element is preferred).
// It returns nil if there is none.
func (n *Node) FocusDelegate() *Node {
	sr := n.ShadowRoot()
	if sr == nil || !sr.rare.shadow.DelegatesFocus {
		return nil
	}
	var first, auto *Node
	sr.WalkShadowIncluding(func(x *Node) bool {
		if auto != nil {
			return false
		}
		if x.Type != ElementNode {
			return x.Type == DocumentFragmentNode
		}
		if x.IsFocusable() {
			if x.HasAttribute("autofocus") {
				auto = x
				return false
			}
			if first == nil {
				first = x
			}
		} else if d := x.FocusDelegate(); d != nil && first == nil {
			first = d
		}
		return true
	})
	if auto != nil {
		return auto
	}
	return first
}

// FocusTarget returns the element that focusing n actually focuses: n
// itself if it is focusable; for a shadow host with delegatesFocus, its focus
// delegate (unless focus is already inside its shadow tree); nil otherwise.
func (n *Node) FocusTarget() *Node {
	if n == nil || n.Type != ElementNode {
		return nil
	}
	if sr := n.ShadowRoot(); sr != nil && sr.rare.shadow.DelegatesFocus {
		if d := n.OwnerDocument; d != nil && d.focused != nil && n.IsShadowIncludingInclusiveAncestorOf(d.focused) && d.focused != n {
			return d.focused
		}
		return n.FocusDelegate()
	}
	if n.IsFocusable() {
		return n
	}
	return nil
}

// ClickFocusTarget returns the element that a click on n should focus:
// the nearest flat-tree inclusive ancestor that is focusable or delegates
// focus. nil means focus should be cleared.
func (n *Node) ClickFocusTarget() *Node {
	for x, i := n, 0; x != nil && i < 1<<20; i++ {
		if x.Type == ElementNode {
			if t := x.FocusTarget(); t != nil {
				return t
			}
		}
		if p := x.FlatTreeParent(); p != nil {
			x = p
		} else {
			x = x.ShadowIncludingParent()
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Custom elements (dom side)

// CEState is an element's custom element state.
type CEState uint8

const (
	CEUncustomized  CEState = iota // plain element (the zero value)
	CEUndefined                    // valid custom element name or is value, not upgraded yet
	CEFailed                       // constructor threw
	CEPrecustomized                // being constructed/upgraded
	CECustom                       // upgraded
)

func (s CEState) String() string {
	return [...]string{"uncustomized", "undefined", "failed", "precustomized", "custom"}[s]
}

type ceData struct {
	state  CEState
	is     string
	def    any
	states []string // custom state set (:state())
	extra  any      // webapi data (ElementInternals etc.)
	face   bool     // form-associated custom element
}

// CustomElementHooks receives the triggers for custom element reactions.
// webapi implements it and sets Document.CustomElements. Calls happen
// synchronously during the mutation; implementations must only queue
// reactions, never run script.
type CustomElementHooks interface {
	// Connected is called for each element whose CE state is not
	// uncustomized after it became connected (shadow-including tree order).
	Connected(el *Node)
	// Disconnected is called for such elements after they were disconnected.
	Disconnected(el *Node)
	// Adopted is called after such an element moved to another document.
	Adopted(el *Node, oldDoc, newDoc *Document)
	// AttributeChanged is called after an attribute of such an element
	// was set, changed or removed.
	AttributeChanged(el *Node, local, ns, oldValue string, hadOld bool, newValue string, hasNew bool)
	// Cloned is called for each element created by cloning whose local
	// name or is value make it a custom element candidate.
	Cloned(el *Node)
}

// IsValidCustomElementName reports whether s is a valid custom element name
// (lowercase ASCII start, contains '-', no ASCII uppercase, not reserved).
func IsValidCustomElementName(s string) bool {
	if len(s) < 2 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	dash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '-':
			dash = true
		case c == '.' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z':
		case c >= 0x80:
		default:
			return false
		}
	}
	if !dash {
		return false
	}
	switch s {
	case "annotation-xml", "color-profile", "font-face", "font-face-src", "font-face-uri",
		"font-face-format", "font-face-name", "missing-glyph":
		return false
	}
	return true
}

func (n *Node) ceData() *ceData {
	r := n.rareData()
	if r.ce == nil {
		r.ce = &ceData{}
		if n.OwnerDocument != nil {
			n.OwnerDocument.ceAny = true
		}
	}
	return r.ce
}

// CEState returns the custom element state.
func (n *Node) CEState() CEState {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return CEUncustomized
	}
	return n.rare.ce.state
}

// SetCEState sets the custom element state (bumps Version: :defined).
func (n *Node) SetCEState(s CEState) {
	if n.CEState() == s {
		return
	}
	n.ceData().state = s
	if d := n.OwnerDocument; d != nil && !d.notifyState(n, StateDefined) {
		d.bumpUnrecorded()
	}
}

// IsCustom reports whether the element's custom element state is custom.
func (n *Node) IsCustom() bool { return n.CEState() == CECustom }

// IsDefined reports whether the element is defined (:defined).
func (n *Node) IsDefined() bool {
	s := n.CEState()
	return s == CEUncustomized || s == CECustom
}

// IsValue returns the element's is value ("" if none).
func (n *Node) IsValue() string {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return ""
	}
	return n.rare.ce.is
}

// SetIsValue sets the element's is value; a non-empty value on an
// uncustomized element makes it undefined (a customized built-in candidate).
func (n *Node) SetIsValue(is string) {
	if is == "" && n.IsValue() == "" {
		return
	}
	d := n.ceData()
	d.is = is
	if is != "" && d.state == CEUncustomized {
		d.state = CEUndefined
	}
}

// CEDefinition returns the custom element definition (owned by webapi).
func (n *Node) CEDefinition() any {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return nil
	}
	return n.rare.ce.def
}

// SetCEDefinition stores the custom element definition.
func (n *Node) SetCEDefinition(def any) { n.ceData().def = def }

// CEExtra returns per-element custom element data owned by webapi
// (ElementInternals and the like).
func (n *Node) CEExtra() any {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return nil
	}
	return n.rare.ce.extra
}

// SetCEExtra stores webapi's per-element custom element data.
func (n *Node) SetCEExtra(v any) { n.ceData().extra = v }

// IsFormAssociatedCustom reports whether n is a form-associated custom
// element (a listed, labelable, submittable and resettable element).
func (n *Node) IsFormAssociatedCustom() bool {
	return n != nil && n.rare != nil && n.rare.ce != nil && n.rare.ce.face && n.rare.ce.state == CECustom
}

// SetFormAssociatedCustom marks n as a form-associated custom element.
func (n *Node) SetFormAssociatedCustom(v bool) {
	n.ceData().face = v
	if n.OwnerDocument != nil {
		n.OwnerDocument.bumpUnrecorded()
	}
}

// HasCustomState reports whether the custom state set contains name (:state()).
func (n *Node) HasCustomState(name string) bool {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return false
	}
	for _, s := range n.rare.ce.states {
		if s == name {
			return true
		}
	}
	return false
}

// CustomStates returns the custom state set in insertion order.
func (n *Node) CustomStates() []string {
	if n == nil || n.rare == nil || n.rare.ce == nil {
		return nil
	}
	return append([]string(nil), n.rare.ce.states...)
}

// AddCustomState adds name to the custom state set.
func (n *Node) AddCustomState(name string) {
	if n.HasCustomState(name) {
		return
	}
	d := n.ceData()
	if len(d.states) >= 1024 {
		return
	}
	d.states = append(d.states, name)
	if n.OwnerDocument != nil {
		n.OwnerDocument.bumpUnrecorded()
	}
}

// DeleteCustomState removes name from the custom state set.
func (n *Node) DeleteCustomState(name string) bool {
	if !n.HasCustomState(name) {
		return false
	}
	d := n.rare.ce
	for i, s := range d.states {
		if s == name {
			d.states = append(d.states[:i:i], d.states[i+1:]...)
			break
		}
	}
	if n.OwnerDocument != nil {
		n.OwnerDocument.bumpUnrecorded()
	}
	return true
}

// ClearCustomStates empties the custom state set.
func (n *Node) ClearCustomStates() {
	if n == nil || n.rare == nil || n.rare.ce == nil || len(n.rare.ce.states) == 0 {
		return
	}
	n.rare.ce.states = nil
	if n.OwnerDocument != nil {
		n.OwnerDocument.bumpUnrecorded()
	}
}

// CEHooksProvider may be implemented by a custom element definition stored
// with SetCEDefinition, so that reactions keep working for elements adopted
// into documents without hooks.
type CEHooksProvider interface{ CEHooks() CustomElementHooks }

func ceHooks(x *Node, d *Document) CustomElementHooks {
	if d != nil && d.CustomElements != nil {
		return d.CustomElements
	}
	if p, ok := x.CEDefinition().(CEHooksProvider); ok {
		return p.CEHooks()
	}
	return nil
}

// hasCECandidate reports whether node's shadow-including inclusive
// descendants contain an element with a custom element state (custom only,
// if customOnly).
func hasCECandidate(node *Node, customOnly bool) bool {
	found := false
	node.WalkShadowIncluding(func(x *Node) bool {
		if found {
			return false
		}
		if x.Type == ElementNode {
			st := x.CEState()
			if st == CECustom || (!customOnly && st != CEUncustomized) {
				found = true
				return false
			}
			return true
		}
		return x.Type == DocumentFragmentNode
	})
	return found
}

// ceConnected/ceDisconnected run the custom element part of the insertion
// and removal steps for node's shadow-including inclusive descendants.
func ceConnected(d *Document, node *Node) {
	node.WalkShadowIncluding(func(x *Node) bool {
		if x.Type == ElementNode && x.CEState() != CEUncustomized {
			if h := ceHooks(x, d); h != nil {
				h.Connected(x)
			}
		}
		return x.Type == ElementNode || x.Type == DocumentFragmentNode
	})
}

func ceDisconnected(d *Document, node *Node) {
	node.WalkShadowIncluding(func(x *Node) bool {
		if x.Type == ElementNode && x.CEState() == CECustom {
			if h := ceHooks(x, d); h != nil {
				h.Disconnected(x)
			}
		}
		return x.Type == ElementNode || x.Type == DocumentFragmentNode
	})
}

// ParserCustomElementHooks is an optional extension of CustomElementHooks
// used by the HTML parser ("create an element for a token" and "insert an
// element at the adjusted insertion location").
type ParserCustomElementHooks interface {
	// CreateElementForToken returns a new element for a start tag when a
	// custom element definition applies (running its constructor
	// synchronously), or nil to let the parser create a plain element.
	CreateElementForToken(doc *Document, ns, local string, attrs []Attr) *Node
	// BeforeParserInsert pushes an element queue (reports whether it did);
	// AfterParserInsert pops it and runs the queued reactions.
	BeforeParserInsert() bool
	AfterParserInsert(pushed bool)
}

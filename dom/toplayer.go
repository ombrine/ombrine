package dom

// Modal dialogs and inertness (HTML §4.11.4 the dialog element, §6.3
// inert subtrees). A dialog opened with showModal is in its document's
// list of modal dialogs (the dialogs of the top layer, in top layer
// order) until it is closed, loses its open attribute or leaves the
// document. While the list is not empty the document is "blocked by a
// modal dialog": every node of it except the topmost modal dialog and
// its flat tree descendants is inert, as is every node under an HTML
// element with the inert attribute. Inert nodes are skipped by hit
// testing (as if pointer-events: none: layout), cannot be focused
// (IsFocusable) and are hidden from the accessibility tree (a11y/axtree).

// ModalDialogs returns d's modal dialogs in top layer order, the topmost
// last. The slice must not be modified.
func (d *Document) ModalDialogs() []*Node {
	if d == nil {
		return nil
	}
	return d.modals
}

// TopModalDialog returns d's topmost modal dialog (the one blocking the
// document), or nil.
func (d *Document) TopModalDialog() *Node {
	if d == nil || len(d.modals) == 0 {
		return nil
	}
	return d.modals[len(d.modals)-1]
}

// MayHaveInert reports whether some node of d can be inert: a modal
// dialog is open or an element of d had an inert attribute. When false,
// Inert is false for every node of d.
func (d *Document) MayHaveInert() bool {
	return d != nil && (len(d.modals) > 0 || d.inertAttr)
}

// IsModal reports whether element n is a modal dialog of its document
// (:modal).
func (n *Node) IsModal() bool {
	if n == nil || n.Type != ElementNode || n.OwnerDocument == nil {
		return false
	}
	for _, m := range n.OwnerDocument.modals {
		if m == n {
			return true
		}
	}
	return false
}

// SetModal adds dialog n to its document's modal dialogs, as the topmost
// (on, showModal: the caller sets the open attribute and checks the
// preconditions), or removes it (close, removal of the open attribute or
// of the dialog from the document). Adding fails (false) unless n is a
// connected HTML dialog element. State observers receive StateModal for n.
func (n *Node) SetModal(on bool) bool {
	if n == nil || n.OwnerDocument == nil {
		return false
	}
	d := n.OwnerDocument
	i := -1
	for j, m := range d.modals {
		if m == n {
			i = j
			break
		}
	}
	if on {
		if !n.IsHTMLElement("dialog") || !n.IsConnected() {
			return false
		}
		if i == len(d.modals)-1 && i >= 0 {
			return true
		}
		if i >= 0 {
			d.modals = append(d.modals[:i:i], d.modals[i+1:]...)
		}
		d.modals = append(d.modals, n)
	} else {
		if i < 0 {
			return true
		}
		d.modals = append(d.modals[:i:i], d.modals[i+1:]...)
	}
	if !d.notifyState(n, StateModal) {
		d.bumpUnrecorded()
	}
	return true
}

// removedModals drops the modal dialogs inside the subtree rooted at n,
// just removed from the document (the dialog removing steps).
func (d *Document) removedModals(n *Node) {
	for i := len(d.modals) - 1; i >= 0; i-- {
		if i < len(d.modals) && n.IsShadowIncludingInclusiveAncestorOf(d.modals[i]) {
			d.modals[i].SetModal(false)
		}
	}
}

// maxInertWalk bounds the ancestor walk of Inert.
const maxInertWalk = 1 << 16

// Inert reports whether n is inert: n or a flat tree ancestor is an HTML
// element with the inert attribute, or n is connected, its document is
// blocked by a modal dialog and n is neither the topmost modal dialog nor
// one of its flat tree descendants. Cost: a walk to the root when
// MayHaveInert, nothing otherwise.
func (n *Node) Inert() bool {
	if n == nil {
		return false
	}
	d := n.OwnerDocument
	if !d.MayHaveInert() {
		return false
	}
	top := d.TopModalDialog()
	inTop := false
	last := n
	for x, i := n, 0; x != nil && i < maxInertWalk; x, i = stateParent(x), i+1 {
		if x == top {
			if !d.inertAttr {
				return false
			}
			inTop = true
		}
		if d.inertAttr && x.Type == ElementNode && x.Namespace == NamespaceHTML && x.HasAttribute("inert") {
			return true
		}
		last = x
	}
	return top != nil && !inTop && last == &d.Node
}

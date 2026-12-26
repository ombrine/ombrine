package dom

import "strconv"

// ElementState is a bit set of dynamic element states used by selector
// matching. The first group is stored on Node.State; the rest are computed
// on demand by ElementAdapter.State from attributes and form state.
type ElementState uint32

const (
	// Stored flags.
	StateHover ElementState = 1 << iota
	StateActive
	StateFocus
	StateFocusVisible
	StateFocusWithin
	StateVisited
	StateTarget

	// Computed states (never stored on Node.State).
	StateChecked
	StateDisabled
	StateEnabled
	StateLink
	StateAnyLink
	StatePlaceholderShown
	StateIndeterminate
	StateRequired
	StateOptional
	StateReadOnly
	StateReadWrite
	StateDefault
	StateDefined
	StateOpen
	StateValid
	StateInvalid
	StateTargetWithin
	StateAutofill

	// StateFlatTree is not a pseudo-class: it is delivered to state
	// observers (AddStateObserver) when a shadow root is attached to the
	// element, or when the nodes assigned to the element (a slot) may
	// have changed: its flat-tree children change then.
	StateFlatTree

	// StateFormControl is not a pseudo-class either: it is delivered to
	// state observers, together with the pseudo-classes that can flip,
	// right after the unrecorded Version bump of a change of a form
	// control's checkedness, selectedness (the element is the option's
	// select when it has one), indeterminate flag or value
	// (formStateChanged).
	StateFormControl

	// StateModal (:modal, computed) is delivered when a dialog becomes or
	// stops being a modal dialog of its document (SetModal, toplayer.go);
	// the inertness of the other nodes of the document changes with it.
	StateModal

	// StateFullscreen (:fullscreen, :-webkit-full-screen) is a stored flag
	// settable through SetState by the embedder when an element enters or
	// leaves fullscreen.
	StateFullscreen
)

const storedStates = StateHover | StateActive | StateFocus | StateFocusVisible |
	StateFocusWithin | StateVisited | StateTarget | StateAutofill | StateFullscreen

var stateNames = map[string]ElementState{
	"hover": StateHover, "active": StateActive, "focus": StateFocus,
	"focus-visible": StateFocusVisible, "focus-within": StateFocusWithin,
	"visited": StateVisited, "target": StateTarget, "checked": StateChecked,
	"disabled": StateDisabled, "enabled": StateEnabled, "link": StateLink,
	"any-link": StateAnyLink, "placeholder-shown": StatePlaceholderShown,
	"indeterminate": StateIndeterminate, "required": StateRequired,
	"optional": StateOptional, "read-only": StateReadOnly, "read-write": StateReadWrite,
	"default": StateDefault, "defined": StateDefined, "open": StateOpen,
	"valid": StateValid, "invalid": StateInvalid, "target-within": StateTargetWithin,
	"autofill": StateAutofill, "modal": StateModal, "fullscreen": StateFullscreen,
}

// StateByName maps a pseudo-class name (without ':') to its ElementState
// bit; ok is false for unknown names. css glue code can use it to map its
// own state constants onto dom's.
func StateByName(name string) (ElementState, bool) {
	s, ok := stateNames[asciiLower(name)]
	return s, ok
}

// HasState reports whether the element is in state s (a single bit).
// Stored flags are read from Node.State; the others are computed.
func (n *Node) HasState(s ElementState) bool {
	switch s {
	case StateHover, StateActive, StateFocus, StateFocusVisible, StateFocusWithin, StateTarget, StateAutofill, StateFullscreen:
		return n.State&s != 0
	}
	return n.Type == ElementNode && n.computedState(s)
}

// SetState sets or clears stored state flags (bumping the document version
// when something changes).
func (n *Node) SetState(s ElementState, on bool) {
	s &= storedStates
	old := n.State
	if on {
		n.State |= s
	} else {
		n.State &^= s
	}
	if n.State != old && n.OwnerDocument != nil {
		d := n.OwnerDocument
		if len(d.stateObs) == 0 {
			d.bumpUnrecorded()
			return
		}
		d.bump()
		for _, o := range d.stateObs {
			o.fn(n, n.State^old)
		}
	}
}

// AddStateObserver registers fn to be called synchronously after every
// change of stored element state flags (SetState and the Document
// setters built on it: hover, active, focus, focus-visible,
// focus-within, visited, target) of an element of d, right after the
// Version bump that change makes. changed holds the flags that flipped.
// It is also called with StateDefined when a custom element's state
// changes (:defined), with StateFlatTree when a shadow root is attached
// or a slot's assigned nodes change, and with StateFormControl for form
// control state; the first ones are recorded then (UnrecordedVersion).
// The style resolver uses it to restyle only the elements whose matched
// rules depend on the state. The returned function unregisters fn.
func (d *Document) AddStateObserver(fn func(n *Node, changed ElementState)) (remove func()) {
	d.nextObsID++
	id := d.nextObsID
	// copy-on-write: in-progress deliveries are unaffected
	d.stateObs = append(d.stateObs[:len(d.stateObs):len(d.stateObs)], stateObserver{id, fn})
	return func() {
		for i, o := range d.stateObs {
			if o.id == id {
				obs := make([]stateObserver, 0, len(d.stateObs)-1)
				obs = append(obs, d.stateObs[:i]...)
				d.stateObs = append(obs, d.stateObs[i+1:]...)
				return
			}
		}
	}
}

// notifyState reports a change of computed state s of element n
// (StateDefined, StateFlatTree) to the state observers, with a recorded
// Version bump. Without observers it returns false and the caller makes
// an unrecorded bump instead.
func (d *Document) notifyState(n *Node, s ElementState) bool {
	if d == nil || len(d.stateObs) == 0 {
		return false
	}
	d.bump()
	for _, o := range d.stateObs {
		o.fn(n, s)
	}
	return true
}

// formStateChanged makes the unrecorded Version bump of a change of form
// control n's state s (StateChecked, StateIndeterminate, value states) and
// reports it to the state observers with StateFormControl. The bump stays
// unrecorded, so consumers that re-read form controls on unrecorded bumps
// (layout, accessibility) see it as before; an observer that handles the
// notification (the style resolver restyles only the controls and the
// elements depending on them) accounts for that one bump itself.
func (d *Document) formStateChanged(n *Node, s ElementState) {
	if d == nil {
		return
	}
	d.bumpUnrecorded()
	for _, o := range d.stateObs {
		o.fn(n, s|StateFormControl)
	}
}

// formValueStates are the pseudo-classes a control's value can flip.
const formValueStates = StatePlaceholderShown | StateValid | StateInvalid

type stateObserver struct {
	id int
	fn func(n *Node, changed ElementState)
}

// stateParent is the next node of a :hover/:active/:focus-within chain:
// the flat tree parent, crossing shadow roots to their hosts.
func stateParent(x *Node) *Node {
	if p := x.FlatTreeParent(); p != nil {
		return p
	}
	return x.ShadowIncludingParent()
}

func setChainState(el *Node, s ElementState, on bool) {
	for x, i := el, 0; x != nil && i < 1<<24; x, i = stateParent(x), i+1 {
		if x.Type == ElementNode {
			x.SetState(s, on)
		}
	}
}

// setHostsFocus sets :focus on the shadow hosts whose shadow trees contain el.
func setHostsFocus(el *Node, on bool) {
	r := el.Root()
	for i := 0; r.IsShadowRoot() && i < maxShadowWalk; i++ {
		h := r.rare.shadow.Host
		h.SetState(StateFocus, on)
		r = h.Root()
	}
}

// Hovered returns the element the pointer is over (or nil).
func (d *Document) Hovered() *Node { return d.hovered }

// SetHover makes el the hovered element: el and its ancestors match :hover.
func (d *Document) SetHover(el *Node) {
	if d.hovered == el {
		return
	}
	if d.hovered != nil {
		setChainState(d.hovered, StateHover, false)
	}
	d.hovered = el
	if el != nil {
		setChainState(el, StateHover, true)
	}
}

// ActiveNode returns the element being activated (mouse down), or nil.
func (d *Document) ActiveNode() *Node { return d.active }

// SetActive makes el (and its ancestors) match :active; nil clears.
func (d *Document) SetActive(el *Node) {
	if d.active == el {
		return
	}
	if d.active != nil {
		setChainState(d.active, StateActive, false)
	}
	d.active = el
	if el != nil {
		setChainState(el, StateActive, true)
	}
}

// Target returns the :target element.
func (d *Document) Target() *Node { return d.target }

// SetTarget sets the element matching :target (the fragment's indicated element).
func (d *Document) SetTarget(el *Node) {
	if d.target == el {
		return
	}
	if d.target != nil {
		d.target.SetState(StateTarget, false)
	}
	d.target = el
	if el != nil {
		el.SetState(StateTarget, true)
	}
}

// Focused returns the focused element (nil if none).
func (d *Document) Focused() *Node { return d.focused }

// SetFocus moves focus to el (nil = no focused element). focusVisible
// controls :focus-visible (true for keyboard focus). The caller fires
// focus/blur events.
func (d *Document) SetFocus(el *Node, focusVisible bool) {
	if d.focused != nil {
		d.focused.SetState(StateFocus|StateFocusVisible, false)
		setHostsFocus(d.focused, false)
		setChainState(d.focused, StateFocusWithin, false)
	}
	d.focused = el
	if el != nil {
		el.SetState(StateFocus, true)
		setHostsFocus(el, true)
		if focusVisible {
			el.SetState(StateFocusVisible, true)
		}
		setChainState(el, StateFocusWithin, true)
	}
}

// ActiveElement implements document.activeElement: the focused element, or
// the body element, or the document element.
func (d *Document) ActiveElement() *Node {
	if d.focused != nil && d.focused.IsConnected() && d.focused.OwnerDocument == d {
		return Retarget(d.focused, &d.Node)
	}
	if b := d.Body(); b != nil {
		return b
	}
	return d.DocumentElement()
}

// removedSubtreeState fixes focus/hover/active/target pointers when the
// subtree rooted at n was removed from parent.
func (d *Document) removedSubtreeState(n, parent *Node) {
	if d.focused != nil && n.IsShadowIncludingInclusiveAncestorOf(d.focused) {
		d.focused.SetState(StateFocus|StateFocusVisible, false)
		setHostsFocus(d.focused, false)
		setChainState(d.focused, StateFocusWithin, false)
		// the chain above n was not reached through n's (now cut) links
		setChainState(parent, StateFocusWithin, false)
		setHostsFocus(parent, false)
		d.focused = nil
	}
	newPtr := parent
	if parent.Type != ElementNode {
		newPtr = nil
	}
	if d.hovered != nil && n.IsShadowIncludingInclusiveAncestorOf(d.hovered) {
		setChainState(d.hovered, StateHover, false)
		setChainState(parent, StateHover, false)
		d.hovered = newPtr
		if newPtr != nil {
			setChainState(newPtr, StateHover, true)
		}
	}
	if d.active != nil && n.IsShadowIncludingInclusiveAncestorOf(d.active) {
		setChainState(d.active, StateActive, false)
		setChainState(parent, StateActive, false)
		d.active = newPtr
		if newPtr != nil {
			setChainState(newPtr, StateActive, true)
		}
	}
	if d.target != nil && n.IsShadowIncludingInclusiveAncestorOf(d.target) {
		d.target.SetState(StateTarget, false)
		d.target = nil
	}
	if len(d.modals) > 0 {
		d.removedModals(n)
	}
}

// TabIndex returns the tabIndex IDL value.
func (n *Node) TabIndex() int {
	if v, ok := n.getAttrNoNS("tabindex"); ok {
		if i, err := strconv.Atoi(TrimASCIIWhitespace(v)); err == nil {
			return i
		}
	}
	if n.IsFocusableByDefault() {
		return 0
	}
	return -1
}

// IsFocusableByDefault reports whether the element is focusable without a
// tabindex attribute.
func (n *Node) IsFocusableByDefault() bool {
	if n.Type != ElementNode {
		return false
	}
	if n.Namespace == NamespaceSVG && n.LocalName == "a" {
		return n.HasAttribute("href") || n.HasAttributeNS(NamespaceXLink, "href")
	}
	if !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "a", "area":
		return n.HasAttribute("href")
	case "button", "select", "textarea":
		return !n.IsDisabled()
	case "input":
		return n.InputType() != "hidden" && !n.IsDisabled()
	case "iframe", "embed", "object":
		return true
	case "video", "audio":
		return n.HasAttribute("controls")
	case "summary":
		p := n.Parent
		return p.IsHTMLElement("details") && p.firstSummary() == n
	}
	return n.IsContentEditable() && (n.Parent == nil || !n.Parent.IsContentEditable())
}

// IsFocusable reports whether the element can be focused (focusable area;
// inert elements cannot).
func (n *Node) IsFocusable() bool {
	if n.Type != ElementNode {
		return false
	}
	if n.IsDisabled() || n.Inert() {
		return false
	}
	if _, ok := n.getAttrNoNS("tabindex"); ok {
		return true
	}
	return n.IsFocusableByDefault()
}

func (n *Node) firstSummary() *Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("summary") {
			return c
		}
	}
	return nil
}

// IsLink reports whether the element is a hyperlink matching :any-link
// (a/area with href in HTML, a with href in SVG).
func (n *Node) IsLink() bool {
	if n.Type != ElementNode {
		return false
	}
	if n.Namespace == NamespaceHTML && (n.LocalName == "a" || n.LocalName == "area") {
		return n.HasAttribute("href")
	}
	if n.Namespace == NamespaceSVG && n.LocalName == "a" {
		return n.HasAttribute("href") || n.HasAttributeNS(NamespaceXLink, "href")
	}
	return false
}

// Href returns the href attribute of a/area/link/base (or SVG a/image/use
// with href or xlink:href) resolved against the document base URL. If the
// attribute cannot be parsed, the raw value is returned. ok is false when
// the element has no href attribute.
func (n *Node) Href() (string, bool) {
	v, ok := n.getAttrNoNS("href")
	if !ok && n.Namespace == NamespaceSVG {
		v, ok = n.GetAttributeNS(NamespaceXLink, "href")
	}
	if !ok {
		return "", false
	}
	if r, ok2 := n.OwnerDocument.ResolveURL(v); ok2 {
		return r, true
	}
	return v, true
}

// ResolveURLAttr resolves the named attribute (src, action, poster, ...)
// against the document base URL; "" if absent.
func (n *Node) ResolveURLAttr(name string) string {
	v, ok := n.getAttrNoNS(name)
	if !ok {
		return ""
	}
	if r, ok2 := n.OwnerDocument.ResolveURL(v); ok2 {
		return r
	}
	return v
}

// Lang returns the element's language (xml:lang or lang on the nearest
// inclusive ancestor), or "".
func (n *Node) Lang() string {
	for x := n; x != nil; x = x.Parent {
		if x.Type != ElementNode {
			continue
		}
		if v, ok := x.GetAttributeNS(NamespaceXML, "lang"); ok {
			return v
		}
		if x.Namespace == NamespaceHTML || x.Namespace == NamespaceSVG {
			if v, ok := x.getAttrNoNS("lang"); ok {
				return v
			}
		}
	}
	return ""
}

// IsVoidElement reports whether the HTML element local name is a void element.
func IsVoidElement(local string) bool {
	switch local {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta",
		"source", "track", "wbr", "basefont", "bgsound", "frame", "keygen", "param":
		return true
	}
	return false
}

// computedState returns whether the computed (non-stored) state s applies.
func (n *Node) computedState(s ElementState) bool {
	switch s {
	case StateChecked:
		if n.IsHTMLElement("input") {
			t := n.InputType()
			return (t == "checkbox" || t == "radio") && n.Checked()
		}
		if n.IsHTMLElement("option") {
			return n.Selected()
		}
		return false
	case StateDisabled:
		return n.CanBeDisabled() && n.IsDisabled()
	case StateEnabled:
		return n.CanBeDisabled() && !n.IsDisabled()
	case StateLink:
		return n.IsLink() && n.State&StateVisited == 0
	case StateVisited:
		return n.IsLink() && n.State&StateVisited != 0
	case StateAnyLink:
		return n.IsLink()
	case StatePlaceholderShown:
		if n.IsHTMLElement("input") || n.IsHTMLElement("textarea") {
			_, has := n.getAttrNoNS("placeholder")
			return has && n.Value() == ""
		}
		return false
	case StateIndeterminate:
		if n.IsHTMLElement("input") {
			switch n.InputType() {
			case "checkbox":
				return n.Indeterminate()
			case "radio":
				if n.GetAttr("name") == "" {
					return !n.Checked()
				}
				for _, r := range n.RadioGroup() {
					if r.Checked() {
						return false
					}
				}
				return true
			}
		}
		if n.IsHTMLElement("progress") {
			return !n.HasAttribute("value")
		}
		return false
	case StateRequired, StateOptional:
		if n.IsHTMLElement("input") || n.IsHTMLElement("select") || n.IsHTMLElement("textarea") {
			req := n.HasAttribute("required")
			if s == StateRequired {
				return req
			}
			return !req
		}
		return false
	case StateReadOnly:
		return n.IsReadOnly()
	case StateReadWrite:
		return !n.IsReadOnly()
	case StateDefault:
		if n.IsHTMLElement("input") {
			t := n.InputType()
			return (t == "checkbox" || t == "radio") && n.HasAttribute("checked")
		}
		if n.IsHTMLElement("option") {
			return n.HasAttribute("selected")
		}
		return false
	case StateDefined:
		return n.IsDefined()
	case StateOpen:
		if n.IsHTMLElement("details") || n.IsHTMLElement("dialog") {
			return n.HasAttribute("open")
		}
		return false
	case StateValid, StateInvalid:
		valid := true
		if n.IsHTMLElement("input") || n.IsHTMLElement("textarea") || n.IsHTMLElement("select") {
			if d := n.OwnerDocument; d != nil && d.ValidityHook != nil {
				if v, ok := d.ValidityHook(n); ok {
					if s == StateValid {
						return v
					}
					return !v
				}
			}
			if n.HasAttribute("required") && !n.IsDisabled() {
				if n.IsHTMLElement("input") && (n.InputType() == "checkbox" || n.InputType() == "radio") {
					valid = n.Checked()
				} else {
					valid = n.Value() != ""
				}
			}
		} else if !n.IsHTMLElement("form") && !n.IsHTMLElement("fieldset") {
			return false
		}
		if s == StateValid {
			return valid
		}
		return !valid
	case StateTargetWithin:
		t := n.OwnerDocument.target
		return t != nil && n.IsInclusiveAncestorOf(t)
	case StateModal:
		return n.IsModal()
	}
	return false
}

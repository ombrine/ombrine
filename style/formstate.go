package style

import (
	"browser/css"
	"browser/dom"
)

// Targeted restyles for form control state changes.
//
// A change of a control's checkedness, selectedness, indeterminate flag
// or value is not described by a mutation record: dom makes an
// unrecorded Version bump (layout and accessibility re-read the controls
// then) and reports it to the state observers with dom.StateFormControl
// (dom formStateChanged). Instead of the full flush an unrecorded bump
// otherwise causes, the resolver accounts for that bump, reports a layout
// change for the control (its rendering shows the state) and restyles,
// through the invalidation sets of the form pseudo-classes, the elements
// whose form state can have flipped:
//
//   - the control itself (:checked, :indeterminate, :valid, :invalid,
//     :placeholder-shown, :in-range, ...);
//   - for a radio button, the other buttons of its group (:indeterminate
//     of a group without a checked button, the validity of a required
//     group; buttons the change unchecked are reported on their own);
//   - for a select (an option's selectedness is reported on its select),
//     its options;
//   - when sheets use the validity of forms and fieldsets (formsCross),
//     the form owner and the fieldset ancestors;
//
// plus the :has() anchors whose arguments test those pseudo-classes and
// the siblings of elements whose :nth-child(An+B of S) can move. The same
// related elements are restyled for attributes behind form states
// (checked, disabled, required, value, ...; attrChanged), which also drop
// the control's subtree.

// formStates are the pseudo-classes a form control state change can flip.
var formStates = [...]css.ElementState{
	css.StateChecked, css.StateIndeterminate, css.StateDefault,
	css.StateValid, css.StateInvalid, css.StateUserValid, css.StateUserInvalid,
	css.StateInRange, css.StateOutOfRange, css.StatePlaceholderShown,
	css.StateRequired, css.StateOptional, css.StateReadOnly, css.StateReadWrite,
	css.StateDisabled, css.StateEnabled, css.StateAutofill,
}

// maxFormRelated bounds the related elements one change restyles; past
// it the change takes the full flush.
const maxFormRelated = 4096

// noteFormState handles a dom.StateFormControl notification for n (see
// above). It runs right after dom's unrecorded bump for the change.
func (r *Resolver) noteFormState(n *dom.Node) {
	if !r.clean {
		return
	}
	if r.Doc.UnrecordedVersion() != r.unrec+1 || r.feat.full || r.fs.full {
		r.clean = false // other unrecorded changes since the last flush
		return
	}
	// this bump is accounted for by the restyles below
	if r.sheetNodesUnre == r.unrec {
		r.sheetNodesUnre++ // (no sheet node changes with form state)
	}
	r.unrec++
	if n == nil || n.Type != dom.ElementNode || !n.IsConnected() {
		return // nothing of a detached control is cached
	}
	// the control renders its state (a check mark, the value, the
	// selected option) even when no style depends on it: the owner must
	// lay out again (layout re-renders form controls after unrecorded
	// bumps) rather than keep its tree for an unchanged style
	r.noteChanged(n)
	r.layoutChanged()
	r.formRelated(n, true)
}

// formRelated restyles n (when self is set) and the elements whose form
// pseudo-classes depend on n's form state (see above).
func (r *Resolver) formRelated(n *dom.Node, self bool) {
	related := make([]*dom.Node, 0, 8)
	if self {
		related = append(related, n)
	}
	ctl := n
	if n.Namespace == dom.NamespaceHTML {
		switch n.LocalName {
		case "option", "optgroup":
			if sel := n.OwnerSelect(); sel != nil {
				ctl = sel
				related = append(related, sel)
			} else if n.LocalName == "optgroup" {
				break
			}
			fallthrough
		case "select":
			if ctl.LocalName == "select" {
				for _, o := range ctl.Options() {
					if len(related) > maxFormRelated {
						break
					}
					if o != n || !self {
						related = append(related, o)
					}
				}
			}
		case "input":
			if n.InputType() == "radio" && n.HasAttribute("name") {
				for _, x := range n.RadioGroup() {
					if len(related) > maxFormRelated {
						break
					}
					if x != n {
						related = append(related, x)
					}
				}
			}
		}
	}
	if r.feat.formsCross {
		if f := ctl.FormOwner(); f != nil {
			related = append(related, f)
		}
		for a := ctl.ParentElement(); a != nil && len(related) <= maxFormRelated; a = a.ParentElement() {
			if a.Namespace == dom.NamespaceHTML && a.LocalName == "fieldset" {
				related = append(related, a)
			}
		}
	}
	r.restyleFormRelated(related)
}

// restyleFormRelated restyles the elements whose form pseudo-classes can
// have flipped (formRelated), with the :has() anchors and :nth-child(of)
// siblings depending on them.
func (r *Resolver) restyleFormRelated(related []*dom.Node) {
	if len(related) > maxFormRelated {
		r.clean = false
		return
	}
	if len(related) == 0 {
		return
	}
	fs := &r.fs
	var hc hasChange
	for _, s := range formStates {
		if fs.hasArgState(s) {
			hc.states = append(hc.states, s)
		}
	}
	nth := r.feat.nthOf && r.nthOfFormStates()
	for _, x := range related {
		if !r.clean {
			return
		}
		for _, f := range fs.all {
			for _, s := range formStates {
				r.applyState(x, f.ForState(s))
			}
		}
		if nth {
			r.nthOfChanged(x)
		}
		if fs.usesHas() && (len(hc.states) > 0 || fs.anyMut) && r.clean {
			hc.self = x
			r.hasAnchors(x.Parent, x.PrevSibling, &hc)
		}
	}
}

// nthOfFormStates reports whether the S of some :nth-child(An+B of S)
// tests a form pseudo-class.
func (r *Resolver) nthOfFormStates() bool {
	d := &r.feat.nth
	if d.All || !d.Any {
		return true
	}
	for _, s := range formStates {
		if d.StatesMatter(s) {
			return true
		}
	}
	return false
}

// radiosNamed restyles the radio buttons of n's tree named like n or
// oldName (a name or type change moves n between radio groups).
func (r *Resolver) radiosNamed(n *dom.Node, oldName string) {
	cur := n.GetAttr("name")
	if cur == "" && oldName == "" || !n.IsConnected() {
		return
	}
	var related []*dom.Node
	n.Root().Walk(func(x *dom.Node) bool {
		if len(related) > maxFormRelated {
			return false
		}
		if x != n && x.IsHTMLElement("input") && x.InputType() == "radio" {
			if nm := x.GetAttr("name"); nm != "" && (nm == cur || nm == oldName) {
				related = append(related, x)
			}
		}
		return true
	})
	r.restyleFormRelated(related)
}

// formMoved restyles what depends on form node m having been inserted
// (m connected) or removed from parent t (m detached): its radio group,
// its select's options, and with form and fieldset validity in use its
// form owner and fieldset ancestors. m's own subtree is restyled by the
// caller.
func (r *Resolver) formMoved(m, t *dom.Node) {
	if m.LocalName == "form" && m.GetAttr("id") != "" {
		// controls elsewhere can name it in their form attribute: their
		// form owners (and radio groups) change
		r.clean = false
		return
	}
	if m.IsConnected() {
		r.formRelated(m, false)
		return
	}
	var related []*dom.Node
	switch m.LocalName {
	case "option", "optgroup":
		sel := t
		if sel.IsHTMLElement("optgroup") || sel.IsHTMLElement("datalist") {
			sel = sel.ParentElement()
		}
		if sel != nil && sel.IsHTMLElement("select") {
			related = append(related, sel)
			related = append(related, sel.Options()...)
		}
	case "input":
		if m.InputType() == "radio" {
			if nm := m.GetAttr("name"); nm != "" && t.IsConnected() {
				t.Root().Walk(func(x *dom.Node) bool {
					if len(related) > maxFormRelated {
						return false
					}
					if x.IsHTMLElement("input") && x.InputType() == "radio" && x.GetAttr("name") == nm {
						related = append(related, x)
					}
					return true
				})
			}
		}
	}
	if r.feat.formsCross && t.Type == dom.ElementNode {
		if id := m.GetAttr("form"); id != "" && t.OwnerDocument != nil {
			if f := t.OwnerDocument.GetElementByID(id); f != nil {
				related = append(related, f)
			}
		}
		for a := t; a != nil && len(related) <= maxFormRelated; a = a.ParentElement() {
			if a.IsHTMLElement("form") || a.IsHTMLElement("fieldset") {
				related = append(related, a)
			}
		}
	}
	r.restyleFormRelated(related)
}

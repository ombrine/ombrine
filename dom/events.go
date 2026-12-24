package dom

import (
	"reflect"
	"slices"
	"sync/atomic"
)

// EventPhase is Event.eventPhase.
type EventPhase int

const (
	PhaseNone      EventPhase = 0
	PhaseCapturing EventPhase = 1
	PhaseAtTarget  EventPhase = 2
	PhaseBubbling  EventPhase = 3
)

// EventTarget is anything events can be dispatched through: *Node, and the
// webapi Window (which embeds a ListenerList and returns nil from
// ParentTarget).
type EventTarget interface {
	// Listeners returns the target's event listener list.
	Listeners() *ListenerList
	// ParentTarget implements "get the parent" for event path computation.
	ParentTarget(ev *Event) EventTarget
}

// Listener is an event listener registration. Callback is opaque to dom
// (webapi stores JS function or EventListener objects there).
type Listener struct {
	Type     string
	Callback any
	Capture  bool
	Once     bool
	Passive  bool
	// Signal-style removal: set Removed to true to drop the listener.
	Removed bool
	// Owner identifies the script context that added the listener
	// (webapi: its Window), so listeners added by another window run in
	// their own runtime. nil = the dispatching context.
	Owner any
}

// ListenerList is an ordered list of listeners; embed it to make a type an
// event target.
type ListenerList struct {
	list []*Listener
}

// sameCallback compares callbacks without panicking on uncomparable values.
func sameCallback(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

// Add implements "add an event listener": duplicates (same type, callback
// and capture) are ignored. Returns false if not added.
func (l *ListenerList) Add(li *Listener) bool {
	if li == nil || li.Callback == nil {
		return false
	}
	for _, x := range l.list {
		if x.Type == li.Type && x.Capture == li.Capture && sameCallback(x.Callback, li.Callback) {
			return false
		}
	}
	l.list = append(l.list, li)
	if li.Type == "wheel" || li.Type == "mousewheel" {
		wheelListenerAdds.Add(1)
	}
	return true
}

// wheelListenerAdds counts wheel and mousewheel listener registrations in
// the process (WheelListenerGen).
var wheelListenerAdds atomic.Uint64

// WheelListenerGen changes whenever a wheel or mousewheel listener is
// added to any list in the process. Embedders that cache where wheel
// events may be canceled (compositor-side scrolling) recompute when it
// moves; removals can only make such a cache conservative.
func WheelListenerGen() uint64 { return wheelListenerAdds.Load() }

// Remove implements "remove an event listener".
func (l *ListenerList) Remove(typ string, callback any, capture bool) {
	for i, x := range l.list {
		if x.Type == typ && x.Capture == capture && sameCallback(x.Callback, callback) {
			x.Removed = true
			l.list = slices.Delete(l.list, i, i+1) // zeroes the tail; readers use All()
			return
		}
	}
}

// RemoveListener removes a specific registration.
func (l *ListenerList) RemoveListener(li *Listener) {
	for i, x := range l.list {
		if x == li {
			x.Removed = true
			l.list = slices.Delete(l.list, i, i+1)
			return
		}
	}
}

// All returns a snapshot of the listeners.
func (l *ListenerList) All() []*Listener { return append([]*Listener(nil), l.list...) }

// Len returns the number of listeners.
func (l *ListenerList) Len() int { return len(l.list) }

// HasType reports whether a listener for typ exists.
func (l *ListenerList) HasType(typ string) bool {
	for _, x := range l.list {
		if x.Type == typ {
			return true
		}
	}
	return false
}

// Clear removes all listeners.
func (l *ListenerList) Clear() {
	for _, x := range l.list {
		x.Removed = true
	}
	l.list = nil
}

// Listeners implements EventTarget for *Node.
func (n *Node) Listeners() *ListenerList { return &n.rareData().events }

// ListenersIfAny is Listeners without allocating the node's rare data:
// nil when the node never had any.
func (n *Node) ListenersIfAny() *ListenerList {
	if n.rare == nil {
		return nil
	}
	return &n.rare.events
}

// AddEventListener registers a listener on the node.
func (n *Node) AddEventListener(typ string, l *Listener) {
	l.Type = typ
	n.Listeners().Add(l)
}

// RemoveEventListener removes a listener registration from the node.
func (n *Node) RemoveEventListener(typ string, callback any, capture bool) {
	if n.rare == nil {
		return
	}
	n.Listeners().Remove(typ, callback, capture)
}

// ParentTarget implements "get the parent" for nodes: the assigned slot of
// an assigned slottable; null for a shadow root that is the root of the
// event's first invocation target when the event is not composed, else the
// host; the Window for a document (except for load events).
func (n *Node) ParentTarget(ev *Event) EventTarget {
	if n.Type == DocumentNode {
		d := n.OwnerDocument
		if ev.Type == "load" || d.Window == nil {
			return nil
		}
		return d.Window
	}
	if s := n.AssignedSlot(); s != nil {
		return s
	}
	if n.Parent != nil {
		return n.Parent
	}
	if sh := n.Shadow(); sh != nil {
		if !ev.Composed && len(ev.structs) > 0 {
			if first, ok := ev.structs[0].item.(*Node); ok && first.Root() == n {
				return nil
			}
		}
		return sh.Host
	}
	return nil
}

// Event is a DOM event.
type Event struct {
	Type          string
	Target        EventTarget
	CurrentTarget EventTarget
	RelatedTarget EventTarget
	Bubbles       bool
	Cancelable    bool
	Composed      bool
	IsTrusted     bool
	Phase         EventPhase
	TimeStamp     float64

	// Interface is the IDL interface name ("Event", "MouseEvent",
	// "KeyboardEvent", ...); activation behavior runs for MouseEvent "click".
	Interface string
	// Detail carries event-specific data (e.g. a webapi struct with mouse
	// coordinates, CustomEvent detail).
	Detail any

	canceled        bool
	stopPropagation bool
	stopImmediate   bool
	inPassive       bool
	dispatching     bool
	initialized     bool
	structs         []pathStruct
	curStruct       int // index of the struct being invoked
	origRelated     EventTarget
}

// pathStruct is one entry of an event path (DOM Standard "struct").
type pathStruct struct {
	item             EventTarget
	inShadowTree     bool
	shadowAdjusted   EventTarget // nil = none
	relatedTarget    EventTarget
	rootOfClosedTree bool
	slotInClosedTree bool
}

// NewEvent creates an initialized event.
func NewEvent(typ string, bubbles, cancelable bool) *Event {
	return &Event{Type: typ, Bubbles: bubbles, Cancelable: cancelable, Interface: "Event", initialized: true}
}

// InitEvent implements Event.initEvent (no-op while dispatching).
func (e *Event) InitEvent(typ string, bubbles, cancelable bool) {
	if e.dispatching {
		return
	}
	e.initialized = true
	e.stopPropagation, e.stopImmediate, e.canceled = false, false, false
	e.IsTrusted = false
	e.Target = nil
	e.Type, e.Bubbles, e.Cancelable = typ, bubbles, cancelable
}

// PreventDefault sets the canceled flag if the event is cancelable and not
// inside a passive listener.
func (e *Event) PreventDefault() {
	if e.Cancelable && !e.inPassive {
		e.canceled = true
	}
}

// SetReturnValue implements the legacy returnValue setter.
func (e *Event) SetReturnValue(v bool) {
	if !v {
		e.PreventDefault()
	}
}

// DefaultPrevented reports the canceled flag.
func (e *Event) DefaultPrevented() bool { return e.canceled }

// StopPropagation sets the stop propagation flag.
func (e *Event) StopPropagation() { e.stopPropagation = true }

// StopImmediatePropagation sets both stop flags.
func (e *Event) StopImmediatePropagation() {
	e.stopPropagation = true
	e.stopImmediate = true
}

// PropagationStopped reports the stop propagation flag (cancelBubble).
func (e *Event) PropagationStopped() bool { return e.stopPropagation }

// SetCancelBubble implements the cancelBubble setter.
func (e *Event) SetCancelBubble(v bool) {
	if v {
		e.stopPropagation = true
	}
}

// Dispatching reports whether the event is being dispatched.
func (e *Event) Dispatching() bool { return e.dispatching }

// Initialized reports the initialized flag.
func (e *Event) Initialized() bool { return e.initialized }

// ComposedPath implements Event.composedPath(): the invocation targets of
// the event path as seen from the current target (closed shadow trees the
// current target cannot see are hidden). Empty when not dispatching.
func (e *Event) ComposedPath() []EventTarget {
	path := e.structs
	if len(path) == 0 || e.CurrentTarget == nil {
		return nil
	}
	cur := e.CurrentTarget
	out := []EventTarget{cur}
	curIdx := 0
	hiddenLevel := 0
	for i := len(path) - 1; i >= 0; i-- {
		if path[i].rootOfClosedTree {
			hiddenLevel++
		}
		if sameTarget(path[i].item, cur) {
			curIdx = i
			break
		}
		if path[i].slotInClosedTree {
			hiddenLevel--
		}
	}
	level, maxLevel := hiddenLevel, hiddenLevel
	var before []EventTarget
	for i := curIdx - 1; i >= 0; i-- {
		if path[i].rootOfClosedTree {
			level++
		}
		if level <= maxLevel {
			before = append(before, path[i].item)
		}
		if path[i].slotInClosedTree {
			level--
			if level < maxLevel {
				maxLevel = level
			}
		}
	}
	// before was collected innermost-last; prepend in reverse
	res := make([]EventTarget, 0, len(before)+len(path))
	for i := len(before) - 1; i >= 0; i-- {
		res = append(res, before[i])
	}
	res = append(res, out...)
	level, maxLevel = hiddenLevel, hiddenLevel
	for i := curIdx + 1; i < len(path); i++ {
		if path[i].slotInClosedTree {
			level++
		}
		if level <= maxLevel {
			res = append(res, path[i].item)
		}
		if path[i].rootOfClosedTree {
			level--
			if level < maxLevel {
				maxLevel = level
			}
		}
	}
	return res
}

// InShadowTree reports whether the listener currently being invoked is on
// a node in a shadow tree (window.event must then stay undefined).
func (e *Event) InShadowTree() bool {
	return e.dispatching && e.curStruct >= 0 && e.curStruct < len(e.structs) && e.structs[e.curStruct].inShadowTree
}

func sameTarget(a, b EventTarget) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	defer func() { recover() }()
	return a == b
}

// InvokeFunc calls a listener's callback; webapi implements it by calling
// the JS function (reporting exceptions itself).
type InvokeFunc func(l *Listener, ev *Event)

// Dispatch dispatches ev at target following the DOM dispatch algorithm:
// the path is target, its ancestors, the document and the document's
// Window (Document.Window, if set and the event is not "load"); capture
// listeners run root-to-target, then bubble listeners target-to-root (only
// at-target if the event doesn't bubble). Returns false if the event was
// canceled. Click activation behavior (checkbox/radio toggling, details
// summary, Document.ActivationHook) is run.
func Dispatch(target *Node, ev *Event, invoke InvokeFunc) bool {
	return DispatchTo(target, ev, invoke)
}

// IsMouseEventInterface reports whether an event with the given
// Interface is a MouseEvent object (MouseEvent or one of its subclasses
// PointerEvent, WheelEvent and DragEvent). Per the DOM dispatch algorithm
// only such "click" events trigger activation behavior; el.click()
// dispatches a PointerEvent.
func IsMouseEventInterface(iface string) bool {
	switch iface {
	case "MouseEvent", "PointerEvent", "WheelEvent", "DragEvent":
		return true
	}
	return false
}

const maxEventPath = 1 << 16

func nodeOfTarget(t EventTarget) *Node {
	n, _ := t.(*Node)
	return n
}

// retargetTarget is Retarget for EventTargets (non-nodes are returned as is).
func retargetTarget(a EventTarget, b EventTarget) EventTarget {
	an := nodeOfTarget(a)
	if an == nil {
		return a
	}
	r := Retarget(an, nodeOfTarget(b))
	if r == nil {
		return nil
	}
	return r
}

func inShadowTree(t EventTarget) bool {
	n := nodeOfTarget(t)
	return n != nil && n.Root().IsShadowRoot()
}

func (ev *Event) appendPath(item, adjusted, related EventTarget, slotInClosed bool) {
	st := pathStruct{item: item, shadowAdjusted: adjusted, relatedTarget: related, slotInClosedTree: slotInClosed}
	if n := nodeOfTarget(item); n != nil {
		st.inShadowTree = n.Root().IsShadowRoot()
		if sh := n.Shadow(); sh != nil && sh.Mode == ShadowClosed {
			st.rootOfClosedTree = true
		}
	}
	ev.structs = append(ev.structs, st)
}

// DispatchTo is Dispatch for an arbitrary EventTarget (e.g. the Window). It
// implements the DOM Standard dispatch algorithm including shadow tree
// retargeting of target and relatedTarget, composed paths and slots.
func DispatchTo(target EventTarget, ev *Event, invoke InvokeFunc) bool {
	if ev.dispatching {
		return !ev.canceled
	}
	ev.dispatching = true
	ev.structs = ev.structs[:0]
	ev.curStruct = -1
	ev.origRelated = ev.RelatedTarget
	ev.Target = target
	isActivation := ev.Type == "click" && IsMouseEventInterface(ev.Interface)
	var activationTarget *Node
	clearTargets := false

	relatedTarget := retargetTarget(ev.origRelated, target)
	if !sameTarget(target, relatedTarget) || sameTarget(target, ev.origRelated) {
		ev.appendPath(target, target, relatedTarget, false)
		if tn := nodeOfTarget(target); tn != nil && isActivation && tn.hasActivationBehavior() {
			activationTarget = tn
		}
		var slottable *Node
		if tn := nodeOfTarget(target); tn != nil && tn.AssignedSlot() != nil {
			slottable = tn
		}
		slotInClosed := false
		cur := target
		parent := target.ParentTarget(ev)
		for parent != nil && len(ev.structs) < maxEventPath {
			pn := nodeOfTarget(parent)
			if slottable != nil {
				slottable = nil
				if pn != nil {
					if sh := pn.Root().Shadow(); sh != nil && sh.Mode == ShadowClosed {
						slotInClosed = true
					}
				}
			}
			if pn != nil && pn.AssignedSlot() != nil {
				slottable = pn
			}
			relatedTarget = retargetTarget(ev.origRelated, parent)
			tn := nodeOfTarget(cur)
			if pn == nil || (tn != nil && tn.Root().IsShadowIncludingInclusiveAncestorOf(pn)) || tn == nil {
				if pn != nil && isActivation && activationTarget == nil && pn.hasActivationBehavior() {
					activationTarget = pn
				}
				ev.appendPath(parent, nil, relatedTarget, slotInClosed)
			} else if sameTarget(parent, relatedTarget) {
				parent = nil
			} else {
				cur = parent
				if isActivation && activationTarget == nil && pn.hasActivationBehavior() {
					activationTarget = pn
				}
				ev.appendPath(parent, cur, relatedTarget, slotInClosed)
			}
			if parent != nil {
				parent = parent.ParentTarget(ev)
			}
			slotInClosed = false
		}
		for i := len(ev.structs) - 1; i >= 0; i-- {
			st := &ev.structs[i]
			if st.shadowAdjusted != nil {
				if inShadowTree(st.shadowAdjusted) || inShadowTree(st.relatedTarget) {
					clearTargets = true
				}
				break
			}
		}

		var preState *activationState
		if activationTarget != nil {
			preState = activationTarget.legacyPreActivation()
		}
		for i := len(ev.structs) - 1; i >= 0; i-- {
			if ev.structs[i].shadowAdjusted != nil {
				ev.Phase = PhaseAtTarget
			} else {
				ev.Phase = PhaseCapturing
			}
			ev.invokeStruct(i, true, invoke)
		}
		for i := 0; i < len(ev.structs); i++ {
			if ev.structs[i].shadowAdjusted != nil {
				ev.Phase = PhaseAtTarget
			} else {
				if !ev.Bubbles {
					continue
				}
				ev.Phase = PhaseBubbling
			}
			ev.invokeStruct(i, false, invoke)
		}
		ev.finishDispatch(clearTargets)
		if activationTarget != nil {
			if !ev.canceled {
				activationTarget.activationBehavior(ev, invoke, preState)
			} else if preState != nil {
				activationTarget.legacyCanceledActivation(preState)
			}
		}
		return !ev.canceled
	}
	ev.finishDispatch(clearTargets)
	return !ev.canceled
}

func (ev *Event) finishDispatch(clearTargets bool) {
	ev.Phase = PhaseNone
	ev.CurrentTarget = nil
	ev.structs = nil
	ev.curStruct = -1
	ev.dispatching = false
	ev.stopPropagation = false
	ev.stopImmediate = false
	if clearTargets {
		ev.Target = nil
		ev.RelatedTarget = nil
	}
}

func invokeTarget(t EventTarget, ev *Event, capturing bool, invoke InvokeFunc) {
	ev.CurrentTarget = t
	if n, ok := t.(*Node); ok && n.rare == nil {
		return
	}
	ll := t.Listeners()
	if ll == nil || len(ll.list) == 0 {
		return
	}
	listeners := ll.All()
	if innerInvoke(ll, listeners, ev, capturing, invoke) || !ev.IsTrusted {
		return
	}
	// no listener of the type at all: a trusted animation/transition event
	// goes to the listeners of its legacy prefixed type (DOM "invoke")
	if legacy := legacyEventType(ev.Type); legacy != "" {
		orig := ev.Type
		ev.Type = legacy
		innerInvoke(ll, listeners, ev, capturing, invoke)
		ev.Type = orig
	}
}

// innerInvoke implements DOM "inner invoke"; it reports whether listeners
// has one of ev's type ("found", whatever its phase).
func innerInvoke(ll *ListenerList, listeners []*Listener, ev *Event, capturing bool, invoke InvokeFunc) bool {
	found := false
	for _, l := range listeners {
		if l.Removed || l.Type != ev.Type {
			continue
		}
		found = true
		if capturing && !l.Capture || !capturing && l.Capture {
			continue
		}
		if l.Once {
			ll.RemoveListener(l)
		}
		if l.Passive {
			ev.inPassive = true
		}
		if invoke != nil {
			invoke(l, ev)
		}
		ev.inPassive = false
		if ev.stopImmediate {
			break
		}
	}
	return found
}

// legacyEventType returns the legacy (WebKit-prefixed) type of an event
// type, or "".
func legacyEventType(t string) string {
	switch t {
	case "animationend":
		return "webkitAnimationEnd"
	case "animationiteration":
		return "webkitAnimationIteration"
	case "animationstart":
		return "webkitAnimationStart"
	case "transitionend":
		return "webkitTransitionEnd"
	}
	return ""
}

// invokeStruct implements "invoke" for path struct i.
func (ev *Event) invokeStruct(i int, capturing bool, invoke InvokeFunc) {
	for j := i; j >= 0; j-- {
		if ev.structs[j].shadowAdjusted != nil {
			ev.Target = ev.structs[j].shadowAdjusted
			break
		}
	}
	ev.RelatedTarget = ev.structs[i].relatedTarget
	if ev.stopPropagation {
		return
	}
	ev.curStruct = i
	invokeTarget(ev.structs[i].item, ev, capturing, invoke)
}

// ---------------------------------------------------------------------------
// Activation behavior

type activationState struct {
	checked       bool
	indeterminate bool
	radioPrev     *Node
}

func (n *Node) hasActivationBehavior() bool {
	if !n.IsHTML() {
		return n.IsLink()
	}
	switch n.LocalName {
	case "a", "area":
		return n.HasAttribute("href")
	case "input":
		switch n.InputType() {
		case "checkbox", "radio", "submit", "image", "reset", "button", "file", "color":
			return true
		}
	case "button", "label":
		return true
	case "summary":
		p := n.Parent
		return p.IsHTMLElement("details") && p.firstSummary() == n
	}
	return false
}

func (n *Node) legacyPreActivation() *activationState {
	if !n.IsHTMLElement("input") {
		return nil
	}
	switch n.InputType() {
	case "checkbox":
		st := &activationState{checked: n.Checked(), indeterminate: n.Indeterminate()}
		n.SetChecked(!st.checked)
		n.SetIndeterminate(false)
		return st
	case "radio":
		st := &activationState{checked: n.Checked()}
		for _, r := range n.RadioGroup() {
			if r != n && r.Checked() {
				st.radioPrev = r
			}
		}
		n.SetChecked(true)
		return st
	}
	return nil
}

func (n *Node) legacyCanceledActivation(st *activationState) {
	if !n.IsHTMLElement("input") {
		return
	}
	switch n.InputType() {
	case "checkbox":
		n.SetChecked(st.checked)
		n.SetIndeterminate(st.indeterminate)
	case "radio":
		if st.radioPrev != nil && st.radioPrev.Parent != nil {
			st.radioPrev.SetChecked(true)
		} else {
			n.SetChecked(st.checked)
		}
	}
}

func (n *Node) activationBehavior(ev *Event, invoke InvokeFunc, pre *activationState) {
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "checkbox", "radio":
			if n.InputType() == "radio" && pre != nil && pre.checked {
				return // already checked: checkedness did not change, no input/change
			}
			if n.IsConnected() {
				in := NewEvent("input", true, false)
				in.Composed = true
				in.IsTrusted = true
				DispatchTo(n, in, invoke)
				ch := NewEvent("change", true, false)
				ch.IsTrusted = true
				DispatchTo(n, ch, invoke)
			}
			return
		}
	}
	if n.IsHTMLElement("summary") {
		p := n.Parent
		if p.HasAttribute("open") {
			p.RemoveAttribute("open")
		} else {
			p.SetAttribute("open", "")
		}
		return
	}
	if d := n.OwnerDocument; d != nil && d.ActivationHook != nil {
		d.ActivationHook(n, ev)
	}
}

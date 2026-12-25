package webapi

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"unicode"

	"browser/dom"
	"browser/internal/csp"
	"browser/js"
	"browser/js/syntax"
)

// EventData carries the interface-specific attributes of an event. The
// engine sets dom.Event.Interface (e.g. "MouseEvent") and Detail to an
// *EventData before calling Window.DispatchEvent. Attribute names map to
// the capitalized field names (clientX → ClientX). Members of type any or
// object (CustomEvent.detail, ErrorEvent.error, PopStateEvent.state,
// MessageEvent.data, ...) live in Values.
type EventData struct {
	Detail                             int // UIEvent.detail
	ScreenX, ScreenY, ClientX, ClientY float64
	MovementX, MovementY               float64
	Button, Buttons                    int
	CtrlKey, ShiftKey, AltKey, MetaKey bool

	PointerID                                int
	Width, Height, Pressure, TangentialPress float64
	TiltX, TiltY, Twist                      int
	PointerType                              string
	IsPrimary                                bool

	DeltaX, DeltaY, DeltaZ float64
	DeltaMode              int

	Key, Code           string
	Location            int
	Repeat, IsComposing bool
	KeyCode, CharCode   int

	Data      string
	HasData   bool // InputEvent/CompositionEvent data is non-null
	InputType string

	OldURL, NewURL string

	LengthComputable bool
	Loaded, Total    float64

	Message, Filename string
	Lineno, Colno     int

	AnimationName, PropertyName, PseudoElement string
	ElapsedTime                                float64

	Origin, LastEventID string
	Persisted           bool
	Submitter           *dom.Node
	OldState, NewState  string
	Media               string
	Matches             bool
	WasClean            bool
	CloseCode           int
	Reason              string

	// Values holds any/object-typed members by attribute name.
	Values map[string]js.Value

	// CSP holds the SecurityPolicyViolationEvent attributes (cspviolation.go).
	CSP *CSPViolation

	// Touch holds the touch lists of a trusted TouchEvent (touch.go).
	Touch *TouchData

	// Drag is the data store of a DragEvent, ClipboardEvent or InputEvent
	// dispatched by the host (its dataTransfer / clipboardData is created
	// on first access).
	Drag *DragData

	wrapper  *js.Object
	wrapperW *Window // window owning wrapper (nil: the dispatching window)
}

func (d *EventData) value(name string) js.Value {
	if d.Values == nil {
		return js.Undefined
	}
	v, ok := d.Values[name]
	if !ok {
		return js.Undefined
	}
	return v
}

func (d *EventData) setValue(name string, v js.Value) {
	if d.Values == nil {
		d.Values = map[string]js.Value{}
	}
	d.Values[name] = v
}

func eventData(ev *dom.Event) *EventData {
	if d, ok := ev.Detail.(*EventData); ok {
		return d
	}
	return nil
}

// ---------------------------------------------------------------------------
// JS-only event targets

// Target is an EventTarget that is not a DOM node (XMLHttpRequest,
// AbortSignal, MediaQueryList, new EventTarget(), ...). Embed it in host
// structs; the host then implements dom.EventTarget.
type Target struct {
	dom.ListenerList
	obj      *js.Object
	parent   dom.EventTarget
	handlers map[string]*handlerSlot
}

// Listeners implements dom.EventTarget.
func (t *Target) Listeners() *dom.ListenerList { return &t.ListenerList }

// ParentTarget implements dom.EventTarget.
func (t *Target) ParentTarget(*dom.Event) dom.EventTarget {
	if t.parent == nil {
		return nil
	}
	return t.parent
}

// JSObject returns the JS wrapper.
func (t *Target) JSObject() *js.Object { return t.obj }

// SetJSObject records the JS wrapper (call when creating the object).
func (t *Target) SetJSObject(o *js.Object) { t.obj = o }

// SetParent sets the event parent (e.g. XMLHttpRequestUpload → none).
func (t *Target) SetParent(p dom.EventTarget) { t.parent = p }

func (t *Target) handlerMap() map[string]*handlerSlot {
	if t.handlers == nil {
		t.handlers = map[string]*handlerSlot{}
	}
	return t.handlers
}

type handlerHost interface {
	handlerMap() map[string]*handlerSlot
}

func (w *Window) handlerMap() map[string]*handlerSlot { return w.handlers }

// targetOf returns the dom.EventTarget behind a JS value.
func (w *Window) targetOf(v js.Value) dom.EventTarget {
	o := v.Object()
	if o == nil {
		return nil
	}
	if t, ok := o.Host().(dom.EventTarget); ok {
		return t
	}
	return nil
}

// TargetValue returns the JS object for an event target.
func (w *Window) TargetValue(t dom.EventTarget) js.Value {
	switch x := t.(type) {
	case nil:
		return js.Null
	case *dom.Node:
		if x == nil {
			return js.Null
		}
		return w.Wrap(x)
	case *dom.Document:
		// a Document passed as the target (FireEvent(w.doc, ...)): its
		// node, never null
		if x == nil {
			return js.Null
		}
		return w.Wrap(&x.Node)
	case *Window:
		return w.windowValue(x)
	case interface{ JSObject() *js.Object }:
		if o := x.JSObject(); o != nil {
			return o.Value()
		}
	}
	return js.Null
}

// ---------------------------------------------------------------------------
// Dispatch

// DispatchEvent dispatches an engine-generated (trusted) event at target
// (nil = the window). It invokes JS listeners and event handlers and
// returns false if the event was canceled. A microtask checkpoint runs
// after each listener when called from the event loop.
func (w *Window) DispatchEvent(target *dom.Node, ev *dom.Event) (notCanceled bool) {
	notCanceled = true
	defer w.guard("DispatchEvent", w.depth)
	ev.IsTrusted = true
	if ev.TimeStamp == 0 {
		ev.TimeStamp = w.nowMS()
	}
	if ev.Interface == "" {
		ev.Interface = "Event"
	}
	ev.Composed = ev.Composed || uiEventComposed(ev)
	defer w.forgetEvent(ev)
	if target == nil {
		return dom.DispatchTo(w, ev, w.invoke)
	}
	if ps := w.eventTimingStart(ev); ps >= 0 {
		defer w.eventTimingEnd(ev, target, ps) // Event Timing (perf_render.go)
	}
	return dom.Dispatch(target, ev, w.invoke)
}

// uiEventComposed reports whether a trusted UI event crosses shadow
// boundaries (UI Events: all but the enter/leave events are composed).
func uiEventComposed(ev *dom.Event) bool {
	switch ev.Interface {
	case "MouseEvent", "PointerEvent", "WheelEvent", "DragEvent", "KeyboardEvent", "FocusEvent",
		"InputEvent", "CompositionEvent", "TouchEvent", "UIEvent":
		switch ev.Type {
		case "mouseenter", "mouseleave", "pointerenter", "pointerleave":
			return false
		}
		return true
	}
	switch ev.Type {
	case "input", "beforeinput", "click", "dblclick", "auxclick", "contextmenu":
		return true
	}
	return false
}

// DispatchTo dispatches a trusted event at any target (window, node or
// JS-only target).
func (w *Window) DispatchTo(t dom.EventTarget, ev *dom.Event) bool {
	defer w.guard("DispatchTo", w.depth)
	ev.IsTrusted = true
	if ev.TimeStamp == 0 {
		ev.TimeStamp = w.nowMS()
	}
	defer w.forgetEvent(ev)
	return dom.DispatchTo(t, ev, w.invoke)
}

// FireEvent creates and dispatches a simple trusted event.
func (w *Window) FireEvent(t dom.EventTarget, typ string, bubbles, cancelable bool) bool {
	ev := dom.NewEvent(typ, bubbles, cancelable)
	return w.DispatchTo(t, ev)
}

// FireEventData dispatches a trusted event of interface iface with data.
func (w *Window) FireEventData(t dom.EventTarget, typ, iface string, bubbles, cancelable bool, d *EventData) bool {
	ev := dom.NewEvent(typ, bubbles, cancelable)
	ev.Interface = iface
	if d != nil {
		ev.Detail = d
	}
	return w.DispatchTo(t, ev)
}

func (w *Window) forgetEvent(ev *dom.Event) {
	if d := eventData(ev); d == nil {
		delete(w.eventWrappers, ev)
	}
}

// invoke is the dom.InvokeFunc calling JS listeners.
func (w *Window) invoke(l *dom.Listener, ev *dom.Event) {
	if owner, ok := l.Owner.(*Window); ok && owner != w {
		// a listener added by another (same-origin) window runs in that
		// window's runtime (also when the event was dispatched by a
		// function of a removed frame's realm)
		owner.invoke(l, ev)
		return
	}
	if w.closed {
		return
	}
	if cb, ok := l.Callback.(*js.Object); ok && w.closedRealmObject(cb) {
		// the callback's realm is a removed frame's: its document is not
		// fully active, so the callback does not run (HTML "prepare to
		// run script")
		return
	}
	evObj := w.wrapEvent(ev)
	this := w.TargetValue(ev.CurrentTarget)
	// DOM "inner invoke": window.event is the event while a listener of this
	// realm runs, whatever the target (MessagePort, XHR, ...), but is left
	// alone for listeners in shadow trees. React reads it to pick the update
	// priority of state changes made from native listeners.
	prevEvent := w.curEvent
	if !ev.InShadowTree() {
		w.curEvent = evObj
	}
	defer func() { w.curEvent = prevEvent }()
	switch cb := l.Callback.(type) {
	case *js.Object:
		fn := cb.Value()
		thisArg := this
		if !cb.IsFunction() {
			h, err := cb.Get(w.rt, "handleEvent")
			if err != nil {
				w.reportException(err)
				return
			}
			if !h.IsCallable() {
				w.reportException(w.toJSError(TypeErr("The provided callback is not a function and has no handleEvent method")))
				return
			}
			fn, thisArg = h, cb.Value()
		}
		w.CallFunction(fn, thisArg, evObj)
	case *handlerSlot:
		w.runHandler(cb, ev, this, evObj)
	}
}

// wrapEvent returns the JS object for ev, creating it if needed.
func (w *Window) wrapEvent(ev *dom.Event) js.Value {
	d := eventData(ev)
	if d != nil && d.wrapper != nil && (d.wrapperW == nil || d.wrapperW == w) {
		return d.wrapper.Value()
	}
	if o := w.eventWrappers[ev]; o != nil {
		return o.Value()
	}
	foreign := d != nil && d.wrapper != nil
	if foreign && len(w.eventWrappers) > 10000 {
		w.eventWrappers = map[*dom.Event]*js.Object{}
	}
	cl := w.classes[ev.Interface]
	if cl == nil || !cl.JS.InstanceOf(cl.Proto()) && false {
		cl = w.classes["Event"]
	}
	if !w.isEventClass(cl) {
		cl = w.classes["Event"]
	}
	o := w.rt.NewHostObject(cl.JS, ev)
	cl.applyUnforgeable(o) // isTrusted
	if ev.Detail == nil {
		d = &EventData{}
		ev.Detail = d
	}
	if d != nil && !foreign {
		d.wrapper, d.wrapperW = o, w
	} else {
		w.eventWrappers[ev] = o
	}
	return o.Value()
}

// eventCtorLength is the constructor's length: 2 when the init
// dictionary is required (it has required members).
func eventCtorLength(name string) int {
	switch name {
	case "PromiseRejectionEvent", "FormDataEvent":
		return 2
	case "BeforeUnloadEvent":
		return 0 // no constructor
	}
	return 1
}

func (w *Window) isEventClass(cl *Class) bool {
	for c := cl; c != nil; c = c.Parent {
		if c.Name == "Event" {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Event handlers (on* attributes)

type handlerSlot struct {
	typ      string
	fn       js.Value // compiled function or null
	src      string   // uncompiled content attribute source
	pending  bool
	el       *dom.Node // element providing the scope for content attributes
	target   dom.EventTarget
	listener *dom.Listener
}

const handlersKey = "webapi.handlers"

func (w *Window) slotMap(t dom.EventTarget) map[string]*handlerSlot {
	switch x := t.(type) {
	case *dom.Node:
		m, _ := x.UserData(handlersKey).(map[string]*handlerSlot)
		if m == nil {
			m = map[string]*handlerSlot{}
			x.SetUserData(handlersKey, m)
		}
		return m
	case handlerHost:
		return x.handlerMap()
	}
	return nil
}

func (w *Window) slot(t dom.EventTarget, typ string, create bool) *handlerSlot {
	m := w.slotMap(t)
	if m == nil {
		return nil
	}
	s := m[typ]
	if s == nil && create {
		s = &handlerSlot{typ: typ, fn: js.Null, target: t}
		m[typ] = s
	}
	return s
}

func (w *Window) activateSlot(s *handlerSlot) {
	if s.listener != nil {
		return
	}
	s.listener = &dom.Listener{Type: s.typ, Callback: s, Owner: w, Passive: defaultPassive(s.typ, s.target)}
	s.target.Listeners().Add(s.listener)
	w.watchStorageListener(s.target, s.typ) // onstorage (webstorage.go)
}

func (w *Window) deactivateSlot(s *handlerSlot) {
	if s.listener != nil {
		s.target.Listeners().RemoveListener(s.listener)
		s.listener = nil
	}
}

// SetEventHandler sets the on<typ> IDL attribute of t.
func (w *Window) SetEventHandler(t dom.EventTarget, typ string, v js.Value) {
	if !v.IsObject() {
		if s := w.slot(t, typ, false); s != nil {
			s.fn, s.pending, s.src = js.Null, false, ""
			w.deactivateSlot(s)
		}
		return
	}
	s := w.slot(t, typ, true)
	if s == nil {
		return
	}
	s.fn, s.pending, s.src = v, false, ""
	w.activateSlot(s)
}

// EventHandler returns the on<typ> IDL attribute of t (compiling a
// content attribute lazily).
func (w *Window) EventHandler(t dom.EventTarget, typ string) js.Value {
	s := w.slot(t, typ, false)
	if s == nil {
		return js.Null
	}
	if s.pending {
		w.compileSlot(s)
	}
	return s.fn
}

// setHandlerSource records an uncompiled content attribute handler.
func (w *Window) setHandlerSource(t dom.EventTarget, typ, src string, el *dom.Node) {
	s := w.slot(t, typ, true)
	if s == nil {
		return
	}
	s.src, s.pending, s.el, s.fn = src, true, el, js.Null
	w.activateSlot(s)
}

func (w *Window) compileSlot(s *handlerSlot) {
	s.pending = false
	s.fn = js.Null
	// a content attribute handler is not compiled when scripting is
	// disabled for its document (a sandboxed frame without allow-scripts)
	if d := w.doc; s.el != nil && s.el.OwnerDocument != nil {
		if !s.el.OwnerDocument.ScriptingEnabled {
			return
		}
	} else if d != nil && !d.ScriptingEnabled {
		return
	}
	// CSP script-src-attr (csp.go): a blocked handler stays null and is
	// reported once, at the element, when first needed (dispatch or the
	// IDL getter), as in Chromium
	if s.el != nil && !w.cspAllowsInline(csp.InlineScriptAttr, s.el, s.src) {
		s.src = ""
		return
	}
	params := "event"
	if s.typ == "error" {
		if _, isWin := s.target.(*Window); isWin {
			params = "event, source, lineno, colno, error"
		}
	}
	// Validate the attribute source as a standalone FunctionBody before
	// wrapping it in the scope factory so malformed source cannot break
	// out of the wrapper and execute at compile time.
	if _, err := syntax.ParseFunctionPartsInterruptible("on"+s.typ, params, s.src, false, false, w.hostInterrupted); err != nil {
		if !errors.Is(err, syntax.ErrInterrupted) {
			w.reportException(w.rt.NewError(js.SyntaxErrorKind, "%s", err.Error()))
		}
		return
	}
	src := fmt.Sprintf("(function(__wa_d,__wa_f,__wa_e){with(__wa_d)with(__wa_f)with(__wa_e)return function on%s(%s){\n%s\n};})", s.typ, params, s.src)
	name := "on" + s.typ
	if w.doc != nil {
		name = w.doc.URL
	}
	factory, err := w.rt.RunScript(name, src)
	if err != nil {
		w.reportException(err)
		return
	}
	empty := w.rt.NewObject()
	empty.SetPrototype(nil)
	docV, formV, elV := empty.Value(), empty.Value(), empty.Value()
	if s.el != nil {
		elV = w.Wrap(s.el)
		if s.el.OwnerDocument != nil {
			docV = w.Wrap(&s.el.OwnerDocument.Node)
		}
		if s.el.IsHTML() && s.el.IsFormControl() {
			if f := s.el.FormOwner(); f != nil {
				formV = w.Wrap(f)
			}
		}
	}
	fn, err := w.rt.Call(factory, js.Undefined, docV, formV, elV)
	if err != nil {
		w.reportException(err)
		return
	}
	s.fn = fn
}

func (w *Window) runHandler(s *handlerSlot, ev *dom.Event, this, evObj js.Value) {
	if s.pending {
		w.compileSlot(s)
	}
	if !s.fn.IsCallable() || w.closedRealmObject(s.fn.Object()) {
		return // see invoke: a removed frame's function does not run
	}
	var ret js.Value
	var ok bool
	_, isWin := ev.CurrentTarget.(*Window)
	if s.typ == "error" && isWin && ev.Interface == "ErrorEvent" {
		d := eventData(ev)
		if d == nil {
			d = &EventData{}
		}
		ret, ok = w.CallFunction(s.fn, this, js.String(d.Message), js.String(d.Filename), js.Number(float64(d.Lineno)), js.Number(float64(d.Colno)), d.value("error"))
		if ok && ret.IsBool() && ret.BoolValue() {
			ev.PreventDefault()
		}
		return
	}
	ret, ok = w.CallFunction(s.fn, this, evObj)
	if !ok {
		return
	}
	if ev.Type == "beforeunload" && ev.Interface == "BeforeUnloadEvent" {
		if !ret.IsNullish() {
			ev.PreventDefault()
			if d := eventData(ev); d != nil {
				d.setValue("returnValue", js.String(w.rt.ToGoString(ret)))
			}
		}
		return
	}
	if ret.IsBool() && !ret.BoolValue() {
		ev.PreventDefault()
	}
}

// Event handler name lists.
var globalHandlerNames = strings.Fields(`abort auxclick beforeinput beforematch beforetoggle blur cancel canplay
canplaythrough change click close contextlost contextmenu contextrestored copy cuechange cut dblclick drag
dragend dragenter dragleave dragover dragstart drop durationchange emptied ended error focus formdata input
invalid keydown keypress keyup load loadeddata loadedmetadata loadstart mousedown mouseenter mouseleave
mousemove mouseout mouseover mouseup paste pause play playing progress ratechange reset resize scroll
scrollend securitypolicyviolation seeked seeking select slotchange stalled submit suspend timeupdate toggle
volumechange waiting wheel pointerdown pointerup pointermove pointerover pointerout pointerenter pointerleave
pointercancel gotpointercapture lostpointercapture animationstart animationend animationiteration
animationcancel transitionstart transitionend transitionrun transitioncancel selectstart selectionchange`)

var windowHandlerNames = strings.Fields(`afterprint beforeprint beforeunload hashchange languagechange message
messageerror offline online pagehide pagereveal pageshow pageswap popstate rejectionhandled storage
unhandledrejection unload`)

// window-reflecting body element event handlers.
var bodyWindowHandlers = func() map[string]bool {
	m := map[string]bool{"blur": true, "error": true, "focus": true, "load": true, "resize": true, "scroll": true}
	for _, n := range windowHandlerNames {
		m[n] = true
	}
	return m
}()

var knownHandler = func() map[string]bool {
	m := map[string]bool{"readystatechange": true, "visibilitychange": true}
	for _, n := range globalHandlerNames {
		m[n] = true
	}
	for _, n := range windowHandlerNames {
		m[n] = true
	}
	return m
}()

// Handlers defines on<name> event handler IDL attributes on the class.
func (cl *Class) Handlers(names ...string) *Class {
	w := cl.W
	for _, n := range names {
		typ := n
		def := cl.Prop
		if lenientThisHandlers[typ] && (typ != "readystatechange" || cl.Name == "Document") {
			def = cl.LenientProp
		}
		def("on"+typ, func(c *Call) js.Value {
			return w.EventHandler(w.handlerTarget(c, typ), typ)
		}, func(c *Call, v js.Value) {
			w.SetEventHandler(w.handlerTarget(c, typ), typ, v)
		})
	}
	return cl
}

// lenientThisHandlers are the [LegacyLenientThis] event handler
// attributes (GlobalEventHandlers onmouseenter/onmouseleave, Document
// onreadystatechange).
var lenientThisHandlers = map[string]bool{"mouseenter": true, "mouseleave": true, "readystatechange": true}

// handlerTarget maps `this` to the target owning handler typ (body and
// frameset forward window handlers to the window).
func (w *Window) handlerTarget(c *Call, typ string) dom.EventTarget {
	h := c.Host()
	if n, ok := h.(*dom.Node); ok {
		if bodyWindowHandlers[typ] && (n.IsHTMLElement("body") || n.IsHTMLElement("frameset")) {
			if n.OwnerDocument == w.doc {
				return w
			}
		}
		return n
	}
	if t, ok := h.(dom.EventTarget); ok {
		return t
	}
	c.TypeError("Illegal invocation")
	return nil
}

// contentAttrHandler handles a change of an on* content attribute.
func (w *Window) contentAttrHandler(el *dom.Node, name string) {
	if !strings.HasPrefix(name, "on") || len(name) < 3 || el.Type != dom.ElementNode {
		return
	}
	if !el.IsHTML() && !el.IsSVG() {
		return
	}
	typ := name[2:]
	smil := smilHandlerEvent(el, name) // onbegin → beginEvent (svg_anim.go)
	if smil != "" {
		typ = smil
	} else if !knownHandler[typ] && !w.touchHandlerType(typ) { // (touch.go)
		return
	}
	var t dom.EventTarget = el
	if bodyWindowHandlers[typ] && (el.IsHTMLElement("body") || el.IsHTMLElement("frameset")) {
		if el.OwnerDocument != w.doc {
			return
		}
		t = w
	} else if smil == "" && !w.isGlobalHandler(typ) && !w.touchHandlerType(typ) {
		return
	}
	v, ok := el.GetAttribute(name)
	if !ok {
		if s := w.slot(t, typ, false); s != nil && (s.el == el || s.pending) {
			s.fn, s.pending, s.src = js.Null, false, ""
			w.deactivateSlot(s)
		}
		return
	}
	w.setHandlerSource(t, typ, v, el)
}

func (w *Window) isGlobalHandler(typ string) bool {
	for _, n := range globalHandlerNames {
		if n == typ {
			return true
		}
	}
	return false
}

// ScanHandlers registers the content attribute event handlers of the
// subtree at root now, ahead of the window's own mutation hook: the
// engine fires the initial about:blank load of a parser-inserted frame
// during its insertion, before that hook has seen the element.
func (w *Window) ScanHandlers(root *dom.Node) {
	if w.closed || root == nil || root.OwnerDocument != w.doc {
		return
	}
	w.scanHandlers(root)
}

// scanHandlers registers content attribute handlers in a subtree.
func (w *Window) scanHandlers(root *dom.Node) {
	root.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			for _, a := range n.Attrs {
				if a.Namespace == "" && strings.HasPrefix(a.Name, "on") {
					typ := a.Name[2:]
					if smil := smilHandlerEvent(n, a.Name); smil != "" {
						typ = smil
					}
					if s := w.slotFor(n, typ); s == nil {
						w.contentAttrHandler(n, a.Name)
					}
				}
			}
		}
		return true
	})
}

// slotFor returns an existing slot for a content attribute (nil if none).
func (w *Window) slotFor(el *dom.Node, typ string) *handlerSlot {
	var t dom.EventTarget = el
	if bodyWindowHandlers[typ] && (el.IsHTMLElement("body") || el.IsHTMLElement("frameset")) {
		t = w
	}
	m := w.slotMap(t)
	if m == nil {
		return nil
	}
	return m[typ]
}

// ---------------------------------------------------------------------------
// Core classes: DOMException, EventTarget, Event and subclasses,
// AbortController/AbortSignal.

var domExceptionConsts = []struct {
	name string
	code int
}{
	{"INDEX_SIZE_ERR", 1}, {"DOMSTRING_SIZE_ERR", 2}, {"HIERARCHY_REQUEST_ERR", 3}, {"WRONG_DOCUMENT_ERR", 4},
	{"INVALID_CHARACTER_ERR", 5}, {"NO_DATA_ALLOWED_ERR", 6}, {"NO_MODIFICATION_ALLOWED_ERR", 7},
	{"NOT_FOUND_ERR", 8}, {"NOT_SUPPORTED_ERR", 9}, {"INUSE_ATTRIBUTE_ERR", 10}, {"INVALID_STATE_ERR", 11},
	{"SYNTAX_ERR", 12}, {"INVALID_MODIFICATION_ERR", 13}, {"NAMESPACE_ERR", 14}, {"INVALID_ACCESS_ERR", 15},
	{"VALIDATION_ERR", 16}, {"TYPE_MISMATCH_ERR", 17}, {"SECURITY_ERR", 18}, {"NETWORK_ERR", 19},
	{"ABORT_ERR", 20}, {"URL_MISMATCH_ERR", 21}, {"QUOTA_EXCEEDED_ERR", 22}, {"TIMEOUT_ERR", 23},
	{"INVALID_NODE_TYPE_ERR", 24}, {"DATA_CLONE_ERR", 25},
}

// newDOMException creates a JS DOMException object. The name
// "QuotaExceededError" creates a QuotaExceededError instance (WebIDL: the
// DOMException name is deprecated in favour of the interface) with null
// quota and requested.
func (w *Window) newDOMException(name, msg string) js.Value {
	var o *js.Object
	if name == "QuotaExceededError" && w.classes["QuotaExceededError"] != nil {
		o = w.rt.NewHostObject(w.classes["QuotaExceededError"].JS, &quotaExceededError{DOMException: dom.DOMException{Name: name, Message: msg}})
	} else {
		o = w.rt.NewHostObject(w.classes["DOMException"].JS, &dom.DOMException{Name: name, Message: msg})
	}
	// A DOMException the platform throws carries an own "stack" (Blink
	// attaches one); one made by script with new DOMException() has none.
	w.rt.CaptureStackTrace(o)
	return o.Value()
}

// quotaExceededError is the host of QuotaExceededError objects.
type quotaExceededError struct {
	dom.DOMException
	quota, requested float64
	hasQuota, hasReq bool
}

// setQuota copies the quota and requested amount of q into the
// QuotaExceededError v (structured clone).
func (w *Window) setQuota(v js.Value, q *quotaExceededError) {
	if o := v.Object(); o != nil {
		if e, ok := o.Host().(*quotaExceededError); ok {
			e.quota, e.requested, e.hasQuota, e.hasReq = q.quota, q.requested, q.hasQuota, q.hasReq
		}
	}
}

// domExceptionOf returns the DOMException behind a DOMException or
// QuotaExceededError host value.
func domExceptionOf(h any) (*dom.DOMException, bool) {
	switch e := h.(type) {
	case *dom.DOMException:
		return e, true
	case *quotaExceededError:
		return &e.DOMException, true
	}
	return nil, false
}

// NewDOMException is the exported form of newDOMException.
func (w *Window) NewDOMException(name, msg string) js.Value { return w.newDOMException(name, msg) }

func (w *Window) installCore() {
	// DOMException inherits from Error.prototype.
	de := w.DefineClass("DOMException", "", func(c *Call) js.Value {
		e := &dom.DOMException{Name: c.StrOr(1, "Error"), Message: c.StrOr(0, "")}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 0)
	if errCtor, err := w.global.Get(w.rt, "Error"); err == nil && errCtor.IsObject() {
		if ep, err := errCtor.Object().Get(w.rt, "prototype"); err == nil && ep.IsObject() {
			de.Proto().SetPrototype(ep.Object())
		}
	}
	deOf := func(c *Call) *dom.DOMException {
		if e, ok := domExceptionOf(c.Host()); ok {
			return e
		}
		c.TypeError("Illegal invocation")
		return nil
	}
	de.Getter("name", func(c *Call) js.Value { return Str(deOf(c).Name) })
	de.Getter("message", func(c *Call) js.Value { return Str(deOf(c).Message) })
	de.Getter("code", func(c *Call) js.Value { return Int(deOf(c).Code()) })
	for _, k := range domExceptionConsts {
		de.Const(k.name, float64(k.code))
	}
	// QuotaExceededError (WebIDL 4.4): a DOMException subclass carrying the
	// quota and the requested amount.
	qe := w.DefineClass("QuotaExceededError", "DOMException", func(c *Call) js.Value {
		e := &quotaExceededError{DOMException: dom.DOMException{Name: "QuotaExceededError", Message: c.StrOr(0, "")}}
		if v := c.Arg(1); !v.IsNullish() {
			o := v.Object()
			if o == nil {
				c.TypeError("Failed to construct 'QuotaExceededError': The provided value is not of type 'QuotaExceededErrorOptions'.")
			}
			num := func(k string) (float64, bool) {
				x := c.Get(o, k)
				if x.IsUndefined() {
					return 0, false
				}
				f := w.toNum(x)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					c.TypeError("Failed to construct 'QuotaExceededError': The provided double value is non-finite.")
				}
				if f < 0 {
					c.RangeError("Failed to construct 'QuotaExceededError': The %s must be non-negative.", k)
				}
				return f, true
			}
			e.quota, e.hasQuota = num("quota")
			e.requested, e.hasReq = num("requested")
			if e.hasQuota && e.hasReq && e.requested < e.quota {
				c.RangeError("Failed to construct 'QuotaExceededError': The requested amount must not be less than the quota.")
			}
		}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 0)
	qeOf := func(c *Call) *quotaExceededError { return HostAs[*quotaExceededError](c) }
	qe.Getter("quota", func(c *Call) js.Value {
		if e := qeOf(c); e.hasQuota {
			return Num(e.quota)
		}
		return js.Null
	})
	qe.Getter("requested", func(c *Call) js.Value {
		if e := qeOf(c); e.hasReq {
			return Num(e.requested)
		}
		return js.Null
	})

	// EventTarget
	et := w.DefineClass("EventTarget", "", func(c *Call) js.Value {
		t := &Target{}
		t.obj = c.This.Object()
		t.obj.SetHost(t)
		return js.Undefined
	}, 0)
	et.Method("addEventListener", 2, func(c *Call) js.Value {
		c.Need(2)
		t := w.thisTarget(c)
		typ := c.Str(0)
		cb := c.Arg(1)
		if !cb.IsNullish() && !cb.IsObject() {
			c.TypeError("parameter 2 is not of type 'Object'.")
		}
		l := &dom.Listener{Type: typ}
		var signal *AbortSignal
		if o := c.Arg(2).Object(); o != nil {
			l.Capture = c.RT.ToBoolean(c.Get(o, "capture"))
			l.Once = c.RT.ToBoolean(c.Get(o, "once"))
			if pv := c.Get(o, "passive"); pv.IsUndefined() {
				l.Passive = defaultPassive(typ, t)
			} else {
				l.Passive = c.RT.ToBoolean(pv)
			}
			if sv := c.Get(o, "signal"); !sv.IsUndefined() {
				s, _ := w.abortSignalOf(sv)
				if s == nil {
					c.TypeError("Failed to read the 'signal' property from 'AddEventListenerOptions': Failed to convert value to 'AbortSignal'.")
				}
				signal = s
			}
		} else {
			l.Capture = c.Bool(2)
			l.Passive = defaultPassive(typ, t)
		}
		if cb.IsNullish() {
			return js.Undefined
		}
		if w.scr != nil && w.scriptletBlockAEL(t, typ, cb) {
			return js.Undefined
		}
		l.Callback = cb.Object()
		l.Owner = w
		if signal != nil && signal.Aborted {
			return js.Undefined
		}
		if t.Listeners().Add(l) && signal != nil {
			ll := t.Listeners()
			signal.AddAlgorithm(func() { ll.RemoveListener(l) })
		}
		w.watchStorageListener(t, typ) // webstorage.go
		return js.Undefined
	})
	et.Method("removeEventListener", 2, func(c *Call) js.Value {
		c.Need(2)
		t := w.thisTarget(c)
		cb := c.Arg(1).Object()
		if cb == nil {
			return js.Undefined
		}
		capture := false
		if o := c.Arg(2).Object(); o != nil {
			capture = c.RT.ToBoolean(c.Get(o, "capture"))
		} else {
			capture = c.Bool(2)
		}
		t.Listeners().Remove(c.Str(0), cb, capture)
		return js.Undefined
	})
	et.Method("dispatchEvent", 1, func(c *Call) js.Value {
		c.Need(1)
		t := w.thisTarget(c)
		ev, ok := ArgHost[*dom.Event](c, 0)
		if !ok {
			c.TypeError("parameter 1 is not of type 'Event'.")
		}
		if !ev.Initialized() {
			c.DOMError("InvalidStateError", "The event provided is uninitialized.")
		}
		if ev.Dispatching() {
			c.DOMError("InvalidStateError", "The event is already being dispatched.")
		}
		ev.IsTrusted = false
		return Bool(dom.DispatchTo(t, ev, w.invoke))
	})

	w.installEventClasses()
	w.installSecurityPolicyViolationEvent()
	w.installAbort()
}

func (w *Window) thisTarget(c *Call) dom.EventTarget {
	if t, ok := c.Host().(dom.EventTarget); ok {
		return t
	}
	c.TypeError("Illegal invocation")
	return nil
}

// evMember describes an event attribute backed by EventData.
type evMember struct {
	name  string
	kind  byte // d double, l long, b bool, s string, v any (Values), n nullable string (Values), t target, w window/null
	field string
}

func (m evMember) fieldName() string {
	if m.field != "" {
		return m.field
	}
	r := []rune(m.name)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

type evClass struct {
	name, parent string
	members      []evMember
}

var mouseMembers = []evMember{{"screenX", 'd', ""}, {"screenY", 'd', ""}, {"clientX", 'd', ""}, {"clientY", 'd', ""},
	{"ctrlKey", 'b', ""}, {"shiftKey", 'b', ""}, {"altKey", 'b', ""}, {"metaKey", 'b', ""},
	{"button", 'l', ""}, {"buttons", 'l', ""}, {"relatedTarget", 't', ""}, {"movementX", 'd', ""}, {"movementY", 'd', ""}}

var eventClasses = []evClass{
	{"UIEvent", "Event", []evMember{{"view", 'w', ""}, {"detail", 'l', ""}}},
	{"MouseEvent", "UIEvent", mouseMembers},
	{"PointerEvent", "MouseEvent", []evMember{{"pointerId", 'l', "PointerID"}, {"width", 'd', ""}, {"height", 'd', ""},
		{"pressure", 'd', ""}, {"tangentialPressure", 'd', "TangentialPress"}, {"tiltX", 'l', ""}, {"tiltY", 'l', ""},
		{"twist", 'l', ""}, {"pointerType", 's', ""}, {"isPrimary", 'b', ""}}},
	{"WheelEvent", "MouseEvent", []evMember{{"deltaX", 'd', ""}, {"deltaY", 'd', ""}, {"deltaZ", 'd', ""}, {"deltaMode", 'l', ""}}},
	{"DragEvent", "MouseEvent", []evMember{{"dataTransfer", 'v', ""}}},
	{"KeyboardEvent", "UIEvent", []evMember{{"key", 's', ""}, {"code", 's', ""}, {"location", 'l', ""},
		{"ctrlKey", 'b', ""}, {"shiftKey", 'b', ""}, {"altKey", 'b', ""}, {"metaKey", 'b', ""},
		{"repeat", 'b', ""}, {"isComposing", 'b', ""}, {"charCode", 'l', ""}, {"keyCode", 'l', ""}}},
	{"FocusEvent", "UIEvent", []evMember{{"relatedTarget", 't', ""}}},
	{"InputEvent", "UIEvent", []evMember{{"data", 'n', ""}, {"isComposing", 'b', ""}, {"inputType", 's', ""}, {"dataTransfer", 'v', ""}}},
	{"CompositionEvent", "UIEvent", []evMember{{"data", 's', ""}}},
	{"CustomEvent", "Event", []evMember{{"detail", 'v', ""}}},
	{"ErrorEvent", "Event", []evMember{{"message", 's', ""}, {"filename", 's', ""}, {"lineno", 'l', ""}, {"colno", 'l', ""}, {"error", 'v', ""}}},
	{"PromiseRejectionEvent", "Event", []evMember{{"promise", 'v', ""}, {"reason", 'v', ""}}},
	{"MessageEvent", "Event", []evMember{{"data", 'v', ""}, {"origin", 's', ""}, {"lastEventId", 's', "LastEventID"}, {"source", 'v', ""}, {"ports", 'v', ""}}},
	{"HashChangeEvent", "Event", []evMember{{"oldURL", 's', "OldURL"}, {"newURL", 's', "NewURL"}}},
	{"PopStateEvent", "Event", []evMember{{"state", 'v', ""}, {"hasUAVisualTransition", 'b', "Persisted"}}},
	{"PageTransitionEvent", "Event", []evMember{{"persisted", 'b', ""}}},
	{"ProgressEvent", "Event", []evMember{{"lengthComputable", 'b', ""}, {"loaded", 'd', ""}, {"total", 'd', ""}}},
	{"SubmitEvent", "Event", []evMember{{"submitter", 't', "Submitter"}}},
	{"FormDataEvent", "Event", []evMember{{"formData", 'v', ""}}},
	{"AnimationEvent", "Event", []evMember{{"animationName", 's', ""}, {"elapsedTime", 'd', ""}, {"pseudoElement", 's', ""}}},
	{"TransitionEvent", "Event", []evMember{{"propertyName", 's', ""}, {"elapsedTime", 'd', ""}, {"pseudoElement", 's', ""}}},
	{"BeforeUnloadEvent", "Event", nil},
	{"StorageEvent", "Event", []evMember{{"key", 'n', ""}, {"oldValue", 'n', ""}, {"newValue", 'n', ""}, {"url", 's', "NewURL"}, {"storageArea", 'v', ""}}},
	{"CloseEvent", "Event", []evMember{{"wasClean", 'b', ""}, {"code", 'l', "CloseCode"}, {"reason", 's', ""}}},
	{"MediaQueryListEvent", "Event", []evMember{{"media", 's', ""}, {"matches", 'b', ""}}},
	{"ToggleEvent", "Event", []evMember{{"oldState", 's', ""}, {"newState", 's', ""}}},
	{"ClipboardEvent", "Event", []evMember{{"clipboardData", 'v', ""}}},
}

func (w *Window) installEventClasses() {
	ev := w.DefineClass("Event", "", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		w.initEventDict(c, e, c.Arg(1).Object())
		e.TimeStamp = w.nowMS()
		e.Detail = &EventData{wrapper: c.This.Object(), wrapperW: w}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	ev.Const("NONE", 0).Const("CAPTURING_PHASE", 1).Const("AT_TARGET", 2).Const("BUBBLING_PHASE", 3)
	evh := func(c *Call) *dom.Event { return HostAs[*dom.Event](c) }
	ev.Getter("type", func(c *Call) js.Value { return Str(evh(c).Type) })
	ev.Getter("target", func(c *Call) js.Value { return w.TargetValue(evh(c).Target) })
	ev.Getter("srcElement", func(c *Call) js.Value { return w.TargetValue(evh(c).Target) })
	ev.Getter("currentTarget", func(c *Call) js.Value { return w.TargetValue(evh(c).CurrentTarget) })
	ev.Getter("eventPhase", func(c *Call) js.Value { return Int(int(evh(c).Phase)) })
	ev.Getter("bubbles", func(c *Call) js.Value { return Bool(evh(c).Bubbles) })
	ev.Getter("cancelable", func(c *Call) js.Value { return Bool(evh(c).Cancelable) })
	ev.Getter("composed", func(c *Call) js.Value { return Bool(evh(c).Composed) })
	ev.Getter("defaultPrevented", func(c *Call) js.Value { return Bool(evh(c).DefaultPrevented()) })
	ev.UnforgeableProp("isTrusted", func(c *Call) js.Value { return Bool(evh(c).IsTrusted) }, nil)
	ev.Getter("timeStamp", func(c *Call) js.Value { return Num(evh(c).TimeStamp) })
	ev.Prop("returnValue", func(c *Call) js.Value { return Bool(!evh(c).DefaultPrevented()) },
		func(c *Call, v js.Value) { evh(c).SetReturnValue(c.RT.ToBoolean(v)) })
	ev.Prop("cancelBubble", func(c *Call) js.Value { return Bool(evh(c).PropagationStopped()) },
		func(c *Call, v js.Value) { evh(c).SetCancelBubble(c.RT.ToBoolean(v)) })
	ev.Method("stopPropagation", 0, func(c *Call) js.Value { evh(c).StopPropagation(); return js.Undefined })
	ev.Method("stopImmediatePropagation", 0, func(c *Call) js.Value { evh(c).StopImmediatePropagation(); return js.Undefined })
	ev.Method("preventDefault", 0, func(c *Call) js.Value { evh(c).PreventDefault(); return js.Undefined })
	ev.Method("composedPath", 0, func(c *Call) js.Value {
		var vals []js.Value
		for _, t := range evh(c).ComposedPath() {
			vals = append(vals, w.TargetValue(t))
		}
		return w.NewArray(vals...)
	})
	ev.Method("initEvent", 1, func(c *Call) js.Value {
		c.Need(1)
		evh(c).InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		return js.Undefined
	})

	dataOf := func(c *Call) *EventData {
		e := evh(c)
		d := eventData(e)
		if d == nil {
			d = &EventData{}
			if e.Detail == nil {
				e.Detail = d
			}
		}
		return d
	}
	for _, ec := range eventClasses {
		ec := ec
		cl := w.DefineClass(ec.name, ec.parent, func(c *Call) js.Value {
			c.Need(1)
			e := dom.NewEvent(c.Str(0), false, false)
			e.Interface = ec.name
			e.TimeStamp = w.nowMS()
			d := &EventData{wrapper: c.This.Object(), wrapperW: w}
			e.Detail = d
			dict := c.Arg(1).Object()
			if !c.Arg(1).IsNullish() && dict == nil {
				c.TypeError("Failed to construct '%s': The provided value is not of type '%sInit'.", ec.name, ec.name)
			}
			w.initEventDict(c, e, dict)
			// all members of the class chain
			for cc := ec; ; {
				for _, m := range cc.members {
					old := c.enterMember(cc.name+"Init", m.name)
					w.initMember(c, e, d, m, dict)
					c.member = old
				}
				p := findEvClass(cc.parent)
				if p == nil {
					break
				}
				cc = *p
			}
			if ec.name == "PromiseRejectionEvent" {
				if d.value("promise").IsUndefined() {
					c.RequiredMember("PromiseRejectionEventInit", "promise")
				}
			}
			c.This.Object().SetHost(e)
			return js.Undefined
		}, eventCtorLength(ec.name))
		for _, m := range ec.members {
			m := m
			cl.Getter(m.name, func(c *Call) js.Value { return w.memberValue(evh(c), dataOf(c), m) })
		}
	}
	// Legacy / computed members.
	ui := w.classes["UIEvent"]
	ui.Getter("which", func(c *Call) js.Value {
		e := evh(c)
		d := dataOf(c)
		switch e.Interface {
		case "KeyboardEvent":
			if d.KeyCode != 0 {
				return Int(d.KeyCode)
			}
			return Int(d.CharCode)
		case "MouseEvent", "PointerEvent", "WheelEvent", "DragEvent":
			return Int(d.Button + 1)
		}
		return Int(0)
	})
	ui.Method("initUIEvent", 1, func(c *Call) js.Value {
		evh(c).InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		dataOf(c).Detail = c.Long(4)
		return js.Undefined
	})
	me := w.classes["MouseEvent"]
	scroll := func() (float64, float64) { return w.host.Scroll() }
	me.Getter("pageX", func(c *Call) js.Value { x, _ := scroll(); return Num(dataOf(c).ClientX + x) })
	me.Getter("pageY", func(c *Call) js.Value { _, y := scroll(); return Num(dataOf(c).ClientY + y) })
	me.Getter("x", func(c *Call) js.Value { return Num(dataOf(c).ClientX) })
	me.Getter("y", func(c *Call) js.Value { return Num(dataOf(c).ClientY) })
	me.Getter("layerX", func(c *Call) js.Value { x, _ := scroll(); return Num(dataOf(c).ClientX + x) })
	me.Getter("layerY", func(c *Call) js.Value { _, y := scroll(); return Num(dataOf(c).ClientY + y) })
	offset := func(c *Call, xAxis bool) js.Value {
		e, d := evh(c), dataOf(c)
		if n, ok := e.Target.(*dom.Node); ok && n.Type == dom.ElementNode {
			if r, ok := w.clientRect(n); ok {
				if xAxis {
					return Num(d.ClientX - r.Min.X)
				}
				return Num(d.ClientY - r.Min.Y)
			}
		}
		if xAxis {
			return Num(d.ClientX)
		}
		return Num(d.ClientY)
	}
	me.Getter("offsetX", func(c *Call) js.Value { return offset(c, true) })
	me.Getter("offsetY", func(c *Call) js.Value { return offset(c, false) })
	modState := func(c *Call) js.Value {
		d := dataOf(c)
		switch c.Str(0) {
		case "Control":
			return Bool(d.CtrlKey)
		case "Shift":
			return Bool(d.ShiftKey)
		case "Alt":
			return Bool(d.AltKey)
		case "Meta":
			return Bool(d.MetaKey)
		}
		return Bool(false)
	}
	me.Method("getModifierState", 1, modState)
	me.Method("initMouseEvent", 1, func(c *Call) js.Value {
		e, d := evh(c), dataOf(c)
		e.InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		e.Interface = "MouseEvent"
		d.Detail = c.Long(4)
		d.ScreenX, d.ScreenY, d.ClientX, d.ClientY = c.Num(5), c.Num(6), c.Num(7), c.Num(8)
		d.CtrlKey, d.AltKey, d.ShiftKey, d.MetaKey = c.Bool(9), c.Bool(10), c.Bool(11), c.Bool(12)
		d.Button = c.Long(13)
		if t := w.targetOf(c.Arg(14)); t != nil {
			e.RelatedTarget = t
		}
		return js.Undefined
	})
	pe := w.classes["PointerEvent"]
	pe.Method("getCoalescedEvents", 0, func(c *Call) js.Value { return w.NewArray(c.This) })
	pe.Method("getPredictedEvents", 0, func(c *Call) js.Value { return w.NewArray() })
	we := w.classes["WheelEvent"]
	we.Const("DOM_DELTA_PIXEL", 0).Const("DOM_DELTA_LINE", 1).Const("DOM_DELTA_PAGE", 2)
	ke := w.classes["KeyboardEvent"]
	ke.Const("DOM_KEY_LOCATION_STANDARD", 0).Const("DOM_KEY_LOCATION_LEFT", 1).Const("DOM_KEY_LOCATION_RIGHT", 2).Const("DOM_KEY_LOCATION_NUMPAD", 3)
	ke.Method("getModifierState", 1, modState)
	ke.Method("initKeyboardEvent", 1, func(c *Call) js.Value {
		e, d := evh(c), dataOf(c)
		e.InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		d.Key = c.StrOr(4, "")
		d.Location = c.LongOr(5, 0)
		d.CtrlKey, d.AltKey, d.ShiftKey, d.MetaKey = c.Bool(6), c.Bool(7), c.Bool(8), c.Bool(9)
		return js.Undefined
	})
	w.classes["InputEvent"].Method("getTargetRanges", 0, func(c *Call) js.Value { return w.NewArray() })
	w.classes["CustomEvent"].Method("initCustomEvent", 1, func(c *Call) js.Value {
		evh(c).InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		dataOf(c).setValue("detail", c.Arg(3))
		return js.Undefined
	})
	w.classes["StorageEvent"].Method("initStorageEvent", 1, func(c *Call) js.Value {
		c.Need(1)
		evh(c).InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		d := dataOf(c)
		for i, name := range [...]string{"key", "oldValue", "newValue"} {
			if v := c.Arg(3 + i); v.IsNullish() {
				d.setValue(name, js.Null)
			} else {
				d.setValue(name, Str(c.Str(3+i)))
			}
		}
		d.NewURL = c.StrOr(6, "")
		area := c.Arg(7)
		if !area.IsNullish() && !isStorageObject(area) {
			c.TypeError("Failed to execute 'initStorageEvent' on 'StorageEvent': parameter 8 is not of type 'Storage'.")
		}
		if area.IsUndefined() {
			area = js.Null
		}
		d.setValue("storageArea", area)
		return js.Undefined
	})
	w.classes["MessageEvent"].Method("initMessageEvent", 1, func(c *Call) js.Value {
		evh(c).InitEvent(c.Str(0), c.Bool(1), c.Bool(2))
		d := dataOf(c)
		d.setValue("data", c.Arg(3))
		d.Origin = c.StrOr(4, "")
		d.LastEventID = c.StrOr(5, "")
		return js.Undefined
	})
	bu := w.classes["BeforeUnloadEvent"]
	bu.Prop("returnValue", func(c *Call) js.Value {
		v := dataOf(c).value("returnValue")
		if v.IsUndefined() {
			return Str("")
		}
		return v
	}, func(c *Call, v js.Value) {
		s := c.W.toStr(v)
		dataOf(c).setValue("returnValue", Str(s))
		if s != "" {
			evh(c).PreventDefault()
		}
	})
}

func findEvClass(name string) *evClass {
	for i := range eventClasses {
		if eventClasses[i].name == name {
			return &eventClasses[i]
		}
	}
	return nil
}

func (w *Window) initEventDict(c *Call, e *dom.Event, dict *js.Object) {
	if dict == nil {
		return
	}
	e.Bubbles = c.RT.ToBoolean(c.Get(dict, "bubbles"))
	e.Cancelable = c.RT.ToBoolean(c.Get(dict, "cancelable"))
	e.Composed = c.RT.ToBoolean(c.Get(dict, "composed"))
}

func (w *Window) initMember(c *Call, e *dom.Event, d *EventData, m evMember, dict *js.Object) {
	var v js.Value = js.Undefined
	if dict != nil {
		v = c.Get(dict, m.name)
	}
	switch m.kind {
	case 'v':
		if m.name == "ports" {
			// sequence<MessagePort>, exposed as a FrozenArray
			var ports []js.Value
			if !v.IsUndefined() {
				for _, p := range c.Sequence(v) {
					if po := p.Object(); po == nil || !w.isClass(po, "MessagePort") {
						c.TypeError("Failed to construct 'MessageEvent': Failed to read the 'ports' property from 'MessageEventInit': Failed to convert value to 'MessagePort'.")
					}
					ports = append(ports, p)
				}
			}
			v = w.frozenArray(ports)
		}
		if m.name == "storageArea" && !v.IsNullish() && !isStorageObject(v) {
			c.TypeError("Failed to convert value to 'Storage'.")
		}
		if v.IsUndefined() && (m.name == "data" || m.name == "detail" || m.name == "state" || m.name == "source" ||
			m.name == "dataTransfer" || m.name == "clipboardData" || m.name == "storageArea" || m.name == "formData") {
			v = js.Null
		}
		d.setValue(m.name, v)
		return
	case 'n':
		if v.IsNullish() {
			d.setValue(m.name, js.Null)
			if m.name == "data" {
				d.HasData = false
			}
		} else {
			s := w.toStr(v)
			d.setValue(m.name, Str(s))
			if m.name == "data" {
				d.Data, d.HasData = s, true
			}
		}
		return
	case 't':
		if v.IsNullish() {
			return
		}
		t := w.targetOf(v)
		if t == nil {
			if m.name == "submitter" {
				c.TypeError("Failed to convert value to 'HTMLElement'.")
			}
			c.TypeError("Failed to convert value to 'EventTarget'.")
		}
		if m.name == "relatedTarget" {
			e.RelatedTarget = t
		} else if n, ok := t.(*dom.Node); ok && m.name == "submitter" {
			d.Submitter = n
		}
		return
	case 'w':
		if !v.IsNullish() {
			if o := v.Object(); o == nil || o != w.global {
				c.TypeError("Failed to convert value to 'Window'.")
			}
			d.setValue("view", v)
		}
		return
	}
	if v.IsUndefined() {
		if m.name == "pointerType" || m.name == "key" || m.name == "code" || m.name == "inputType" {
			return
		}
		if m.name == "width" || m.name == "height" {
			if e.Interface == "PointerEvent" {
				f := reflect.ValueOf(d).Elem().FieldByName(m.fieldName())
				f.SetFloat(1)
			}
		}
		return
	}
	f := reflect.ValueOf(d).Elem().FieldByName(m.fieldName())
	if !f.IsValid() {
		return
	}
	switch m.kind {
	case 'd':
		n := w.toNum(v)
		if math.IsNaN(n) || math.IsInf(n, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		f.SetFloat(n)
	case 'l':
		f.SetInt(int64(toInt32(w.toNum(v))))
	case 'b':
		f.SetBool(c.RT.ToBoolean(v))
	case 's':
		f.SetString(w.toStr(v))
	}
}

func (w *Window) memberValue(e *dom.Event, d *EventData, m evMember) js.Value {
	switch m.kind {
	case 'v', 'n':
		v := d.value(m.name)
		if v.IsUndefined() && (m.name == "dataTransfer" || m.name == "clipboardData") && d.Drag != nil {
			return w.dragDataTransfer(d.Drag)
		}
		if d.wrapperW != nil && d.wrapperW != w {
			// an event created by another (same-origin) window
			v = w.importValue(d.wrapperW, v)
		}
		if v.IsUndefined() {
			if m.kind == 'n' {
				if m.name == "data" && d.HasData {
					return Str(d.Data)
				}
				return js.Null
			}
			switch m.name {
			case "ports":
				return w.frozenArray(nil)
			case "error", "reason", "promise":
				return js.Undefined
			}
			return js.Null
		}
		return v
	case 't':
		if m.name == "relatedTarget" {
			return w.TargetValue(e.RelatedTarget)
		}
		if d.Submitter != nil {
			return w.Wrap(d.Submitter)
		}
		return js.Null
	case 'w':
		if e.IsTrusted {
			return w.global.Value()
		}
		v := d.value("view")
		if d.wrapperW != nil && d.wrapperW != w {
			v = w.importValue(d.wrapperW, v)
		}
		if v.IsUndefined() {
			return js.Null
		}
		return v
	}
	f := reflect.ValueOf(d).Elem().FieldByName(m.fieldName())
	if !f.IsValid() {
		return js.Undefined
	}
	switch m.kind {
	case 'd':
		return Num(f.Float())
	case 'l':
		return Num(float64(f.Int()))
	case 'b':
		return Bool(f.Bool())
	case 's':
		return Str(f.String())
	}
	return js.Undefined
}

// ---------------------------------------------------------------------------
// AbortController / AbortSignal

// AbortSignal is the host of a JS AbortSignal.
type AbortSignal struct {
	Target
	Aborted    bool
	Reason     js.Value
	algorithms []func()
	w          *Window
	// AbortSignal.any: a dependent signal follows its (non-dependent)
	// sources; sources list their dependents.
	dependent  bool
	sources    []*AbortSignal
	dependents []*AbortSignal
	// mirrors: signals of other same-origin realms that follow this one
	// (abortSignalOf), one per window
	mirrors []*AbortSignal
}

// abortSignalOf converts v to an AbortSignal of w's realm: v's own host,
// or, for w's membrane proxy of an AbortSignal of another same-origin
// realm (an iframe's AbortController), a signal of w that follows it.
// Brand checks do not depend on the realm; the mirror keeps every value
// in its own runtime (abort reasons are imported through the membrane).
func (w *Window) abortSignalOf(v js.Value) (*AbortSignal, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	if s, ok := o.Host().(*AbortSignal); ok {
		return s, true
	}
	h, from := w.foreignHost(o)
	src, ok := h.(*AbortSignal)
	if !ok || src.w != from {
		return nil, false
	}
	for _, m := range src.mirrors {
		if m.w == w {
			return m, true
		}
	}
	m := w.NewAbortSignal()
	if src.Aborted {
		m.Aborted, m.Reason = true, w.importValue(from, src.Reason)
		return m, true
	}
	src.mirrors = append(src.mirrors, m)
	src.AddAlgorithm(func() {
		w.enter()
		m.Abort(w.importValue(from, src.Reason))
		w.exit()
	})
	return m, true
}

// AddAlgorithm registers fn to run when the signal aborts.
func (s *AbortSignal) AddAlgorithm(fn func()) {
	if s.Aborted {
		return
	}
	s.algorithms = append(s.algorithms, fn)
}

// Abort aborts the signal with reason (undefined → AbortError DOMException).
func (s *AbortSignal) Abort(reason js.Value) {
	if s.Aborted {
		return
	}
	if reason.IsUndefined() {
		reason = s.w.newDOMException("AbortError", "signal is aborted without reason")
	}
	s.Aborted = true
	s.Reason = reason
	// "signal abort": dependents are marked aborted first, then the abort
	// steps run for the signal and afterwards for each dependent.
	var deps []*AbortSignal
	for _, d := range s.dependents {
		if !d.Aborted {
			d.Aborted, d.Reason = true, reason
			deps = append(deps, d)
		}
	}
	s.dependents = nil
	s.runAbortSteps()
	for _, d := range deps {
		d.runAbortSteps()
	}
}

func (s *AbortSignal) runAbortSteps() {
	algs := s.algorithms
	s.algorithms = nil
	for _, a := range algs {
		a()
	}
	s.w.FireEvent(s, "abort", false, false)
}

// NewAbortSignal creates a JS AbortSignal.
func (w *Window) NewAbortSignal() *AbortSignal {
	s := &AbortSignal{w: w, Reason: js.Undefined}
	s.obj = w.rt.NewHostObject(w.classes["AbortSignal"].JS, s)
	return s
}

type abortController struct {
	signal *AbortSignal
}

func (w *Window) installAbort() {
	as := w.DefineClass("AbortSignal", "EventTarget", nil, 0)
	sig := func(c *Call) *AbortSignal { return HostAs[*AbortSignal](c) }
	as.Getter("aborted", func(c *Call) js.Value { return Bool(sig(c).Aborted) })
	as.Getter("reason", func(c *Call) js.Value { return sig(c).Reason })
	as.Method("throwIfAborted", 0, func(c *Call) js.Value {
		s := sig(c)
		if s.Aborted {
			c.Throw(c.RT.Throw(s.Reason))
		}
		return js.Undefined
	})
	as.Handlers("abort")
	as.Static("abort", 0, func(c *Call) js.Value {
		s := w.NewAbortSignal()
		s.Abort(c.Arg(0))
		return s.obj.Value()
	})
	as.Static("timeout", 1, func(c *Call) js.Value {
		ms := c.Num(0)
		if ms < 0 || ms != ms {
			c.TypeError("Value is outside the 'unsigned long long' value range.")
		}
		s := w.NewAbortSignal()
		w.addTimer(ms, false, func() {
			s.Abort(w.newDOMException("TimeoutError", "signal timed out"))
		})
		return s.obj.Value()
	})
	as.Static("any", 1, func(c *Call) js.Value {
		s := w.NewAbortSignal()
		var srcs []*AbortSignal
		for _, v := range c.Sequence(c.Arg(0)) {
			src, ok := w.abortSignalOf(v)
			if !ok {
				c.TypeError("Failed to convert value to 'AbortSignal'.")
			}
			srcs = append(srcs, src)
		}
		for _, src := range srcs {
			if src.Aborted {
				s.Aborted, s.Reason = true, src.Reason
				return s.obj.Value()
			}
		}
		s.dependent = true
		add := func(src *AbortSignal) {
			for _, x := range s.sources {
				if x == src {
					return
				}
			}
			s.sources = append(s.sources, src)
			src.dependents = append(src.dependents, s)
		}
		for _, src := range srcs {
			if !src.dependent {
				add(src)
				continue
			}
			for _, ss := range src.sources {
				add(ss)
			}
		}
		return s.obj.Value()
	})

	ac := w.DefineClass("AbortController", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&abortController{signal: w.NewAbortSignal()})
		return js.Undefined
	}, 0)
	ac.Getter("signal", func(c *Call) js.Value { return HostAs[*abortController](c).signal.obj.Value() })
	ac.Method("abort", 0, func(c *Call) js.Value {
		HostAs[*abortController](c).signal.Abort(c.Arg(0))
		return js.Undefined
	})
}

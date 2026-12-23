package webapi

import (
	"strings"

	"browser/dom"
	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// Nested browsing contexts: WindowProxy objects for other windows
// (iframe.contentWindow, window.parent/top/frames[i]), cross-window
// postMessage and same-origin script access.
//
// Every window has its own js.Runtime, so objects never cross runtimes.
// A window sees another window through a proxy object created in its own
// runtime. For cross-origin windows the proxy only exposes the
// cross-origin properties (postMessage, window/self/frames, parent, top,
// length, closed, location assignment, focus/blur/close) and throws a
// SecurityError for everything else. For same-origin windows property
// access is forwarded through a membrane: primitives are copied, DOM
// nodes are wrapped by the accessing window, functions become native
// functions that call into the other runtime, and other objects become
// forwarding proxies. Event listeners remember the window that added them
// (dom.Listener.Owner) and run in that window's runtime.

// FrameHost is implemented by hosts whose documents contain frames.
type FrameHost interface {
	// FrameWindow returns the script window of the browsing context
	// nested in frame element el (nil if none or without scripting).
	FrameWindow(el *dom.Node) *Window
	// FrameDocument returns the active document of that browsing context
	// (nil if el has none).
	FrameDocument(el *dom.Node) *dom.Document
	// FrameOriginKey identifies the origin of that document for
	// same-origin checks: origin.Origin.Key() of its effective origin (""
	// if el has no nested document; "" never matches).
	FrameOriginKey(el *dom.Node) string
}

// OriginHost is implemented by hosts that know the effective origin of
// their document (inherited for about:blank/about:srcdoc, opaque for
// data:, sandboxed and error documents). Without it the origin is derived
// from the document URL (a per-window opaque origin for URLs without a
// tuple origin).
type OriginHost interface {
	Origin() origin.Origin
}

// CrossNavigator is implemented by hosts that can navigate their
// browsing context on behalf of a script of another window (source):
// cross-window location assignment. The host checks that source may
// navigate the target and runs javascript: URLs only when source is
// same origin-domain with the target's active document.
type CrossNavigator interface {
	NavigateFrom(source Host, url string, replace bool)
}

// TargetNavigator is implemented by hosts that can navigate a named
// browsing context ("_self", "_parent", "_top", "_blank" or a frame name)
// chosen by this document (form submission target).
type TargetNavigator interface {
	NavigateTarget(url, target string, replace bool)
}

// WindowOpener is an optional Host extension implementing window.open:
// url (unresolved; "" means about:blank) is navigated in the browsing
// context named target ("" means _blank) on behalf of the calling
// document. The host applies navigation authority, sandbox popup rules
// and popup blocking (transient user activation). window.open always
// returns null (no WindowProxy is handed out for new tabs: noopener).
type WindowOpener interface {
	OpenWindow(url, target string)
}

// frameState is the window's place in the frame tree.
type frameState struct {
	parent    *Window
	el        *dom.Node     // frame element in the parent document
	org       origin.Origin // effective origin set by the host
	orgSet    bool
	ownOpaque origin.Origin   // opaque origin of a document without a tuple-origin URL
	muted     map[string]bool // URLs of muted (cross-origin no-cors) classic scripts
	proxies   map[*Window]*js.Object
	membrane  map[*js.Object]*js.Object // foreign object -> local proxy
	proxied   map[*js.Object]proxyInfo  // local proxy -> foreign object
	noScript  map[*dom.Node]*js.Object  // proxies of script-less frames
	nameSet   bool                      // window.name was set by script
}

type proxyInfo struct {
	owner *Window
	orig  *js.Object
}

// windowProxyHost is the host value of a WindowProxy object.
type windowProxyHost struct {
	w      *Window // accessing window (owner of the proxy object)
	target *Window // nil for frames without a script window
	el     *dom.Node
}

func (w *Window) frames() *frameState {
	if w.fr == nil {
		w.fr = &frameState{
			proxies:  map[*Window]*js.Object{},
			membrane: map[*js.Object]*js.Object{},
			proxied:  map[*js.Object]proxyInfo{},
			noScript: map[*dom.Node]*js.Object{},
		}
	}
	return w.fr
}

// SetFrameParent places the window in a frame tree: parent is the window
// of the containing document (nil if it has no scripting) and el the
// frame element.
func (w *Window) SetFrameParent(parent *Window, el *dom.Node) {
	f := w.frames()
	f.parent, f.el = parent, el
}

// targetName is the browsing context name (window.name): the name script
// set, else for a frame its element's name attribute (HTML: a child
// navigable's target name comes from the frame's name attribute).
func (w *Window) targetName() string {
	if w.fr != nil && !w.fr.nameSet && w.fr.el != nil {
		return w.fr.el.GetAttr("name")
	}
	return w.name
}

func (w *Window) setTargetName(s string) {
	w.name = s
	if w.fr != nil {
		w.fr.nameSet = true
	}
}

// childByTargetName returns, as seen by viewer, the first child frame of
// t's document whose browsing context name is name (named access on a
// WindowProxy: window.frames.foo, parent.foo; HTML exposes child frames
// by name even through a cross-origin WindowProxy, as every engine does).
func (t *Window) childByTargetName(viewer *Window, name string) (js.Value, bool) {
	if name == "" {
		return js.Undefined, false
	}
	fh, _ := t.host.(FrameHost)
	for _, el := range t.frameElements() {
		n := el.GetAttr("name")
		if fh != nil {
			if cw := fh.FrameWindow(el); cw != nil {
				n = cw.targetName()
			}
		}
		if n == name {
			return t.frameValueFor(viewer, el), true
		}
	}
	return js.Undefined, false
}

// SetEffectiveOrigin sets the window's effective origin (about:srcdoc and
// about:blank documents inherit their creator's origin; data:, sandboxed
// and error documents get a fresh opaque origin). It must be called before
// scripts run.
func (w *Window) SetEffectiveOrigin(o origin.Origin) {
	f := w.frames()
	f.org, f.orgSet = o, true
}

// effOrigin returns the effective origin of the window's document.
func (w *Window) effOrigin() origin.Origin {
	if w.fr != nil && w.fr.orgSet {
		return w.fr.org
	}
	if oh, ok := w.host.(OriginHost); ok {
		if o := oh.Origin(); !o.IsZero() {
			return o
		}
	}
	if o := origin.FromURL(w.docURL()); !o.IsOpaque() {
		return o
	}
	f := w.frames()
	if f.ownOpaque.IsZero() {
		if u := w.docURL(); u != nil && strings.EqualFold(u.Scheme, "file") {
			f.ownOpaque = origin.NewOpaqueFile()
		} else {
			f.ownOpaque = origin.NewOpaque()
		}
	}
	return f.ownOpaque
}

// EffectiveOrigin returns the window's effective origin.
func (w *Window) EffectiveOrigin() origin.Origin { return w.effOrigin() }

// originKey returns the key used for same-origin checks between windows.
func (w *Window) originKey() string { return w.effOrigin().Key() }

// sameKey compares a frame's origin key with w's ("" never matches).
func (w *Window) sameKey(k string) bool { return k != "" && k == w.originKey() }

func (w *Window) parentWindow() *Window {
	if w.fr == nil {
		return nil
	}
	return w.fr.parent
}

func (w *Window) topWindow() *Window {
	t := w
	for i := 0; i < 32; i++ {
		p := t.parentWindow()
		if p == nil {
			break
		}
		t = p
	}
	return t
}

// sameOriginWith reports whether w may script t.
func (w *Window) sameOriginWith(t *Window) bool {
	return t != nil && !t.closed && w.effOrigin().SameOriginDomain(t.effOrigin())
}

// windowValue returns how window t appears to scripts of w.
func (w *Window) windowValue(t *Window) js.Value {
	if t == nil {
		return js.Null
	}
	if t == w {
		return w.global.Value()
	}
	f := w.frames()
	if o := f.proxies[t]; o != nil {
		return o.Value()
	}
	h := &windowProxyHost{w: w, target: t}
	o := w.rt.NewExoticObject(nil, h, &windowProxyHooks{h: h})
	f.proxies[t] = o
	return o.Value()
}

// frameWindowValue returns the WindowProxy of the browsing context nested
// in frame element el (iframe.contentWindow, window[i]).
func (w *Window) frameWindowValue(el *dom.Node) js.Value {
	fh, ok := w.host.(FrameHost)
	if !ok {
		return js.Null
	}
	if t := fh.FrameWindow(el); t != nil {
		return w.windowValue(t)
	}
	if fh.FrameDocument(el) == nil {
		return js.Null
	}
	f := w.frames()
	if o := f.noScript[el]; o != nil {
		return o.Value()
	}
	h := &windowProxyHost{w: w, el: el}
	o := w.rt.NewExoticObject(nil, h, &windowProxyHooks{h: h})
	f.noScript[el] = o
	return o.Value()
}

// frameDocumentValue implements iframe.contentDocument (same origin only).
func (w *Window) frameDocumentValue(el *dom.Node) js.Value {
	fh, ok := w.host.(FrameHost)
	if !ok {
		return js.Null
	}
	d := fh.FrameDocument(el)
	if d == nil || !w.sameKey(fh.FrameOriginKey(el)) {
		return js.Null
	}
	return w.Wrap(&d.Node)
}

// frameElements returns the iframe/frame elements of the document in tree
// order (window.length, window[i]).
func (w *Window) frameElements() []*dom.Node {
	if w.doc == nil {
		return nil
	}
	if _, ok := w.host.(FrameHost); !ok {
		return nil
	}
	var out []*dom.Node
	w.doc.Walk(func(n *dom.Node) bool {
		if len(out) >= 1000 {
			return false
		}
		if n.IsHTMLElement("iframe") || n.IsHTMLElement("frame") {
			out = append(out, n)
		}
		return n.Type != dom.ElementNode || !n.IsHTMLElement("template")
	})
	return out
}

// frameElementValue implements window.frameElement.
func (w *Window) frameElementValue() js.Value {
	p := w.parentWindow()
	if w.fr == nil || w.fr.el == nil || p == nil || !w.sameOriginWith(p) {
		return js.Null
	}
	return w.Wrap(w.fr.el)
}

// ---------------------------------------------------------------------------
// WindowProxy hooks

type windowProxyHooks struct{ h *windowProxyHost }

var crossOriginKeys = map[string]bool{
	"window": true, "self": true, "frames": true, "parent": true, "top": true, "length": true,
	"closed": true, "location": true, "postMessage": true, "focus": true, "blur": true, "close": true,
	"opener": true, "then": true,
}

func (hk *windowProxyHooks) securityError(key string) error {
	w := hk.h.w
	return w.toJSError(DOMErr("SecurityError", "Blocked a frame with origin \""+w.origin()+"\" from accessing a cross-origin frame (property '"+key+"')."))
}

func (hk *windowProxyHooks) sameOrigin() bool {
	h := hk.h
	if h.target != nil {
		return h.w.sameOriginWith(h.target)
	}
	fh, ok := h.w.host.(FrameHost)
	return ok && h.w.sameKey(fh.FrameOriginKey(h.el))
}

func (hk *windowProxyHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	h := hk.h
	w, t := h.w, h.target
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	k := key.String()
	closed := t == nil && h.el == nil || t != nil && t.closed
	if closed {
		if k == "closed" {
			return Bool(true), true, nil
		}
		return js.Undefined, false, nil
	}
	same := hk.sameOrigin()
	if idx, ok := key.Index(); ok {
		if t == nil {
			return js.Undefined, false, nil
		}
		els := t.frameElements()
		if int(idx) < len(els) {
			return t.frameValueFor(w, els[idx]), true, nil
		}
		return js.Undefined, false, nil
	}
	switch k {
	case "window", "self", "frames":
		return w.proxyValue(h), true, nil
	case "closed":
		return Bool(false), true, nil
	case "length":
		if t == nil {
			return Int(0), true, nil
		}
		return Int(len(t.frameElements())), true, nil
	case "parent":
		if t == nil {
			return w.global.Value(), true, nil
		}
		if p := t.parentWindow(); p != nil {
			return w.windowValue(p), true, nil
		}
		return w.proxyValue(h), true, nil
	case "top":
		if t == nil {
			return w.windowValue(w.topWindow()), true, nil
		}
		return w.windowValue(t.topWindow()), true, nil
	case "opener":
		return js.Null, true, nil
	case "postMessage":
		return w.Func("postMessage", 1, func(c *Call) js.Value {
			c.Need(1)
			w.postMessageTo(c, t)
			return js.Undefined
		}).Value(), true, nil
	case "focus", "blur", "close":
		return w.Func(k, 0, func(c *Call) js.Value { return js.Undefined }).Value(), true, nil
	case "then":
		if !same {
			return js.Undefined, true, nil
		}
	case "location":
		if !same {
			return hk.crossOriginLocation(), true, nil
		}
	case "document":
		if same {
			if t != nil && t.doc != nil {
				return w.Wrap(&t.doc.Node), true, nil
			}
			if fh, ok := w.host.(FrameHost); ok && h.el != nil {
				if d := fh.FrameDocument(h.el); d != nil {
					return w.Wrap(&d.Node), true, nil
				}
			}
			return js.Null, true, nil
		}
	case "frameElement":
		if same && t != nil {
			if p := t.parentWindow(); p != nil && w.sameOriginWith(p) && t.fr != nil && t.fr.el != nil {
				return w.Wrap(t.fr.el), true, nil
			}
			return js.Null, true, nil
		}
	}
	if !same {
		// child frames by name stay visible cross-origin
		if t != nil {
			if v, ok := t.childByTargetName(w, k); ok {
				return v, true, nil
			}
		}
		return js.Undefined, false, hk.securityError(k)
	}
	if t == nil {
		return js.Undefined, false, nil
	}
	has, err := t.global.Has(t.rt, k)
	if err != nil || !has {
		return js.Undefined, false, nil
	}
	v, err := t.global.Get(t.rt, k)
	if err != nil {
		return js.Undefined, false, w.foreignError(t, err)
	}
	return w.importValue(t, v), true, nil
}

func (hk *windowProxyHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	h := hk.h
	w, t := h.w, h.target
	if key.IsSymbol() {
		return true, nil
	}
	k := key.String()
	if !hk.sameOrigin() {
		if k == "location" && t != nil {
			s, err := rt.ToString(v)
			if err != nil {
				return true, err
			}
			t.navigateFrom(w, s)
			return true, nil
		}
		return true, hk.securityError(k)
	}
	if t == nil {
		return true, nil
	}
	if err := t.global.Set(t.rt, k, t.importValue(w, v)); err != nil {
		return true, w.foreignError(t, err)
	}
	return true, nil
}

func (hk *windowProxyHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	h := hk.h
	if !hk.sameOrigin() {
		return true, hk.securityError(key.String())
	}
	if h.target != nil && !key.IsSymbol() {
		_, err := h.target.global.Delete(h.target.rt, key.String())
		return true, err
	}
	return true, nil
}

func (hk *windowProxyHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	h := hk.h
	if h.target == nil || !hk.sameOrigin() {
		return nil
	}
	keys, err := h.target.global.Keys(h.target.rt)
	if err != nil {
		return nil
	}
	out := make([]js.PropertyKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, js.StrKey(k))
	}
	return out
}

// proxyValue returns the proxy object of h itself.
func (w *Window) proxyValue(h *windowProxyHost) js.Value {
	if h.target != nil {
		return w.windowValue(h.target)
	}
	return w.frameWindowValue(h.el)
}

// frameValueFor returns how the frame nested in el (an element of t's
// document) appears to window viewer.
func (t *Window) frameValueFor(viewer *Window, el *dom.Node) js.Value {
	fh, ok := t.host.(FrameHost)
	if !ok {
		return js.Undefined
	}
	if cw := fh.FrameWindow(el); cw != nil {
		return viewer.windowValue(cw)
	}
	if t == viewer {
		return viewer.frameWindowValue(el)
	}
	return js.Null
}

// crossOriginLocationHost marks the cross-origin Location placeholder
// (immutable prototype, installProtoGuards).
type crossOriginLocationHost struct{}

// immutableProtoObject reports whether o has an immutable prototype as a
// WindowProxy or a cross-origin Location (HTML: their [[SetPrototypeOf]]
// is SetImmutablePrototype; cross-origin ones never change).
func immutableProtoObject(o *js.Object) bool {
	if o == nil {
		return false
	}
	switch o.Host().(type) {
	case *windowProxyHost, *crossOriginLocationHost:
		return true
	}
	return false
}

// installProtoGuards makes Object.setPrototypeOf (TypeError),
// Reflect.setPrototypeOf (false) and the Object.prototype.__proto__ setter
// (TypeError) refuse to change the prototype of a WindowProxy or a
// cross-origin Location object. The js runtime has no per-object
// immutable-prototype flag for host objects, so the three entry points
// are wrapped (natively) before any page script runs.
func (w *Window) installProtoGuards() {
	rt := w.rt
	g := rt.Global()
	objV, err := g.Get(rt, "Object")
	if err != nil || objV.Object() == nil {
		return
	}
	obj := objV.Object()
	getProto := func(o *js.Object) js.Value {
		gp, err := obj.Get(rt, "getPrototypeOf")
		if err != nil || !gp.IsCallable() {
			return js.Undefined
		}
		v, err := rt.Call(gp, js.Undefined, o.Value())
		if err != nil {
			return js.Undefined
		}
		return v
	}
	refused := func(o *js.Object, proto js.Value) bool {
		if !immutableProtoObject(o) {
			return false
		}
		cur := getProto(o)
		return !(cur.Object() != nil && cur.Object() == proto.Object() || cur.IsNull() && proto.IsNull())
	}
	const msg = "Immutable prototype object cannot have its prototype set"
	if orig, err := obj.Get(rt, "setPrototypeOf"); err == nil && orig.IsCallable() {
		obj.DefineDataProperty("setPrototypeOf", w.Func("setPrototypeOf", 2, func(c *Call) js.Value {
			if c.Has(0) && refused(c.Arg(0).Object(), c.Arg(1)) {
				panic(throwSignal{&jsErr{js.TypeError, msg}})
			}
			v, err := rt.Call(orig, js.Undefined, c.Args...)
			c.Check(err)
			return v
		}).Value(), true, false, true)
	}
	if refV, err := g.Get(rt, "Reflect"); err == nil && refV.Object() != nil {
		ref := refV.Object()
		if orig, err := ref.Get(rt, "setPrototypeOf"); err == nil && orig.IsCallable() {
			ref.DefineDataProperty("setPrototypeOf", w.Func("setPrototypeOf", 2, func(c *Call) js.Value {
				if c.Has(0) && refused(c.Arg(0).Object(), c.Arg(1)) {
					return js.Bool(false)
				}
				v, err := rt.Call(orig, js.Undefined, c.Args...)
				c.Check(err)
				return v
			}).Value(), true, false, true)
		}
	}
	// Object.prototype.__proto__ accessor
	dv, err := rt.RunScript("webapi:proto-guard", "Object.getOwnPropertyDescriptor(Object.prototype, '__proto__')")
	if err != nil || dv.Object() == nil {
		return
	}
	getV, _ := dv.Object().Get(rt, "get")
	setV, _ := dv.Object().Get(rt, "set")
	protoV, err := obj.Get(rt, "prototype")
	if err != nil || protoV.Object() == nil || getV.Object() == nil || !setV.IsCallable() {
		return
	}
	protoV.Object().DefineAccessor("__proto__", getV.Object(), w.Func("set __proto__", 1, func(c *Call) js.Value {
		if refused(c.This.Object(), c.Arg(0)) {
			panic(throwSignal{&jsErr{js.TypeError, msg}})
		}
		v, err := rt.Call(setV, c.This, c.Args...)
		c.Check(err)
		return v
	}), false, true)
}

// crossOriginLocation is the Location object exposed cross-origin: only
// assignment (href setter, replace, assign) is allowed.
func (hk *windowProxyHooks) crossOriginLocation() js.Value {
	h := hk.h
	w, t := h.w, h.target
	o := w.rt.NewHostObject(nil, &crossOriginLocationHost{})
	nav := func(c *Call) js.Value {
		if t != nil {
			t.navigateFrom(w, c.Str(0))
		}
		return js.Undefined
	}
	o.DefineDataProperty("replace", w.Func("replace", 1, nav).Value(), false, false, false)
	o.DefineDataProperty("assign", w.Func("assign", 1, nav).Value(), false, false, false)
	o.DefineAccessor("href", w.Func("get href", 0, func(c *Call) js.Value {
		c.DOMError("SecurityError", "Blocked a frame from accessing a cross-origin frame (property 'href').")
		return js.Undefined
	}), w.Func("set href", 1, nav), false, false)
	return o.Value()
}

// navigateFrom navigates window t on behalf of a script of window from
// (cross-origin location assignment). The URL is resolved against from's
// base URL and the navigation carries from as its initiator: a
// javascript: URL runs only if from is same origin-domain with t's
// document (HTML "navigate", javascript: URL steps), otherwise it is
// ignored.
func (t *Window) navigateFrom(from *Window, rawURL string) {
	u, err := from.resolveURLEnc(rawURL)
	if err != nil || t.closed {
		return
	}
	isJS := strings.EqualFold(u.Scheme, "javascript")
	if isJS && !from.sameOriginWith(t) {
		from.consoleOut("error", "Unsafe attempt to navigate a cross-origin frame to a javascript: URL was blocked.")
		return
	}
	if cn, ok := t.host.(CrossNavigator); ok {
		cn.NavigateFrom(from.host, u.String(), false)
		return
	}
	if isJS {
		t.navigate(u, false) // same origin-domain: runs in t
		return
	}
	t.host.Navigate(u.String(), false)
}

// ---------------------------------------------------------------------------
// postMessage

// postMessageTo implements targetWindow.postMessage(message, targetOrigin
// | {targetOrigin}) called by a script of w; t is the target window (nil
// for frames without scripting: the message is dropped).
func (w *Window) postMessageTo(c *Call, t *Window) {
	target := "/"
	var transfer []*js.Object
	if o := c.Obj(1); o != nil && !c.Arg(1).IsString() {
		// WindowPostMessageOptions members in lexicographic order
		if v := c.Get(o, "targetOrigin"); !v.IsUndefined() {
			target = w.toStr(v)
		}
		transfer = c.transferList(c.Get(o, "transfer"))
	} else if c.Has(1) {
		target = c.Str(1)
		transfer = c.transferList(c.Arg(2))
	}
	// targetOrigin "*" matches any origin; "/" is the caller's own origin
	// (an opaque origin matches only itself); a URL's origin otherwise
	// (an opaque URL origin, e.g. of data:, matches nothing)
	anyOrigin := target == "*"
	var targetOrigin origin.Origin
	switch target {
	case "*":
	case "/":
		targetOrigin = w.effOrigin()
	default:
		u, err := netload.ParseURL(target)
		if err != nil {
			c.DOMError("SyntaxError", "Invalid target origin '"+target+"' in a call to 'postMessage'.")
		}
		targetOrigin = origin.FromURL(u)
	}
	m, err := w.serializeMessage(c.Arg(0), transfer) // clone.go (MessagePorts, ArrayBuffers)
	c.Check(err)
	if t == nil || t.closed {
		m.discard()
		return
	}
	srcOrigin := w.origin()
	src := w
	t.Post("postMessage", func() {
		// the target origin is checked when the message is delivered
		if t.closed || !anyOrigin && !t.effOrigin().SameOrigin(targetOrigin) {
			m.discard()
			return
		}
		t.deliverMessage(t, m, srcOrigin, t.windowValue(src)) // messaging.go
	})
}

// ---------------------------------------------------------------------------
// Membrane (same-origin access across runtimes)

// importValue converts v, a value of window from's runtime, into a value
// of w's runtime.
func (w *Window) importValue(from *Window, v js.Value) js.Value {
	if from == w || !v.IsObject() {
		if v.Symbol() != nil && from != w {
			return js.Undefined
		}
		return v
	}
	o := v.Object()
	switch h := o.Host().(type) {
	case *dom.Node:
		if h != nil {
			return w.Wrap(h)
		}
	case *Window:
		return w.windowValue(h)
	case *windowProxyHost:
		// a proxy of from's runtime naming another window
		if h.target != nil {
			return w.windowValue(h.target)
		}
		if h.el != nil {
			return h.w.frameValueFor(w, h.el)
		}
		return js.Null
	case *dom.Event:
		return w.wrapEvent(h)
	}
	if from.fr != nil {
		if pi, ok := from.fr.proxied[o]; ok && pi.owner == w {
			return pi.orig.Value() // a proxy of one of w's own objects
		}
	}
	f := w.frames()
	if p := f.membrane[o]; p != nil {
		return p.Value()
	}
	if len(f.membrane) > 100000 {
		return js.Undefined
	}
	var p *js.Object
	if o.IsFunction() {
		name := ""
		if nv, err := o.Get(from.rt, "name"); err == nil && nv.IsString() {
			name = from.rt.ToGoString(nv)
		}
		// newTarget is nil for a plain call; a constructor is constructed
		// in its own runtime (new otherWindow.CustomEvent(...))
		call := func(rt *js.Runtime, this js.Value, args []js.Value, newTarget *js.Object) (js.Value, error) {
			if from.closed {
				return js.Undefined, w.toJSError(TypeErr("the window of this function is closed"))
			}
			fargs := make([]js.Value, len(args))
			for i, a := range args {
				fargs[i] = from.importValue(w, a)
			}
			var res js.Value
			var err error
			if newTarget != nil {
				nt := from.importValue(w, newTarget.Value()).Object()
				if nt == nil || !nt.IsConstructor() {
					nt = o
				}
				from.enter()
				res, err = from.rt.ConstructWithNewTarget(o.Value(), nt, fargs...)
				from.exit()
			} else {
				fthis := from.importValue(w, this)
				from.enter()
				res, err = from.rt.Call(o.Value(), fthis, fargs...)
				from.exit()
			}
			if err != nil {
				return js.Undefined, w.foreignError(from, err)
			}
			return w.importValue(from, res), nil
		}
		if o.IsConstructor() {
			p = w.rt.NewConstructor(name, 0, call)
			// prototype (for instanceof), read lazily through the membrane
			get := w.rt.NewFunction("get prototype", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				if from.closed {
					return js.Undefined, nil
				}
				pv, err := o.Get(from.rt, "prototype")
				if err != nil {
					return js.Undefined, w.foreignError(from, err)
				}
				return w.importValue(from, pv), nil
			})
			p.DefineAccessor("prototype", get, nil, false, false)
		} else {
			p = w.rt.NewFunction(name, 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				return call(rt, this, args, nil)
			})
		}
		// the function's own properties (otherWindow.Array.of, .from,
		// .prototype, ...) are read through the membrane too
		p.SetHostHooks(&membraneHooks{w: w, from: from, orig: o})
	} else {
		p = w.rt.NewExoticObject(nil, &membraneHost{from: from, orig: o}, &membraneHooks{w: w, from: from, orig: o})
	}
	f.membrane[o] = p
	f.proxied[p] = proxyInfo{owner: from, orig: o}
	return p.Value()
}

// foreignError converts an exception thrown in window from into an error
// of w's runtime.
func (w *Window) foreignError(from *Window, err error) error {
	if ex, ok := err.(*js.Exception); ok {
		if v := w.importValue(from, ex.Value); !v.IsUndefined() {
			return w.rt.Throw(v)
		}
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return w.toJSError(TypeErr("%s", msg))
}

type membraneHost struct {
	from *Window
	orig *js.Object
}

type membraneHooks struct {
	w, from *Window
	orig    *js.Object
}

// IsArray implements js.HostArrayHooks: a proxy of another window's Array
// is an array for Array.isArray, JSON.stringify and concat (like a Proxy).
func (m *membraneHooks) IsArray() bool { return m.orig.IsArray() }

func (m *membraneHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() || m.from.closed {
		return js.Undefined, false, nil
	}
	k := key.String()
	has, err := m.orig.Has(m.from.rt, k)
	if err != nil || !has {
		return js.Undefined, false, nil
	}
	v, err := m.orig.Get(m.from.rt, k)
	if err != nil {
		return js.Undefined, false, m.w.foreignError(m.from, err)
	}
	return m.w.importValue(m.from, v), true, nil
}

func (m *membraneHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if key.IsSymbol() || m.from.closed {
		return true, nil
	}
	if err := m.orig.Set(m.from.rt, key.String(), m.from.importValue(m.w, v)); err != nil {
		return true, m.w.foreignError(m.from, err)
	}
	return true, nil
}

func (m *membraneHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if key.IsSymbol() || m.from.closed {
		return true, nil
	}
	_, err := m.orig.Delete(m.from.rt, key.String())
	return true, err
}

func (m *membraneHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	if m.from.closed {
		return nil
	}
	keys, err := m.orig.Keys(m.from.rt)
	if err != nil {
		return nil
	}
	out := make([]js.PropertyKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, js.StrKey(k))
	}
	return out
}

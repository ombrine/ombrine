package webapi

import (
	"runtime"
	"strings"
	"weak"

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
// and popup blocking (transient user activation). It returns the
// browsing context window.open hands out: a context of this page
// (Local), or a new tab or a reused named popup of another page (Remote,
// seen through a cross-origin WindowProxy: winproxy.go); none (null)
// when blocked or with noopener (the "noopener"/"noreferrer" features).
type WindowOpener interface {
	OpenWindow(url, target string, noopener bool) OpenedWindow
}

// frameState is the window's place in the frame tree.
type frameState struct {
	parent       *Window
	el           *dom.Node     // frame element in the parent document
	org          origin.Origin // effective origin set by the host
	orgSet       bool
	ownOpaque    origin.Origin   // opaque origin of a document without a tuple-origin URL
	muted        map[string]bool // URLs of muted (cross-origin no-cors) classic scripts
	muteOverflow bool            // muted map hit cap; fail closed on non-same-origin URLs
	postPending  int             // queued local postMessage tasks targeting this window
	proxies      map[*Window]*js.Object
	// goneProxies holds the WindowProxy objects of closed windows weakly
	// (forgetWindow): the proxy keeps its identity for as long as script
	// holds it, and neither side keeps the closed window alive.
	goneProxies map[weak.Pointer[Window]]weak.Pointer[js.Object]
	goneSwept   int                       // len(goneProxies) after its last sweep
	membrane    map[*js.Object]*js.Object // foreign object -> local proxy
	proxied     map[*js.Object]proxyInfo  // local proxy -> foreign object
	remotes     map[any]*js.Object        // WindowProxy objects of other pages' contexts (winproxy.go)
	remoteWarn  bool                      // a dropped cross-page message was reported (winproxy.go)
	nodeProxies map[*dom.Node]*js.Object  // node -> its local proxy (nodeProxy)
	noScript    map[*dom.Node]*js.Object  // proxies of script-less frames
	nameSet     bool                      // window.name was set by script
	sweptAt     int                       // membrane size after the last sweep (full)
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
			proxies:     map[*Window]*js.Object{},
			membrane:    map[*js.Object]*js.Object{},
			proxied:     map[*js.Object]proxyInfo{},
			nodeProxies: map[*dom.Node]*js.Object{},
			noScript:    map[*dom.Node]*js.Object{},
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
	if parent != nil {
		parent.joinAgent(w)
	}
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

// fullyActive reports whether w's document is fully active: w is open,
// still shows it, and so are its ancestor windows.
func (w *Window) fullyActive() bool {
	for x, i := w, 0; x != nil && i < 64; x, i = x.parentWindow(), i+1 {
		if x.closed || x.doc == nil {
			return false
		}
		if dw, ok := x.doc.Window.(*Window); ok && dw != x {
			return false
		}
	}
	return true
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
	if t.closed {
		if o := f.goneProxies[weak.Make(t)].Value(); o != nil {
			return o.Value()
		}
	}
	if w.sameOriginWith(t) && w.topWindow() == t.topWindow() {
		// same origin-domain frames of one page are one agent: one
		// Symbol.for registry and one order of promise jobs (they run on
		// the page's goroutine; popups and workers never join)
		w.rt.JoinAgent(t.rt)
	}
	h := &windowProxyHost{w: w, target: t}
	o := w.rt.NewExoticObject(nil, h, &windowProxyHooks{h: h})
	if t.closed {
		f.keepGone(t, o)
	} else {
		f.proxies[t] = o
	}
	return o.Value()
}

// forgetWindow is called when window t closes (a frame that was
// navigated or removed, a document that was left): the WindowProxy cache
// no longer keeps t. A strong entry kept every window that the frame
// tree ever held, with its document, DOM and script heap, for as long as
// the caching window lived, which for the top window of a long-lived
// page with frames that reload (ads, embeds) is the whole visit.
func (f *frameState) forgetWindow(t *Window) {
	if o := f.proxies[t]; o != nil {
		delete(f.proxies, t)
		f.keepGone(t, o)
	}
}

// keepGone remembers o, the WindowProxy of closed window t, weakly.
func (f *frameState) keepGone(t *Window, o *js.Object) {
	if f.goneProxies == nil {
		f.goneProxies = map[weak.Pointer[Window]]weak.Pointer[js.Object]{}
	}
	if len(f.goneProxies) >= 2*f.goneSwept+16 {
		for k, p := range f.goneProxies {
			if p.Value() == nil {
				delete(f.goneProxies, k)
			}
		}
		f.goneSwept = len(f.goneProxies)
	}
	if len(f.goneProxies) < maxGoneProxies {
		f.goneProxies[weak.Make(t)] = weak.Make(o)
	}
}

// maxGoneProxies bounds goneProxies (script that keeps the WindowProxy
// of every frame it ever closed); beyond it a closed window's proxy
// is made anew when asked for again.
const maxGoneProxies = 4096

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
	var has bool
	var err error
	t.inRealm(func() { has, err = t.global.Has(t.rt, k) })
	if err != nil || !has {
		return js.Undefined, false, nil
	}
	var v js.Value
	t.inRealm(func() { v, err = t.global.Get(t.rt, k) })
	if err != nil {
		return js.Undefined, false, w.foreignError(t, err)
	}
	return w.importValue(t, v), true, nil
}

func (hk *windowProxyHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	h := hk.h
	w, t := h.w, h.target
	if key.IsSymbol() {
		if !hk.sameOrigin() {
			return true, hk.securityError("symbol")
		}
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
	fv := t.importValue(w, v)
	var err error
	t.inRealm(func() { err = t.global.Set(t.rt, k, fv) })
	if err != nil {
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
		var err error
		h.target.inRealm(func() { _, err = h.target.global.Delete(h.target.rt, key.String()) })
		if err != nil {
			return true, h.w.foreignError(h.target, err)
		}
	}
	return true, nil
}

func (hk *windowProxyHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	h := hk.h
	if h.target == nil || !hk.sameOrigin() {
		return nil
	}
	var keys []string
	var err error
	h.target.inRealm(func() { keys, err = h.target.global.Keys(h.target.rt) })
	if err != nil {
		return nil
	}
	out := make([]js.PropertyKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, js.StrKey(k))
	}
	return out
}

// DefineOwn, PreventExtensions and SetIntegrity implement js.HostDefineHooks:
// a cross-origin WindowProxy refuses all three with SecurityError (HTML
// [[DefineOwnProperty]] / [[PreventExtensions]] on WindowProxy).
func (hk *windowProxyHooks) DefineOwn(rt *js.Runtime, key js.PropertyKey, d js.PropertyDescriptor) (bool, bool, error) {
	h := hk.h
	if !hk.sameOrigin() {
		return true, false, hk.securityError(key.String())
	}
	w, t := h.w, h.target
	if t == nil {
		return true, false, nil
	}
	if d.HasValue {
		d.Value = t.importValue(w, d.Value)
	}
	if d.HasGet {
		d.Get = t.importValue(w, d.Get)
	}
	if d.HasSet {
		d.Set = t.importValue(w, d.Set)
	}
	var ok bool
	var err error
	t.inRealm(func() { ok, err = t.global.DefineOwnProperty(t.rt, key, d) })
	if err != nil {
		return true, false, w.foreignError(t, err)
	}
	return true, ok, nil
}

func (hk *windowProxyHooks) PreventExtensions(rt *js.Runtime) (bool, error) {
	if !hk.sameOrigin() {
		return false, hk.securityError("preventExtensions")
	}
	// HTML: WindowProxy.[[PreventExtensions]] always returns false.
	return false, nil
}

func (hk *windowProxyHooks) SetIntegrity(rt *js.Runtime, frozen bool) (bool, error) {
	if !hk.sameOrigin() {
		return false, hk.securityError("freeze")
	}
	return false, nil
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
	case *windowProxyHost, *crossOriginLocationHost, *remoteProxyHost, *remoteLocationHost:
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
	gp, _ := obj.Get(rt, "getPrototypeOf")
	getProto := func(o *js.Object) js.Value {
		if !gp.IsCallable() {
			return js.Undefined
		}
		v, err := rt.Call(gp, js.Undefined, o.Value())
		if err != nil {
			return js.Undefined
		}
		return v
	}
	// The global object and the objects on its prototype chain (the
	// interface prototype objects of the [Global] interface and its
	// ancestors, and the named properties object) are immutable prototype
	// exotic objects too (WebIDL 3.7.3, 3.7.4).
	chain := map[*js.Object]bool{}
	objProto, _ := obj.Get(rt, "prototype")
	for o, i := g, 0; o != nil && i < 8; o, i = o.Prototype(), i+1 {
		if o == objProto.Object() {
			break
		}
		chain[o] = true
	}
	refused := func(o *js.Object, proto js.Value) bool {
		if !immutableProtoObject(o) && !chain[o] {
			return false
		}
		cur := getProto(o)
		return !(cur.Object() != nil && cur.Object() == proto.Object() || cur.IsNull() && proto.IsNull())
	}
	const msg = "Immutable prototype object cannot have its prototype set"
	if orig, err := obj.Get(rt, "setPrototypeOf"); err == nil && orig.IsCallable() {
		obj.DefineDataProperty("setPrototypeOf", w.Func("setPrototypeOf", 2, func(c *Call) js.Value {
			if c.Has(0) && refused(c.Arg(0).Object(), c.Arg(1)) {
				panic(throwSignal{&jsErr{kind: js.TypeError, msg: msg}})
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
			panic(throwSignal{&jsErr{kind: js.TypeError, msg: msg}})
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
		t.navigateFromWindow(u, false, from) // same origin-domain: runs in t (from's CSP applies)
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
		old := c.enterMember("StructuredSerializeOptions", "transfer")
		transfer = c.transferList(c.Get(o, "transfer"))
		c.member = old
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
	tf := t.frames()
	if tf.postPending >= maxRemoteInbox {
		m.discard()
		return
	}
	nb := w.netBudget()
	charge := int64(m.bytes) + remoteTaskBytes
	if !nb.tryCharge(charge) {
		m.discard()
		return
	}
	nc := &netCharge{b: nb, n: charge}
	done := false
	finish := func() {
		if !done {
			done = true
			tf.postPending--
			nc.release()
		}
	}
	tok := &struct{ c *netCharge }{c: nc}
	runtime.AddCleanup(tok, (*netCharge).release, nc)
	tf.postPending++
	srcOrigin := w.origin()
	src := w
	if !t.tryPost("postMessage", func() {
		_ = tok
		finish()
		// the target origin is checked when the message is delivered
		if t.closed || !anyOrigin && !t.effOrigin().SameOrigin(targetOrigin) {
			m.discard()
			return
		}
		t.deliverMessage(t, m, srcOrigin, t.windowValue(src)) // messaging.go
	}) {
		finish()
		m.discard()
	}
}

// ---------------------------------------------------------------------------
// Membrane (same-origin access across runtimes)

// importValue converts v, a value of window from's runtime, into a value
// of w's runtime.
func (w *Window) importValue(from *Window, v js.Value) js.Value {
	if from == w || !v.IsObject() {
		// primitives, symbols included, are shared by all runtimes (a
		// js.Symbol holds no runtime state): one realm's Symbol() used as
		// a property key in another is the same key, as in browsers
		return v
	}
	o := v.Object()
	if from.fr != nil {
		if pi, ok := from.fr.proxied[o]; ok && pi.owner == w {
			return pi.orig.Value() // a proxy of one of w's own objects
		} else if ok && pi.owner != nil && w.importDepth < 8 {
			// a proxy of a third window's object: import that object
			// itself (no proxy chains)
			return w.importNested(pi.owner, pi.orig.Value())
		}
	}
	switch h := o.Host().(type) {
	case *dom.Node:
		if h != nil {
			// from's own node (its realm's wrapper) is seen through the
			// membrane; any other node is w's or a third realm's
			if !w.hasWrapper(h) && homeWindow(h) == from && w.sameOriginWith(from) && o.Host() == h {
				return w.nodeProxy(from, o, h)
			}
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
		// an event wrapped first by from (created or fired there) belongs
		// to from's realm, like nodes
		if d := eventData(h); d != nil && d.wrapper == o && d.wrapperW == from && w.eventWrappers[h] == nil && w.sameOriginWith(from) {
			return w.eventProxy(from, o, h)
		}
		return w.wrapEvent(h)
	}
	f := w.frames()
	if p := f.membrane[o]; p != nil {
		return p.Value()
	}
	if f.full() {
		return js.Undefined
	}
	var p *js.Object
	if p = w.importBinary(from, o); p != nil {
		f.membrane[o] = p
		f.proxied[p] = proxyInfo{owner: from, orig: o}
		return p.Value()
	}
	if o.IsFunction() {
		// the name is read without running script: o may be a Proxy (or
		// have a "name" getter) whose trap reaches back into this window
		// with o as the receiver, which would import o again before its
		// proxy is recorded, without end. The proxy's "name" property is
		// the original's through the hooks anyway; this one only names
		// the native function in stack traces.
		name := ""
		if nv, found, resolved := o.LookupDataNoSide(js.StrKey("name")); resolved && found && nv.IsString() {
			name = from.rt.ToGoString(nv)
		}
		// newTarget is nil for a plain call; a constructor is constructed
		// in its own runtime (new otherWindow.CustomEvent(...))
		// The realm of a closed window (a removed iframe) stays usable, as
		// in browsers: its functions still run and its objects still work.
		call := func(rt *js.Runtime, this js.Value, args []js.Value, newTarget *js.Object) (js.Value, error) {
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
				from.inRealm(func() { res, err = from.rt.ConstructWithNewTarget(o.Value(), nt, fargs...) })
			} else if r, ok, rerr := w.realmIndependentCall(from, o, this, args); ok {
				return r, rerr
			} else {
				fthis := from.importValue(w, this)
				from.inRealm(func() { res, err = from.rt.Call(o.Value(), fthis, fargs...) })
			}
			if err != nil {
				return js.Undefined, w.foreignError(from, err)
			}
			return w.importValue(from, res), nil
		}
		if o.IsConstructor() {
			p = w.rt.NewConstructor(name, 0, call)
		} else {
			p = w.rt.NewFunction(name, 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				return call(rt, this, args, nil)
			})
		}
		// the function's properties (otherWindow.Array.of, .from,
		// .prototype, name, length...) are the original's, through the
		// membrane
		p.SetHostHooks(newMembraneHooks(w, from, o))
	} else {
		p = w.rt.NewExoticObject(nil, &membraneHost{from: from, orig: o}, newMembraneHooks(w, from, o))
	}
	f.membrane[o] = p
	f.proxied[p] = proxyInfo{owner: from, orig: o}
	w.importProto(from, o, p)
	return p.Value()
}

// importBinary imports an ArrayBuffer, SharedArrayBuffer, typed array or
// DataView of window from as an object of w's runtime sharing its memory
// (nil for any other object). A forwarding proxy would fail w's brand
// checks: ArrayBuffer.isView, typed array methods, BufferSource arguments
// (frame.contentWindow.ArrayBuffer.isView(new Uint8Array(1)) is true in
// browsers, where both realms share one heap).
// The alias keeps w's intrinsic prototype for its kind rather than a proxy
// of the original's: w's built-ins (Object.prototype.toString through
// Symbol.toStringTag, typed array methods) then work on it natively. Code
// of w can tell (alias instanceof Uint8Array is true there), but the
// original window always gets its own object back.
func (w *Window) importBinary(from *Window, o *js.Object) *js.Object {
	if p := w.rt.AliasBinary(o, nil); p != nil {
		return p // a buffer
	}
	vb := o.ViewedBuffer()
	if vb == nil {
		return nil
	}
	buf := w.importNested(from, vb.Value()).Object()
	if buf == nil {
		return nil
	}
	return w.rt.AliasBinary(o, buf)
}

// realmIndependentCall runs a call of window from's
// Function.prototype.toString, call or apply with this window's own
// intrinsic instead, on the unconverted values: their result does not
// depend on the realm, and the membrane would otherwise hide the callee
// (otherWindow.Function.prototype.toString.call(f) gives f's source
// text, as in browsers, not "[native code]"). A toString of one of
// from's own functions seen through the membrane keeps the normal path.
func (w *Window) realmIndependentCall(from *Window, o *js.Object, this js.Value, args []js.Value) (js.Value, bool, error) {
	i := 0
	for ; i < len(from.fnIntrinsics); i++ {
		if fo := from.fnIntrinsics[i].Object(); fo != nil && fo == o {
			break
		}
	}
	if i == len(from.fnIntrinsics) || !w.fnIntrinsics[i].IsCallable() {
		return js.Undefined, false, nil
	}
	if i == 0 {
		if to := this.Object(); to == nil || !to.IsFunction() {
			return js.Undefined, false, nil
		} else if pi, ok := w.frames().proxied[to]; ok && pi.owner == from {
			return js.Undefined, false, nil
		}
	}
	res, err := w.rt.Call(w.fnIntrinsics[i], this, args...)
	return res, true, err
}

// importProto gives the membrane proxy p of o the [[Prototype]] of o seen
// through the membrane, so that instanceof and Object.getPrototypeOf
// work across realms (x instanceof frame.contentWindow.Node). The chain
// is imported eagerly, at most maxImportDepth levels deep.
func (w *Window) importProto(from *Window, o, p *js.Object) {
	const maxImportDepth = 32
	pr := o.Prototype()
	if pr == nil {
		p.SetPrototype(nil)
		return
	}
	if w.importDepth >= maxImportDepth {
		return
	}
	pp := w.importNested(from, pr.Value()).Object()
	if pp != nil {
		p.SetPrototype(pp)
	}
}

// foreignHost returns the host value of the object of another
// same-origin realm that o (w's membrane proxy of it) stands for, and
// that realm's window; nil, nil for anything else. WebIDL conversions do
// not depend on the realm (an AbortSignal or Blob of a same-origin
// iframe passes the parent's brand checks), so conversions fall back to
// it when o's own host is not the type they need. The host belongs to
// from's realm: js values in it must be imported (importValue), never
// used in w's runtime as they are.
func (w *Window) foreignHost(o *js.Object) (any, *Window) {
	if o == nil || w.fr == nil {
		return nil, nil
	}
	pi, ok := w.fr.proxied[o]
	if !ok || pi.owner == nil || pi.owner == w || pi.orig == nil {
		return nil, nil
	}
	return pi.orig.Host(), pi.owner
}

// dataHost returns o's host value, or for a membrane proxy of an object
// of another same-origin realm, that object's host. Only for hosts that
// are plain Go data without js values or window state (Blob/File bytes,
// Headers lists), which any realm may read: brand checks do not depend
// on the realm.
func dataHost(o *js.Object) any {
	h := o.Host()
	if m, ok := h.(*membraneHost); ok && m.orig != nil {
		return m.orig.Host()
	}
	return h
}

// closedRealmObject reports whether o is w's membrane proxy of an object
// of a closed window's realm.
func (w *Window) closedRealmObject(o *js.Object) bool {
	if w.fr == nil {
		return false
	}
	pi, ok := w.fr.proxied[o]
	return ok && pi.owner != nil && pi.owner.closed
}

// maxMembrane bounds the proxies a window keeps for other windows'
// objects.
const maxMembrane = 100000

// full reports whether the membrane reached maxMembrane, after dropping
// the entries of closed windows' objects when it has grown since the
// last sweep (a page that navigates a frame many times: their proxies
// stay valid, only their identity is no longer kept).
func (f *frameState) full() bool {
	if len(f.membrane) < maxMembrane {
		return false
	}
	if len(f.membrane) >= f.sweptAt+maxMembrane/10 {
		for o, p := range f.membrane {
			if pi := f.proxied[p]; pi.owner != nil && pi.owner.closed {
				delete(f.membrane, o)
				delete(f.proxied, p)
			}
		}
		for n, p := range f.nodeProxies {
			if _, ok := f.proxied[p]; !ok {
				delete(f.nodeProxies, n)
			}
		}
		f.sweptAt = len(f.membrane)
	}
	return len(f.membrane) >= maxMembrane
}

// importNested is importValue one level deeper (importDepth bounds the
// recursion of prototype and proxy-chain imports).
func (w *Window) importNested(from *Window, v js.Value) js.Value {
	w.importDepth++
	defer func() { w.importDepth-- }()
	return w.importValue(from, v)
}

// hasWrapper reports whether w has its own wrapper of n.
func (w *Window) hasWrapper(n *dom.Node) bool {
	l, _ := n.Wrapper.(*nodeWrapper)
	for i := 0; l != nil && i < 8; l, i = l.next, i+1 {
		if l.w == w {
			return true
		}
	}
	return false
}

// nodeProxy returns w's membrane proxy of o, window from's wrapper of
// node n. The proxy has w's class for n (so w's own operations accept it
// as this or as an argument, like any platform object of another realm)
// and n as host, and forwards properties to o.
func (w *Window) nodeProxy(from *Window, o *js.Object, n *dom.Node) js.Value {
	f := w.frames()
	if p := f.membrane[o]; p != nil {
		return p.Value()
	}
	if f.full() {
		prev, _ := n.Wrapper.(*nodeWrapper)
		return w.wrapLocal(n, prev)
	}
	p := w.rt.NewExoticObject(w.classForNode(n).JS, n, newMembraneHooks(w, from, o))
	f.membrane[o] = p
	f.proxied[p] = proxyInfo{owner: from, orig: o}
	f.nodeProxies[n] = p
	w.importProto(from, o, p)
	return p.Value()
}

// eventProxy returns w's membrane proxy of o, window from's wrapper of
// event ev (see nodeProxy).
func (w *Window) eventProxy(from *Window, o *js.Object, ev *dom.Event) js.Value {
	f := w.frames()
	if p := f.membrane[o]; p != nil {
		return p.Value()
	}
	cl := w.classes[ev.Interface]
	if cl == nil || !w.isEventClass(cl) {
		cl = w.classes["Event"]
	}
	if cl == nil || f.full() {
		return w.wrapEvent(ev)
	}
	p := w.rt.NewExoticObject(cl.JS, ev, newMembraneHooks(w, from, o))
	f.membrane[o] = p
	f.proxied[p] = proxyInfo{owner: from, orig: o}
	w.importProto(from, o, p)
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

// membraneHooks are the hooks of w's proxy of orig, an object of window
// from's realm. They implement js.HostMetaHooks: every internal method of
// the proxy is the original's, run in its own runtime, with values
// converted on the way in and out. So a property keeps its attributes and
// accessors, a getter runs with the receiver it was read on, a write that
// fails fails in the writing realm (which throws its own TypeError), and
// integrity levels and the prototype are the original's.
type membraneHooks struct {
	w, from *Window
	orig    *js.Object
}

// newMembraneHooks returns the hooks of a proxy of from's object o.
func newMembraneHooks(w, from *Window, o *js.Object) *membraneHooks {
	return &membraneHooks{w: w, from: from, orig: o}
}

// IsArray implements js.HostArrayHooks: a proxy of another window's Array
// is an array for Array.isArray, JSON.stringify and concat (like a Proxy).
func (m *membraneHooks) IsArray() bool { return m.orig.IsArray() }

// in converts a value of the original's realm for the proxy's realm, out
// the other way.
func (m *membraneHooks) in(v js.Value) js.Value  { return m.w.importValue(m.from, v) }
func (m *membraneHooks) out(v js.Value) js.Value { return m.from.importValue(m.w, v) }

func (m *membraneHooks) fail(err error) error { return m.w.foreignError(m.from, err) }

func (m *membraneHooks) MetaGetOwnProperty(rt *js.Runtime, key js.PropertyKey) (js.PropertyDescriptor, bool, error) {
	var d js.PropertyDescriptor
	var ok bool
	var err error
	m.from.inRealm(func() { d, ok, err = m.orig.GetOwnPropertyDescriptor(m.from.rt, key) })
	if err != nil {
		return js.PropertyDescriptor{}, false, m.fail(err)
	}
	if !ok {
		return d, false, nil
	}
	if d.HasValue {
		d.Value = m.in(d.Value)
	}
	if d.HasGet {
		d.Get = m.in(d.Get)
	}
	if d.HasSet {
		d.Set = m.in(d.Set)
	}
	return d, true, nil
}

func (m *membraneHooks) MetaDefineOwnProperty(rt *js.Runtime, key js.PropertyKey, d js.PropertyDescriptor) (bool, error) {
	if d.HasValue {
		d.Value = m.out(d.Value)
	}
	if d.HasGet {
		d.Get = m.out(d.Get)
	}
	if d.HasSet {
		d.Set = m.out(d.Set)
	}
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.DefineOwnProperty(m.from.rt, key, d) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaHas(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if _, found, resolved := m.orig.LookupDataNoSide(key); resolved {
		return found, nil
	}
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.HasKey(m.from.rt, key) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaGet(rt *js.Runtime, key js.PropertyKey, recv js.Value) (js.Value, error) {
	// a data property found without running script needs no entry into
	// the other runtime (array elements, plain object fields, methods)
	if v, _, resolved := m.orig.LookupDataNoSide(key); resolved {
		return m.in(v), nil
	}
	frecv := m.out(recv)
	var v js.Value
	var err error
	m.from.inRealm(func() { v, err = m.orig.GetWithReceiver(m.from.rt, key, frecv) })
	if err != nil {
		return js.Undefined, m.fail(err)
	}
	return m.in(v), nil
}

func (m *membraneHooks) MetaSet(rt *js.Runtime, key js.PropertyKey, v js.Value, recv js.Value) (bool, error) {
	fv, frecv := m.out(v), m.out(recv)
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.SetWithReceiver(m.from.rt, key, fv, frecv) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaDelete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.DeleteKey(m.from.rt, key) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaOwnKeys(rt *js.Runtime) ([]js.PropertyKey, error) {
	var keys []js.PropertyKey
	var err error
	m.from.inRealm(func() { keys, err = m.orig.OwnPropertyKeys(m.from.rt) })
	if err != nil {
		return nil, m.fail(err)
	}
	return keys, nil
}

func (m *membraneHooks) MetaGetPrototypeOf(rt *js.Runtime) (*js.Object, error) {
	var pr *js.Object
	var err error
	m.from.inRealm(func() { pr, err = m.orig.GetPrototypeOf(m.from.rt) })
	if err != nil {
		return nil, m.fail(err)
	}
	if pr == nil {
		return nil, nil
	}
	return m.w.importNested(m.from, pr.Value()).Object(), nil
}

func (m *membraneHooks) MetaSetPrototypeOf(rt *js.Runtime, proto *js.Object) (bool, error) {
	var fp *js.Object
	if proto != nil {
		if fp = m.out(proto.Value()).Object(); fp == nil {
			return false, nil
		}
	}
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.SetPrototypeOf(m.from.rt, fp) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaIsExtensible(rt *js.Runtime) (bool, error) {
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.IsExtensible(m.from.rt) })
	if err != nil {
		return false, m.fail(err)
	}
	return ok, nil
}

func (m *membraneHooks) MetaPreventExtensions(rt *js.Runtime) (bool, error) {
	return m.PreventExtensions(rt)
}

// GetOwn, SetOwn, Delete and OwnKeys implement js.HostHooks; the runtime
// uses the Meta methods instead.
func (m *membraneHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	d, ok, err := m.MetaGetOwnProperty(rt, key)
	if err != nil || !ok || !d.HasValue {
		return js.Undefined, false, err
	}
	return d.Value, true, nil
}

func (m *membraneHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	_, err := m.MetaSet(rt, key, v, m.in(m.orig.Value()))
	return true, err
}

func (m *membraneHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	_, err := m.MetaDelete(rt, key)
	return true, err
}

func (m *membraneHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	keys, _ := m.MetaOwnKeys(rt)
	return keys
}

// DefineOwn implements js.HostDefineHooks.
func (m *membraneHooks) DefineOwn(rt *js.Runtime, key js.PropertyKey, d js.PropertyDescriptor) (bool, bool, error) {
	ok, err := m.MetaDefineOwnProperty(rt, key, d)
	return true, ok, err
}

// ForwardNative implements js.HostCallForwarder: a built-in function of
// w called on a proxy of window from's object (WeakMap.prototype.get.call
// (frame.someWeakMap, k), frame code using the parent's Map methods...)
// runs as from's own pristine built-in on the object itself, as in
// browsers, where brand checks do not depend on the realm and a page's
// replacement of the built-in in from is not invoked. Other natives (the
// membrane's own functions, platform bindings, which forward by
// themselves) are not forwarded.
func (m *membraneHooks) ForwardNative(rt *js.Runtime, fn *js.Object, args []js.Value) (js.Value, bool, error) {
	ffn := m.from.rt.MatchingBuiltin(m.w.rt, fn)
	if ffn == nil {
		return js.Undefined, false, nil
	}
	fargs := make([]js.Value, len(args))
	for i, a := range args {
		fargs[i] = m.from.importValue(m.w, a)
	}
	var res js.Value
	var err error
	m.from.inRealm(func() { res, err = m.from.rt.Call(ffn.Value(), m.orig.Value(), fargs...) })
	if err != nil {
		return js.Undefined, true, m.w.foreignError(m.from, err)
	}
	return m.w.importValue(m.from, res), true, nil
}

// SetIntegrity implements js.HostDefineHooks.
func (m *membraneHooks) SetIntegrity(rt *js.Runtime, frozen bool) (bool, error) {
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.SetIntegrity(m.from.rt, frozen) })
	if err != nil {
		return false, m.w.foreignError(m.from, err)
	}
	return ok, nil
}

// PreventExtensions implements js.HostDefineHooks.
func (m *membraneHooks) PreventExtensions(rt *js.Runtime) (bool, error) {
	var ok bool
	var err error
	m.from.inRealm(func() { ok, err = m.orig.PreventExtensions(m.from.rt) })
	if err != nil {
		return false, m.w.foreignError(m.from, err)
	}
	return ok, nil
}

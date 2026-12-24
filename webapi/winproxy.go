package webapi

// WindowProxy objects for browsing contexts of other pages: the window a
// script opened with window.open (a new tab) and, in that window,
// window.opener.
//
// Every tab is its own engine page with its own event loop goroutine and
// JS runtime, so a window of another page can never be reached
// synchronously the way a same-page frame is (frames.go membrane). Such a
// window is always seen through a cross-origin WindowProxy, whatever its
// origin: postMessage (structured clone, delivered as a task of the other
// page), closed, close(), focus(), blur(), location assignment,
// window/self/frames/top/parent/opener and length. The only same-origin
// extra is reading the Location (href, origin and the URL parts) while
// the other window's committed document is same origin with the caller:
// it comes from a goroutine-safe snapshot the host keeps (the committed
// URL and effective origin), never from the other page's JS heap. Any
// other property (document included) throws a SecurityError, as for a
// cross-origin window.

import (
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"

	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// RemoteWindow is a top-level browsing context, or the browsing context
// of a frame document, of another page that this window is related to
// (a popup it opened, or its opener). It is implemented by the host;
// every method is goroutine-safe and never runs script.
type RemoteWindow interface {
	// Key identifies the browsing context and the relationship: values
	// with equal keys are the same WindowProxy (comparable).
	Key() any
	// Window returns the script window of the context's active document
	// (nil if none or closed). Only goroutine-safe methods (Post) are
	// used on it.
	Window() *Window
	// Closed reports whether the context is gone (tab closed, closing,
	// or the relationship was severed, e.g. by
	// Cross-Origin-Opener-Policy).
	Closed() bool
	// Location returns the committed URL and the effective origin of the
	// active document (ok false if unknown).
	Location() (u *url.URL, org origin.Origin, ok bool)
	// Opener returns the context's opener (nil if none).
	Opener() RemoteWindow
	// Navigate navigates the context to absolute URL u on behalf of a
	// script of the window whose host is from (navigation policy,
	// sandboxing; javascript: URLs are refused).
	Navigate(from Host, u string, replace bool)
	// Close closes the context if from may close it (script-opened
	// windows only).
	Close(from Host)
	// Focus asks the browser to show the context (needs transient user
	// activation in from).
	Focus(from Host)
	// Inbox bounds the messages queued for the context.
	Inbox() *RemoteInbox
}

// RemoteInbox counts the postMessage tasks queued for a remote browsing
// context and not yet run.
type RemoteInbox struct{ pending atomic.Int32 }

// maxRemoteInbox is the most postMessage tasks queued for one browsing
// context of another page; more are dropped.
const maxRemoteInbox = 4096

// remoteTaskBytes is the Go memory charged per queued cross-page message
// besides its data.
const remoteTaskBytes = 256

// maxRemoteProxies bounds a window's cache of remote WindowProxy objects
// (closed ones are pruned past it).
const maxRemoteProxies = 256

// OpenedWindow is the result of WindowOpener.OpenWindow.
type OpenedWindow struct {
	Remote RemoteWindow // a new or reused browsing context of another page
	Local  *Window      // a browsing context of this page (_self, _parent, _top, a frame)
}

// OpenerHost is an optional Host extension for windows that can be
// related to windows of other pages.
type OpenerHost interface {
	// Opener returns this document's window.opener (nil: null).
	Opener() RemoteWindow
	// Self returns this document's browsing context as other pages see
	// it (nil: none; messages this window posts to other pages then
	// carry a null source).
	Self() RemoteWindow
	// CloseSelf implements window.close() of this document's browsing
	// context: only script-opened top-level contexts close.
	CloseSelf()
}

// featureBool parses a window.open boolean feature value (HTML "parse a
// boolean feature"): "" and "yes" are true, else an integer other than 0.
func featureBool(v string) bool {
	if v == "" || strings.EqualFold(v, "yes") {
		return true
	}
	// rules for parsing integers: leading whitespace, a sign, digits
	i := 0
	for i < len(v) && isFeatureSpace(v[i]) {
		i++
	}
	if i < len(v) && (v[i] == '-' || v[i] == '+') {
		i++
	}
	n, digits := 0, 0
	for ; i < len(v) && v[i] >= '0' && v[i] <= '9'; i++ {
		digits++
		if n < 1<<20 {
			n = n*10 + int(v[i]-'0')
		}
	}
	return digits > 0 && n != 0
}

// openFeatures tokenizes a window.open features string (HTML "tokenize
// the features argument") and reports noopener (noreferrer implies it).
// Linear in the string; only the two features matter here.
func openFeatures(s string) (noopener, noreferrer bool) {
	if len(s) > 1<<16 {
		s = s[:1<<16]
	}
	sep := func(c byte) bool { return c == '=' || c == ',' || isFeatureSpace(c) }
	i := 0
	for i < len(s) {
		for i < len(s) && sep(s[i]) {
			i++
		}
		j := i
		for j < len(s) && !sep(s[j]) {
			j++
		}
		name := strings.ToLower(s[i:j])
		i = j
		for i < len(s) && isFeatureSpace(s[i]) {
			i++
		}
		value := ""
		if i < len(s) && s[i] == '=' {
			for i < len(s) && (s[i] == '=' || isFeatureSpace(s[i])) {
				i++
			}
			j = i
			for j < len(s) && !sep(s[j]) {
				j++
			}
			value = s[i:j]
			i = j
		}
		switch name {
		case "noopener":
			noopener = noopener || featureBool(value)
		case "noreferrer":
			noreferrer = noreferrer || featureBool(value)
		}
		if name == "" && i < len(s) {
			i++
		}
	}
	return noopener || noreferrer, noreferrer
}

func isFeatureSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// selfRemote is this window's browsing context as other pages see it.
func (w *Window) selfRemote() RemoteWindow {
	if oh, ok := w.host.(OpenerHost); ok {
		return oh.Self()
	}
	return nil
}

// openerValue implements window.opener.
func (w *Window) openerValue() js.Value {
	if oh, ok := w.host.(OpenerHost); ok {
		if rw := oh.Opener(); rw != nil && !rw.Closed() {
			return w.remoteValue(rw)
		}
	}
	return js.Null
}

// remoteValue returns the WindowProxy of browsing context rw (null for
// nil). The same object is returned for the same context, so that
// event.source === the value window.open returned.
func (w *Window) remoteValue(rw RemoteWindow) js.Value {
	if rw == nil {
		return js.Null
	}
	key := rw.Key()
	if key == nil {
		return js.Null
	}
	if self := w.selfRemote(); self != nil && self.Key() == key {
		return w.global.Value()
	}
	f := w.frames()
	if f.remotes == nil {
		f.remotes = map[any]*js.Object{}
	}
	if o := f.remotes[key]; o != nil {
		return o.Value()
	}
	if len(f.remotes) >= maxRemoteProxies {
		for k, o := range f.remotes {
			if h, ok := o.Host().(*remoteProxyHost); ok && h.rw.Closed() {
				delete(f.remotes, k)
			}
		}
	}
	h := &remoteProxyHost{w: w, rw: rw}
	o := w.rt.NewExoticObject(nil, h, &remoteProxyHooks{h: h})
	if len(f.remotes) < 4*maxRemoteProxies {
		f.remotes[key] = o
	}
	return o.Value()
}

// remoteProxyHost is the host value of a WindowProxy for a browsing
// context of another page.
type remoteProxyHost struct {
	w     *Window // accessing window (owner of the proxy object)
	rw    RemoteWindow
	fns   map[string]*js.Object // cross-origin methods ([SameObject] per proxy)
	loc   *js.Object            // its Location object
	proxy *js.Object
}

type remoteProxyHooks struct{ h *remoteProxyHost }

func (h *remoteProxyHost) securityError(key string) error {
	w := h.w
	return w.toJSError(DOMErr("SecurityError", "Blocked a frame with origin \""+w.origin()+"\" from accessing a cross-origin frame (property '"+key+"')."))
}

// self returns the proxy object itself.
func (h *remoteProxyHost) self() js.Value { return h.w.remoteValue(h.rw) }

func (h *remoteProxyHost) method(name string, length int, fn Fn) js.Value {
	if o := h.fns[name]; o != nil {
		return o.Value()
	}
	if h.fns == nil {
		h.fns = map[string]*js.Object{}
	}
	o := h.w.Func(name, length, fn)
	h.fns[name] = o
	return o.Value()
}

func (hk *remoteProxyHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	h := hk.h
	w, rw := h.w, h.rw
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	if _, ok := key.Index(); ok {
		return js.Undefined, false, nil // child frames of other pages are not exposed
	}
	k := key.String()
	closed := rw.Closed()
	switch k {
	case "window", "self", "frames":
		return h.self(), true, nil
	case "top", "parent":
		if closed {
			return js.Null, true, nil
		}
		return h.self(), true, nil
	case "closed":
		return Bool(closed), true, nil
	case "length":
		return Int(0), true, nil
	case "opener":
		if closed {
			return js.Null, true, nil
		}
		if o := rw.Opener(); o != nil && !o.Closed() {
			return w.remoteValue(o), true, nil
		}
		return js.Null, true, nil
	case "postMessage":
		return h.method("postMessage", 1, func(c *Call) js.Value {
			c.Need(1)
			w.postMessageRemote(c, rw)
			return js.Undefined
		}), true, nil
	case "focus":
		return h.method("focus", 0, func(c *Call) js.Value {
			if !rw.Closed() {
				rw.Focus(w.host)
			}
			return js.Undefined
		}), true, nil
	case "blur":
		return h.method("blur", 0, func(c *Call) js.Value { return js.Undefined }), true, nil
	case "close":
		return h.method("close", 0, func(c *Call) js.Value {
			if !rw.Closed() {
				rw.Close(w.host)
			}
			return js.Undefined
		}), true, nil
	case "then":
		return js.Undefined, true, nil
	case "location":
		if closed {
			return js.Null, true, nil
		}
		return h.location(), true, nil
	}
	if closed {
		return js.Undefined, false, nil
	}
	return js.Undefined, false, h.securityError(k)
}

func (hk *remoteProxyHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	h := hk.h
	if key.IsSymbol() {
		return true, h.securityError("symbol")
	}
	k := key.String()
	if k == "location" {
		s, err := rt.ToString(v)
		if err != nil {
			return true, err
		}
		h.navigate(s, false)
		return true, nil
	}
	return true, h.securityError(k)
}

func (hk *remoteProxyHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	return true, hk.h.securityError(key.String())
}

func (hk *remoteProxyHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey { return nil }

// DefineOwn, PreventExtensions and SetIntegrity: a cross-origin
// WindowProxy refuses them (HTML [[DefineOwnProperty]] of a cross-origin
// WindowProxy throws a SecurityError).
func (hk *remoteProxyHooks) DefineOwn(rt *js.Runtime, key js.PropertyKey, d js.PropertyDescriptor) (bool, bool, error) {
	return true, false, hk.h.securityError(key.String())
}

func (hk *remoteProxyHooks) PreventExtensions(rt *js.Runtime) (bool, error) {
	return false, hk.h.securityError("preventExtensions")
}

func (hk *remoteProxyHooks) SetIntegrity(rt *js.Runtime, frozen bool) (bool, error) {
	return false, hk.h.securityError("freeze")
}

// navigate implements location assignment on the remote window: the URL
// is resolved against the caller's base URL.
func (h *remoteProxyHost) navigate(raw string, replace bool) {
	w := h.w
	u, err := w.resolveURLEnc(raw)
	if err != nil {
		panic(throwSignal{w.toJSError(DOMErr("SyntaxError", "'"+raw+"' is not a valid URL."))})
	}
	if h.rw.Closed() {
		return
	}
	if strings.EqualFold(u.Scheme, "javascript") {
		w.consoleOut("error", "Unsafe attempt to navigate a window of another page to a javascript: URL was blocked.")
		return
	}
	h.rw.Navigate(w.host, u.String(), replace)
}

// remoteLocationHost marks the Location object of a remote WindowProxy
// (immutable prototype, installProtoGuards).
type remoteLocationHost struct{ h *remoteProxyHost }

// location returns the proxy's Location object: assignment (href setter,
// assign, replace) always works; reading needs the other window's
// committed document to be same origin with the caller (the host's
// snapshot), else it throws a SecurityError.
func (h *remoteProxyHost) location() js.Value {
	if h.loc != nil {
		return h.loc.Value()
	}
	w := h.w
	o := w.rt.NewHostObject(nil, &remoteLocationHost{h: h})
	read := func(c *Call, prop string) *urlRec {
		u, org, ok := h.rw.Location()
		if !ok || h.rw.Closed() || !w.effOrigin().SameOrigin(org) {
			c.DOMError("SecurityError", "Blocked a frame with origin \""+w.origin()+"\" from accessing a cross-origin frame (property '"+prop+"').")
		}
		r := netload.RecordFromURL(u)
		if r == nil {
			r, _ = parseURL("about:blank", nil)
		}
		return r
	}
	nav := func(replace bool) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			h.navigate(c.Str(0), replace)
			return js.Undefined
		}
	}
	parts := []struct {
		name string
		f    func(*urlRec) string
	}{
		{"protocol", (*urlRec).Protocol}, {"host", (*urlRec).HostPort}, {"hostname", (*urlRec).Hostname},
		{"port", (*urlRec).PortString}, {"pathname", (*urlRec).PathString}, {"search", (*urlRec).Search},
		{"hash", (*urlRec).Hash},
	}
	for _, p := range parts {
		p := p
		o.DefineAccessor(p.name, w.Func("get "+p.name, 0, func(c *Call) js.Value {
			return Str(p.f(read(c, p.name)))
		}), nil, false, false)
	}
	o.DefineAccessor("origin", w.Func("get origin", 0, func(c *Call) js.Value {
		read(c, "origin")
		_, org, _ := h.rw.Location()
		return Str(org.Serialize())
	}), nil, false, false)
	o.DefineAccessor("href", w.Func("get href", 0, func(c *Call) js.Value {
		return Str(read(c, "href").String())
	}), w.Func("set href", 1, nav(false)), false, false)
	o.DefineDataProperty("toString", w.Func("toString", 0, func(c *Call) js.Value {
		return Str(read(c, "href").String())
	}).Value(), false, false, false)
	o.DefineDataProperty("assign", w.Func("assign", 1, nav(false)).Value(), false, false, false)
	o.DefineDataProperty("replace", w.Func("replace", 1, nav(true)).Value(), false, false, false)
	o.DefineDataProperty("reload", w.Func("reload", 0, func(c *Call) js.Value {
		r := read(c, "reload")
		h.rw.Navigate(w.host, r.String(), true)
		return js.Undefined
	}).Value(), false, false, false)
	h.loc = o
	return o.Value()
}

// remotePost is the accounting of one cross-page message on its way:
// the receiver's inbox slot and the sender's page budget charge for its
// data, returned when the delivery task ran or was dropped (with a closed
// page: the cleanup of the task's token).
type remotePost struct {
	charge *netCharge
	inbox  *RemoteInbox
	done   atomic.Bool
}

func (p *remotePost) finish() {
	if p.done.CompareAndSwap(false, true) {
		p.inbox.pending.Add(-1)
		p.charge.release()
	}
}

// remoteToken is referenced only by the queued delivery task.
type remoteToken struct{ p *remotePost }

// postMessageRemote implements postMessage on a remote WindowProxy: the
// message is serialized here and delivered by a task of the other page's
// event loop, to the document active then, if its origin matches
// targetOrigin. Its source is a WindowProxy for this window's browsing
// context in the receiving realm (null if the host has none).
func (w *Window) postMessageRemote(c *Call, rw RemoteWindow) {
	target := "/"
	var transfer []*js.Object
	if o := c.Obj(1); o != nil && !c.Arg(1).IsString() {
		if v := c.Get(o, "targetOrigin"); !v.IsUndefined() {
			target = w.toStr(v)
		}
		transfer = c.transferList(c.Get(o, "transfer"))
	} else if c.Has(1) {
		target = c.Str(1)
		transfer = c.transferList(c.Arg(2))
	}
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
	m, err := w.serializeMessage(c.Arg(0), transfer)
	c.Check(err)
	t := rw.Window()
	if t == nil || rw.Closed() || t.msgDead() || t.frozenNow() {
		m.discard()
		return
	}
	inbox := rw.Inbox()
	if inbox.pending.Add(1) > maxRemoteInbox {
		inbox.pending.Add(-1)
		m.discard()
		w.remoteDropped("the receiving window is not keeping up")
		return
	}
	rp := &remotePost{inbox: inbox}
	if n := m.bytes + remoteTaskBytes; n > 0 {
		nb := w.netBudget()
		if !nb.tryCharge(n) {
			inbox.pending.Add(-1)
			m.discard()
			w.remoteDropped("too much data is waiting to be received (the page's message buffer budget is exhausted)")
			return
		}
		rp.charge = &netCharge{b: nb, n: n}
	}
	tok := &remoteToken{p: rp}
	runtime.AddCleanup(tok, (*remotePost).finish, rp)
	srcOrigin := w.origin()
	self := w.selfRemote()
	t.Post("postMessage", func() {
		tok.p.finish()
		if t.closed || rw.Closed() || !anyOrigin && !t.effOrigin().SameOrigin(targetOrigin) {
			m.discard()
			return
		}
		// the sender's WindowProxy, also when it closed meanwhile (a
		// popup posting its result and then calling window.close())
		source := js.Null
		if self != nil {
			source = t.remoteValue(self)
		}
		t.deliverMessage(t, m, srcOrigin, source) // messaging.go
	})
}

// remoteDropped reports, once per window, that a cross-page message
// was dropped.
func (w *Window) remoteDropped(why string) {
	f := w.frames()
	if f.remoteWarn {
		return
	}
	f.remoteWarn = true
	w.consoleOut("warn", "postMessage: messages to another window are being dropped: "+why+".")
}

// Detached reports (goroutine-safe) whether the window was closed: its
// document is gone and messages to it are dropped.
func (w *Window) Detached() bool { return w.msgDead() }

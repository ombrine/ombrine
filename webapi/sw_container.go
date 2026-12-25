package webapi

// Service Workers, the window side: navigator.serviceWorker
// (ServiceWorkerContainer: register, getRegistration(s), ready,
// controller, controllerchange, messages from service workers). The
// window's client (SWClient) comes from the embedder
// (Options.ServiceWorkerClient), which knows the storage key and the
// controller the navigation request went through.

import (
	"net/url"
	"strings"

	"browser/internal/csp"
	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// maxClientMessages bounds the messages queued for a client whose
// message queue is not enabled yet.
const maxClientMessages = 1000

// swContainer is a window's ServiceWorkerContainer state (loop only).
type swContainer struct {
	Target
	w        *Window
	r        *SWRegistry
	key      SWKey
	o        *swObjects
	ready    *js.Object // the ready promise
	readyRes func(js.Value)
	readyOK  bool
	enabled  bool // client message queue enabled
	queue    []swQueuedMsg
}

type swQueuedMsg struct {
	m   *message
	v   *swVersion
	org string
}

// swKey returns the window's storage key for service workers.
func (w *Window) swKey() (SWKey, bool) {
	if c := w.swClient; c != nil {
		return c.key, true
	}
	return SWKey{}, false
}

// swContainerOf returns the window's container, creating it.
func (w *Window) swContainerOf() *swContainer {
	if w.swCont != nil {
		return w.swCont
	}
	key, _ := w.swKey()
	r := w.opts.ServiceWorkers
	sc := &swContainer{w: w, r: r, key: key}
	sc.o = w.swObjs(r, key)
	sc.o.cont = sc
	obj := w.rt.NewHostObject(w.classes["ServiceWorkerContainer"].JS, sc)
	sc.SetJSObject(obj)
	w.swCont = sc
	return sc
}

// swAttachClient binds the embedder's client to the window (NewWindow).
func (w *Window) swAttachClient() {
	c := w.opts.ServiceWorkerClient
	if c == nil || w.wk != nil {
		return
	}
	w.swClient = c
	c.attach(w)
	c.ready.Store(true)
}

// installServiceWorkerContainer defines navigator.serviceWorker
// ([SecureContext]) and the interfaces windows expose.
func (w *Window) installServiceWorkerContainer(nav *Class) {
	r := w.opts.ServiceWorkers
	if r == nil || w.wk != nil {
		return
	}
	w.swAttachClient()
	if !w.secureContext() {
		return
	}
	key, _ := w.swKey()
	w.installSWObjectClasses(r, key)
	cc := w.DefineClass("ServiceWorkerContainer", "EventTarget", nil, 0)
	nav.Getter("serviceWorker", func(c *Call) js.Value {
		if w.effOrigin().IsOpaque() || w.swClient == nil {
			c.DOMError("SecurityError", "Failed to read the 'serviceWorker' property from 'Navigator': Service worker is disabled because the context is sandboxed and lacks the 'allow-same-origin' flag.")
		}
		return w.swContainerOf().obj.Value()
	})
	ch := func(c *Call) *swContainer { return HostAs[*swContainer](c) }
	cc.Getter("controller", func(c *Call) js.Value {
		sc := ch(c)
		if w.swClient == nil {
			return js.Null
		}
		return sc.o.workerObject(w.swClient.controller())
	})
	cc.Getter("ready", func(c *Call) js.Value {
		sc := ch(c)
		if sc.ready == nil {
			p, res, _ := w.NewPromise()
			sc.ready, sc.readyRes = p, res
			sc.checkReady()
		}
		return sc.ready.Value()
	})
	cc.PromiseMethod("register", 1, func(c *Call) js.Value {
		c.Need(1)
		return ch(c).register(c)
	})
	cc.PromiseMethod("getRegistration", 0, func(c *Call) js.Value {
		sc := ch(c)
		u := w.docURL()
		if c.Has(0) {
			var err error
			u, err = w.resolveURL(c.Str(0))
			if err != nil {
				return w.RejectedPromise(TypeErr("Failed to execute 'getRegistration' on 'ServiceWorkerContainer': The provided documentURL is invalid."))
			}
		}
		if !sameOriginKey(sc.key, u) {
			return w.RejectedPromise(DOMErr("SecurityError", "Failed to execute 'getRegistration' on 'ServiceWorkerContainer': The origin of the provided documentURL ('"+originOfURL(u)+"') does not match the current origin ('"+sc.key.Origin+"')."))
		}
		r.mu.Lock()
		reg := r.matchLocked(sc.key, u)
		r.mu.Unlock()
		if reg == nil {
			return w.ResolvedPromise(js.Undefined)
		}
		return w.ResolvedPromise(sc.o.regObject(reg))
	})
	cc.PromiseMethod("getRegistrations", 0, func(c *Call) js.Value {
		sc := ch(c)
		r.mu.Lock()
		regs := r.keyRegsLocked(sc.key)
		r.mu.Unlock()
		vals := make([]js.Value, 0, len(regs))
		for _, reg := range regs {
			vals = append(vals, sc.o.regObject(reg))
		}
		return w.ResolvedPromise(w.frozenArray(vals))
	})
	cc.Method("startMessages", 0, func(c *Call) js.Value {
		ch(c).enable()
		return js.Undefined
	})
	cc.Handlers("controllerchange", "messageerror")
	// onmessage enables the queue when set (HTML: like MessagePort)
	cc.Prop("onmessage", func(c *Call) js.Value {
		return w.EventHandler(ch(c), "message")
	}, func(c *Call, v js.Value) {
		sc := ch(c)
		w.SetEventHandler(sc, "message", v)
		sc.enable()
	})
}

// sameOriginKey reports whether u has the key's origin.
func sameOriginKey(key SWKey, u *url.URL) bool {
	if u == nil {
		return false
	}
	return originOfURL(u) == key.Origin
}

func originOfURL(u *url.URL) string {
	return origin.FromURL(u).Serialize()
}

// register implements ServiceWorkerContainer.register (Start Register).
func (sc *swContainer) register(c *Call) js.Value {
	w, r := sc.w, sc.r
	c.Need(1)
	raw := w.ttValue(c, c.Arg(0), ttScriptURL, false, "ServiceWorkerContainer register", "Failed to execute 'register' on 'ServiceWorkerContainer': ")
	scopeRaw, hasScope, typ, uvc := "", false, "classic", "imports"
	if v := c.Arg(1); !v.IsNullish() {
		o := v.Object()
		if o == nil {
			return w.RejectedPromise(TypeErr("Failed to execute 'register' on 'ServiceWorkerContainer': The provided value is not of type 'RegistrationOptions'."))
		}
		if x := c.Get(o, "scope"); !x.IsUndefined() {
			scopeRaw, hasScope = w.toStr(x), true
		}
		if x := c.Get(o, "type"); !x.IsUndefined() {
			typ = w.toStr(x)
			if typ != "classic" && typ != "module" {
				return w.RejectedPromise(TypeErr("Failed to execute 'register' on 'ServiceWorkerContainer': Failed to read the 'type' property from 'RegistrationOptions': The provided value '%s' is not a valid enum value of type WorkerType.", typ))
			}
		}
		if x := c.Get(o, "updateViaCache"); !x.IsUndefined() {
			uvc = w.toStr(x)
			if uvc != "imports" && uvc != "all" && uvc != "none" {
				return w.RejectedPromise(TypeErr("Failed to execute 'register' on 'ServiceWorkerContainer': Failed to read the 'updateViaCache' property from 'RegistrationOptions': The provided value '%s' is not a valid enum value of type ServiceWorkerUpdateViaCache.", uvc))
			}
		}
	}
	const prefix = "Failed to register a ServiceWorker: "
	script, err := w.resolveURL(raw)
	if err != nil {
		return w.RejectedPromise(TypeErr("%sThe URL provided (%s) is invalid.", prefix, raw))
	}
	script = w.cspUpgrade(netload.StripFragment(script))
	if s := strings.ToLower(script.Scheme); s != "http" && s != "https" {
		return w.RejectedPromise(TypeErr("%sThe URL protocol of the script ('%s') is not supported.", prefix, script.String()))
	}
	if hasEscapedSlash(script.EscapedPath()) {
		return w.RejectedPromise(TypeErr("%sThe provided scriptURL ('%s') includes a disallowed escape character.", prefix, script.String()))
	}
	var scope *url.URL
	if hasScope {
		scope, err = w.resolveURL(scopeRaw)
	} else {
		scope, err = netload.Resolve(script, "./")
	}
	if err != nil {
		return w.RejectedPromise(TypeErr("%sThe scope provided (%s) is invalid.", prefix, scopeRaw))
	}
	scope = netload.StripFragment(scope)
	if s := strings.ToLower(scope.Scheme); s != "http" && s != "https" {
		return w.RejectedPromise(TypeErr("%sThe URL protocol of the scope ('%s') is not supported.", prefix, scope.String()))
	}
	if hasEscapedSlash(scope.EscapedPath()) {
		return w.RejectedPromise(TypeErr("%sThe provided scope ('%s') includes a disallowed escape character.", prefix, scope.String()))
	}
	full := "Failed to register a ServiceWorker for scope ('" + scope.String() + "') with script ('" + script.String() + "'): "
	if !swSchemeOK(w.docURL()) && !w.secureContext() {
		return w.RejectedPromise(DOMErr("SecurityError", full+"The document is not a secure context."))
	}
	if !w.cspAllowsRequest(csp.WorkerSrc, script) {
		return w.RejectedPromise(DOMErr("SecurityError", full+"Blocked by the page's Content Security Policy."))
	}
	if !w.freezeGate() {
		return w.RejectedPromise(DOMErr("InvalidStateError", full+"The document is in an invalid state."))
	}
	p, resolve, reject := w.NewPromise()
	r.register(sc.key, w.docURL(), script, scope, typ, uvc, func(reg *swRegistration, err error) {
		w.Post("dom-manipulation", func() {
			if err != nil {
				reject(w.ErrorValue(swJSError(full, err)))
				return
			}
			resolve(sc.o.regObject(reg))
		})
	})
	return p.Value()
}

// hasEscapedSlash reports %2f or %5c in a path (Start Register).
func hasEscapedSlash(p string) bool {
	l := strings.ToLower(p)
	return strings.Contains(l, "%2f") || strings.Contains(l, "%5c")
}

// checkReady resolves the ready promise when a registration matching
// the client's URL has an active worker.
func (sc *swContainer) checkReady() {
	if sc.ready == nil || sc.readyOK || sc.w.swClient == nil {
		return
	}
	r := sc.r
	u := sc.w.swClient.url.Load()
	r.mu.Lock()
	reg := r.matchLocked(sc.key, u)
	ok := reg != nil && reg.active != nil && (reg.active.state == "activating" || reg.active.state == "activated")
	r.mu.Unlock()
	if !ok {
		return
	}
	sc.readyOK = true
	sc.readyRes(sc.o.regObject(reg))
}

// enable enables the client message queue and delivers what waited.
func (sc *swContainer) enable() {
	if sc.enabled {
		return
	}
	sc.enabled = true
	q := sc.queue
	sc.queue = nil
	for _, x := range q {
		sc.deliver(x)
	}
}

// enqueueMessage queues a message from a service worker (client's loop).
func (sc *swContainer) enqueueMessage(m *message, v *swVersion, org string) {
	x := swQueuedMsg{m: m, v: v, org: org}
	if sc.enabled {
		sc.deliver(x)
		return
	}
	if len(sc.queue) >= maxClientMessages {
		m.discard()
		return
	}
	sc.queue = append(sc.queue, x)
}

func (sc *swContainer) deliver(x swQueuedMsg) {
	w := sc.w
	src := sc.o.workerObject(x.v)
	w.deliverMessage(sc, x.m, x.org, src)
}

// swControllerChanged fires controllerchange (the client's loop).
func (w *Window) swControllerChanged(c *SWClient) {
	if w.swClient != c {
		return
	}
	if w.swCont == nil {
		return // nobody looked: no container object to fire at
	}
	w.FireEvent(w.swCont, "controllerchange", false, false)
}

// swDocumentLoaded enables the client message queue once the document
// is parsed (HTML: DOMContentLoaded).
func (w *Window) swDocumentLoaded() {
	if w.swCont != nil {
		w.swCont.enable()
	}
}

// ServiceWorkerClient returns the window's service worker client (nil
// if none).
func (w *Window) ServiceWorkerClient() *SWClient { return w.swClient }

// swNoteURL records a same-document URL change (history, fragments) in
// the window's client.
func (w *Window) swNoteURL() {
	if c := w.swClient; c != nil {
		if u := w.docURL(); u != nil {
			c.SetURL(u)
		}
	}
}

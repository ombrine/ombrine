package webapi

// Service Workers, the objects shared by windows and service worker
// realms: ServiceWorkerRegistration, ServiceWorker and
// NavigationPreloadManager. Each realm keeps one object per
// registration and per version (swObjects), registered with the
// registry so that state changes reach it as tasks (Update Worker
// State, Update Registration State, updatefound).

import (
	"net/url"
	"strings"

	"browser/js"
)

// swObjects is a realm's service worker object table (the realm's
// goroutine only, except post).
type swObjects struct {
	w       *Window
	r       *SWRegistry
	key     SWKey
	regs    map[*swRegistration]*swRegObj
	workers map[*swVersion]*swWorkerObj
	// the realm's view of states and registrations, updated by the
	// registry's tasks in order (objects created later start from it)
	vstate map[*swVersion]string
	rsnap  map[*swRegistration]swRegSnapshot
	// container (windows only)
	cont *swContainer
}

// swRegObj is a ServiceWorkerRegistration object.
type swRegObj struct {
	Target
	o                           *swObjects
	reg                         *swRegistration
	installing, waiting, active *swVersion
	gen                         uint64
	navObj                      *js.Object
	pushObj                     *js.Object
	syncObj                     *js.Object
}

// swWorkerObj is a ServiceWorker object.
type swWorkerObj struct {
	Target
	o     *swObjects
	v     *swVersion
	state string
}

// swRegSnapshot is a registration's workers at one point.
type swRegSnapshot struct {
	installing, waiting, active *swVersion
	gen                         uint64
}

// swStateRank orders worker states (updates never go back).
func swStateRank(s string) int {
	switch s {
	case "parsed":
		return 0
	case "installing":
		return 1
	case "installed":
		return 2
	case "activating":
		return 3
	case "activated":
		return 4
	case "redundant":
		return 5
	}
	return -1
}

// swObjs returns the realm's table, registering it with r on first use.
func (w *Window) swObjs(r *SWRegistry, key SWKey) *swObjects {
	if w.swo != nil {
		return w.swo
	}
	o := &swObjects{w: w, r: r, key: key, regs: map[*swRegistration]*swRegObj{}, workers: map[*swVersion]*swWorkerObj{},
		vstate: map[*swVersion]string{}, rsnap: map[*swRegistration]swRegSnapshot{}}
	w.swo = o
	r.mu.Lock()
	if !r.closed {
		r.realms[o] = struct{}{}
	}
	r.mu.Unlock()
	return o
}

// swRelease unregisters the realm's table (Window.Close).
func (w *Window) swRelease() {
	if c := w.swClient; c != nil {
		c.Close()
		c.detach()
	}
	if o := w.swo; o != nil {
		r := o.r
		r.mu.Lock()
		delete(r.realms, o)
		r.mu.Unlock()
	}
}

// post runs fn as a task of the realm. Any goroutine (the registry's
// jobs): w.closed belongs to w's own goroutine, so only the task reads
// it; hosts drop tasks posted after they stopped.
func (o *swObjects) post(fn func()) {
	w := o.w
	w.Post("dom-manipulation", func() {
		if !w.closed {
			fn()
		}
	})
}

// regObject returns the registration object of reg (Get the service
// worker registration object).
func (o *swObjects) regObject(reg *swRegistration) js.Value {
	if reg == nil {
		return js.Null
	}
	if ro := o.regs[reg]; ro != nil {
		return ro.obj.Value()
	}
	w := o.w
	ro := &swRegObj{o: o, reg: reg}
	if snap, ok := o.rsnap[reg]; ok {
		ro.installing, ro.waiting, ro.active, ro.gen = snap.installing, snap.waiting, snap.active, snap.gen
	} else {
		o.r.mu.Lock()
		ro.installing, ro.waiting, ro.active, ro.gen = reg.installing, reg.waiting, reg.active, reg.gen
		o.r.mu.Unlock()
	}
	obj := w.rt.NewHostObject(w.classes["ServiceWorkerRegistration"].JS, ro)
	ro.SetJSObject(obj)
	if len(o.regs) < 10000 {
		o.regs[reg] = ro
	}
	return obj.Value()
}

// workerObject returns the ServiceWorker object of v (Get the service
// worker object), null for nil.
func (o *swObjects) workerObject(v *swVersion) js.Value {
	if v == nil {
		return js.Null
	}
	if wo := o.workers[v]; wo != nil {
		return wo.obj.Value()
	}
	w := o.w
	wo := &swWorkerObj{o: o, v: v}
	if st, ok := o.vstate[v]; ok {
		wo.state = st
	} else {
		o.r.mu.Lock()
		wo.state = v.state
		o.r.mu.Unlock()
	}
	obj := w.rt.NewHostObject(w.classes["ServiceWorker"].JS, wo)
	wo.SetJSObject(obj)
	if len(o.workers) < 10000 {
		o.workers[v] = wo
	}
	return obj.Value()
}

// updateWorkerState implements Update Worker State in this realm.
func (o *swObjects) updateWorkerState(v *swVersion, state string) {
	if state == "redundant" {
		delete(o.vstate, v)
	} else if _, ok := o.vstate[v]; ok || len(o.vstate) < 10000 {
		o.vstate[v] = state
	}
	wo := o.workers[v]
	if wo == nil || swStateRank(state) <= swStateRank(wo.state) {
		return
	}
	wo.state = state
	o.w.FireEvent(wo, "statechange", false, false)
	if state == "redundant" {
		delete(o.workers, v) // no more events; script may keep the object
	}
	if o.cont != nil && state == "activated" {
		o.cont.checkReady()
	}
}

// updateRegistration implements Update Registration State.
func (o *swObjects) updateRegistration(reg *swRegistration, snap swRegSnapshot) {
	if old, ok := o.rsnap[reg]; !ok && len(o.rsnap) < 10000 || ok && snap.gen >= old.gen {
		o.rsnap[reg] = snap
	}
	ro := o.regs[reg]
	if ro == nil || snap.gen < ro.gen {
		return
	}
	ro.installing, ro.waiting, ro.active, ro.gen = snap.installing, snap.waiting, snap.active, snap.gen
}

// fireUpdateFound fires updatefound at reg's object.
func (o *swObjects) fireUpdateFound(reg *swRegistration) {
	if ro := o.regs[reg]; ro != nil {
		o.w.FireEvent(ro, "updatefound", false, false)
	}
}

// checkReady resolves navigator.serviceWorker.ready when it can.
func (o *swObjects) checkReady() {
	if o.cont != nil {
		o.cont.checkReady()
	}
}

// installSWObjectClasses defines ServiceWorkerRegistration, ServiceWorker
// and NavigationPreloadManager in the realm (windows and service workers).
func (w *Window) installSWObjectClasses(r *SWRegistry, key SWKey) {
	rc := w.DefineClass("ServiceWorkerRegistration", "EventTarget", nil, 0)
	rh := func(c *Call) *swRegObj { return HostAs[*swRegObj](c) }
	rc.Getter("installing", func(c *Call) js.Value { ro := rh(c); return ro.o.workerObject(ro.installing) })
	rc.Getter("waiting", func(c *Call) js.Value { ro := rh(c); return ro.o.workerObject(ro.waiting) })
	rc.Getter("active", func(c *Call) js.Value { ro := rh(c); return ro.o.workerObject(ro.active) })
	rc.Getter("navigationPreload", func(c *Call) js.Value {
		ro := rh(c)
		if ro.navObj == nil {
			ro.navObj = w.rt.NewHostObject(w.classes["NavigationPreloadManager"].JS, ro)
		}
		return ro.navObj.Value()
	})
	rc.Getter("scope", func(c *Call) js.Value { return Str(rh(c).reg.scopeStr) })
	rc.Getter("updateViaCache", func(c *Call) js.Value {
		ro := rh(c)
		r.mu.Lock()
		defer r.mu.Unlock()
		return Str(ro.reg.updateViaCache)
	})
	rc.PromiseMethod("update", 0, func(c *Call) js.Value {
		ro := rh(c)
		reg := ro.reg
		r.mu.Lock()
		n := reg.newest()
		removed := reg.removed || reg.uninstalling
		installingSelf := w.wk != nil && w.wk.sw != nil && w.wk.sw.v.state == "installing" && w.wk.sw.v.reg == reg
		r.mu.Unlock()
		if n == nil || removed {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Failed to update a ServiceWorker for scope ('"+reg.scopeStr+"'): The registration is not valid."))
		}
		if installingSelf {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Failed to update a ServiceWorker for scope ('"+reg.scopeStr+"'): The service worker is installing."))
		}
		p, resolve, reject := w.NewPromise()
		var client *url.URL
		if w.wk == nil {
			client = w.docURL()
		}
		r.schedule(&swJob{kind: jobUpdate, key: reg.key, scope: reg.scopeStr, clientURL: client, forceBypass: false,
			done: func(got *swRegistration, err error) {
				w.Post("dom-manipulation", func() {
					if err != nil {
						reject(w.ErrorValue(swJSError("Failed to update a ServiceWorker for scope ('"+reg.scopeStr+"') with script ('"+n.scriptURL.String()+"'): ", err)))
						return
					}
					resolve(w.swObjsFor(r, key).regObject(got))
				})
			}})
		return p.Value()
	})
	rc.PromiseMethod("unregister", 0, func(c *Call) js.Value {
		ro := rh(c)
		reg := ro.reg
		p, resolve, reject := w.NewPromise()
		r.schedule(&swJob{kind: jobUnregister, key: reg.key, scope: reg.scopeStr, doneBool: func(ok bool, err error) {
			w.Post("dom-manipulation", func() {
				if err != nil {
					reject(w.ErrorValue(swJSError("Failed to unregister a ServiceWorkerRegistration: ", err)))
					return
				}
				resolve(Bool(ok))
			})
		}})
		return p.Value()
	})
	rc.PromiseMethod("showNotification", 1, func(c *Call) js.Value { return w.swShowNotification(c, rh(c)) })
	rc.PromiseMethod("getNotifications", 0, func(c *Call) js.Value { return w.ResolvedPromise(w.NewArray()) })
	rc.Getter("pushManager", func(c *Call) js.Value {
		ro := rh(c)
		if ro.pushObj == nil {
			ro.pushObj = w.rt.NewHostObject(w.classes["PushManager"].JS, ro)
		}
		return ro.pushObj.Value()
	})
	rc.Getter("sync", func(c *Call) js.Value {
		ro := rh(c)
		if ro.syncObj == nil {
			ro.syncObj = w.rt.NewHostObject(w.classes["SyncManager"].JS, ro)
		}
		return ro.syncObj.Value()
	})
	rc.Handlers("updatefound")

	// ServiceWorker
	wc := w.DefineClass("ServiceWorker", "EventTarget", nil, 0)
	wh := func(c *Call) *swWorkerObj { return HostAs[*swWorkerObj](c) }
	wc.Getter("scriptURL", func(c *Call) js.Value { return Str(wh(c).v.scriptURL.String()) })
	wc.Getter("state", func(c *Call) js.Value { return Str(wh(c).state) })
	wc.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		wo := wh(c)
		m, err := w.serializeMessage(c.Arg(0), c.postOptions())
		c.Check(err)
		if wo.state == "redundant" {
			m.discard()
			return js.Undefined
		}
		w.swPostToWorker(wo.v, m)
		return js.Undefined
	})
	wc.Handlers("statechange", "error")

	// NavigationPreloadManager
	nc := w.DefineClass("NavigationPreloadManager", "", nil, 0)
	nh := func(c *Call) *swRegObj { return HostAs[*swRegObj](c) }
	setPreload := func(c *Call, f func(reg *swRegistration) error) js.Value {
		ro := nh(c)
		reg := ro.reg
		r.mu.Lock()
		var err error
		if reg.active == nil || reg.removed {
			err = DOMErr("InvalidStateError", "The registration does not have an active worker.")
		} else {
			err = f(reg)
			if err == nil {
				r.saveMetaLocked(reg)
			}
		}
		r.mu.Unlock()
		if err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(js.Undefined)
	}
	nc.PromiseMethod("enable", 0, func(c *Call) js.Value {
		return setPreload(c, func(reg *swRegistration) error { reg.navPreload = true; return nil })
	})
	nc.PromiseMethod("disable", 0, func(c *Call) js.Value {
		return setPreload(c, func(reg *swRegistration) error { reg.navPreload = false; return nil })
	})
	nc.PromiseMethod("setHeaderValue", 1, func(c *Call) js.Value {
		c.Need(1)
		v, ok := byteString(c.Str(0))
		if !ok || !isHeaderValue(v) || len(v) > 8192 {
			return w.RejectedPromise(TypeErr("Failed to execute 'setHeaderValue' on 'NavigationPreloadManager': The string provided is not a valid HTTP header field value."))
		}
		return setPreload(c, func(reg *swRegistration) error { reg.navPreloadHeader = v; return nil })
	})
	nc.PromiseMethod("getState", 0, func(c *Call) js.Value {
		ro := nh(c)
		r.mu.Lock()
		en, hv := ro.reg.navPreload, ro.reg.navPreloadHeader
		r.mu.Unlock()
		o := w.rt.NewObject()
		o.Set(w.rt, "enabled", Bool(en))
		o.Set(w.rt, "headerValue", Str(hv))
		return w.ResolvedPromise(o.Value())
	})

	// PushManager: Push needs a push service (a product decision): every
	// subscription request rejects with NotSupportedError.
	pc := w.DefineClass("PushManager", "", nil, 0)
	notSupported := func(c *Call) js.Value {
		return w.RejectedPromise(DOMErr("NotSupportedError", "Push messaging is not supported by this browser."))
	}
	pc.PromiseMethod("subscribe", 0, notSupported)
	pc.PromiseMethod("getSubscription", 0, func(c *Call) js.Value { return w.ResolvedPromise(js.Null) })
	pc.PromiseMethod("permissionState", 0, func(c *Call) js.Value { return w.ResolvedPromise(Str("denied")) })
	pcs := w.rt.NewArray()
	pc.Ctor().DefineDataProperty("supportedContentEncodings", pcs.Value(), false, true, true)

	// SyncManager (Background Sync): tags are accepted and fired once at
	// the worker right away (the network is assumed up), as Chromium
	// does when online, through the registration's sync queue
	// (queueSync, sw_scope.go).
	sc := w.DefineClass("SyncManager", "", nil, 0)
	sc.PromiseMethod("register", 1, func(c *Call) js.Value {
		c.Need(1)
		ro := HostAs[*swRegObj](c)
		tag := c.Str(0)
		r.mu.Lock()
		active := ro.reg.active
		r.mu.Unlock()
		if active == nil {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Registration failed - no active Service Worker"))
		}
		if len(tag) > 1024 {
			return w.RejectedPromise(TypeErr("The tag is too long."))
		}
		switch err := r.queueSync(ro.reg, tag); err {
		case nil:
		case errSyncQueueFull:
			return w.RejectedPromise(DOMErr("QuotaExceededError", "Registration failed - too many pending sync registrations"))
		default:
			return w.RejectedPromise(DOMErr("InvalidStateError", "Registration failed - no active Service Worker"))
		}
		return w.ResolvedPromise(js.Undefined)
	})
	sc.PromiseMethod("getTags", 0, func(c *Call) js.Value { return w.ResolvedPromise(w.NewArray()) })
}

// swObjsFor returns the realm's object table.
func (w *Window) swObjsFor(r *SWRegistry, key SWKey) *swObjects { return w.swObjs(r, key) }

// isHeaderValue reports a valid HTTP header value (no CR, LF, NUL;
// no leading/trailing whitespace).
func isHeaderValue(v string) bool {
	if v != strings.Trim(v, " \t") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c == 0 || c == '\r' || c == '\n' {
			return false
		}
	}
	return true
}

package webapi

// Service Workers, the worker side: ServiceWorkerGlobalScope members
// (clients, registration, serviceWorker, skipWaiting), Clients and
// Client/WindowClient, the extendable events (ExtendableEvent,
// InstallEvent, ExtendableMessageEvent, NotificationEvent, SyncEvent;
// FetchEvent is in sw_fetch.go) and importScripts' service worker rules.

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// swInteractionWindow is how long a notificationclick handler may open
// or focus windows.
const swInteractionWindow = 10 * time.Second

// swNavPollSem bounds concurrent WindowClient.navigate polling goroutines.
var swNavPollSem = make(chan struct{}, 32)

// swEventState is an extendable event's lifetime (worker goroutine).
type swEventState struct {
	ev          *dom.Event
	dispatching bool
	pending     int
	rejected    bool
	finished    bool
	done        func(rejected bool)
	fetch       *swFetchState // FetchEvent (sw_fetch.go)
}

// installSWGlobal defines the ServiceWorkerGlobalScope members.
func (w *Window) installSWGlobal(wgs, sgs *Class) {
	s := w.wk.sw
	r := s.r
	key := s.reg.key
	o := w.swObjs(r, key)
	s.objs = o
	w.installSWObjectClasses(r, key)
	w.installSWEventClasses()
	w.installClientsClasses()
	s.cliObj = w.rt.NewHostObject(w.classes["Clients"].JS, s)
	sgs.Getter("clients", func(c *Call) js.Value { return s.cliObj.Value() })
	sgs.Getter("registration", func(c *Call) js.Value { return o.regObject(s.reg) })
	sgs.Getter("serviceWorker", func(c *Call) js.Value { return o.workerObject(s.v) })
	sgs.PromiseMethod("skipWaiting", 0, func(c *Call) js.Value {
		r.mu.Lock()
		s.v.skipWaiting = true
		if s.reg.waiting == s.v {
			r.tryActivateLocked(s.reg)
		}
		r.mu.Unlock()
		return w.ResolvedPromise(js.Undefined)
	})
	sgs.Handlers("install", "activate", "fetch", "message", "messageerror", "notificationclick", "notificationclose",
		"sync", "push", "pushsubscriptionchange")
}

// swImportScripts implements importScripts in a service worker: during
// installation the scripts are fetched and recorded, afterwards only
// recorded scripts load (a NetworkError otherwise).
func (w *Window) swImportScripts(c *Call, urls []*url.URL) {
	for _, u := range urls {
		u = w.cspUpgrade(u)
		if !w.cspAllowsRequest(csp.ScriptSrcElem, u) {
			c.DOMError("NetworkError", "Failed to execute 'importScripts' on 'WorkerGlobalScope': The script at '"+redactForConsole(u)+"' failed to load.")
		}
		src, muted, err := w.swScriptResource(u.String(), false)
		if err != nil {
			w.consoleOut("error", "importScripts: "+redactForConsole(u)+": "+err.Error())
			c.DOMError("NetworkError", "Failed to execute 'importScripts' on 'WorkerGlobalScope': The script at '"+redactForConsole(u)+"' failed to load.")
		}
		if muted {
			w.muteScriptURL(u.String())
		}
		if _, err := c.RT.RunScript(u.String(), src); err != nil {
			c.Throw(err)
		}
	}
}

// ---------------------------------------------------------------------------
// Extendable events

// swEventOf returns the lifetime state of ev (nil if not a dispatched
// trusted extendable event).
func (w *Window) swEventOf(ev *dom.Event) *swEventState {
	if w.wk == nil || w.wk.sw == nil {
		return nil
	}
	return w.wk.sw.events[ev]
}

// swDispatchExtendable creates and dispatches a trusted extendable event
// at the global; done runs once when the dispatch and every waitUntil
// promise are over (rejected: some promise rejected). Worker goroutine,
// inside a loop task.
func (w *Window) swDispatchExtendable(typ, iface string, d *EventData, done func(rejected bool)) *swEventState {
	return w.swDispatchState(&swEventState{done: done}, typ, iface, false, d)
}

// swDispatchState dispatches the event of st (whose done and fetch are
// set by the caller).
func (w *Window) swDispatchState(st *swEventState, typ, iface string, cancelable bool, d *EventData) *swEventState {
	ev := dom.NewEvent(typ, false, cancelable)
	ev.Interface = iface
	if d == nil {
		d = &EventData{}
	}
	ev.Detail = d
	st.ev, st.dispatching = ev, true
	s := w.wk.sw
	s.events[ev] = st
	// the microtask checkpoint after the listeners still counts as the
	// dispatch (waitUntil from a microtask of the handler is allowed, as
	// in Chromium)
	w.enter()
	w.DispatchTo(w, ev)
	w.exit()
	st.dispatching = false
	if st.fetch != nil {
		w.swFetchDispatched(st)
	}
	w.swMaybeFinish(st)
	return st
}

// swMaybeFinish ends an event whose dispatch is over and whose promises
// settled.
func (w *Window) swMaybeFinish(st *swEventState) {
	if st.finished || st.dispatching || st.pending > 0 {
		return
	}
	st.finished = true
	delete(w.wk.sw.events, st.ev)
	if st.done != nil {
		st.done(st.rejected)
	}
}

// swWaitUntil adds a lifetime promise (ExtendableEvent.waitUntil and
// respondWith); onSettle, if set, runs before the count drops.
func (w *Window) swWaitUntil(c *Call, ev *dom.Event, p js.Value, onSettle func(ok bool, v js.Value)) {
	st := w.swEventOf(ev)
	if !ev.IsTrusted || st == nil || st.finished || (!st.dispatching && st.pending == 0) {
		c.DOMError("InvalidStateError", "Failed to execute 'waitUntil' on 'ExtendableEvent': The event handler is already finished.")
	}
	st.pending++
	settle := func(ok bool, v js.Value) {
		if onSettle != nil {
			onSettle(ok, v)
		}
		w.rt.EnqueueJob(func() {
			if !ok {
				st.rejected = true
			}
			st.pending--
			w.swMaybeFinish(st)
		})
	}
	w.whenSettled(p, func(v js.Value) { settle(true, v) }, func(v js.Value) { settle(false, v) })
}

// whenSettled resolves v like Promise.resolve and calls onFul or onRej.
func (w *Window) whenSettled(v js.Value, onFul, onRej func(js.Value)) {
	p, err := w.callHelper("makePromiseResolved", v)
	if err != nil {
		onRej(w.ErrorValue(err))
		return
	}
	po := p.Object()
	if po == nil {
		onRej(js.Undefined)
		return
	}
	if !w.promiseThen.IsCallable() {
		onRej(js.Undefined)
		return
	}
	f := w.rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		a := js.Undefined
		if len(args) > 0 {
			a = args[0]
		}
		onFul(a)
		return js.Undefined, nil
	})
	g := w.rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		a := js.Undefined
		if len(args) > 0 {
			a = args[0]
		}
		onRej(a)
		return js.Undefined, nil
	})
	if _, err := w.rt.Call(w.promiseThen, p, f.Value(), g.Value()); err != nil {
		onRej(w.ErrorValue(err))
	}
}

// installSWEventClasses defines the extendable event interfaces.
func (w *Window) installSWEventClasses() {
	evh := func(c *Call) *dom.Event { return HostAs[*dom.Event](c) }
	dataOf := func(e *dom.Event) *EventData {
		d := eventData(e)
		if d == nil {
			d = &EventData{}
			e.Detail = d
		}
		return d
	}
	mk := func(name, parent string, init func(c *Call, e *dom.Event, d *EventData, dict *js.Object)) *Class {
		return w.DefineClass(name, parent, func(c *Call) js.Value {
			c.Need(1)
			e := dom.NewEvent(c.Str(0), false, false)
			e.Interface = name
			e.TimeStamp = w.nowMS()
			d := &EventData{wrapper: c.This.Object(), wrapperW: w, Values: map[string]js.Value{}}
			e.Detail = d
			dict := c.Arg(1).Object()
			if !c.Arg(1).IsNullish() && dict == nil {
				c.TypeError("Failed to construct '%s': The provided value is not of type '%sInit'.", name, name)
			}
			w.initEventDict(c, e, dict)
			if init != nil {
				init(c, e, d, dict)
			}
			c.This.Object().SetHost(e)
			return js.Undefined
		}, 1)
	}
	val := func(name string) Fn {
		return func(c *Call) js.Value {
			d := dataOf(evh(c))
			if v, ok := d.Values[name]; ok {
				return v
			}
			return js.Undefined
		}
	}
	ee := mk("ExtendableEvent", "Event", nil)
	ee.Method("waitUntil", 1, func(c *Call) js.Value {
		c.Need(1)
		w.swWaitUntil(c, evh(c), c.Arg(0), nil)
		return js.Undefined
	})
	mk("InstallEvent", "ExtendableEvent", nil)
	mem := mk("ExtendableMessageEvent", "ExtendableEvent", func(c *Call, e *dom.Event, d *EventData, dict *js.Object) {
		d.Values["data"], d.Values["source"], d.Values["ports"] = js.Null, js.Null, w.frozenArray(nil)
		if dict == nil {
			return
		}
		if v := c.Get(dict, "data"); !v.IsUndefined() {
			d.Values["data"] = v
		}
		if v := c.Get(dict, "lastEventId"); !v.IsUndefined() {
			d.LastEventID = w.toStr(v)
		}
		if v := c.Get(dict, "origin"); !v.IsUndefined() {
			d.Origin = w.toStr(v)
		}
		if v := c.Get(dict, "ports"); !v.IsUndefined() {
			d.Values["ports"] = w.frozenArray(c.Sequence(v))
		}
		if v := c.Get(dict, "source"); !v.IsNullish() {
			d.Values["source"] = v
		}
	})
	mem.Getter("data", val("data"))
	mem.Getter("origin", func(c *Call) js.Value { return Str(dataOf(evh(c)).Origin) })
	mem.Getter("lastEventId", func(c *Call) js.Value { return Str(dataOf(evh(c)).LastEventID) })
	mem.Getter("source", val("source"))
	mem.Getter("ports", val("ports"))
	ne := mk("NotificationEvent", "ExtendableEvent", func(c *Call, e *dom.Event, d *EventData, dict *js.Object) {
		if dict == nil || c.Get(dict, "notification").IsUndefined() {
			c.TypeError("Failed to construct 'NotificationEvent': required member notification is undefined.")
		}
		d.Values["notification"] = c.Get(dict, "notification")
		if v := c.Get(dict, "action"); !v.IsUndefined() {
			d.Data = w.toStr(v)
		}
	})
	ne.Getter("notification", val("notification"))
	ne.Getter("action", func(c *Call) js.Value { return Str(dataOf(evh(c)).Data) })
	ne.Getter("reply", func(c *Call) js.Value { return js.Null })
	se := mk("SyncEvent", "ExtendableEvent", func(c *Call, e *dom.Event, d *EventData, dict *js.Object) {
		if dict == nil || c.Get(dict, "tag").IsUndefined() {
			c.TypeError("Failed to construct 'SyncEvent': required member tag is undefined.")
		}
		d.Data = w.toStr(c.Get(dict, "tag"))
		if v := c.Get(dict, "lastChance"); !v.IsUndefined() {
			d.Persisted = c.RT.ToBoolean(v)
		}
	})
	se.Getter("tag", func(c *Call) js.Value { return Str(dataOf(evh(c)).Data) })
	se.Getter("lastChance", func(c *Call) js.Value { return Bool(dataOf(evh(c)).Persisted) })
	w.installFetchEventClass(mk, evh, dataOf) // sw_fetch.go
}

// ---------------------------------------------------------------------------
// Clients

// swClientObj is a Client / WindowClient object (a snapshot of the
// client when it was created, like Chromium's).
type swClientObj struct {
	c         *SWClient
	url       string
	frameType string
	hidden    bool
	focused   bool
}

func (w *Window) installClientsClasses() {
	s := w.wk.sw
	r := s.r
	key := s.reg.key
	cl := w.DefineClass("Clients", "", nil, 0)
	cl.PromiseMethod("get", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Str(0)
		r.mu.Lock()
		cli := r.clients[id]
		r.mu.Unlock()
		if cli == nil || cli.key != key || cli.closed.Load() || !cli.ready.Load() || cli.frozen() || !cli.secure {
			return w.ResolvedPromise(js.Undefined)
		}
		return w.ResolvedPromise(w.newClientObject(cli))
	})
	cl.PromiseMethod("matchAll", 0, func(c *Call) js.Value {
		incl, typ := false, "window"
		if v := c.Arg(0); !v.IsNullish() {
			opts := v.Object()
			if opts == nil {
				c.TypeError("Failed to execute 'matchAll' on 'Clients': The provided value is not of type 'ClientQueryOptions'.")
			}
			if x := c.Get(opts, "includeUncontrolled"); !x.IsUndefined() {
				incl = c.RT.ToBoolean(x)
			}
			if x := c.Get(opts, "type"); !x.IsUndefined() {
				typ = w.toStr(x)
				if typ != "window" && typ != "worker" && typ != "sharedworker" && typ != "all" {
					c.TypeError("Failed to execute 'matchAll' on 'Clients': Failed to read the 'type' property from 'ClientQueryOptions': The provided value '%s' is not a valid enum value of type ClientType.", typ)
				}
			}
		}
		var list []*SWClient
		r.mu.Lock()
		for _, cli := range r.clientsOfKeyLocked(key) {
			if !cli.ready.Load() || cli.frozen() || !cli.secure {
				continue
			}
			if !incl && cli.ctl.Load() != s.v {
				continue
			}
			list = append(list, cli)
		}
		r.mu.Unlock()
		if typ == "worker" || typ == "sharedworker" {
			list = nil
		}
		// most recently focused first, then creation order (Chromium)
		sort.SliceStable(list, func(i, j int) bool {
			fi, fj := list[i].focusTime.Load(), list[j].focusTime.Load()
			if fi != fj {
				return fi > fj
			}
			return list[i].seq < list[j].seq
		})
		vals := make([]js.Value, 0, len(list))
		for _, cli := range list {
			vals = append(vals, w.newClientObject(cli))
		}
		return w.ResolvedPromise(w.frozenArray(vals))
	})
	cl.PromiseMethod("openWindow", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURL(c.Str(0))
		if err != nil {
			return w.RejectedPromise(TypeErr("Failed to execute 'openWindow' on 'Clients': The URL provided (%s) is invalid.", c.Str(0)))
		}
		if strings.EqualFold(u.Scheme, "about") && u.Opaque == "blank" || !(strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
			return w.RejectedPromise(TypeErr("Failed to execute 'openWindow' on 'Clients': '%s' is not a valid URL to open.", c.Str(0)))
		}
		if time.Now().After(s.interactUntil) || r.cfg.OpenWindow == nil {
			return w.RejectedPromise(DOMErr("InvalidAccessError", "Failed to execute 'openWindow' on 'Clients': Not allowed to open a window."))
		}
		s.interactUntil = time.Time{} // one window per interaction
		p, resolve, reject := w.NewPromise()
		r.cfg.OpenWindow(key, u, func(id string, err error) {
			w.Post("dom-manipulation", func() {
				if err != nil {
					reject(w.ErrorValue(TypeErr("Failed to execute 'openWindow' on 'Clients': %s", err.Error())))
					return
				}
				r.mu.Lock()
				cli := r.clients[id]
				r.mu.Unlock()
				if cli == nil || cli.key != key {
					resolve(js.Null)
					return
				}
				resolve(w.newClientObject(cli))
			})
		})
		return p.Value()
	})
	cl.PromiseMethod("claim", 0, func(c *Call) js.Value {
		r.mu.Lock()
		if s.reg.active != s.v {
			r.mu.Unlock()
			return w.RejectedPromise(DOMErr("InvalidStateError", "Failed to execute 'claim' on 'Clients': Only the active worker can claim clients."))
		}
		var moved []*SWClient
		for _, cli := range r.clientsOfKeyLocked(key) {
			if !cli.secure || !cli.ready.Load() || cli.frozen() || cli.ctl.Load() == s.v {
				continue
			}
			if r.matchLocked(key, cli.url.Load()) != s.reg {
				continue
			}
			old := cli.ctl.Load()
			cli.ctl.Store(s.v)
			moved = append(moved, cli)
			if old != nil && old.reg != s.reg {
				defer r.afterClientGone(old.reg)
			}
		}
		r.mu.Unlock()
		for _, cli := range moved {
			cli := cli
			cli.post(func(cw *Window) { cw.swControllerChanged(cli) })
		}
		return w.ResolvedPromise(js.Undefined)
	})

	cc := w.DefineClass("Client", "", nil, 0)
	ch := func(c *Call) *swClientObj { return HostAs[*swClientObj](c) }
	cc.Getter("id", func(c *Call) js.Value { return Str(ch(c).c.id) })
	cc.Getter("url", func(c *Call) js.Value { return Str(ch(c).url) })
	cc.Getter("type", func(c *Call) js.Value { return Str("window") })
	cc.Getter("frameType", func(c *Call) js.Value { return Str(ch(c).frameType) })
	cc.Getter("lifecycleState", func(c *Call) js.Value {
		if ch(c).c.frozen() {
			return Str("frozen")
		}
		return Str("active")
	})
	cc.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		co := ch(c)
		m, err := w.serializeMessage(c.Arg(0), c.postOptions())
		c.Check(err)
		w.swPostToClient(co.c, m)
		return js.Undefined
	})
	wc := w.DefineClass("WindowClient", "Client", nil, 0)
	wc.Getter("visibilityState", func(c *Call) js.Value {
		if ch(c).hidden {
			return Str("hidden")
		}
		return Str("visible")
	})
	wc.Getter("focused", func(c *Call) js.Value { return Bool(ch(c).focused) })
	wc.Getter("ancestorOrigins", func(c *Call) js.Value { return w.frozenArray(nil) })
	wc.PromiseMethod("focus", 0, func(c *Call) js.Value {
		co := ch(c)
		if time.Now().After(s.interactUntil) {
			return w.RejectedPromise(DOMErr("InvalidAccessError", "Failed to execute 'focus' on 'WindowClient': Not allowed to focus a window."))
		}
		s.interactUntil = time.Time{}
		p, resolve, _ := w.NewPromise()
		if !co.c.post(func(cw *Window) {
			if f, ok := cw.host.(ScriptFocusHost); ok {
				f.FocusFromScript()
			}
			co.c.SetFocused(true)
			w.Post("dom-manipulation", func() { resolve(w.newClientObject(co.c)) })
		}) {
			resolve(js.Null)
		}
		return p.Value()
	})
	wc.PromiseMethod("navigate", 1, func(c *Call) js.Value {
		c.Need(1)
		co := ch(c)
		u, err := w.resolveURL(c.Str(0))
		if err != nil || !(strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
			return w.RejectedPromise(TypeErr("Failed to execute 'navigate' on 'WindowClient': Cannot navigate to URL: %s", c.Str(0)))
		}
		if co.c.ctl.Load() != s.v {
			return w.RejectedPromise(TypeErr("Failed to execute 'navigate' on 'WindowClient': This service worker is not the client's active service worker."))
		}
		p, resolve, reject := w.NewPromise()
		ctxID := co.c.ctxID
		start := time.Now()
		select {
		case swNavPollSem <- struct{}{}:
		default:
			reject(w.ErrorValue(DOMErr("InvalidStateError", "Failed to execute 'navigate' on 'WindowClient': Too many pending navigations.")))
			return p.Value()
		}
		if !co.c.post(func(cw *Window) { cw.host.Navigate(u.String(), false) }) {
			<-swNavPollSem
			reject(w.ErrorValue(TypeErr("Failed to execute 'navigate' on 'WindowClient': The client is gone.")))
			return p.Value()
		}
		wctx := w.ctx
		go func() {
			defer func() { <-swNavPollSem }()
			// the new document's client (same browsing context), if it is
			// same-origin with the worker
			deadline := time.Now().Add(swNavTimeout)
			t := time.NewTicker(20 * time.Millisecond)
			defer t.Stop()
			var found *SWClient
			for time.Now().Before(deadline) && found == nil {
				select {
				case <-wctx.Done():
					return
				case <-t.C:
				}
				r.mu.Lock()
				closed := r.closed
				if !closed {
					for _, x := range r.clients {
						if x != co.c && ctxID != "" && x.ctxID == ctxID && x.created.After(start) && x.ready.Load() {
							found = x
							break
						}
					}
				}
				r.mu.Unlock()
				if closed {
					return
				}
			}
			w.Post("dom-manipulation", func() {
				if found == nil || found.key != key {
					resolve(js.Null)
					return
				}
				resolve(w.newClientObject(found))
			})
		}()
		return p.Value()
	})
}

// ScriptFocusHost is an optional Host extension: bring the window's tab
// to the front (WindowClient.focus()).
type ScriptFocusHost interface{ FocusFromScript() }

// newClientObject creates a WindowClient object for cli.
func (w *Window) newClientObject(cli *SWClient) js.Value {
	co := &swClientObj{c: cli, frameType: cli.frameType, hidden: cli.hidden.Load(), focused: cli.focused.Load()}
	if u := cli.url.Load(); u != nil {
		co.url = netload.StripFragment(u).String()
		if u.Fragment != "" || u.RawFragment != "" {
			co.url = u.String()
		}
	}
	return w.rt.NewHostObject(w.classes["WindowClient"].JS, co).Value()
}

// swPostToClient delivers a message from this service worker to a
// client's container (Client.postMessage).
func (w *Window) swPostToClient(cli *SWClient, m *message) {
	s := w.wk.sw
	if cli.closed.Load() || cli.key != s.reg.key {
		m.discard()
		return
	}
	if cli.frozen() {
		// Chromium evicts a page in the back/forward cache that gets a
		// message from its service worker
		cli.evict("serviceworker-post-message")
		m.discard()
		return
	}
	v := s.v
	org := w.effOrigin().Serialize()
	if !cli.post(func(cw *Window) { cw.swContainerOf().enqueueMessage(m, v, org) }) {
		m.discard()
	}
}

// swPostToWorker delivers a message from this realm (a window or a
// service worker) to service worker v (ServiceWorker.postMessage): an
// ExtendableMessageEvent whose source is the sender's Client (or
// ServiceWorker).
func (w *Window) swPostToWorker(v *swVersion, m *message) {
	r := v.reg.r
	org := w.effOrigin()
	var from *SWClient
	var fromV *swVersion
	if w.wk != nil && w.wk.sw != nil {
		fromV = w.wk.sw.v
	} else {
		from = w.swClient
	}
	if !origin.SameOriginURL(org, v.scriptURL) {
		m.discard()
		return
	}
	// admission before the goroutine (security re-audit W2): at most
	// swMaxQueued messages wait for one version's worker; past that they
	// are dropped, as when the worker fails to start
	if v.msgWaiting.Add(1) > swMaxQueued {
		v.msgWaiting.Add(-1)
		m.discard()
		return
	}
	go func() {
		defer v.msgWaiting.Add(-1)
		done, err := r.runEvent(context.Background(), v, swStartTimeout, func(sw *Window, finish func()) {
			data, ports, derr := sw.deserializeMessage(m)
			typ := "message"
			if derr != nil {
				typ, data, ports = "messageerror", js.Null, nil
			}
			src := js.Null
			if from != nil && !from.closed.Load() {
				src = sw.newClientObject(from)
			} else if fromV != nil {
				src = sw.wk.sw.objs.workerObject(fromV)
			}
			d := &EventData{Origin: org.Serialize(), Values: map[string]js.Value{"data": data, "source": src, "ports": sw.frozenArray(ports)}}
			sw.swDispatchExtendable(typ, "ExtendableMessageEvent", d, func(bool) { finish() })
		})
		if err != nil {
			m.discard()
			return
		}
		_ = done
	}()
}

// Background Sync limits (per registration). Chromium keeps a pending
// registration per tag (registering a pending tag again reuses it) and
// fires them when online; past the limits register() rejects.
const (
	swMaxSyncTags     = 256 // distinct tags waiting for their event
	swMaxSyncInflight = 16  // sync events dispatched and not finished
)

// errSyncQueueFull rejects a register() past swMaxSyncTags.
var errSyncQueueFull = errors.New("too many pending sync registrations")

// queueSync queues a Background Sync event for tag (SyncManager.register):
// a tag already waiting is not queued twice, and one dispatcher per
// registration fires the queued tags in order at its active worker
// (security re-audit W2: no goroutine per call; everything is admitted
// before anything starts).
func (r *SWRegistry) queueSync(reg *swRegistration, tag string) error {
	r.mu.Lock()
	if r.closed || reg.removed {
		r.mu.Unlock()
		return errSWStopped
	}
	if !slices.Contains(reg.syncTags, tag) {
		if len(reg.syncTags) >= swMaxSyncTags {
			r.mu.Unlock()
			return errSyncQueueFull
		}
		reg.syncTags = append(reg.syncTags, tag)
	}
	start := !reg.syncRunning
	reg.syncRunning = true
	r.mu.Unlock()
	if start {
		go r.runSyncs(reg)
	}
	return nil
}

// runSyncs is a registration's sync dispatcher: it fires the queued tags
// one by one (waiting for the worker's readiness on its own goroutine)
// with at most swMaxSyncInflight sync events unfinished, and exits when
// the queue is empty.
func (r *SWRegistry) runSyncs(reg *swRegistration) {
	var inflight []<-chan struct{}
	for {
		// drop finished events; wait for the oldest one when full
		inflight = slices.DeleteFunc(inflight, func(ch <-chan struct{}) bool {
			select {
			case <-ch:
				return true
			default:
				return false
			}
		})
		if len(inflight) >= swMaxSyncInflight {
			<-inflight[0]
			continue
		}
		r.mu.Lock()
		if len(reg.syncTags) == 0 || r.closed || reg.removed {
			reg.syncTags = nil
			reg.syncRunning = false
			r.mu.Unlock()
			return
		}
		tag := reg.syncTags[0]
		reg.syncTags[0] = ""
		reg.syncTags = reg.syncTags[1:]
		v := reg.active
		r.mu.Unlock()
		if v == nil {
			continue
		}
		done, err := r.runEvent(context.Background(), v, swStartTimeout, func(sw *Window, finish func()) {
			sw.swDispatchExtendable("sync", "SyncEvent", &EventData{Data: tag}, func(bool) { finish() })
		})
		if err == nil && done != nil {
			inflight = append(inflight, done)
		}
	}
}

// swShowNotification implements ServiceWorkerRegistration.showNotification.
func (w *Window) swShowNotification(c *Call, ro *swRegObj) js.Value {
	r := ro.o.r
	reg := ro.reg
	const prefix = "Failed to execute 'showNotification' on 'ServiceWorkerRegistration': "
	r.mu.Lock()
	active := reg.active
	r.mu.Unlock()
	if active == nil {
		return w.RejectedPromise(TypeErr("%sNo active registration available on the ServiceWorkerRegistration.", prefix))
	}
	perm := "denied"
	if r.cfg.NotificationPermission != nil {
		perm = r.cfg.NotificationPermission(reg.key)
	}
	if perm != "granted" {
		return w.RejectedPromise(TypeErr("%sNo notification permission has been granted for this origin.", prefix))
	}
	d := NotificationData{Title: clipNotifStr(c.Str(0)), Dir: "auto", Timestamp: time.Now()}
	data := js.Null
	if v := c.Arg(1); !v.IsNullish() {
		opts := v.Object()
		if opts == nil {
			return w.RejectedPromise(TypeErr("%sThe provided value is not of type 'NotificationOptions'.", prefix))
		}
		str := func(k string) (string, bool) {
			x := c.Get(opts, k)
			if x.IsUndefined() {
				return "", false
			}
			return clipNotifStr(w.toStr(x)), true
		}
		if x := c.Get(opts, "badge"); !x.IsUndefined() {
			d.Badge = w.notificationURL(c, x)
		}
		if s, ok := str("body"); ok {
			d.Body = s
		}
		if x := c.Get(opts, "data"); !x.IsUndefined() {
			cd, err := w.cloneDirectForStorage(x)
			if err != nil {
				return w.RejectedPromise(err)
			}
			data = cd
		}
		if s, ok := str("dir"); ok && (s == "ltr" || s == "rtl" || s == "auto") {
			d.Dir = s
		}
		if x := c.Get(opts, "icon"); !x.IsUndefined() {
			d.Icon = w.notificationURL(c, x)
		}
		if x := c.Get(opts, "image"); !x.IsUndefined() {
			d.Image = w.notificationURL(c, x)
		}
		if s, ok := str("lang"); ok {
			d.Lang = s
		}
		if x := c.Get(opts, "renotify"); !x.IsUndefined() {
			d.Renotify = c.RT.ToBoolean(x)
		}
		if x := c.Get(opts, "requireInteraction"); !x.IsUndefined() {
			d.RequireInteraction = c.RT.ToBoolean(x)
		}
		if x := c.Get(opts, "silent"); !x.IsNullish() {
			d.Silent = c.RT.ToBoolean(x)
		}
		if s, ok := str("tag"); ok {
			d.Tag = s
		}
		if d.Renotify && d.Tag == "" {
			return w.RejectedPromise(TypeErr("%sNotifications which set the renotify flag must specify a non-empty tag.", prefix))
		}
	}
	if r.cfg.ShowNotification == nil {
		return w.RejectedPromise(TypeErr("%sNotifications are not available.", prefix))
	}
	var dataMsg *message
	if !data.IsNull() {
		if m, err := w.serializeMessage(data, nil); err == nil {
			dataMsg = m
		}
	}
	nd := d
	_, err := r.cfg.ShowNotification(reg.key, d, func(kind string) {
		if kind != "click" && kind != "close" {
			return
		}
		r.mu.Lock()
		act := reg.active
		r.mu.Unlock()
		if act == nil {
			return
		}
		r.fireNotification(act, "notification"+kind, nd, dataMsg)
	})
	if err != nil {
		return w.RejectedPromise(TypeErr("%s%s", prefix, err.Error()))
	}
	return w.ResolvedPromise(js.Undefined)
}

// fireNotification dispatches notificationclick or notificationclose;
// a click allows window interaction for swInteractionWindow.
func (r *SWRegistry) fireNotification(v *swVersion, typ string, n NotificationData, data *message) {
	r.runEvent(context.Background(), v, swStartTimeout, func(sw *Window, finish func()) {
		if typ == "notificationclick" {
			sw.wk.sw.interactUntil = time.Now().Add(swInteractionWindow)
		}
		no := sw.rt.NewObject()
		set := func(k string, v js.Value) { no.Set(sw.rt, k, v) }
		set("title", Str(n.Title))
		set("body", Str(n.Body))
		set("tag", Str(n.Tag))
		set("icon", Str(n.Icon))
		set("badge", Str(n.Badge))
		set("image", Str(n.Image))
		set("lang", Str(n.Lang))
		set("dir", Str(n.Dir))
		set("silent", Bool(n.Silent))
		set("requireInteraction", Bool(n.RequireInteraction))
		set("renotify", Bool(n.Renotify))
		set("timestamp", Num(float64(n.Timestamp.UnixMilli())))
		dv := js.Null
		if data != nil {
			if v, _, err := sw.deserializeMessage(data); err == nil {
				dv = v
			}
		}
		set("data", dv)
		set("close", sw.rt.NewFunction("close", 0, func(*js.Runtime, js.Value, []js.Value) (js.Value, error) {
			return js.Undefined, nil
		}).Value())
		d := &EventData{Values: map[string]js.Value{"notification": no.Value()}}
		sw.swDispatchExtendable(typ, "NotificationEvent", d, func(bool) {
			sw.wk.sw.interactUntil = time.Time{}
			finish()
		})
	})
}

package webapi

// Web Locks API: navigator.locks (LockManager) and Lock.
//
// One lock manager per origin (storage key) is shared by every window of
// the process (frames, other pages of the same origin), so its state is
// guarded by a mutex and may be touched from any page's event-loop
// goroutine. Grants, steals and other cross-window notifications are
// delivered to the owning window's event loop with Window.Post. When a
// window closes (its ctx is canceled) its held locks are released and its
// pending requests dropped. [SecureContext]: the interfaces and
// navigator.locks are absent from insecure contexts.

import (
	"slices"
	"strings"
	"sync"

	"browser/js"
)

const (
	maxLocksPerClient = 1000 // held + pending requests of one window
	maxLockNameLen    = 1 << 16
)

type lockKey struct {
	ns, org, part string
}

var lockManagers = struct {
	mu sync.Mutex
	m  map[lockKey]*lockManager
}{m: map[lockKey]*lockManager{}}

// lockManager is the lock state of one origin + storage partition. All
// fields are guarded by lockManagers.mu.
type lockManager struct {
	key    lockKey
	held   []*lockReq
	queues map[string][]*lockReq
	names  []string // queue names in insertion order (query order)
	users  int      // live clients
}

// lockClient is one window's view of its origin's manager (the host of
// navigator.locks).
type lockClient struct {
	w       *Window
	id      string
	mgr     *lockManager // set on first use (guarded by lockManagers.mu)
	dead    bool
	count   int // held + pending (guarded)
	watched bool
	helper  js.Value // callback runner (loop only)
}

// lockReq is a lock request; once granted it is the held lock.
type lockReq struct {
	name, mode string
	client     *lockClient
	// guarded by lockManagers.mu
	granted, released bool
	// owner loop only
	cb              js.Value
	resolve, reject func(js.Value)
	stolen          bool
}

func (w *Window) installLocks() {
	if w.wk != nil || !w.secureContext() {
		return // [SecureContext]
	}
	cl := &lockClient{w: w, id: newUUID(), helper: js.Undefined}
	lk := w.DefineClass("Lock", "", nil, 0)
	lh := func(c *Call) *lockReq { return HostAs[*lockReq](c) }
	lk.Getter("name", func(c *Call) js.Value { return Str(lh(c).name) })
	lk.Getter("mode", func(c *Call) js.Value { return Str(lh(c).mode) })
	w.setToStringTag(lk.Proto(), "Lock")

	lm := w.DefineClass("LockManager", "", nil, 0)
	lm.PromiseMethod("request", 2, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value { return w.lockRequest(c, HostAs[*lockClient](c)) })
	})
	lm.PromiseMethod("query", 0, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value { return w.lockQuery(c, HostAs[*lockClient](c)) })
	})
	w.setToStringTag(lm.Proto(), "LockManager")
	obj := w.rt.NewHostObject(lm.JS, cl)
	if nav := w.classes["Navigator"]; nav != nil {
		nav.Getter("locks", func(c *Call) js.Value { return obj.Value() })
	}
}

// lockManagerFor returns the client's manager, binding it on first use.
func (w *Window) lockManagerFor(c *Call, cl *lockClient) *lockManager {
	if w.closed || (w.doc != nil && w.doc.Window != w) {
		c.DOMError("InvalidStateError", "The document is not fully active.")
	}
	org := w.effOrigin()
	if org.IsOpaque() {
		c.DOMError("SecurityError", "Access to the Locks API is denied in this context.")
	}
	lockManagers.mu.Lock()
	defer lockManagers.mu.Unlock()
	if cl.mgr == nil {
		key := lockKey{ns: w.opts.StorageNamespace, org: org.Key(), part: w.storagePartition()}
		m := lockManagers.m[key]
		if m == nil {
			m = &lockManager{key: key, queues: map[string][]*lockReq{}}
			lockManagers.m[key] = m
		}
		m.users++
		cl.mgr = m
	}
	if !cl.watched {
		cl.watched = true
		go func() {
			<-w.ctx.Done()
			cl.closed()
		}()
	}
	return cl.mgr
}

func (w *Window) lockRequest(c *Call, cl *lockClient) js.Value {
	c.Need(2)
	name := c.Str(0)
	var opts *js.Object
	cb := c.Arg(1)
	if len(c.Args) >= 3 {
		opts = c.optDict(1, "LockOptions")
		cb = c.Arg(2)
	}
	if !cb.IsCallable() {
		c.TypeError("parameter %d is not of type 'Function'.", min(len(c.Args), 3))
	}
	mode := "exclusive"
	var ifAvailable, steal bool
	var signal *AbortSignal
	if opts != nil {
		ifAvailable = c.RT.ToBoolean(c.Get(opts, "ifAvailable"))
		if v := c.Get(opts, "mode"); !v.IsUndefined() {
			mode = w.toStr(v)
			if mode != "exclusive" && mode != "shared" {
				c.TypeError("Failed to read the 'mode' property from 'LockOptions': The provided value '%s' is not a valid enum value of type LockMode.", mode)
			}
		}
		if v := c.Get(opts, "signal"); !v.IsUndefined() {
			s, ok := w.abortSignalOf(v)
			if !ok {
				c.TypeError("Failed to read the 'signal' property from 'LockOptions': Failed to convert value to 'AbortSignal'.")
			}
			signal = s
		}
		steal = c.RT.ToBoolean(c.Get(opts, "steal"))
	}
	mgr := w.lockManagerFor(c, cl)
	if strings.HasPrefix(name, "-") {
		c.DOMError("NotSupportedError", "Names cannot start with '-'.")
	}
	if len(name) > maxLockNameLen {
		c.DOMError("NotSupportedError", "The lock name is too long.")
	}
	if steal && ifAvailable {
		c.DOMError("NotSupportedError", "The 'steal' and 'ifAvailable' options cannot be used together.")
	}
	if steal && mode != "exclusive" {
		c.DOMError("NotSupportedError", "The 'steal' option may only be used with 'exclusive' locks.")
	}
	if signal != nil && (steal || ifAvailable) {
		c.DOMError("NotSupportedError", "The 'signal' and 'steal' or 'ifAvailable' options cannot be used together.")
	}
	if signal != nil && signal.Aborted {
		return w.rejectedWith(signal.Reason)
	}
	p, resolve, reject := w.NewPromise()
	req := &lockReq{name: name, mode: mode, client: cl, cb: cb, resolve: resolve, reject: reject}

	lockManagers.mu.Lock()
	if cl.dead {
		lockManagers.mu.Unlock()
		c.DOMError("InvalidStateError", "The document is not fully active.")
	}
	if cl.count >= maxLocksPerClient {
		lockManagers.mu.Unlock()
		c.DOMError("QuotaExceededError", "Too many lock requests.")
	}
	var stolen []*lockReq
	unavailable := false
	switch {
	case steal:
		keep := mgr.held[:0]
		for _, h := range mgr.held {
			if h.name == name {
				h.released = true
				h.client.count--
				stolen = append(stolen, h)
				continue
			}
			keep = append(keep, h)
		}
		for i := len(keep); i < len(mgr.held); i++ {
			mgr.held[i] = nil
		}
		mgr.held = keep
		mgr.enqueue(req, true)
		cl.count++
	case ifAvailable && !mgr.grantable(req, false):
		unavailable = true
	default:
		mgr.enqueue(req, false)
		cl.count++
	}
	var grants []*lockReq
	if !unavailable {
		grants = mgr.process(name)
	}
	lockManagers.mu.Unlock()

	for _, h := range stolen {
		h := h
		h.client.w.Post("locks", func() {
			h.stolen = true
			h.reject(h.client.w.ErrorValue(DOMErr("AbortError", "Lock broken by another request with the 'steal' option.")))
		})
	}
	deliverGrants(grants)
	if unavailable {
		w.Post("locks", func() { w.runLockCallback(req, js.Null) })
	}
	if signal != nil {
		signal.AddAlgorithm(func() {
			lockManagers.mu.Lock()
			removed := mgr.dequeue(req)
			var g []*lockReq
			if removed {
				cl.count--
				g = mgr.process(name)
			}
			lockManagers.mu.Unlock()
			if removed {
				reject(signal.Reason)
			}
			deliverGrants(g)
		})
	}
	return p.Value()
}

// rejectedWith returns a promise rejected with v.
func (w *Window) rejectedWith(v js.Value) js.Value {
	p, _, reject := w.NewPromise()
	reject(v)
	return p.Value()
}

// ArgHostValue returns v's host value as T.
func ArgHostValue[T any](v js.Value) (T, bool) {
	var zero T
	o := v.Object()
	if o == nil {
		return zero, false
	}
	h, ok := o.Host().(T)
	return h, ok
}

// enqueue adds req to its name's queue (front: steal).
func (m *lockManager) enqueue(req *lockReq, front bool) {
	q, ok := m.queues[req.name]
	if !ok {
		m.names = append(m.names, req.name)
	}
	if front {
		q = append([]*lockReq{req}, q...)
	} else {
		q = append(q, req)
	}
	m.queues[req.name] = q
}

// dequeue removes a pending req; false if it is not queued.
func (m *lockManager) dequeue(req *lockReq) bool {
	q := m.queues[req.name]
	for i, r := range q {
		if r == req {
			q = withoutAt(q, i)
			m.setQueue(req.name, q)
			return true
		}
	}
	return false
}

func (m *lockManager) setQueue(name string, q []*lockReq) {
	if len(q) > 0 {
		m.queues[name] = q
		return
	}
	delete(m.queues, name)
	for i, n := range m.names {
		if n == name {
			m.names = append(m.names[:i:i], m.names[i+1:]...)
			break
		}
	}
}

// grantable implements "request is grantable" (queued: req is in the
// queue; otherwise an ifAvailable probe).
func (m *lockManager) grantable(req *lockReq, queued bool) bool {
	q := m.queues[req.name]
	if queued {
		if len(q) == 0 || q[0] != req {
			return false
		}
	} else if len(q) > 0 {
		return false
	}
	for _, h := range m.held {
		if h.name != req.name {
			continue
		}
		if req.mode == "exclusive" || h.mode == "exclusive" {
			return false
		}
	}
	return true
}

// process implements "process the lock request queue" for name and
// returns the requests granted (to be delivered outside the mutex).
func (m *lockManager) process(name string) []*lockReq {
	var out []*lockReq
	for i := 0; i < 1<<20; i++ {
		q := m.queues[name]
		if len(q) == 0 {
			break
		}
		req := q[0]
		if req.client.dead {
			q[0] = nil // q[1:] keeps the array, and with it q[0], alive
			m.setQueue(name, q[1:])
			req.client.count--
			continue
		}
		if !m.grantable(req, true) {
			break
		}
		q[0] = nil
		m.setQueue(name, q[1:])
		req.granted = true
		m.held = append(m.held, req)
		out = append(out, req)
	}
	return out
}

func deliverGrants(grants []*lockReq) {
	for _, r := range grants {
		r := r
		r.client.w.Post("locks", func() { r.client.w.runLockCallback(r, js.Undefined) })
	}
}

// release releases a held lock (no-op if stolen or already released).
func (r *lockReq) release() {
	lockManagers.mu.Lock()
	m := r.client.mgr
	var grants []*lockReq
	if m != nil && r.granted && !r.released {
		r.released = true
		r.client.count--
		for i, h := range m.held {
			if h == r {
				m.held = slices.Delete(m.held, i, i+1)
				break
			}
		}
		grants = m.process(r.name)
	}
	lockManagers.mu.Unlock()
	deliverGrants(grants)
}

// closed releases the client's locks and drops its requests (its window
// closed).
func (cl *lockClient) closed() {
	lockManagers.mu.Lock()
	m := cl.mgr
	cl.dead = true
	var grants []*lockReq
	if m != nil {
		names := map[string]bool{}
		keep := m.held[:0]
		for _, h := range m.held {
			if h.client == cl {
				h.released = true
				names[h.name] = true
				continue
			}
			keep = append(keep, h)
		}
		for i := len(keep); i < len(m.held); i++ {
			m.held[i] = nil
		}
		m.held = keep
		for _, name := range append([]string(nil), m.names...) {
			q := m.queues[name]
			nq := make([]*lockReq, 0, len(q))
			for _, r := range q {
				if r.client != cl {
					nq = append(nq, r)
				}
			}
			if len(nq) != len(q) {
				m.setQueue(name, nq)
				names[name] = true
			}
		}
		for name := range names {
			grants = append(grants, m.process(name)...)
		}
		cl.count = 0
		m.users--
		if m.users <= 0 && len(m.held) == 0 && len(m.queues) == 0 {
			delete(lockManagers.m, m.key)
		}
	}
	lockManagers.mu.Unlock()
	deliverGrants(grants)
}

const lockHelperSrc = `(function(){
"use strict";
const P = Promise, res = Promise.resolve, rej = Promise.reject, then = Promise.prototype.then, apply = Reflect.apply;
return function(cb, lock, ful, fail) {
  let p;
  try { p = apply(res, P, [apply(cb, undefined, [lock])]); } catch (e) { p = apply(rej, P, [e]); }
  apply(then, p, [ful, fail]);
};
})()`

// runLockCallback invokes the request's callback with its Lock (granted)
// or null (ifAvailable and not available) and settles the request's
// promise with the callback's result; a granted lock is released when the
// result settles.
func (w *Window) runLockCallback(r *lockReq, lock js.Value) {
	cl := r.client
	granted := lock.IsUndefined()
	if granted {
		if r.stolen {
			return
		}
		lock = w.rt.NewHostObject(w.classes["Lock"].JS, r).Value()
	}
	if !cl.helper.IsObject() {
		v, err := w.rt.RunScript("webapi:locks", lockHelperSrc)
		if err != nil {
			r.release()
			r.reject(w.ErrorValue(err))
			return
		}
		cl.helper = v
	}
	ful := w.Func("", 1, func(c *Call) js.Value {
		if granted {
			r.release()
		}
		r.resolve(c.Arg(0))
		return js.Undefined
	})
	fail := w.Func("", 1, func(c *Call) js.Value {
		if granted {
			r.release()
		}
		r.reject(c.Arg(0))
		return js.Undefined
	})
	if _, ok := w.CallFunction(cl.helper, js.Undefined, r.cb, lock, ful.Value(), fail.Value()); !ok && granted {
		r.release()
	}
}

func (w *Window) lockQuery(c *Call, cl *lockClient) js.Value {
	mgr := w.lockManagerFor(c, cl)
	type info struct{ name, mode, client string }
	var held, pending []info
	lockManagers.mu.Lock()
	for _, h := range mgr.held {
		held = append(held, info{h.name, h.mode, h.client.id})
	}
	for _, n := range mgr.names {
		for _, r := range mgr.queues[n] {
			if !r.client.dead {
				pending = append(pending, info{r.name, r.mode, r.client.id})
			}
		}
	}
	lockManagers.mu.Unlock()
	arr := func(list []info) js.Value {
		vals := make([]js.Value, len(list))
		for i, x := range list {
			vals[i] = w.PlainObject("name", x.name, "mode", x.mode, "clientId", x.client).Value()
		}
		return w.NewArray(vals...)
	}
	return w.ResolvedPromise(w.PlainObject("held", arr(held), "pending", arr(pending)).Value())
}

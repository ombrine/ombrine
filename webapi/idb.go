package webapi

// IndexedDB (W3C Indexed Database API 3.0): IDBFactory, IDBRequest,
// IDBOpenDBRequest, IDBDatabase, IDBTransaction and IDBVersionChangeEvent.
// Object stores, indexes, cursors and key ranges are in idb_store.go,
// values and keys in idb_value.go; the storage engine, transaction
// scheduling and the connection queue are in profile/idb.
//
// Execution model (as in Chromium): requests of a started transaction run
// one at a time, each in its own task that executes the operation against
// the backend and fires the request's success or error event; the
// transaction is active only while those events are dispatched (and in
// the task that created it, until the microtask checkpoint's "cleanup
// Indexed Database transactions"). A microtask checkpoint runs after each
// listener, so promise reactions in event handlers see an active
// transaction. When no request is pending and the transaction is
// inactive it commits, and "complete" fires in a later task.

import (
	"math"
	"sort"
	"strconv"
	"sync"

	"browser/dom"
	"browser/js"
	"browser/profile/cachestore"
	"browser/profile/idb"
)

// StorageBucket is a storage bucket: the storage of one origin in one
// partition (top-level site). Implementations are goroutine-safe (workers
// use their creator's bucket).
type StorageBucket interface {
	// IndexedDB is the bucket's IndexedDB backend.
	IndexedDB() *idb.Factory
	// Estimate reports usage and quota in bytes (navigator.storage).
	Estimate() (usage, quota int64)
	// Persisted reports whether the bucket is exempt from eviction.
	Persisted() bool
	// Persist asks for persistence and reports the result.
	Persist() bool
}

// StorageBucketHost is implemented by hosts that provide storage buckets
// (the engine: partitioned, from the profile). StorageBucket returns nil
// when the document may not have storage. Hosts without it get a
// per-page in-memory bucket for each storage key.
type StorageBucketHost interface {
	StorageBucket() StorageBucket
}

// memBucket is the fallback in-memory bucket.
type memBucket struct {
	f  *idb.Factory
	cs *cachestore.Storage
}

// memBucketQuota is the quota of a fallback bucket.
const memBucketQuota = 256 << 20

func newMemBucket() *memBucket {
	m := &memBucket{}
	m.f = idb.NewFactory(idb.Options{Quota: func() int64 {
		cu, _ := m.cs.LoadedUsage()
		return max(memBucketQuota-cu, 1)
	}})
	m.cs = cachestore.New(cachestore.Options{Quota: func() int64 { return max(memBucketQuota-m.f.Usage(), 1) }})
	return m
}

func (m *memBucket) IndexedDB() *idb.Factory           { return m.f }
func (m *memBucket) CacheStorage() *cachestore.Storage { return m.cs }
func (m *memBucket) CacheUsage() int64                 { return m.cs.Usage() }
func (m *memBucket) Estimate() (usage, quota int64) {
	return m.f.Usage() + m.cs.Usage(), memBucketQuota
}
func (m *memBucket) Persisted() bool { return false }
func (m *memBucket) Persist() bool   { return false }

// idbState is a window's IndexedDB state (event-loop goroutine), except
// agent, which is goroutine-safe.
type idbState struct {
	w          *Window
	keyH       *js.Object
	agent      *idbAgent
	newTxs     []*idbTxn             // created in the current task: cleanup at the checkpoint
	dbs        map[*idbDB]bool       // connections not closed
	memBuckets map[string]*memBucket // fallback buckets (top-level window only)
	factoryObj *js.Object
	storageObj *js.Object
	bucket     StorageBucket
	bucketSet  bool
	exceptions int // reportException count (listener exceptions during dispatch)
}

func (w *Window) idbState() *idbState {
	if w.idb == nil {
		s := &idbState{w: w, dbs: map[*idbDB]bool{}}
		s.agent = &idbAgent{w: w, txns: map[*idb.Txn]bool{}, conns: map[*idb.Conn]bool{}, reqs: map[*idb.Request]bool{}}
		w.idb = s
	}
	return w.idb
}

// storageBucket returns the window's bucket (nil: no storage).
func (w *Window) storageBucket() StorageBucket {
	s := w.idbState()
	if s.bucketSet {
		return s.bucket
	}
	s.bucketSet = true
	if w.effOrigin().IsOpaque() {
		return nil
	}
	if bh, ok := w.host.(StorageBucketHost); ok {
		if b := bh.StorageBucket(); b != nil {
			s.bucket = b
		}
		return s.bucket
	}
	if w.wk != nil {
		return nil
	}
	top := w.topWindow().idbState()
	if top.memBuckets == nil {
		top.memBuckets = map[string]*memBucket{}
	}
	key := w.storageKey()
	b := top.memBuckets[key]
	if b == nil {
		b = newMemBucket()
		top.memBuckets[key] = b
	}
	s.bucket = b
	return b
}

// idbAgent tracks the backend handles of a window so they are released
// when it closes, even if the tasks that would hand them to script never
// run. Goroutine-safe: backend callbacks run on any goroutine.
type idbAgent struct {
	w      *Window
	mu     sync.Mutex
	closed bool
	txns   map[*idb.Txn]bool
	conns  map[*idb.Conn]bool
	reqs   map[*idb.Request]bool
}

// deliver registers handles and queues fn on the window's loop; if the
// window is closed the handles are released at once instead.
func (a *idbAgent) deliver(c *idb.Conn, t *idb.Txn, r *idb.Request, fn func()) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		releaseIDB(c, t, r)
		return
	}
	if c != nil {
		a.conns[c] = true
	}
	if t != nil {
		a.txns[t] = true
	}
	if r != nil {
		a.reqs[r] = true
	}
	a.mu.Unlock()
	w := a.w
	w.host.PostTask("idb", func() {
		if w.closed {
			return // released by shutdown
		}
		defer w.guard("IndexedDB task", w.depth)
		fn()
		w.PerformMicrotaskCheckpoint()
	})
}

func releaseIDB(c *idb.Conn, t *idb.Txn, r *idb.Request) {
	if t != nil {
		t.Abort()
	}
	if c != nil {
		c.Close()
	}
	if r != nil {
		r.Done()
	}
}

// track registers an open request until its final event (released by
// shutdown if the window closes first).
func (a *idbAgent) track(r *idb.Request) {
	a.mu.Lock()
	closed := a.closed
	if !closed {
		a.reqs[r] = true
	}
	a.mu.Unlock()
	if closed {
		r.Done()
	}
}

func (a *idbAgent) forgetTxn(t *idb.Txn) {
	a.mu.Lock()
	delete(a.txns, t)
	a.mu.Unlock()
}

func (a *idbAgent) forgetReq(r *idb.Request) {
	a.mu.Lock()
	delete(a.reqs, r)
	a.mu.Unlock()
}

func (a *idbAgent) forgetConn(c *idb.Conn) {
	a.mu.Lock()
	delete(a.conns, c)
	a.mu.Unlock()
}

// shutdown releases every handle (Window.Close).
func (a *idbAgent) shutdown() {
	a.mu.Lock()
	a.closed = true
	txns, conns, reqs := a.txns, a.conns, a.reqs
	a.txns, a.conns, a.reqs = map[*idb.Txn]bool{}, map[*idb.Conn]bool{}, map[*idb.Request]bool{}
	a.mu.Unlock()
	for t := range txns {
		t.Abort()
	}
	for c := range conns {
		c.Close()
	}
	for r := range reqs {
		r.Done()
	}
}

// task queues fn as an IndexedDB task (dispatch at depth 0, so a
// microtask checkpoint follows each listener).
func (s *idbState) task(fn func()) {
	s.agent.deliver(nil, nil, nil, fn)
}

// idbClose is called by Window.Close.
func (w *Window) idbClose() {
	if w.idb != nil {
		w.idb.agent.shutdown()
	}
}

// idbCheckpoint implements "cleanup Indexed Database transactions" at the
// end of a microtask checkpoint.
func (w *Window) idbCheckpoint() {
	s := w.idb
	if s == nil || len(s.newTxs) == 0 {
		return
	}
	txs := s.newTxs
	s.newTxs = nil
	for _, t := range txs {
		if t.state == txActive {
			t.state = txInactive
		}
		t.maybeCommit()
	}
}

// idbNoteException is called by reportException.
func (w *Window) idbNoteException() {
	if w.idb != nil {
		w.idb.exceptions++
	}
}

func idbErrValue(w *Window, err error) js.Value {
	if e, ok := err.(*idb.Error); ok {
		return w.newDOMException(e.Name, e.Message)
	}
	return w.newDOMException("UnknownError", err.Error())
}

func toDOMErr(err error) error {
	if e, ok := err.(*idb.Error); ok {
		return DOMErr(e.Name, e.Message)
	}
	return err
}

// ---------------------------------------------------------------------------
// Requests

// idbRequest is an IDBRequest or IDBOpenDBRequest.
type idbRequest struct {
	Target
	w      *Window
	open   bool
	source js.Value
	tx     *idbTxn
	done   bool
	result js.Value
	err    js.Value
	op     func() (js.Value, error) // the operation (transaction requests)
	cursor *idbCursor               // cursor requests
	breq   *idb.Request             // open/delete requests
	// internal: a metadata change queued to the backend in request
	// order (no events; a failure aborts the transaction)
	internal bool
}

func (s *idbState) newRequest(cl string, source js.Value, tx *idbTxn) *idbRequest {
	w := s.w
	r := &idbRequest{w: w, source: source, tx: tx, result: js.Undefined, err: js.Null}
	o := w.rt.NewHostObject(w.classes[cl].JS, r)
	r.SetJSObject(o)
	if tx != nil {
		r.SetParent(tx)
	}
	return r
}

func (r *idbRequest) value() js.Value { return r.JSObject().Value() }

// fire dispatches a success (or error) event at a transaction request
// with the transaction active during dispatch, then aborts the
// transaction if a listener threw or an error event was not canceled.
func (s *idbState) fireRequest(r *idbRequest, success bool) {
	w := s.w
	t := r.tx
	var ev *dom.Event
	if success {
		ev = dom.NewEvent("success", false, false)
	} else {
		ev = dom.NewEvent("error", true, true)
	}
	if t != nil && t.state == txInactive {
		t.state = txActive
	}
	before := s.exceptions
	w.DispatchTo(r, ev)
	if t == nil {
		return
	}
	if t.state == txActive {
		t.state = txInactive
	}
	if t.state == txFinished {
		return
	}
	if s.exceptions != before && t.state != txCommitting {
		t.abort("AbortError", "Uncaught exception in event handler.")
		return
	}
	if !success && !ev.DefaultPrevented() {
		t.abortWith(r.err)
	}
}

func (w *Window) installIDBRequest() {
	rc := w.DefineClass("IDBRequest", "EventTarget", nil, 0)
	rh := func(c *Call) *idbRequest { return HostAs[*idbRequest](c) }
	rc.Getter("result", func(c *Call) js.Value {
		r := rh(c)
		if !r.done {
			c.DOMError("InvalidStateError", "Failed to read the 'result' property from 'IDBRequest': The request has not finished.")
		}
		return r.result
	})
	rc.Getter("error", func(c *Call) js.Value {
		r := rh(c)
		if !r.done {
			c.DOMError("InvalidStateError", "Failed to read the 'error' property from 'IDBRequest': The request has not finished.")
		}
		return r.err
	})
	rc.Getter("source", func(c *Call) js.Value {
		r := rh(c)
		if r.source.IsUndefined() {
			return js.Null
		}
		return r.source
	})
	rc.Getter("transaction", func(c *Call) js.Value {
		if t := rh(c).tx; t != nil {
			return t.value()
		}
		return js.Null
	})
	rc.Getter("readyState", func(c *Call) js.Value {
		if rh(c).done {
			return Str("done")
		}
		return Str("pending")
	})
	rc.Handlers("success", "error")
	w.setToStringTag(rc.Proto(), "IDBRequest")
	oc := w.DefineClass("IDBOpenDBRequest", "IDBRequest", nil, 0)
	oc.Handlers("blocked", "upgradeneeded")
	w.setToStringTag(oc.Proto(), "IDBOpenDBRequest")
}

// ---------------------------------------------------------------------------
// IDBFactory

func (w *Window) installIndexedDB() {
	w.installIDBRequest()
	w.installIDBVersionChangeEvent()
	w.installDOMStringList()
	w.installIDBDatabase()
	w.installIDBTransaction()
	w.installIDBStore()
	w.installIDBRecord()
	w.installIDBIndex()
	w.installIDBCursor()
	w.installIDBKeyRange()

	s := w.idbState()
	fc := w.DefineClass("IDBFactory", "", nil, 0)
	deny := func(c *Call, op string) *idb.Factory {
		b := w.storageBucket()
		if b == nil || b.IndexedDB() == nil {
			c.DOMError("SecurityError", "Failed to execute '"+op+"' on 'IDBFactory': access to the Indexed Database API is denied in this context.")
		}
		return b.IndexedDB()
	}
	fc.Method("open", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.W.idbName(c.Arg(0))
		var version uint64
		if c.Has(1) {
			version = c.enforceRangeULL(1, "open", "IDBFactory")
			if version == 0 {
				c.TypeError("Failed to execute 'open' on 'IDBFactory': The version provided must not be 0.")
			}
		}
		f := deny(c, "open")
		return s.open(f, name, version).value()
	})
	fc.Method("deleteDatabase", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.W.idbName(c.Arg(0))
		f := deny(c, "deleteDatabase")
		return s.deleteDatabase(f, name).value()
	})
	fc.PromiseMethod("databases", 0, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value {
			f := deny(c, "databases")
			p, resolve, _ := w.NewPromise()
			list := f.Databases()
			s.task(func() {
				vals := make([]js.Value, 0, len(list))
				for _, d := range list {
					vals = append(vals, w.PlainObject("name", d.Name, "version", float64(d.Version)).Value())
				}
				resolve(w.NewArray(vals...))
			})
			return p.Value()
		})
	})
	fc.Method("cmp", 2, func(c *Call) js.Value {
		c.Need(2)
		a := c.key(0, "cmp", "IDBFactory", "first")
		b := c.key(1, "cmp", "IDBFactory", "second")
		return Int(idb.Compare(a, b))
	})
	w.setToStringTag(fc.Proto(), "IDBFactory")
	s.factoryObj = w.rt.NewHostObject(fc.JS, s)
	w.classes["Window"].Getter("indexedDB", func(c *Call) js.Value { return s.factoryObj.Value() })
}

// enforceRangeULL converts argument i as [EnforceRange] unsigned long long.
func (c *Call) enforceRangeULL(i int, op, iface string) uint64 {
	f := c.Num(i)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to execute '%s' on '%s': Value is not of type 'unsigned long long'.", op, iface)
	}
	f = math.Trunc(f)
	if f < 0 || f > 1<<53-1 {
		c.TypeError("Failed to execute '%s' on '%s': Value is outside the 'unsigned long long' value range.", op, iface)
	}
	return uint64(f)
}

// enforceRangeUL converts argument i as [EnforceRange] unsigned long.
func (c *Call) enforceRangeUL(v js.Value, op, iface string) uint32 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to execute '%s' on '%s': Value is not of type 'unsigned long'.", op, iface)
	}
	f = math.Trunc(f)
	if f < 0 || f > math.MaxUint32 {
		c.TypeError("Failed to execute '%s' on '%s': Value is outside the 'unsigned long' value range.", op, iface)
	}
	return uint32(f)
}

// key converts argument i to a valid key (DataError otherwise).
func (c *Call) key(i int, op, iface, what string) idb.Key {
	k, err := c.W.toKey(c.Arg(i))
	if err == errInvalidKey {
		c.DOMError("DataError", "Failed to execute '"+op+"' on '"+iface+"': The parameter is not a valid key.")
	}
	c.Check(err)
	return k
}

func (s *idbState) open(f *idb.Factory, name string, version uint64) *idbRequest {
	w := s.w
	r := s.newRequest("IDBOpenDBRequest", js.Null, nil)
	r.open = true
	a := s.agent
	var db *idbDB // set when the connection reaches script
	cb := idb.RequestCallbacks{
		Blocked: func(oldV, newV uint64, _ bool) {
			a.deliver(nil, nil, nil, func() {
				w.FireEventData(r, "blocked", "IDBVersionChangeEvent", false, false, versionData(oldV, newV, false))
			})
		},
		Upgrade: func(c *idb.Conn, t *idb.Txn, oldV uint64) {
			a.deliver(c, t, nil, func() { s.upgrade(r, c, t, oldV, &db) })
		},
		Success: func(c *idb.Conn, _ uint64) {
			a.deliver(c, nil, nil, func() {
				a.forgetReq(r.breq)
				if db == nil {
					db = s.newDB(c)
				}
				r.done, r.result = true, db.value()
				s.fireRequest(r, true)
			})
		},
		Error: func(err *idb.Error) {
			a.deliver(nil, nil, nil, func() {
				a.forgetReq(r.breq)
				r.done, r.result, r.err = true, js.Undefined, idbErrValue(w, err)
				s.fireRequest(r, false)
			})
		},
	}
	conncb := idb.ConnCallbacks{
		VersionChange: func(oldV, newV uint64, deleting bool, ack func()) {
			if w.frozenNow() {
				// a page in the back/forward cache cannot answer: it is
				// evicted, which closes the connection (Chromium)
				w.bfEvict("indexeddb-event")
			}
			a.deliver(nil, nil, nil, func() {
				defer ack()
				if db != nil && !db.closePending {
					w.FireEventData(db, "versionchange", "IDBVersionChangeEvent", false, false, versionData(oldV, newV, deleting))
				}
			})
		},
		ForcedClose: func() {
			a.deliver(nil, nil, nil, func() {
				if db != nil {
					db.forcedClose()
				}
			})
		},
	}
	r.breq = f.Open(name, version, idbCodec{}, cb, conncb)
	a.track(r.breq)
	return r
}

func versionData(oldV, newV uint64, deleting bool) *EventData {
	nv := js.Null
	if !deleting {
		nv = js.Number(float64(newV))
	}
	return &EventData{Values: map[string]js.Value{"oldVersion": js.Number(float64(oldV)), "newVersion": nv}}
}

func (s *idbState) deleteDatabase(f *idb.Factory, name string) *idbRequest {
	w := s.w
	r := s.newRequest("IDBOpenDBRequest", js.Null, nil)
	r.open = true
	a := s.agent
	cb := idb.RequestCallbacks{
		Blocked: func(oldV, newV uint64, _ bool) {
			a.deliver(nil, nil, nil, func() {
				w.FireEventData(r, "blocked", "IDBVersionChangeEvent", false, false, versionData(oldV, 0, true))
			})
		},
		Success: func(_ *idb.Conn, oldV uint64) {
			a.deliver(nil, nil, nil, func() {
				r.done, r.result = true, js.Undefined
				w.FireEventData(r, "success", "IDBVersionChangeEvent", false, false, versionData(oldV, 0, true))
			})
		},
		Error: func(err *idb.Error) {
			a.deliver(nil, nil, nil, func() {
				r.done, r.result, r.err = true, js.Undefined, idbErrValue(w, err)
				w.FireEvent(r, "error", true, true)
			})
		},
	}
	r.breq = f.DeleteDatabase(name, cb)
	return r
}

// upgrade runs "upgrade a database": the versionchange transaction's
// upgradeneeded event.
func (s *idbState) upgrade(r *idbRequest, c *idb.Conn, bt *idb.Txn, oldV uint64, dbp **idbDB) {
	w := s.w
	db := s.newDB(c)
	*dbp = db
	db.version = c.Version()
	t := s.newTxn(db, bt, idb.VersionChange, nil, "default")
	t.started = true
	t.openReq = r
	t.prevSchema = db.prevSchemaForUpgrade(oldV)
	db.upgradeTx = t
	r.done, r.result, r.tx = true, db.value(), t
	t.state = txActive
	before := s.exceptions
	w.FireEventData(r, "upgradeneeded", "IDBVersionChangeEvent", false, false, versionData(oldV, db.version, false))
	if t.state == txActive {
		t.state = txInactive
	}
	if s.exceptions != before && t.state != txFinished {
		t.abort("AbortError", "Uncaught exception in event handler.")
		return
	}
	t.maybeCommit()
}

// ---------------------------------------------------------------------------
// IDBVersionChangeEvent and DOMStringList

func (w *Window) installIDBVersionChangeEvent() {
	vc := w.DefineClass("IDBVersionChangeEvent", "Event", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "IDBVersionChangeEvent"
		e.TimeStamp = w.nowMS()
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct 'IDBVersionChangeEvent': The provided value is not of type 'IDBVersionChangeEventInit'.")
		}
		w.initEventDict(c, e, dict)
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		d.setValue("oldVersion", js.Number(0))
		d.setValue("newVersion", js.Null)
		if dict != nil {
			if v := c.Get(dict, "newVersion"); !v.IsNullish() {
				d.setValue("newVersion", js.Number(float64(c.enforceRangeULLValue(v, "IDBVersionChangeEvent"))))
			}
			if v := c.Get(dict, "oldVersion"); !v.IsUndefined() {
				d.setValue("oldVersion", js.Number(float64(c.enforceRangeULLValue(v, "IDBVersionChangeEvent"))))
			}
		}
		e.Detail = d
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	get := func(name string) Fn {
		return func(c *Call) js.Value {
			e := HostAs[*dom.Event](c)
			if d := eventData(e); d != nil {
				v := d.value(name)
				if !v.IsUndefined() {
					return v
				}
			}
			if name == "newVersion" {
				return js.Null
			}
			return js.Number(0)
		}
	}
	vc.Getter("oldVersion", get("oldVersion"))
	vc.Getter("newVersion", get("newVersion"))
	w.setToStringTag(vc.Proto(), "IDBVersionChangeEvent")
}

func (c *Call) enforceRangeULLValue(v js.Value, iface string) uint64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) < 0 || math.Trunc(f) > 1<<53-1 {
		c.TypeError("Failed to construct '%s': Value is outside the 'unsigned long long' value range.", iface)
	}
	return uint64(math.Trunc(f))
}

type domStringList struct{ items []string }

type domStringListHooks struct {
	l     *domStringList
	proto *js.Object
}

func (h *domStringListHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if i, ok := key.Index(); ok && int(i) < len(h.l.items) {
		return js.String(h.l.items[i]), true, nil
	}
	return js.Undefined, false, nil
}
func (h *domStringListHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if _, ok := key.Index(); ok {
		return true, nil
	}
	return false, nil
}
func (h *domStringListHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if i, ok := key.Index(); ok && int(i) < len(h.l.items) {
		return true, nil
	}
	return false, nil
}
func (h *domStringListHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	keys := make([]js.PropertyKey, len(h.l.items))
	for i := range h.l.items {
		keys[i] = js.StrKey(strconv.Itoa(i))
	}
	return keys
}

func (w *Window) installDOMStringList() {
	cl := w.DefineClass("DOMStringList", "", nil, 0)
	lh := func(c *Call) *domStringList { return HostAs[*domStringList](c) }
	cl.Getter("length", func(c *Call) js.Value { return Int(len(lh(c).items)) })
	cl.Method("item", 1, func(c *Call) js.Value {
		c.Need(1)
		l := lh(c)
		i := c.ULong(0)
		if int(i) >= len(l.items) {
			return js.Null
		}
		return Str(l.items[i])
	})
	cl.Method("contains", 1, func(c *Call) js.Value {
		c.Need(1)
		s := c.W.idbName(c.Arg(0))
		for _, x := range lh(c).items {
			if x == s {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	w.setToStringTag(cl.Proto(), "DOMStringList")
}

// newStringList returns a DOMStringList of the sorted names.
func (w *Window) newStringList(names []string) js.Value {
	items := append([]string(nil), names...)
	sortUTF16(items)
	cl := w.classes["DOMStringList"]
	l := &domStringList{items: items}
	o := w.rt.NewExoticObject(cl.JS, l, &domStringListHooks{l: l, proto: cl.Proto()})
	return o.Value()
}

// sortUTF16 sorts strings by UTF-16 code units (IndexedDB name order).
func sortUTF16(ss []string) {
	sort.Slice(ss, func(i, j int) bool { return idb.Compare(idb.StrKey(ss[i]), idb.StrKey(ss[j])) < 0 })
}

// ---------------------------------------------------------------------------
// IDBDatabase

// idbDB is an IDBDatabase (a connection).
type idbDB struct {
	Target
	w            *Window
	s            *idbState
	conn         *idb.Conn
	name         string
	version      uint64
	schema       *idb.Schema // the connection's object store set
	closePending bool
	closed       bool
	txs          map[*idbTxn]bool // unfinished transactions
	upgradeTx    *idbTxn
}

func (s *idbState) newDB(c *idb.Conn) *idbDB {
	w := s.w
	db := &idbDB{w: w, s: s, conn: c, name: c.Name(), version: c.Version(), schema: c.Schema(), txs: map[*idbTxn]bool{}}
	db.SetJSObject(w.rt.NewHostObject(w.classes["IDBDatabase"].JS, db))
	s.dbs[db] = true
	return db
}

func (db *idbDB) value() js.Value { return db.JSObject().Value() }

// prevSchemaForUpgrade is the metadata to restore if the upgrade aborts.
func (db *idbDB) prevSchemaForUpgrade(oldV uint64) *idb.Schema {
	sc := *db.schema
	sc.Version = oldV
	if oldV == 0 {
		sc.Stores = nil
	}
	return &sc
}

func (db *idbDB) storeNames() []string {
	names := make([]string, 0, len(db.schema.Stores))
	for _, st := range db.schema.Stores {
		names = append(names, st.Name)
	}
	return names
}

// close implements "close a database connection".
func (db *idbDB) close() {
	if db.closePending {
		return
	}
	db.closePending = true
	db.conn.Close()
	db.maybeClosed()
}

func (db *idbDB) maybeClosed() {
	if db.closePending && len(db.txs) == 0 && !db.closed {
		db.closed = true
		delete(db.s.dbs, db)
		db.s.agent.forgetConn(db.conn)
	}
}

// forcedClose: the browser closed the connection (site data cleared).
func (db *idbDB) forcedClose() {
	if db.closed {
		return
	}
	db.closePending = true
	for t := range db.txs {
		t.abort("AbortError", "The connection was closed.")
	}
	db.maybeClosed()
	db.closed = true
	db.w.FireEvent(db, "close", false, false)
}

func (w *Window) installIDBDatabase() {
	dc := w.DefineClass("IDBDatabase", "EventTarget", nil, 0)
	dh := func(c *Call) *idbDB { return HostAs[*idbDB](c) }
	dc.Getter("name", func(c *Call) js.Value { return Str(dh(c).name) })
	dc.Getter("version", func(c *Call) js.Value { return Num(float64(dh(c).version)) })
	dc.Getter("objectStoreNames", func(c *Call) js.Value { return w.newStringList(dh(c).storeNames()) })
	dc.Method("createObjectStore", 1, func(c *Call) js.Value {
		c.Need(1)
		db := dh(c)
		name := c.W.idbName(c.Arg(0))
		kp := idb.KeyPath{}
		autoInc := false
		if o := c.optDict(1, "IDBObjectStoreParameters"); o != nil {
			if v := c.Get(o, "autoIncrement"); !v.IsUndefined() {
				autoInc = c.RT.ToBoolean(v)
			}
			if v := c.Get(o, "keyPath"); !v.IsNullish() {
				kp = c.keyPath(v)
			}
		}
		t := db.upgradeTx
		if t == nil {
			c.DOMError("InvalidStateError", "Failed to execute 'createObjectStore' on 'IDBDatabase': The database is not running a version change transaction.")
		}
		if t.state != txActive {
			c.DOMError("TransactionInactiveError", "Failed to execute 'createObjectStore' on 'IDBDatabase': The transaction is not active.")
		}
		if !kp.Valid() {
			c.DOMError("SyntaxError", "Failed to execute 'createObjectStore' on 'IDBDatabase': The keyPath option is not a valid key path.")
		}
		if db.schema.Store(name) != nil {
			c.DOMError("ConstraintError", "Failed to execute 'createObjectStore' on 'IDBDatabase': An object store with the specified name already exists.")
		}
		if autoInc && (kp.IsArray() || (kp.Kind == idb.KeyPathString && kp.Paths[0] == "")) {
			c.DOMError("InvalidAccessError", "Failed to execute 'createObjectStore' on 'IDBDatabase': The autoIncrement option was set but the keyPath option was empty or an array.")
		}
		var meta *idb.StoreMeta
		t.metaOp(c, func(sc *idb.Schema) *idb.Error {
			m, e := sc.AddStore(name, kp, autoInc)
			meta = m
			return e
		}, func(bt *idb.Txn) error {
			_, err := bt.CreateStore(name, kp, autoInc)
			return err
		})
		st := t.storeHandle(meta.Name)
		st.created = true
		return st.value()
	})
	dc.Method("deleteObjectStore", 1, func(c *Call) js.Value {
		c.Need(1)
		db := dh(c)
		name := c.W.idbName(c.Arg(0))
		t := db.upgradeTx
		if t == nil {
			c.DOMError("InvalidStateError", "Failed to execute 'deleteObjectStore' on 'IDBDatabase': The database is not running a version change transaction.")
		}
		if t.state != txActive {
			c.DOMError("TransactionInactiveError", "Failed to execute 'deleteObjectStore' on 'IDBDatabase': The transaction is not active.")
		}
		meta := db.schema.Store(name)
		if meta == nil {
			c.DOMError("NotFoundError", "Failed to execute 'deleteObjectStore' on 'IDBDatabase': The specified object store was not found.")
		}
		id := meta.ID
		t.metaOp(c, func(sc *idb.Schema) *idb.Error {
			_, e := sc.RemoveStore(id)
			return e
		}, func(bt *idb.Txn) error { return bt.DeleteStore(id) })
		if h := t.stores[name]; h != nil {
			h.m()
			h.deleted = true
			h.dropIndexes()
			delete(t.stores, name)
			t.deletedStores = append(t.deletedStores, h)
		}
		return js.Undefined
	})
	dc.Method("transaction", 1, func(c *Call) js.Value {
		c.Need(1)
		db := dh(c)
		var names []string
		v := c.Arg(0)
		if l, ok := ArgHost[*domStringList](c, 0); ok {
			names = append(names, l.items...)
		} else if o := v.Object(); o != nil {
			for _, x := range c.Sequence(v) {
				names = append(names, w.idbName(x))
			}
		} else {
			names = []string{w.idbName(v)}
		}
		mode := idb.ReadOnly
		if c.Has(1) {
			switch m := c.Str(1); m {
			case "readonly":
			case "readwrite":
				mode = idb.ReadWrite
			case "versionchange":
				mode = idb.VersionChange
			default:
				c.TypeError("Failed to execute 'transaction' on 'IDBDatabase': The provided value '%s' is not a valid enum value of type IDBTransactionMode.", m)
			}
		}
		durability := "default"
		if o := c.optDict(2, "IDBTransactionOptions"); o != nil {
			if v := c.Get(o, "durability"); !v.IsUndefined() {
				durability = w.toStr(v)
				if durability != "default" && durability != "strict" && durability != "relaxed" {
					c.TypeError("Failed to execute 'transaction' on 'IDBDatabase': Failed to read the 'durability' property from 'IDBTransactionOptions': The provided value '%s' is not a valid enum value of type IDBTransactionDurability.", durability)
				}
			}
		}
		if db.upgradeTx != nil && db.upgradeTx.state != txFinished {
			c.DOMError("InvalidStateError", "Failed to execute 'transaction' on 'IDBDatabase': A version change transaction is running.")
		}
		if db.closePending {
			c.DOMError("InvalidStateError", "Failed to execute 'transaction' on 'IDBDatabase': The database connection is closing.")
		}
		seen := map[string]bool{}
		var scope []string
		for _, n := range names {
			if seen[n] {
				continue
			}
			seen[n] = true
			if db.schema.Store(n) == nil {
				c.DOMError("NotFoundError", "Failed to execute 'transaction' on 'IDBDatabase': One of the specified object stores was not found.")
			}
			scope = append(scope, n)
		}
		if len(scope) == 0 {
			c.DOMError("InvalidAccessError", "Failed to execute 'transaction' on 'IDBDatabase': The transaction scope is empty.")
		}
		if mode != idb.ReadOnly && mode != idb.ReadWrite {
			c.TypeError("Failed to execute 'transaction' on 'IDBDatabase': The mode provided ('versionchange') is not one of 'readonly' or 'readwrite'.")
		}
		t := db.s.newTxn(db, nil, mode, scope, durability)
		s := db.s
		bt, err := db.conn.Transaction(scope, mode, func() {
			s.agent.deliver(nil, nil, nil, t.onStart)
		})
		if err != nil {
			delete(db.txs, t)
			c.Check(toDOMErr(err))
		}
		t.bt = bt
		s.agent.mu.Lock()
		s.agent.txns[bt] = true
		s.agent.mu.Unlock()
		s.newTxs = append(s.newTxs, t)
		return t.value()
	})
	dc.Method("close", 0, func(c *Call) js.Value {
		dh(c).close()
		return js.Undefined
	})
	dc.Handlers("abort", "close", "error", "versionchange")
	w.setToStringTag(dc.Proto(), "IDBDatabase")
}

// keyPath converts a keyPath option (string or sequence of strings).
func (c *Call) keyPath(v js.Value) idb.KeyPath {
	if o := v.Object(); o != nil && o.IsArray() {
		var ps []string
		for _, x := range c.Sequence(v) {
			ps = append(ps, c.W.toStr(x))
		}
		return idb.KeyPath{Kind: idb.KeyPathArray, Paths: ps}
	}
	return idb.StringPath(c.W.toStr(v))
}

// keyPathValue converts a key path to its JS form (null, string or a new
// array).
func (w *Window) keyPathValue(kp idb.KeyPath) js.Value {
	switch kp.Kind {
	case idb.KeyPathString:
		return Str(kp.Paths[0])
	case idb.KeyPathArray:
		return w.StrArray(kp.Paths)
	}
	return js.Null
}

// ---------------------------------------------------------------------------
// IDBTransaction

type txState uint8

const (
	txActive txState = iota
	txInactive
	txCommitting
	txFinished
)

// idbTxn is an IDBTransaction.
type idbTxn struct {
	Target
	w             *Window
	s             *idbState
	db            *idbDB
	bt            *idb.Txn
	mode          idb.Mode
	durability    string
	scope         []string // sorted store names (versionchange: the db's)
	state         txState
	started       bool
	queue         []*idbRequest // requests not yet executed, in order
	processing    bool          // a processing task is queued
	commitQueued  bool
	errVal        js.Value
	stores        map[string]*idbStore // object store handles by name
	deletedStores []*idbStore
	openReq       *idbRequest // versionchange: the open request
	prevSchema    *idb.Schema // versionchange: restored on abort
	stage         *idbStage   // page budget charge of the staged values (idb_store.go)
	stageLimit    int64       // staged bytes allowed (0: not looked up yet, < 0: exceeded)
}

func (s *idbState) newTxn(db *idbDB, bt *idb.Txn, mode idb.Mode, scope []string, durability string) *idbTxn {
	w := s.w
	sorted := append([]string(nil), scope...)
	sortUTF16(sorted)
	t := &idbTxn{w: w, s: s, db: db, bt: bt, mode: mode, durability: durability, scope: sorted, errVal: js.Null,
		stores: map[string]*idbStore{}}
	t.SetJSObject(w.rt.NewHostObject(w.classes["IDBTransaction"].JS, t))
	t.SetParent(db)
	db.txs[t] = true
	return t
}

func (t *idbTxn) value() js.Value { return t.JSObject().Value() }

// onStart runs when the scheduler started the transaction.
func (t *idbTxn) onStart() {
	if t.state == txFinished {
		return
	}
	t.started = true
	t.pump()
}

// pump schedules the next request, or the commit when none is pending.
func (t *idbTxn) pump() {
	if !t.started || t.state == txFinished {
		return
	}
	if len(t.queue) > 0 {
		if !t.processing {
			t.processing = true
			t.s.task(t.processNext)
		}
		return
	}
	t.maybeCommit()
}

// maybeCommit commits an inactive (or committing) started transaction
// with no pending requests.
func (t *idbTxn) maybeCommit() {
	if !t.started || t.state == txActive || t.state == txFinished || len(t.queue) > 0 || t.processing || t.commitQueued {
		return
	}
	t.commitQueued = true
	t.state = txCommitting // abort() now throws, as in Chrome
	t.s.task(t.commit)
}

// add queues a request.
func (t *idbTxn) add(source js.Value, op func() (js.Value, error)) *idbRequest {
	r := t.s.newRequest("IDBRequest", source, t)
	r.op = op
	t.queue = append(t.queue, r)
	t.pump()
	return r
}

// metaOp applies a metadata change to the connection's schema now (what
// script sees) and queues it to the backend in request order, so earlier
// requests run against the old schema and an index that cannot be built
// aborts the transaction when its turn comes, as in Chrome.
func (t *idbTxn) metaOp(c *Call, view func(sc *idb.Schema) *idb.Error, apply func(bt *idb.Txn) error) {
	sc := t.db.schema.Clone()
	if e := view(sc); e != nil {
		c.Check(toDOMErr(e))
	}
	t.db.schema = sc
	r := &idbRequest{w: t.w, tx: t, internal: true, result: js.Undefined, err: js.Null}
	r.op = func() (js.Value, error) { return js.Undefined, apply(t.bt) }
	t.queue = append(t.queue, r)
	t.pump()
}

// requeue puts a cursor's request back (continue/advance).
func (t *idbTxn) requeue(r *idbRequest, op func() (js.Value, error)) {
	r.done = false
	r.op = op
	t.queue = append(t.queue, r)
	t.pump()
}

func (t *idbTxn) processNext() {
	t.processing = false
	if t.state == txFinished || len(t.queue) == 0 {
		t.pump()
		return
	}
	for len(t.queue) > 0 && t.queue[0].internal {
		r := t.queue[0]
		t.queue[0] = nil // the array outlives the slice head
		t.queue = t.queue[1:]
		if _, err := t.runOp(r); err != nil {
			name, msg := "UnknownError", err.Error()
			if e, ok := err.(*idb.Error); ok {
				name, msg = e.Name, e.Message
			}
			t.abort(name, msg)
			return
		}
	}
	if len(t.queue) == 0 {
		t.pump()
		return
	}
	r := t.queue[0]
	t.queue[0] = nil
	t.queue = t.queue[1:]
	res, err := t.runOp(r)
	if t.state == txFinished {
		return
	}
	r.done = true
	if err != nil {
		r.result, r.err = js.Undefined, idbErrValue(t.w, err)
		t.s.fireRequest(r, false)
	} else {
		r.result, r.err = res, js.Null
		t.s.fireRequest(r, true)
	}
	t.pump()
}

// runOp executes a request's operation; an internal failure becomes an
// UnknownError.
func (t *idbTxn) runOp(r *idbRequest) (res js.Value, err error) {
	defer func() {
		if x := recover(); x != nil {
			if ts, ok := x.(throwSignal); ok {
				res, err = js.Undefined, ts.err
				return
			}
			res, err = js.Undefined, &idb.Error{Name: "UnknownError", Message: "Internal error."}
		}
	}()
	return r.op()
}

// commit implements "commit a transaction".
func (t *idbTxn) commit() {
	t.commitQueued = false
	if t.state == txFinished || t.state == txActive || len(t.queue) > 0 || t.processing {
		return
	}
	if err := t.bt.Commit(t.durability == "strict"); err != nil {
		e, _ := err.(*idb.Error)
		if e == nil {
			e = &idb.Error{Name: "UnknownError", Message: err.Error()}
		}
		t.state = txInactive // let abort run
		t.abort(e.Name, e.Message)
		return
	}
	t.finish()
	w := t.w
	t.s.task(func() {
		if t.mode == idb.VersionChange {
			t.db.upgradeTx = nil
		}
		w.FireEvent(t, "complete", false, false)
		if t.mode == idb.VersionChange {
			t.finishUpgrade(false)
		}
	})
}

func (t *idbTxn) finish() {
	t.state = txFinished
	t.queue = nil
	if t.stage != nil {
		t.stage.release() // the backend transaction dropped its values
	}
	t.s.agent.forgetTxn(t.bt)
	db := t.db
	delete(db.txs, t)
	db.maybeClosed()
}

// finishUpgrade completes the open request of a versionchange
// transaction (after complete or abort).
func (t *idbTxn) finishUpgrade(aborted bool) {
	r := t.openReq
	if r == nil {
		return
	}
	t.openReq = nil
	db := t.db
	db.upgradeTx = nil
	r.tx = nil
	w := t.w
	t.s.task(func() {
		if aborted || db.closePending {
			if !db.closePending {
				db.close()
			}
			r.result, r.err = js.Undefined, w.newDOMException("AbortError", "Version change transaction was aborted in upgradeneeded event handler.")
			w.FireEvent(r, "error", true, true)
		} else {
			r.result = db.value()
			w.FireEvent(r, "success", false, false)
		}
		if r.breq != nil {
			r.breq.Done()
			t.s.agent.forgetReq(r.breq)
		}
	})
}

// abortWith aborts with a DOMException value as the error.
func (t *idbTxn) abortWith(errVal js.Value) {
	name, msg := "AbortError", ""
	if o := errVal.Object(); o != nil {
		if de, ok := domExceptionOf(o.Host()); ok {
			name, msg = de.Name, de.Message
		}
	}
	t.abortErr(errVal, name, msg)
}

// abort implements "abort a transaction" (name "": abort() by script,
// error stays null).
func (t *idbTxn) abort(name, msg string) {
	ev := js.Null
	if name != "" {
		ev = t.w.newDOMException(name, msg)
	}
	t.abortErr(ev, name, msg)
}

func (t *idbTxn) abortErr(errVal js.Value, name, msg string) {
	if t.state == txFinished {
		return
	}
	w := t.w
	if t.bt != nil {
		t.bt.Abort()
	}
	t.errVal = errVal
	pending := t.queue
	t.finish()
	if t.mode == idb.VersionChange {
		t.revertUpgrade()
	}
	t.s.task(func() {
		for _, r := range pending {
			if r.internal {
				continue
			}
			r.done, r.result = true, js.Undefined
			r.err = w.newDOMException("AbortError", "The transaction was aborted, so the request cannot be fulfilled.")
			w.FireEvent(r, "error", true, true)
		}
		if t.mode == idb.VersionChange {
			t.db.upgradeTx = nil
		}
		w.FireEvent(t, "abort", true, false)
		if t.mode == idb.VersionChange {
			t.finishUpgrade(true)
		}
	})
}

// revertUpgrade restores the connection's metadata after an aborted
// upgrade.
func (t *idbTxn) revertUpgrade() {
	db := t.db
	for _, h := range t.stores {
		h.snapshot()
	}
	for _, h := range t.deletedStores {
		h.snapshot()
	}
	if t.prevSchema != nil {
		db.schema = t.prevSchema
		db.version = t.prevSchema.Version
	}
	for name, h := range t.stores {
		if h.created {
			h.deleted = true
			h.dropIndexes()
			delete(t.stores, name)
			continue
		}
		if meta := db.schema.StoreByID(h.meta.ID); meta != nil {
			h.meta = meta
			h.revertIndexes()
		}
	}
	for _, h := range t.deletedStores {
		if meta := db.schema.StoreByID(h.meta.ID); meta != nil {
			h.deleted = false
			h.meta = meta
			h.revertIndexes()
			t.stores[meta.Name] = h
		}
	}
}

func (t *idbTxn) checkActive(c *Call, op, iface string) {
	if t.state != txActive {
		c.DOMError("TransactionInactiveError", "Failed to execute '"+op+"' on '"+iface+"': The transaction is not active.")
	}
}

// storeHandle returns the transaction's IDBObjectStore for name.
func (t *idbTxn) storeHandle(name string) *idbStore {
	if h := t.stores[name]; h != nil {
		return h
	}
	meta := t.db.schema.Store(name)
	if meta == nil {
		return nil
	}
	h := t.s.newStore(t, meta)
	t.stores[name] = h
	return h
}

func (t *idbTxn) scopeNames() []string {
	if t.mode == idb.VersionChange {
		return t.db.storeNames()
	}
	return t.scope
}

func (w *Window) installIDBTransaction() {
	tc := w.DefineClass("IDBTransaction", "EventTarget", nil, 0)
	th := func(c *Call) *idbTxn { return HostAs[*idbTxn](c) }
	tc.Getter("objectStoreNames", func(c *Call) js.Value { return w.newStringList(th(c).scopeNames()) })
	tc.Getter("mode", func(c *Call) js.Value {
		switch th(c).mode {
		case idb.ReadWrite:
			return Str("readwrite")
		case idb.VersionChange:
			return Str("versionchange")
		}
		return Str("readonly")
	})
	tc.Getter("durability", func(c *Call) js.Value { return Str(th(c).durability) })
	tc.Getter("db", func(c *Call) js.Value { return th(c).db.value() })
	tc.Getter("error", func(c *Call) js.Value { return th(c).errVal })
	tc.Method("objectStore", 1, func(c *Call) js.Value {
		c.Need(1)
		t := th(c)
		name := c.W.idbName(c.Arg(0))
		if t.state == txFinished {
			c.DOMError("InvalidStateError", "Failed to execute 'objectStore' on 'IDBTransaction': The transaction has finished.")
		}
		in := false
		for _, n := range t.scopeNames() {
			if n == name {
				in = true
				break
			}
		}
		h := t.storeHandle(name)
		if !in || h == nil {
			c.DOMError("NotFoundError", "Failed to execute 'objectStore' on 'IDBTransaction': The specified object store was not found.")
		}
		return h.value()
	})
	tc.Method("commit", 0, func(c *Call) js.Value {
		t := th(c)
		if t.state != txActive {
			c.DOMError("InvalidStateError", "Failed to execute 'commit' on 'IDBTransaction': The transaction is not active.")
		}
		t.state = txCommitting
		t.pump()
		return js.Undefined
	})
	tc.Method("abort", 0, func(c *Call) js.Value {
		t := th(c)
		if t.state == txFinished || t.state == txCommitting {
			c.DOMError("InvalidStateError", "Failed to execute 'abort' on 'IDBTransaction': The transaction has finished.")
		}
		t.abort("", "")
		return js.Undefined
	})
	tc.Handlers("abort", "complete", "error")
	w.setToStringTag(tc.Proto(), "IDBTransaction")
}

// ---------------------------------------------------------------------------
// navigator.storage (StorageManager)

func (w *Window) installStorageManager(navClass *Class) {
	if navClass == nil {
		return
	}
	secure := w.isSecureContextForStorage()
	if !secure {
		return // [SecureContext]
	}
	s := w.idbState()
	sm := w.DefineClass("StorageManager", "", nil, 0)
	bucket := func(c *Call, op string) StorageBucket {
		b := w.storageBucket()
		if b == nil {
			c.TypeError("Failed to execute '%s' on 'StorageManager': access to storage is denied in this context.", op)
		}
		return b
	}
	sm.Method("estimate", 0, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value {
			b := bucket(c, "estimate")
			p, resolve, _ := w.NewPromise()
			usage, quota := b.Estimate()
			var caches int64
			if cb, ok := b.(interface{ CacheUsage() int64 }); ok {
				caches = min(max(cb.CacheUsage(), 0), usage)
			}
			s.task(func() {
				o := w.PlainObject("quota", float64(quota), "usage", float64(usage))
				details := w.PlainObject()
				if idbUsage := usage - caches; idbUsage > 0 {
					details.DefineDataProperty("indexedDB", js.Number(float64(idbUsage)), true, true, true)
				}
				if caches > 0 {
					details.DefineDataProperty("caches", js.Number(float64(caches)), true, true, true)
				}
				o.DefineDataProperty("usageDetails", details.Value(), true, true, true)
				resolve(o.Value())
			})
			return p.Value()
		})
	})
	sm.Method("persisted", 0, func(c *Call) js.Value {
		return w.promiseCall(func() js.Value {
			b := bucket(c, "persisted")
			p, resolve, _ := w.NewPromise()
			v := b.Persisted()
			s.task(func() { resolve(Bool(v)) })
			return p.Value()
		})
	})
	if w.wk == nil {
		sm.Method("persist", 0, func(c *Call) js.Value {
			return w.promiseCall(func() js.Value {
				b := bucket(c, "persist")
				p, resolve, _ := w.NewPromise()
				v := b.Persist()
				s.task(func() { resolve(Bool(v)) })
				return p.Value()
			})
		})
	}
	w.setToStringTag(sm.Proto(), "StorageManager")
	s.storageObj = w.rt.NewHostObject(sm.JS, s)
	navClass.Getter("storage", func(c *Call) js.Value { return s.storageObj.Value() })
}

func (w *Window) isSecureContextForStorage() bool {
	if w.wk != nil {
		return w.wk.secure
	}
	v, err := w.global.Get(w.rt, "isSecureContext")
	return err == nil && v.BoolValue()
}

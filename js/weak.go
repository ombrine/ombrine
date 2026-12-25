package js

import (
	"runtime"
	"sync"
	"sync/atomic"
	"weak"
)

// Weak references: WeakRef, FinalizationRegistry, WeakMap and WeakSet.
//
// Targets are held through Go weak pointers, so the Go collector decides
// when they die. Nothing the Go runtime runs on its own goroutines touches
// a Runtime: a FinalizationRegistry target's death only queues a small
// record on the Runtime's weak queue (guarded by a mutex); the cleanup
// callbacks run as jobs on the Runtime's goroutine the next time the
// embedder calls RunJobs.
//
// The records handed to runtime.AddCleanup never reference the Runtime or
// anything script can reach (a reference from there to the target would
// keep the target, and the whole Runtime, alive forever).
//
// WeakMap and WeakSet are ephemeron tables: an entry is stored on its key
// object (Object.eph, keyed by a weak pointer to the table), so a value is
// only reachable while its key is, even when the value references the key.
// Entries with symbol keys are held by the table with weak keys and strong
// values.

type weakRef struct {
	o weak.Pointer[Object]
	s weak.Pointer[Symbol]
}

func makeWeakRef(v Value) *weakRef {
	if v.kind == KindSymbol {
		return &weakRef{s: weak.Make(v.sym())}
	}
	return &weakRef{o: weak.Make(v.obj())}
}

// value returns the target, or undefined if it was collected.
func (w *weakRef) value() Value {
	if p := w.o.Value(); p != nil {
		return p.Value()
	}
	if s := w.s.Value(); s != nil {
		return symVal(s)
	}
	return Undefined
}

// weakQueue receives work from GC cleanups. It must not reference the
// Runtime strongly (see above).
type weakQueue struct {
	mu     sync.Mutex
	items  []weakItem
	n      atomic.Int32
	notify weak.Pointer[weakNotify]
}

type weakItem interface{ process(rt *Runtime) }

type weakNotify struct{ f func() }

func (q *weakQueue) push(it weakItem) {
	q.mu.Lock()
	q.items = append(q.items, it)
	q.n.Add(1)
	nb := q.notify.Value()
	q.mu.Unlock()
	if nb != nil && nb.f != nil {
		nb.f()
	}
}

// SetWeakNotify registers f, called (from an arbitrary goroutine) when the
// garbage collector has queued FinalizationRegistry cleanup work for this
// Runtime. The embedder should then arrange for RunJobs to be called on
// the Runtime's goroutine, which runs the cleanup callbacks. f must not
// block or call into the Runtime.
func (rt *Runtime) SetWeakNotify(f func()) {
	rt.weakNotify = &weakNotify{f: f}
	rt.weakQ.mu.Lock()
	rt.weakQ.notify = weak.Make(rt.weakNotify)
	rt.weakQ.mu.Unlock()
}

// drainWeak processes the work queued by GC cleanups (on the Runtime's
// goroutine).
func (rt *Runtime) drainWeak() {
	q := rt.weakQ
	if q.n.Load() == 0 {
		return
	}
	q.mu.Lock()
	items := q.items
	q.items = nil
	q.n.Store(0)
	q.mu.Unlock()
	for _, it := range items {
		it.process(rt)
	}
}

// addToKeptObjects implements AddToKeptObjects with deduplication and memory
// accounting so repeated WeakRef.deref() in one job cannot grow rt.kept unboundedly.
func (rt *Runtime) addToKeptObjects(v Value) {
	if v.ref == nil {
		return
	}
	if rt.keptSet == nil {
		rt.keptSet = make(map[any]struct{}, 8)
	}
	if _, ok := rt.keptSet[v.ref]; ok {
		return
	}
	rt.keptSet[v.ref] = struct{}{}
	rt.kept = append(rt.kept, v)
	rt.alloc(int(sizeValue) + 16)
}

// clearKeptObjects implements ClearKeptObjects (end of a job).
func (rt *Runtime) clearKeptObjects() {
	for i := range rt.kept {
		rt.kept[i] = Undefined
	}
	if cap(rt.kept) > 1024 {
		rt.kept = nil
		rt.keptSet = nil
	} else {
		rt.kept = rt.kept[:0]
		clear(rt.keptSet)
	}
}

// ---- FinalizationRegistry ----

type finRegistry struct {
	cleanup *Object
	cells   map[uint64]*finEntry
	nextID  uint64
}

type finEntry struct {
	held    Value
	token   *weakRef // nil: no unregister token
	handle  runtime.Cleanup
	pending bool // target collected, callback queued
}

// finCell is the AddCleanup argument: it references nothing script can
// reach.
type finCell struct {
	q   *weakQueue
	reg weak.Pointer[finRegistry]
	id  uint64
}

func finCleanup(c *finCell) { c.q.push(c) }

func (c *finCell) process(rt *Runtime) {
	reg := c.reg.Value()
	if reg == nil {
		return
	}
	e := reg.cells[c.id]
	if e == nil {
		return
	}
	delete(reg.cells, c.id)
	held := e.held
	cb := reg.cleanup
	rt.enqueue(func() error {
		_, err := rt.call(cb, Undefined, []Value{held})
		return err
	})
}

func (rt *Runtime) finRegister(reg *finRegistry, self *Object, target, held, token Value) {
	reg.nextID++
	id := reg.nextID
	e := &finEntry{held: held}
	if token.kind != KindUndefined {
		e.token = makeWeakRef(token)
	}
	cell := &finCell{q: rt.weakQ, reg: weak.Make(reg), id: id}
	if target.kind == KindSymbol {
		e.handle = runtime.AddCleanup(target.sym(), finCleanup, cell)
	} else {
		e.handle = runtime.AddCleanup(target.obj(), finCleanup, cell)
	}
	reg.cells[id] = e
	rt.alloc(160)
}

func (rt *Runtime) finUnregister(reg *finRegistry, token Value) (bool, error) {
	removed := false
	i := int64(0)
	for id, e := range reg.cells {
		if err := rt.tick(i); err != nil {
			return false, err
		}
		i++
		if e.token != nil && sameValue(e.token.value(), token) {
			e.handle.Stop()
			delete(reg.cells, id)
			removed = true
		}
	}
	return removed, nil
}

// ---- WeakMap / WeakSet ----

type weakMap struct {
	self       weak.Pointer[weakMap]
	keys       *wmKeys
	syms       map[weak.Pointer[Symbol]]Value
	symSweepAt int
}

// wmKeys records the object keys of a table, so that its entries can be
// removed from them once the table itself is collected. It is the
// AddCleanup argument of the table: no references into the Runtime.
type wmKeys struct {
	q       *weakQueue
	id      weak.Pointer[weakMap]
	keys    map[weak.Pointer[Object]]struct{}
	sweepAt int
}

func wmCleanup(k *wmKeys) { k.q.push(k) }

// process removes a collected table's entries from its live keys.
func (k *wmKeys) process(rt *Runtime) {
	for kp := range k.keys {
		if o := kp.Value(); o != nil && o.x != nil && o.x.eph != nil {
			delete(o.x.eph, k.id)
			if len(o.x.eph) == 0 {
				o.x.eph = nil
			}
		}
	}
	k.keys = nil
}

func (rt *Runtime) newWeakMap() *weakMap {
	w := &weakMap{}
	w.self = weak.Make(w)
	w.keys = &wmKeys{q: rt.weakQ, id: w.self, keys: map[weak.Pointer[Object]]struct{}{}, sweepAt: 1024}
	runtime.AddCleanup(w, wmCleanup, w.keys)
	return w
}

func (w *weakMap) get(k Value) (Value, bool) {
	if k.kind == KindSymbol {
		v, ok := w.syms[weak.Make(k.sym())]
		return v, ok
	}
	o := k.obj()
	if o.x == nil || o.x.eph == nil {
		return Undefined, false
	}
	v, ok := o.x.eph[w.self]
	return v, ok
}

func (rt *Runtime) wmSet(w *weakMap, k, v Value) {
	if k.kind == KindSymbol {
		if w.syms == nil {
			w.syms = map[weak.Pointer[Symbol]]Value{}
			w.symSweepAt = 1024
		}
		sp := weak.Make(k.sym())
		if _, ok := w.syms[sp]; !ok {
			rt.alloc(96)
			if len(w.syms) >= w.symSweepAt {
				for p := range w.syms {
					if p.Value() == nil {
						delete(w.syms, p)
					}
				}
				w.symSweepAt = 2*len(w.syms) + 1024
			}
		}
		w.syms[sp] = v
		return
	}
	o := k.obj()
	if o.ext().eph == nil {
		o.x.eph = map[weak.Pointer[weakMap]]Value{}
	}
	if _, ok := o.x.eph[w.self]; !ok {
		rt.alloc(128)
		ks := w.keys
		ks.keys[weak.Make(o)] = struct{}{}
		if len(ks.keys) >= ks.sweepAt {
			for p := range ks.keys {
				if p.Value() == nil {
					delete(ks.keys, p)
				}
			}
			ks.sweepAt = 2*len(ks.keys) + 1024
		}
	}
	o.x.eph[w.self] = v
}

func (w *weakMap) delete(k Value) bool {
	if k.kind == KindSymbol {
		sp := weak.Make(k.sym())
		_, ok := w.syms[sp]
		delete(w.syms, sp)
		return ok
	}
	o := k.obj()
	if o.x == nil || o.x.eph == nil {
		return false
	}
	if _, ok := o.x.eph[w.self]; !ok {
		return false
	}
	delete(o.x.eph, w.self)
	if len(o.x.eph) == 0 {
		o.x.eph = nil
	}
	delete(w.keys.keys, weak.Make(o))
	return true
}

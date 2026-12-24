package webapi

// IndexedDB object stores, indexes, cursors and key ranges.

import (
	"math"
	"runtime"
	"sync/atomic"

	"browser/dom"
	"browser/js"
	"browser/profile/idb"
)

// ---------------------------------------------------------------------------
// IDBKeyRange

func (w *Window) installIDBKeyRange() {
	kc := w.DefineClass("IDBKeyRange", "", nil, 0)
	kh := func(c *Call) *idb.KeyRange { return HostAs[*idb.KeyRange](c) }
	bound := func(k *idb.Key) js.Value {
		if k == nil {
			return js.Undefined
		}
		return w.keyValue(*k)
	}
	kc.Getter("lower", func(c *Call) js.Value { return bound(kh(c).Lower) })
	kc.Getter("upper", func(c *Call) js.Value { return bound(kh(c).Upper) })
	kc.Getter("lowerOpen", func(c *Call) js.Value { return Bool(kh(c).LowerOpen) })
	kc.Getter("upperOpen", func(c *Call) js.Value { return Bool(kh(c).UpperOpen) })
	kc.Method("includes", 1, func(c *Call) js.Value {
		c.Need(1)
		r := kh(c)
		k := c.key(0, "includes", "IDBKeyRange", "")
		return Bool(r.Contains(k))
	})
	mk := func(r *idb.KeyRange) js.Value { return w.rt.NewHostObject(kc.JS, r).Value() }
	kc.Static("only", 1, func(c *Call) js.Value {
		c.Need(1)
		k := c.key(0, "only", "IDBKeyRange", "")
		return mk(idb.OnlyRange(k))
	})
	kc.Static("lowerBound", 1, func(c *Call) js.Value {
		c.Need(1)
		k := c.key(0, "lowerBound", "IDBKeyRange", "")
		return mk(&idb.KeyRange{Lower: &k, LowerOpen: c.Bool(1), UpperOpen: true})
	})
	kc.Static("upperBound", 1, func(c *Call) js.Value {
		c.Need(1)
		k := c.key(0, "upperBound", "IDBKeyRange", "")
		return mk(&idb.KeyRange{Upper: &k, UpperOpen: c.Bool(1), LowerOpen: true})
	})
	kc.Static("bound", 2, func(c *Call) js.Value {
		c.Need(2)
		lo := c.key(0, "bound", "IDBKeyRange", "")
		hi := c.key(1, "bound", "IDBKeyRange", "")
		lopen, hopen := c.Bool(2), c.Bool(3)
		switch cmp := idb.Compare(lo, hi); {
		case cmp > 0:
			c.DOMError("DataError", "Failed to execute 'bound' on 'IDBKeyRange': The lower key is greater than the upper key.")
		case cmp == 0 && (lopen || hopen):
			c.DOMError("DataError", "Failed to execute 'bound' on 'IDBKeyRange': The lower key and upper key are equal and one of the bounds is open.")
		}
		return mk(&idb.KeyRange{Lower: &lo, Upper: &hi, LowerOpen: lopen, UpperOpen: hopen})
	})
	w.setToStringTag(kc.Proto(), "IDBKeyRange")
}

// keyRange implements "convert a value to a key range" (nil: unbounded).
func (c *Call) keyRange(v js.Value, nullDisallowed bool, op, iface string) *idb.KeyRange {
	if o := v.Object(); o != nil {
		if r, ok := o.Host().(*idb.KeyRange); ok && c.W.isClass(o, "IDBKeyRange") {
			return r
		}
	}
	if v.IsNullish() {
		if nullDisallowed {
			c.DOMError("DataError", "Failed to execute '"+op+"' on '"+iface+"': No key or key range specified.")
		}
		return nil
	}
	k, err := c.W.toKey(v)
	if err == errInvalidKey {
		c.DOMError("DataError", "Failed to execute '"+op+"' on '"+iface+"': The parameter is not a valid key.")
	}
	c.Check(err)
	return idb.OnlyRange(k)
}

// direction converts a cursor direction argument.
func (c *Call) direction(i int, op, iface string) idb.Direction {
	if !c.Has(i) {
		return idb.Next
	}
	return c.directionOf(c.Arg(i), op, iface)
}

func (c *Call) directionOf(v js.Value, op, iface string) idb.Direction {
	switch d := c.W.toStr(v); d {
	case "next":
		return idb.Next
	case "nextunique":
		return idb.NextUnique
	case "prev":
		return idb.Prev
	case "prevunique":
		return idb.PrevUnique
	default:
		c.TypeError("Failed to execute '%s' on '%s': The provided value '%s' is not a valid enum value of type IDBCursorDirection.", op, iface, d)
	}
	return idb.Next
}

func directionName(d idb.Direction) string {
	switch d {
	case idb.NextUnique:
		return "nextunique"
	case idb.Prev:
		return "prev"
	case idb.PrevUnique:
		return "prevunique"
	}
	return "next"
}

// count converts the optional count argument of getAll/getAllKeys.
func (c *Call) count(i int, op, iface string) int {
	if !c.Has(i) {
		return 0
	}
	return int(c.enforceRangeUL(c.Arg(i), op, iface))
}

// ---------------------------------------------------------------------------
// Value helpers

// deserializeStored turns a stored value into a JS value.
func (w *Window) deserializeStored(b []byte) (js.Value, error) {
	s, err := decodeSval(b)
	if err != nil {
		return js.Undefined, &idb.Error{Name: "UnknownError", Message: "Failed to read a stored value."}
	}
	return w.deserialize(s), nil
}

// cloneForStore implements the clone step of the store operations: the
// transaction is inactive while the value is serialized (getters may not
// make requests).
func (c *Call) cloneForStore(t *idbTxn, v js.Value) *sval {
	prev := t.state
	t.state = txInactive
	s, err := c.W.serializeForStorage(v)
	if t.state == txInactive {
		t.state = prev
	}
	c.Check(err)
	return s
}

// encodeStored encodes a value to store in t (op of iface: error
// messages) and stages its bytes in t.
func (c *Call) encodeStored(t *idbTxn, op, iface string, s *sval) []byte {
	t.stageCheck(c, op, iface, 0)
	b, err := encodeSval(s)
	if err != nil {
		c.DOMError("DataCloneError", "Failed to execute on 'IDBObjectStore': The value could not be cloned for storage.")
	}
	t.stageCheck(c, op, iface, int64(cap(b)))
	return b
}

// Staged values: a value written by put/add/update is held in Go memory
// (the request, then the backend transaction) until the transaction
// ends, and the quota is only checked at commit. The staged bytes are
// charged to the page budget until then, and a transaction that stages
// more than the bucket's whole quota (it cannot commit, overwrites
// aside) fails the write with QuotaExceededError instead of growing.

// idbStageQuery is the staged size from which a transaction looks up the
// bucket quota.
const idbStageQuery = 8 << 20

// idbStage is the page budget charge of a transaction's staged values.
type idbStage struct {
	nb *netBudget
	n  atomic.Int64
}

func (s *idbStage) release() {
	if n := s.n.Swap(0); n > 0 {
		s.nb.uncharge(n)
	}
}

// stageCheck stages n more bytes in t (n = 0: only checks that t is not
// already over its limit), throwing QuotaExceededError when they do not
// fit.
func (t *idbTxn) stageCheck(c *Call, op, iface string, n int64) {
	fail := func() {
		c.DOMError("QuotaExceededError", "Failed to execute '"+op+"' on '"+iface+"': The values written by the transaction exceed the storage quota.")
	}
	if t.stageLimit < 0 {
		fail()
	}
	if n <= 0 {
		return
	}
	if t.stage == nil {
		t.stage = &idbStage{nb: t.w.netBudget()}
		runtime.AddCleanup(t, (*idbStage).release, t.stage)
	}
	staged := t.stage.n.Load() + n
	if staged > idbStageQuery && t.stageLimit == 0 {
		t.stageLimit = math.MaxInt64
		if b := t.w.storageBucket(); b != nil {
			if _, quota := b.Estimate(); quota > 0 {
				t.stageLimit = quota
			}
		}
	}
	if t.stageLimit > 0 && staged > t.stageLimit || !t.stage.nb.chargeSync(n) {
		t.stageLimit = -1 // every later write fails too
		fail()
	}
	t.stage.n.Add(n)
}

// ---------------------------------------------------------------------------
// IDBObjectStore

type idbStore struct {
	w         *Window
	s         *idbState
	tx        *idbTxn
	id        int64
	meta      *idb.StoreMeta
	deleted   bool
	created   bool
	indexes   map[string]*idbIndex
	deletedIx []*idbIndex
	kpVal     js.Value // cached keyPath value
	obj       *js.Object
}

func (s *idbState) newStore(t *idbTxn, meta *idb.StoreMeta) *idbStore {
	w := s.w
	h := &idbStore{w: w, s: s, tx: t, id: meta.ID, meta: meta, indexes: map[string]*idbIndex{}, kpVal: js.Undefined}
	h.obj = w.rt.NewHostObject(w.classes["IDBObjectStore"].JS, h)
	return h
}

func (h *idbStore) value() js.Value { return h.obj.Value() }

// m returns the store's current metadata.
func (h *idbStore) m() *idb.StoreMeta {
	if st := h.tx.db.schema.StoreByID(h.id); st != nil {
		h.meta = st
	}
	return h.meta
}

// snapshot refreshes the cached metadata of the handle and its indexes
// (before an aborted upgrade reverts the schema: handles of created
// stores and indexes keep their last names).
func (h *idbStore) snapshot() {
	h.m()
	for _, ix := range h.indexes {
		ix.m()
	}
	for _, ix := range h.deletedIx {
		ix.m()
	}
}

// dropIndexes empties the handle's index set (store deleted, or created
// by an aborted upgrade).
func (h *idbStore) dropIndexes() {
	m := *h.meta
	m.Indexes = nil
	h.meta = &m
	for name, ix := range h.indexes {
		ix.deleted = true
		delete(h.indexes, name)
		h.deletedIx = append(h.deletedIx, ix)
	}
}

func (h *idbStore) revertIndexes() {
	for name, ix := range h.indexes {
		if ix.created {
			ix.deleted = true
			delete(h.indexes, name)
		}
	}
	kept := h.deletedIx[:0]
	for _, ix := range h.deletedIx {
		if m := h.meta.IndexByID(ix.id); m != nil {
			ix.deleted = false
			ix.meta = m
			h.indexes[m.Name] = ix
		} else {
			kept = append(kept, ix)
		}
	}
	clear(h.deletedIx[len(kept):])
	h.deletedIx = kept
}

func (h *idbStore) src() idb.Source { return idb.Source{Store: h.id} }

func (h *idbStore) checkDeleted(c *Call, op string) {
	if h.deleted || h.tx.db.schema.StoreByID(h.id) == nil && h.tx.state != txFinished {
		c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'IDBObjectStore': The object store has been deleted.")
	}
}

func (h *idbStore) checkRead(c *Call, op string) {
	h.checkDeleted(c, op)
	h.tx.checkActive(c, op, "IDBObjectStore")
}

func (h *idbStore) checkWrite(c *Call, op string) {
	h.checkRead(c, op)
	if h.tx.mode == idb.ReadOnly {
		c.DOMError("ReadOnlyError", "Failed to execute '"+op+"' on 'IDBObjectStore': The transaction is read-only.")
	}
}

func (w *Window) installIDBStore() {
	sc := w.DefineClass("IDBObjectStore", "", nil, 0)
	sh := func(c *Call) *idbStore { return HostAs[*idbStore](c) }
	sc.Prop("name", func(c *Call) js.Value { return Str(sh(c).m().Name) }, func(c *Call, v js.Value) {
		h := sh(c)
		name := w.idbName(v)
		t := h.tx
		if t.mode != idb.VersionChange {
			c.DOMError("InvalidStateError", "Failed to set the 'name' property on 'IDBObjectStore': The database is not running a version change transaction.")
		}
		h.checkDeleted(c, "name")
		if t.state != txActive {
			c.DOMError("TransactionInactiveError", "Failed to set the 'name' property on 'IDBObjectStore': The transaction is not active.")
		}
		old := h.m().Name
		if old == name {
			return
		}
		if t.db.schema.Store(name) != nil {
			c.DOMError("ConstraintError", "Failed to set the 'name' property on 'IDBObjectStore': An object store with the specified name already exists.")
		}
		id := h.id
		t.metaOp(c, func(sc *idb.Schema) *idb.Error { return sc.RenameStore(id, name) },
			func(bt *idb.Txn) error { return bt.RenameStore(id, name) })
		h.m()
		delete(t.stores, old)
		t.stores[name] = h
	})
	sc.Getter("keyPath", func(c *Call) js.Value {
		h := sh(c)
		if h.kpVal.IsUndefined() {
			h.kpVal = w.keyPathValue(h.m().KeyPath)
		}
		return h.kpVal
	})
	sc.Getter("indexNames", func(c *Call) js.Value {
		h := sh(c)
		var names []string
		for _, ix := range h.m().Indexes {
			names = append(names, ix.Name)
		}
		return w.newStringList(names)
	})
	sc.Getter("transaction", func(c *Call) js.Value { return sh(c).tx.value() })
	sc.Getter("autoIncrement", func(c *Call) js.Value { return Bool(sh(c).m().AutoIncrement) })

	put := func(name string, noOverwrite bool) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			h := sh(c)
			h.checkWrite(c, name)
			meta := h.m()
			t := h.tx
			hasKey := c.Has(1)
			if !meta.KeyPath.IsNone() && hasKey {
				c.DOMError("DataError", "Failed to execute '"+name+"' on 'IDBObjectStore': The object store uses in-line keys and the key parameter was provided.")
			}
			if meta.KeyPath.IsNone() && !meta.AutoIncrement && !hasKey {
				c.DOMError("DataError", "Failed to execute '"+name+"' on 'IDBObjectStore': The object store uses out-of-line keys and has no key generator and the key parameter was not provided.")
			}
			var key *idb.Key
			if hasKey {
				k := c.key(1, name, "IDBObjectStore", "")
				key = &k
			}
			sv := c.cloneForStore(t, c.Arg(0))
			if !meta.KeyPath.IsNone() {
				k, ok, valid := extractKey(sv, meta.KeyPath, false)
				switch {
				case ok && !valid:
					c.DOMError("DataError", "Failed to execute '"+name+"' on 'IDBObjectStore': Evaluating the object store's key path yielded a value that is not a valid key.")
				case !ok && !meta.AutoIncrement:
					c.DOMError("DataError", "Failed to execute '"+name+"' on 'IDBObjectStore': Evaluating the object store's key path did not yield a value.")
				case !ok:
					if !canInjectKey(sv, meta.KeyPath.Paths[0]) {
						c.DOMError("DataError", "Failed to execute '"+name+"' on 'IDBObjectStore': A generated key could not be inserted into the value.")
					}
				default:
					key = &k
				}
			}
			data := c.encodeStored(t, name, "IDBObjectStore", sv)
			id := h.id
			return t.add(h.value(), func() (js.Value, error) {
				k, err := t.bt.Put(id, data, key, noOverwrite)
				if err != nil {
					return js.Undefined, err
				}
				return w.keyValue(k), nil
			}).value()
		}
	}
	sc.Method("put", 1, put("put", false))
	sc.Method("add", 1, put("add", true))
	sc.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		h := sh(c)
		h.checkWrite(c, "delete")
		r := c.keyRange(c.Arg(0), true, "delete", "IDBObjectStore")
		t, id := h.tx, h.id
		return t.add(h.value(), func() (js.Value, error) { return js.Undefined, t.bt.Delete(id, r) }).value()
	})
	sc.Method("clear", 0, func(c *Call) js.Value {
		h := sh(c)
		h.checkWrite(c, "clear")
		t, id := h.tx, h.id
		return t.add(h.value(), func() (js.Value, error) { return js.Undefined, t.bt.Clear(id) }).value()
	})
	w.installReadOps(sc, "IDBObjectStore", func(c *Call, op string) (*idbTxn, idb.Source, js.Value) {
		h := sh(c)
		h.checkRead(c, op)
		return h.tx, h.src(), h.value()
	})
	sc.Method("index", 1, func(c *Call) js.Value {
		c.Need(1)
		h := sh(c)
		name := c.W.idbName(c.Arg(0))
		if h.tx.state == txFinished {
			c.DOMError("InvalidStateError", "Failed to execute 'index' on 'IDBObjectStore': The transaction has finished.")
		}
		h.checkDeleted(c, "index")
		if ix := h.indexes[name]; ix != nil && !ix.deleted {
			return ix.value()
		}
		meta := h.m().Index(name)
		if meta == nil {
			c.DOMError("NotFoundError", "Failed to execute 'index' on 'IDBObjectStore': The specified index was not found.")
		}
		ix := h.s.newIndex(h, meta)
		h.indexes[name] = ix
		return ix.value()
	})
	sc.Method("createIndex", 2, func(c *Call) js.Value {
		c.Need(2)
		h := sh(c)
		name := c.W.idbName(c.Arg(0))
		kp := c.keyPath(c.Arg(1))
		unique, multi := false, false
		if o := c.optDict(2, "IDBIndexParameters"); o != nil {
			multi = c.RT.ToBoolean(c.Get(o, "multiEntry"))
			unique = c.RT.ToBoolean(c.Get(o, "unique"))
		}
		t := h.tx
		if t.mode != idb.VersionChange {
			c.DOMError("InvalidStateError", "Failed to execute 'createIndex' on 'IDBObjectStore': The database is not running a version change transaction.")
		}
		h.checkDeleted(c, "createIndex")
		t.checkActive(c, "createIndex", "IDBObjectStore")
		if h.m().Index(name) != nil {
			c.DOMError("ConstraintError", "Failed to execute 'createIndex' on 'IDBObjectStore': An index with the specified name already exists.")
		}
		if !kp.Valid() {
			c.DOMError("SyntaxError", "Failed to execute 'createIndex' on 'IDBObjectStore': The keyPath argument contains an invalid key path.")
		}
		if multi && kp.IsArray() {
			c.DOMError("InvalidAccessError", "Failed to execute 'createIndex' on 'IDBObjectStore': The keyPath argument was an array and the multiEntry option is true.")
		}
		var meta *idb.IndexMeta
		id := h.id
		t.metaOp(c, func(sc *idb.Schema) *idb.Error {
			_, m, e := sc.AddIndex(id, name, kp, unique, multi)
			meta = m
			return e
		}, func(bt *idb.Txn) error {
			_, err := bt.CreateIndex(id, name, kp, unique, multi)
			return err
		})
		h.m()
		ix := h.s.newIndex(h, meta)
		ix.created = true
		h.indexes[name] = ix
		return ix.value()
	})
	sc.Method("deleteIndex", 1, func(c *Call) js.Value {
		c.Need(1)
		h := sh(c)
		name := c.W.idbName(c.Arg(0))
		t := h.tx
		if t.mode != idb.VersionChange {
			c.DOMError("InvalidStateError", "Failed to execute 'deleteIndex' on 'IDBObjectStore': The database is not running a version change transaction.")
		}
		h.checkDeleted(c, "deleteIndex")
		t.checkActive(c, "deleteIndex", "IDBObjectStore")
		meta := h.m().Index(name)
		if meta == nil {
			c.DOMError("NotFoundError", "Failed to execute 'deleteIndex' on 'IDBObjectStore': The specified index was not found.")
		}
		id, ixID := h.id, meta.ID
		t.metaOp(c, func(sc *idb.Schema) *idb.Error {
			_, e := sc.RemoveIndex(id, ixID)
			return e
		}, func(bt *idb.Txn) error { return bt.DeleteIndex(id, ixID) })
		h.m()
		if ix := h.indexes[name]; ix != nil {
			ix.deleted = true
			delete(h.indexes, name)
			h.deletedIx = append(h.deletedIx, ix)
		}
		return js.Undefined
	})
	w.setToStringTag(sc.Proto(), "IDBObjectStore")
}

// installReadOps adds get/getKey/getAll/getAllKeys/count/openCursor/
// openKeyCursor to IDBObjectStore or IDBIndex. prep checks the handle and
// returns its transaction, source and JS object.
func (w *Window) installReadOps(cl *Class, iface string, prep func(c *Call, op string) (*idbTxn, idb.Source, js.Value)) {
	get := func(op string, keyOnly bool) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			t, src, self := prep(c, op)
			r := c.keyRange(c.Arg(0), true, op, iface)
			return t.add(self, func() (js.Value, error) {
				rec, ok, err := t.bt.Get(src, r, keyOnly)
				if err != nil || !ok {
					return js.Undefined, err
				}
				if keyOnly {
					return w.keyValue(rec.PrimaryKey), nil
				}
				return w.deserializeStored(rec.Value)
			}).value()
		}
	}
	cl.Method("get", 1, get("get", false))
	cl.Method("getKey", 1, get("getKey", true))
	// kind: 0 values, 1 keys, 2 records
	getAll := func(op string, kind int) Fn {
		return func(c *Call) js.Value {
			t, src, self := prep(c, op)
			r, count, dir := c.getAllArgs(op, iface, kind == 2)
			keyOnly := kind == 1
			return t.add(self, func() (js.Value, error) {
				recs, err := t.bt.GetAll(src, r, count, dir, keyOnly)
				if err != nil {
					return js.Undefined, err
				}
				vals := make([]js.Value, 0, len(recs))
				for _, rec := range recs {
					if keyOnly {
						vals = append(vals, w.keyValue(rec.PrimaryKey))
						continue
					}
					v, err := w.deserializeStored(rec.Value)
					if err != nil {
						return js.Undefined, err
					}
					if kind == 2 {
						ir := &idbRecord{key: w.keyValue(rec.Key), primaryKey: w.keyValue(rec.PrimaryKey), value: v}
						v = w.rt.NewHostObject(w.classes["IDBRecord"].JS, ir).Value()
					}
					vals = append(vals, v)
				}
				return w.NewArray(vals...), nil
			}).value()
		}
	}
	cl.Method("getAll", 0, getAll("getAll", 0))
	cl.Method("getAllKeys", 0, getAll("getAllKeys", 1))
	cl.Method("getAllRecords", 0, getAll("getAllRecords", 2))
	cl.Method("count", 0, func(c *Call) js.Value {
		t, src, self := prep(c, "count")
		r := c.keyRange(c.Arg(0), false, "count", iface)
		return t.add(self, func() (js.Value, error) {
			n, err := t.bt.Count(src, r)
			return Int(n), err
		}).value()
	})
	open := func(op string, keyOnly bool) Fn {
		return func(c *Call) js.Value {
			t, src, self := prep(c, op)
			r := c.keyRange(c.Arg(0), false, op, iface)
			dir := c.direction(1, op, iface)
			cur := t.s.newCursor(t, self, src, dir, r, keyOnly)
			req := t.add(self, cur.iterOp(1, nil, nil))
			cur.req = req
			return req.value()
		}
	}
	cl.Method("openCursor", 0, open("openCursor", false))
	cl.Method("openKeyCursor", 0, open("openKeyCursor", true))
}

// ---------------------------------------------------------------------------
// IDBIndex

type idbIndex struct {
	w       *Window
	store   *idbStore
	id      int64
	meta    *idb.IndexMeta
	deleted bool
	created bool
	kpVal   js.Value
	obj     *js.Object
}

func (s *idbState) newIndex(h *idbStore, meta *idb.IndexMeta) *idbIndex {
	w := s.w
	ix := &idbIndex{w: w, store: h, id: meta.ID, meta: meta, kpVal: js.Undefined}
	ix.obj = w.rt.NewHostObject(w.classes["IDBIndex"].JS, ix)
	return ix
}

func (ix *idbIndex) value() js.Value { return ix.obj.Value() }

func (ix *idbIndex) m() *idb.IndexMeta {
	if st := ix.store.tx.db.schema.StoreByID(ix.store.id); st != nil {
		if m := st.IndexByID(ix.id); m != nil {
			ix.meta = m
		}
	}
	return ix.meta
}

func (ix *idbIndex) isDeleted() bool {
	if ix.deleted || ix.store.deleted {
		return true
	}
	st := ix.store.tx.db.schema.StoreByID(ix.store.id)
	return ix.store.tx.state != txFinished && (st == nil || st.IndexByID(ix.id) == nil)
}

func (w *Window) installIDBIndex() {
	ic := w.DefineClass("IDBIndex", "", nil, 0)
	ih := func(c *Call) *idbIndex { return HostAs[*idbIndex](c) }
	ic.Prop("name", func(c *Call) js.Value { return Str(ih(c).m().Name) }, func(c *Call, v js.Value) {
		ix := ih(c)
		name := w.idbName(v)
		t := ix.store.tx
		if t.mode != idb.VersionChange {
			c.DOMError("InvalidStateError", "Failed to set the 'name' property on 'IDBIndex': The database is not running a version change transaction.")
		}
		if ix.isDeleted() {
			c.DOMError("InvalidStateError", "Failed to set the 'name' property on 'IDBIndex': The index or its object store has been deleted.")
		}
		if t.state != txActive {
			c.DOMError("TransactionInactiveError", "Failed to set the 'name' property on 'IDBIndex': The transaction is not active.")
		}
		old := ix.m().Name
		if old == name {
			return
		}
		if ix.store.m().Index(name) != nil {
			c.DOMError("ConstraintError", "Failed to set the 'name' property on 'IDBIndex': An index with the specified name already exists.")
		}
		sid, id := ix.store.id, ix.id
		t.metaOp(c, func(sc *idb.Schema) *idb.Error { return sc.RenameIndex(sid, id, name) },
			func(bt *idb.Txn) error { return bt.RenameIndex(sid, id, name) })
		ix.m()
		delete(ix.store.indexes, old)
		ix.store.indexes[name] = ix
	})
	ic.Getter("objectStore", func(c *Call) js.Value { return ih(c).store.value() })
	ic.Getter("keyPath", func(c *Call) js.Value {
		ix := ih(c)
		if ix.kpVal.IsUndefined() {
			ix.kpVal = w.keyPathValue(ix.m().KeyPath)
		}
		return ix.kpVal
	})
	ic.Getter("multiEntry", func(c *Call) js.Value { return Bool(ih(c).m().MultiEntry) })
	ic.Getter("unique", func(c *Call) js.Value { return Bool(ih(c).m().Unique) })
	w.installReadOps(ic, "IDBIndex", func(c *Call, op string) (*idbTxn, idb.Source, js.Value) {
		ix := ih(c)
		if ix.isDeleted() {
			c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'IDBIndex': The index or its object store has been deleted.")
		}
		ix.store.tx.checkActive(c, op, "IDBIndex")
		return ix.store.tx, idb.Source{Store: ix.store.id, Index: ix.id}, ix.value()
	})
	w.setToStringTag(ic.Proto(), "IDBIndex")
}

// ---------------------------------------------------------------------------
// IDBCursor / IDBCursorWithValue

type idbCursor struct {
	w        *Window
	tx       *idbTxn
	source   js.Value
	src      idb.Source
	dir      idb.Direction
	rng      *idb.KeyRange
	keyOnly  bool
	req      *idbRequest
	pos      *idb.Record
	gotValue bool
	keyJS    js.Value
	pkJS     js.Value
	valJS    js.Value
	obj      *js.Object
}

func (s *idbState) newCursor(t *idbTxn, source js.Value, src idb.Source, dir idb.Direction, r *idb.KeyRange, keyOnly bool) *idbCursor {
	w := s.w
	cur := &idbCursor{w: w, tx: t, source: source, src: src, dir: dir, rng: r, keyOnly: keyOnly,
		keyJS: js.Undefined, pkJS: js.Undefined, valJS: js.Undefined}
	cl := "IDBCursorWithValue"
	if keyOnly {
		cl = "IDBCursor"
	}
	cur.obj = w.rt.NewHostObject(w.classes[cl].JS, cur)
	return cur
}

// iterOp is the operation of a cursor request: "iterate a cursor".
func (cur *idbCursor) iterOp(count int, key, pk *idb.Key) func() (js.Value, error) {
	return func() (js.Value, error) {
		w := cur.w
		rec, ok, err := cur.tx.bt.Iterate(cur.src, cur.dir, cur.rng, cur.pos, count, key, pk, cur.keyOnly)
		if err != nil {
			return js.Undefined, err
		}
		if !ok {
			cur.keyJS, cur.pkJS, cur.valJS = js.Undefined, js.Undefined, js.Undefined
			cur.gotValue = false
			return js.Null, nil
		}
		cur.pos = &rec
		cur.keyJS = w.keyValue(rec.Key)
		if cur.src.Index == 0 {
			cur.pkJS = cur.keyJS
		} else {
			cur.pkJS = w.keyValue(rec.PrimaryKey)
		}
		if !cur.keyOnly {
			v, err := w.deserializeStored(rec.Value)
			if err != nil {
				return js.Undefined, err
			}
			cur.valJS = v
		}
		cur.gotValue = true
		return cur.obj.Value(), nil
	}
}

// storeHandle returns the cursor's effective object store handle.
func (cur *idbCursor) store() *idbStore {
	switch h := cur.source.Object().Host().(type) {
	case *idbStore:
		return h
	case *idbIndex:
		return h.store
	}
	return nil
}

func (cur *idbCursor) sourceDeleted() bool {
	switch h := cur.source.Object().Host().(type) {
	case *idbStore:
		return h.deleted || cur.tx.db.schema.StoreByID(h.id) == nil
	case *idbIndex:
		return h.isDeleted()
	}
	return true
}

func (w *Window) installIDBCursor() {
	cc := w.DefineClass("IDBCursor", "", nil, 0)
	ch := func(c *Call) *idbCursor { return HostAs[*idbCursor](c) }
	cc.Getter("source", func(c *Call) js.Value { return ch(c).source })
	cc.Getter("direction", func(c *Call) js.Value { return Str(directionName(ch(c).dir)) })
	cc.Getter("key", func(c *Call) js.Value { return ch(c).keyJS })
	cc.Getter("primaryKey", func(c *Call) js.Value { return ch(c).pkJS })
	cc.Getter("request", func(c *Call) js.Value { return ch(c).req.value() })
	check := func(c *Call, cur *idbCursor, op string) {
		cur.tx.checkActive(c, op, "IDBCursor")
		if cur.sourceDeleted() {
			c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'IDBCursor': The cursor's source or effective object store has been deleted.")
		}
	}
	noValue := func(c *Call, op string) {
		c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'IDBCursor': The cursor is being iterated or has iterated past its end.")
	}
	cc.Method("advance", 1, func(c *Call) js.Value {
		c.Need(1)
		cur := ch(c)
		n := c.enforceRangeUL(c.Arg(0), "advance", "IDBCursor")
		if n == 0 {
			c.TypeError("Failed to execute 'advance' on 'IDBCursor': A count argument with value 0 (zero) was supplied, must be greater than 0.")
		}
		check(c, cur, "advance")
		if !cur.gotValue {
			noValue(c, "advance")
		}
		cur.gotValue = false
		cur.tx.requeue(cur.req, cur.iterOp(int(n), nil, nil))
		return js.Undefined
	})
	cc.Method("continue", 0, func(c *Call) js.Value {
		cur := ch(c)
		check(c, cur, "continue")
		if !cur.gotValue {
			noValue(c, "continue")
		}
		var key *idb.Key
		if c.Has(0) {
			k := c.key(0, "continue", "IDBCursor", "")
			cmp := idb.Compare(k, cur.pos.Key)
			if (cur.dir == idb.Next || cur.dir == idb.NextUnique) && cmp <= 0 {
				c.DOMError("DataError", "Failed to execute 'continue' on 'IDBCursor': The parameter is less than or equal to this cursor's position.")
			}
			if (cur.dir == idb.Prev || cur.dir == idb.PrevUnique) && cmp >= 0 {
				c.DOMError("DataError", "Failed to execute 'continue' on 'IDBCursor': The parameter is greater than or equal to this cursor's position.")
			}
			key = &k
		}
		cur.gotValue = false
		cur.tx.requeue(cur.req, cur.iterOp(1, key, nil))
		return js.Undefined
	})
	cc.Method("continuePrimaryKey", 2, func(c *Call) js.Value {
		c.Need(2)
		cur := ch(c)
		check(c, cur, "continuePrimaryKey")
		if cur.src.Index == 0 {
			c.DOMError("InvalidAccessError", "Failed to execute 'continuePrimaryKey' on 'IDBCursor': The cursor's source is not an index.")
		}
		if cur.dir != idb.Next && cur.dir != idb.Prev {
			c.DOMError("InvalidAccessError", "Failed to execute 'continuePrimaryKey' on 'IDBCursor': The cursor's direction is not 'next' or 'prev'.")
		}
		if !cur.gotValue {
			noValue(c, "continuePrimaryKey")
		}
		k := c.key(0, "continuePrimaryKey", "IDBCursor", "")
		pk := c.key(1, "continuePrimaryKey", "IDBCursor", "")
		cmp := idb.Compare(k, cur.pos.Key)
		pcmp := idb.Compare(pk, cur.pos.PrimaryKey)
		if cur.dir == idb.Next && (cmp < 0 || cmp == 0 && pcmp <= 0) {
			c.DOMError("DataError", "Failed to execute 'continuePrimaryKey' on 'IDBCursor': The parameter is less than or equal to this cursor's position.")
		}
		if cur.dir == idb.Prev && (cmp > 0 || cmp == 0 && pcmp >= 0) {
			c.DOMError("DataError", "Failed to execute 'continuePrimaryKey' on 'IDBCursor': The parameter is greater than or equal to this cursor's position.")
		}
		cur.gotValue = false
		cur.tx.requeue(cur.req, cur.iterOp(1, &k, &pk))
		return js.Undefined
	})
	cc.Method("update", 1, func(c *Call) js.Value {
		c.Need(1)
		cur := ch(c)
		t := cur.tx
		t.checkActive(c, "update", "IDBCursor")
		if t.mode == idb.ReadOnly {
			c.DOMError("ReadOnlyError", "Failed to execute 'update' on 'IDBCursor': The record may not be updated inside a read-only transaction.")
		}
		if cur.sourceDeleted() {
			c.DOMError("InvalidStateError", "Failed to execute 'update' on 'IDBCursor': The cursor's source or effective object store has been deleted.")
		}
		if !cur.gotValue || cur.keyOnly {
			noValue(c, "update")
		}
		h := cur.store()
		meta := h.m()
		sv := c.cloneForStore(t, c.Arg(0))
		pk := cur.pos.PrimaryKey
		var key *idb.Key
		if !meta.KeyPath.IsNone() {
			k, ok, valid := extractKey(sv, meta.KeyPath, false)
			if !ok || !valid || !idb.Equal(k, pk) {
				c.DOMError("DataError", "Failed to execute 'update' on 'IDBCursor': The effective object store of this cursor uses in-line keys and evaluating the key path of the value parameter results in a different value than the cursor's effective key.")
			}
		}
		key = &pk
		data := c.encodeStored(t, "update", "IDBCursor", sv)
		id := h.id
		return t.add(cur.obj.Value(), func() (js.Value, error) {
			k, err := t.bt.Put(id, data, key, false)
			if err != nil {
				return js.Undefined, err
			}
			return w.keyValue(k), nil
		}).value()
	})
	cc.Method("delete", 0, func(c *Call) js.Value {
		cur := ch(c)
		t := cur.tx
		t.checkActive(c, "delete", "IDBCursor")
		if t.mode == idb.ReadOnly {
			c.DOMError("ReadOnlyError", "Failed to execute 'delete' on 'IDBCursor': The record may not be deleted inside a read-only transaction.")
		}
		if cur.sourceDeleted() {
			c.DOMError("InvalidStateError", "Failed to execute 'delete' on 'IDBCursor': The cursor's source or effective object store has been deleted.")
		}
		if !cur.gotValue || cur.keyOnly {
			noValue(c, "delete")
		}
		h := cur.store()
		pk := cur.pos.PrimaryKey
		id := h.id
		return t.add(cur.obj.Value(), func() (js.Value, error) {
			return js.Undefined, t.bt.Delete(id, idb.OnlyRange(pk))
		}).value()
	})
	w.setToStringTag(cc.Proto(), "IDBCursor")
	cv := w.DefineClass("IDBCursorWithValue", "IDBCursor", nil, 0)
	cv.Getter("value", func(c *Call) js.Value { return ch(c).valJS })
	w.setToStringTag(cv.Proto(), "IDBCursorWithValue")
}

var _ = dom.NewEvent

// getAllArgs parses getAll/getAllKeys(queryOrOptions, count) and
// getAllRecords(options): an argument that is not a potentially valid key
// range (IDBKeyRange, number, string, Date, array, buffer source) is an
// IDBGetAllOptions dictionary.
func (c *Call) getAllArgs(op, iface string, options bool) (*idb.KeyRange, int, idb.Direction) {
	v := c.Arg(0)
	if !options && !c.isGetAllOptions(v) {
		return c.keyRange(v, false, op, iface), c.count(1, op, iface), idb.Next
	}
	if v.IsNullish() {
		return nil, 0, idb.Next
	}
	o := v.Object()
	if o == nil {
		c.TypeError("Failed to execute '%s' on '%s': The provided value is not of type 'IDBGetAllOptions'.", op, iface)
	}
	// dictionary members in lexicographic order
	count := 0
	if cv := c.Get(o, "count"); !cv.IsUndefined() {
		count = int(c.enforceRangeUL(cv, op, iface))
	}
	dir := idb.Next
	if dv := c.Get(o, "direction"); !dv.IsUndefined() {
		dir = c.directionOf(dv, op, iface)
	}
	r := c.keyRange(c.Get(o, "query"), false, op, iface)
	return r, count, dir
}

func (c *Call) isGetAllOptions(v js.Value) bool {
	o := v.Object()
	if o == nil {
		return false
	}
	if _, ok := o.Host().(*idb.KeyRange); ok && c.W.isClass(o, "IDBKeyRange") {
		return false
	}
	if o.IsArray() {
		return false
	}
	k, err := c.W.idbHelper("kind", v)
	c.Check(err)
	return int(k.Float()) == 0
}

// idbRecord is an IDBRecord (getAllRecords).
type idbRecord struct{ key, primaryKey, value js.Value }

func (w *Window) installIDBRecord() {
	rc := w.DefineClass("IDBRecord", "", nil, 0)
	rh := func(c *Call) *idbRecord { return HostAs[*idbRecord](c) }
	rc.Getter("key", func(c *Call) js.Value { return rh(c).key })
	rc.Getter("primaryKey", func(c *Call) js.Value { return rh(c).primaryKey })
	rc.Getter("value", func(c *Call) js.Value { return rh(c).value })
	w.setToStringTag(rc.Proto(), "IDBRecord")
}

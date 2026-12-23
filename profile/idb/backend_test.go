package idb

import (
	"encoding/json"
	"errors"
	"testing"

	"browser/profile/idb/kv"
)

// testCodec stores values as flat JSON objects; key paths name top-level
// fields holding numbers, strings or arrays of them.
type testCodec struct{}

func jsonKey(v any) (Key, bool) {
	switch x := v.(type) {
	case float64:
		return NumberKey(x), true
	case string:
		return StrKey(x), true
	case []any:
		var a []Key
		for _, e := range x {
			k, ok := jsonKey(e)
			if !ok {
				return Key{}, false
			}
			a = append(a, k)
		}
		return ArrayKey(a), true
	}
	return Key{}, false
}

func (testCodec) ExtractKeys(value []byte, kp KeyPath, multiEntry bool) []Key {
	var m map[string]any
	if json.Unmarshal(value, &m) != nil {
		return nil
	}
	if kp.IsArray() {
		var a []Key
		for _, p := range kp.Paths {
			k, ok := jsonKey(m[p])
			if !ok {
				return nil
			}
			a = append(a, k)
		}
		return []Key{ArrayKey(a)}
	}
	v, ok := m[kp.Paths[0]]
	if !ok {
		return nil
	}
	if arr, isArr := v.([]any); isArr && multiEntry {
		var out []Key
		for _, e := range arr {
			if k, ok := jsonKey(e); ok {
				dup := false
				for _, o := range out {
					dup = dup || Equal(o, k)
				}
				if !dup {
					out = append(out, k)
				}
			}
		}
		return out
	}
	k, ok := jsonKey(v)
	if !ok {
		return nil
	}
	return []Key{k}
}

func (testCodec) InjectKey(value []byte, kp KeyPath, key Key) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(value, &m); err != nil || m == nil {
		return nil, errors.New("not an object")
	}
	m[kp.Paths[0]] = key.Num
	return json.Marshal(m)
}

type opened struct {
	conn     *Conn
	err      *Error
	upgraded bool
	blocked  bool
	vc       []uint64
	acks     []func()
	finish   func() // commits a pending upgrade
}

// open runs an open request to completion (callbacks run synchronously
// on this goroutine when nothing else holds the database).
func open(t *testing.T, f *Factory, name string, version uint64, upgrade func(tx *Txn)) *opened {
	t.Helper()
	o := &opened{}
	var req *Request
	cb := RequestCallbacks{
		Blocked: func(_, _ uint64, _ bool) { o.blocked = true },
		Upgrade: func(c *Conn, tx *Txn, _ uint64) {
			o.upgraded = true
			o.finish = func() {
				if upgrade != nil {
					upgrade(tx)
				}
				if err := tx.Commit(false); err != nil {
					t.Fatalf("upgrade commit: %v", err)
				}
				o.conn = c
				req.Done()
				o.finish = nil
			}
		},
		Success: func(c *Conn, _ uint64) { o.conn = c },
		Error:   func(e *Error) { o.err = e },
	}
	conncb := ConnCallbacks{
		VersionChange: func(_, nv uint64, _ bool, ack func()) {
			o.vc = append(o.vc, nv)
			o.acks = append(o.acks, ack)
		},
	}
	req = f.Open(name, version, testCodec{}, cb, conncb)
	if o.finish != nil {
		o.finish()
	}
	return o
}

func mustTx(t *testing.T, c *Conn, stores []string, mode Mode) (*Txn, *bool) {
	t.Helper()
	started := new(bool)
	tx, err := c.Transaction(stores, mode, func() { *started = true })
	if err != nil {
		t.Fatal(err)
	}
	return tx, started
}

func setupBooks(tx *Txn) {
	st, err := tx.CreateStore("books", StringPath("id"), true)
	if err != nil {
		panic(err)
	}
	if _, err := tx.CreateIndex(st.ID, "title", StringPath("title"), true, false); err != nil {
		panic(err)
	}
	if _, err := tx.CreateIndex(st.ID, "tags", StringPath("tags"), false, true); err != nil {
		panic(err)
	}
}

func put(t *testing.T, tx *Txn, store int64, v string) Key {
	t.Helper()
	k, err := tx.Put(store, []byte(v), nil, true)
	if err != nil {
		t.Fatalf("put %s: %v", v, err)
	}
	return k
}

func keysOf(recs []Record, primary bool) []float64 {
	var out []float64
	for _, r := range recs {
		k := r.Key
		if primary {
			k = r.PrimaryKey
		}
		out = append(out, k.Num)
	}
	return out
}

func eqF(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBackendCRUDAndPersistence(t *testing.T) {
	dir := t.TempDir()
	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	o := open(t, f, "lib", 1, setupBooks)
	if o.err != nil || o.conn == nil || !o.upgraded {
		t.Fatalf("open: %+v", o)
	}
	c := o.conn
	store := c.Schema().Store("books").ID
	tx, started := mustTx(t, c, []string{"books"}, ReadWrite)
	if !*started {
		t.Fatal("readwrite transaction did not start")
	}
	put(t, tx, store, `{"title":"c","tags":["x","y","x"]}`)
	put(t, tx, store, `{"title":"a","tags":["y"]}`)
	put(t, tx, store, `{"title":"b","tags":[]}`)
	if _, err := tx.Put(store, []byte(`{"title":"a"}`), nil, true); err == nil || err.(*Error).Name != "ConstraintError" {
		t.Fatalf("unique index violation: %v", err)
	}
	k := NumberKey(10)
	if _, err := tx.Put(store, []byte(`{"title":"z"}`), &k, false); err != nil {
		t.Fatal(err)
	}
	if got := put(t, tx, store, `{"title":"after"}`); got.Num != 11 {
		t.Fatalf("key generator after explicit 10 gave %v", got.Num)
	}
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}

	rt, _ := mustTx(t, c, []string{"books"}, ReadOnly)
	ix := c.Schema().Store("books").Index("title").ID
	recs, err := rt.GetAll(Source{Store: store, Index: ix}, nil, 0, Next, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(recs, true); !eqF(got, []float64{2, 11, 3, 1, 10}) { // a, after, b, c, z
		t.Fatalf("index order: %v", got)
	}
	tags := c.Schema().Store("books").Index("tags").ID
	n, _ := rt.Count(Source{Store: store, Index: tags}, nil)
	if n != 3 { // x(1) y(1) y(2)
		t.Fatalf("multiEntry count = %d", n)
	}
	// cursor over tags: prevunique returns the first record of each key
	var seen []float64
	var pos *Record
	for i := 0; i < 10; i++ {
		rec, ok, err := rt.Iterate(Source{Store: store, Index: tags}, PrevUnique, nil, pos, 1, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		seen = append(seen, rec.PrimaryKey.Num)
		r := rec
		pos = &r
	}
	if !eqF(seen, []float64{1, 1}) { // y -> lowest primary key 1, x -> 1
		t.Fatalf("prevunique: %v", seen)
	}
	if err := rt.Commit(false); err != nil {
		t.Fatal(err)
	}
	c.Close()
	f.Close()

	// reopen: everything persisted
	f2 := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	defer f2.Close()
	if dbs := f2.Databases(); len(dbs) != 1 || dbs[0].Name != "lib" || dbs[0].Version != 1 {
		t.Fatalf("databases after reopen: %+v", dbs)
	}
	o2 := open(t, f2, "lib", 0, nil)
	if o2.upgraded || o2.conn == nil {
		t.Fatalf("reopen: %+v", o2)
	}
	rt2, _ := mustTx(t, o2.conn, []string{"books"}, ReadOnly)
	recs, _ = rt2.GetAll(Source{Store: store}, nil, 0, Prev, true)
	if got := keysOf(recs, false); !eqF(got, []float64{11, 10, 3, 2, 1}) {
		t.Fatalf("after reopen: %v", got)
	}
	rt2.Commit(false)
	o2.conn.Close()
}

func TestBackendAbortReverts(t *testing.T) {
	f := NewFactory(Options{})
	c := open(t, f, "d", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, false) }).conn
	tx, _ := mustTx(t, c, []string{"s"}, ReadWrite)
	k := StrKey("k")
	if _, err := tx.Put(1, []byte(`{}`), &k, false); err != nil {
		t.Fatal(err)
	}
	tx.Abort()
	rt, _ := mustTx(t, c, []string{"s"}, ReadOnly)
	if _, ok, _ := rt.Get(Source{Store: 1}, OnlyRange(k), true); ok {
		t.Fatal("aborted put visible")
	}
	rt.Commit(false)
	// aborted upgrade restores the old schema and version
	c.Close()
	var vtx *Txn
	var conn *Conn
	req := f.Open("d", 2, testCodec{}, RequestCallbacks{
		Upgrade: func(c *Conn, tx *Txn, _ uint64) { vtx, conn = tx, c },
	}, ConnCallbacks{})
	if vtx == nil {
		t.Fatal("no upgrade")
	}
	vtx.DeleteStore(1)
	vtx.Abort()
	req.Done()
	conn.Close()
	if dbs := f.Databases(); len(dbs) != 1 || dbs[0].Version != 1 {
		t.Fatalf("after aborted upgrade: %+v", dbs)
	}
	c2 := open(t, f, "d", 1, nil).conn
	if c2.Schema().Store("s") == nil {
		t.Fatal("store lost by aborted upgrade")
	}
	c2.Close()
}

// Overlapping readwrite transactions run one at a time in creation
// order; readonly ones run in parallel.
func TestBackendScheduling(t *testing.T) {
	f := NewFactory(Options{})
	c := open(t, f, "d", 1, func(tx *Txn) {
		tx.CreateStore("a", KeyPath{}, false)
		tx.CreateStore("b", KeyPath{}, false)
	}).conn
	w1, s1 := mustTx(t, c, []string{"a"}, ReadWrite)
	w2, s2 := mustTx(t, c, []string{"a", "b"}, ReadWrite)
	r1, s3 := mustTx(t, c, []string{"b"}, ReadOnly)
	if !*s1 || *s2 {
		t.Fatalf("w1 started %v, w2 started %v", *s1, *s2)
	}
	if *s3 {
		t.Fatal("readonly over b started before the earlier overlapping readwrite")
	}
	w1.Commit(false)
	if !*s2 {
		t.Fatal("w2 not started after w1 committed")
	}
	w2.Commit(false)
	if !*s3 {
		t.Fatal("readonly not started")
	}
	ro1, sa := mustTx(t, c, []string{"a"}, ReadOnly)
	ro2, sb := mustTx(t, c, []string{"a"}, ReadOnly)
	if !*sa || !*sb {
		t.Fatal("readonly transactions must run in parallel")
	}
	r1.Commit(false)
	ro1.Commit(false)
	ro2.Commit(false)
	c.Close()
}

func TestBackendVersionChangeBlocked(t *testing.T) {
	f := NewFactory(Options{})
	o1 := open(t, f, "d", 1, nil)
	o2 := open(t, f, "d", 2, nil)
	if len(o1.vc) != 1 || o1.vc[0] != 2 {
		t.Fatalf("versionchange to old connection: %v", o1.vc)
	}
	if o2.upgraded {
		t.Fatal("upgraded while an old connection is open")
	}
	o1.acks[0]()
	if !o2.blocked {
		t.Fatal("blocked not reported after acks with the connection still open")
	}
	o1.conn.Close()
	if !o2.upgraded || o2.finish == nil {
		t.Fatal("upgrade did not proceed after close")
	}
	o2.finish()
	if o2.conn == nil || o2.conn.Version() != 2 {
		t.Fatal("upgraded connection missing")
	}
	// lower version than the database: VersionError
	if o3 := open(t, f, "d", 1, nil); o3.err == nil || o3.err.Name != "VersionError" {
		t.Fatalf("expected VersionError, got %+v", o3.err)
	}
}

func TestBackendQuota(t *testing.T) {
	f := NewFactory(Options{Quota: func() int64 { return 4 << 10 }})
	c := open(t, f, "d", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, true) }).conn
	tx, _ := mustTx(t, c, []string{"s"}, ReadWrite)
	big := make([]byte, 8<<10)
	for i := range big {
		big[i] = 'x'
	}
	if _, err := tx.Put(1, big, nil, false); err != nil {
		t.Fatal(err)
	}
	err := tx.Commit(false)
	if e, ok := err.(*Error); !ok || e.Name != "QuotaExceededError" {
		t.Fatalf("commit past quota: %v", err)
	}
	// deleting is always allowed
	tx2, _ := mustTx(t, c, []string{"s"}, ReadWrite)
	if err := tx2.Clear(1); err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(false); err != nil {
		t.Fatalf("clear past quota: %v", err)
	}
	c.Close()
}

func TestBackendValueTooLarge(t *testing.T) {
	f := NewFactory(Options{KV: kv.Options{MaxValueSize: 1024}})
	c := open(t, f, "d", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, true) }).conn
	tx, _ := mustTx(t, c, []string{"s"}, ReadWrite)
	_, err := tx.Put(1, make([]byte, 4096), nil, false)
	if err == nil {
		err = tx.Commit(false)
	} else {
		tx.Abort()
	}
	if e, ok := err.(*Error); !ok || (e.Name != "QuotaExceededError" && e.Name != "DataError" && e.Name != "UnknownError") {
		t.Fatalf("oversized value: %v", err)
	}
	c.Close()
}

func TestBackendDeleteDatabase(t *testing.T) {
	dir := t.TempDir()
	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	defer f.Close()
	c := open(t, f, "gone", 3, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, true) }).conn
	c.Close()
	var oldV uint64
	done := false
	f.DeleteDatabase("gone", RequestCallbacks{Success: func(_ *Conn, v uint64) { oldV, done = v, true }})
	if !done || oldV != 3 {
		t.Fatalf("delete: done %v old %d", done, oldV)
	}
	if len(f.Databases()) != 0 || f.Usage() != 0 {
		t.Fatalf("after delete: %+v usage %d", f.Databases(), f.Usage())
	}
}

package idb

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"browser/profile/idb/kv"
)

// Codec gives the backend access to stored values: the value format (the
// structured clone serialization) belongs to the caller.
type Codec interface {
	// ExtractKeys evaluates kp on a stored value. Without multiEntry it
	// returns at most one valid key. With multiEntry and an array result
	// it returns the array's valid, distinct members (in any order); a
	// non-array valid result is returned alone. Nothing valid: nil.
	ExtractKeys(value []byte, kp KeyPath, multiEntry bool) []Key
	// InjectKey stores key at the (string) key path kp in value and
	// returns the new value, or an error if it cannot.
	InjectKey(value []byte, kp KeyPath, key Key) ([]byte, error)
}

// Options configure a Factory.
type Options struct {
	// Dir holds the bucket's database files ("" keeps everything in
	// memory). It must exist or be creatable with 0700 permissions.
	Dir string
	// Quota returns the number of bytes the bucket may use (<= 0:
	// unlimited). Called with no backend lock held is not guaranteed:
	// it must not call back into the Factory.
	Quota func() int64
	// OnChange is called (with no lock held) after a commit or a
	// deletion changed the bucket's usage.
	OnChange func()
	// OnAccess is called (with no lock held) when script opens, deletes
	// or lists databases (last-access time for eviction).
	OnAccess func()
	// KV configures the stores.
	KV kv.Options
	// MaxDatabases bounds the databases of a bucket (default 10000).
	MaxDatabases int
}

// Factory is the IndexedDB backend of one storage bucket (one origin in
// one partition). It is shared by every agent (windows, workers) of the
// bucket and is goroutine-safe. Agents talk to it through callbacks that
// post tasks to their event loops.
type Factory struct {
	opts Options

	mu  sync.Mutex
	dbs map[string]*database
	// broken holds the database files scan could not load (unreadable,
	// or past MaxDatabases): a database of that name stays in memory,
	// so its file is never written over
	broken  map[string]bool
	scanned bool
	closed  bool
	effects []func() // run after mu is released (see unlock)
}

// NewFactory returns the backend of a bucket.
func NewFactory(opts Options) *Factory {
	if opts.MaxDatabases <= 0 {
		opts.MaxDatabases = 10000
	}
	return &Factory{opts: opts, dbs: map[string]*database{}}
}

// InMemory reports whether the factory keeps everything in memory.
func (f *Factory) InMemory() bool { return f.opts.Dir == "" }

func (f *Factory) lock() { f.mu.Lock() }

// unlock releases mu and runs the queued effects (callback posts).
func (f *Factory) unlock() {
	eff := f.effects
	f.effects = nil
	f.mu.Unlock()
	for _, fn := range eff {
		fn()
	}
}

// later queues fn to run once mu is released.
func (f *Factory) later(fn func()) { f.effects = append(f.effects, fn) }

func (f *Factory) changed() {
	if f.opts.OnChange != nil {
		f.later(f.opts.OnChange)
	}
}

func (f *Factory) accessed() {
	if f.opts.OnAccess != nil {
		f.later(f.opts.OnAccess)
	}
}

// fileName maps a database name to its file (names are arbitrary
// strings).
func fileName(name string) string {
	h := sha256.Sum256([]byte(name))
	return hex.EncodeToString(h[:16]) + ".idb"
}

// scan loads the bucket's existing databases (once).
func (f *Factory) scan() {
	if f.scanned {
		return
	}
	f.scanned = true
	if f.opts.Dir == "" {
		return
	}
	ents, err := os.ReadDir(f.opts.Dir)
	if err != nil {
		return
	}
	n := 0
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".idb") || len(e.Name()) != 36 {
			continue
		}
		path := filepath.Join(f.opts.Dir, e.Name())
		if n++; n > f.opts.MaxDatabases {
			f.markBroken(e.Name(), path, "too many databases")
			continue
		}
		st, err := kv.Open(path, f.opts.KV)
		if err != nil {
			f.markBroken(e.Name(), path, err.Error())
			continue
		}
		raw, ok, _ := st.Get(metaKey)
		var sc *Schema
		if ok {
			sc, ok = unmarshalSchema(raw)
		}
		if !ok || sc.Version == 0 || fileName(sc.Name) != e.Name() || f.dbs[sc.Name] != nil {
			empty := st.Len() == 0
			st.Close()
			if empty {
				os.Remove(path) // a crash before the first commit
			} else if !kv.SetAside(path, "unreadable database schema", false) {
				// corrupt or foreign: kept aside, or never written
				f.markBroken(e.Name(), path, "unreadable database schema")
			}
			continue
		}
		f.dbs[sc.Name] = &database{f: f, name: sc.Name, path: path, store: st, schema: sc, conns: map[*Conn]bool{}}
	}
}

// markBroken records a database file scan could not load (mu held).
func (f *Factory) markBroken(file, path, why string) {
	if f.broken == nil {
		f.broken = map[string]bool{}
	}
	f.broken[file] = true
	if len(f.broken) > 8 {
		return // (past MaxDatabases: one line per file would flood)
	}
	kv.Logf("%s: not loaded (%s): this database stays in memory and its file is left as it is", path, why)
}

func (f *Factory) db(name string) *database {
	d := f.dbs[name]
	if d == nil {
		d = &database{f: f, name: name, conns: map[*Conn]bool{}}
		if f.opts.Dir != "" && !f.broken[fileName(name)] {
			d.path = filepath.Join(f.opts.Dir, fileName(name))
		}
		f.dbs[name] = d
	}
	return d
}

// DBInfo is an entry of Databases.
type DBInfo struct {
	Name    string
	Version uint64
}

// Databases lists the existing databases (sorted by name).
func (f *Factory) Databases() []DBInfo {
	f.lock()
	defer f.unlock()
	f.scan()
	f.accessed()
	var out []DBInfo
	for _, d := range f.dbs {
		v := d.version()
		for _, t := range d.txs {
			if t.mode == VersionChange && !t.finished {
				v = t.prevVersion // uncommitted upgrades are not listed
			}
		}
		if v > 0 {
			out = append(out, DBInfo{d.name, v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Usage returns the live bytes stored by the bucket's databases.
func (f *Factory) Usage() int64 {
	f.lock()
	defer f.unlock()
	f.scan()
	return f.usageLocked()
}

func (f *Factory) usageLocked() int64 {
	var n int64
	for _, d := range f.dbs {
		if d.store != nil {
			n += d.store.LiveBytes()
		}
	}
	return n
}

func (f *Factory) committedUsageLocked() int64 {
	var n int64
	for _, d := range f.dbs {
		if d.store != nil {
			n += d.store.CommittedLiveBytes()
		}
	}
	return n
}

func (f *Factory) diskUsageLocked() int64 {
	var n int64
	for _, d := range f.dbs {
		if d.store != nil {
			n += max(d.store.CommittedLiveBytes(), d.store.FileSize())
		}
	}
	return n
}

// InUse reports whether any connection is open.
func (f *Factory) InUse() bool {
	f.lock()
	defer f.unlock()
	for _, d := range f.dbs {
		if len(d.conns) > 0 {
			return true
		}
	}
	return false
}

// Close closes every store (profile shutdown). Open connections are
// force-closed; nothing more is written.
func (f *Factory) Close() {
	f.lock()
	defer f.unlock()
	if f.closed {
		return
	}
	f.closed = true
	for _, d := range f.dbs {
		d.forceClose()
		d.failQueued(errorf("UnknownError", "The storage is closed."))
		if d.store != nil {
			d.store.Close()
			d.store = nil
		}
	}
}

// DeleteAll force-closes every connection (their IDBDatabase objects get
// a "close" event) and deletes every database of the bucket (clearing
// site data, eviction).
func (f *Factory) DeleteAll() {
	f.lock()
	defer f.unlock()
	f.scan()
	for name, d := range f.dbs {
		d.forceClose()
		d.failQueued(errorf("AbortError", "The database was deleted."))
		d.destroy()
		if len(d.queue) == 0 {
			delete(f.dbs, name)
		}
	}
	f.broken = nil // their files are removed below
	if f.opts.Dir != "" {
		// stray files (corrupt databases and compaction temps left by crashes)
		if ents, err := os.ReadDir(f.opts.Dir); err == nil {
			for _, e := range ents {
				if strings.HasSuffix(e.Name(), ".idb") || strings.Contains(e.Name(), ".tmp") ||
					strings.Contains(e.Name(), ".compact-") || strings.Contains(e.Name(), ".corrupt-") {
					os.Remove(filepath.Join(f.opts.Dir, e.Name()))
				}
			}
		}
	}
	f.changed()
}

// ---------------------------------------------------------------------------
// Databases, connections and the connection queue

type database struct {
	f      *Factory
	name   string
	path   string    // "" in memory
	store  *kv.Store // nil while the database does not exist
	schema *Schema   // nil while the database does not exist
	conns  map[*Conn]bool
	queue  []*Request // connection queue; queue[0] is being processed
	txs    []*Txn     // unfinished transactions in creation order
}

func (d *database) version() uint64 {
	if d.schema == nil {
		return 0
	}
	return d.schema.Version
}

// create makes the (empty) store of a new database.
func (d *database) create() error {
	if d.store != nil {
		return nil
	}
	if d.path == "" {
		d.store = kv.OpenMemory(d.f.opts.KV)
		return nil
	}
	if err := os.MkdirAll(d.f.opts.Dir, 0o700); err != nil {
		return err
	}
	st, err := kv.Open(d.path, d.f.opts.KV)
	if err != nil {
		return err
	}
	d.store = st
	return nil
}

// destroy deletes the database's data.
func (d *database) destroy() {
	if d.store != nil {
		d.store.Close()
		d.store = nil
	}
	if d.path != "" {
		os.Remove(d.path)
	}
	d.schema = nil
}

// forceClose closes every connection and aborts every transaction.
func (d *database) forceClose() {
	for _, t := range d.txs {
		if t.kvt != nil {
			t.kvt.Rollback()
		}
		t.finished = true
	}
	d.txs = nil
	for c := range d.conns {
		c.closed, c.closePending = true, true
		if cb := c.cb.ForcedClose; cb != nil {
			d.f.later(cb)
		}
		delete(d.conns, c)
	}
	if len(d.queue) > 0 && d.queue[0].state == reqUpgrading {
		// the upgrade transaction is gone: let the agent finish the request
		d.queue[0].state = reqWaitDone
	}
}

// failQueued aborts queued requests that have not started upgrading so
// DeleteAll and Close never leave them wedged or able to resurrect deleted DBs.
func (d *database) failQueued(err *Error) {
	kept := d.queue[:0]
	for _, r := range d.queue {
		if r.state == reqWaitDone {
			kept = append(kept, r)
			continue
		}
		r.state = reqDone
		r.acks = nil
		if r.cb.Error != nil && !d.f.closed {
			r := r
			d.f.post(r, func() { r.cb.Error(err) })
		}
	}
	for i := len(kept); i < len(d.queue); i++ {
		d.queue[i] = nil
	}
	d.queue = kept
}

// RequestCallbacks receive the outcome of an open or delete request.
// Callbacks are called with no backend lock held, on whatever goroutine
// made progress (often another agent's): they must be goroutine-safe,
// must not block, and should only post a task to their agent's event
// loop.
type RequestCallbacks struct {
	// Blocked: other connections stay open after their versionchange
	// events (newVersion 0 with deleting for deleteDatabase).
	Blocked func(oldVersion, newVersion uint64, deleting bool)
	// Upgrade: a versionchange transaction started on the new
	// connection. The agent fires upgradeneeded, runs t, and calls
	// r.Done once the request's final event (success or error) fired.
	Upgrade func(c *Conn, t *Txn, oldVersion uint64)
	// Success: the connection is open (open), or the database was
	// deleted (c nil, oldVersion its version, 0 if it did not exist).
	Success func(c *Conn, oldVersion uint64)
	// Error: the request failed (VersionError, UnknownError, ...).
	Error func(err *Error)
}

// ConnCallbacks receive events of an open connection (same rules as
// RequestCallbacks).
type ConnCallbacks struct {
	// VersionChange: another request wants to upgrade (newVersion) or
	// delete (deleting) the database. The agent fires versionchange
	// unless the connection is closing and must call ack afterwards.
	VersionChange func(oldVersion, newVersion uint64, deleting bool, ack func())
	// ForcedClose: the connection was closed by the browser (site data
	// cleared, eviction): its transactions were aborted.
	ForcedClose func()
}

type reqState uint8

const (
	reqQueued reqState = iota
	reqWaitAcks
	reqWaitClose
	reqUpgrading // the versionchange transaction runs
	reqWaitDone  // waiting for the agent's Done
	reqDone
)

// Request is an open or delete request in a database's connection queue.
type Request struct {
	f        *Factory
	d        *database
	name     string
	deleting bool
	version  uint64 // requested version (0: none given)
	cb       RequestCallbacks
	conncb   ConnCallbacks
	codec    Codec
	state    reqState
	acks     map[*Conn]bool // connections whose versionchange is pending
	blocked  bool
	conn     *Conn
}

// Open queues an open request (version 0: open the current version, or
// create version 1).
func (f *Factory) Open(name string, version uint64, codec Codec, cb RequestCallbacks, conncb ConnCallbacks) *Request {
	return f.enqueue(&Request{f: f, name: name, version: version, codec: codec, cb: cb, conncb: conncb})
}

// DeleteDatabase queues a delete request.
func (f *Factory) DeleteDatabase(name string, cb RequestCallbacks) *Request {
	return f.enqueue(&Request{f: f, name: name, deleting: true, cb: cb})
}

func (f *Factory) enqueue(r *Request) *Request {
	f.lock()
	defer f.unlock()
	f.accessed()
	if f.closed {
		f.post(r, func() { r.cb.Error(errorf("UnknownError", "The storage is closed.")) })
		r.state = reqDone
		return r
	}
	f.scan()
	name := r.name
	d := f.dbs[name]
	if d == nil && len(f.dbs) >= f.opts.MaxDatabases {
		f.post(r, func() { r.cb.Error(errorf("QuotaExceededError", "Too many databases.")) })
		r.state = reqDone
		return r
	}
	d = f.db(name)
	r.d = d
	d.queue = append(d.queue, r)
	if len(d.queue) == 1 {
		d.process()
	}
	return r
}

func (f *Factory) post(r *Request, fn func()) { f.later(fn) }

// Done tells the backend that the agent fired the final event of an
// open request that ran an upgrade (success or error); the next request
// in the connection queue may start. Calling it again is harmless.
func (r *Request) Done() {
	f := r.f
	f.lock()
	defer f.unlock()
	if f.closed || r.state == reqDone || r.d == nil {
		return
	}
	r.d.finishRequest(r)
}

func (d *database) finishRequest(r *Request) {
	r.state = reqDone
	// (slices.Delete and the nil below clear the vacated slots: the
	// database outlives its windows, and a finished request left in the
	// queue's backing array kept its callbacks, and through them a
	// closed page, alive)
	if len(d.queue) == 0 || d.queue[0] != r {
		for i, x := range d.queue {
			if x == r {
				d.queue = slices.Delete(d.queue, i, i+1)
				break
			}
		}
		return
	}
	d.queue[0] = nil
	d.queue = d.queue[1:]
	if len(d.queue) > 0 && !d.f.closed {
		d.process()
	} else if d.schema == nil && len(d.conns) == 0 {
		delete(d.f.dbs, d.name)
	}
}

// process advances the head of the connection queue.
func (d *database) process() {
	if d.f.closed || len(d.queue) == 0 {
		return
	}
	r := d.queue[0]
	f := d.f
	switch r.state {
	case reqQueued:
		old := d.version()
		if r.deleting {
			if d.schema == nil {
				f.post(r, func() { r.cb.Success(nil, 0) })
				d.finishRequest(r)
				return
			}
		} else {
			if r.version == 0 {
				r.version = max(old, 1)
			}
			if r.version < old {
				f.post(r, func() {
					r.cb.Error(errorf("VersionError", "The requested version is less than the existing version."))
				})
				d.finishRequest(r)
				return
			}
			if r.version == old {
				c := d.newConn(r)
				f.post(r, func() { r.cb.Success(c, old) })
				d.finishRequest(r)
				return
			}
		}
		// versionchange to the other connections
		r.state = reqWaitAcks
		r.acks = map[*Conn]bool{}
		for c := range d.conns {
			if c.closePending || c.cb.VersionChange == nil {
				continue
			}
			r.acks[c] = true
			c, vc := c, c.cb.VersionChange
			newV, del := r.version, r.deleting
			ack := func() { r.ack(c) }
			f.later(func() { vc(old, newV, del, ack) })
		}
		d.process()
	case reqWaitAcks:
		if len(r.acks) > 0 {
			return
		}
		r.state = reqWaitClose
		if d.openConns() > 0 && !r.blocked {
			r.blocked = true
			old, newV, del := d.version(), r.version, r.deleting
			f.post(r, func() {
				if r.cb.Blocked != nil {
					r.cb.Blocked(old, newV, del)
				}
			})
		}
		d.process()
	case reqWaitClose:
		if len(d.conns) > 0 {
			return
		}
		old := d.version()
		if r.deleting {
			d.destroy()
			f.changed()
			f.post(r, func() { r.cb.Success(nil, old) })
			d.finishRequest(r)
			return
		}
		if err := d.create(); err != nil {
			f.post(r, func() { r.cb.Error(errorf("UnknownError", "Internal error opening backing store for indexedDB.open.")) })
			d.finishRequest(r)
			return
		}
		var prev *Schema
		if d.schema != nil {
			prev = d.schema.clone()
		} else {
			d.schema = &Schema{Name: d.name, NextStoreID: 1, NextIndexID: 1}
		}
		d.schema.Version = r.version
		c := d.newConn(r)
		t := d.newTxn(c, VersionChange, nil)
		t.prevSchema, t.prevVersion = prev, old
		r.conn = c
		c.upgrade = r
		r.state = reqUpgrading
		d.schedule()
		f.post(r, func() { r.cb.Upgrade(c, t, old) })
	}
}

// ack records that conn's versionchange event was dispatched.
func (r *Request) ack(c *Conn) {
	f := r.f
	f.lock()
	defer f.unlock()
	if f.closed || r.state != reqWaitAcks || !r.acks[c] {
		return
	}
	delete(r.acks, c)
	r.d.process()
}

func (d *database) openConns() int {
	n := 0
	for c := range d.conns {
		if !c.closed {
			n++
		}
	}
	return n
}

func (d *database) newConn(r *Request) *Conn {
	c := &Conn{d: d, f: d.f, cb: r.conncb, codec: r.codec, version: r.version, txs: map[*Txn]bool{}}
	d.conns[c] = true
	return c
}

// Conn is an open database connection.
type Conn struct {
	f            *Factory
	d            *database
	cb           ConnCallbacks
	codec        Codec
	version      uint64
	closePending bool
	closed       bool
	txs          map[*Txn]bool // unfinished transactions
	upgrade      *Request      // the open request while upgrading
}

// Name returns the database name.
func (c *Conn) Name() string { return c.d.name }

// Version returns the connection's version.
func (c *Conn) Version() uint64 {
	c.f.lock()
	defer c.f.unlock()
	return c.version
}

// Schema returns a copy of the database's current metadata.
func (c *Conn) Schema() *Schema {
	c.f.lock()
	defer c.f.unlock()
	if c.d.schema == nil {
		return &Schema{Name: c.d.name}
	}
	return c.d.schema.clone()
}

// Close implements "close a database connection": the connection closes
// once its transactions have finished. Further transactions cannot be
// created (the agent checks its close pending flag).
func (c *Conn) Close() {
	c.f.lock()
	defer c.f.unlock()
	c.closeLocked()
}

func (c *Conn) closeLocked() {
	c.closePending = true
	d := c.d
	if len(d.queue) > 0 {
		if r := d.queue[0]; r.state == reqWaitAcks && r.acks[c] {
			delete(r.acks, c)
		}
	}
	if len(c.txs) == 0 && !c.closed {
		c.closed = true
		delete(d.conns, c)
		if u := c.upgrade; u != nil && u.state == reqUpgrading {
			u.state = reqWaitDone
		}
	}
	if len(d.queue) > 0 && !d.f.closed {
		d.process()
	} else if len(d.queue) == 0 && d.schema == nil && len(d.conns) == 0 {
		delete(d.f.dbs, d.name)
	}
}

// Closed reports whether the connection is fully closed.
func (c *Conn) Closed() bool {
	c.f.lock()
	defer c.f.unlock()
	return c.closed
}

var errClosedConn = errors.New("idb: connection closed")

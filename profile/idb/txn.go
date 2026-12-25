package idb

import (
	"slices"

	"browser/profile/idb/kv"
)

// Mode is a transaction mode.
type Mode uint8

// Transaction modes.
const (
	ReadOnly Mode = iota
	ReadWrite
	VersionChange
)

// Txn is a transaction. Its operations must be called on its agent's
// goroutine, after the start callback ran and before Commit/Abort. The
// scheduler guarantees isolation: a transaction starts only when no
// earlier unfinished transaction with an overlapping scope conflicts
// with it (read/write transactions are serialized, read-only ones run
// in parallel), so operations apply directly to the store; Abort undoes
// them.
type Txn struct {
	f     *Factory
	d     *database
	conn  *Conn
	mode  Mode
	scope map[int64]bool // object store ids (VersionChange: everything)

	onStart  func()
	started  bool
	finished bool
	kvt      *kv.Txn

	// VersionChange: the metadata to restore on abort (nil: the database
	// was created by this transaction).
	prevSchema  *Schema
	prevVersion uint64
	schemaDirty bool
}

// Transaction creates a transaction over the named stores. start is
// called (no lock held, any goroutine: post a task) once the transaction
// may start.
func (c *Conn) Transaction(stores []string, mode Mode, start func()) (*Txn, error) {
	f := c.f
	f.lock()
	defer f.unlock()
	if c.closePending || c.closed {
		return nil, errorf("InvalidStateError", "The database connection is closing.")
	}
	if c.d.schema == nil {
		return nil, errorf("InvalidStateError", "The database was deleted.")
	}
	scope := map[int64]bool{}
	for _, n := range stores {
		st := c.d.schema.Store(n)
		if st == nil {
			return nil, errorf("NotFoundError", "One of the specified object stores was not found.")
		}
		scope[st.ID] = true
	}
	t := c.d.newTxn(c, mode, scope)
	t.onStart = start
	c.d.schedule()
	return t, nil
}

func (d *database) newTxn(c *Conn, mode Mode, scope map[int64]bool) *Txn {
	t := &Txn{f: d.f, d: d, conn: c, mode: mode, scope: scope}
	d.txs = append(d.txs, t)
	c.txs[t] = true
	return t
}

func (t *Txn) overlaps(u *Txn) bool {
	if t.mode == VersionChange || u.mode == VersionChange {
		return true
	}
	for id := range t.scope {
		if u.scope[id] {
			return true
		}
	}
	return false
}

// schedule starts every waiting transaction that may run.
func (d *database) schedule() {
	for i, t := range d.txs {
		if t.started || t.finished {
			continue
		}
		ok := true
		for _, u := range d.txs[:i] {
			if !u.finished && t.overlaps(u) && (t.mode != ReadOnly || u.mode != ReadOnly) {
				ok = false
				break
			}
		}
		if !ok || d.store == nil {
			continue
		}
		t.started = true
		t.kvt = d.store.Begin()
		if t.onStart != nil {
			d.f.later(t.onStart)
		}
	}
}

// Started reports whether the transaction started.
func (t *Txn) Started() bool {
	t.f.lock()
	defer t.f.unlock()
	return t.started
}

// Mode returns the transaction's mode.
func (t *Txn) Mode() Mode { return t.mode }

// Conn returns the transaction's connection.
func (t *Txn) Conn() *Conn { return t.conn }

// finish removes t from the scheduler and closes its connection if a
// close was pending.
func (t *Txn) finish() {
	if t.finished {
		return
	}
	t.finished = true
	d := t.d
	for i, u := range d.txs {
		if u == t {
			// (slices.Delete clears the vacated slot: a finished
			// transaction left there kept its connection's callbacks,
			// and through them a closed page, alive)
			d.txs = slices.Delete(d.txs, i, i+1)
			break
		}
	}
	delete(t.conn.txs, t)
	if t.conn.closePending && !t.conn.closed {
		t.conn.closeLocked()
	}
	d.schedule()
}

// Commit commits the transaction (sync: fsync the log, the "strict"
// durability hint). On error (QuotaExceededError, UnknownError) the
// transaction was aborted. A transaction that never started is started
// implicitly only if it may; otherwise Commit fails.
func (t *Txn) Commit(sync bool) error {
	f := t.f
	f.lock()
	defer f.unlock()
	if t.finished {
		return errorf("AbortError", "The transaction was aborted.")
	}
	if !t.started || t.kvt == nil {
		t.abortLocked()
		return errorf("AbortError", "The transaction was aborted.")
	}
	d := t.d
	if t.mode == VersionChange && d.schema != nil {
		t.schemaDirty = true
	}
	if t.schemaDirty && d.schema != nil {
		if err := t.kvt.Put(metaKey, d.schema.marshal()); err != nil {
			t.abortLocked()
			return errorf("UnknownError", err.Error())
		}
	}
	var needCompact bool
	var diskLimit int64
	if f.opts.Quota != nil {
		if q := f.opts.Quota(); q > 0 {
			delta := t.kvt.LiveDelta()
			// Check committed usage + this transaction's delta so concurrent
			// uncommitted deletions in other transactions cannot bypass quota.
			if delta > 0 && f.committedUsageLocked()+delta > q {
				t.abortLocked()
				return errorf("QuotaExceededError", "The transaction was aborted because the storage quota was exceeded.")
			}
			// Bound on-disk log growth whenever a transaction writes Put records
			// or does not shrink committed live bytes (another open transaction
			// may suppress compaction while overwrites have LiveDelta <= 0).
			// Pure-delete transactions (delta < 0 && !HasPut) are exempt so
			// Delete/Clear cannot be wedged; their log footprint is strictly
			// smaller than the committed live bytes they remove.
			if (delta >= 0 || t.kvt.HasPut()) && d.store != nil && d.store.FileSize() > 0 {
				if recSize := t.kvt.Size(); recSize > 0 {
					diskLimit = max(2*q, q+d.store.CompactMinBytes())
					if f.diskUsageLocked()+recSize > diskLimit {
						for _, other := range f.dbs {
							if other != d && other.store != nil && other.store.FileSize() > other.store.CommittedLiveBytes() {
								_ = other.store.Compact()
							}
						}
						if f.diskUsageLocked()+recSize > diskLimit {
							// When no other transaction is open on d.store, Commit
							// can append and compact immediately afterwards if the
							// transaction and post-compaction usage fit within diskLimit.
							otherDisk := f.diskUsageLocked() - max(d.store.CommittedLiveBytes(), d.store.FileSize())
							if d.store.OpenTxns() == 1 && recSize <= diskLimit &&
								f.diskUsageLocked() <= 2*diskLimit &&
								otherDisk+d.store.CommittedLiveBytes()+delta <= diskLimit {
								needCompact = true
							} else {
								t.abortLocked()
								return errorf("QuotaExceededError", "The transaction was aborted because the storage quota was exceeded.")
							}
						}
					}
				}
			}
		}
	}
	// schema changes are always made durable
	if err := t.kvt.Commit(sync || t.mode == VersionChange); err != nil {
		t.kvt = nil // rolled back by kv
		t.abortLocked()
		name := "UnknownError"
		if err == kv.ErrTxnTooLarge || err == kv.ErrValueTooLarge {
			name = "QuotaExceededError"
		}
		return errorf(name, "The transaction could not be committed: "+err.Error())
	}
	t.kvt = nil
	if needCompact && d.store != nil && f.diskUsageLocked() > diskLimit {
		_ = d.store.Compact()
	}
	if t.mode == VersionChange {
		t.prevSchema = nil
		if u := t.conn.upgrade; u != nil && u.state == reqUpgrading {
			u.state = reqWaitDone
		}
		t.conn.upgrade = nil
	}
	f.changed()
	t.finish()
	return nil
}

// Abort aborts the transaction, undoing its changes (metadata included
// for a versionchange transaction). Aborting twice is harmless.
func (t *Txn) Abort() {
	f := t.f
	f.lock()
	defer f.unlock()
	t.abortLocked()
}

func (t *Txn) abortLocked() {
	if t.finished {
		return
	}
	if t.kvt != nil {
		t.kvt.Rollback()
		t.kvt = nil
	}
	d := t.d
	if t.mode == VersionChange {
		if t.prevSchema != nil {
			d.schema = t.prevSchema
		} else if d.schema != nil && t.prevVersion == 0 {
			// a database created by this upgrade does not survive it
			d.destroy()
		}
		t.prevSchema = nil
		t.conn.version = t.prevVersion
		if u := t.conn.upgrade; u != nil && u.state == reqUpgrading {
			u.state = reqWaitDone
		}
		t.conn.upgrade = nil
	}
	t.finish()
}

// Finished reports whether the transaction committed or aborted.
func (t *Txn) Finished() bool {
	t.f.lock()
	defer t.f.unlock()
	return t.finished
}

// Schema returns a copy of the current metadata (as changed so far by a
// versionchange transaction).
func (t *Txn) Schema() *Schema {
	t.f.lock()
	defer t.f.unlock()
	if t.d.schema == nil {
		return &Schema{Name: t.d.name}
	}
	return t.d.schema.clone()
}

// ---------------------------------------------------------------------------
// Metadata changes (versionchange transactions only)

func (t *Txn) checkVC() *Error {
	if t.finished {
		return errorf("TransactionInactiveError", "The transaction has finished.")
	}
	if t.mode != VersionChange {
		return errorf("InvalidStateError", "The database is not running a version change transaction.")
	}
	if t.d.schema == nil || t.kvt == nil {
		return errorf("InvalidStateError", "The database is closed.")
	}
	return nil
}

// CreateStore creates an object store.
func (t *Txn) CreateStore(name string, kp KeyPath, autoIncrement bool) (*StoreMeta, error) {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return nil, err
	}
	st, e := t.d.schema.AddStore(name, kp, autoIncrement)
	if e != nil {
		return nil, e
	}
	t.schemaDirty = true
	c := *st
	return &c, nil
}

// DeleteStore deletes an object store and its records and indexes.
func (t *Txn) DeleteStore(id int64) error {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return err
	}
	st, e := t.d.schema.RemoveStore(id)
	if e != nil {
		return e
	}
	for _, ix := range st.Indexes {
		p := indexPrefix(ix.ID)
		t.kvt.DeleteRange(p, prefixSuccessor(p))
	}
	p := dataPrefix(id)
	t.kvt.DeleteRange(p, prefixSuccessor(p))
	t.kvt.Delete(genKey(id))
	t.schemaDirty = true
	return nil
}

// RenameStore renames an object store.
func (t *Txn) RenameStore(id int64, name string) error {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return err
	}
	if e := t.d.schema.RenameStore(id, name); e != nil {
		return e
	}
	t.schemaDirty = true
	return nil
}

// CreateIndex creates an index and fills it from the store's records. A
// unique index whose records collide fails with ConstraintError (the
// caller aborts the transaction).
func (t *Txn) CreateIndex(storeID int64, name string, kp KeyPath, unique, multiEntry bool) (*IndexMeta, error) {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return nil, err
	}
	st, ix, e := t.d.schema.AddIndex(storeID, name, kp, unique, multiEntry)
	if e != nil {
		return nil, e
	}
	t.schemaDirty = true
	c := *ix
	if err := t.populateIndex(st, ix); err != nil {
		return &c, err
	}
	return &c, nil
}

// DeleteIndex deletes an index.
func (t *Txn) DeleteIndex(storeID, indexID int64) error {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return err
	}
	ix, e := t.d.schema.RemoveIndex(storeID, indexID)
	if e != nil {
		return e
	}
	p := indexPrefix(ix.ID)
	t.kvt.DeleteRange(p, prefixSuccessor(p))
	t.schemaDirty = true
	return nil
}

// RenameIndex renames an index.
func (t *Txn) RenameIndex(storeID, indexID int64, name string) error {
	f := t.f
	f.lock()
	defer f.unlock()
	if err := t.checkVC(); err != nil {
		return err
	}
	if e := t.d.schema.RenameIndex(storeID, indexID, name); e != nil {
		return e
	}
	t.schemaDirty = true
	return nil
}

package kv

import (
	"bytes"
	"encoding/binary"
)

// Op and record type bytes (see doc.go).
const (
	recBatch       = 0x01
	opPut          = 0x01
	opDelete       = 0x02
	opDelRange     = 0x03
	opDelRangeOpen = 0x04
)

// op is one logged operation of a pending transaction.
type op struct {
	kind byte
	key  []byte // put/delete key, range lo
	val  []byte // put value
	hi   []byte // range hi (opDelRange)
	seq  uint64 // put sequence number (matches the inline entry)
	voff int64  // during Commit: file offset of the value
}

// undo restores one key to its state before an operation.
type undo struct {
	key []byte
	old entry
	had bool
}

// Txn is a write transaction. See the package documentation.
type Txn struct {
	s      *Store
	done   bool
	ops    []op
	undo   []undo
	size   int64 // encoded payload bytes of ops (without header and type byte)
	delta  int64
	putOps int
}

// Begin starts a transaction. On a closed store the transaction is
// already finished: its methods return ErrClosed or do nothing.
func (s *Store) Begin() *Txn {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &Txn{s: s}
	if s.closed {
		t.done = true
		return t
	}
	s.openTxns++
	return t
}

func uvarintLen(x uint64) int64 {
	n := int64(1)
	for x >= 0x80 {
		x >>= 7
		n++
	}
	return n
}

func bytesLen(b []byte) int64 { return uvarintLen(uint64(len(b))) + int64(len(b)) }

func (o *op) encodedLen() int64 {
	switch o.kind {
	case opPut:
		return 1 + bytesLen(o.key) + bytesLen(o.val)
	case opDelRange:
		return 1 + bytesLen(o.key) + bytesLen(o.hi)
	default:
		return 1 + bytesLen(o.key)
	}
}

func (t *Txn) usable() bool { return !t.done && !t.s.closed }

func (t *Txn) addOp(o op) {
	t.size += o.encodedLen()
	if o.kind == opPut {
		t.putOps++
	}
	t.ops = append(t.ops, o)
}

// Put sets k to v (both are copied).
func (t *Txn) Put(k, v []byte) error {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.usable() {
		return ErrClosed
	}
	if len(k) > MaxKeySize {
		return ErrKeyTooLarge
	}
	if len(v) > s.opts.MaxValueSize {
		return ErrValueTooLarge
	}
	addLen := 1 + bytesLen(k) + bytesLen(v)
	// Hard-cap uncommitted transaction buffering before Commit() so repeated
	// overwrites cannot exhaust process RAM while still allowing Commit() to
	// report ErrTxnTooLarge for moderately oversized batches.
	if 1+t.size+addLen > 2*int64(s.opts.MaxRecordSize) {
		return ErrTxnTooLarge
	}
	kc := append(make([]byte, 0, len(k)), k...)
	vc := cloneBytes(v)
	s.seq++
	e := entry{key: kc, val: vc, off: int64(s.seq), n: uint32(len(v)), inline: true}
	old, had := s.t.set(e)
	t.undo = append(t.undo, undo{key: kc, old: old, had: had})
	d := entrySize(&e)
	if had {
		d -= entrySize(&old)
	}
	s.live += d
	t.delta += d
	t.addOp(op{kind: opPut, key: kc, val: vc, seq: s.seq})
	return nil
}

// Delete removes k. Deleting a missing key does nothing (and logs nothing).
func (t *Txn) Delete(k []byte) {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.usable() || len(k) > MaxKeySize {
		return
	}
	old, had := s.t.delete(k)
	if !had {
		return
	}
	t.undo = append(t.undo, undo{key: old.key, old: old, had: true})
	d := entrySize(&old)
	s.live -= d
	t.delta -= d
	t.addOp(op{kind: opDelete, key: old.key})
}

// DeleteRange removes the keys in [lo, hi) (lo nil = from the first key,
// hi nil = to the end). It is logged as one operation; if no key is in the
// range nothing is logged.
func (t *Txn) DeleteRange(lo, hi []byte) {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.usable() {
		return
	}
	lo, hi = clipBound(lo), clipBound(hi)
	if hi != nil && bytes.Compare(lo, hi) >= 0 {
		return
	}
	var keys [][]byte
	s.t.ascend(lo, true, func(e *entry) bool {
		if hi != nil && bytes.Compare(e.key, hi) >= 0 {
			return false
		}
		keys = append(keys, e.key)
		return true
	})
	if len(keys) == 0 {
		return
	}
	var d int64
	for _, k := range keys {
		old, had := s.t.delete(k)
		if had {
			t.undo = append(t.undo, undo{key: old.key, old: old, had: true})
			d += entrySize(&old)
		}
	}
	s.live -= d
	t.delta -= d
	if len(keys) == 1 {
		t.addOp(op{kind: opDelete, key: keys[0]})
		return
	}
	// Tighten overly long bounds to the deleted span so pure-delete log
	// records cannot amplify disk usage beyond the live bytes removed.
	if len(lo) > len(keys[0]) {
		lo = keys[0]
	}
	o := op{kind: opDelRangeOpen, key: append(make([]byte, 0, len(lo)), lo...)}
	if hi != nil {
		last := keys[len(keys)-1]
		if len(hi) > len(last)+1 {
			h := make([]byte, len(last)+1)
			copy(h, last)
			hi = h
		} else {
			hi = append(make([]byte, 0, len(hi)), hi...)
		}
		o.kind = opDelRange
		o.hi = hi
	}
	t.addOp(o)
}

// clipBound shortens a range bound longer than MaxKeySize to
// MaxKeySize+1 bytes; it orders the same against every valid key.
func clipBound(b []byte) []byte {
	if len(b) > MaxKeySize+1 {
		return b[:MaxKeySize+1]
	}
	return b
}

// Size returns the encoded size of the record Commit would write so far
// (0 when the transaction has no operations).
func (t *Txn) Size() int64 {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.recordSize()
}

func (t *Txn) recordSize() int64 {
	if len(t.ops) == 0 {
		return 0
	}
	return 8 + 1 + t.size
}

// LiveDelta returns the change of LiveBytes caused by this transaction so
// far (may be negative).
func (t *Txn) LiveDelta() int64 {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.delta
}

// HasPut reports whether this transaction contains any Put operation.
func (t *Txn) HasPut() bool {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.putOps > 0
}

// Savepoint records the transaction's state so partial multi-key mutations can
// be undone atomically via Restore without aborting the whole transaction.
type Savepoint struct {
	ops    int
	undo   int
	size   int64
	delta  int64
	putOps int
}

// Savepoint returns a mark that Restore can roll back to.
func (t *Txn) Savepoint() Savepoint {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return Savepoint{ops: len(t.ops), undo: len(t.undo), size: t.size, delta: t.delta, putOps: t.putOps}
}

// Restore undoes every operation recorded after sp.
func (t *Txn) Restore(sp Savepoint) {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.usable() || sp.ops < 0 || sp.undo < 0 || sp.putOps < 0 || sp.ops > len(t.ops) || sp.undo > len(t.undo) || sp.putOps > t.putOps {
		return
	}
	for i := len(t.undo) - 1; i >= sp.undo; i-- {
		u := &t.undo[i]
		if u.had {
			s.t.set(u.old)
		} else {
			s.t.delete(u.key)
		}
	}
	s.live -= t.delta - sp.delta
	clear(t.undo[sp.undo:])
	t.undo = t.undo[:sp.undo]
	clear(t.ops[sp.ops:])
	t.ops = t.ops[:sp.ops]
	t.size = sp.size
	t.delta = sp.delta
	t.putOps = sp.putOps
}

// finish releases the transaction. Caller holds s.mu.
func (t *Txn) finish() {
	t.done = true
	t.ops = nil
	t.undo = nil
	t.putOps = 0
	if !t.s.closed {
		t.s.openTxns--
	}
}

// rollback undoes the transaction's changes. Caller holds s.mu.
func (t *Txn) rollback() {
	s := t.s
	if !s.closed {
		for i := len(t.undo) - 1; i >= 0; i-- {
			u := &t.undo[i]
			if u.had {
				s.t.set(u.old)
			} else {
				s.t.delete(u.key)
			}
		}
		s.live -= t.delta
	}
	t.finish()
}

// Rollback undoes all changes of the transaction. Calling it after Commit
// or Rollback does nothing.
func (t *Txn) Rollback() {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	if t.done {
		return
	}
	t.rollback()
}

// Commit makes the transaction durable by appending one record (and
// fsyncing when sync is set and the store is not NoSync). On any error the
// transaction is rolled back and the error returned. A transaction without
// operations writes nothing. After Commit or Rollback it returns ErrClosed.
func (t *Txn) Commit(sync bool) error {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.done {
		return ErrClosed
	}
	if s.closed {
		t.finish()
		return ErrClosed
	}
	if len(t.ops) == 0 {
		t.finish()
		return nil
	}
	if t.recordSize()-8 > int64(s.opts.MaxRecordSize) {
		t.rollback()
		return ErrTxnTooLarge
	}
	if s.f == nil {
		s.committedLive += t.delta
		t.finish()
		return nil
	}
	if s.broken != nil {
		t.rollback()
		return s.broken
	}
	if err := s.appendTxn(t, sync); err != nil {
		t.rollback()
		return err
	}
	// Committed values now live in the file.
	for i := range t.ops {
		o := &t.ops[i]
		if o.kind != opPut {
			continue
		}
		if e := s.t.get(o.key); e != nil && e.inline && e.off == int64(o.seq) {
			e.inline = false
			e.val = nil
			e.off = o.voff
		}
	}
	s.committedLive += t.delta
	t.finish()
	s.maybeCompact()
	return nil
}

// appendTxn writes t's record at the end of the log. On failure the log is
// truncated back. Caller holds s.mu.
func (s *Store) appendTxn(t *Txn, sync bool) error {
	start := s.size
	w := newRecWriter(s.f, start)
	w.begin()
	w.writeByte(recBatch)
	var tmp [binary.MaxVarintLen64]byte
	for i := range t.ops {
		o := &t.ops[i]
		w.writeByte(o.kind)
		w.write(binary.AppendUvarint(tmp[:0], uint64(len(o.key))))
		w.write(o.key)
		switch o.kind {
		case opPut:
			w.write(binary.AppendUvarint(tmp[:0], uint64(len(o.val))))
			o.voff = w.pos
			w.write(o.val)
		case opDelRange:
			w.write(binary.AppendUvarint(tmp[:0], uint64(len(o.hi))))
			w.write(o.hi)
		}
	}
	end, err := w.end()
	if err == nil && sync && !s.opts.NoSync {
		err = s.f.Sync()
	}
	if err != nil {
		if terr := s.f.Truncate(start); terr != nil {
			s.broken = errorsJoin("kv: log damaged after failed write", err, terr)
		}
		return err
	}
	s.size = end
	if sync {
		s.dirty = false
	} else {
		s.dirty = true
	}
	return nil
}

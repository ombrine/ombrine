package idb

import (
	"bytes"
	"encoding/binary"
	"math"

	"browser/profile/idb/kv"
)

// Key space of a database store:
//
//	0x00                               → schema (JSON)
//	0x01 storeID                       → key generator current number (float64 bits)
//	0x02 storeID encKey                → record value
//	0x03 indexID encIndexKey encPrimKey → "" (index entry)
//
// ids are 8-byte big-endian.
var metaKey = []byte{0x00}

const (
	pfxGen   = 0x01
	pfxData  = 0x02
	pfxIndex = 0x03
)

func idPrefix(tag byte, id int64) []byte {
	b := make([]byte, 9, 32)
	b[0] = tag
	binary.BigEndian.PutUint64(b[1:], uint64(id))
	return b
}

func genKey(store int64) []byte      { return idPrefix(pfxGen, store) }
func dataPrefix(store int64) []byte  { return idPrefix(pfxData, store) }
func indexPrefix(index int64) []byte { return idPrefix(pfxIndex, index) }

func dataKey(store int64, k Key) []byte { return k.AppendEncode(dataPrefix(store)) }

func indexEntry(index int64, ik, pk Key) []byte {
	return pk.AppendEncode(ik.AppendEncode(indexPrefix(index)))
}

// splitIndexEntry decodes an index entry key (after its 9-byte prefix).
func splitIndexEntry(b []byte) (ik, pk Key, ok bool) {
	if len(b) < 9 {
		return Key{}, Key{}, false
	}
	b = b[9:]
	ik, n, err := DecodeKey(b)
	if err != nil {
		return Key{}, Key{}, false
	}
	pk, m, err := DecodeKey(b[n:])
	if err != nil || n+m != len(b) {
		return Key{}, Key{}, false
	}
	return ik, pk, true
}

func decodeDataKey(b []byte) (Key, bool) {
	if len(b) < 9 {
		return Key{}, false
	}
	k, n, err := DecodeKey(b[9:])
	return k, err == nil && n == len(b)-9
}

// MaxKeyGenerator is the largest key a key generator produces (2^53).
const MaxKeyGenerator = 1 << 53

// nextGen returns n+1 for a key generator value, saturating past 2^53
// (where float64 can no longer represent n+1) so the generator reports
// exhaustion.
func nextGen(n float64) float64 {
	if n >= MaxKeyGenerator {
		return MaxKeyGenerator + 2
	}
	return n + 1
}

// Record is a stored record.
type Record struct {
	Key        Key // index key for index sources, else the primary key
	PrimaryKey Key
	Value      []byte // nil for key-only reads
}

// op prologue: lock, check the transaction may run operations.
func (t *Txn) begin(write bool) *Error {
	t.f.lock()
	if t.finished {
		return errorf("TransactionInactiveError", "The transaction has finished.")
	}
	if !t.started || t.kvt == nil || t.d.schema == nil || t.d.store == nil {
		return errorf("UnknownError", "The transaction is not running.")
	}
	if write && t.mode == ReadOnly {
		return errorf("ReadOnlyError", "The transaction is read-only.")
	}
	return nil
}

func (t *Txn) store(id int64) (*StoreMeta, *Error) {
	st := t.d.schema.StoreByID(id)
	if st == nil {
		return nil, errorf("InvalidStateError", "The object store has been deleted.")
	}
	if t.mode != VersionChange && !t.scope[id] {
		return nil, errorf("NotFoundError", "The object store is not in the transaction's scope.")
	}
	return st, nil
}

func (t *Txn) index(storeID, indexID int64) (*StoreMeta, *IndexMeta, *Error) {
	st, err := t.store(storeID)
	if err != nil {
		return nil, nil, err
	}
	ix := st.IndexByID(indexID)
	if ix == nil {
		return nil, nil, errorf("InvalidStateError", "The index has been deleted.")
	}
	return st, ix, nil
}

func (t *Txn) gen(st *StoreMeta) float64 {
	b, ok, _ := t.d.store.Get(genKey(st.ID))
	if !ok || len(b) != 8 {
		return 1
	}
	f := math.Float64frombits(binary.BigEndian.Uint64(b))
	if math.IsNaN(f) || f < 1 {
		return 1
	}
	return f
}

func (t *Txn) setGen(st *StoreMeta, v float64) error {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
	return t.kvt.Put(genKey(st.ID), b[:])
}

func (t *Txn) indexKeys(ix *IndexMeta, value []byte) []Key {
	if t.conn.codec == nil {
		return nil
	}
	return t.conn.codec.ExtractKeys(value, ix.KeyPath, ix.MultiEntry)
}

// Put implements "store a record into an object store". key is nil when
// the caller has none (in-line keys or a key generator). noOverwrite is
// add(). It returns the record's key.
func (t *Txn) Put(storeID int64, value []byte, key *Key, noOverwrite bool) (Key, error) {
	if err := t.begin(true); err != nil {
		t.f.unlock()
		return Key{}, err
	}
	defer t.f.unlock()
	st, err := t.store(storeID)
	if err != nil {
		return Key{}, err
	}
	var k Key
	newGen := -1.0
	if key == nil {
		if !st.AutoIncrement {
			return Key{}, errorf("DataError", "The object store uses out-of-line keys and has no key generator and the key parameter was not provided.")
		}
		cur := t.gen(st)
		if cur > MaxKeyGenerator {
			return Key{}, errorf("ConstraintError", "Unable to generate key: the key generator has reached its maximum value.")
		}
		k = NumberKey(cur)
		newGen = nextGen(cur)
		if !st.KeyPath.IsNone() {
			if t.conn.codec == nil {
				return Key{}, errorf("DataError", "No value codec.")
			}
			v, e := t.conn.codec.InjectKey(value, st.KeyPath, k)
			if e != nil {
				return Key{}, errorf("DataError", "The generated key could not be injected into the value.")
			}
			value = v
		}
	} else {
		k = *key
		if !k.Valid() {
			return Key{}, errorf("DataError", "The parameter is not a valid key.")
		}
		if st.AutoIncrement && k.Type == KeyNumber {
			v := math.Floor(math.Min(k.Num, MaxKeyGenerator))
			if v >= t.gen(st) {
				newGen = nextGen(v)
			}
		}
	}
	dk := dataKey(st.ID, k)
	if len(dk) > kv.MaxKeySize {
		return Key{}, errorf("DataError", "The key is too large.")
	}
	old, exists, _ := t.d.store.Get(dk)
	if exists && noOverwrite {
		return Key{}, errorf("ConstraintError", "Key already exists in the object store.")
	}
	var newIdxKeys [][]byte
	for _, ix := range st.Indexes {
		keys := t.indexKeys(ix, value)
		for _, ik := range keys {
			if !ik.Valid() {
				continue
			}
			ek := indexEntry(ix.ID, ik, k)
			if len(ek) > kv.MaxKeySize {
				return Key{}, errorf("DataError", "The index key is too large.")
			}
			if ix.Unique && t.uniqueConflict(ix, ik, k) {
				return Key{}, errorf("ConstraintError", "Unable to add key to index '"+ix.Name+"': at least one key does not satisfy the uniqueness requirements.")
			}
			newIdxKeys = append(newIdxKeys, ek)
		}
	}
	// Take a savepoint before mutating t.kvt so any error (primary Put,
	// index Put, or key-generator update) rolls back all mutations of this
	// Put atomically, preserving store/index consistency within the txn.
	sp := t.kvt.Savepoint()
	if e := t.kvt.Put(dk, value); e != nil {
		t.kvt.Restore(sp)
		if e == kv.ErrTxnTooLarge {
			return Key{}, errorf("QuotaExceededError", "The transaction is too large: "+e.Error())
		}
		return Key{}, errorf("DataError", "The value is too large to be stored: "+e.Error())
	}
	if exists {
		t.removeIndexEntries(st, k, old)
	}
	for _, ek := range newIdxKeys {
		if e := t.kvt.Put(ek, nil); e != nil {
			t.kvt.Restore(sp)
			if e == kv.ErrTxnTooLarge {
				return Key{}, errorf("QuotaExceededError", "The transaction is too large: "+e.Error())
			}
			return Key{}, errorf("DataError", "The index key could not be stored: "+e.Error())
		}
	}
	if newGen >= 0 {
		if e := t.setGen(st, newGen); e != nil {
			t.kvt.Restore(sp)
			if e == kv.ErrTxnTooLarge {
				return Key{}, errorf("QuotaExceededError", "The transaction is too large: "+e.Error())
			}
			return Key{}, errorf("DataError", "The key generator could not be updated: "+e.Error())
		}
	}
	return k, nil
}

// uniqueConflict reports whether a unique index holds ik for a record
// other than pk.
func (t *Txn) uniqueConflict(ix *IndexMeta, ik, pk Key) bool {
	p := ik.AppendEncode(indexPrefix(ix.ID))
	conflict := false
	t.d.store.Ascend(p, prefixSuccessor(p), func(e []byte) bool {
		_, epk, ok := splitIndexEntry(e)
		if ok && !Equal(epk, pk) {
			conflict = true
			return false
		}
		return true
	})
	return conflict
}

func (t *Txn) removeIndexEntries(st *StoreMeta, pk Key, value []byte) {
	for _, ix := range st.Indexes {
		for _, ik := range t.indexKeys(ix, value) {
			t.kvt.Delete(indexEntry(ix.ID, ik, pk))
		}
	}
}

// populateIndex fills a new index from the store's records (mu held).
func (t *Txn) populateIndex(st *StoreMeta, ix *IndexMeta) error {
	p := dataPrefix(st.ID)
	var keys [][]byte
	t.d.store.Ascend(p, prefixSuccessor(p), func(k []byte) bool {
		keys = append(keys, bytes.Clone(k))
		return true
	})
	for _, dk := range keys {
		pk, ok := decodeDataKey(dk)
		if !ok {
			continue
		}
		v, ok, _ := t.d.store.Get(dk)
		if !ok {
			continue
		}
		for _, ik := range t.indexKeys(ix, v) {
			if !ik.Valid() {
				continue
			}
			ek := indexEntry(ix.ID, ik, pk)
			if len(ek) > kv.MaxKeySize {
				return errorf("DataError", "The index key is too large.")
			}
			if ix.Unique && t.uniqueConflict(ix, ik, pk) {
				return errorf("ConstraintError", "Unable to add key to index '"+ix.Name+"': at least one key does not satisfy the uniqueness requirements.")
			}
			if e := t.kvt.Put(ek, nil); e != nil {
				if e == kv.ErrTxnTooLarge {
					return errorf("QuotaExceededError", "The transaction is too large: "+e.Error())
				}
				return errorf("DataError", "The index key could not be stored: "+e.Error())
			}
		}
	}
	return nil
}

// Delete deletes the records of a store in r.
func (t *Txn) Delete(storeID int64, r *KeyRange) error {
	if err := t.begin(true); err != nil {
		t.f.unlock()
		return err
	}
	defer t.f.unlock()
	st, err := t.store(storeID)
	if err != nil {
		return err
	}
	lo, hi := r.bounds(dataPrefix(st.ID))
	if len(st.Indexes) == 0 {
		t.kvt.DeleteRange(lo, hi)
		return nil
	}
	var keys [][]byte
	t.d.store.Ascend(lo, hi, func(k []byte) bool {
		keys = append(keys, bytes.Clone(k))
		return true
	})
	for _, dk := range keys {
		pk, ok := decodeDataKey(dk)
		if v, has, _ := t.d.store.Get(dk); has && ok {
			t.removeIndexEntries(st, pk, v)
		}
		t.kvt.Delete(dk)
	}
	return nil
}

// Clear deletes every record of a store (the key generator is kept).
func (t *Txn) Clear(storeID int64) error {
	if err := t.begin(true); err != nil {
		t.f.unlock()
		return err
	}
	defer t.f.unlock()
	st, err := t.store(storeID)
	if err != nil {
		return err
	}
	p := dataPrefix(st.ID)
	t.kvt.DeleteRange(p, prefixSuccessor(p))
	for _, ix := range st.Indexes {
		p := indexPrefix(ix.ID)
		t.kvt.DeleteRange(p, prefixSuccessor(p))
	}
	return nil
}

// Source names a store (Index 0) or an index of it.
type Source struct {
	Store int64
	Index int64 // 0: the store itself
}

// Get returns the first record of src in r (Key: the index key for an
// index source). keyOnly skips the value.
func (t *Txn) Get(src Source, r *KeyRange, keyOnly bool) (Record, bool, error) {
	recs, err := t.GetAll(src, r, 1, Next, keyOnly)
	if err != nil || len(recs) == 0 {
		return Record{}, false, err
	}
	return recs[0], true, nil
}

// GetAll returns up to count records (0: all) of src in r in the given
// direction (unique directions return one record per index key: the one
// with the lowest primary key).
func (t *Txn) GetAll(src Source, r *KeyRange, count int, dir Direction, keyOnly bool) ([]Record, error) {
	if err := t.begin(false); err != nil {
		t.f.unlock()
		return nil, err
	}
	defer t.f.unlock()
	if dir != Next {
		return t.getAllCursor(src, r, count, dir, keyOnly)
	}
	st, err := t.store(src.Store)
	if err != nil {
		return nil, err
	}
	var prefix []byte
	if src.Index != 0 {
		ix := st.IndexByID(src.Index)
		if ix == nil {
			return nil, errorf("InvalidStateError", "The index has been deleted.")
		}
		prefix = indexPrefix(ix.ID)
	} else {
		prefix = dataPrefix(st.ID)
	}
	lo, hi := r.bounds(prefix)
	var keys [][]byte
	t.d.store.Ascend(lo, hi, func(k []byte) bool {
		keys = append(keys, bytes.Clone(k))
		return count <= 0 || len(keys) < count
	})
	out := make([]Record, 0, len(keys))
	for _, k := range keys {
		rec, ok := t.record(src, st, k, keyOnly)
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (t *Txn) getAllCursor(src Source, r *KeyRange, count int, dir Direction, keyOnly bool) ([]Record, error) {
	var out []Record
	var pos *Record
	for count <= 0 || len(out) < count {
		rec, ok, err := t.iterate(src, dir, r, pos, 1, nil, nil, keyOnly)
		if err != nil {
			return out, err
		}
		if !ok {
			break
		}
		out = append(out, rec)
		pos = &out[len(out)-1]
	}
	return out, nil
}

// record builds the Record of a store or index entry key.
func (t *Txn) record(src Source, st *StoreMeta, k []byte, keyOnly bool) (Record, bool) {
	var rec Record
	if src.Index != 0 {
		ik, pk, ok := splitIndexEntry(k)
		if !ok {
			return rec, false
		}
		rec.Key, rec.PrimaryKey = ik, pk
		if !keyOnly {
			v, ok, _ := t.d.store.Get(dataKey(st.ID, pk))
			if !ok {
				return rec, false
			}
			rec.Value = v
		}
		return rec, true
	}
	pk, ok := decodeDataKey(k)
	if !ok {
		return rec, false
	}
	rec.Key, rec.PrimaryKey = pk, pk
	if !keyOnly {
		v, ok, _ := t.d.store.Get(k)
		if !ok {
			return rec, false
		}
		rec.Value = v
	}
	return rec, true
}

// Count counts the records of src in r.
func (t *Txn) Count(src Source, r *KeyRange) (int, error) {
	if err := t.begin(false); err != nil {
		t.f.unlock()
		return 0, err
	}
	defer t.f.unlock()
	st, err := t.store(src.Store)
	if err != nil {
		return 0, err
	}
	prefix := dataPrefix(st.ID)
	if src.Index != 0 {
		ix := st.IndexByID(src.Index)
		if ix == nil {
			return 0, errorf("InvalidStateError", "The index has been deleted.")
		}
		prefix = indexPrefix(ix.ID)
	}
	lo, hi := r.bounds(prefix)
	return t.d.store.Count(lo, hi), nil
}

// ---------------------------------------------------------------------------
// Cursors

// Direction is a cursor direction.
type Direction uint8

// Cursor directions.
const (
	Next Direction = iota
	NextUnique
	Prev
	PrevUnique
)

// Iterate implements "iterate a cursor" count times from pos (nil: the
// cursor has no position yet). key (continue(key)) and primaryKey
// (continuePrimaryKey) are optional targets for the first step. It
// returns the new position, or ok=false when the cursor ran out.
func (t *Txn) Iterate(src Source, dir Direction, r *KeyRange, pos *Record, count int, key, primaryKey *Key, keyOnly bool) (Record, bool, error) {
	if err := t.begin(false); err != nil {
		t.f.unlock()
		return Record{}, false, err
	}
	defer t.f.unlock()
	return t.iterate(src, dir, r, pos, count, key, primaryKey, keyOnly)
}

// bound is a byte position with an inclusive flag.
type bound struct {
	b    []byte
	incl bool
}

// maxLower returns the tighter of two lower bounds.
func maxLower(a, b bound) bound {
	switch c := bytes.Compare(a.b, b.b); {
	case c > 0:
		return a
	case c < 0:
		return b
	}
	if !a.incl {
		return a
	}
	return b
}

// minUpper returns the tighter of two upper bounds (nil b: unbounded).
func minUpper(a, b bound) bound {
	if a.b == nil {
		return b
	}
	if b.b == nil {
		return a
	}
	switch c := bytes.Compare(a.b, b.b); {
	case c < 0:
		return a
	case c > 0:
		return b
	}
	if !a.incl {
		return a
	}
	return b
}

func (t *Txn) iterate(src Source, dir Direction, r *KeyRange, pos *Record, count int, key, primaryKey *Key, keyOnly bool) (Record, bool, error) {
	st, err := t.store(src.Store)
	if err != nil {
		return Record{}, false, err
	}
	isIndex := src.Index != 0
	var prefix []byte
	if isIndex {
		ix := st.IndexByID(src.Index)
		if ix == nil {
			return Record{}, false, errorf("InvalidStateError", "The index has been deleted.")
		}
		prefix = indexPrefix(ix.ID)
	} else {
		prefix = dataPrefix(st.ID)
		if dir == NextUnique {
			dir = Next
		} else if dir == PrevUnique {
			dir = Prev
		}
	}
	rlo, rhi := r.bounds(prefix)
	enc := func(k Key) []byte { return k.AppendEncode(bytes.Clone(prefix)) }
	if count < 1 {
		count = 1
	}
	var cur Record
	havePos := pos != nil
	if havePos {
		cur = *pos
	}
	for step := 0; step < count; step++ {
		var found []byte
		switch dir {
		case Next, NextUnique:
			lo := bound{rlo, true}
			if key != nil {
				if primaryKey != nil && isIndex {
					lo = maxLower(lo, bound{primaryKey.AppendEncode(enc(*key)), true})
				} else {
					lo = maxLower(lo, bound{enc(*key), true})
				}
			}
			if havePos {
				switch {
				case dir == NextUnique:
					lo = maxLower(lo, bound{prefixSuccessor(enc(cur.Key)), true})
				case isIndex:
					lo = maxLower(lo, bound{cur.PrimaryKey.AppendEncode(enc(cur.Key)), false})
				default:
					lo = maxLower(lo, bound{enc(cur.Key), false})
				}
			}
			if lo.b == nil {
				return Record{}, false, nil
			}
			k, ok := t.d.store.Ceil(lo.b, lo.incl)
			if !ok || (rhi != nil && bytes.Compare(k, rhi) >= 0) {
				return Record{}, false, nil
			}
			found = k
		case Prev, PrevUnique:
			hi := bound{rhi, false}
			if key != nil {
				if primaryKey != nil && isIndex {
					hi = minUpper(hi, bound{primaryKey.AppendEncode(enc(*key)), true})
				} else {
					hi = minUpper(hi, bound{prefixSuccessor(enc(*key)), false})
				}
			}
			if havePos {
				switch {
				case dir == PrevUnique:
					hi = minUpper(hi, bound{enc(cur.Key), false})
				case isIndex:
					hi = minUpper(hi, bound{cur.PrimaryKey.AppendEncode(enc(cur.Key)), false})
				default:
					hi = minUpper(hi, bound{enc(cur.Key), false})
				}
			}
			if hi.b == nil {
				hi = bound{prefixSuccessor(prefix), false}
			}
			k, ok := t.d.store.Floor(hi.b, hi.incl)
			if !ok || bytes.Compare(k, rlo) < 0 {
				return Record{}, false, nil
			}
			if dir == PrevUnique && isIndex {
				ik, _, ok := splitIndexEntry(k)
				if !ok {
					return Record{}, false, nil
				}
				first, ok := t.d.store.Ceil(enc(ik), true)
				if !ok {
					return Record{}, false, nil
				}
				k = first
			}
			found = k
		}
		rec, ok := t.record(src, st, found, keyOnly || step < count-1)
		if !ok {
			return Record{}, false, nil
		}
		cur, havePos = rec, true
		key, primaryKey = nil, nil
	}
	return cur, true, nil
}

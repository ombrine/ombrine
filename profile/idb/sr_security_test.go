package idb

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"browser/profile/idb/kv"
)

// STG-04: Concurrent uncommitted deletion on store s1 must not allow store s2
// to bypass Quota and commit > Quota bytes on disk.
func TestSRQuotaBypassConcurrentUncommittedDelete(t *testing.T) {
	const quota = 8 << 10
	f := NewFactory(Options{
		Dir:   t.TempDir(),
		Quota: func() int64 { return quota },
		KV:    kv.Options{NoSync: true},
	})
	defer f.Close()

	c := openDB(t, f, "db", 1, func(tx *Txn) {
		if _, err := tx.CreateStore("s1", KeyPath{}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.CreateStore("s2", KeyPath{}, false); err != nil {
			t.Fatal(err)
		}
	})
	defer c.Close()

	s1 := c.Schema().Store("s1").ID
	s2 := c.Schema().Store("s2").ID
	payload := bytes.Repeat([]byte("A"), 6<<10)

	// Fill s1 with 6 KiB (< 8 KiB quota) and commit.
	tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
	k1 := NumberKey(1)
	if _, err := tx0.Put(s1, payload, &k1, false); err != nil {
		t.Fatal(err)
	}
	if err := tx0.Commit(false); err != nil {
		t.Fatal(err)
	}

	// Start tDel on s1 and clear it WITHOUT committing.
	tDel := startTxn(t, c, []string{"s1"}, ReadWrite)
	if err := tDel.Clear(s1); err != nil {
		t.Fatal(err)
	}

	// Concurrently write 6 KiB to disjoint store s2 and try to commit.
	tAdd := startTxn(t, c, []string{"s2"}, ReadWrite)
	if _, err := tAdd.Put(s2, payload, &k1, false); err != nil {
		t.Fatal(err)
	}
	err := tAdd.Commit(false)
	tDel.Abort()

	if err == nil {
		t.Fatalf("quota bypassed via concurrent uncommitted delete! Usage=%d > Quota=%d", f.Usage(), quota)
	}
}

// STG-05: Holding an open ReadOnly txn on s1 must not allow repeated overwrites
// on s2 to grow the on-disk .idb log unboundedly past quota.
func TestSRDiskLogGrowthCompactionSuppression(t *testing.T) {
	dir := t.TempDir()
	const quota = 64 << 10
	f := NewFactory(Options{
		Dir:   dir,
		Quota: func() int64 { return quota },
		KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
	})
	defer f.Close()

	c := openDB(t, f, "db", 1, func(tx *Txn) {
		tx.CreateStore("s1", KeyPath{}, false)
		tx.CreateStore("s2", KeyPath{}, false)
	})
	defer c.Close()
	s2 := c.Schema().Store("s2").ID
	k1 := NumberKey(1)
	val := bytes.Repeat([]byte("X"), 4<<10)

	// Hold a ReadOnly txn open on s1 so openTxns >= 1 suppresses compaction.
	tHold := startTxn(t, c, []string{"s1"}, ReadOnly)
	defer tHold.Abort()

	// Commit 300 overwrites of the same key on s2 (~1.2 MiB of log records).
	rejected := false
	for range 300 {
		tx := startTxn(t, c, []string{"s2"}, ReadWrite)
		_, err := tx.Put(s2, val, &k1, false)
		if err == nil {
			err = tx.Commit(false)
		} else {
			tx.Abort()
		}
		if err != nil {
			rejected = true
			break
		}
	}
	path := filepath.Join(dir, fileName("db"))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !rejected && fi.Size() > 8*quota {
		t.Fatalf("unbounded log growth while ReadOnly txn held: file size %d bytes (quota %d)", fi.Size(), quota)
	}
}

// STG-06: Repeated Put to the same key in one uncommitted txn must enforce
// MaxRecordSize before Commit instead of buffering unboundedly in RAM.
func TestSRUnboundedInMemoryTxnBuffering(t *testing.T) {
	f := NewFactory(Options{
		KV: kv.Options{MaxRecordSize: 16 << 10, MaxValueSize: 8 << 10},
	})
	defer f.Close()
	c := openDB(t, f, "db", 1, func(tx *Txn) {
		tx.CreateStore("s", KeyPath{}, false)
	})
	defer c.Close()
	sid := c.Schema().Store("s").ID
	k1 := NumberKey(1)
	val := bytes.Repeat([]byte("M"), 4<<10)

	tx := startTxn(t, c, []string{"s"}, ReadWrite)
	defer tx.Abort()
	var failed bool
	for range 50 {
		if _, err := tx.Put(sid, val, &k1, false); err != nil {
			failed = true
			break
		}
	}
	if !failed {
		t.Fatal("50 x 4 KiB Puts in one uncommitted txn succeeded despite MaxRecordSize=16 KiB")
	}
}

type simpleCodec struct{}

func (simpleCodec) ExtractKeys(value []byte, kp KeyPath, multiEntry bool) []Key {
	if kp.Kind == KeyPathString && len(kp.Paths) == 1 && kp.Paths[0] == "idx" {
		return []Key{StrKey(string(value))}
	}
	return nil
}
func (simpleCodec) InjectKey(value []byte, kp KeyPath, key Key) ([]byte, error) { return value, nil }

// STG-19: Failed Put overwrite must not strip existing index entries, and
// oversized index entries (> kv.MaxKeySize) must not be silently dropped.
func TestSRPutFailedOverwritePreservesIndexAndRejectsOversizedIndexKey(t *testing.T) {
	f := NewFactory(Options{KV: kv.Options{MaxValueSize: 1 << 20}})
	defer f.Close()

	var c *Conn
	done := make(chan struct{})
	req := f.Open("db", 1, simpleCodec{}, RequestCallbacks{
		Upgrade: func(conn *Conn, tx *Txn, _ uint64) {
			st, err := tx.CreateStore("s", KeyPath{}, false)
			if err != nil {
				t.Error(err)
			}
			if _, err := tx.CreateIndex(st.ID, "by_idx", StringPath("idx"), true, false); err != nil {
				t.Error(err)
			}
			if err := tx.Commit(false); err != nil {
				t.Error(err)
			}
			c = conn
			close(done)
		},
		Success: func(conn *Conn, _ uint64) { c = conn; close(done) },
		Error:   func(err *Error) { t.Error(err); close(done) },
	}, ConnCallbacks{})
	<-done
	req.Done()
	defer c.Close()
	st := c.Schema().Store("s")
	ix := st.Index("by_idx")

	// 1) Insert k=1 with idx="alpha".
	tx1 := startTxn(t, c, []string{"s"}, ReadWrite)
	k1 := NumberKey(1)
	if _, err := tx1.Put(st.ID, []byte("alpha"), &k1, false); err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit(false); err != nil {
		t.Fatal(err)
	}

	// 2) Attempt overwrite of k=1 with >MaxValueSize, ignore error (preventDefault), commit.
	tx2 := startTxn(t, c, []string{"s"}, ReadWrite)
	big := bytes.Repeat([]byte("Z"), (1<<20)+100)
	if _, err := tx2.Put(st.ID, big, &k1, false); err == nil {
		t.Fatal("expected Put with >MaxValueSize to fail")
	}
	if err := tx2.Commit(false); err != nil {
		t.Fatal(err)
	}

	// Index entry for "alpha" MUST still exist!
	tx3 := startTxn(t, c, []string{"s"}, ReadOnly)
	rec, ok, err := tx3.Get(Source{Store: st.ID, Index: ix.ID}, OnlyRange(StrKey("alpha")), false)
	tx3.Abort()
	if err != nil || !ok || !Equal(rec.PrimaryKey, k1) {
		t.Fatalf("failed Put overwrite destroyed existing index entry: ok=%v err=%v", ok, err)
	}

	// 3) Oversized index entry (600 KiB pk + 600 KiB index key > 1 MiB MaxKeySize) must fail Put.
	tx4 := startTxn(t, c, []string{"s"}, ReadWrite)
	defer tx4.Abort()
	bigPK := BinaryKey(bytes.Repeat([]byte("P"), 600<<10))
	bigVal := bytes.Repeat([]byte("I"), 300<<10) // 300 KiB UTF-8 -> 600 KiB UTF-16BE encoded index key
	if _, err := tx4.Put(st.ID, bigVal, &bigPK, false); err == nil {
		t.Fatal("Put succeeded while silently dropping oversized index entry (> kv.MaxKeySize)")
	}
}

// STG-20: DeleteAll must remove .compact-* files, unblock queued requests, and
// Close must prevent post-close disk deletes/writes from late callbacks.
func TestSRDeleteAllAndCloseLifecycle(t *testing.T) {
	dir := t.TempDir()
	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	c := openDB(t, f, "db", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, false) })

	// Plant a leftover .compact-* temp file from a simulated crash.
	compactLeftover := filepath.Join(dir, "."+fileName("db")+".compact-deadbeef01234567")
	if err := os.WriteFile(compactLeftover, []byte("secret-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Queue an upgrade request that enters reqWaitClose.
	acked := make(chan struct{})
	upgradeDone := make(chan string, 1)
	c.cb.VersionChange = func(_, _ uint64, _ bool, ack func()) {
		ack()
		close(acked)
	}
	f.Open("db", 2, nil, RequestCallbacks{
		Upgrade: func(c2 *Conn, tx *Txn, _ uint64) { tx.Abort(); c2.Close(); upgradeDone <- "upgrade" },
		Success: func(c2 *Conn, _ uint64) { c2.Close(); upgradeDone <- "success" },
		Error:   func(err *Error) { upgradeDone <- err.Name },
	}, ConnCallbacks{})
	<-acked

	// DeleteAll while upgrade request is in reqWaitClose.
	f.DeleteAll()

	if _, err := os.Stat(compactLeftover); !os.IsNotExist(err) {
		t.Fatalf("DeleteAll left .compact-* file behind: %v", err)
	}
	select {
	case <-upgradeDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DeleteAll left queued reqWaitClose request wedged forever")
	}

	// Close() vs late versionchange ack() on DeleteDatabase must not delete disk file.
	dir2 := t.TempDir()
	f2 := NewFactory(Options{Dir: dir2, KV: kv.Options{NoSync: true}})
	c2 := openDB(t, f2, "keep", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, false) })
	ackCh := make(chan func(), 1)
	c2.cb.VersionChange = func(_, _ uint64, _ bool, ack func()) { ackCh <- ack }
	delCalled := make(chan struct{}, 1)
	f2.DeleteDatabase("keep", RequestCallbacks{
		Success: func(*Conn, uint64) { delCalled <- struct{}{} },
		Error:   func(*Error) {},
	})
	lateAck := <-ackCh
	f2.Close()
	lateAck()
	if _, err := os.Stat(filepath.Join(dir2, fileName("keep"))); err != nil {
		t.Fatalf("late ack() after Factory.Close() deleted database file on disk: %v", err)
	}
	select {
	case <-delCalled:
		t.Fatal("DeleteDatabase Success callback fired after Factory.Close()")
	default:
	}
}

// STG-22: Depth-65 array keys must be rejected by Key.Valid() and Txn.Put(),
// and unmarshalSchema must reject zero/duplicate IDs and bad Next*ID.
func TestSRKeyDepthAndSchemaValidation(t *testing.T) {
	k := NumberKey(1)
	for range MaxKeyDepth + 1 {
		k = ArrayKey([]Key{k})
	}
	if k.Valid() {
		t.Fatal("depth-65 key reported Valid() == true")
	}

	f := NewFactory(Options{})
	defer f.Close()
	c := openDB(t, f, "db", 1, func(tx *Txn) { tx.CreateStore("s", KeyPath{}, false) })
	defer c.Close()
	sid := c.Schema().Store("s").ID
	tx := startTxn(t, c, []string{"s"}, ReadWrite)
	defer tx.Abort()
	if _, err := tx.Put(sid, []byte("v"), &k, false); err == nil {
		t.Fatal("Txn.Put accepted depth-65 key (which DecodeKey cannot read back)")
	}

	// Crafted schema with ix.ID == 0 (would read object store instead of index).
	badSchemas := []Schema{
		{Name: "a", Version: 1, NextStoreID: 2, NextIndexID: 2, Stores: []*StoreMeta{
			{ID: 1, Name: "s", Indexes: []*IndexMeta{{ID: 0, Name: "i", KeyPath: StringPath("x")}}},
		}},
		{Name: "a", Version: 1, NextStoreID: 1, NextIndexID: 1, Stores: []*StoreMeta{
			{ID: 1, Name: "s"},
		}},
		{Name: "a", Version: 1, NextStoreID: 3, NextIndexID: 1, Stores: []*StoreMeta{
			{ID: 1, Name: "s"}, {ID: 1, Name: "s2"},
		}},
	}
	for i, bs := range badSchemas {
		b, _ := json.Marshal(bs)
		if _, ok := unmarshalSchema(b); ok {
			t.Errorf("unmarshalSchema accepted invalid schema case %d", i)
		}
	}
}

// Helpers local to this test file.
func openDB(t *testing.T, f *Factory, name string, ver uint64, up func(*Txn)) *Conn {
	t.Helper()
	var c *Conn
	done := make(chan struct{})
	req := f.Open(name, ver, nil, RequestCallbacks{
		Upgrade: func(conn *Conn, tx *Txn, _ uint64) {
			if up != nil {
				up(tx)
			}
			if err := tx.Commit(false); err != nil {
				t.Errorf("upgrade commit: %v", err)
			}
			c = conn
			close(done)
		},
		Success: func(conn *Conn, _ uint64) { c = conn; close(done) },
		Error:   func(err *Error) { t.Errorf("open error: %v", err); close(done) },
	}, ConnCallbacks{})
	<-done
	req.Done()
	if c == nil {
		t.Fatalf("failed to open db %q", name)
	}
	return c
}

func startTxn(t *testing.T, c *Conn, stores []string, mode Mode) *Txn {
	t.Helper()
	ready := make(chan struct{})
	tx, err := c.Transaction(stores, mode, func() { close(ready) })
	if err != nil {
		t.Fatal(err)
	}
	<-ready
	return tx
}

// Sequential overwrites near quota with no other open transactions must succeed
// (and compact) instead of failing with a spurious QuotaExceededError.
func TestSRNormalOverwriteUnderQuotaSucceeds(t *testing.T) {
	const quota = 128 << 10
	f := NewFactory(Options{
		Dir:   t.TempDir(),
		Quota: func() int64 { return quota },
		KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
	})
	defer f.Close()

	c := openDB(t, f, "db", 1, func(tx *Txn) {
		if _, err := tx.CreateStore("s", KeyPath{}, false); err != nil {
			t.Fatal(err)
		}
	})
	defer c.Close()

	sid := c.Schema().Store("s").ID
	k1 := NumberKey(1)
	val := bytes.Repeat([]byte("A"), 115<<10)

	for i := range 6 {
		tx := startTxn(t, c, []string{"s"}, ReadWrite)
		if _, err := tx.Put(sid, val, &k1, false); err != nil {
			tx.Abort()
			t.Fatalf("overwrite %d Put failed: %v", i, err)
		}
		if err := tx.Commit(false); err != nil {
			t.Fatalf("overwrite %d Commit failed spuriously: %v", i, err)
		}
	}
}

// Shrinking Delete and Clear transactions must never be rejected by diskLimit
// even when on-disk log size is right at diskLimit.
func TestSRDeleteAndClearNotWedgedAtDiskLimit(t *testing.T) {
	const quota = 64 << 10
	f := NewFactory(Options{
		Dir:   t.TempDir(),
		Quota: func() int64 { return quota },
		KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
	})
	defer f.Close()

	var c *Conn
	done := make(chan struct{})
	req := f.Open("db", 1, simpleCodec{}, RequestCallbacks{
		Upgrade: func(conn *Conn, tx *Txn, _ uint64) {
			st1, _ := tx.CreateStore("s1", KeyPath{}, false)
			tx.CreateStore("s2", KeyPath{}, false)
			tx.CreateIndex(st1.ID, "by_idx", StringPath("idx"), false, false)
			if err := tx.Commit(false); err != nil {
				t.Error(err)
			}
			c = conn
			close(done)
		},
		Success: func(conn *Conn, _ uint64) { c = conn; close(done) },
		Error:   func(err *Error) { t.Error(err); close(done) },
	}, ConnCallbacks{})
	<-done
	req.Done()
	defer c.Close()

	s1 := c.Schema().Store("s1").ID
	// Populate 12 indexed records (~12 KiB total).
	tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
	for i := range 12 {
		k := NumberKey(float64(i + 1))
		v := bytes.Repeat([]byte{byte('a' + i)}, 1024)
		if _, err := tx0.Put(s1, v, &k, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx0.Commit(false); err != nil {
		t.Fatal(err)
	}

	// Hold a ReadOnly txn on s2 so compaction is suppressed, then overwrite one
	// record on s1 until FileSize is within <1 KiB of diskLimit (128 KiB).
	tHold := startTxn(t, c, []string{"s2"}, ReadOnly)
	defer tHold.Abort()
	k1 := NumberKey(1)
	for range 200 {
		tx := startTxn(t, c, []string{"s1"}, ReadWrite)
		_, err := tx.Put(s1, bytes.Repeat([]byte("a"), 1024), &k1, false)
		if err == nil {
			err = tx.Commit(false)
		} else {
			tx.Abort()
		}
		if err != nil {
			break
		}
	}
	// Pad close to diskLimit with smaller overwrites so a multi-key Delete record
	// exceeds diskLimit - FileSize.
	for range 32 {
		tx := startTxn(t, c, []string{"s1"}, ReadWrite)
		_, err := tx.Put(s1, bytes.Repeat([]byte("a"), 128), &k1, false)
		if err == nil {
			err = tx.Commit(false)
		} else {
			tx.Abort()
		}
		if err != nil {
			break
		}
	}

	// Deleting indexed records shrinks live usage (delta < 0) and must succeed.
	txDel := startTxn(t, c, []string{"s1"}, ReadWrite)
	lo, hi := NumberKey(1), NumberKey(12)
	if err := txDel.Delete(s1, &KeyRange{Lower: &lo, Upper: &hi}); err != nil {
		t.Fatal(err)
	}
	if err := txDel.Commit(false); err != nil {
		t.Fatalf("shrinking Delete wedged at diskLimit: %v", err)
	}

	// Clear must also succeed.
	txClr := startTxn(t, c, []string{"s1"}, ReadWrite)
	if err := txClr.Clear(s1); err != nil {
		t.Fatal(err)
	}
	if err := txClr.Commit(false); err != nil {
		t.Fatalf("Clear wedged at diskLimit: %v", err)
	}
}

type multiCodec struct{}

func (multiCodec) ExtractKeys(value []byte, kp KeyPath, multiEntry bool) []Key {
	if kp.Kind == KeyPathString && len(kp.Paths) == 1 && kp.Paths[0] == "tags" && multiEntry {
		parts := bytes.Split(value, []byte(","))
		out := make([]Key, 0, len(parts))
		for _, p := range parts {
			out = append(out, StrKey(string(p)))
		}
		return out
	}
	return nil
}
func (multiCodec) InjectKey(value []byte, kp KeyPath, key Key) ([]byte, error) { return value, nil }

// If Txn.Put fails while writing index entries (e.g. kv.ErrTxnTooLarge), all
// mutations of that Put (primary record overwrite, old index deletions, partial
// new index puts) must be rolled back atomically.
func TestSRPutIndexWriteFailureAtomic(t *testing.T) {
	// MaxRecordSize=2048 -> Put hard cap is 4096 bytes.
	f := NewFactory(Options{KV: kv.Options{MaxRecordSize: 2048, MaxValueSize: 2048}})
	defer f.Close()

	var c *Conn
	done := make(chan struct{})
	req := f.Open("db", 1, multiCodec{}, RequestCallbacks{
		Upgrade: func(conn *Conn, tx *Txn, _ uint64) {
			st, err := tx.CreateStore("s", KeyPath{}, false)
			if err != nil {
				t.Error(err)
			}
			if _, err := tx.CreateIndex(st.ID, "by_tags", StringPath("tags"), false, true); err != nil {
				t.Error(err)
			}
			if err := tx.Commit(false); err != nil {
				t.Error(err)
			}
			c = conn
			close(done)
		},
		Success: func(conn *Conn, _ uint64) { c = conn; close(done) },
		Error:   func(err *Error) { t.Error(err); close(done) },
	}, ConnCallbacks{})
	<-done
	req.Done()
	defer c.Close()

	st := c.Schema().Store("s")
	ix := st.Index("by_tags")
	k1 := NumberKey(1)

	tx1 := startTxn(t, c, []string{"s"}, ReadWrite)
	if _, err := tx1.Put(st.ID, []byte("oldtag"), &k1, false); err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit(false); err != nil {
		t.Fatal(err)
	}

	// Build a value with 50 tags: primary Put (~1.6 KiB < 2 KiB MaxValueSize)
	// succeeds, old index entry is deleted, and writing the 50 index entries
	// (~4.2 KiB) exceeds the kv.Txn buffer cap (2*MaxRecordSize = 4096) mid-loop.
	tx2 := startTxn(t, c, []string{"s"}, ReadWrite)
	var tags [][]byte
	for i := range 50 {
		tags = append(tags, []byte("newtag"+strconv.Itoa(i)+string(bytes.Repeat([]byte("z"), 22))))
	}
	newVal := bytes.Join(tags, []byte(","))
	if _, err := tx2.Put(st.ID, newVal, &k1, false); err == nil {
		tx2.Abort()
		t.Fatal("expected Put to fail with QuotaExceededError while writing index entries")
	}

	// Inside the SAME transaction, primary record and old index entry must be intact
	// and no partial new index entries may be visible.
	rec, ok, err := tx2.Get(Source{Store: st.ID}, OnlyRange(k1), false)
	if err != nil || !ok || string(rec.Value) != "oldtag" {
		tx2.Abort()
		t.Fatalf("failed Put mutated primary record: ok=%v val=%q err=%v", ok, string(rec.Value), err)
	}
	irec, iok, ierr := tx2.Get(Source{Store: st.ID, Index: ix.ID}, OnlyRange(StrKey("oldtag")), false)
	if ierr != nil || !iok || !Equal(irec.PrimaryKey, k1) {
		tx2.Abort()
		t.Fatalf("failed Put deleted old index entry: ok=%v err=%v", iok, ierr)
	}
	if _, newOk, _ := tx2.Get(Source{Store: st.ID, Index: ix.ID}, OnlyRange(StrKey(string(tags[0]))), false); newOk {
		tx2.Abort()
		t.Fatal("failed Put leaked partial new index entry")
	}
	if err := tx2.Commit(false); err != nil {
		t.Fatalf("Commit after rolled-back Put failed: %v", err)
	}
}

// Schema.AddIndex must enforce the same total-index cap across all stores that
// unmarshalSchema enforces on reload.
func TestSRSchemaTotalIndexesCapMatchesUnmarshal(t *testing.T) {
	half := maxSchemaStores / 2
	st1 := &StoreMeta{ID: 1, Name: "s1", Indexes: make([]*IndexMeta, half)}
	st2 := &StoreMeta{ID: 2, Name: "s2", Indexes: make([]*IndexMeta, half)}
	var nextIdx int64 = 1
	for i := range half {
		st1.Indexes[i] = &IndexMeta{ID: nextIdx, Name: "i" + strconv.Itoa(i), KeyPath: StringPath("a")}
		nextIdx++
		st2.Indexes[i] = &IndexMeta{ID: nextIdx, Name: "i" + strconv.Itoa(i), KeyPath: StringPath("a")}
		nextIdx++
	}
	s := &Schema{Name: "db", Version: 1, NextStoreID: 3, NextIndexID: nextIdx, Stores: []*StoreMeta{st1, st2}}
	if _, _, err := s.AddIndex(st2.ID, "overflow", StringPath("a"), false, false); err == nil {
		t.Fatal("Schema.AddIndex allowed > maxSchemaStores total indexes across stores (would fail unmarshalSchema on reload)")
	}
	if _, ok := unmarshalSchema(s.marshal()); !ok {
		t.Fatal("valid schema at total-index cap failed unmarshalSchema")
	}
}

// Shrinking transactions that perform Put operations (delta < 0) must still be
// bounded by diskLimit when compaction is suppressed, and pure DeleteRange
// calls with oversized bounds must not amplify log size beyond deleted data.
func TestSRDiskLogGrowthDeltaNegativeBypass(t *testing.T) {
	t.Run("put_amplified_shrink", func(t *testing.T) {
		dir := t.TempDir()
		const quota = 64 << 10
		const diskLimit = 2 * quota
		f := NewFactory(Options{
			Dir:   dir,
			Quota: func() int64 { return quota },
			KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
		})
		defer f.Close()

		c := openDB(t, f, "db", 1, func(tx *Txn) {
			tx.CreateStore("s1", KeyPath{}, false)
			tx.CreateStore("s2", KeyPath{}, false)
		})
		defer c.Close()

		s1 := c.Schema().Store("s1").ID
		k1 := NumberKey(1)
		valLen := 32 << 10
		tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
		if _, err := tx0.Put(s1, bytes.Repeat([]byte("A"), valLen), &k1, false); err != nil {
			t.Fatal(err)
		}
		if err := tx0.Commit(false); err != nil {
			t.Fatal(err)
		}

		// Hold a ReadOnly txn on s2 so compaction is suppressed.
		tHold := startTxn(t, c, []string{"s2"}, ReadOnly)
		defer tHold.Abort()

		rejected := false
		for i := range 20 {
			tx := startTxn(t, c, []string{"s1"}, ReadWrite)
			var err error
			for range 16 {
				if _, err = tx.Put(s1, bytes.Repeat([]byte("B"), valLen), &k1, false); err != nil {
					break
				}
			}
			if err == nil {
				valLen--
				_, err = tx.Put(s1, bytes.Repeat([]byte("C"), valLen), &k1, false)
			}
			if err == nil {
				err = tx.Commit(false)
			} else {
				tx.Abort()
			}
			if err != nil {
				var idbErr *Error
				if !asIDBError(err, &idbErr) || idbErr.Name != "QuotaExceededError" {
					t.Fatalf("round %d: expected QuotaExceededError, got %v", i, err)
				}
				rejected = true
				break
			}
		}
		fi, err := os.Stat(filepath.Join(dir, fileName("db")))
		if err != nil {
			t.Fatal(err)
		}
		if !rejected {
			t.Fatalf("delta < 0 Put-amplified shrink bypassed diskLimit: file size %d bytes (diskLimit %d)", fi.Size(), diskLimit)
		}
		if fi.Size() > diskLimit {
			t.Fatalf("file size %d exceeded diskLimit %d", fi.Size(), diskLimit)
		}
	})

	t.Run("one_byte_shrink_loop", func(t *testing.T) {
		dir := t.TempDir()
		const quota = 64 << 10
		const diskLimit = 2 * quota
		f := NewFactory(Options{
			Dir:   dir,
			Quota: func() int64 { return quota },
			KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
		})
		defer f.Close()

		c := openDB(t, f, "db", 1, func(tx *Txn) {
			tx.CreateStore("s1", KeyPath{}, false)
			tx.CreateStore("s2", KeyPath{}, false)
		})
		defer c.Close()

		s1 := c.Schema().Store("s1").ID
		k1 := NumberKey(1)
		valLen := 32 << 10
		tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
		if _, err := tx0.Put(s1, bytes.Repeat([]byte("A"), valLen), &k1, false); err != nil {
			t.Fatal(err)
		}
		if err := tx0.Commit(false); err != nil {
			t.Fatal(err)
		}

		tHold := startTxn(t, c, []string{"s2"}, ReadOnly)
		defer tHold.Abort()

		rejected := false
		for range 20 {
			valLen--
			tx := startTxn(t, c, []string{"s1"}, ReadWrite)
			_, err := tx.Put(s1, bytes.Repeat([]byte("D"), valLen), &k1, false)
			if err == nil {
				err = tx.Commit(false)
			} else {
				tx.Abort()
			}
			if err != nil {
				var idbErr *Error
				if !asIDBError(err, &idbErr) || idbErr.Name != "QuotaExceededError" {
					t.Fatalf("expected QuotaExceededError, got %v", err)
				}
				rejected = true
				break
			}
		}
		fi, err := os.Stat(filepath.Join(dir, fileName("db")))
		if err != nil {
			t.Fatal(err)
		}
		if !rejected {
			t.Fatalf("1-byte shrink loop bypassed diskLimit: file size %d bytes (diskLimit %d)", fi.Size(), diskLimit)
		}
		if fi.Size() > diskLimit {
			t.Fatalf("file size %d exceeded diskLimit %d", fi.Size(), diskLimit)
		}
	})

	t.Run("huge_keyrange_delete_bounded", func(t *testing.T) {
		dir := t.TempDir()
		const quota = 64 << 10
		const diskLimit = 2 * quota
		f := NewFactory(Options{
			Dir:   dir,
			Quota: func() int64 { return quota },
			KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
		})
		defer f.Close()

		c := openDB(t, f, "db", 1, func(tx *Txn) {
			tx.CreateStore("s1", KeyPath{}, false)
			tx.CreateStore("s2", KeyPath{}, false)
		})
		defer c.Close()

		s1 := c.Schema().Store("s1").ID
		tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
		for i := range 20 {
			k := BinaryKey([]byte{byte(i*2 + 1)})
			if _, err := tx0.Put(s1, []byte("tiny"), &k, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx0.Commit(false); err != nil {
			t.Fatal(err)
		}

		tHold := startTxn(t, c, []string{"s2"}, ReadOnly)
		defer tHold.Abort()

		pad := bytes.Repeat([]byte{0x7f}, 128<<10)
		for i := range 20 {
			lo := BinaryKey(append([]byte{byte(i * 2)}, pad...))
			hi := BinaryKey(append([]byte{byte(i*2 + 2)}, pad...))
			tx := startTxn(t, c, []string{"s1"}, ReadWrite)
			if err := tx.Delete(s1, &KeyRange{Lower: &lo, Upper: &hi}); err != nil {
				tx.Abort()
				t.Fatal(err)
			}
			if err := tx.Commit(false); err != nil {
				t.Fatalf("pure delete %d failed: %v", i, err)
			}
		}
		fi, err := os.Stat(filepath.Join(dir, fileName("db")))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() > diskLimit {
			t.Fatalf("pure DeleteRange with oversized bounds grew log to %d bytes (diskLimit %d)", fi.Size(), diskLimit)
		}
	})

	t.Run("normal_shrinking_overwrite_succeeds", func(t *testing.T) {
		const quota = 128 << 10
		f := NewFactory(Options{
			Dir:   t.TempDir(),
			Quota: func() int64 { return quota },
			KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10},
		})
		defer f.Close()

		c := openDB(t, f, "db", 1, func(tx *Txn) {
			tx.CreateStore("s", KeyPath{}, false)
		})
		defer c.Close()

		sid := c.Schema().Store("s").ID
		k1 := NumberKey(1)
		valLen := 115 << 10
		for i := range 6 {
			tx := startTxn(t, c, []string{"s"}, ReadWrite)
			if _, err := tx.Put(sid, bytes.Repeat([]byte("S"), valLen-i), &k1, false); err != nil {
				tx.Abort()
				t.Fatalf("shrinking overwrite %d Put failed: %v", i, err)
			}
			if err := tx.Commit(false); err != nil {
				t.Fatalf("shrinking overwrite %d Commit failed spuriously: %v", i, err)
			}
		}
	})

	t.Run("delete_after_rolled_back_put_not_wedged", func(t *testing.T) {
		const quota = 64 << 10
		f := NewFactory(Options{
			Dir:   t.TempDir(),
			Quota: func() int64 { return quota },
			KV:    kv.Options{NoSync: true, CompactMinBytes: 4 << 10, MaxRecordSize: 3072, MaxValueSize: 2048},
		})
		defer f.Close()

		var c *Conn
		done := make(chan struct{})
		req := f.Open("db", 1, multiCodec{}, RequestCallbacks{
			Upgrade: func(conn *Conn, tx *Txn, _ uint64) {
				st, _ := tx.CreateStore("s1", KeyPath{}, false)
				tx.CreateStore("s2", KeyPath{}, false)
				tx.CreateIndex(st.ID, "by_tags", StringPath("tags"), false, true)
				if err := tx.Commit(false); err != nil {
					t.Error(err)
				}
				c = conn
				close(done)
			},
			Success: func(conn *Conn, _ uint64) { c = conn; close(done) },
			Error:   func(err *Error) { t.Error(err); close(done) },
		}, ConnCallbacks{})
		<-done
		req.Done()
		defer c.Close()

		s1 := c.Schema().Store("s1").ID
		// Populate 10 indexed records so deleting them emits a record > 1 KiB.
		tx0 := startTxn(t, c, []string{"s1"}, ReadWrite)
		for i := range 10 {
			k := NumberKey(float64(i + 1))
			v := bytes.Repeat([]byte{byte('a' + i)}, 64)
			if _, err := tx0.Put(s1, v, &k, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx0.Commit(false); err != nil {
			t.Fatal(err)
		}

		// Suppress compaction and fill log to within < 250 bytes of diskLimit (128 KiB).
		tHold := startTxn(t, c, []string{"s2"}, ReadOnly)
		defer tHold.Abort()
		k1 := NumberKey(1)
		for range 200 {
			tx := startTxn(t, c, []string{"s1"}, ReadWrite)
			_, err := tx.Put(s1, bytes.Repeat([]byte("a"), 512), &k1, false)
			if err == nil {
				err = tx.Commit(false)
			} else {
				tx.Abort()
			}
			if err != nil {
				break
			}
		}
		for range 32 {
			tx := startTxn(t, c, []string{"s1"}, ReadWrite)
			_, err := tx.Put(s1, bytes.Repeat([]byte("a"), 32), &k1, false)
			if err == nil {
				err = tx.Commit(false)
			} else {
				tx.Abort()
			}
			if err != nil {
				break
			}
		}

		// Start a ReadWrite txn, trigger a Put failure mid-index-write (Savepoint/
		// Restore clears putOps back to 0), then Delete all 10 records and Commit:
		// must not wedge at diskLimit.
		tx := startTxn(t, c, []string{"s1"}, ReadWrite)
		var tags [][]byte
		for i := range 120 {
			tags = append(tags, []byte("t"+strconv.Itoa(i)+string(bytes.Repeat([]byte("z"), 11))))
		}
		if _, err := tx.Put(s1, bytes.Join(tags, []byte(",")), &k1, false); err == nil {
			tx.Abort()
			t.Fatal("expected Put to fail mid-index-write")
		}
		lo, hi := NumberKey(1), NumberKey(10)
		if err := tx.Delete(s1, &KeyRange{Lower: &lo, Upper: &hi}); err != nil {
			tx.Abort()
			t.Fatal(err)
		}
		if err := tx.Commit(false); err != nil {
			t.Fatalf("pure Delete after rolled-back Put wedged at diskLimit: %v", err)
		}
	})
}

func asIDBError(err error, dst **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*dst = e
	}
	return ok
}

package idb

import (
	"runtime"
	"testing"
	"weak"
)

// TestFinishedRequestsNotRetained: the database outlives the windows
// that use it; a finished open request must not stay in its queue's
// backing array, where it kept its callbacks (and through them a closed
// page) alive (found by cmd/soak).
func TestFinishedRequestsNotRetained(t *testing.T) {
	f := NewFactory(Options{})
	o1 := open(t, f, "d", 1, nil)
	o2 := open(t, f, "d", 2, nil) // queued behind o1's versionchange
	f.lock()
	r := f.dbs["d"].queue[0]
	f.unlock()
	w := weak.Make(r)
	r = nil
	o1.acks[0]()
	o1.conn.Close()
	if !o2.upgraded || o2.finish == nil {
		t.Fatal("upgrade did not proceed after close")
	}
	o2.finish() // o2's connection stays open: the database stays
	for i := 0; i < 20 && w.Value() != nil; i++ {
		runtime.GC()
	}
	if w.Value() != nil {
		t.Error("a finished open request is still reachable (the database's queue keeps it)")
	}
	runtime.KeepAlive(o2)
}

// TestFinishedTxnsNotRetained: a finished transaction must not stay in
// the database's transaction list (its connection's callbacks reach a
// closed page).
func TestFinishedTxnsNotRetained(t *testing.T) {
	f := NewFactory(Options{})
	c := open(t, f, "d", 1, func(tx *Txn) { tx.CreateStore("a", KeyPath{}, false) }).conn
	keep, _ := mustTx(t, c, []string{"a"}, ReadOnly) // keeps the list non-empty
	tx, _ := mustTx(t, c, []string{"a"}, ReadOnly)
	w := weak.Make(tx)
	tx.Commit(false)
	tx = nil
	for i := 0; i < 20 && w.Value() != nil; i++ {
		runtime.GC()
	}
	if w.Value() != nil {
		t.Error("a finished transaction is still reachable (the database's list keeps it)")
	}
	keep.Commit(false)
	c.Close()
}

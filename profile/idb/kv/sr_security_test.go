package kv

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// STG-21: Replaying a valid record containing millions of tiny 2-byte opDelete
// operations must not allocate 36x-72x the file size in a buffered []replayOp slice.
func TestSRReplayMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates 4 MiB test log")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyops.idb")

	// Build a valid 4 MiB record containing ~2 million 2-byte opDelete ops:
	// [recBatch] + 2,000,000 * [opDelete, 0x00 (0-len key)]
	const numOps = 2_000_000
	payload := make([]byte, 1+2*numOps)
	payload[0] = recBatch
	for i := 0; i < numOps; i++ {
		payload[1+2*i] = opDelete
		payload[1+2*i+1] = 0
	}
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(hdr[4:8], crc32.Checksum(payload, crcTable))

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte(fileMagic))
	f.Write(hdr[:])
	f.Write(payload)
	f.Close()
	payload = nil

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	st, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	runtime.ReadMemStats(&m1)
	allocMiB := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	// On unfixed code, 2M * 72B replayOp + slice growth allocates >300 MiB for a 4 MiB log!
	if allocMiB > 40 {
		t.Fatalf("replaying 4 MiB log allocated %d MiB (unbounded replayOp amplification)", allocMiB)
	}
}

// HasPut must track opPut accurately across Savepoint/Restore, and DeleteRange
// with oversized bounds must emit records strictly smaller than the deleted
// live bytes while replaying identically.
func TestSRHasPutSavepointAndDeleteRangeTightBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tight.idb")
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}

	tx := s.Begin()
	if tx.HasPut() {
		t.Fatal("fresh txn reported HasPut() == true")
	}
	sp0 := tx.Savepoint()
	if err := tx.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if !tx.HasPut() {
		t.Fatal("txn after Put reported HasPut() == false")
	}
	tx.Restore(sp0)
	if tx.HasPut() {
		t.Fatal("txn after Restore(sp0) still reported HasPut() == true")
	}

	for _, k := range []string{"a", "b1", "b2", "c"} {
		if err := tx.Put([]byte(k), []byte("val")); err != nil {
			t.Fatal(err)
		}
	}
	sp1 := tx.Savepoint()
	if err := tx.Put([]byte("tmp"), []byte("tmp")); err != nil {
		t.Fatal(err)
	}
	tx.Restore(sp1)
	if !tx.HasPut() {
		t.Fatal("txn after Restore(sp1) lost HasPut() == true")
	}
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}
	if tx.HasPut() {
		t.Fatal("committed txn still reported HasPut() == true")
	}

	// Single-key DeleteRange with 1 MiB bounds must emit a tiny opDelete.
	txDel1 := s.Begin()
	lo1 := append([]byte("a"), bytes.Repeat([]byte{0xff}, MaxKeySize-1)...)
	hi1 := append([]byte("b1"), bytes.Repeat([]byte{0xff}, MaxKeySize-2)...)
	txDel1.DeleteRange(lo1, hi1) // deletes only "b1"
	if txDel1.HasPut() {
		t.Fatal("pure DeleteRange reported HasPut() == true")
	}
	if sz, dl := txDel1.Size(), -txDel1.LiveDelta(); sz >= dl {
		t.Fatalf("single-key DeleteRange log size %d >= deleted live bytes %d", sz, dl)
	}
	if err := txDel1.Commit(false); err != nil {
		t.Fatal(err)
	}

	// Multi-key DeleteRange with 1 MiB bounds must tighten bounds and stay < deleted live bytes.
	txDel2 := s.Begin()
	hi2 := append([]byte("c"), bytes.Repeat([]byte{0xff}, MaxKeySize-1)...)
	txDel2.DeleteRange([]byte("a"), hi2) // deletes "a", "b2", "c"
	if txDel2.HasPut() {
		t.Fatal("pure DeleteRange reported HasPut() == true")
	}
	if sz, dl := txDel2.Size(), -txDel2.LiveDelta(); sz >= dl {
		t.Fatalf("multi-key DeleteRange log size %d >= deleted live bytes %d", sz, dl)
	}
	if err := txDel2.Commit(false); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Replay must reproduce the exact empty store cleanly.
	s, err = Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Len() != 0 {
		t.Fatalf("replay left %d keys after tightened DeleteRange", s.Len())
	}
}

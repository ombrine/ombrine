package kv

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

var testOpts = Options{NoSync: true}

// model is the reference implementation.
type model map[string]string

func (m model) clone() model {
	c := make(model, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

func (m model) sorted() []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func (m model) deleteRange(lo, hi []byte) {
	for k := range m {
		if k >= string(lo) && (hi == nil || k < string(hi)) {
			delete(m, k)
		}
	}
}

func randKey(r *rand.Rand) []byte {
	n := r.Intn(4)
	b := make([]byte, n)
	for i := range b {
		b[i] = "abcd\x00\xff"[r.Intn(6)]
	}
	return b
}

func randVal(r *rand.Rand) []byte {
	b := make([]byte, r.Intn(40))
	r.Read(b)
	return b
}

func allKeys(s *Store, lo, hi []byte, desc bool) []string {
	var out []string
	fn := func(k []byte) bool { out = append(out, string(k)); return true }
	if desc {
		s.Descend(lo, hi, fn)
	} else {
		s.Ascend(lo, hi, fn)
	}
	return out
}

func liveOf(m model) int64 {
	var n int64
	for k, v := range m {
		n += int64(len(k) + len(v) + entryOverhead)
	}
	return n
}

// check compares s with m exhaustively plus random probes.
func check(t *testing.T, s *Store, m model, r *rand.Rand) {
	t.Helper()
	keys := m.sorted()
	if s.Len() != len(keys) {
		t.Fatalf("Len %d, want %d", s.Len(), len(keys))
	}
	if got := allKeys(s, nil, nil, false); strings.Join(got, "|") != strings.Join(keys, "|") {
		t.Fatalf("Ascend %q, want %q", got, keys)
	}
	got := allKeys(s, nil, nil, true)
	for i, j := 0, len(got)-1; i < j; i, j = i+1, j-1 {
		got[i], got[j] = got[j], got[i]
	}
	if strings.Join(got, "|") != strings.Join(keys, "|") {
		t.Fatalf("Descend %q, want %q", got, keys)
	}
	for _, k := range keys {
		v, ok, err := s.Get([]byte(k))
		if err != nil || !ok || string(v) != m[k] {
			t.Fatalf("Get(%q) = %q %v %v, want %q", k, v, ok, err, m[k])
		}
	}
	if lb := s.LiveBytes(); lb != liveOf(m) {
		t.Fatalf("LiveBytes %d, want %d", lb, liveOf(m))
	}
	for i := 0; i < 30; i++ {
		var k []byte
		if r.Intn(8) > 0 {
			k = randKey(r)
		}
		incl := r.Intn(2) == 0
		// Ceil
		want, wok := "", false
		for _, kk := range keys {
			if k == nil || kk > string(k) || (incl && kk == string(k)) {
				want, wok = kk, true
				break
			}
		}
		g, gok := s.Ceil(k, incl)
		if gok != wok || string(g) != want {
			t.Fatalf("Ceil(%q,%v) = %q %v, want %q %v", k, incl, g, gok, want, wok)
		}
		want, wok = "", false
		for j := len(keys) - 1; j >= 0; j-- {
			kk := keys[j]
			if k == nil || kk < string(k) || (incl && kk == string(k)) {
				want, wok = kk, true
				break
			}
		}
		g, gok = s.Floor(k, incl)
		if gok != wok || string(g) != want {
			t.Fatalf("Floor(%q,%v) = %q %v, want %q %v", k, incl, g, gok, want, wok)
		}
		// Range queries.
		lo, hi := randKey(r), randKey(r)
		if r.Intn(4) == 0 {
			lo = nil
		}
		if r.Intn(4) == 0 {
			hi = nil
		}
		var wr []string
		for _, kk := range keys {
			if kk >= string(lo) && (hi == nil || kk < string(hi)) {
				wr = append(wr, kk)
			}
		}
		if c := s.Count(lo, hi); c != len(wr) {
			t.Fatalf("Count(%q,%q) = %d, want %d", lo, hi, c, len(wr))
		}
		if g := allKeys(s, lo, hi, false); strings.Join(g, "|") != strings.Join(wr, "|") {
			t.Fatalf("Ascend(%q,%q) = %q, want %q", lo, hi, g, wr)
		}
		gd := allKeys(s, lo, hi, true)
		for i, j := 0, len(gd)-1; i < j; i, j = i+1, j-1 {
			gd[i], gd[j] = gd[j], gd[i]
		}
		if strings.Join(gd, "|") != strings.Join(wr, "|") {
			t.Fatalf("Descend(%q,%q) = %q, want %q", lo, hi, gd, wr)
		}
	}
}

// randomTxn applies random ops to s and m.
func randomTxn(t *testing.T, s *Store, m model, r *rand.Rand, nops int) {
	t.Helper()
	tx := s.Begin()
	before := m.clone()
	for i := 0; i < nops; i++ {
		switch x := r.Intn(10); {
		case x < 6:
			k, v := randKey(r), randVal(r)
			if err := tx.Put(k, v); err != nil {
				t.Fatal(err)
			}
			m[string(k)] = string(v)
		case x < 9:
			k := randKey(r)
			tx.Delete(k)
			delete(m, string(k))
		default:
			lo, hi := randKey(r), randKey(r)
			if r.Intn(3) == 0 {
				hi = nil
			}
			tx.DeleteRange(lo, hi)
			m.deleteRange(lo, hi)
		}
	}
	if d := tx.LiveDelta(); d != liveOf(m)-liveOf(before) {
		t.Fatalf("LiveDelta %d, want %d", d, liveOf(m)-liveOf(before))
	}
	if r.Intn(5) == 0 {
		tx.Rollback()
		for k := range m {
			delete(m, k)
		}
		for k, v := range before {
			m[k] = v
		}
		return
	}
	if err := tx.Commit(r.Intn(2) == 0); err != nil {
		t.Fatal(err)
	}
}

func TestOrderingMemory(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	s := OpenMemory(testOpts)
	m := model{}
	for i := 0; i < 200; i++ {
		randomTxn(t, s, m, r, 1+r.Intn(20))
		check(t, s, m, r)
	}
	if s.FileSize() != 0 || s.Path() != "" {
		t.Fatal("memory store reports a file")
	}
}

func TestOrderingDisk(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	m := model{}
	for i := 0; i < 200; i++ {
		randomTxn(t, s, m, r, 1+r.Intn(20))
		check(t, s, m, r)
		if i%50 == 49 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if s, err = Open(path, testOpts); err != nil {
				t.Fatal(err)
			}
			check(t, s, m, r)
		}
	}
	s.Close()
}

// TestBTreeInvariants exercises the tree directly with many keys.
func TestBTreeInvariants(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	var tr tree
	ref := map[string]bool{}
	for i := 0; i < 40000; i++ {
		k := []byte(fmt.Sprintf("%05d", r.Intn(8000)))
		if r.Intn(3) > 0 {
			_, rep := tr.set(entry{key: k})
			if rep != ref[string(k)] {
				t.Fatal("set replaced mismatch")
			}
			ref[string(k)] = true
		} else {
			_, ok := tr.delete(k)
			if ok != ref[string(k)] {
				t.Fatal("delete mismatch")
			}
			delete(ref, string(k))
		}
		if i%5000 == 0 {
			checkTree(t, &tr)
		}
	}
	checkTree(t, &tr)
	if tr.len() != len(ref) {
		t.Fatalf("len %d want %d", tr.len(), len(ref))
	}
	for k := range ref {
		if tr.get([]byte(k)) == nil {
			t.Fatalf("missing %q", k)
		}
	}
	for k := range ref {
		tr.delete([]byte(k))
	}
	if tr.len() != 0 || tr.root != nil {
		t.Fatal("tree not empty")
	}
}

func checkTree(t *testing.T, tr *tree) {
	t.Helper()
	if tr.root == nil {
		return
	}
	leafDepth := -1
	var prev []byte
	var walk func(n *node, depth int, root bool) int
	walk = func(n *node, depth int, root bool) int {
		if len(n.items) > maxItems || (!root && len(n.items) < minItems) {
			t.Fatalf("node with %d items", len(n.items))
		}
		size := len(n.items)
		if n.children == nil {
			if leafDepth == -1 {
				leafDepth = depth
			} else if leafDepth != depth {
				t.Fatal("unbalanced")
			}
			for _, it := range n.items {
				if prev != nil && bytes.Compare(prev, it.key) >= 0 {
					t.Fatal("order")
				}
				prev = it.key
			}
		} else {
			if len(n.children) != len(n.items)+1 {
				t.Fatal("children count")
			}
			for i, c := range n.children {
				size += walk(c, depth+1, false)
				if i < len(n.items) {
					if prev != nil && bytes.Compare(prev, n.items[i].key) >= 0 {
						t.Fatal("order")
					}
					prev = n.items[i].key
				}
			}
		}
		if size != n.size {
			t.Fatalf("size %d, recorded %d", size, n.size)
		}
		return size
	}
	walk(tr.root, 0, true)
}

func TestBulkLoad(t *testing.T) {
	n := 200000
	if testing.Short() {
		n = 20000
	}
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	tx := s.Begin()
	r := rand.New(rand.NewSource(4))
	for _, i := range r.Perm(n) {
		if err := tx.Put([]byte(fmt.Sprintf("k%08d", i)), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Len() != n {
		t.Fatalf("Len %d", s.Len())
	}
	if c := s.Count([]byte("k00001000"), []byte("k00002000")); c != 1000 {
		t.Fatalf("Count %d", c)
	}
	k, _ := s.Ceil([]byte("k00000500x"), true)
	if string(k) != "k00000501" {
		t.Fatalf("Ceil %q", k)
	}
	checkTree(t, &s.t)
}

// TestIterateWhileWriting: Ascend/Descend callbacks may write.
func TestIterateWhileWriting(t *testing.T) {
	s := OpenMemory(testOpts)
	tx := s.Begin()
	for i := 0; i < 1000; i++ {
		tx.Put([]byte(fmt.Sprintf("%04d", i)), nil)
	}
	n := 0
	s.Ascend(nil, nil, func(k []byte) bool {
		tx.Delete(k)
		n++
		return true
	})
	if n != 1000 || s.Len() != 0 {
		t.Fatalf("visited %d, left %d", n, s.Len())
	}
	tx.Rollback()
	if s.Len() != 0 {
		t.Fatal("rollback of puts+deletes should leave nothing")
	}
	tx = s.Begin()
	for i := 0; i < 1000; i++ {
		tx.Put([]byte(fmt.Sprintf("%04d", i)), nil)
	}
	tx.Commit(false)
	var prev []byte
	n = 0
	s.Descend([]byte("0100"), []byte("0900"), func(k []byte) bool {
		if prev != nil && bytes.Compare(k, prev) >= 0 {
			t.Fatal("not descending")
		}
		prev = k
		n++
		return n < 500
	})
	if n != 500 || string(prev) != "0400" {
		t.Fatalf("n %d last %q", n, prev)
	}
}

// buildLog writes several commits and returns the path, the model after
// each commit, and the file size after each commit.
func buildLog(t *testing.T, dir string) (string, []model, []int64) {
	path := filepath.Join(dir, "db")
	s, err := Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	m := model{}
	states := []model{m.clone()}
	sizes := []int64{s.FileSize()}
	commit := func(f func(tx *Txn)) {
		tx := s.Begin()
		f(tx)
		if err := tx.Commit(true); err != nil {
			t.Fatal(err)
		}
		states = append(states, m.clone())
		sizes = append(sizes, s.FileSize())
	}
	commit(func(tx *Txn) {
		for i := 0; i < 5; i++ {
			k, v := fmt.Sprintf("a%d", i), fmt.Sprintf("val%d", i)
			tx.Put([]byte(k), []byte(v))
			m[k] = v
		}
	})
	commit(func(tx *Txn) {
		tx.Put([]byte("b"), []byte("bee"))
		m["b"] = "bee"
		tx.Delete([]byte("a0"))
		delete(m, "a0")
	})
	commit(func(tx *Txn) {
		tx.DeleteRange([]byte("a2"), []byte("a4"))
		m.deleteRange([]byte("a2"), []byte("a4"))
	})
	commit(func(tx *Txn) {
		tx.Put([]byte("c"), bytes.Repeat([]byte("x"), 300))
		m["c"] = strings.Repeat("x", 300)
		tx.Put([]byte(""), []byte("empty key"))
		m[""] = "empty key"
	})
	commit(func(tx *Txn) {
		tx.DeleteRange([]byte("b"), nil)
		m.deleteRange([]byte("b"), nil)
		tx.Put([]byte("d"), []byte("dee"))
		m["d"] = "dee"
	})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path, states, sizes
}

func equalState(t *testing.T, s *Store, m model, what string) {
	t.Helper()
	keys := allKeys(s, nil, nil, false)
	if strings.Join(keys, "|") != strings.Join(m.sorted(), "|") {
		t.Fatalf("%s: keys %q, want %q", what, keys, m.sorted())
	}
	for _, k := range keys {
		v, ok, err := s.Get([]byte(k))
		if !ok || err != nil || string(v) != m[k] {
			t.Fatalf("%s: Get(%q) = %q %v %v", what, k, v, ok, err)
		}
	}
	if s.LiveBytes() != liveOf(m) {
		t.Fatalf("%s: LiveBytes %d want %d", what, s.LiveBytes(), liveOf(m))
	}
}

func TestCrashTruncateEveryOffset(t *testing.T) {
	dir := t.TempDir()
	path, states, sizes := buildLog(t, dir)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != sizes[len(sizes)-1] {
		t.Fatalf("file %d bytes, store said %d", len(data), sizes[len(sizes)-1])
	}
	cp := filepath.Join(dir, "copy")
	for off := 0; off <= len(data); off++ {
		if err := os.WriteFile(cp, data[:off], 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(cp, testOpts)
		if err != nil {
			t.Fatalf("offset %d: %v", off, err)
		}
		// Last complete commit at or before off.
		idx := 0
		for i, sz := range sizes {
			if sz <= int64(off) {
				idx = i
			}
		}
		equalState(t, s, states[idx], fmt.Sprintf("offset %d", off))
		want := sizes[idx]
		if int64(off) < headerLen {
			want = headerLen
		}
		if s.FileSize() != want {
			t.Fatalf("offset %d: FileSize %d, want %d", off, s.FileSize(), want)
		}
		s.Close()
		if fi, _ := os.Stat(cp); fi.Size() != want {
			t.Fatalf("offset %d: file not truncated to %d (is %d)", off, want, fi.Size())
		}
	}
}

func TestCorruptFlip(t *testing.T) {
	quietLog(t) // each damaged copy is set aside (aside_test.go)
	dir := t.TempDir()
	path, states, sizes := buildLog(t, dir)
	data, _ := os.ReadFile(path)
	cp := filepath.Join(dir, "copy")
	for off := int(headerLen); off < len(data); off++ {
		bad := bytes.Clone(data)
		bad[off] ^= 0x5a
		os.WriteFile(cp, bad, 0o600)
		s, err := Open(cp, testOpts)
		if err != nil {
			t.Fatalf("offset %d: %v", off, err)
		}
		// The record containing off is lost along with everything after.
		idx := 0
		for i, sz := range sizes {
			if sz <= int64(off) {
				idx = i
			}
		}
		equalState(t, s, states[idx], fmt.Sprintf("flip %d", off))
		s.Close()
	}
	// A bad header means an empty store.
	bad := bytes.Clone(data)
	bad[0] = 'X'
	os.WriteFile(cp, bad, 0o600)
	s, err := Open(cp, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 0 || s.FileSize() != headerLen {
		t.Fatal("bad header not treated as empty")
	}
	s.Close()
}

func TestAppendAfterRecovery(t *testing.T) {
	dir := t.TempDir()
	path, states, sizes := buildLog(t, dir)
	data, _ := os.ReadFile(path)
	// Cut in the middle of the last record and add garbage-free tail.
	cut := sizes[len(sizes)-2] + 5
	os.WriteFile(path, data[:cut], 0o600)
	s, err := Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	m := states[len(states)-2].clone()
	equalState(t, s, m, "recovered")
	tx := s.Begin()
	tx.Put([]byte("new"), []byte("after recovery"))
	m["new"] = "after recovery"
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	equalState(t, s, m, "reopened")
	s.Close()
}

func TestRollbackConcurrent(t *testing.T) {
	for _, disk := range []bool{false, true} {
		t.Run(fmt.Sprint("disk=", disk), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			var s *Store
			if disk {
				var err error
				if s, err = Open(path, testOpts); err != nil {
					t.Fatal(err)
				}
			} else {
				s = OpenMemory(testOpts)
			}
			m := model{}
			base := s.Begin()
			for i := 0; i < 20; i++ {
				for _, p := range []string{"a", "b"} {
					k := fmt.Sprintf("%s%02d", p, i)
					base.Put([]byte(k), []byte("orig"+k))
					m[k] = "orig" + k
				}
			}
			base.Commit(true)
			live0 := s.LiveBytes()

			ta, tb := s.Begin(), s.Begin()
			// ta: overwrites, deletes, a range delete and new keys in "a".
			ta.Put([]byte("a00"), []byte("changed"))
			ta.Put([]byte("a00"), []byte("changed twice"))
			ta.Put([]byte("a50"), []byte("new"))
			ta.Delete([]byte("a01"))
			ta.DeleteRange([]byte("a05"), []byte("a10"))
			ta.Put([]byte("a07"), []byte("re-added inside range"))
			ta.DeleteRange([]byte("a15"), []byte("a\xff"))
			// tb in "b".
			tb.Put([]byte("b00"), []byte("tb"))
			tb.Delete([]byte("b01"))
			tb.DeleteRange([]byte("b10"), []byte("b15"))
			tb.Put([]byte("b99"), []byte("tb new"))
			m["b00"] = "tb"
			delete(m, "b01")
			m.deleteRange([]byte("b10"), []byte("b15"))
			m["b99"] = "tb new"
			if s.LiveBytes() == live0 {
				t.Fatal("LiveBytes did not change")
			}
			if err := tb.Commit(true); err != nil {
				t.Fatal(err)
			}
			if !s.Has([]byte("a07")) || s.Has([]byte("a06")) {
				t.Fatal("uncommitted writes not visible")
			}
			ta.Rollback()
			r := rand.New(rand.NewSource(5))
			check(t, s, m, r)
			// Double finish is harmless.
			ta.Rollback()
			if err := ta.Commit(true); !errors.Is(err, ErrClosed) {
				t.Fatalf("Commit after Rollback: %v", err)
			}
			if err := tb.Commit(true); !errors.Is(err, ErrClosed) {
				t.Fatalf("second Commit: %v", err)
			}
			if err := ta.Put([]byte("a"), nil); !errors.Is(err, ErrClosed) {
				t.Fatal("Put after Rollback")
			}
			ta.Delete([]byte("a00"))
			ta.DeleteRange(nil, nil)
			check(t, s, m, r)
			if disk {
				// An open txn whose writes are abandoned at Close.
				tc := s.Begin()
				tc.Put([]byte("zzz"), []byte("never committed"))
				tc.DeleteRange(nil, nil)
				s.Close()
				s, _ = Open(path, testOpts)
				check(t, s, m, r)
				data, _ := os.ReadFile(path)
				for _, w := range []string{"changed", "re-added", "never committed"} {
					if bytes.Contains(data, []byte(w)) {
						t.Fatalf("rolled-back data %q reached disk", w)
					}
				}
			}
			s.Close()
		})
	}
}

func TestCompaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	opts := Options{NoSync: true, CompactMinBytes: 1 << 30} // manual only
	s, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	m := model{}
	r := rand.New(rand.NewSource(6))
	for i := 0; i < 300; i++ {
		tx := s.Begin()
		for j := 0; j < 10; j++ {
			k := fmt.Sprintf("k%02d", r.Intn(50))
			v := strings.Repeat(string(rune('a'+r.Intn(26))), r.Intn(500))
			tx.Put([]byte(k), []byte(v))
			m[k] = v
		}
		tx.Commit(false)
	}
	big := s.FileSize()
	// Also one value larger than the write chunk, streamed from the log.
	tx := s.Begin()
	bv := bytes.Repeat([]byte("0123456789"), writeChunk/5)
	tx.Put([]byte("big"), bv)
	m["big"] = string(bv)
	tx.Commit(false)
	if err := s.Compact(); err != nil {
		t.Fatal(err)
	}
	if s.FileSize() >= big {
		t.Fatalf("no shrink: %d -> %d", big, s.FileSize())
	}
	if fi, _ := os.Stat(path); fi.Size() != s.FileSize() {
		t.Fatal("file size mismatch")
	}
	check(t, s, m, r)
	// Writes after compaction.
	tx = s.Begin()
	tx.Put([]byte("post"), []byte("compaction"))
	m["post"] = "compaction"
	tx.Commit(true)
	// Compact refuses while a transaction is open.
	open := s.Begin()
	if err := s.Compact(); !errors.Is(err, ErrTxnOpen) {
		t.Fatalf("Compact with open txn: %v", err)
	}
	open.Rollback()
	s.Close()
	// A stray temp file from an interrupted compaction.
	stray := filepath.Join(dir, tempPrefix(path)+"deadbeef")
	os.WriteFile(stray, []byte("BGIDBKV1 partial garbage"), 0o600)
	s, err = Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	check(t, s, m, r)
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatal("stray temp file not removed")
	}
	s.Close()
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("leftover files: %v", ents)
	}
}

func TestAutoCompaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	opts := Options{NoSync: true, CompactMinBytes: 16 << 10}
	s, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	m := model{}
	maxSize := int64(0)
	for i := 0; i < 2000; i++ {
		tx := s.Begin()
		k, v := fmt.Sprintf("k%d", i%20), strings.Repeat("v", 100+i%7)
		tx.Put([]byte(k), []byte(v))
		m[k] = v
		if err := tx.Commit(false); err != nil {
			t.Fatal(err)
		}
		maxSize = max(maxSize, s.FileSize())
	}
	if maxSize > 2*(16<<10) {
		t.Fatalf("log grew to %d", maxSize)
	}
	check(t, s, m, rand.New(rand.NewSource(7)))
	s.Close()
	s, _ = Open(path, opts)
	check(t, s, m, rand.New(rand.NewSource(7)))
	s.Close()
}

func TestCaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	opts := Options{NoSync: true, MaxValueSize: 1000, MaxRecordSize: 5000}
	s, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	tx := s.Begin()
	if err := tx.Put([]byte("k"), make([]byte, 1001)); !errors.Is(err, ErrValueTooLarge) {
		t.Fatalf("oversized value: %v", err)
	}
	if err := tx.Put(make([]byte, MaxKeySize+1), nil); !errors.Is(err, ErrKeyTooLarge) {
		t.Fatalf("oversized key: %v", err)
	}
	exact := bytes.Repeat([]byte{7}, 1000)
	if err := tx.Put([]byte("k"), exact); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	tx = s.Begin()
	for i := 0; i < 6; i++ {
		if err := tx.Put([]byte(fmt.Sprint("big", i)), exact); err != nil {
			t.Fatal(err)
		}
	}
	if tx.Size() <= 5000 {
		t.Fatalf("Size %d", tx.Size())
	}
	if err := tx.Commit(true); !errors.Is(err, ErrTxnTooLarge) {
		t.Fatalf("oversized txn: %v", err)
	}
	if s.Has([]byte("big0")) || s.Len() != 1 {
		t.Fatal("oversized txn not rolled back")
	}
	s.Close()
	s, err = Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	v, ok, _ := s.Get([]byte("k"))
	if !ok || !bytes.Equal(v, exact) || s.Len() != 1 {
		t.Fatal("value at cap lost")
	}
	s.Close()
}

// TestLargeRecord exercises the streaming replay path (record > 1 MiB).
func TestLargeRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, _ := Open(path, testOpts)
	tx := s.Begin()
	m := model{}
	for i := 0; i < 5; i++ {
		v := bytes.Repeat([]byte{byte('a' + i)}, 400<<10)
		tx.Put([]byte(fmt.Sprint(i)), v)
		m[fmt.Sprint(i)] = string(v)
	}
	tx.Commit(true)
	tx = s.Begin()
	tx.Put([]byte("small"), []byte("after"))
	m["small"] = "after"
	tx.Commit(true)
	s.Close()
	s, err := Open(path, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	equalState(t, s, m, "large")
	s.Close()
	// Corrupt a byte inside the large record: both records are dropped.
	data, _ := os.ReadFile(path)
	data[1<<20] ^= 1
	os.WriteFile(path, data, 0o600)
	s, _ = Open(path, testOpts)
	if s.Len() != 0 {
		t.Fatalf("Len %d after corrupting the large record", s.Len())
	}
	s.Close()
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	s, err := Open(path, Options{NoSync: true, CompactMinBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	checkPerm := func() {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode())
		}
	}
	checkPerm()
	for i := 0; i < 3; i++ {
		tx := s.Begin()
		tx.Put([]byte("k"), []byte("v"))
		tx.Commit(false)
	}
	s.Compact()
	checkPerm()
	s.Close()
}

func TestClosedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, _ := Open(path, testOpts)
	tx := s.Begin()
	tx.Put([]byte("a"), []byte("b"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if _, _, err := s.Get([]byte("a")); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	s.Has(nil)
	s.Ceil(nil, true)
	s.Floor(nil, true)
	s.Ascend(nil, nil, func([]byte) bool { t.Fatal("called"); return true })
	s.Descend(nil, nil, func([]byte) bool { t.Fatal("called"); return true })
	if s.Count(nil, nil) != 0 || s.Len() != 0 || s.LiveBytes() != 0 || s.FileSize() != 0 {
		t.Fatal("closed store reports data")
	}
	if err := tx.Put([]byte("x"), nil); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	tx.Delete([]byte("a"))
	tx.DeleteRange(nil, nil)
	tx.Size()
	tx.LiveDelta()
	if err := tx.Commit(true); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	tx.Rollback()
	tx2 := s.Begin()
	if err := tx2.Put([]byte("x"), nil); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	tx2.Rollback()
	if err := s.Compact(); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	s, _ = Open(path, testOpts)
	if s.Len() != 0 {
		t.Fatal("uncommitted write survived")
	}
	s.Close()
}

func TestEmptyTxnWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, _ := Open(path, testOpts)
	defer s.Close()
	sz := s.FileSize()
	tx := s.Begin()
	tx.Delete([]byte("missing"))
	tx.DeleteRange([]byte("a"), []byte("z"))
	if tx.Size() != 0 {
		t.Fatal("no-op deletes were logged")
	}
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	if s.FileSize() != sz {
		t.Fatal("empty txn wrote")
	}
}

func TestLongRangeBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, _ := Open(path, testOpts)
	tx := s.Begin()
	keys := []string{"a", "b", strings.Repeat("b", 100), "c"}
	for _, k := range keys {
		tx.Put([]byte(k), nil)
	}
	tx.Commit(false)
	long := bytes.Repeat([]byte("b"), MaxKeySize+50)
	tx = s.Begin()
	tx.DeleteRange(long, nil) // keys > "bbbb...": only "c"
	tx.Commit(false)
	if s.Has([]byte("c")) || !s.Has([]byte("b")) {
		t.Fatal("long lo bound")
	}
	tx = s.Begin()
	tx.DeleteRange([]byte("a"), long) // all "b..." prefixes and "a"
	tx.Commit(false)
	if s.Len() != 0 {
		t.Fatalf("long hi bound: %d left", s.Len())
	}
	s.Close()
	s, _ = Open(path, testOpts)
	if s.Len() != 0 || s.FileSize() == headerLen {
		t.Fatal("replay of long bounds failed")
	}
	s.Close()
}

// TestRandomDeep uses a wider key space so the tree has several levels,
// mixing commits, rollbacks, compactions and reopens.
func TestRandomDeep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	opts := Options{NoSync: true, CompactMinBytes: 64 << 10}
	s, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(8))
	m := model{}
	key := func() []byte { return []byte(fmt.Sprintf("%04x", r.Intn(1<<13))) }
	for i := 0; i < 300; i++ {
		tx := s.Begin()
		before := m.clone()
		for j := 0; j < 100; j++ {
			switch x := r.Intn(20); {
			case x < 14:
				k, v := key(), randVal(r)
				tx.Put(k, v)
				m[string(k)] = string(v)
			case x < 19:
				k := key()
				tx.Delete(k)
				delete(m, string(k))
			default:
				lo := key()
				hi := []byte(fmt.Sprintf("%04x", r.Intn(1<<13)))
				tx.DeleteRange(lo, hi)
				m.deleteRange(lo, hi)
			}
		}
		if r.Intn(4) == 0 {
			tx.Rollback()
			m = before
		} else if err := tx.Commit(false); err != nil {
			t.Fatal(err)
		}
		if i%60 == 59 {
			checkTree(t, &s.t)
			check(t, s, m, r)
			s.Close()
			if s, err = Open(path, opts); err != nil {
				t.Fatal(err)
			}
			check(t, s, m, r)
		}
	}
	s.Close()
}

// TestConcurrentGoroutines runs transactions on disjoint prefixes from
// several goroutines (meaningful under -race).
func TestConcurrentGoroutines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path, Options{NoSync: true, CompactMinBytes: 8 << 10})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 4
	models := make([]model, workers)
	done := make(chan struct{})
	for w := 0; w < workers; w++ {
		models[w] = model{}
		go func(w int) {
			defer func() { done <- struct{}{} }()
			r := rand.New(rand.NewSource(int64(w)))
			m := models[w]
			p := fmt.Sprint(w)
			for i := 0; i < 200; i++ {
				tx := s.Begin()
				before := m.clone()
				for j := 0; j < 5; j++ {
					k := p + fmt.Sprint(r.Intn(30))
					if r.Intn(4) == 0 {
						tx.Delete([]byte(k))
						delete(m, k)
					} else {
						v := randVal(r)
						tx.Put([]byte(k), v)
						m[k] = string(v)
					}
				}
				s.Ascend([]byte(p), []byte(p+"\xff"), func([]byte) bool { return true })
				s.Count(nil, nil)
				if r.Intn(3) == 0 {
					tx.Rollback()
					for k := range m {
						delete(m, k)
					}
					for k, v := range before {
						m[k] = v
					}
				} else if err := tx.Commit(false); err != nil {
					t.Error(err)
					return
				}
			}
		}(w)
	}
	for w := 0; w < workers; w++ {
		<-done
	}
	all := model{}
	for _, m := range models {
		for k, v := range m {
			all[k] = v
		}
	}
	check(t, s, all, rand.New(rand.NewSource(9)))
	s.Close()
	s, _ = Open(path, Options{NoSync: true})
	check(t, s, all, rand.New(rand.NewSource(9)))
	s.Close()
}

// BenchmarkBulkLoad1M: one transaction putting 1M keys, commit, reopen.
func BenchmarkBulkLoad1M(b *testing.B) {
	for i := 0; i < b.N; i++ {
		path := filepath.Join(b.TempDir(), "db")
		s, err := Open(path, testOpts)
		if err != nil {
			b.Fatal(err)
		}
		tx := s.Begin()
		v := make([]byte, 32)
		for j := 0; j < 1_000_000; j++ {
			tx.Put([]byte(fmt.Sprintf("key%09d", (j*7919)%1_000_000)), v)
		}
		if err := tx.Commit(false); err != nil {
			b.Fatal(err)
		}
		s.Close()
		s, err = Open(path, testOpts)
		if err != nil || s.Len() != 1_000_000 {
			b.Fatal(err, s.Len())
		}
		s.Close()
	}
}

func TestFailedCompactionKeepsLog(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs unix permissions as non-root")
	}
	dir := filepath.Join(t.TempDir(), "d")
	os.Mkdir(dir, 0o700)
	path := filepath.Join(dir, "db")
	s, err := Open(path, Options{NoSync: true, CompactMinBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	m := model{}
	for i := 0; i < 50; i++ {
		tx := s.Begin()
		tx.Put([]byte("k"), []byte(fmt.Sprint(i)))
		m["k"] = fmt.Sprint(i)
		tx.Commit(false)
	}
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if err := s.Compact(); err == nil {
		t.Fatal("Compact succeeded in a read-only directory")
	}
	r := rand.New(rand.NewSource(10))
	check(t, s, m, r)
	tx := s.Begin()
	tx.Put([]byte("after"), []byte("failure"))
	m["after"] = "failure"
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0o700)
	s.Close()
	s, _ = Open(path, testOpts)
	check(t, s, m, r)
	s.Close()
}

func TestFailedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, _ := Open(path, testOpts)
	tx := s.Begin()
	tx.Put([]byte("a"), []byte("1"))
	tx.Commit(true)
	// Break the file handle behind the store's back.
	s.mu.Lock()
	s.f.Close()
	s.mu.Unlock()
	tx = s.Begin()
	tx.Put([]byte("b"), []byte("2"))
	tx.Delete([]byte("a"))
	if err := tx.Commit(true); err == nil {
		t.Fatal("Commit on a closed file succeeded")
	}
	if s.Has([]byte("b")) || !s.Has([]byte("a")) {
		t.Fatal("failed commit not rolled back")
	}
	// The log could not be truncated back, so the store refuses writes.
	tx = s.Begin()
	tx.Put([]byte("c"), nil)
	if err := tx.Commit(false); err == nil {
		t.Fatal("Commit on a broken store succeeded")
	}
	if s.Has([]byte("c")) {
		t.Fatal("not rolled back")
	}
	s.Close()
	s, _ = Open(path, testOpts)
	if !s.Has([]byte("a")) || s.Len() != 1 {
		t.Fatal("committed data lost")
	}
	s.Close()
}

package kv

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"browser/internal/fuzzcheck"
)

// seedLog returns a valid log with puts, deletes and range deletes.
func seedLog(t testing.TB) []byte {
	path := filepath.Join(t.TempDir(), "seed")
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := s.Begin()
	tx.Put([]byte("a"), []byte("1"))
	tx.Put([]byte("b"), []byte("22"))
	tx.Put([]byte("c"), bytes.Repeat([]byte("3"), 200))
	tx.Put(nil, []byte("empty"))
	tx.Commit(false)
	tx = s.Begin()
	tx.Delete([]byte("a"))
	tx.DeleteRange([]byte("b"), []byte("c"))
	tx.Put([]byte("d"), nil)
	tx.Commit(false)
	tx = s.Begin()
	tx.DeleteRange([]byte("d"), nil)
	tx.Commit(false)
	s.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// FuzzLogReader opens arbitrary bytes as a log file: it must never panic,
// hang or blow up memory, and the recovered store must stay usable.
func FuzzLogReader(f *testing.F) {
	valid := seedLog(f)
	f.Add(valid)
	f.Add(valid[:len(valid)-3])
	f.Add(valid[:20])
	f.Add([]byte(fileMagic))
	f.Add([]byte("garbage that is not a log at all"))
	f.Add([]byte(fileMagic + "\xff\xff\xff\xff\x00\x00\x00\x00"))
	f.Add([]byte(fileMagic + "\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() { checkLogBytes(t, b) }, b)
	})
}

// FuzzLogPayload reaches the op parser despite the CRCs: the input is a
// sequence of (u8 length, payload) chunks, each wrapped in a record with a
// correct header, behind a valid file header.
func FuzzLogPayload(f *testing.F) {
	valid := seedLog(f)
	// Re-chunk the seed's payloads that fit in 255 bytes.
	var seed []byte
	for pos := headerLen; pos+8 <= int64(len(valid)); {
		n := int64(binary.LittleEndian.Uint32(valid[pos:]))
		if n < 256 {
			seed = append(seed, byte(n))
			seed = append(seed, valid[pos+8:pos+8+n]...)
		}
		pos += 8 + n
	}
	f.Add(seed)
	f.Add([]byte{3, recBatch, opDelRangeOpen, 0})
	f.Add([]byte{5, recBatch, opPut, 1, 'k', 0, 1, 7})
	f.Fuzz(func(t *testing.T, in []byte) {
		fuzzcheck.Run(t, func() {
			b := []byte(fileMagic)
			for len(in) > 0 {
				n := int(in[0])
				in = in[1:]
				n = min(n, len(in))
				var h [8]byte
				binary.LittleEndian.PutUint32(h[0:4], uint32(n))
				binary.LittleEndian.PutUint32(h[4:8], crc32.Checksum(in[:n], crcTable))
				b = append(b, h[:]...)
				b = append(b, in[:n]...)
				in = in[n:]
			}
			checkLogBytes(t, b)
		}, in)
	})
}

// checkLogBytes opens b as a log file and checks the recovered store.
func checkLogBytes(t *testing.T, b []byte) {
	path := filepath.Join(t.TempDir(), "db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{NoSync: true, CompactMinBytes: 1 << 10}
	s, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.FileSize() > int64(len(b)) && s.FileSize() != headerLen {
		t.Fatalf("FileSize %d > input %d", s.FileSize(), len(b))
	}
	var keys [][]byte
	var prev []byte
	s.Ascend(nil, nil, func(k []byte) bool {
		if prev != nil && bytes.Compare(prev, k) >= 0 {
			t.Fatalf("keys out of order: %q then %q", prev, k)
		}
		prev = k
		keys = append(keys, k)
		return true
	})
	if len(keys) != s.Len() || s.Count(nil, nil) != len(keys) {
		t.Fatalf("Len %d, Count %d, iterated %d", s.Len(), s.Count(nil, nil), len(keys))
	}
	vals := make(map[string][]byte, len(keys))
	for _, k := range keys {
		v, ok, err := s.Get(k)
		if err != nil || !ok {
			t.Fatalf("Get(%q): %v %v", k, ok, err)
		}
		vals[string(k)] = v
	}
	tx := s.Begin()
	tx.Put([]byte("fuzz-new"), []byte("value"))
	if len(keys) > 0 {
		tx.Delete(keys[0])
		delete(vals, string(keys[0]))
	}
	vals["fuzz-new"] = []byte("value")
	if err := tx.Commit(false); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s, err = Open(path, opts)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	if s.Len() != len(vals) {
		t.Fatalf("reopen: Len %d, want %d", s.Len(), len(vals))
	}
	for k, want := range vals {
		v, ok, err := s.Get([]byte(k))
		if err != nil || !ok || !bytes.Equal(v, want) {
			t.Fatalf("reopen: Get(%q) = %q %v %v, want %q", k, v, ok, err, want)
		}
	}
}

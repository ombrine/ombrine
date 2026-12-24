package cachestore

import (
	"bytes"
	"path/filepath"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/profile/idb/kv"
)

// FuzzDecodeMeta feeds arbitrary bytes to the on-disk record decoders
// (entry metadata, cache record, header): they must never panic, hang or
// allocate beyond the input, and whatever they accept must re-encode to
// the same bytes.
func FuzzDecodeMeta(f *testing.F) {
	m := &meta{Entry: ent("https://x.test/a", "", Header{"vary", "accept"}), bodyLen: 10, padding: 5}
	m.Response.Body = nil
	f.Add(encodeMeta(m))
	f.Add(encodeMeta(&meta{Entry: Entry{Request: Request{URL: "u", Method: "GET"}, Response: Response{Type: "opaque", NullBody: true}}}))
	f.Add(encodeCacheRec("name"))
	f.Add(encodeHeader(3, 9))
	f.Add([]byte{1, 0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Add([]byte("BGCS\x01\x81\x00\x01")) // overlong varint
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if got, err := decodeMeta(b); err == nil {
				if !bytes.Equal(encodeMeta(got), b) {
					t.Fatalf("accepted record does not round-trip")
				}
			}
			if name, err := decodeCacheRec(b); err == nil && !bytes.Equal(encodeCacheRec(name), b) {
				t.Fatalf("cache record does not round-trip")
			}
			if id, seq, err := decodeHeader(b); err == nil && !bytes.Equal(encodeHeader(id, seq), b) {
				t.Fatalf("header does not round-trip")
			}
		}, b)
	})
}

// FuzzLoadStore loads a store file built from arbitrary records: the
// input is split into (key, value) pairs written as one kv commit. Loading
// must not panic, the storage must stay usable, and a second load must
// find a clean store.
func FuzzLoadStore(f *testing.F) {
	enc := func(kvs ...[]byte) []byte {
		var out []byte
		for _, x := range kvs {
			out = append(out, byte(len(x)))
			out = append(out, x...)
		}
		return out
	}
	m := &meta{Entry: ent("https://x.test/a", ""), bodyLen: 3}
	m.Response.Body = nil
	f.Add(enc([]byte{keyHeader}, encodeHeader(5, 5), cacheKey(1), encodeCacheRec("c"),
		entryKey(keyMeta, 1, 1), encodeMeta(m), entryKey(keyBody, 1, 1), []byte("abc")))
	f.Add(enc([]byte{keyHeader}, []byte("BGCS\x01\x00\x00")))
	f.Add(enc([]byte{keyHeader}, encodeHeader(2, 2), cacheKey(1), encodeCacheRec("c"), cacheKey(1), encodeCacheRec("c")))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			path := filepath.Join(t.TempDir(), FileName)
			st, err := kv.Open(path, kv.Options{NoSync: true})
			if err != nil {
				t.Skip()
			}
			tx := st.Begin()
			for len(b) > 0 {
				n := int(b[0])
				b = b[1:]
				if n > len(b) {
					n = len(b)
				}
				k := b[:n]
				b = b[n:]
				n = 0
				if len(b) > 0 {
					n = int(b[0])
					b = b[1:]
					if n > len(b) {
						n = len(b)
					}
				}
				tx.Put(k, b[:n])
				b = b[n:]
			}
			tx.Commit(false)
			st.Close()
			s := New(Options{Path: path, KV: kv.Options{NoSync: true}})
			names, err := s.Names()
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				id, err := s.Open(n)
				if err != nil {
					t.Fatal(err)
				}
				s.Match(id, nil, QueryOptions{}, 0, true)
			}
			id, err := s.Open("fresh")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Put(id, []Entry{ent("https://x.test/z", "z")}, false); err != nil {
				t.Fatal(err)
			}
			u := s.Usage()
			s.Close()
			s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
			if s.Usage() != u {
				t.Fatalf("usage %d after reload, was %d", s.Usage(), u)
			}
			s.Close()
		}, b)
	})
}

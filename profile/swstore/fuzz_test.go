package swstore

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/profile/idb/kv"
)

// FuzzDecodeRecords feeds arbitrary bytes to the on-disk record decoders
// (registration, version, header): they must never panic, hang or
// allocate beyond the input, and whatever they accept must re-encode to
// the same bytes.
func FuzzDecodeRecords(f *testing.F) {
	f.Add(encodeReg(&regRec{updateViaCache: "imports", lastUpdateCheck: time.Unix(5, 6), navPreload: true,
		navPreloadHeader: "h", active: 1, waiting: 2}))
	f.Add(encodeReg(&regRec{updateViaCache: "none", waiting: 3}))
	f.Add(encodeVersion(&verRec{scriptURL: "https://x.test/sw.js", typ: "module", hasFetch: true,
		installedAt: time.Unix(0, 1), res: []resRec{{url: "https://x.test/sw.js", header: []Header{{"content-type", "text/javascript"}}, bodyLen: 10},
			{url: "http://x.test/a.js"}}}))
	f.Add(encodeHeader(7))
	f.Add([]byte{1, 0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Add([]byte("BGSW\x01\x81\x00")) // overlong varint
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if r, err := decodeReg(b); err == nil && !bytes.Equal(encodeReg(r), b) {
				t.Fatalf("registration does not round-trip")
			}
			if v, err := decodeVersion(b); err == nil && !bytes.Equal(encodeVersion(v), b) {
				t.Fatalf("version does not round-trip")
			}
			if id, err := decodeHeader(b); err == nil && !bytes.Equal(encodeHeader(id), b) {
				t.Fatalf("header does not round-trip")
			}
		}, b)
	})
}

// FuzzLoadStore loads a store file built from arbitrary records: the
// input is split into (key, value) pairs written as one kv commit.
// Loading must not panic, the store must stay usable, every listed
// version must load, and a second load must find the same usage.
func FuzzLoadStore(f *testing.F) {
	enc := func(kvs ...[]byte) []byte {
		var out []byte
		for _, x := range kvs {
			out = append(out, byte(len(x)))
			out = append(out, x...)
		}
		return out
	}
	v := &verRec{scriptURL: "https://x.test/s", typ: "classic", res: []resRec{{url: "https://x.test/s", bodyLen: 3}}}
	r := &regRec{updateViaCache: "all", active: 1}
	f.Add(enc([]byte{keyHeader}, encodeHeader(5), regKey("https://x.test/"), encodeReg(r),
		verKey(1), encodeVersion(v), bodyKey(1, 0), []byte("abc")))
	f.Add(enc([]byte{keyHeader}, encodeHeader(5), regKey("https://x.test/"), encodeReg(r),
		verKey(1), encodeVersion(v), bodyKey(1, 0), []byte("ab")))
	f.Add(enc([]byte{keyHeader}, encodeHeader(5), regKey("https://x.test/"), encodeReg(&regRec{updateViaCache: "all", active: 1, waiting: 2}),
		regKey("https://x.test/b"), encodeReg(&regRec{updateViaCache: "all", active: 1}),
		verKey(1), encodeVersion(v), bodyKey(1, 0), []byte("abc"), verKey(3), encodeVersion(v)))
	f.Add(enc([]byte{keyHeader}, []byte("BGSW\x01\x00")))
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
			regs, err := s.List()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range regs {
				for _, v := range []*Version{r.Active, r.Waiting} {
					if v == nil {
						continue
					}
					if _, err := s.LoadResources(v.ID); err != nil {
						t.Fatalf("listed version %d does not load: %v", v.ID, err)
					}
				}
				if err := s.SetMeta(r.Scope, func(r *Registration) { r.NavPreload = !r.NavPreload }); err != nil {
					t.Fatal(err)
				}
			}
			nv := &Version{ScriptURL: "https://x.test/new.js", Resources: []Resource{{URL: "https://x.test/new.js", Body: []byte("z")}}}
			if err := s.Put(&Registration{Scope: "https://x.test/fresh/", Active: nv}); err != nil && len(regs) < MaxRegistrations {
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

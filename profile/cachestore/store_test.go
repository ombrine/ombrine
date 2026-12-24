package cachestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"browser/profile/idb/kv"
)

func get(url string, h ...Header) *Request {
	return &Request{URL: url, Method: "GET", Header: h, Mode: "cors", Credentials: "same-origin"}
}

func ent(url, body string, h ...Header) Entry {
	return Entry{
		Request:  *get(url),
		Response: Response{Type: "basic", URLList: []string{url}, Status: 200, StatusText: "OK", Header: h, Body: []byte(body)},
	}
}

func errName(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Name
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func mustOpen(t *testing.T, s *Storage, name string) CacheID {
	t.Helper()
	id, err := s.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func bodies(es []Entry) string {
	var out []string
	for _, e := range es {
		out = append(out, string(e.Response.Body))
	}
	return strings.Join(out, ",")
}

func TestCacheStorageNames(t *testing.T) {
	s := New(Options{})
	for _, n := range []string{"b", "a", "c"} {
		mustOpen(t, s, n)
	}
	id := mustOpen(t, s, "a") // existing: same cache
	if err := s.Put(id, []Entry{ent("https://x.test/1", "one")}, false); err != nil {
		t.Fatal(err)
	}
	names, _ := s.Names()
	if strings.Join(names, ",") != "b,a,c" {
		t.Fatalf("names %v", names)
	}
	if ok, _ := s.Has("a"); !ok {
		t.Fatal("has a")
	}
	if ok, _ := s.Delete("a"); !ok {
		t.Fatal("delete a")
	}
	if ok, _ := s.Delete("a"); ok {
		t.Fatal("delete a twice")
	}
	// the old handle sees nothing and cannot write
	if es, _ := s.Match(id, nil, QueryOptions{}, 0, true); len(es) != 0 {
		t.Fatalf("deleted cache matched %v", es)
	}
	if err := s.Put(id, []Entry{ent("https://x.test/1", "x")}, false); errName(err) != "InvalidStateError" {
		t.Fatalf("put on deleted cache: %v", err)
	}
	mustOpen(t, s, "a")
	names, _ = s.Names()
	if strings.Join(names, ",") != "b,c,a" {
		t.Fatalf("names after reopen %v", names)
	}
}

// TestCacheRetainedAfterDelete: a deleted cache held by script keeps
// working until its last release, then its entries go.
func TestCacheRetainedAfterDelete(t *testing.T) {
	s := New(Options{})
	id := mustOpen(t, s, "held")
	s.Retain(id)
	s.Retain(id)
	if err := s.Put(id, []Entry{ent("https://x.test/1", "one")}, false); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.Delete("held"); !ok {
		t.Fatal("delete")
	}
	if names, _ := s.Names(); len(names) != 0 {
		t.Fatalf("deleted cache listed: %v", names)
	}
	if err := s.Put(id, []Entry{ent("https://x.test/2", "two")}, false); err != nil {
		t.Fatalf("put on a held deleted cache: %v", err)
	}
	if es, _ := s.Match(id, nil, QueryOptions{}, 0, true); bodies(es) != "one,two" {
		t.Fatalf("held deleted cache: %q", bodies(es))
	}
	again := mustOpen(t, s, "held") // a new cache of the same name
	if again == id {
		t.Fatal("reopened cache reuses the deleted one")
	}
	if es, _ := s.Match(again, nil, QueryOptions{}, 0, false); len(es) != 0 {
		t.Fatal("new cache sees the deleted one's entries")
	}
	u := s.Usage()
	s.ReleaseCache(id)
	if s.Usage() != u {
		t.Fatal("purged before the last release")
	}
	s.ReleaseCache(id)
	if s.Usage() >= u {
		t.Fatal("entries kept after the last release")
	}
	if es, _ := s.Match(id, nil, QueryOptions{}, 0, false); len(es) != 0 {
		t.Fatal("released cache still answers")
	}
}

func TestCacheMatchRules(t *testing.T) {
	s := New(Options{})
	id := mustOpen(t, s, "c")
	err := s.Put(id, []Entry{
		ent("https://x.test/a?q=1#frag", "a1"),
		ent("https://x.test/a?q=2", "a2"),
		ent("https://x.test/v", "v", Header{"vary", "Accept-Language"}),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	m := func(r *Request, o QueryOptions) string {
		es, err := s.Match(id, r, o, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		return bodies(es)
	}
	if got := m(get("https://x.test/a?q=1"), QueryOptions{}); got != "a1" {
		t.Errorf("exact (fragment ignored): %q", got)
	}
	if got := m(get("https://x.test/a?q=1#other"), QueryOptions{}); got != "a1" {
		t.Errorf("query fragment: %q", got)
	}
	if got := m(get("https://x.test/a"), QueryOptions{}); got != "" {
		t.Errorf("no search: %q", got)
	}
	if got := m(get("https://x.test/a"), QueryOptions{IgnoreSearch: true}); got != "a1,a2" {
		t.Errorf("ignoreSearch: %q", got)
	}
	post := get("https://x.test/a?q=1")
	post.Method = "POST"
	if got := m(post, QueryOptions{}); got != "" {
		t.Errorf("POST: %q", got)
	}
	if got := m(post, QueryOptions{IgnoreMethod: true}); got != "a1" {
		t.Errorf("POST ignoreMethod: %q", got)
	}
	if got := m(get("https://x.test/v"), QueryOptions{}); got != "v" {
		t.Errorf("vary, both absent: %q", got)
	}
	if got := m(get("https://x.test/v", Header{"accept-language", "fr"}), QueryOptions{}); got != "" {
		t.Errorf("vary mismatch: %q", got)
	}
	if got := m(get("https://x.test/v", Header{"accept-language", "fr"}), QueryOptions{IgnoreVary: true}); got != "v" {
		t.Errorf("ignoreVary: %q", got)
	}
	es, _ := s.Match(id, nil, QueryOptions{}, 0, false)
	if len(es) != 3 || es[0].Request.URL != "https://x.test/a?q=1" || es[0].Response.Body != nil {
		t.Errorf("keys: %+v", es)
	}
	// put replaces the entry of the same URL (Chromium: one per URL) and
	// moves it to the end
	if err := s.Put(id, []Entry{ent("https://x.test/a?q=1", "new")}, false); err != nil {
		t.Fatal(err)
	}
	if got := m(nil, QueryOptions{}); got != "a2,v,new" {
		t.Errorf("after replace: %q", got)
	}
	if ok, _ := s.DeleteEntries(id, get("https://x.test/a"), QueryOptions{IgnoreSearch: true}); !ok {
		t.Error("delete ignoreSearch")
	}
	if got := m(nil, QueryOptions{}); got != "v" {
		t.Errorf("after delete: %q", got)
	}
	if e, _ := s.MatchAny("", false, get("https://x.test/v"), QueryOptions{}); e == nil || string(e.Response.Body) != "v" {
		t.Errorf("MatchAny: %+v", e)
	}
	if e, _ := s.MatchAny("nope", true, get("https://x.test/v"), QueryOptions{}); e != nil {
		t.Errorf("MatchAny missing cache: %+v", e)
	}
}

func TestCachePutRejects(t *testing.T) {
	s := New(Options{})
	id := mustOpen(t, s, "c")
	e := ent("https://x.test/p", "x")
	e.Request.Method = "POST"
	if err := s.Put(id, []Entry{e}, false); errName(err) != "TypeError" {
		t.Errorf("POST: %v", err)
	}
	e = ent("https://x.test/p", "x")
	e.Response.Status = 206
	if err := s.Put(id, []Entry{e}, false); errName(err) != "TypeError" {
		t.Errorf("206: %v", err)
	}
	e = ent("https://x.test/p", "x", Header{"vary", "a, *"})
	if err := s.Put(id, []Entry{e}, false); errName(err) != "TypeError" {
		t.Errorf("vary *: %v", err)
	}
	if err := s.Put(id, []Entry{ent("https://x.test/d#1", "1"), ent("https://x.test/d#2", "2")}, true); errName(err) != "InvalidStateError" {
		t.Errorf("duplicates: %v", err)
	}
	if es, _ := s.Match(id, nil, QueryOptions{}, 0, false); len(es) != 0 {
		t.Errorf("failed batches stored %d entries", len(es))
	}
	big := ent("https://x.test/big", "")
	big.Response.Body = make([]byte, MaxBodySize+1)
	if err := s.Put(id, []Entry{big}, false); errName(err) != "QuotaExceededError" {
		t.Errorf("big body: %v", err)
	}
	long := ent("https://x.test/"+strings.Repeat("a", MaxURLLen), "x")
	if err := s.Put(id, []Entry{long}, false); errName(err) != "QuotaExceededError" {
		t.Errorf("long URL: %v", err)
	}
	if _, err := s.Open(strings.Repeat("n", MaxNameLen+1)); errName(err) != "QuotaExceededError" {
		t.Errorf("long name: %v", err)
	}
}

func TestCacheQuotaAndPadding(t *testing.T) {
	var quota int64 = 10000
	changes := 0
	s := New(Options{Quota: func() int64 { return quota }, OnChange: func() { changes++ }})
	id := mustOpen(t, s, "c")
	if err := s.Put(id, []Entry{ent("https://x.test/1", strings.Repeat("x", 4000))}, false); err != nil {
		t.Fatal(err)
	}
	u1 := s.Usage()
	if u1 < 4000 || u1 > 5000 {
		t.Fatalf("usage %d", u1)
	}
	err := s.Put(id, []Entry{ent("https://x.test/2", strings.Repeat("x", 6000))}, false)
	if errName(err) != "QuotaExceededError" {
		t.Fatalf("over quota: %v", err)
	}
	if s.Usage() != u1 {
		t.Fatalf("usage changed by a failed put: %d", s.Usage())
	}
	// replacing an entry frees its bytes first
	if err := s.Put(id, []Entry{ent("https://x.test/1", strings.Repeat("y", 8000))}, false); err != nil {
		t.Fatalf("replace within quota: %v", err)
	}
	if changes == 0 {
		t.Error("OnChange not called")
	}
	quota = 0
	op := Entry{Request: *get("https://other.test/img"), Response: Response{Type: "opaque", NullBody: true}}
	before := s.Usage()
	if err := s.Put(id, []Entry{op}, false); err != nil {
		t.Fatal(err)
	}
	pad := s.Usage() - before
	if pad < 0 || pad > PaddingRange+1024 {
		t.Fatalf("opaque padding %d", pad)
	}
	es, _ := s.Match(id, get("https://other.test/img"), QueryOptions{}, 1, true)
	if len(es) != 1 || es[0].Response.Type != "opaque" || !es[0].Response.NullBody || len(es[0].Response.Body) != 0 {
		t.Fatalf("opaque match %+v", es)
	}
}

func TestCacheLimits(t *testing.T) {
	s := New(Options{})
	for i := 0; i < MaxCaches; i++ {
		mustOpen(t, s, strconv.Itoa(i))
	}
	if _, err := s.Open("one-too-many"); errName(err) != "QuotaExceededError" {
		t.Fatalf("too many caches: %v", err)
	}
	id := mustOpen(t, s, "0")
	batch := make([]Entry, 0, MaxEntriesPerCache+1)
	for i := 0; i <= MaxEntriesPerCache; i++ {
		batch = append(batch, ent("https://x.test/"+strconv.Itoa(i), ""))
	}
	if err := s.Put(id, batch, true); errName(err) != "QuotaExceededError" {
		t.Fatalf("too many entries: %v", err)
	}
	if err := s.Put(id, batch[:MaxEntriesPerCache], true); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(id, batch[MaxEntriesPerCache:], true); errName(err) != "QuotaExceededError" {
		t.Fatalf("entry past the cap: %v", err)
	}
}

func TestCachePersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "b", FileName)
	s := New(Options{Path: path, KV: kv.Options{NoSync: true}})
	id := mustOpen(t, s, "v1")
	big := bytes.Repeat([]byte("z"), 100000)
	e := ent("https://x.test/big", "")
	e.Response.Body = big
	if err := s.Put(id, []Entry{e, ent("https://x.test/small", "s", Header{"content-type", "text/plain"})}, false); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, s, "v2")
	u := s.Usage()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Names(); err == nil {
		t.Fatal("closed storage answered")
	}

	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	names, err := s.Names()
	if err != nil || strings.Join(names, ",") != "v1,v2" {
		t.Fatalf("names %v %v", names, err)
	}
	if s.Usage() != u {
		t.Errorf("usage %d, was %d", s.Usage(), u)
	}
	id = mustOpen(t, s, "v1")
	es, err := s.Match(id, nil, QueryOptions{}, 0, true)
	if err != nil || len(es) != 2 || !bytes.Equal(es[0].Response.Body, big) || string(es[1].Response.Body) != "s" {
		t.Fatalf("after reopen: %d %v", len(es), err)
	}
	if v, _ := headerValue(es[1].Response.Header, "content-type"); v != "text/plain" {
		t.Errorf("headers lost: %+v", es[1].Response.Header)
	}
	// new IDs do not reuse old ones
	mustOpen(t, s, "v3")
	s.Delete("v2")
	s.Close()

	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	names, _ = s.Names()
	if strings.Join(names, ",") != "v1,v3" {
		t.Fatalf("names %v", names)
	}
	s.DeleteAll()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("store file left after DeleteAll: %v", err)
	}
	if es, _ := s.Match(id, nil, QueryOptions{}, 0, false); len(es) != 0 {
		t.Error("stale handle after DeleteAll")
	}
	names, _ = s.Names()
	if len(names) != 0 || s.Usage() != 0 {
		t.Errorf("after DeleteAll: %v %d", names, s.Usage())
	}
	// a cache created after the wipe is not reachable through old IDs
	mustOpen(t, s, "fresh")
	if err := s.Put(id, []Entry{ent("https://x.test/1", "1")}, false); errName(err) != "InvalidStateError" {
		t.Errorf("stale handle wrote: %v", err)
	}
	s.Close()
}

// TestCacheLoadRepairs: corrupt and orphaned records are dropped on load.
func TestCacheLoadRepairs(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := New(Options{Path: path, KV: kv.Options{NoSync: true}})
	id := mustOpen(t, s, "c")
	s.Put(id, []Entry{ent("https://x.test/1", "one"), ent("https://x.test/2", "two")}, false)
	s.Close()

	st, err := kv.Open(path, kv.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := st.Begin()
	tx.Put(entryKey(keyMeta, 1, 1), []byte{1, 2, 3})        // corrupt metadata of the first entry
	tx.Put(entryKey(keyMeta, 99, 1), encodeMeta(&meta{}))   // unknown cache
	tx.Put(entryKey(keyBody, 1, 77), []byte("orphan"))      // body without metadata
	tx.Put([]byte{0x09, 1}, []byte("unknown"))              // unknown key kind
	tx.Put(cacheKey(5000), encodeCacheRec("beyond nextID")) // ID never handed out
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}
	st.Close()

	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	names, _ := s.Names()
	if strings.Join(names, ",") != "c" {
		t.Fatalf("names %v", names)
	}
	id = mustOpen(t, s, "c")
	es, _ := s.Match(id, nil, QueryOptions{}, 0, true)
	if bodies(es) != "two" {
		t.Fatalf("entries after repair: %q", bodies(es))
	}
	s.Close()
	st, _ = kv.Open(path, kv.Options{NoSync: true})
	defer st.Close()
	for _, k := range [][]byte{entryKey(keyMeta, 99, 1), entryKey(keyBody, 1, 77), {0x09, 1}, cacheKey(5000), entryKey(keyMeta, 1, 1)} {
		if st.Has(k) {
			t.Errorf("garbage key %x kept", k)
		}
	}
}

func TestCacheCorruptHeaderResets(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	st, _ := kv.Open(path, kv.Options{NoSync: true})
	tx := st.Begin()
	tx.Put([]byte{keyHeader}, []byte("garbage"))
	tx.Put(cacheKey(1), encodeCacheRec("x"))
	tx.Commit(false)
	st.Close()
	s := New(Options{Path: path, KV: kv.Options{NoSync: true}})
	defer s.Close()
	if names, err := s.Names(); err != nil || len(names) != 0 {
		t.Fatalf("names %v %v", names, err)
	}
	mustOpen(t, s, "ok")
}

func TestCacheRunQueue(t *testing.T) {
	s := New(Options{})
	done := make(chan int, 10)
	for i := 0; i < 10; i++ {
		i := i
		if !s.Run(func() { done <- i }) {
			t.Fatal("Run refused")
		}
	}
	for i := 0; i < 10; i++ {
		if got := <-done; got != i {
			t.Fatalf("order: got %d want %d", got, i)
		}
	}
	if !s.Run(func() { panic("boom") }) {
		t.Fatal("Run refused")
	}
	ok := make(chan bool)
	s.Run(func() { ok <- true })
	<-ok
	if !s.Reserve(MaxPendingBytes) || s.Reserve(1) {
		t.Fatal("reserve")
	}
	s.Release(MaxPendingBytes)
	if !s.Reserve(1) {
		t.Fatal("reserve after release")
	}
	s.Close()
	if s.Run(func() {}) {
		t.Fatal("Run after Close")
	}
}

func TestMetaRoundTrip(t *testing.T) {
	m := &meta{Entry: ent("https://x.test/a?b", "", Header{"a", "1"}, Header{"vary", "x"}), bodyLen: 7, padding: 3}
	m.Request.Header = []Header{{"accept", "*/*"}}
	m.Request.Referrer = "about:client"
	m.Response.Redirected = true
	m.Response.Body = nil
	b := encodeMeta(m)
	got, err := decodeMeta(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encodeMeta(got), b) {
		t.Fatal("round trip differs")
	}
	for i := range b {
		if _, err := decodeMeta(b[:i]); err == nil {
			t.Fatalf("truncated record (%d bytes) accepted", i)
		}
	}
	if _, err := decodeMeta(append(b, 0)); err == nil {
		t.Fatal("trailing byte accepted")
	}
}

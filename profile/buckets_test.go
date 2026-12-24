package profile

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile/idb"
)

const testWait = 10 * time.Second

// idbPut creates database name (version 1) with object store "s" holding
// value under key 1. With keep the connection stays open and is
// returned, with its forced-close counter.
func idbPut(t *testing.T, f *idb.Factory, name string, value []byte, keep bool) (*idb.Conn, *atomic.Int32, error) {
	t.Helper()
	type upg struct {
		c  *idb.Conn
		tx *idb.Txn
	}
	upc := make(chan upg, 1)
	done := make(chan *idb.Conn, 1)
	fail := make(chan *idb.Error, 1)
	forced := &atomic.Int32{}
	r := f.Open(name, 1, nil, idb.RequestCallbacks{
		Upgrade: func(c *idb.Conn, tx *idb.Txn, _ uint64) { upc <- upg{c, tx} },
		Success: func(c *idb.Conn, _ uint64) { done <- c },
		Error:   func(e *idb.Error) { fail <- e },
	}, idb.ConnCallbacks{ForcedClose: func() { forced.Add(1) }})
	// after an upgrade the agent itself reports success (the request's
	// final event) and calls Done: there is no Success callback
	select {
	case u := <-upc:
		st, err := u.tx.CreateStore("s", idb.KeyPath{}, false)
		if err != nil {
			t.Fatal(err)
		}
		k := idb.NumberKey(1)
		if _, err := u.tx.Put(st.ID, value, &k, false); err != nil {
			t.Fatal(err)
		}
		commitErr := u.tx.Commit(true)
		r.Done()
		c := u.c
		if commitErr != nil || !keep {
			c.Close()
			c = nil
		}
		return c, forced, commitErr
	case c := <-done:
		t.Fatalf("open %s: database exists", name)
		c.Close()
	case e := <-fail:
		t.Fatalf("open %s: %v", name, e)
	case <-time.After(testWait):
		t.Fatalf("open %s: no upgrade", name)
	}
	return nil, nil, nil
}

// idbGet reads key 1 of store "s" of database name (nil if missing).
func idbGet(t *testing.T, f *idb.Factory, name string) []byte {
	t.Helper()
	done := make(chan *idb.Conn, 1)
	fail := make(chan *idb.Error, 1)
	upg := make(chan *idb.Txn, 1)
	r := f.Open(name, 0, nil, idb.RequestCallbacks{
		Upgrade: func(c *idb.Conn, tx *idb.Txn, _ uint64) { upg <- tx },
		Success: func(c *idb.Conn, _ uint64) { done <- c },
		Error:   func(e *idb.Error) { fail <- e },
	}, idb.ConnCallbacks{})
	var c *idb.Conn
	select {
	case c = <-done:
	case tx := <-upg: // the database does not exist
		tx.Abort()
		tx.Conn().Close()
		r.Done()
		return nil
	case <-fail:
		return nil
	case <-time.After(testWait):
		t.Fatalf("open %s: timeout", name)
	}
	defer c.Close()
	st := c.Schema().Store("s")
	if st == nil {
		return nil
	}
	started := make(chan struct{}, 1)
	tx, err := c.Transaction([]string{"s"}, idb.ReadOnly, func() { started <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(testWait):
		t.Fatal("transaction did not start")
	}
	rec, ok, err := tx.Get(idb.Source{Store: st.ID}, idb.OnlyRange(idb.NumberKey(1)), false)
	if err != nil {
		t.Fatal(err)
	}
	tx.Commit(false)
	if !ok {
		return nil
	}
	return rec.Value
}

func TestSiteOfAndStorageKey(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.example.com":        "https://example.com",
		"https://a.b.example.co.uk:8443": "https://example.co.uk",
		"http://EXAMPLE.com/path?q":      "http://example.com",
		"http://127.0.0.1:8080":          "http://127.0.0.1",
		"http://[::1]:80":                "http://[::1]",
		"https://localhost":              "https://localhost",
		"https://a.test":                 "https://a.test",
		"null":                           "",
		"":                               "",
		"data:text/html,x":               "",
		"javascript:alert(1)":            "",
		"https://":                       "",
	} {
		if got := SiteOf(in); got != want {
			t.Errorf("SiteOf(%q) = %q, want %q", in, got, want)
		}
	}
	fp := StorageKey{TopSite: "https://example.com", Origin: "https://www.example.com"}
	tp := StorageKey{TopSite: "https://other.org", Origin: "https://www.example.com"}
	if !fp.Valid() || !fp.FirstParty() || !tp.Valid() || tp.FirstParty() {
		t.Error("key classification")
	}
	for _, k := range []StorageKey{{"", "https://a.com"}, {"https://a.com", "null"}, {"https://www.a.com", "https://a.com"},
		{"https://a.com", ""}, {"https://a.com", "https://" + strings.Repeat("a", 5000) + ".com"}} {
		if k.Valid() {
			t.Errorf("%+v valid", k)
		}
	}
	if p := OpenInMemory(); p.StorageBucket(StorageKey{"https://a.com", "null"}) != nil {
		t.Error("opaque origin got a bucket")
	}
	if fp.id() == tp.id() || len(fp.id()) != 32 {
		t.Error("bucket ids")
	}
}

func TestQuotaMath(t *testing.T) {
	const gib = 1 << 30
	cases := []struct{ total, free, used, per, global int64 }{
		{2000 * gib, 1000 * gib, 0, MaxBucketQuota, MaxGlobalQuota},       // big disk: caps
		{10 * gib, 4 * gib, 0, gib, 4 * gib / 100 * 33},                   // 10% of disk; 33% of free
		{10 * gib, 100, 0, 33, 33},                                        // nearly full: per <= global
		{100 * gib, 4 * gib, 3 * gib, MaxBucketQuota, 7 * gib / 100 * 33}, // own usage counts as free
	}
	for _, c := range cases {
		per, global := diskLimits(c.total, c.free, c.used)
		if per != c.per || global != c.global {
			t.Errorf("diskLimits(%d, %d, %d) = %d, %d; want %d, %d", c.total, c.free, c.used, per, global, c.per, c.global)
		}
	}
	if q := effectiveQuota(100, 1000, 950); q != 50 {
		t.Errorf("effectiveQuota = %d, want 50", q)
	}
	if q := effectiveQuota(100, 1000, 0); q != 100 {
		t.Errorf("effectiveQuota = %d, want 100", q)
	}
	if q := effectiveQuota(100, 1000, 5000); q != 1 {
		t.Errorf("effectiveQuota over the cap = %d, want 1", q)
	}
	p := OpenInMemory()
	if per, global := p.sm.limits(0); per != MemoryBucketQuota || global != MemoryGlobalQuota {
		t.Errorf("in-memory limits %d %d", per, global)
	}
}

func TestBucketQuotaEnforced(t *testing.T) {
	p := OpenInMemory()
	p.sm.limitsHook = func(int64) (int64, int64) { return 300 << 10, 500 << 10 }
	a := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	b := p.StorageBucket(StorageKey{"https://a.com", "https://b.com"})
	if p.StorageBucket(StorageKey{"https://a.com", "https://a.com"}) != a {
		t.Fatal("bucket not shared")
	}
	if _, _, err := idbPut(t, a.IndexedDB(), "db", make([]byte, 250<<10), false); err != nil {
		t.Fatal(err)
	}
	ua, qa := a.Estimate()
	if ua < 250<<10 || qa != 300<<10 {
		t.Fatalf("a: usage %d quota %d", ua, qa)
	}
	ub, qb := b.Estimate()
	if ub != 0 || qb != 500<<10-ua {
		t.Fatalf("b: usage %d quota %d, want 0, %d", ub, qb, 500<<10-ua)
	}
	// per-bucket quota
	if _, _, err := idbPut(t, a.IndexedDB(), "db2", make([]byte, 100<<10), false); err == nil || !strings.Contains(err.Error(), "QuotaExceeded") {
		t.Fatalf("a over its quota: %v", err)
	}
	// global quota: space of evictable buckets counts as available,
	// that of persisted buckets does not
	p.Bookmarks().Add("https://a.com/", "a")
	if !a.Persist() {
		t.Fatal("persist")
	}
	if _, _, err := idbPut(t, b.IndexedDB(), "db", make([]byte, 280<<10), false); err == nil || !strings.Contains(err.Error(), "QuotaExceeded") {
		t.Fatalf("b over the global quota: %v", err)
	}
	if _, _, err := idbPut(t, b.IndexedDB(), "db3", make([]byte, 100<<10), false); err != nil {
		t.Fatalf("b within quota: %v", err)
	}
	// c takes the buckets over the global quota: b (least recently used,
	// not persisted) is evicted
	c := p.StorageBucket(StorageKey{"https://c.com", "https://c.com"})
	if _, _, err := idbPut(t, c.IndexedDB(), "db", make([]byte, 180<<10), false); err != nil {
		t.Fatalf("c: %v", err)
	}
	p.sm.evictWG.Wait()
	if u, _ := b.Estimate(); u != 0 {
		t.Errorf("b not evicted: %d", u)
	}
	if u, _ := a.Estimate(); u == 0 {
		t.Error("persisted bucket evicted")
	}
	if v := idbGet(t, c.IndexedDB(), "db"); len(v) != 180<<10 {
		t.Error("c lost its data")
	}
}

func TestEvictionLRU(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	defer p.Close()
	limit := int64(1 << 40)
	p.sm.limitsHook = func(int64) (int64, int64) { return 1 << 30, atomic.LoadInt64(&limit) }
	keys := map[string]StorageKey{}
	bk := map[string]*Bucket{}
	for _, n := range []string{"persisted", "inuse", "old", "mid", "new"} {
		keys[n] = StorageKey{"https://" + n + ".com", "https://" + n + ".com"}
		bk[n] = p.StorageBucket(keys[n])
	}
	if _, err := p.Bookmarks().Add("https://www.persisted.com/", "p"); err != nil {
		t.Fatal(err)
	}
	if !bk["persisted"].Persist() {
		t.Fatal("persist")
	}
	var conn *idb.Conn
	for _, n := range []string{"persisted", "inuse", "old", "mid", "new"} {
		c, _, err := idbPut(t, bk[n].IndexedDB(), "db", make([]byte, 50<<10), n == "inuse")
		if err != nil {
			t.Fatal(err)
		}
		if c != nil {
			conn = c
		}
	}
	base := time.Now().Add(-time.Hour)
	p.sm.mu.Lock()
	for i, n := range []string{"persisted", "inuse", "old", "mid", "new"} {
		bk[n].lastUsed = base.Add(time.Duration(i) * time.Minute)
	}
	total := p.sm.total
	p.sm.mu.Unlock()
	if total < 250<<10 {
		t.Fatalf("total usage %d", total)
	}
	// room for all but ~1.5 buckets: "old" and "mid" go (persisted and
	// in-use buckets are skipped even though they are older)
	atomic.StoreInt64(&limit, total-75<<10)
	got := p.sm.evict()
	if len(got) != 2 || got[0] != keys["old"] || got[1] != keys["mid"] {
		t.Fatalf("evicted %v", got)
	}
	if v := idbGet(t, bk["old"].IndexedDB(), "db"); v != nil {
		t.Error("evicted bucket still has data")
	}
	for _, n := range []string{"persisted", "inuse", "new"} {
		if v := idbGet(t, bk[n].IndexedDB(), "db"); len(v) != 50<<10 {
			t.Errorf("%s lost its data", n)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "storage", "idb", keys["old"].id(), bucketMetaName)); !os.IsNotExist(err) {
		t.Errorf("evicted bucket.json: %v", err)
	}
	// automatic eviction on change: only "new" is left to evict
	conn.Close()
	atomic.StoreInt64(&limit, 120<<10)
	if _, _, err := idbPut(t, bk["inuse"].IndexedDB(), "db2", []byte("x"), false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(testWait)
	for {
		p.sm.evictWG.Wait()
		if bk["new"].Estimate(); bk["new"].usage == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if u, _ := bk["persisted"].Estimate(); u == 0 {
		t.Error("persisted bucket evicted")
	}
	if u, _ := bk["new"].Estimate(); u != 0 {
		t.Error("automatic eviction did not run")
	}
}

func TestPersistViaBookmark(t *testing.T) {
	p := OpenInMemory()
	b := p.StorageBucket(StorageKey{"https://example.com", "https://app.example.com"})
	third := p.StorageBucket(StorageKey{"https://other.org", "https://app.example.com"})
	if b.Persist() || b.Persisted() {
		t.Fatal("persisted without bookmark")
	}
	p.Bookmarks().Add("https://example.com.evil.org/", "lookalike")
	p.Bookmarks().Add("http://example.com/", "insecure")
	if b.Persist() {
		t.Fatal("lookalike or other-scheme bookmark granted persistence")
	}
	p.Bookmarks().Add("https://www.example.com/page?x=1", "ok")
	if !b.Persist() || !b.Persisted() {
		t.Fatal("bookmarked site not persisted")
	}
	if third.Persist() {
		t.Fatal("third-party bucket persisted")
	}
}

func TestBucketSurvivesReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	key := StorageKey{"https://example.com", "https://example.com"}
	p := open(t, dir)
	p.Bookmarks().Add("https://example.com/", "e")
	b := p.StorageBucket(key)
	if _, _, err := idbPut(t, b.IndexedDB(), "db", []byte("hello"), false); err != nil {
		t.Fatal(err)
	}
	b.Persist()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	bdir := filepath.Join(dir, "storage", "idb", key.id())
	raw, err := os.ReadFile(filepath.Join(bdir, bucketMetaName))
	if err != nil {
		t.Fatal(err)
	}
	var meta bucketMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Top != key.TopSite || meta.Origin != key.Origin || !meta.Persisted || meta.Usage <= 0 {
		t.Fatalf("bucket.json: %s", raw)
	}
	// (Windows has no POSIX modes: the profile directory's ACL protects it)
	if st, err := os.Stat(bdir); err != nil || st.Mode().Perm() != 0o700 && runtime.GOOS != "windows" {
		t.Fatalf("bucket dir: %v %v", st.Mode(), err)
	}
	if st, err := os.Stat(filepath.Join(bdir, bucketMetaName)); err != nil || st.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("bucket.json mode: %v", err)
	}

	p = open(t, dir)
	defer p.Close()
	if su := p.SiteDataUsage(); len(su) != 1 || su[0].Site != "https://example.com" || su[0].Bytes <= 0 || !su[0].Persisted {
		t.Fatalf("SiteDataUsage %+v", su)
	}
	b = p.StorageBucket(key)
	if !b.Persisted() {
		t.Error("persisted flag lost")
	}
	if v := idbGet(t, b.IndexedDB(), "db"); string(v) != "hello" {
		t.Fatalf("value after reopen: %q", v)
	}
	// a write after Close goes nowhere
	p.Close()
	b2 := p.StorageBucket(StorageKey{"https://late.com", "https://late.com"})
	idbPut(t, b2.IndexedDB(), "db", []byte("x"), false)
	if _, err := os.Stat(filepath.Join(dir, "storage", "idb", StorageKey{"https://late.com", "https://late.com"}.id())); !os.IsNotExist(err) {
		t.Error("bucket written after Close")
	}
}

func TestClearSiteData(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	keys := []StorageKey{
		{"https://a.com", "https://a.com"},     // 0: a first party
		{"https://c.com", "https://www.a.com"}, // 1: a under c
		{"https://a.com", "https://b.com"},     // 2: b under a
		{"https://b.com", "https://b.com"},     // 3: b first party
		{"https://d.com", "https://d.com"},     // 4: d
	}
	for _, k := range keys {
		if _, _, err := idbPut(t, p.StorageBucket(k).IndexedDB(), "db", []byte("v"), false); err != nil {
			t.Fatal(err)
		}
		p.LocalStorageFor(k).Set("k", "v")
	}
	p.Close()

	// unloaded areas and buckets (fresh profile), plus one open connection
	p = open(t, dir)
	defer p.Close()
	_, forced, err := idbPut(t, p.StorageBucket(keys[0]).IndexedDB(), "open", []byte("v"), true)
	if err != nil {
		t.Fatal(err)
	}
	p.ClearSiteData("https://www.a.com/whatever") // reduced to the site
	if forced.Load() != 1 {
		t.Errorf("open connection not force-closed: %d", forced.Load())
	}
	has := func(k StorageKey) (idbData, ls bool) {
		v := idbGet(t, p.StorageBucket(k).IndexedDB(), "db")
		_, ok := p.LocalStorageFor(k).Get("k")
		return v != nil, ok
	}
	for i, want := range []bool{false, false, false, true, true} {
		if d, l := has(keys[i]); d != want || l != want {
			t.Errorf("after ClearSiteData(a): key %d idb=%v ls=%v, want %v", i, d, l, want)
		}
	}
	p.ClearOriginData("https://b.com")
	if d, l := has(keys[3]); d || l {
		t.Error("ClearOriginData left data")
	}
	if d, l := has(keys[4]); !d || !l {
		t.Error("ClearOriginData removed another origin")
	}
	if su := p.SiteDataUsage(); len(su) != 1 || su[0].Site != "https://d.com" {
		t.Errorf("SiteDataUsage %+v", su)
	}
	// an orphan bucket directory (no bucket.json) goes with ClearAll
	orphan := filepath.Join(dir, "storage", "idb", strings.Repeat("0", 32))
	os.MkdirAll(orphan, 0o700)
	os.WriteFile(filepath.Join(orphan, "x.idb"), []byte("junk"), 0o600)
	p.ClearAllSiteData()
	if d, l := has(keys[4]); d || l {
		t.Error("ClearAllSiteData left data")
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Error("orphan bucket directory kept")
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "localstorage")); len(ents) != 0 {
		t.Errorf("localStorage files left: %d", len(ents))
	}
	if su := p.SiteDataUsage(); len(su) != 0 {
		t.Errorf("SiteDataUsage after ClearAll %+v", su)
	}
}

func TestPartitionedLocalStorageFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	sdir := filepath.Join(dir, "localstorage")
	os.MkdirAll(sdir, 0o700)
	// data from before partitioning: the origin's first-party data
	os.WriteFile(filepath.Join(sdir, storageFileName("https://www.b.com")),
		[]byte(`{"version":1,"origin":"https://www.b.com","items":[{"k":"old","v":"1"}]}`), 0o600)
	p := open(t, dir)
	fp := StorageKey{"https://b.com", "https://www.b.com"}
	tp := StorageKey{"https://a.com", "https://www.b.com"}
	if v, _ := p.LocalStorageFor(fp).Get("old"); v != "1" {
		t.Fatal("first-party area lost pre-partitioning data")
	}
	if p.LocalStorage("https://www.b.com") != p.LocalStorageFor(fp) {
		t.Fatal("LocalStorage(origin) is not the first-party area")
	}
	third := p.LocalStorageFor(tp)
	if _, ok := third.Get("old"); ok || third.TopSite() != "https://a.com" {
		t.Fatal("third-party area sees first-party data")
	}
	third.Set("k", "3p")
	if p.LocalStorageFor(StorageKey{"https://x.org", "https://www.b.com"}).Len() != 0 {
		t.Fatal("partitions share an area")
	}
	p.Close()
	raw, err := os.ReadFile(filepath.Join(sdir, partitionedStorageFileName("https://a.com", "https://www.b.com")))
	if err != nil || !bytes.Contains(raw, []byte(`"top":"https://a.com"`)) {
		t.Fatalf("third-party file: %s %v", raw, err)
	}
	// a third-party file copied over the first-party name is rejected,
	// and vice versa
	os.WriteFile(filepath.Join(sdir, storageFileName("https://www.b.com")), raw, 0o600)
	os.WriteFile(filepath.Join(sdir, partitionedStorageFileName("https://c.com", "https://www.b.com")),
		[]byte(`{"version":1,"origin":"https://www.b.com","items":[{"k":"x","v":"1"}]}`), 0o600)
	p = open(t, dir)
	defer p.Close()
	if p.LocalStorageFor(fp).Len() != 0 || p.LocalStorageFor(StorageKey{"https://c.com", "https://www.b.com"}).Len() != 0 {
		t.Error("area accepted a file of another partition")
	}
	if v, _ := p.LocalStorageFor(tp).Get("k"); v != "3p" {
		t.Error("third-party area not persisted")
	}
	if p.LocalStorageFor(StorageKey{"https://a.com", "null"}) != nil || p.LocalStorageFor(StorageKey{"", "https://b.com"}) != nil {
		t.Error("invalid key got an area")
	}
}

func TestCorruptBucketMetaIgnored(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	key := StorageKey{"https://example.com", "https://example.com"}
	idir := filepath.Join(dir, "storage", "idb")
	for name, data := range map[string]string{
		key.id():                  `{"version":1,"top":"https://exam`,
		strings.Repeat("a", 32):   `{"version":1,"top":"https://example.com","origin":"https://example.com","usage":5}`, // wrong dir
		strings.Repeat("b", 32):   `{"version":1,"top":"https://www.x.com","origin":"https://x.com","usage":5}`,         // bad site
		strings.Repeat("c", 32):   `[1,2,3]`,
		".trash-0123456789abcdef": `junk`,
	} {
		os.MkdirAll(filepath.Join(idir, name), 0o700)
		os.WriteFile(filepath.Join(idir, name, bucketMetaName), []byte(data), 0o600)
	}
	p := open(t, dir)
	defer p.Close()
	if su := p.SiteDataUsage(); len(su) != 0 {
		t.Fatalf("corrupt metadata listed: %+v", su)
	}
	if _, err := os.Stat(filepath.Join(idir, ".trash-0123456789abcdef")); !os.IsNotExist(err) {
		t.Error("trash left")
	}
	b := p.StorageBucket(key)
	if _, _, err := idbPut(t, b.IndexedDB(), "db", []byte("v"), false); err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(idir, key.id(), bucketMetaName))
	var meta bucketMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Origin != key.Origin {
		t.Fatalf("bucket.json not rewritten: %s", raw)
	}
}

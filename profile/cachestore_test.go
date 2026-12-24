package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"browser/profile/cachestore"
)

func cachePut(t *testing.T, b *Bucket, cache, url string, size int) error {
	t.Helper()
	cs := b.CacheStorage()
	id, err := cs.Open(cache)
	if err != nil {
		return err
	}
	return cs.Put(id, []cachestore.Entry{{
		Request:  cachestore.Request{URL: url, Method: "GET"},
		Response: cachestore.Response{Type: "basic", Status: 200, Body: make([]byte, size)},
	}}, false)
}

func cacheHas(t *testing.T, b *Bucket, cache, url string) bool {
	t.Helper()
	cs := b.CacheStorage()
	if ok, _ := cs.Has(cache); !ok {
		return false
	}
	id, err := cs.Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	es, err := cs.Match(id, &cachestore.Request{URL: url, Method: "GET"}, cachestore.QueryOptions{}, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	return len(es) == 1
}

func isQuota(err error) bool {
	var e *cachestore.Error
	return errors.As(err, &e) && e.Name == "QuotaExceededError"
}

// TestCacheStorageSharesBucketQuota: the Cache API and IndexedDB share
// the bucket's quota, usage and estimate.
func TestCacheStorageSharesBucketQuota(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	p.sm.limitsHook = func(int64) (int64, int64) { return 300 << 10, 1 << 30 }
	a := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	if err := cachePut(t, a, "v1", "https://a.com/big", 200<<10); err != nil {
		t.Fatal(err)
	}
	u, q := a.Estimate()
	if u < 200<<10 || q != 300<<10 || a.CacheUsage() != u {
		t.Fatalf("estimate %d/%d, cache part %d", u, q, a.CacheUsage())
	}
	// IndexedDB gets what the caches leave
	if _, _, err := idbPut(t, a.IndexedDB(), "db", make([]byte, 150<<10), false); err == nil {
		t.Fatal("IndexedDB write past the shared quota succeeded")
	}
	if _, _, err := idbPut(t, a.IndexedDB(), "db2", make([]byte, 50<<10), false); err != nil {
		t.Fatalf("IndexedDB within the shared quota: %v", err)
	}
	// and the caches what IndexedDB leaves
	if err := cachePut(t, a, "v1", "https://a.com/more", 60<<10); !isQuota(err) {
		t.Fatalf("cache write past the shared quota: %v", err)
	}
	if err := cachePut(t, a, "v1", "https://a.com/small", 10<<10); err != nil {
		t.Fatalf("cache write within quota: %v", err)
	}
	u2, _ := a.Estimate()
	if u2 < 260<<10 || u2 > 300<<10 {
		t.Fatalf("combined usage %d", u2)
	}
	if su := p.SiteDataUsage(); len(su) != 1 || su[0].Bytes != u2 {
		t.Errorf("SiteDataUsage %+v, want %d", su, u2)
	}
}

// TestCacheStoragePersistsAndClears: caches survive a profile restart
// and go with ClearSiteData, ClearOriginData, ClearAllSiteData and
// clear-on-exit; the usage is remembered in bucket.json.
func TestCacheStoragePersistsAndClears(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	keys := []StorageKey{
		{"https://a.com", "https://a.com"},
		{"https://c.com", "https://www.a.com"},
		{"https://b.com", "https://b.com"},
		{"https://d.com", "https://d.com"},
	}
	for _, k := range keys {
		if err := cachePut(t, p.StorageBucket(k), "c", "https://x/1", 1000); err != nil {
			t.Fatal(err)
		}
	}
	// one bucket with IndexedDB too
	if _, _, err := idbPut(t, p.StorageBucket(keys[2]).IndexedDB(), "db", []byte("v"), false); err != nil {
		t.Fatal(err)
	}
	p.Close()

	p = open(t, dir)
	if su := p.SiteDataUsage(); len(su) != 3 {
		t.Fatalf("usage after restart (from bucket.json) %+v", su)
	}
	for i, k := range keys {
		if !cacheHas(t, p.StorageBucket(k), "c", "https://x/1") {
			t.Fatalf("key %d lost its cache", i)
		}
	}
	p.ClearSiteData("https://a.com")
	for i, want := range []bool{false, false, true, true} {
		if got := cacheHas(t, p.StorageBucket(keys[i]), "c", "https://x/1"); got != want {
			t.Errorf("after ClearSiteData(a): key %d has=%v want %v", i, got, want)
		}
	}
	p.ClearOriginData("https://b.com")
	if cacheHas(t, p.StorageBucket(keys[2]), "c", "https://x/1") || idbGet(t, p.StorageBucket(keys[2]).IndexedDB(), "db") != nil {
		t.Error("ClearOriginData(b) left data")
	}
	p.Close()

	// a bucket whose store was never opened in this session
	p = open(t, dir)
	if !cacheHas(t, p.StorageBucket(keys[3]), "c", "https://x/1") {
		t.Fatal("d lost its cache")
	}
	p.Close()
	p = open(t, dir)
	p.ClearAllSiteData()
	if su := p.SiteDataUsage(); len(su) != 0 {
		t.Errorf("SiteDataUsage after ClearAll %+v", su)
	}
	if cacheHas(t, p.StorageBucket(keys[3]), "c", "https://x/1") {
		t.Error("ClearAllSiteData left a cache")
	}
	p.Close()
	ents, _ := os.ReadDir(filepath.Join(dir, "storage", "idb"))
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(dir, "storage", "idb", e.Name(), cachestore.FileName)); err == nil {
			t.Errorf("cache store left in %s", e.Name())
		}
	}
}

// TestCacheStorageEviction: buckets holding only caches are evicted like
// IndexedDB buckets when the profile exceeds its global quota.
func TestCacheStorageEviction(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	p.sm.limitsHook = func(int64) (int64, int64) { return 1 << 30, 500 << 10 }
	a := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	b := p.StorageBucket(StorageKey{"https://b.com", "https://b.com"})
	if err := cachePut(t, a, "c", "https://a.com/1", 300<<10); err != nil {
		t.Fatal(err)
	}
	if err := cachePut(t, b, "c", "https://b.com/1", 300<<10); err != nil {
		t.Fatal(err)
	}
	p.sm.evictWG.Wait()
	if cacheHas(t, a, "c", "https://a.com/1") {
		t.Error("least recently used bucket not evicted")
	}
	if !cacheHas(t, b, "c", "https://b.com/1") {
		t.Error("newest bucket evicted")
	}
}

// TestCacheStoragePrivateMemoryOnly: an in-memory profile keeps caches in
// memory and drops them on close.
func TestCacheStoragePrivateMemoryOnly(t *testing.T) {
	p := OpenInMemory()
	b := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	if !b.CacheStorage().InMemory() {
		t.Fatal("private profile cache store on disk")
	}
	if err := cachePut(t, b, "c", "https://a.com/1", 10); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if _, err := b.CacheStorage().Names(); err == nil {
		t.Error("cache store usable after close")
	}
}

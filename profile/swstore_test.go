package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"browser/profile/swstore"
)

func swPut(t *testing.T, b *Bucket, scope string, size int) error {
	t.Helper()
	return b.ServiceWorkers().Put(&swstore.Registration{Scope: scope, Active: &swstore.Version{
		ScriptURL: scope + "sw.js",
		Resources: []swstore.Resource{{URL: scope + "sw.js", Body: make([]byte, size)}},
	}})
}

func swScopes(t *testing.T, b *Bucket) int {
	t.Helper()
	l, err := b.ServiceWorkers().List()
	if err != nil {
		t.Fatal(err)
	}
	return len(l)
}

func isSWQuota(err error) bool {
	var e *swstore.Error
	return errors.As(err, &e) && e.Name == "QuotaExceededError"
}

// TestServiceWorkersShareBucketQuota: service worker registrations count
// toward the bucket's usage and share its quota with IndexedDB and the
// Cache API.
func TestServiceWorkersShareBucketQuota(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	p.sm.limitsHook = func(int64) (int64, int64) { return 300 << 10, 1 << 30 }
	a := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	if !a.ServiceWorkers().InMemory() {
		t.Fatal("private profile store on disk")
	}
	if err := swPut(t, a, "https://a.com/", 100<<10); err != nil {
		t.Fatal(err)
	}
	if err := cachePut(t, a, "c", "https://a.com/big", 100<<10); err != nil {
		t.Fatal(err)
	}
	u, _ := a.Estimate()
	if a.ServiceWorkerUsage() < 100<<10 || u != a.ServiceWorkerUsage()+a.CacheUsage() {
		t.Fatalf("usage %d, sw part %d, cache part %d", u, a.ServiceWorkerUsage(), a.CacheUsage())
	}
	// each part gets what the others leave
	if err := swPut(t, a, "https://a.com/x/", 120<<10); !isSWQuota(err) {
		t.Fatalf("service worker past the shared quota: %v", err)
	}
	if err := cachePut(t, a, "c", "https://a.com/more", 120<<10); !isQuota(err) {
		t.Fatalf("cache past the shared quota: %v", err)
	}
	if _, _, err := idbPut(t, a.IndexedDB(), "db", make([]byte, 120<<10), false); err == nil {
		t.Fatal("IndexedDB past the shared quota succeeded")
	}
	if err := swPut(t, a, "https://a.com/y/", 20<<10); err != nil {
		t.Fatalf("service worker within quota: %v", err)
	}
	if got := p.ServiceWorkerKeys(); len(got) != 1 || got[0] != a.Key() {
		t.Fatalf("ServiceWorkerKeys %v", got)
	}
	if err := a.ServiceWorkers().Delete("https://a.com/"); err != nil {
		t.Fatal(err)
	}
	if err := a.ServiceWorkers().Delete("https://a.com/y/"); err != nil {
		t.Fatal(err)
	}
	if a.ServiceWorkerUsage() != 0 {
		t.Fatalf("sw usage after delete %d", a.ServiceWorkerUsage())
	}
	if u, _ := a.Estimate(); u != a.CacheUsage() {
		t.Fatalf("usage %d, cache part %d", u, a.CacheUsage())
	}
	if got := p.ServiceWorkerKeys(); len(got) != 0 {
		t.Fatalf("ServiceWorkerKeys after delete %v", got)
	}
}

// TestServiceWorkersPersistAndClear: registrations survive a restart,
// ServiceWorkerKeys knows them from bucket.json, and ClearSiteData /
// ClearAllSiteData drop them (live subscribers are told).
func TestServiceWorkersPersistAndClear(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	keys := []StorageKey{
		{"https://a.com", "https://a.com"},
		{"https://c.com", "https://www.a.com"},
		{"https://b.com", "https://b.com"},
	}
	for _, k := range keys {
		if err := swPut(t, p.StorageBucket(k), k.Origin+"/", 1000); err != nil {
			t.Fatal(err)
		}
	}
	u := p.StorageBucket(keys[2]).ServiceWorkerUsage()
	if u <= 1000 {
		t.Fatalf("sw usage %d", u)
	}
	p.Close()

	p = open(t, dir)
	got := p.ServiceWorkerKeys()
	if len(got) != 3 || got[0] != keys[0] || got[1] != keys[2] || got[2] != keys[1] {
		t.Fatalf("ServiceWorkerKeys after restart %v", got)
	}
	if su := p.SiteDataUsage(); len(su) != 2 {
		t.Fatalf("SiteDataUsage %+v", su)
	}
	b := p.StorageBucket(keys[2])
	if b.ServiceWorkerUsage() != u {
		t.Fatalf("remembered sw usage %d, want %d", b.ServiceWorkerUsage(), u)
	}
	for i, k := range keys {
		if swScopes(t, p.StorageBucket(k)) != 1 {
			t.Fatalf("key %d lost its registration", i)
		}
	}
	notified := 0
	cancel := p.StorageBucket(keys[0]).ServiceWorkers().Subscribe(func() { notified++ })
	defer cancel()
	p.ClearSiteData("https://a.com")
	if notified == 0 {
		t.Error("ClearSiteData did not notify the subscriber")
	}
	for i, want := range []int{0, 0, 1} {
		if got := swScopes(t, p.StorageBucket(keys[i])); got != want {
			t.Errorf("after ClearSiteData(a): key %d has %d registrations, want %d", i, got, want)
		}
	}
	if got := p.ServiceWorkerKeys(); len(got) != 1 || got[0] != keys[2] {
		t.Errorf("ServiceWorkerKeys after ClearSiteData %v", got)
	}
	p.Close()

	// a bucket whose store was never opened in this session
	p = open(t, dir)
	p.ClearAllSiteData()
	if got := p.ServiceWorkerKeys(); len(got) != 0 {
		t.Errorf("ServiceWorkerKeys after ClearAllSiteData %v", got)
	}
	if swScopes(t, p.StorageBucket(keys[2])) != 0 {
		t.Error("ClearAllSiteData left a registration")
	}
	p.Close()
	ents, _ := os.ReadDir(filepath.Join(dir, "storage", "idb"))
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(dir, "storage", "idb", e.Name(), swstore.FileName)); err == nil {
			t.Errorf("service worker store left in %s", e.Name())
		}
	}
}

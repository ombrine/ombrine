package engine

import (
	"sync"

	"browser/profile"
	"browser/profile/cachestore"
	"browser/profile/idb"
)

// Storage partitioning: like Chrome, a document's storage (localStorage,
// sessionStorage, IndexedDB, Cache API) is keyed by (top-level site,
// origin), so a
// third-party frame cannot recognize the user across the sites that
// embed it.

// storageKey returns the document's storage key; memKey keys the
// page's memory areas and buckets. key.TopSite is "" when the top-level
// origin is opaque (sandboxed, data:, file:): such partitions live in
// page memory, never in the profile. ok is false for opaque document
// origins, which have no storage.
func (h *host) storageKey() (key profile.StorageKey, memKey string, ok bool) {
	org := h.ds.org
	if org.IsOpaque() {
		return profile.StorageKey{}, "", false
	}
	key.Origin = org.Serialize()
	top := h.ds.top().org
	if !top.IsOpaque() {
		key.TopSite = profile.SiteOf(top.Serialize())
	}
	if key.TopSite == "" || !key.Valid() {
		key.TopSite = ""
		return key, "opaque-top:" + top.Key() + "\x00" + org.Key(), true
	}
	if h.ds.sameSiteFrameUnderCrossSite() { // isolation.go
		site := key.TopSite
		key.TopSite = ""
		return key, "cross-site-ancestor:" + site + "\x00" + org.Key(), true
	}
	return key, key.TopSite + "\x00" + org.Key(), true
}

// storageBucket is a storage bucket (method set of webapi.StorageBucket):
// *profile.Bucket or *memBucket.
type storageBucket interface {
	IndexedDB() *idb.Factory
	Estimate() (usage, quota int64)
	Persisted() bool
	Persist() bool
}

// StorageBucket returns the document's storage bucket (IndexedDB,
// navigator.storage), nil for opaque origins. With a profile the bucket
// is the profile's (persistent, shared by every page of the partition);
// without one, or under an opaque top-level origin, it is a per-page
// memory bucket. Called on the loop goroutine.
func (h *host) StorageBucket() storageBucket {
	key, memKey, ok := h.storageKey()
	if !ok {
		return nil
	}
	p := h.ds.p
	if prof := p.cfg.Profile; prof != nil && key.TopSite != "" {
		if b := prof.StorageBucket(key); b != nil {
			return b
		}
		return nil // never a typed nil in the interface
	}
	if p.buckets == nil {
		p.buckets = &memBuckets{m: map[string]*memBucket{}}
	}
	if b := p.buckets.get(memKey); b != nil {
		return b
	}
	return nil
}

// Limits of a page's memory buckets.
const (
	memBucketQuota  = 256 << 20
	memBucketsQuota = 1 << 30
	maxMemBuckets   = 1000
)

// memBuckets are a page's in-memory storage buckets. The mutex guards
// the usage accounting, updated from backend callbacks on any goroutine.
type memBuckets struct {
	mu    sync.Mutex
	m     map[string]*memBucket
	total int64
}

func (s *memBuckets) get(key string) *memBucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.m[key]
	if b == nil && len(s.m) < maxMemBuckets {
		b = &memBucket{set: s}
		b.f = idb.NewFactory(idb.Options{Quota: b.quota, OnChange: b.changed})
		b.cs = cachestore.New(cachestore.Options{Quota: b.cacheQuota, OnChange: b.changed})
		s.m[key] = b
	}
	return b
}

// memBucket is an in-memory storage bucket of a page.
type memBucket struct {
	set   *memBuckets
	f     *idb.Factory
	cs    *cachestore.Storage // Cache API (webapi/cachestorage.go)
	usage int64               // IndexedDB + Cache API, guarded by set.mu
}

func (b *memBucket) IndexedDB() *idb.Factory           { return b.f }
func (b *memBucket) CacheStorage() *cachestore.Storage { return b.cs }
func (b *memBucket) CacheUsage() int64                 { return b.cs.Usage() }
func (b *memBucket) Persisted() bool                   { return false }
func (b *memBucket) Persist() bool                     { return false }

func (b *memBucket) Estimate() (usage, quota int64) {
	b.changed()
	b.set.mu.Lock()
	defer b.set.mu.Unlock()
	return b.usage, b.quotaLocked()
}

// quota is the backend's Quota callback (backend lock held: it must not
// call into the factory). IndexedDB gets what the Cache API leaves.
func (b *memBucket) quota() int64 {
	cu, _ := b.cs.LoadedUsage()
	b.set.mu.Lock()
	defer b.set.mu.Unlock()
	return max(b.quotaLocked()-cu, 1)
}

// cacheQuota is the Cache API's Quota callback (no lock held): what
// IndexedDB leaves of the bucket's quota.
func (b *memBucket) cacheQuota() int64 {
	u := b.f.Usage()
	b.set.mu.Lock()
	defer b.set.mu.Unlock()
	return max(b.quotaLocked()-u, 1)
}

func (b *memBucket) quotaLocked() int64 {
	q := memBucketsQuota - (b.set.total - b.usage)
	if q > memBucketQuota {
		q = memBucketQuota
	}
	if q < 1 {
		q = 1 // 0 would mean unlimited
	}
	return q
}

// changed is the backends' OnChange callback (no backend lock held).
func (b *memBucket) changed() {
	cu, _ := b.cs.LoadedUsage()
	u := b.f.Usage() + cu
	b.set.mu.Lock()
	b.set.total += u - b.usage
	b.usage = u
	b.set.mu.Unlock()
}

package profile

import (
	"path/filepath"

	"browser/profile/cachestore"
)

// The Cache API store of a storage bucket (package profile/cachestore):
// <bucket dir>/caches.kv, or memory in private profiles. It shares the
// bucket's quota, usage accounting, eviction and clearing with
// IndexedDB: Bucket.usage is the sum of both parts.

// CacheStorage returns the bucket's Cache API backend (window.caches).
func (b *Bucket) CacheStorage() *cachestore.Storage {
	m := b.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if b.cs == nil {
		path := ""
		if b.dir != "" && !m.closed { // nothing is written after Profile.Close
			path = filepath.Join(b.dir, cachestore.FileName)
		}
		b.cs = cachestore.New(cachestore.Options{
			Path:     path,
			Quota:    b.cacheQuota,
			OnChange: b.cacheChanged,
			OnAccess: b.touch,
		})
	}
	return b.cs
}

// cacheStorage returns the backend if it was created.
func (b *Bucket) cacheStorage() *cachestore.Storage {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	return b.cs
}

// CacheUsage reports the Cache API's part of the bucket's usage, as last
// accounted (navigator.storage.estimate() usageDetails).
func (b *Bucket) CacheUsage() int64 {
	if b.detached {
		return b.detachedCacheUsage()
	}
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	return b.cacheUsage
}

func (b *Bucket) detachedCacheUsage() int64 {
	if cs := b.cacheStorage(); cs != nil {
		if u, ok := cs.LoadedUsage(); ok {
			return u
		}
	}
	return 0
}

// cacheQuota is the store's Quota callback: what IndexedDB leaves of the
// bucket's quota.
func (b *Bucket) cacheQuota() int64 { return b.partQuota(partCache) }

// cacheChanged is the store's OnChange callback.
func (b *Bucket) cacheChanged() {
	cs := b.cacheStorage()
	if cs == nil {
		return
	}
	u, ok := cs.LoadedUsage()
	if !ok {
		u = 0 // wiped
	}
	b.setCacheUsage(u, true)
	b.m.maybeEvict()
}

// setCacheUsage records the Cache API's usage; used marks the bucket
// used now.
func (b *Bucket) setCacheUsage(u int64, used bool) {
	if b.detached {
		return
	}
	m := b.m
	m.mu.Lock()
	changed := u != b.cacheUsage
	m.update(b, func() {
		b.usage += u - b.cacheUsage
		b.cacheUsage = u
	})
	if used {
		b.lastUsed = m.nowLocked()
	}
	if changed || used && b.onDisk {
		m.markDirtyLocked(b)
	}
	m.mu.Unlock()
	if changed || used {
		m.saver.mark()
	}
}

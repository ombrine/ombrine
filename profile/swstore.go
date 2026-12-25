package profile

import (
	"path/filepath"
	"sort"

	"browser/profile/swstore"
)

// The Service Worker registration store of a storage bucket (package
// profile/swstore): <bucket dir>/serviceworkers.kv, or memory in private
// profiles. It shares the bucket's quota, usage accounting, eviction and
// clearing with IndexedDB and the Cache API: Bucket.usage is the sum of
// the three parts, and each part may use what the others leave of the
// bucket's quota.

// ServiceWorkers returns the bucket's Service Worker registration store.
func (b *Bucket) ServiceWorkers() *swstore.Store {
	m := b.m
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := b.resolveLocked()
	if cur.sw == nil {
		path := ""
		if cur.dir != "" && !m.closed { // nothing is written after Profile.Close
			path = filepath.Join(cur.dir, swstore.FileName)
		}
		cur.sw = swstore.New(swstore.Options{
			Path:     path,
			Quota:    cur.swQuota,
			OnChange: cur.swChanged,
			OnAccess: cur.touch,
		})
	}
	return cur.sw
}

// swStore returns the store if it was created.
func (b *Bucket) swStore() *swstore.Store {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	return b.sw
}

// ServiceWorkerUsage reports the service worker part of the bucket's
// usage, as last accounted.
func (b *Bucket) ServiceWorkerUsage() int64 {
	b.m.mu.Lock()
	cur := b.peekLocked()
	if cur == nil {
		b.m.mu.Unlock()
		return 0
	}
	if cur.detached {
		b.m.mu.Unlock()
		return cur.detachedSWUsage()
	}
	u := cur.swUsage
	b.m.mu.Unlock()
	return u
}

func (b *Bucket) detachedSWUsage() int64 {
	if sw := b.swStore(); sw != nil {
		if u, ok := sw.LoadedUsage(); ok {
			return u
		}
	}
	return 0
}

// swQuota is the store's Quota callback: what IndexedDB and the Cache
// API leave of the bucket's quota.
func (b *Bucket) swQuota() int64 { return b.partQuota(partSW) }

// swChanged is the store's OnChange callback.
func (b *Bucket) swChanged() {
	b.usageMu.Lock()
	sw := b.swStore()
	if sw != nil {
		u, ok := sw.LoadedUsage()
		if !ok {
			u = 0 // wiped
		}
		b.setSWUsage(u, true)
	}
	b.usageMu.Unlock()
	if sw != nil {
		b.m.maybeEvict()
	}
}

// setSWUsage records the service worker part of the usage; used marks
// the bucket used now.
func (b *Bucket) setSWUsage(u int64, used bool) {
	if b.detached {
		return
	}
	m := b.m
	m.mu.Lock()
	if b.pruned {
		m.mu.Unlock()
		return
	}
	changed := u != b.swUsage
	m.update(b, func() {
		b.usage += u - b.swUsage
		b.swUsage = u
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

// ServiceWorkerKeys returns the storage keys of the buckets that hold
// service worker registrations (service worker usage > 0), sorted, from
// the bucket table (bucket.json files, read once) without opening any
// store.
func (p *Profile) ServiceWorkerKeys() []StorageKey {
	m := p.sm
	var out []StorageKey
	for _, b := range m.all() {
		m.mu.Lock()
		has := b.swUsage > 0
		m.mu.Unlock()
		if has {
			out = append(out, b.key)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TopSite != out[j].TopSite {
			return out[i].TopSite < out[j].TopSite
		}
		return out[i].Origin < out[j].Origin
	})
	return out
}

package profile

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"browser/profile/cachestore"
	"browser/profile/idb"
	"browser/profile/swstore"
)

// Storage quotas. Chrome lets one origin use up to 60% of the disk; we
// are more conservative because the profile shares the disk with the
// rest of the user's files: a bucket (one origin in one partition) may
// use min(10% of the disk, 2 GiB), and all buckets together
// min(10 GiB, 33% of the space that is free or already used by the
// buckets). In-memory (private) profiles use fixed limits.
const (
	MaxBucketQuota       = 2 << 30   // per-bucket cap, persistent profiles
	MaxGlobalQuota       = 10 << 30  // all buckets, persistent profiles
	MemoryBucketQuota    = 256 << 20 // per-bucket quota, in-memory profiles
	MemoryGlobalQuota    = 1 << 30   // all buckets, in-memory profiles
	fallbackDiskTotal    = 64 << 30  // disk size when it cannot be measured
	fallbackDiskFree     = 16 << 30
	diskStatTTL          = 30 * time.Second
	maxBuckets           = 20000    // buckets known to a profile (beyond: in-memory, uncached)
	maxBucketMetaSize    = 64 << 10 // bucket.json read limit
	maxStorageKeyPartLen = 4096
	bucketMetaName       = "bucket.json"
)

// StorageKey identifies a storage bucket: the storage of one origin in
// one partition. Like Chrome's storage partitioning, the partition is
// the schemeful site of the top-level document, so a frame of origin B
// embedded in pages of sites A and C gets two separate buckets, neither
// of which is B's first-party bucket.
type StorageKey struct {
	TopSite string // site of the top-level document, e.g. "https://example.com"
	Origin  string // serialized origin, e.g. "https://www.example.com:8443"
}

// SiteOf returns the schemeful site of a serialized origin (or URL):
// scheme://registrable-domain, without port. IP addresses and hosts
// without a registrable domain are their own site. Opaque or malformed
// origins have no site ("").
func SiteOf(origin string) string {
	if origin == "" || origin == "null" || len(origin) > maxStorageKeyPartLen {
		return ""
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Opaque != "" || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if ip := net.ParseIP(host); ip != nil {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		return scheme + "://" + host
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		host = d
	}
	return scheme + "://" + host
}

// FirstParty reports whether the origin belongs to the top-level site.
func (k StorageKey) FirstParty() bool { return k.TopSite != "" && SiteOf(k.Origin) == k.TopSite }

// Valid reports whether k names a bucket: a tuple origin and a
// normalized top-level site.
func (k StorageKey) Valid() bool {
	return k.TopSite != "" && len(k.TopSite) <= maxStorageKeyPartLen && len(k.Origin) <= maxStorageKeyPartLen &&
		SiteOf(k.Origin) != "" && SiteOf(k.TopSite) == k.TopSite
}

// id names the bucket's directory.
func (k StorageKey) id() string {
	h := sha256.Sum256([]byte(k.TopSite + "\x00" + k.Origin))
	return hex.EncodeToString(h[:16])
}

// Bucket is a storage bucket of a profile. Its method set matches
// webapi.StorageBucket. Buckets are shared: every page and worker of
// the same StorageKey gets the same Bucket (Profile.StorageBucket).
// Goroutine-safe.
type Bucket struct {
	m        *storageManager
	key      StorageKey
	dir      string // "" in memory
	detached bool   // not tracked by the manager (profile closed, too many buckets)

	ioMu    sync.Mutex // serializes bucket.json writes and wiping
	usageMu sync.Mutex // serializes backend usage reads with m.mu updates and wipe()

	// guarded by m.mu
	f          *idb.Factory
	cs         *cachestore.Storage // Cache API (cachestore.go)
	sw         *swstore.Store      // Service Worker registrations (swstore.go)
	usage      int64               // IndexedDB + Cache API + service worker bytes
	cacheUsage int64               // the Cache API's part of usage
	swUsage    int64               // the service worker part of usage
	persisted  bool
	active     bool // had open connections when last looked at (not evictable)
	lastUsed   time.Time
	onDisk     bool    // bucket.json exists
	pruned     bool    // removed from m.buckets while idle; re-registered on use
	ioActive   int     // in-flight save() or wipe() touching b.dir; blocks pruning
	fallback   *Bucket // detached in-memory bucket if pruned and cannot re-register
}

// protected reports whether eviction will not reclaim the bucket's
// space (m.mu held).
func (b *Bucket) protected() bool { return b.persisted || b.active }

// update applies fn to b's accounting fields, keeping the manager's sums
// right (m.mu held).
func (m *storageManager) update(b *Bucket, fn func()) {
	if b.detached || b.pruned {
		fn()
		return
	}
	m.total -= b.usage
	if b.protected() {
		m.protected -= b.usage
	}
	fn()
	m.total += b.usage
	if b.protected() {
		m.protected += b.usage
	}
}

// pruneIdleLocked removes idle zero-usage buckets with no live backends and no
// in-flight disk I/O from m.buckets (m.mu held).
func (m *storageManager) pruneIdleLocked() {
	for k, cand := range m.buckets {
		if cand.usage == 0 && !cand.persisted && !cand.onDisk &&
			cand.f == nil && cand.cs == nil && cand.sw == nil &&
			cand.ioActive == 0 && !m.dirty[cand] {
			delete(m.buckets, k)
			cand.pruned = true
		}
	}
}

// peekLocked returns the canonical bucket for read-only inspection without
// re-registering a pruned bucket or creating a fallback (m.mu held).
func (b *Bucket) peekLocked() *Bucket {
	if b.detached || !b.pruned {
		return b
	}
	if b.fallback != nil {
		return b.fallback
	}
	return b.m.buckets[b.key]
}

// reattachLocked returns the canonical tracked bucket for b's key (m.mu held),
// re-registering a pruned bucket when the manager is open and under maxBuckets.
// Returns nil if b is detached (or already fell back) or cannot be tracked.
func (b *Bucket) reattachLocked() *Bucket {
	if b.detached || b.fallback != nil {
		return nil
	}
	if !b.pruned {
		return b
	}
	m := b.m
	if cur := m.buckets[b.key]; cur != nil {
		return cur
	}
	if !m.closed && len(m.buckets) >= maxBuckets {
		m.pruneIdleLocked()
	}
	if !m.closed && len(m.buckets) < maxBuckets {
		b.pruned = false
		m.buckets[b.key] = b
		return b
	}
	return nil
}

// resolveLocked returns the canonical bucket for b's key (m.mu held), falling
// back to a per-handle detached in-memory bucket if b cannot be tracked so a
// pruned handle never opens b.dir on disk or mutates manager accounting.
func (b *Bucket) resolveLocked() *Bucket {
	if b.detached {
		return b
	}
	if cur := b.reattachLocked(); cur != nil {
		return cur
	}
	if b.fallback == nil {
		b.fallback = &Bucket{m: b.m, key: b.key, detached: true}
	}
	return b.fallback
}

// Key returns the bucket's storage key.
func (b *Bucket) Key() StorageKey { return b.key }

// IndexedDB returns the bucket's IndexedDB backend.
func (b *Bucket) IndexedDB() *idb.Factory {
	_, f := b.indexedDB()
	return f
}

func (b *Bucket) indexedDB() (*Bucket, *idb.Factory) {
	m := b.m
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := b.resolveLocked()
	if cur.f == nil {
		dir := cur.dir
		if m.closed {
			dir = "" // nothing is written after Profile.Close
		}
		cur.f = idb.NewFactory(idb.Options{Dir: dir, Quota: cur.quota, OnChange: cur.changed, OnAccess: cur.accessed})
	}
	return cur, cur.f
}

func (b *Bucket) factory() *idb.Factory {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	return b.f
}

// Estimate reports the bucket's usage (IndexedDB and Cache API) and its
// effective quota: the per-bucket quota, lowered to what is left of the
// profile's global quota.
func (b *Bucket) Estimate() (usage, quota int64) {
	cur, f := b.indexedDB()
	cur.usageMu.Lock()
	u := f.Usage()
	if cs := cur.cacheStorage(); cs != nil {
		cur.setCacheUsage(cs.Usage(), false)
	}
	if sw := cur.swStore(); sw != nil {
		cur.setSWUsage(sw.Usage(), false)
	}
	cur.setUsage(u, false, false)
	cur.usageMu.Unlock()
	if cur.detached {
		return u + cur.detachedCacheUsage() + cur.detachedSWUsage(), cur.estimateQuota()
	}
	cur.m.mu.Lock()
	u = cur.usage
	cur.m.mu.Unlock()
	return u, cur.estimateQuota()
}

// Persisted reports whether the bucket is exempt from eviction.
func (b *Bucket) Persisted() bool {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	cur := b.peekLocked()
	return cur != nil && cur.persisted
}

// Persist makes the bucket exempt from eviction if the user bookmarked
// its site (first-party buckets only: a frame cannot persist storage in
// another site's partition) and reports whether it is persisted.
func (b *Bucket) Persist() bool {
	m := b.m
	if b.detached || m.p.private {
		return false
	}
	if b.Persisted() {
		return true
	}
	if !b.key.FirstParty() || !m.p.bookmarkedSite(b.key.TopSite) {
		return false
	}
	m.mu.Lock()
	cur := b.reattachLocked()
	if cur == nil {
		m.mu.Unlock()
		return false
	}
	m.update(cur, func() { cur.persisted = true })
	m.markDirtyLocked(cur)
	m.mu.Unlock()
	m.saver.mark()
	return true
}

// estimateQuota is the quota reported to script: the per-bucket quota,
// lowered to what is left of the global quota.
func (b *Bucket) estimateQuota() int64 {
	m := b.m
	if b.detached || m.dir == "" && m.limitsHook == nil {
		// in-memory (private) profiles report what a persistent profile
		// on a common disk reports, so that navigator.storage.estimate()
		// does not tell sites that the window is private; the smaller
		// MemoryBucketQuota is still enforced at commit
		return MaxBucketQuota
	}
	m.mu.Lock()
	total, own := m.total, b.usage
	m.mu.Unlock()
	per, global := m.limits(total)
	return effectiveQuota(per, global, total-own)
}

// quota is the factory's Quota callback (enforced at commit); it runs
// with the factory lock held and must not call into the factory. Space
// held by buckets that eviction may reclaim counts as available: a
// commit that takes the buckets over the global quota evicts the least
// recently used ones (see changed). IndexedDB and the Cache API share
// the bucket's quota: each gets what the other leaves.
func (b *Bucket) quota() int64 { return b.partQuota(partIDB) }

// storagePart names a part of a bucket's usage.
type storagePart int

const (
	partIDB   storagePart = iota // IndexedDB
	partCache                    // Cache API
	partSW                       // Service Worker registrations
)

// partQuota is the quota of one part of the bucket: the bucket's quota
// minus the other parts' usage.
func (b *Bucket) partQuota(part storagePart) int64 {
	m := b.m
	if b.detached {
		var other int64
		if part != partIDB {
			if f := b.factory(); f != nil {
				other += f.Usage()
			}
		}
		if part != partCache {
			other += b.detachedCacheUsage()
		}
		if part != partSW {
			other += b.detachedSWUsage()
		}
		q := MemoryBucketQuota - other
		if q < 1 {
			q = 1
		}
		return q
	}
	m.mu.Lock()
	total, protected := m.total, m.protected
	if b.protected() {
		protected -= b.usage
	}
	other := b.usage - b.cacheUsage // IndexedDB + service workers
	switch part {
	case partIDB:
		other = b.cacheUsage + b.swUsage
	case partSW:
		other = b.usage - b.swUsage
	}
	m.mu.Unlock()
	per, global := m.limits(total)
	q := effectiveQuota(per, global, protected) - other
	if q < 1 {
		q = 1
	}
	return q
}

// effectiveQuota is min(per-bucket quota, global quota - other buckets'
// usage), at least 1 byte (0 would mean "unlimited" to the backend).
func effectiveQuota(per, global, others int64) int64 {
	q := global - others
	if per < q {
		q = per
	}
	if q < 1 {
		q = 1
	}
	return q
}

// changed is the factory's OnChange callback.
func (b *Bucket) changed() {
	b.usageMu.Lock()
	f := b.factory()
	if f != nil {
		b.setUsage(f.Usage(), true, f.InUse())
	}
	b.usageMu.Unlock()
	if f != nil {
		b.m.maybeEvict()
	}
}

// refreshActive re-reads which buckets have open connections (the
// commit-time quota treats their space as not reclaimable). Called with
// no lock held: when script opens a database and before eviction.
func (m *storageManager) refreshActive() {
	type fb struct {
		b *Bucket
		f *idb.Factory
	}
	m.mu.Lock()
	var list []fb
	for _, b := range m.buckets {
		if b.f != nil {
			list = append(list, fb{b, b.f})
		}
	}
	m.mu.Unlock()
	act := make([]bool, len(list))
	for i, x := range list {
		act[i] = x.f.InUse()
	}
	m.mu.Lock()
	for i, x := range list {
		b, a := x.b, act[i]
		m.update(b, func() { b.active = a })
	}
	m.mu.Unlock()
}

// accessed is the factory's OnAccess callback.
func (b *Bucket) accessed() {
	b.touch()
	if !b.detached {
		b.m.refreshActive()
	}
}

func (b *Bucket) touch() {
	if b.detached {
		return
	}
	m := b.m
	m.mu.Lock()
	if b.pruned {
		m.mu.Unlock()
		return
	}
	b.lastUsed = m.nowLocked()
	save := b.onDisk
	if save {
		m.markDirtyLocked(b)
	}
	m.mu.Unlock()
	if save {
		m.saver.mark()
	}
}

// setUsage records the bucket's IndexedDB usage; used also marks it
// used now and records whether it has open connections.
func (b *Bucket) setUsage(u int64, used, active bool) {
	if b.detached {
		return
	}
	m := b.m
	m.mu.Lock()
	if b.pruned {
		m.mu.Unlock()
		return
	}
	u += b.cacheUsage + b.swUsage
	changed := u != b.usage
	m.update(b, func() {
		b.usage = u
		if used {
			b.active = active
		}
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

// bucketMeta is bucket.json.
type bucketMeta struct {
	Version    int       `json:"version"`
	Top        string    `json:"top"`
	Origin     string    `json:"origin"`
	Persisted  bool      `json:"persisted,omitempty"`
	LastUsed   time.Time `json:"lastUsed"`
	Usage      int64     `json:"usage"`                // IndexedDB + Cache API + service workers
	CacheUsage int64     `json:"cacheUsage,omitempty"` // Cache API part
	SWUsage    int64     `json:"swUsage,omitempty"`    // service worker part
}

// save writes (or removes, if the bucket holds nothing) bucket.json.
func (b *Bucket) save() error {
	if b.dir == "" || b.detached {
		return nil
	}
	m := b.m
	b.ioMu.Lock()
	defer b.ioMu.Unlock()
	m.mu.Lock()
	if b.pruned {
		m.mu.Unlock()
		return nil
	}
	b.ioActive++
	meta := bucketMeta{Version: formatVersion, Top: b.key.TopSite, Origin: b.key.Origin,
		Persisted: b.persisted, LastUsed: b.lastUsed.UTC(), Usage: b.usage, CacheUsage: b.cacheUsage, SWUsage: b.swUsage}
	hasFactory := b.f != nil || b.cs != nil || b.sw != nil
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		b.ioActive--
		m.mu.Unlock()
	}()
	path := filepath.Join(b.dir, bucketMetaName)
	if meta.Usage <= 0 && !meta.Persisted {
		os.Remove(path)
		if !hasFactory {
			os.Remove(b.dir) // only if empty
		}
		m.setOnDisk(b, false)
		return nil
	}
	data, err := json.Marshal(meta)
	if err == nil {
		err = ensureDir(b.dir)
	}
	if err == nil {
		err = writeFileAtomic(path, data)
	}
	if err == nil {
		m.setOnDisk(b, true)
	}
	return err
}

// wipe deletes the bucket's data: open connections are force-closed
// (script gets a "close" event) and the files removed. It returns the
// bytes freed.
func (b *Bucket) wipe() int64 {
	m := b.m
	b.ioMu.Lock()
	defer b.ioMu.Unlock()
	m.mu.Lock()
	if b.pruned {
		m.mu.Unlock()
		return 0
	}
	b.ioActive++
	hasBackend := b.f != nil || b.cs != nil || b.sw != nil
	m.mu.Unlock()
	if b.dir != "" && hasBackend {
		// a backend may have files open in the directory: it cannot be
		// moved away, so each backend (IndexedDB, Cache API, service
		// workers) deletes its own files
		b.IndexedDB()
		b.CacheStorage()
		b.ServiceWorkers()
	}
	m.mu.Lock()
	f, cs, sw := b.f, b.cs, b.sw
	freed := b.usage
	var trash string
	if f == nil && cs == nil && sw == nil && b.dir != "" {
		// no factory may open the directory while it is removed: move
		// it out of the way under the lock (IndexedDB takes it)
		trash = m.trashName()
		if os.Rename(b.dir, trash) != nil {
			trash = ""
			os.RemoveAll(b.dir)
		}
	}
	m.update(b, func() { b.usage, b.cacheUsage, b.swUsage, b.persisted, b.active = 0, 0, 0, false, false })
	b.onDisk = false
	delete(m.dirty, b)
	m.mu.Unlock()
	if trash == "" && b.dir != "" && (f != nil || cs != nil || sw != nil) {
		// a backend was created meanwhile: every backend deletes its own
		// files
		f, cs, sw = b.IndexedDB(), b.CacheStorage(), b.ServiceWorkers()
	}
	if cs != nil {
		cs.DeleteAll()
	}
	if sw != nil {
		sw.DeleteAll() // its subscribers drop the live registrations
	}
	if f != nil {
		f.DeleteAll()
		if b.dir != "" {
			removeAside(b.dir) // databases set aside by idb (keepAside)
			os.Remove(filepath.Join(b.dir, bucketMetaName))
			os.Remove(b.dir) // only if empty; the factory recreates it
		}
	}
	if trash != "" {
		os.RemoveAll(trash)
	}
	// Re-synchronize usage under usageMu after DeleteAll() completes so any
	// concurrent OnChange/Estimate read from before the wipe cannot resurrect
	// stale usage or bucket.json, and prune idle empty buckets from m.buckets.
	b.usageMu.Lock()
	m.mu.Lock()
	f2, cs2, sw2 := b.f, b.cs, b.sw
	if f2 == nil && cs2 == nil && sw2 == nil {
		m.update(b, func() { b.usage, b.cacheUsage, b.swUsage, b.persisted, b.active = 0, 0, 0, false, false })
		b.onDisk = false
		delete(m.dirty, b)
		b.ioActive--
		if m.buckets[b.key] == b {
			delete(m.buckets, b.key)
			b.pruned = true
		}
		m.mu.Unlock()
	} else {
		m.mu.Unlock()
		var iu, cu, su int64
		if f2 != nil {
			iu = f2.Usage()
		}
		if cs2 != nil {
			if u, ok := cs2.LoadedUsage(); ok {
				cu = u
			}
		}
		if sw2 != nil {
			if u, ok := sw2.LoadedUsage(); ok {
				su = u
			}
		}
		m.mu.Lock()
		m.update(b, func() {
			b.cacheUsage, b.swUsage, b.usage = cu, su, iu+cu+su
			b.persisted = false
		})
		if b.usage == 0 {
			b.onDisk = false
			delete(m.dirty, b)
		}
		b.ioActive--
		m.mu.Unlock()
	}
	b.usageMu.Unlock()
	return freed
}

// nowLocked is the time a bucket is used now, later than any given
// before: the eviction order stays the order of use where the clock is
// coarse (Windows: 0.5-16 ms). Caller holds m.mu.
func (m *storageManager) nowLocked() time.Time {
	t := time.Now()
	if !t.After(m.stamp) {
		t = m.stamp.Add(time.Microsecond)
	}
	m.stamp = t
	return t
}

// inUse reports whether script has an open connection to the bucket.
func (b *Bucket) inUse() bool {
	f := b.factory()
	return f != nil && f.InUse()
}

// storageManager owns a profile's storage buckets.
type storageManager struct {
	p     *Profile
	stamp time.Time // the latest lastUsed given out (nowLocked)
	dir   string    // <profile>/storage/idb; "" in memory
	saver *saver

	scanOnce sync.Once

	mu        sync.Mutex
	buckets   map[StorageKey]*Bucket
	dirty     map[*Bucket]bool
	total     int64 // sum of the buckets' usage
	protected int64 // sum of the usage of persisted and active buckets
	closed    bool
	evicting  bool
	evictWG   sync.WaitGroup

	diskMu              sync.Mutex
	diskAt              time.Time
	diskTotal, diskFree int64

	// limitsHook replaces the quota computation (tests).
	limitsHook func(total int64) (perBucket, global int64)
}

func newStorageManager(p *Profile, dir string, delay time.Duration) *storageManager {
	m := &storageManager{p: p, dir: dir, buckets: map[StorageKey]*Bucket{}, dirty: map[*Bucket]bool{}}
	if dir != "" {
		m.saver = newSaver(delay, m.save)
	}
	return m
}

// StorageBucket returns the shared storage bucket of key, or nil if key
// is not valid (opaque origins have no storage).
func (p *Profile) StorageBucket(key StorageKey) *Bucket {
	if !key.Valid() {
		return nil
	}
	m := p.sm
	m.scanOnce.Do(m.scan)
	m.mu.Lock()
	b := m.buckets[key]
	if b == nil {
		if !m.closed && len(m.buckets) >= maxBuckets {
			// Prune idle zero-usage buckets that hold no live backend handles so
			// cleared/empty entries cannot permanently exhaust maxBuckets.
			m.pruneIdleLocked()
		}
		if m.closed || len(m.buckets) >= maxBuckets {
			m.mu.Unlock()
			return &Bucket{m: m, key: key, detached: true}
		}
		b = &Bucket{m: m, key: key}
		if m.dir != "" {
			b.dir = filepath.Join(m.dir, key.id())
		}
		m.buckets[key] = b
	}
	m.mu.Unlock()
	b.touch()
	return b
}

// limits returns the per-bucket and global quotas given the buckets'
// total usage.
func (m *storageManager) limits(total int64) (perBucket, global int64) {
	if m.limitsHook != nil {
		return m.limitsHook(total)
	}
	if m.dir == "" {
		return MemoryBucketQuota, MemoryGlobalQuota
	}
	t, f := m.disk()
	return diskLimits(t, f, total)
}

// diskLimits computes the quotas of a persistent profile on a disk of
// size total with free bytes available, the buckets using used bytes.
func diskLimits(total, free, used int64) (perBucket, global int64) {
	perBucket = total / 10
	if perBucket > MaxBucketQuota {
		perBucket = MaxBucketQuota
	}
	if used < 0 {
		used = 0
	}
	// the buckets' own usage counts as available: otherwise the cap
	// would shrink as the buckets grow
	global = (free + used) / 100 * 33
	if global > MaxGlobalQuota {
		global = MaxGlobalQuota
	}
	if perBucket > global {
		perBucket = global
	}
	return perBucket, global
}

// disk returns the (cached) size and free space of the profile's disk.
func (m *storageManager) disk() (total, free int64) {
	m.diskMu.Lock()
	defer m.diskMu.Unlock()
	if m.diskAt.IsZero() || time.Since(m.diskAt) > diskStatTTL {
		t, f, ok := diskSpace(m.p.dir)
		if !ok {
			t, f = fallbackDiskTotal, fallbackDiskFree
		}
		m.diskTotal, m.diskFree, m.diskAt = t, f, time.Now()
	}
	return m.diskTotal, m.diskFree
}

func (m *storageManager) markDirtyLocked(b *Bucket) {
	if m.dir != "" && !b.detached && !b.pruned {
		m.dirty[b] = true
	}
}

func (m *storageManager) setOnDisk(b *Bucket, v bool) {
	m.mu.Lock()
	if !b.pruned {
		b.onDisk = v
	}
	m.mu.Unlock()
}

func (m *storageManager) save() error {
	m.mu.Lock()
	dirty := m.dirty
	m.dirty = map[*Bucket]bool{}
	m.mu.Unlock()
	var errs []error
	for b := range dirty {
		if err := b.save(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// trashName returns a fresh name for a directory being removed.
func (m *storageManager) trashName() string {
	var rnd [8]byte
	rand.Read(rnd[:])
	return filepath.Join(m.dir, ".trash-"+hex.EncodeToString(rnd[:]))
}

// scan learns the buckets stored on disk from their bucket.json files
// (once, on first use). Corrupt, foreign or excess entries are ignored;
// leftover trash from an interrupted wipe is removed.
func (m *storageManager) scan() {
	if m.dir == "" {
		return
	}
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	found := map[StorageKey]*Bucket{}
	var trash []string
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".trash-") {
			trash = append(trash, filepath.Join(m.dir, name))
			continue
		}
		if !e.IsDir() || len(name) != 32 || len(found) >= maxBuckets {
			continue
		}
		dir := filepath.Join(m.dir, name)
		data, err := readFileLimited(filepath.Join(dir, bucketMetaName), maxBucketMetaSize)
		if err != nil || data == nil {
			continue
		}
		var meta bucketMeta
		if json.Unmarshal(data, &meta) != nil || meta.Version != formatVersion {
			continue
		}
		key := StorageKey{TopSite: meta.Top, Origin: meta.Origin}
		if !key.Valid() || key.id() != name || found[key] != nil {
			continue
		}
		u, cu, su := meta.Usage, meta.CacheUsage, meta.SWUsage
		if u < 0 || u > 1<<50 {
			u = 0
		}
		if cu < 0 || cu > u {
			cu = 0
		}
		if su < 0 || su > u-cu {
			su = 0
		}
		found[key] = &Bucket{m: m, key: key, dir: dir, usage: u, cacheUsage: cu, swUsage: su, persisted: meta.Persisted,
			lastUsed: meta.LastUsed, onDisk: true}
	}
	m.mu.Lock()
	for k, b := range found {
		if m.buckets[k] == nil && len(m.buckets) < maxBuckets {
			m.buckets[k] = b
			m.update(b, func() {})
		}
	}
	m.mu.Unlock()
	for _, t := range trash {
		os.RemoveAll(t)
	}
}

// maybeEvict starts an eviction pass if the buckets use more than the
// global quota (cheap when they do not).
func (m *storageManager) maybeEvict() {
	m.mu.Lock()
	total := m.total
	busy := m.evicting || m.closed
	m.mu.Unlock()
	if busy {
		return
	}
	if _, global := m.limits(total); total <= global {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.evicting || m.closed {
		return
	}
	m.evictWG.Add(1)
	go func() {
		defer m.evictWG.Done()
		m.evict()
	}()
}

// evict wipes whole buckets, least recently used first, until the
// buckets fit the global quota. Persisted buckets and buckets with open
// connections are never evicted. It returns the evicted keys. One
// eviction runs at a time: a call during another returns nil.
func (m *storageManager) evict() []StorageKey {
	m.mu.Lock()
	if m.evicting || m.closed {
		m.mu.Unlock()
		return nil
	}
	m.evicting = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.evicting = false
		m.mu.Unlock()
	}()
	var out []StorageKey
	for round := 0; round < 3; round++ {
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			break
		}
		keys := m.evictPass()
		if len(keys) == 0 {
			break
		}
		out = append(out, keys...) // changes during the pass may need another
	}
	return out
}

func (m *storageManager) evictPass() []StorageKey {
	m.scanOnce.Do(m.scan)
	m.refreshActive()
	type cand struct {
		b    *Bucket
		used time.Time
		id   string
	}
	m.mu.Lock()
	total := m.total
	var cands []cand
	for _, b := range m.buckets {
		if !b.persisted && b.usage > 0 {
			cands = append(cands, cand{b, b.lastUsed, b.key.id()})
		}
	}
	m.mu.Unlock()
	_, global := m.limits(total)
	if total <= global {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if !a.used.Equal(b.used) {
			return a.used.Before(b.used)
		}
		return a.id < b.id
	})
	var out []StorageKey
	for _, c := range cands {
		b := c.b
		m.mu.Lock()
		total, closed, persisted := m.total, m.closed, b.persisted
		m.mu.Unlock()
		if total <= global || closed {
			break
		}
		if persisted {
			continue
		}
		if b.inUse() {
			m.mu.Lock()
			m.update(b, func() { b.active = true })
			m.mu.Unlock()
			continue
		}
		b.wipe()
		out = append(out, b.key)
	}
	return out
}

// all returns a snapshot of the known buckets.
func (m *storageManager) all() []*Bucket {
	m.scanOnce.Do(m.scan)
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Bucket, 0, len(m.buckets))
	for _, b := range m.buckets {
		out = append(out, b)
	}
	return out
}

// wipeMatching wipes every bucket whose key matches.
func (m *storageManager) wipeMatching(match func(StorageKey) bool) {
	for _, b := range m.all() {
		if match(b.key) {
			b.wipe()
		}
	}
}

// wipeOrphans removes bucket directories the manager does not know
// (bucket.json missing or corrupt) and leftover trash.
func (m *storageManager) wipeOrphans() {
	if m.dir == "" {
		return
	}
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	m.mu.Lock()
	known := make(map[string]bool, len(m.buckets))
	for k, b := range m.buckets {
		if b.f != nil || b.cs != nil || b.sw != nil || b.ioActive > 0 {
			known[k.id()] = true
		}
	}
	var trash []string
	for i, e := range ents {
		if i >= 4*maxBuckets {
			break
		}
		name := e.Name()
		if known[name] {
			continue
		}
		p := filepath.Join(m.dir, name)
		if strings.HasPrefix(name, ".trash-") {
			trash = append(trash, p)
			continue
		}
		t := m.trashName()
		if os.Rename(p, t) == nil {
			trash = append(trash, t)
		}
	}
	m.mu.Unlock()
	for _, t := range trash {
		os.RemoveAll(t)
	}
}

func (m *storageManager) flush() error { return m.saver.flush() }

// close stops eviction, closes every IndexedDB backend and Cache API
// store and writes the pending metadata. In-memory profiles drop their
// buckets.
func (m *storageManager) close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.evictWG.Wait()
	m.mu.Lock()
	var fs []*idb.Factory
	var css []*cachestore.Storage
	var sws []*swstore.Store
	for _, b := range m.buckets {
		if b.f != nil {
			fs = append(fs, b.f)
		}
		if b.cs != nil {
			css = append(css, b.cs)
		}
		if b.sw != nil {
			sws = append(sws, b.sw)
		}
	}
	m.mu.Unlock()
	var tasks []func()
	for _, f := range fs {
		f := f
		tasks = append(tasks, f.Close)
	}
	for _, cs := range css {
		cs := cs
		tasks = append(tasks, func() { _ = cs.Close() })
	}
	for _, sw := range sws {
		sw := sw
		tasks = append(tasks, func() { _ = sw.Close() })
	}
	if len(tasks) <= 1 {
		for _, fn := range tasks {
			fn()
		}
	} else {
		workers := min(len(tasks), 8)
		ch := make(chan func(), len(tasks))
		for _, fn := range tasks {
			ch <- fn
		}
		close(ch)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for fn := range ch {
					fn()
				}
			}()
		}
		wg.Wait()
	}
	err := m.saver.close()
	if m.dir == "" {
		m.mu.Lock()
		m.buckets = map[StorageKey]*Bucket{}
		m.total, m.protected = 0, 0
		m.mu.Unlock()
	}
	return err
}

// --- clearing site data (settings page) ---

// SiteUsage is an entry of SiteDataUsage.
type SiteUsage struct {
	Site      string // schemeful site of the data's origin
	Bytes     int64  // IndexedDB, Cache API and localStorage bytes
	Persisted bool   // some bucket of the site is persisted
}

// SiteDataUsage lists the sites that store data (IndexedDB, Cache API,
// localStorage) in the profile, by the site of the storing origin,
// sorted by site.
func (p *Profile) SiteDataUsage() []SiteUsage {
	by := map[string]*SiteUsage{}
	get := func(site string) *SiteUsage {
		s := by[site]
		if s == nil {
			s = &SiteUsage{Site: site}
			by[site] = s
		}
		return s
	}
	m := p.sm
	for _, b := range m.all() {
		m.mu.Lock()
		u, pers := b.usage, b.persisted
		m.mu.Unlock()
		if u <= 0 && !pers {
			continue
		}
		s := get(SiteOf(b.key.Origin))
		s.Bytes += u
		s.Persisted = s.Persisted || pers
	}
	p.storage.each(func(top, origin string, size int64) {
		if site := SiteOf(origin); site != "" && size > 0 {
			get(site).Bytes += size
		}
	})
	out := make([]SiteUsage, 0, len(by))
	for _, s := range by {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// ClearSiteData deletes the IndexedDB databases, Cache API caches and
// localStorage of every origin of site, in every partition, and everything stored in
// site's partition by other origins (its third-party frames). site is
// a schemeful site ("https://example.com"); an origin or URL is reduced
// to its site. Open IndexedDB connections are force-closed.
func (p *Profile) ClearSiteData(site string) {
	site = SiteOf(site)
	if site == "" {
		return
	}
	match := func(top, origin string) bool { return top == site || SiteOf(origin) == site }
	p.sm.wipeMatching(func(k StorageKey) bool { return match(k.TopSite, k.Origin) })
	p.storage.clearMatching(match)
	p.ClearNetworkState() // not per site: all of it
}

// ClearOriginData deletes the IndexedDB databases, Cache API caches and
// localStorage of one serialized origin, in every partition.
func (p *Profile) ClearOriginData(origin string) {
	if origin == "" || origin == "null" {
		return
	}
	p.sm.wipeMatching(func(k StorageKey) bool { return k.Origin == origin })
	p.storage.clearMatching(func(top, o string) bool { return o == origin })
}

// ClearAllSiteData deletes all IndexedDB databases, Cache API caches and
// localStorage of the profile, and its network state (DNS and TLS session caches, idle
// connections).
func (p *Profile) ClearAllSiteData() {
	p.sm.wipeMatching(func(StorageKey) bool { return true })
	p.sm.wipeOrphans()
	p.storage.clearMatching(func(string, string) bool { return true })
	if p.dir != "" {
		// copies of state files that could not be loaded (keepAside)
		removeAside(p.storage.dir)
		removeAside(p.dir) // cookies.json, hsts.json
	}
	p.ClearNetworkState()
}

// bookmarkedSite reports whether some bookmark belongs to site.
func (p *Profile) bookmarkedSite(site string) bool {
	for _, bm := range p.bookmarks.List() {
		if SiteOf(bm.URL) == site {
			return true
		}
	}
	return false
}

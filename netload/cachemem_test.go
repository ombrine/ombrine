package netload

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// copyStore is a CacheStore that, like the disk cache, keeps its own
// copy of what it is given and hands out fresh copies.
type copyStore struct {
	mu    sync.Mutex
	m     map[string]*CachedResponse
	loads int
	saves int
	skip  bool // Save drops what it is given (a disk that is behind)
}

func newCopyStore() *copyStore { return &copyStore{m: map[string]*CachedResponse{}} }

func cloneStored(r *CachedResponse) *CachedResponse {
	c := *r
	c.Header = r.Header.Clone()
	c.Body = append([]byte(nil), r.Body...)
	c.Vary = map[string]string{}
	for k, v := range r.Vary {
		c.Vary[k] = v
	}
	return &c
}

func (s *copyStore) Load(key string) (*CachedResponse, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	r, ok := s.m[key]
	if !ok {
		return nil, false
	}
	return cloneStored(r), true
}

func (s *copyStore) Save(r *CachedResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if !s.skip {
		s.m[r.Key] = cloneStored(r)
	}
}

func (s *copyStore) Delete(key string) {
	s.mu.Lock()
	delete(s.m, key)
	s.mu.Unlock()
}

func (s *copyStore) DeleteURL(u string) {
	s.mu.Lock()
	for k, r := range s.m {
		if r.URL == u {
			delete(s.m, k)
		}
	}
	s.mu.Unlock()
}

func (s *copyStore) Clear() {
	s.mu.Lock()
	s.m = map[string]*CachedResponse{}
	s.mu.Unlock()
}

func (s *copyStore) counts() (loads, saves, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads, s.saves, len(s.m)
}

func cacheBody(i, size int) []byte {
	b := make([]byte, size)
	for j := range b {
		b[j] = byte(i*31 + j)
	}
	return b
}

func cacheURL(t testing.TB, i int) *url.URL {
	t.Helper()
	u, err := url.Parse(fmt.Sprintf("https://cdn.test/res/%d", i))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// checkCacheAccounting verifies the cache's size counters against its
// entries.
func checkCacheAccounting(t *testing.T, c *Cache) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var size, hot, cold int64
	hotN, coldN := 0, 0
	for k, e := range c.entries {
		size += entrySize(e)
		if e.key != k || e.elem == nil {
			t.Errorf("entry %q: key %q, in LRU list: %v", k, e.key, e.elem != nil)
		}
		switch {
		case e.offloaded:
			if e.body != nil || e.selem == nil || !e.inStore {
				t.Errorf("offloaded entry %q: body %d bytes, listed=%v inStore=%v", k, len(e.body), e.selem != nil, e.inStore)
			}
			cold += entrySize(e)
			coldN++
		case e.inStore:
			if e.selem == nil || len(e.body) != e.blen {
				t.Errorf("stored entry %q with its body: listed=%v len %d blen %d", k, e.selem != nil, len(e.body), e.blen)
			}
			hot += entrySize(e)
			hotN++
		default:
			if e.selem != nil {
				t.Errorf("memory-only entry %q is in a list of stored entries", k)
			}
		}
	}
	if size != c.size || hot != c.hotSize || cold != c.coldSize || c.lru.Len() != len(c.entries) || c.hot.Len() != hotN || c.cold.Len() != coldN {
		t.Errorf("accounting: size %d (entries say %d), hotSize %d (%d), coldSize %d (%d), lru %d hot %d cold %d for %d entries (%d hot, %d cold)",
			c.size, size, c.hotSize, hot, c.coldSize, cold, c.lru.Len(), c.hot.Len(), c.cold.Len(), len(c.entries), hotN, coldN)
	}
	maxStored := c.MaxStoredBytes
	if maxStored <= 0 {
		maxStored = DefaultCacheStoredBytes
	}
	maxCold := c.maxCold
	if maxCold <= 0 {
		maxCold = maxStored
	}
	if c.hotSize > maxStored && c.hot.Len() > 0 || c.coldSize > maxCold && c.cold.Len() > 1 {
		t.Errorf("stored entries over MaxStoredBytes %d: %d bytes of entries with their body, %d bytes of entries without", maxStored, c.hotSize, c.coldSize)
	}
}

// The memory cap of a cache with a Store: the bodies that the Store
// holds too are kept in memory only up to MaxStoredBytes (a ten-tab
// session used to hold 55 MB of bodies that were all on disk as well).
// Every entry keeps being served, with its own bytes, headers and
// address space.
func TestCacheStoredBodiesOffloaded(t *testing.T) {
	const n, size = 200, 10 << 10
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	c.MaxStoredBytes = 256 << 10
	h := http.Header{"Cache-Control": {"max-age=600"}, "Set-Cookie": {"s=1"}, "X-I": {"?"}}
	now := time.Now()
	for i := 0; i < n; i++ {
		h.Set("X-I", fmt.Sprint(i))
		c.storeSpace("p", cacheURL(t, i), http.Header{}, 200, h, cacheBody(i, size), now, now, AddressPrivate)
	}
	checkCacheAccounting(t, c)
	if c.Len() != n {
		t.Fatalf("%d entries, want %d", c.Len(), n)
	}
	// at most MaxStoredBytes of entries with their body, and as much of
	// entries without
	if max := 2 * c.MaxStoredBytes; c.Size() > max {
		t.Errorf("cache holds %d bytes in memory for %d bytes stored, want at most %d", c.Size(), n*size, max)
	}
	if _, saves, held := st.counts(); saves != n || held != n {
		t.Fatalf("store got %d saves and holds %d entries, want %d", saves, held, n)
	}
	for _, r := range st.m {
		if len(r.Body) != size {
			t.Fatalf("store entry %s has a %d byte body, want %d", r.URL, len(r.Body), size)
		}
	}
	for round := 0; round < 2; round++ {
		for i := 0; i < n; i++ {
			e := c.lookupIn("p", cacheURL(t, i), http.Header{})
			if e == nil {
				t.Fatalf("round %d: entry %d is a miss", round, i)
			}
			hop, err := e.toHopLimited(1 << 20)
			if err != nil || string(hop.body) != string(cacheBody(i, size)) {
				t.Fatalf("round %d: entry %d served a wrong body (%d bytes, %v)", round, i, len(hop.body), err)
			}
			if hop.space != AddressPrivate || hop.header.Get("X-I") != fmt.Sprint(i) || hop.header.Get("Set-Cookie") != "s=1" || !hop.fromCache {
				t.Fatalf("round %d: entry %d lost metadata: space %v headers %v", round, i, hop.space, hop.header)
			}
		}
		checkCacheAccounting(t, c)
		if max := 2 * c.MaxStoredBytes; c.Size() > max {
			t.Errorf("round %d: cache holds %d bytes after serving everything, want at most %d", round, c.Size(), max)
		}
	}
	// the most recently used bodies are the ones in memory: no Store read
	loads, _, _ := st.counts()
	for i := n - 3; i < n; i++ {
		if c.lookupIn("p", cacheURL(t, i), http.Header{}) == nil {
			t.Fatalf("entry %d is a miss", i)
		}
	}
	if after, _, _ := st.counts(); after != loads {
		t.Errorf("%d Store reads for the 3 most recently used entries, want 0", after-loads)
	}
	c.Invalidate(cacheURL(t, 0))
	if c.Len() != n-1 || c.lookupIn("p", cacheURL(t, 0), http.Header{}) != nil {
		t.Error("Invalidate left an offloaded entry")
	}
	checkCacheAccounting(t, c)
	c.Clear()
	checkCacheAccounting(t, c)
	if c.Len() != 0 || c.Size() != 0 {
		t.Errorf("Clear left %d entries, %d bytes", c.Len(), c.Size())
	}
}

// The entries whose body was let go are bounded as well (a long session
// loads tens of thousands of resources): the least recently used ones
// leave memory, and are still served, from the Store.
func TestCacheOffloadedEntriesBounded(t *testing.T) {
	const n, size = 3000, 1 << 10
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	c.MaxStoredBytes = 128 << 10
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	for i := 0; i < n; i++ {
		c.storeSpace("p", cacheURL(t, i), http.Header{}, 200, h, cacheBody(i, size), now, now, AddressPublic)
	}
	checkCacheAccounting(t, c)
	if c.Len() >= n || c.Len() < 100 || c.Size() > 2*c.MaxStoredBytes {
		t.Errorf("%d of %d entries in memory, %d bytes; want some of them, within %d bytes", c.Len(), n, c.Size(), 2*c.MaxStoredBytes)
	}
	for i := 0; i < n; i += 7 {
		e := c.lookupIn("p", cacheURL(t, i), http.Header{})
		if e == nil || string(e.body) != string(cacheBody(i, size)) {
			t.Fatalf("entry %d not served from the Store", i)
		}
	}
	checkCacheAccounting(t, c)
	if c.Size() > 2*c.MaxStoredBytes {
		t.Errorf("%d bytes in memory after serving", c.Size())
	}
}

// Budgets smaller than one entry (a configuration, not a default) still
// serve from the Store: the entry in use is never the one evicted.
func TestCacheTinyStoredBudget(t *testing.T) {
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	c.MaxStoredBytes = 1
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	for i := 0; i < 20; i++ {
		c.storeSpace("p", cacheURL(t, i), http.Header{}, 200, h, cacheBody(i, 2000), now, now, AddressPublic)
	}
	checkCacheAccounting(t, c)
	if c.Len() != 1 || c.Size() > 2000 {
		t.Errorf("%d entries, %d bytes in memory", c.Len(), c.Size())
	}
	for round := 0; round < 2; round++ {
		for i := 0; i < 20; i++ {
			if e := c.lookupIn("p", cacheURL(t, i), http.Header{}); e == nil || string(e.body) != string(cacheBody(i, 2000)) {
				t.Fatalf("round %d: entry %d not served", round, i)
			}
			if e := c.freshenWith("p", cacheURL(t, i), http.Header{"X-N": {"1"}}, now, now, nil); e == nil || string(e.body) != string(cacheBody(i, 2000)) {
				t.Fatalf("round %d: entry %d not freshened", round, i)
			}
		}
	}
	checkCacheAccounting(t, c)
}

// holderStore is a copyStore that tells what it holds (CacheStoreHolder).
type holderStore struct{ *copyStore }

func (s holderStore) Holds(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[key]
	return ok
}

// A Store that tells it skipped a save keeps nothing from being served:
// the entry stays whole in memory, within MaxBytes as before, and the
// entries the Store does hold are offloaded around it.
func TestCacheStoreHolderKeepsUnsavedBodies(t *testing.T) {
	const n, size = 40, 4 << 10
	st := holderStore{newCopyStore()}
	c := NewCache(0)
	c.Store = st
	c.MaxStoredBytes = 16 << 10
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	for i := 0; i < n; i++ {
		st.mu.Lock()
		st.skip = i%4 == 0 // every fourth save is dropped
		st.mu.Unlock()
		c.storeSpace("p", cacheURL(t, i), http.Header{}, 200, h, cacheBody(i, size), now, now, AddressPublic)
	}
	checkCacheAccounting(t, c)
	c.mu.Lock()
	for i := 0; i < n; i++ {
		e := c.entries[partitionedKey("p", cacheURL(t, i))]
		switch {
		case e == nil:
			t.Errorf("entry %d left memory", i)
		case i%4 == 0 && i < n-4 && (e.offloaded || e.inStore || len(e.body) != size):
			t.Errorf("entry %d, which the Store does not hold: offloaded=%v inStore=%v, %d bytes", i, e.offloaded, e.inStore, len(e.body))
		case i%4 != 0 && i < n-8 && !e.offloaded:
			t.Errorf("entry %d, which the Store holds, kept its body", i)
		}
	}
	c.mu.Unlock()
	_, _, held := st.counts()
	loads0, _, _ := st.counts()
	for i := 0; i < n; i++ {
		if e := c.lookupIn("p", cacheURL(t, i), http.Header{}); e == nil || string(e.body) != string(cacheBody(i, size)) {
			t.Fatalf("entry %d not served", i)
		}
	}
	if loads, _, _ := st.counts(); held != n-n/4 || loads-loads0 > held {
		t.Errorf("store holds %d entries, %d loads", held, loads-loads0)
	}
	checkCacheAccounting(t, c)
	// memory-only entries are bounded by MaxBytes, as ever
	c.mu.Lock()
	c.MaxBytes = 8 << 10
	c.evictLocked()
	c.mu.Unlock()
	checkCacheAccounting(t, c)
	if c.Size() > 8<<10 {
		t.Errorf("%d bytes in memory with MaxBytes %d", c.Size(), 8<<10)
	}
}

// Trim, for memory pressure: bodies the Store holds go first and stay
// served; then entries go, least recently used first. Nothing reaches
// the Store, and the cache fills again afterwards.
func TestCacheTrim(t *testing.T) {
	const n, size = 30, 4 << 10
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	fill := func(c *Cache) {
		for i := 0; i < n; i++ {
			c.storeSpace("p", cacheURL(t, i), http.Header{}, 200, h, cacheBody(i, size), now, now, AddressPublic)
		}
	}
	// with a Store
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	fill(c)
	before := c.Size()
	if before < n*size {
		t.Fatalf("%d bytes before Trim", before)
	}
	const keep = 16 << 10
	if freed := c.Trim(keep); freed != before-c.Size() || c.Size() > keep || c.Len() != n {
		t.Errorf("Trim(%d) freed %d: %d -> %d bytes, %d of %d entries", keep, freed, before, c.Size(), c.Len(), n)
	}
	checkCacheAccounting(t, c)
	if c.Trim(keep) != 0 {
		t.Error("a second Trim freed more")
	}
	if freed := c.Trim(0); c.Size() != 0 || c.Len() != 0 || freed <= 0 {
		t.Errorf("Trim(0) freed %d and left %d bytes, %d entries", freed, c.Size(), c.Len())
	}
	checkCacheAccounting(t, c)
	if _, saves, held := st.counts(); saves != n || held != n {
		t.Errorf("Trim reached the Store: %d saves, %d entries", saves, held)
	}
	for i := 0; i < n; i++ {
		if e := c.lookupIn("p", cacheURL(t, i), http.Header{}); e == nil || string(e.body) != string(cacheBody(i, size)) {
			t.Fatalf("entry %d not served after Trim", i)
		}
	}
	checkCacheAccounting(t, c)
	// without one: least recently used entries go, the others stay
	m := NewCache(0)
	fill(m)
	if e := m.lookupIn("p", cacheURL(t, 0), http.Header{}); e == nil {
		t.Fatal("entry 0 missing")
	}
	m.Trim(3 * (size + 1024))
	checkCacheAccounting(t, m)
	if m.Size() > 3*(size+1024) || m.Len() < 2 || m.Len() > 3 {
		t.Errorf("memory-only cache after Trim: %d entries, %d bytes", m.Len(), m.Size())
	}
	if m.lookupIn("p", cacheURL(t, 0), http.Header{}) == nil || m.lookupIn("p", cacheURL(t, n-1), http.Header{}) == nil ||
		m.lookupIn("p", cacheURL(t, 1), http.Header{}) != nil {
		t.Error("Trim did not keep the most recently used entries")
	}
	if m.Trim(-1); m.Len() != 0 || m.Size() != 0 {
		t.Errorf("Trim(-1) left %d entries", m.Len())
	}
	fill(m)
	if m.Len() != n {
		t.Errorf("the cache did not fill again after Trim: %d entries", m.Len())
	}
	var z Cache
	if z.Trim(0) != 0 {
		t.Error("Trim of the zero Cache")
	}
}

// The default budgets: 8 MiB of bodies that are in the Store too, the
// whole budget for entries that exist in memory only.
func TestCacheDefaultStoredBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("stores 80 MiB")
	}
	const n, size = 40, 1 << 20
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	for i := 0; i < n; i++ {
		c.storeIn("p", cacheURL(t, i), http.Header{}, 200, h, make([]byte, size), now, now)
	}
	checkCacheAccounting(t, c)
	if c.Len() != n || c.Size() > DefaultCacheStoredBytes+n*1024 {
		t.Errorf("with a Store: %d entries, %d bytes in memory; want %d entries within %d bytes", c.Len(), c.Size(), n, DefaultCacheStoredBytes+n*1024)
	}
	// without a Store nothing changes: bodies stay up to MaxBytes
	m := NewCache(0)
	for i := 0; i < n; i++ {
		m.storeIn("p", cacheURL(t, i), http.Header{}, 200, h, make([]byte, size), now, now)
	}
	checkCacheAccounting(t, m)
	if m.Len() != n || m.Size() < n*size {
		t.Errorf("without a Store: %d entries, %d bytes; want %d entries and their %d bytes", m.Len(), m.Size(), n, n*size)
	}
	// entries the Store never gets (Vary: Cookie) stay whole in memory
	v := NewCache(0)
	v.Store = newCopyStore()
	hv := http.Header{"Cache-Control": {"max-age=600"}, "Vary": {"Cookie"}}
	for i := 0; i < n; i++ {
		v.storeIn("p", cacheURL(t, i), http.Header{"Cookie": {"a=1"}}, 200, hv, make([]byte, size), now, now)
	}
	checkCacheAccounting(t, v)
	if _, saves, _ := v.Store.(*copyStore).counts(); saves != 0 || v.Len() != n || v.Size() < n*size {
		t.Errorf("memory-only entries with a Store: %d saves, %d entries, %d bytes", saves, v.Len(), v.Size())
	}
}

// An offloaded body is served only if the Store still has the very
// bytes: a Store that dropped the entry, or kept an older response for
// the key (a save it skipped), makes it a miss, never a wrong body.
func TestCacheOffloadedBodyVerified(t *testing.T) {
	st := newCopyStore()
	c := NewCache(0)
	c.Store = st
	c.MaxStoredBytes, c.maxCold = 1, 1<<20 // every body is offloaded at once
	h := http.Header{"Cache-Control": {"max-age=600"}}
	now := time.Now()
	store := func(i int, body []byte) {
		c.storeIn("p", cacheURL(t, i), http.Header{}, 200, h, body, now, now)
	}
	key := func(i int) string { return partitionedKey("p", cacheURL(t, i)) }
	store(1, []byte("first response"))
	store(2, []byte("other response"))
	store(3, []byte("third response"))
	checkCacheAccounting(t, c)
	if c.Size() > 3*1024 {
		t.Fatalf("bodies not offloaded: %d bytes", c.Size())
	}
	// dropped by the Store
	st.Delete(key(1))
	if e := c.lookupIn("p", cacheURL(t, 1), http.Header{}); e != nil {
		t.Errorf("entry whose body the Store dropped was served: %q", e.body)
	}
	if c.Len() != 2 {
		t.Errorf("%d entries after a lost body, want 2", c.Len())
	}
	// the Store holds other bytes under the key (same length, and not)
	st.mu.Lock()
	st.m[key(2)].Body = []byte("OTHER RESPONSE")
	st.m[key(3)].Body = []byte("short")
	st.mu.Unlock()
	for _, i := range []int{2, 3} {
		if e := c.lookupIn("p", cacheURL(t, i), http.Header{}); e != nil {
			t.Errorf("entry %d served with bytes that are not its own: %q", i, e.body)
		}
	}
	checkCacheAccounting(t, c)
	if c.Len() != 0 {
		t.Errorf("%d entries left, want 0", c.Len())
	}
	// a save the Store skipped: the entry lives while its body is in
	// memory, and is a miss once it was offloaded
	st.skip = true
	c.MaxStoredBytes = 1 << 20
	store(4, []byte("never saved"))
	if e := c.lookupIn("p", cacheURL(t, 4), http.Header{}); e == nil || string(e.body) != "never saved" {
		t.Error("entry with its body in memory not served")
	}
	c.MaxStoredBytes = 1
	store(5, []byte("pushes 4 out"))
	if e := c.lookupIn("p", cacheURL(t, 4), http.Header{}); e != nil {
		t.Errorf("entry the Store never saved was served after its body went: %q", e.body)
	}
	checkCacheAccounting(t, c)
}

// A 304 for an entry whose body was offloaded: the response has the
// body, and the Store gets the whole record again (headers and body are
// saved as one), whether or not the caller still holds the bytes.
func TestCacheFreshenOffloaded(t *testing.T) {
	for _, withHave := range []bool{true, false} {
		st := newCopyStore()
		c := NewCache(0)
		c.Store = st
		c.MaxStoredBytes, c.maxCold = 16, 1<<20
		h := http.Header{"Cache-Control": {"max-age=0"}, "Etag": {`"v1"`}}
		t0 := time.Now().Add(-time.Hour)
		u := cacheURL(t, 1)
		body := []byte(strings.Repeat("revalidated body ", 20))
		c.storeIn("p", u, http.Header{}, 200, h, body, t0, t0)
		have := c.lookupIn("p", u, http.Header{})
		if have == nil || string(have.body) != string(body) {
			t.Fatal("lookup of the offloaded entry failed")
		}
		// its body went again while the conditional request was out
		c.storeIn("p", cacheURL(t, 2), http.Header{}, 200, h, make([]byte, 64), t0, t0)
		c.mu.Lock()
		off := c.entries[partitionedKey("p", u)].offloaded
		c.mu.Unlock()
		if !off {
			t.Fatal("the entry's body is still in memory: the test measures nothing")
		}
		loads, _, _ := st.counts()
		now := time.Now()
		if !withHave {
			have = nil
		}
		e := c.freshenWith("p", u, http.Header{"Cache-Control": {"max-age=600"}, "X-New": {"1"}}, now, now, have)
		if e == nil || string(e.body) != string(body) || e.header.Get("X-New") != "1" || !e.fresh(now) {
			t.Fatalf("have=%v: freshen returned %+v", withHave, e)
		}
		if after, _, _ := st.counts(); withHave && after != loads {
			t.Errorf("freshen read the Store %d times though the caller held the body", after-loads)
		}
		r, ok := st.Load(partitionedKey("p", u))
		if !ok || string(r.Body) != string(body) || r.Header.Get("X-New") != "1" || !r.ResponseTime.Equal(now) {
			t.Errorf("have=%v: the Store's record after freshen: ok=%v body %d bytes headers %v", withHave, ok, len(r.Body), r.Header)
		}
		checkCacheAccounting(t, c)
		if e2 := c.lookupIn("p", u, http.Header{}); e2 == nil || string(e2.body) != string(body) || e2.header.Get("X-New") != "1" {
			t.Errorf("have=%v: lookup after freshen: %+v", withHave, e2)
		}
		// a caller's bytes that are not the entry's are not trusted
		c.storeIn("p", cacheURL(t, 3), http.Header{}, 200, h, make([]byte, 64), t0, t0)
		wrong := *e
		wrong.body = []byte(strings.Repeat("REVALIDATED BODY ", 20))
		wrong.blen, wrong.bsum = len(wrong.body), 12345
		if e3 := c.freshenWith("p", u, http.Header{}, now, now, &wrong); e3 == nil || string(e3.body) != string(body) {
			t.Errorf("have=%v: freshen with an entry of other bytes returned %+v", withHave, e3)
		}
		wrong = cacheEntry{body: []byte(strings.Repeat("REVALIDATED BODY ", 20))}
		if e3 := c.freshenWith("p", u, http.Header{}, now, now, &wrong); e3 == nil || string(e3.body) != string(body) {
			t.Errorf("have=%v: freshen with foreign bytes returned %+v", withHave, e3)
		}
		checkCacheAccounting(t, c)
	}
}

// End to end: a loader whose cache offloads at once serves cache hits and
// revalidated responses with the right bodies, without new requests.
func TestCacheOffloadThroughLoader(t *testing.T) {
	var hits, n304 atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.HasPrefix(r.URL.Path, "/reval/") {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"`+r.URL.Path+`"`)
			if r.Header.Get("If-None-Match") == `"`+r.URL.Path+`"` {
				n304.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		} else {
			w.Header().Set("Cache-Control", "max-age=600")
		}
		fmt.Fprint(w, strings.Repeat("body of "+r.URL.Path+" ", 200))
	}))
	defer srv.Close()
	st := newCopyStore()
	l := NewLoader()
	l.Cache.Store = st
	l.Cache.MaxStoredBytes, l.Cache.maxCold = 1, 1<<20
	want := func(p string) string { return strings.Repeat("body of "+p+" ", 200) }
	const n = 20
	for round := 0; round < 3; round++ {
		for i := 0; i < n; i++ {
			for _, p := range []string{fmt.Sprintf("/fresh/%d", i), fmt.Sprintf("/reval/%d", i)} {
				resp, err := get(t, l, srv.URL+p)
				if err != nil || string(resp.Body) != want(p) {
					t.Fatalf("round %d %s: %v, %d bytes", round, p, err, len(resp.Body))
				}
				if round > 0 && !resp.FromCache {
					t.Errorf("round %d %s: not served from the cache", round, p)
				}
			}
		}
	}
	if hits.Load() != 4*n || n304.Load() != 2*n {
		t.Errorf("%d requests (%d answered 304), want %d (%d)", hits.Load(), n304.Load(), 4*n, 2*n)
	}
	checkCacheAccounting(t, l.Cache)
	if l.Cache.Size() > 2*n*2048 {
		t.Errorf("cache holds %d bytes in memory with MaxStoredBytes = 1", l.Cache.Size())
	}
}

// Concurrent use (run with -race): stores, lookups, 304s, invalidation
// and a Store that loses entries.
func TestCacheOffloadConcurrent(t *testing.T) {
	st := newCopyStore()
	c := NewCache(256 << 10)
	c.Store = st
	c.MaxStoredBytes = 8 << 10
	h := http.Header{"Cache-Control": {"max-age=600"}, "Etag": {`"x"`}}
	hv := http.Header{"Cache-Control": {"max-age=600"}, "Vary": {"Cookie"}}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			now := time.Now()
			for k := 0; k < 400; k++ {
				i := (g*7 + k) % 40
				u := cacheURL(t, i)
				switch k % 6 {
				case 0:
					c.storeIn("p", u, http.Header{}, 200, h, cacheBody(i, 1<<10), now, now)
				case 1:
					c.storeIn("p", cacheURL(t, 100+i), http.Header{"Cookie": {"a"}}, 200, hv, cacheBody(i, 1<<10), now, now)
				case 2, 3:
					if e := c.lookupIn("p", u, http.Header{}); e != nil && string(e.body) != string(cacheBody(i, 1<<10)) {
						t.Errorf("entry %d served a wrong body", i)
					}
				case 4:
					have := c.lookupIn("p", u, http.Header{})
					if e := c.freshenWith("p", u, http.Header{"X-K": {fmt.Sprint(k)}}, now, now, have); e != nil && string(e.body) != string(cacheBody(i, 1<<10)) {
						t.Errorf("entry %d freshened with a wrong body", i)
					}
				case 5:
					if k%30 == 5 {
						c.Invalidate(u)
					} else if k%30 == 11 {
						st.Delete(partitionedKey("p", u))
					}
				}
			}
		}(g)
	}
	wg.Wait()
	checkCacheAccounting(t, c)
	if c.Size() > c.MaxBytes {
		t.Errorf("size %d over MaxBytes %d", c.Size(), c.MaxBytes)
	}
}

func BenchmarkCacheLookup(b *testing.B) {
	h := http.Header{"Cache-Control": {"max-age=600"}, "Content-Type": {"text/javascript"}, "Etag": {`"abc"`}}
	now := time.Now()
	run := func(b *testing.B, c *Cache) {
		const n = 64
		us := make([]*url.URL, n)
		for i := range us {
			us[i] = cacheURL(b, i)
			c.storeIn("p", us[i], http.Header{}, 200, h, cacheBody(i, 64<<10), now, now)
		}
		b.SetBytes(64 << 10)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			e := c.lookupIn("p", us[i%n], http.Header{})
			if e == nil {
				b.Fatal("miss")
			}
			if hop, err := e.toHopLimited(1 << 20); err != nil || len(hop.body) != 64<<10 {
				b.Fatal("bad hop")
			}
		}
	}
	b.Run("memory", func(b *testing.B) { run(b, NewCache(0)) })
	b.Run("stored-hot", func(b *testing.B) {
		c := NewCache(0)
		c.Store = newCopyStore()
		run(b, c)
	})
	b.Run("stored-offloaded", func(b *testing.B) {
		c := NewCache(0)
		c.Store = newCopyStore()
		c.MaxStoredBytes, c.maxCold = 1, 1<<20
		run(b, c)
	})
}

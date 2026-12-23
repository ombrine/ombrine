package netload

import (
	"container/list"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cache defaults.
const (
	DefaultCacheBytes      = 64 << 20
	DefaultCacheEntryBytes = 8 << 20
	maxHeuristicFreshness  = 7 * 24 * time.Hour
)

// Cache is an in-memory private HTTP cache (RFC 9111 subset): freshness
// from Cache-Control max-age / Expires / heuristics, no-store, no-cache,
// Vary, ETag / Last-Modified revalidation and LRU eviction. It is
// goroutine-safe.
type Cache struct {
	MaxBytes      int64
	MaxEntryBytes int64
	// Store, if set, is a second-level (e.g. on-disk) cache: responses
	// stored in the memory cache are written through to it (without
	// Set-Cookie headers, and not at all when they vary on Cookie or
	// Authorization), memory misses are looked up in it, and
	// Invalidate/Clear propagate to it. Memory LRU eviction does not.
	Store CacheStore

	mu      sync.Mutex
	entries map[string]*cacheEntry
	lru     *list.List // front = most recently used
	size    int64
	now     func() time.Time
}

type cacheEntry struct {
	key      string // partition + "\n" + url
	url      string // cacheKey of the resource URL (for Invalidate)
	status   int
	header   http.Header
	body     []byte
	reqTime  time.Time
	respTime time.Time
	vary     map[string]string // request header values for Vary fields
	space    AddressSpace      // of the server it came from (unknown if from Store)
	elem     *list.Element
}

// CachedResponse is a cache entry as exchanged with a CacheStore.
type CachedResponse struct {
	// Key identifies the entry: the cache partition and the URL. Stores
	// treat it as opaque.
	Key       string
	Partition string // (top-level site, frame site) partition key
	URL       string // resource URL without fragment
	Status    int
	Header    http.Header
	Body      []byte
	// RequestTime and ResponseTime drive age calculation (RFC 9111).
	RequestTime  time.Time
	ResponseTime time.Time
	// Vary holds the request header values the response varies on.
	Vary map[string]string
}

// CacheStore is a persistent backing store for Cache. Implementations
// must be goroutine-safe; they may drop entries at any time (e.g. to stay
// within a size budget) and must never return an entry whose Key differs
// from the one asked for.
type CacheStore interface {
	Load(key string) (*CachedResponse, bool)
	Save(r *CachedResponse)
	Delete(key string)
	// DeleteURL removes the entries for url in every partition.
	DeleteURL(url string)
	Clear()
}

func (e *cacheEntry) toStored() *CachedResponse {
	h := e.header.Clone()
	// Cookies are the jar's business: a cached Set-Cookie would leak
	// session cookies to disk.
	h.Del("Set-Cookie")
	h.Del("Set-Cookie2")
	partition, _, _ := strings.Cut(e.key, "\n")
	vary := make(map[string]string, len(e.vary))
	for k, v := range e.vary {
		vary[k] = v
	}
	return &CachedResponse{Key: e.key, Partition: partition, URL: e.url, Status: e.status, Header: h,
		Body: e.body, RequestTime: e.reqTime, ResponseTime: e.respTime, Vary: vary}
}

// persistable reports whether an entry may be written to the Store: a
// response that varies on Cookie or Authorization would put those request
// header values (session cookies, credentials) on disk.
func (e *cacheEntry) persistable() bool {
	for k := range e.vary {
		switch k {
		case "Cookie", "Authorization":
			return false
		}
	}
	return true
}

func entryFromStored(r *CachedResponse) *cacheEntry {
	e := &cacheEntry{key: r.Key, url: r.URL, status: r.Status, header: r.Header.Clone(), body: r.Body,
		reqTime: r.RequestTime, respTime: r.ResponseTime, vary: map[string]string{}}
	if e.header == nil {
		e.header = http.Header{}
	}
	for k, v := range r.Vary {
		e.vary[http.CanonicalHeaderKey(k)] = v
	}
	return e
}

// NewCache creates a cache bounded to maxBytes (<= 0: 64 MiB).
func NewCache(maxBytes int64) *Cache {
	if maxBytes <= 0 {
		maxBytes = DefaultCacheBytes
	}
	return &Cache{MaxBytes: maxBytes, MaxEntryBytes: DefaultCacheEntryBytes,
		entries: map[string]*cacheEntry{}, lru: list.New(), now: time.Now}
}

func (c *Cache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func cacheKey(u *url.URL) string { return StripFragment(u).String() }

// partitionedKey is the entries key for a URL within a cache partition
// (see cachePartition). Serialized URLs never contain a newline.
func partitionedKey(partition string, u *url.URL) string { return partition + "\n" + cacheKey(u) }

// cacheControl parses a Cache-Control header into directive → value.
func cacheControl(h http.Header) map[string]string {
	cc := map[string]string{}
	for _, v := range h.Values("Cache-Control") {
		if len(v) > 4096 {
			continue
		}
		for _, part := range splitHeaderValues(v) {
			if part == "" {
				continue
			}
			name, val, _ := strings.Cut(part, "=")
			name = strings.ToLower(trimHTTPWhitespace(name))
			val = strings.Trim(trimHTTPWhitespace(val), `"`)
			if _, dup := cc[name]; !dup {
				cc[name] = val
			}
		}
	}
	return cc
}

func parseDelta(s string) (time.Duration, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// Overflowing values mean "very large".
		if strings.Trim(s, "0123456789") == "" {
			return 1 << 62, true
		}
		return 0, false
	}
	if n < 0 {
		return 0, false
	}
	if n > 1<<31 {
		n = 1 << 31
	}
	return time.Duration(n) * time.Second, true
}

func heuristicallyCacheable(status int) bool {
	switch status {
	case 200, 203, 204, 206, 300, 301, 308, 404, 405, 410, 414, 501:
		return true
	}
	return false
}

// freshnessLifetime computes the freshness lifetime of a stored response.
func freshnessLifetime(status int, h http.Header, cc map[string]string) (time.Duration, bool) {
	if v, ok := cc["max-age"]; ok {
		if d, ok := parseDelta(v); ok {
			return d, true
		}
		return 0, true
	}
	date, derr := http.ParseTime(h.Get("Date"))
	if e := h.Get("Expires"); e != "" {
		exp, err := http.ParseTime(e)
		if err != nil {
			return 0, true // invalid Expires = already expired
		}
		if derr != nil {
			return 0, true
		}
		return exp.Sub(date), true
	}
	if lm := h.Get("Last-Modified"); lm != "" && heuristicallyCacheable(status) && derr == nil {
		if t, err := http.ParseTime(lm); err == nil && date.After(t) {
			d := date.Sub(t) / 10
			if d > maxHeuristicFreshness {
				d = maxHeuristicFreshness
			}
			return d, false
		}
	}
	return 0, false
}

func (e *cacheEntry) currentAge(now time.Time) time.Duration {
	apparent := time.Duration(0)
	if date, err := http.ParseTime(e.header.Get("Date")); err == nil {
		if d := e.respTime.Sub(date); d > 0 {
			apparent = d
		}
	}
	ageValue, _ := parseDelta(e.header.Get("Age"))
	corrected := ageValue + e.respTime.Sub(e.reqTime)
	initial := apparent
	if corrected > initial {
		initial = corrected
	}
	return initial + now.Sub(e.respTime)
}

// fresh reports whether e can be served without revalidation.
func (e *cacheEntry) fresh(now time.Time) bool {
	cc := cacheControl(e.header)
	if _, ok := cc["no-cache"]; ok {
		return false
	}
	life, _ := freshnessLifetime(e.status, e.header, cc)
	return life > e.currentAge(now)
}

func (e *cacheEntry) hasValidators() bool {
	return e.header.Get("ETag") != "" || e.header.Get("Last-Modified") != ""
}

func (e *cacheEntry) varyMatches(reqHeader http.Header) bool {
	for name, v := range e.vary {
		if strings.Join(reqHeader.Values(name), ",") != v {
			return false
		}
	}
	return true
}

func varyFields(h http.Header) ([]string, bool) {
	var out []string
	for _, v := range h.Values("Vary") {
		for _, f := range strings.Split(v, ",") {
			f = trimHTTPWhitespace(f)
			if f == "*" {
				return nil, false
			}
			if f != "" {
				out = append(out, http.CanonicalHeaderKey(f))
			}
		}
	}
	return out, true
}

// lookup returns a copy of a stored entry matching the request (in the
// default partition).
func (c *Cache) lookup(u *url.URL, reqHeader http.Header) *cacheEntry {
	return c.lookupIn("", u, reqHeader)
}

// lookupIn is lookup within a cache partition.
func (c *Cache) lookupIn(partition string, u *url.URL, reqHeader http.Header) *cacheEntry {
	key := partitionedKey(partition, u)
	c.mu.Lock()
	e := c.entries[key]
	c.mu.Unlock()
	if e == nil && c.Store != nil {
		// Second level: load from the store (outside the lock: it may do
		// I/O) and promote into memory.
		if r, ok := c.Store.Load(key); ok && r != nil && r.Key == key && r.URL == cacheKey(u) && r.Status >= 100 && r.Status <= 999 {
			ne := entryFromStored(r)
			c.mu.Lock()
			if c.entries == nil {
				c.entries = map[string]*cacheEntry{}
				c.lru = list.New()
			}
			if e = c.entries[key]; e == nil {
				e = ne
				c.insertLocked(e)
			}
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e = c.entries[key]; e == nil || !e.varyMatches(reqHeader) {
		return nil
	}
	c.lru.MoveToFront(e.elem)
	cp := *e
	cp.header = e.header.Clone()
	return &cp
}

// storable decides whether a response may be stored.
func storable(method string, status int, reqHeader, respHeader http.Header, size int64, maxEntry int64) bool {
	if method != "GET" || size > maxEntry {
		return false
	}
	if _, ok := cacheControl(reqHeader)["no-store"]; ok {
		return false
	}
	cc := cacheControl(respHeader)
	if _, ok := cc["no-store"]; ok {
		return false
	}
	if status == 206 || status == 304 {
		return false
	}
	if _, ok := varyFields(respHeader); !ok {
		return false
	}
	_, explicit := freshnessLifetime(status, respHeader, cc)
	if explicit {
		return true
	}
	if !heuristicallyCacheable(status) {
		return false
	}
	_, noCache := cc["no-cache"]
	return noCache || respHeader.Get("ETag") != "" || respHeader.Get("Last-Modified") != ""
}

// store saves a response (in the default partition).
func (c *Cache) store(u *url.URL, reqHeader http.Header, status int, respHeader http.Header, body []byte, reqTime, respTime time.Time) {
	c.storeIn("", u, reqHeader, status, respHeader, body, reqTime, respTime)
}

// storeIn saves a response within a cache partition.
func (c *Cache) storeIn(partition string, u *url.URL, reqHeader http.Header, status int, respHeader http.Header, body []byte, reqTime, respTime time.Time) {
	c.storeSpace(partition, u, reqHeader, status, respHeader, body, reqTime, respTime, AddressUnknown)
}

func (c *Cache) maxEntry() int64 {
	if c.MaxEntryBytes > 0 {
		return c.MaxEntryBytes
	}
	return DefaultCacheEntryBytes
}

// storeSpace is storeIn for a response from a server in address space
// space.
func (c *Cache) storeSpace(partition string, u *url.URL, reqHeader http.Header, status int, respHeader http.Header, body []byte, reqTime, respTime time.Time, space AddressSpace) {
	maxEntry := c.maxEntry()
	if !storable("GET", status, reqHeader, respHeader, int64(len(body)), maxEntry) {
		return
	}
	fields, _ := varyFields(respHeader)
	vary := map[string]string{}
	for _, f := range fields {
		vary[f] = strings.Join(reqHeader.Values(f), ",")
	}
	e := &cacheEntry{key: partitionedKey(partition, u), url: cacheKey(u), status: status, header: respHeader, body: body,
		reqTime: reqTime, respTime: respTime, vary: vary, space: space}
	// The whole entry counts against the per-entry cap: headers and the
	// stored Vary request header values too (a page controls those).
	if entrySize(e)-int64(len(e.key)) > maxEntry {
		return
	}
	e.header = respHeader.Clone()
	e.body = append([]byte(nil), body...)
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*cacheEntry{}
		c.lru = list.New()
	}
	c.removeLocked(e.key)
	c.insertLocked(e)
	var stored *CachedResponse
	persist := e.persistable()
	if c.Store != nil && persist {
		stored = e.toStored()
	}
	c.mu.Unlock()
	switch {
	case stored != nil:
		c.Store.Save(stored)
	case c.Store != nil && !persist:
		c.Store.Delete(e.key) // don't let an older persisted version resurface
	}
}

// insertLocked adds e (not yet present) and evicts LRU entries beyond the
// memory budget.
func (c *Cache) insertLocked(e *cacheEntry) {
	e.elem = c.lru.PushFront(e)
	c.entries[e.key] = e
	c.size += entrySize(e)
	c.evictLocked()
}

// evictLocked removes LRU entries until the cache fits its memory budget.
func (c *Cache) evictLocked() {
	maxBytes := c.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultCacheBytes
	}
	for c.size > maxBytes && c.lru.Len() > 0 {
		old := c.lru.Back().Value.(*cacheEntry)
		c.removeLocked(old.key)
	}
}

// entrySize is the memory an entry is charged for: body, key, URL,
// response headers and the stored Vary request header values.
func entrySize(e *cacheEntry) int64 {
	n := int64(len(e.body)) + int64(len(e.key)) + int64(len(e.url)) + 256
	for k, vs := range e.header {
		n += int64(len(k)) + 16
		for _, v := range vs {
			n += int64(len(v)) + 16
		}
	}
	for k, v := range e.vary {
		n += int64(len(k)+len(v)) + 16
	}
	return n
}

func (c *Cache) removeLocked(key string) {
	if e := c.entries[key]; e != nil {
		c.lru.Remove(e.elem)
		delete(c.entries, key)
		c.size -= entrySize(e)
	}
}

// Invalidate removes the entries for u (in every partition).
func (c *Cache) Invalidate(u *url.URL) {
	target := cacheKey(u)
	c.mu.Lock()
	for key, e := range c.entries {
		if e.url == target {
			c.removeLocked(key)
		}
	}
	c.mu.Unlock()
	if c.Store != nil {
		c.Store.DeleteURL(target)
	}
}

// freshen updates a stored entry after a 304 Not Modified.
func (c *Cache) freshen(partition string, u *url.URL, h304 http.Header, reqTime, respTime time.Time) *cacheEntry {
	c.mu.Lock()
	e := c.entries[partitionedKey(partition, u)]
	if e == nil {
		c.mu.Unlock()
		return nil
	}
	old := entrySize(e)
	for k, v := range h304 {
		switch k {
		case "Content-Length", "Content-Encoding", "Transfer-Encoding", "Content-Range", "Set-Cookie":
			continue
		}
		e.header[k] = append([]string(nil), v...)
	}
	e.reqTime, e.respTime = reqTime, respTime
	c.size += entrySize(e) - old
	c.lru.MoveToFront(e.elem)
	cp := *e
	cp.header = e.header.Clone()
	if entrySize(e)-int64(len(e.key)) > c.maxEntry() {
		// The 304s grew the stored headers past the entry cap: serve this
		// response, but stop caching the resource.
		c.removeLocked(e.key)
		c.mu.Unlock()
		if c.Store != nil {
			c.Store.Delete(e.key)
		}
		return &cp
	}
	c.evictLocked()
	var stored *CachedResponse
	if c.Store != nil && e.persistable() && c.entries[e.key] == e {
		stored = e.toStored()
	}
	c.mu.Unlock()
	if stored != nil {
		c.Store.Save(stored)
	}
	return &cp
}

// Len returns the number of entries; Size their approximate byte size.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Size returns the approximate number of bytes stored.
func (c *Cache) Size() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// Clear empties the cache (and its Store).
func (c *Cache) Clear() {
	c.mu.Lock()
	c.entries = map[string]*cacheEntry{}
	c.lru = list.New()
	c.size = 0
	c.mu.Unlock()
	if c.Store != nil {
		c.Store.Clear()
	}
}

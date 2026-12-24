package netload

import (
	"container/list"
	"hash/crc32"
	"maps"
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
	// DefaultCacheStoredBytes is the default of Cache.MaxStoredBytes.
	DefaultCacheStoredBytes = 8 << 20
	maxHeuristicFreshness   = 7 * 24 * time.Hour
)

// Cache is an in-memory private HTTP cache (RFC 9111 subset): freshness
// from Cache-Control max-age / Expires / heuristics, no-store, no-cache,
// Vary, ETag / Last-Modified revalidation and LRU eviction. It is
// goroutine-safe.
type Cache struct {
	MaxBytes      int64
	MaxEntryBytes int64
	// MaxStoredBytes bounds, within MaxBytes, the entries kept whole in
	// memory among those that the Store holds too (<= 0:
	// DefaultCacheStoredBytes). The body of such an entry is a second
	// copy of bytes a lookup can read from the Store again, so beyond
	// this budget the least recently used bodies are let go: the entry
	// stays (headers, times, Vary values, address space) and its body is
	// loaded from the Store, and verified, when the entry is served. The
	// entries without their body are bounded to the same amount in turn;
	// beyond it the least recently used ones leave memory, as entries
	// always did (a lookup finds them in the Store). A profile with a
	// disk cache used to hold up to MaxBytes of bodies that were all on
	// disk as well. Entries that exist in memory only (no Store, or not
	// persistable) are not concerned: they may use all of MaxBytes.
	MaxStoredBytes int64
	// Store, if set, is a second-level (e.g. on-disk) cache: responses
	// stored in the memory cache are written through to it (without
	// Set-Cookie headers, and not at all when they vary on Cookie or
	// Authorization), memory misses are looked up in it, and
	// Invalidate/Clear propagate to it. Memory LRU eviction does not.
	Store CacheStore

	mu      sync.Mutex
	entries map[string]*cacheEntry
	lru     *list.List // front = most recently used
	// The entries that the Store holds too (cacheEntry.inStore) are in
	// one of two more lists, front = most recently used: hot while their
	// body is in memory, cold once it was offloaded; hotSize and
	// coldSize are the sums of their entrySize
	hot, cold         *list.List
	hotSize, coldSize int64
	maxCold           int64 // budget of the cold entries (0: MaxStoredBytes; tests)
	size              int64
	now               func() time.Time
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
	// inStore: the Store was given this entry, or it was loaded from it.
	// Its body may then be offloaded (Cache.MaxStoredBytes): body is nil
	// and blen and bsum (length and CRC-32) tell the bytes to expect
	// from the Store. selem is the entry's place in Cache.hot, or in
	// Cache.cold once offloaded.
	inStore   bool
	offloaded bool
	blen      int
	bsum      uint32
	selem     *list.Element
	// authed: stored from a request with credentials (Authorization,
	// httpauth_fetch.go): served only to requests with the same
	// credentials (authCred: a hash of them) and never persisted
	// (sign-ins last for the session; Loader.ClearAuth drops them)
	authed   bool
	authCred [32]byte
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

// CacheStoreHolder is an optional interface of a CacheStore that can
// tell, without I/O, whether it holds an entry for key now (queued to be
// written counts). A store may skip a Save (a write queue that is full,
// an entry over its limits): Cache asks before it lets go of the body
// of an entry it gave to the Store (MaxStoredBytes), and keeps whole, as
// an entry in memory only, one the Store does not hold. Without this
// interface a Store is taken to hold what it was given; a body it turns
// out not to have makes the entry a miss when it is next asked for.
type CacheStoreHolder interface {
	Holds(key string) bool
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
	if e.authed {
		return false
	}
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
	e.markStored()
	if e.header == nil {
		e.header = http.Header{}
	}
	for k, v := range r.Vary {
		e.vary[http.CanonicalHeaderKey(k)] = v
	}
	return e
}

// markStored records that the Store holds e (called before e is shared):
// its body may be offloaded later, and is then recognized by its length
// and checksum.
func (e *cacheEntry) markStored() {
	e.inStore = true
	e.blen = len(e.body)
	e.bsum = crc32.ChecksumIEEE(e.body)
}

// NewCache creates a cache bounded to maxBytes (<= 0: 64 MiB).
func NewCache(maxBytes int64) *Cache {
	if maxBytes <= 0 {
		maxBytes = DefaultCacheBytes
	}
	return &Cache{MaxBytes: maxBytes, MaxEntryBytes: DefaultCacheEntryBytes,
		entries: map[string]*cacheEntry{}, lru: list.New(), hot: list.New(), cold: list.New(), now: time.Now}
}

// initLocked makes the zero Cache usable.
func (c *Cache) initLocked() {
	if c.entries == nil {
		c.entries = map[string]*cacheEntry{}
	}
	if c.lru == nil {
		c.lru = list.New()
	}
	if c.hot == nil {
		c.hot = list.New()
	}
	if c.cold == nil {
		c.cold = list.New()
	}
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
			// Fail closed on oversized Cache-Control headers so a hidden
			// no-store/no-cache directive cannot be bypassed.
			cc["no-store"] = ""
			cc["no-cache"] = ""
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
			c.initLocked()
			if e = c.entries[key]; e == nil {
				e = ne
				c.insertLocked(e)
			}
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	if e = c.entries[key]; e == nil || !e.varyMatches(reqHeader) || !e.authMatches(reqHeader) {
		c.mu.Unlock()
		return nil
	}
	c.touchLocked(e)
	cp := *e
	cp.header = e.header.Clone()
	cp.elem, cp.selem = nil, nil
	c.mu.Unlock()
	if cp.offloaded && !c.fetchBody(e, &cp) {
		return nil // the Store lost the body: a miss
	}
	return &cp
}

// fetchBody gives cp, a copy of the offloaded entry e, its body from the
// Store (which may do I/O: called without the lock). The bytes must be
// the ones that were offloaded: a Store that dropped the entry, or still
// holds an older response for the key (a save it skipped), makes the
// entry useless, and it is removed. On success the body goes back into
// memory with e (the most recently used bodies are the hot ones).
func (c *Cache) fetchBody(e, cp *cacheEntry) bool {
	var body []byte
	ok := false
	if st := c.Store; st != nil {
		if r, found := st.Load(cp.key); found && r != nil && r.Key == cp.key && len(r.Body) == cp.blen &&
			crc32.ChecksumIEEE(r.Body) == cp.bsum {
			body, ok = r.Body, true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.entries[cp.key]
	if !ok {
		if cur == e && e.offloaded {
			c.removeLocked(e.key)
		}
		return false
	}
	cp.body, cp.offloaded = body, false
	if cur == e && e.offloaded {
		c.cold.Remove(e.selem)
		c.coldSize -= entrySize(e)
		e.body, e.offloaded = body, false
		c.size += int64(len(body))
		c.hotSize += entrySize(e)
		e.selem = c.hot.PushFront(e)
		c.evictLocked()
	}
	return true
}

// touchLocked marks e as the most recently used entry.
func (c *Cache) touchLocked(e *cacheEntry) {
	c.lru.MoveToFront(e.elem)
	switch {
	case e.selem == nil:
	case e.offloaded:
		c.cold.MoveToFront(e.selem)
	default:
		c.hot.MoveToFront(e.selem)
	}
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
	if status == 206 || status == 304 || status == 401 || status == 407 {
		return false // challenges are answered, never replayed (httpauth_fetch.go)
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
	e.authed, e.authCred = authCredOf(reqHeader) // httpauth_cache.go
	// The whole entry counts against the per-entry cap: headers and the
	// stored Vary request header values too (a page controls those).
	if entrySize(e)-int64(len(e.key)) > maxEntry {
		return
	}
	e.header = respHeader.Clone()
	e.body = append([]byte(nil), body...)
	var stored *CachedResponse
	persist := e.persistable()
	if c.Store != nil && persist {
		// made before e is shared: inserting it may offload its body
		stored = e.toStored()
		e.markStored()
	}
	c.mu.Lock()
	c.initLocked()
	c.removeLocked(e.key)
	c.insertLocked(e)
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
	if e.inStore {
		e.selem = c.hot.PushFront(e)
		c.hotSize += entrySize(e)
	}
	c.evictLocked()
}

// evictLocked lets go of the least recently used bodies that the Store
// holds too, beyond MaxStoredBytes, and of the least recently used
// entries without a body beyond the same amount; then it removes LRU
// entries until the cache fits its memory budget.
func (c *Cache) evictLocked() {
	maxStored := c.MaxStoredBytes
	if maxStored <= 0 {
		maxStored = DefaultCacheStoredBytes
	}
	for c.hotSize > maxStored && c.hot.Len() > 0 {
		e := c.hot.Back().Value.(*cacheEntry)
		if !c.storeHoldsLocked(e) {
			// the Store dropped the save (CacheStoreHolder): the entry
			// is in memory only, and stays whole
			c.hot.Remove(e.selem)
			c.hotSize -= entrySize(e)
			e.selem, e.inStore = nil, false
			continue
		}
		c.offloadLocked(e)
	}
	maxCold := c.maxCold
	if maxCold <= 0 {
		maxCold = maxStored
	}
	// the most recently used one stays whatever its size: it is the
	// entry being stored or served
	for c.coldSize > maxCold && c.cold.Len() > 1 {
		c.removeLocked(c.cold.Back().Value.(*cacheEntry).key)
	}
	maxBytes := c.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultCacheBytes
	}
	for c.size > maxBytes && c.lru.Len() > 0 {
		old := c.lru.Back().Value.(*cacheEntry)
		c.removeLocked(old.key)
	}
}

// storeHoldsLocked reports whether the Store can give e's body back, as
// far as it tells.
func (c *Cache) storeHoldsLocked(e *cacheEntry) bool {
	if c.Store == nil {
		return false
	}
	if h, ok := c.Store.(CacheStoreHolder); ok {
		return h.Holds(e.key)
	}
	return true
}

// offloadLocked drops the in-memory body of a hot entry; the entry stays,
// as the most recently used of the cold ones (the hot list gives them up
// in the order of their last use).
func (c *Cache) offloadLocked(e *cacheEntry) {
	c.hot.Remove(e.selem)
	c.hotSize -= entrySize(e)
	c.size -= int64(len(e.body))
	e.body, e.offloaded = nil, true
	e.selem = c.cold.PushFront(e)
	c.coldSize += entrySize(e)
}

// entrySize is the memory an entry is charged for: body (while it is in
// memory), key, URL, response headers and the stored Vary request header
// values.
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
		switch {
		case e.selem == nil:
		case e.offloaded:
			c.cold.Remove(e.selem)
			c.coldSize -= entrySize(e)
		default:
			c.hot.Remove(e.selem)
			c.hotSize -= entrySize(e)
		}
		e.selem = nil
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
	return c.freshenWith(partition, u, h304, reqTime, respTime, nil)
}

// freshenWith is freshen for a caller that holds have, the entry as its
// lookup returned it: if the body was offloaded since, have's bytes are
// used (when they are the same ones) instead of reading the Store again.
func (c *Cache) freshenWith(partition string, u *url.URL, h304 http.Header, reqTime, respTime time.Time, have *cacheEntry) *cacheEntry {
	return c.freshenWithReq(partition, u, nil, h304, reqTime, respTime, have)
}

func (c *Cache) freshenWithReq(partition string, u *url.URL, reqHeader, h304 http.Header, reqTime, respTime time.Time, have *cacheEntry) *cacheEntry {
	key := partitionedKey(partition, u)
	c.mu.Lock()
	e := c.entries[key]
	if e == nil {
		c.mu.Unlock()
		return nil
	}
	// Do not merge a 304 onto an entry that another request replaced with
	// different credentials, Vary values, or ETag.
	if have != nil && (e.authed != have.authed || e.authCred != have.authCred ||
		!maps.Equal(e.vary, have.vary) ||
		(have.header != nil && e.header.Get("ETag") != "" && have.header.Get("ETag") != "" && e.header.Get("ETag") != have.header.Get("ETag"))) {
		c.mu.Unlock()
		return nil
	}
	// the body is needed for the response and for the Store, which
	// saves headers and body as one record
	body := e.body
	if e.offloaded {
		if have != nil && have.inStore && !have.offloaded && len(have.body) == have.blen &&
			have.blen == e.blen && have.bsum == e.bsum {
			body = have.body // the bytes a lookup verified
		} else {
			probe := *e
			c.mu.Unlock()
			if !c.fetchBody(e, &probe) {
				return nil
			}
			c.mu.Lock()
			if c.entries[key] != e {
				c.mu.Unlock()
				return nil // replaced or removed meanwhile
			}
			body = probe.body
		}
	}
	old := entrySize(e)
	for k, v := range h304 {
		switch k {
		case "Content-Length", "Content-Encoding", "Transfer-Encoding", "Content-Range", "Set-Cookie", "Set-Cookie2":
			continue
		}
		e.header[k] = append([]string(nil), v...)
	}
	// Re-evaluate Cache-Control: no-store and Vary after merging 304 headers.
	_, noStore := cacheControl(e.header)["no-store"]
	vf, varyOK := varyFields(e.header)
	if len(h304.Values("Vary")) > 0 && varyOK {
		nv := make(map[string]string, len(vf))
		for _, f := range vf {
			if reqHeader != nil {
				nv[f] = strings.Join(reqHeader.Values(f), ",")
			} else if prev, had := e.vary[f]; had {
				nv[f] = prev
			} else {
				nv[f] = ""
			}
		}
		e.vary = nv
	}
	e.reqTime, e.respTime = reqTime, respTime
	c.size += entrySize(e) - old
	switch {
	case e.offloaded:
		c.coldSize += entrySize(e) - old
	case e.inStore:
		c.hotSize += entrySize(e) - old
	}
	c.touchLocked(e)
	cp := *e
	cp.header = e.header.Clone()
	cp.elem, cp.selem = nil, nil
	cp.body, cp.offloaded = body, false
	if noStore || !varyOK || entrySize(&cp)-int64(len(e.key)) > c.maxEntry() {
		// Evict on no-store, Vary: *, or oversized merged headers: serve this
		// response, but stop caching the resource.
		c.removeLocked(e.key)
		c.mu.Unlock()
		if c.Store != nil {
			c.Store.Delete(e.key)
		}
		return &cp
	}
	deleteStored := false
	if !e.persistable() {
		if e.inStore {
			if e.offloaded {
				c.cold.Remove(e.selem)
				c.coldSize -= entrySize(e)
				e.body, e.offloaded = body, false
				c.size += int64(len(body))
			} else {
				c.hot.Remove(e.selem)
				c.hotSize -= entrySize(e)
			}
			e.selem, e.inStore = nil, false
		}
		deleteStored = c.Store != nil
	}
	c.evictLocked()
	var stored *CachedResponse
	if c.Store != nil && e.persistable() && c.entries[e.key] == e {
		stored = cp.toStored()
	}
	c.mu.Unlock()
	if deleteStored {
		c.Store.Delete(e.key)
	} else if stored != nil {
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

// Trim lets go of memory until the cache holds at most target bytes
// (<= 0: all of it), for a caller under memory pressure, and returns the
// bytes it freed. The bodies that the Store holds too go first, least
// recently used first: their entries stay and are served from the Store
// as before. Then whole entries go, least recently used first: what
// only memory held (no Store, or not persistable) is fetched again when
// it is next asked for. The Store and the budgets are left as they are:
// the cache fills again with the responses that follow.
func (c *Cache) Trim(target int64) int64 {
	if target < 0 {
		target = 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	before := c.size
	for c.size > target && c.hot.Len() > 0 {
		e := c.hot.Back().Value.(*cacheEntry)
		if !c.storeHoldsLocked(e) {
			c.hot.Remove(e.selem)
			c.hotSize -= entrySize(e)
			e.selem, e.inStore = nil, false
			continue
		}
		c.offloadLocked(e)
	}
	for c.size > target && c.lru.Len() > 0 {
		c.removeLocked(c.lru.Back().Value.(*cacheEntry).key)
	}
	return before - c.size
}

// Clear empties the cache (and its Store).
func (c *Cache) Clear() {
	c.mu.Lock()
	c.entries = map[string]*cacheEntry{}
	c.lru = list.New()
	c.hot, c.cold = list.New(), list.New()
	c.size, c.hotSize, c.coldSize = 0, 0, 0
	c.mu.Unlock()
	if c.Store != nil {
		c.Store.Clear()
	}
}

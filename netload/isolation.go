package netload

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Cross-site isolation helpers of the HTTP fetch (http.go): the A>B>A
// cache partition marker, redirect-chain SameSite taint, opaque top-level
// documents, which responses may set HSTS, partition-scoped cache
// invalidation and the CORS-preflight cache of a profile.

// crossSiteFrame prefixes the frame half of a cache partition for a
// request whose initiating document has a cross-site ancestor
// (Request.CrossSiteAncestor) although its own site is the top-level
// one: A embedding B embedding A is not A's own context.
const crossSiteFrame = "xs:"

// redirectChainCrossSite reports whether an earlier hop of a subresource
// or frame fetch went to a site other than the top-level one: the
// following hops are then cross-site for SameSite cookies (RFC 6265bis
// section 5.2: a redirect through another site does not launder a
// request back into a same-site one). Top-level navigations are judged
// by their initiator alone.
func redirectChainCrossSite(req *Request, earlier []*url.URL) bool {
	if req.Dest == DestDocument || len(earlier) == 0 {
		return false
	}
	top := req.TopLevel
	if top == nil {
		top = req.Initiator
	}
	if top == nil {
		return false // the browser's own request
	}
	ts := siteURL(top)
	for _, u := range earlier {
		if !SameSite(u, ts) {
			return true
		}
	}
	return false
}

// opaquePartition reports whether a cache partition (cachePartition) has
// an opaque top-level site (data:, file:, about: ...): two such documents
// are unrelated origins, so their requests neither read nor write the
// HTTP cache (like netPartition, which gives them no shared network
// state).
func opaquePartition(p string) bool {
	top, _, _ := strings.Cut(p, " ")
	return !strings.Contains(top, "://")
}

// hstsHeaderAllowed reports whether a Strict-Transport-Security header
// received for a request to u is honoured: for top-level navigations and
// for requests of the top-level site's own documents to its own site.
// A third party (an embedded image, script or frame of another site)
// could otherwise set one entry per subdomain and read the bits back on
// any other site by loading http:// URLs (an "HSTS supercookie"; Safari
// and Chromium restrict it the same way).
func hstsHeaderAllowed(req *Request, u *url.URL) bool {
	if req.Dest == DestDocument {
		return true
	}
	top := req.TopLevel
	if top == nil {
		top = req.Initiator
	}
	if top == nil {
		return true // the browser's own request
	}
	return SameSite(u, siteURL(top)) && initiatorInTopLevelSite(req)
}

// invalidateIn removes the entries for u in one cache partition (every
// network class of it): an unsafe request invalidates what its own
// context cached, never another site's partition, which it could
// otherwise probe or flush (HTTP cache partitioning).
func (c *Cache) invalidateIn(base string, u *url.URL) {
	target := cacheKey(u)
	prefix := base + " #"
	var keys []string
	c.mu.Lock()
	for key, e := range c.entries {
		if e.url == target && strings.HasPrefix(key, prefix) {
			c.removeLocked(key)
		}
	}
	c.mu.Unlock()
	if c.Store == nil {
		return
	}
	for _, class := range []netClass{classBrowser, classPage, classPrivate, classPublic} {
		keys = append(keys, partitionedKey(base+class.cacheTag(), u))
		keys = append(keys, partitionedKey(base+class.cacheTag()+" #anon", u))
	}
	for _, k := range keys {
		c.Store.Delete(k)
	}
}

// invalidateUnsafe applies RFC 9111 §4.4 cache invalidation after a
// non-error response to an unsafe request method: the target URI and
// any same-origin Location or Content-Location URI are invalidated
// within the request's own cache partition.
func (c *Cache) invalidateUnsafe(base string, u *url.URL, status int, h http.Header) {
	if c == nil || status < 200 || status >= 400 {
		return
	}
	c.invalidateIn(base, u)
	for _, hdr := range []string{"Location", "Content-Location"} {
		v := strings.TrimSpace(h.Get(hdr))
		if v == "" {
			continue
		}
		ref, err := Resolve(u, v)
		if err != nil || !SameOrigin(u, ref) {
			continue
		}
		c.invalidateIn(base, ref)
	}
}

// NetworkPartition returns the network partition of a request to target
// (top-level site, plus a cross-site marker for frames of other sites;
// "" for an opaque top-level site): state kept for a request, such as a
// CORS preflight result, is shared only within it.
func NetworkPartition(req *Request, target *url.URL) string {
	return netPartition(req, target)
}

// PreflightCache is the CORS-preflight cache of a profile
// (internal/secfetch): entries keyed by the caller (network partition,
// origin, URL, credentials mode), each with an expiry. It lives on the
// profile's NetworkState, so containers and private windows have their
// own, and NetworkState.Clear empties it.
type PreflightCache struct {
	mu sync.Mutex
	m  map[string]PreflightEntry
}

// PreflightEntry is a cached CORS-preflight result.
type PreflightEntry struct {
	Methods, Headers []string
	Expires          time.Time
}

// MaxPreflightEntries bounds a PreflightCache.
const MaxPreflightEntries = 1024

// Get returns the entry for key if it has not expired at now.
func (c *PreflightCache) Get(key string, now time.Time) (PreflightEntry, bool) {
	if c == nil {
		return PreflightEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return PreflightEntry{}, false
	}
	if now.After(e.Expires) {
		delete(c.m, key)
		return PreflightEntry{}, false
	}
	return e, true
}

// Put stores e under key; a full cache first drops expired entries, then
// everything.
func (c *PreflightCache) Put(key string, e PreflightEntry, now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]PreflightEntry{}
	}
	if _, ok := c.m[key]; !ok && len(c.m) >= MaxPreflightEntries {
		for k, x := range c.m {
			if now.After(x.Expires) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= MaxPreflightEntries {
			c.m = map[string]PreflightEntry{}
		}
	}
	c.m[key] = e
}

// Clear empties the cache.
func (c *PreflightCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// Len returns the number of entries (tests).
func (c *PreflightCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// Preflights returns the CORS-preflight cache of the loader's profile
// (its NetworkState's; the loader's own with a supplied Client).
func (l *Loader) Preflights() *PreflightCache {
	l.init()
	if l.Net != nil {
		return &l.Net.preflights
	}
	return &l.preflights
}

// RemoveSite removes the dynamic HSTS entries of site (a registrable
// domain or a host: the entries of its registrable domain, every
// subdomain included) and returns how many it removed. Preloaded hosts
// are not affected.
func (h *HSTS) RemoveSite(site string) int {
	host := normalizeHSTSHost(site)
	if host == "" {
		return 0
	}
	reg := registrableDomain(host)
	h.mu.Lock()
	var hosts []string
	for x := range h.site[reg] {
		hosts = append(hosts, x)
	}
	n := 0
	for _, x := range hosts {
		if h.delLocked(x) {
			n++
		}
	}
	h.mu.Unlock()
	if n > 0 && h.OnChange != nil {
		h.OnChange()
	}
	return n
}

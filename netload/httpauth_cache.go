package netload

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Session store limits.
const (
	maxAuthEntries   = 128
	maxAuthPaths     = 16 // protection-space path prefixes per entry
	maxAuthProvided  = 16
	maxAuthOriginLen = 512
)

// AuthCache holds the HTTP authentication credentials of a browsing
// session, in memory only: one entry per protection space (server
// origin, or proxy, plus realm and scheme), as Chromium's HTTP auth
// cache. Entries the server accepted are sent preemptively to the paths
// below the one that was challenged (RFC 7617 section 2.2); the others
// only answer a challenge. A Loader makes its own if Loader.Auth is nil;
// loaders that share one share the sign-ins. Goroutine-safe.
type AuthCache struct {
	mu       sync.Mutex
	entries  []*authEntry
	clock    uint64
	provided map[string]authIdentity // origin -> identity for its next challenge
}

type authIdentity struct{ user, pass string }

// authEntry is one protection space's credentials.
type authEntry struct {
	key       string // serialized server origin, or "proxy " + proxy host:port
	realm     string
	scheme    string // "basic" or "digest"
	user      string
	pass      string
	paths     []string // path prefixes sent preemptively (servers)
	digest    digestParams
	nc        uint32
	confirmed bool // the server accepted these credentials
	used      uint64
}

// NewAuthCache returns an empty credential store.
func NewAuthCache() *AuthCache { return &AuthCache{} }

func (l *Loader) authCache() *AuthCache {
	l.authOnce.Do(func() {
		if l.Auth == nil {
			l.Auth = NewAuthCache()
		}
	})
	return l.Auth
}

// authOriginKey is the protection-space key of a server URL: its
// serialized origin.
func authOriginKey(u *url.URL) string { return Origin(u) }

// authProxyKey is the protection-space key of a proxy.
func authProxyKey(pu *url.URL) string { return "proxy " + Origin(pu) }

// authDir returns the protection-space prefix of a request path: the
// path up to its last "/".
func authDir(p string) string {
	if p == "" {
		return "/"
	}
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i+1]
	}
	return "/"
}

func (c *AuthCache) touch(e *authEntry) {
	c.clock++
	e.used = c.clock
}

// preemptive returns the accepted entry for key whose protection space
// contains path (longest prefix), or nil.
func (c *AuthCache) preemptive(key, path string) *authEntry {
	if path == "" {
		path = "/"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var best *authEntry
	bestLen := -1
	for _, e := range c.entries {
		if e.key != key || !e.confirmed {
			continue
		}
		for _, p := range e.paths {
			if len(p) > bestLen && strings.HasPrefix(path, p) {
				best, bestLen = e, len(p)
			}
		}
	}
	if best != nil {
		c.touch(best)
	}
	return best
}

// proxyEntry returns the accepted entry of a proxy, or nil.
func (c *AuthCache) proxyEntry(key string) *authEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.key == key && e.confirmed {
			c.touch(e)
			return e
		}
	}
	return nil
}

// find returns the entry of a protection space, or nil.
func (c *AuthCache) find(key, realm, scheme string) *authEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.key == key && e.realm == realm && e.scheme == scheme {
			c.touch(e)
			return e
		}
	}
	return nil
}

// put stores credentials for the protection space of challenge ch,
// replacing earlier ones, and returns the new (unconfirmed) entry.
func (c *AuthCache) put(key string, ch AuthChallenge, user, pass, path string) *authEntry {
	e := &authEntry{key: key, realm: ch.Realm(), scheme: ch.Scheme, user: user, pass: pass}
	if ch.Scheme == "digest" {
		e.digest = digestParamsOf(ch)
	}
	if path != "" {
		e.paths = []string{path}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.entries[:0]
	for _, x := range c.entries {
		if !(x.key == key && x.realm == e.realm && x.scheme == e.scheme) {
			out = append(out, x)
		}
	}
	c.entries = out
	if len(c.entries) >= maxAuthEntries {
		lru := 0
		for i, x := range c.entries {
			if x.used < c.entries[lru].used {
				lru = i
			}
		}
		c.entries = append(c.entries[:lru], c.entries[lru+1:]...)
	}
	c.touch(e)
	c.entries = append(c.entries, e)
	return e
}

// drop removes an entry (its credentials were rejected).
func (c *AuthCache) drop(e *authEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, x := range c.entries {
		if x == e {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			return
		}
	}
}

// accepted marks an entry as accepted by the server for path.
func (c *AuthCache) accepted(e *authEntry, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.confirmed = true
	c.addPathLocked(e, path)
}

// rechallenged takes a new challenge of e's protection space (a fresh
// Digest nonce) and adds path to it.
func (c *AuthCache) rechallenged(e *authEntry, ch AuthChallenge, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.scheme == "digest" && ch.Scheme == "digest" {
		e.digest = digestParamsOf(ch)
		e.nc = 0
	}
	c.addPathLocked(e, path)
}

func (c *AuthCache) addPathLocked(e *authEntry, path string) {
	if path == "" {
		return
	}
	for i, p := range e.paths {
		switch {
		case strings.HasPrefix(path, p):
			return // already covered
		case strings.HasPrefix(p, path):
			e.paths[i] = path // a wider space
			return
		}
	}
	if len(e.paths) >= maxAuthPaths {
		e.paths = e.paths[1:]
	}
	e.paths = append(e.paths, path)
}

// authorization returns the credentials header value for one request
// with e (Digest: the next nonce count).
func (c *AuthCache) authorization(e *authEntry, method, uri string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.scheme == "basic" {
		return basicAuthorization(e.user, e.pass)
	}
	e.nc++
	return digestAuthorization(e.digest, e.user, e.pass, method, uri, e.nc, newCnonce())
}

// Provide sets the credentials to answer the next challenge of origin
// (a serialized origin, "https://host[:port]") with, whatever its realm,
// instead of prompting: automation (an MCP tool) and tests. They are
// used once, then kept like typed credentials if the server accepts
// them. An empty user removes them.
func (c *AuthCache) Provide(origin, user, pass string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || len(origin) > maxAuthOriginLen || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	key := authOriginKey(u)
	c.mu.Lock()
	defer c.mu.Unlock()
	if user == "" {
		delete(c.provided, key)
		return true
	}
	if c.provided == nil {
		c.provided = map[string]authIdentity{}
	}
	if _, ok := c.provided[key]; !ok && len(c.provided) >= maxAuthProvided {
		return false
	}
	c.provided[key] = authIdentity{cleanAuthInput(user), cleanAuthInput(pass)}
	return true
}

// takeProvided returns and removes the identity provided for key.
func (c *AuthCache) takeProvided(key string) (authIdentity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.provided[key]
	if ok {
		delete(c.provided, key)
	}
	return id, ok
}

// Clear forgets every credential (clearing browsing data, closing the
// last private window).
func (c *AuthCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
	c.provided = nil
}

// Len returns the number of stored protection spaces.
func (c *AuthCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Has reports whether credentials the server accepted are stored for
// origin (a serialized origin).
func (c *AuthCache) Has(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	key := authOriginKey(u)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.key == key && e.confirmed {
			return true
		}
	}
	return false
}

// authCredOf reports whether request headers h carry credentials
// (Authorization) and a hash of them, for the HTTP cache: a response to
// a credentialed request is served only to requests with the same
// credentials (another user, or none after ClearAuth, gets the server).
func authCredOf(h http.Header) (bool, [32]byte) {
	vs := h.Values("Authorization")
	if len(vs) == 0 {
		return false, [32]byte{}
	}
	return true, sha256.Sum256([]byte(strings.Join(vs, "\n")))
}

// authMatches reports whether cache entry e may answer a request with
// headers h.
func (e *cacheEntry) authMatches(h http.Header) bool {
	if !e.authed {
		return true
	}
	ok, sum := authCredOf(h)
	return ok && subtle.ConstantTimeCompare(sum[:], e.authCred[:]) == 1
}

// dropAuthed removes the entries stored from credentialed requests
// (memory only: they are never persisted).
func (c *Cache) dropAuthed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if e.authed {
			c.removeLocked(k)
		}
	}
}

package netload

import (
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Cookie limits.
const (
	DefaultMaxCookiesPerDomain = 180
	DefaultMaxCookiesTotal     = 3000
	DefaultMaxCookieSize       = 4096 // name + value bytes
	maxCookiePathLen           = 1024
	maxCookieAge               = 400 * 24 * time.Hour
)

// Cookie is a stored cookie (RFC 6265bis storage model).
type Cookie struct {
	Name, Value string
	Domain      string // canonical host or domain, no leading dot
	Path        string
	HostOnly    bool
	Secure      bool
	HttpOnly    bool
	SameSite    http.SameSite // 0 / SameSiteDefaultMode are treated as Lax
	Persistent  bool
	Expires     time.Time // zero for session cookies
	Created     time.Time
	LastAccess  time.Time
	seq         uint64
}

// CookieContext describes the request a cookie operation belongs to.
type CookieContext struct {
	// SiteForCookies is the top-level document URL (nil: same-site, e.g.
	// a navigation typed by the user).
	SiteForCookies *url.URL
	// TopLevelNav marks top-level navigations (Lax cookies are sent on
	// cross-site top-level GET navigations; SameSite cookies may be set).
	TopLevelNav bool
	// Method is the HTTP method ("" = GET).
	Method string
	// FromScript marks document.cookie access: HttpOnly cookies are
	// neither returned nor settable.
	FromScript bool
}

// CookieJar is an in-memory cookie store implementing http.CookieJar with
// public-suffix checks, size/count caps, Secure/HttpOnly/SameSite
// semantics and cookie name prefixes. It is goroutine-safe.
type CookieJar struct {
	MaxPerDomain int
	MaxTotal     int
	MaxSize      int
	// OnChange, if set, is called (outside the jar's lock, possibly from
	// several goroutines) after a persistent cookie was added, changed or
	// removed, e.g. to save the jar. Session-only changes don't call it.
	OnChange func()

	mu       sync.Mutex
	byDomain map[string]map[string]*Cookie // registrable domain -> id -> cookie
	count    int
	seq      uint64
	now      func() time.Time
}

// NewCookieJar returns an empty jar with default limits.
func NewCookieJar() *CookieJar {
	return &CookieJar{MaxPerDomain: DefaultMaxCookiesPerDomain, MaxTotal: DefaultMaxCookiesTotal,
		MaxSize: DefaultMaxCookieSize, byDomain: map[string]map[string]*Cookie{}, now: time.Now}
}

func (j *CookieJar) clock() time.Time {
	if j.now != nil {
		return j.now()
	}
	return time.Now()
}

// canonicalHost is the cookie host of u. A trailing dot is kept:
// "example.com." is another host (and origin) than "example.com", so the
// two never share host-only or __Host- cookies.
func canonicalHost(u *url.URL) string {
	return strings.ToLower(u.Hostname())
}

// cutDot splits a trailing dot off a domain.
func cutDot(d string) (base, dot string) {
	if strings.HasSuffix(d, ".") {
		return d[:len(d)-1], "."
	}
	return d, ""
}

func isIPHost(h string) bool { return net.ParseIP(h) != nil }

// registrableDomain returns eTLD+1 of host, or host itself for IPs,
// public suffixes and single-label hosts.
func registrableDomain(host string) string {
	if host == "" || isIPHost(host) {
		return host
	}
	base, dot := cutDot(host)
	d, err := publicsuffix.EffectiveTLDPlusOne(base)
	if err != nil {
		return host
	}
	return d + dot
}

func isPublicSuffix(d string) bool {
	if isIPHost(d) {
		return false
	}
	base, _ := cutDot(d) // "com." is a public suffix too
	ps, _ := publicsuffix.PublicSuffix(base)
	return ps == base
}

// SameSite reports whether a and b are schemefully same-site.
func SameSite(a, b *url.URL) bool {
	if a == nil || b == nil {
		return true
	}
	sa, sb := strings.ToLower(a.Scheme), strings.ToLower(b.Scheme)
	secA, secB := sa == "https" || sa == "wss", sb == "https" || sb == "wss"
	if secA != secB {
		return false
	}
	return registrableDomain(canonicalHost(a)) == registrableDomain(canonicalHost(b))
}

func domainMatch(host, d string) bool {
	if host == d {
		return true
	}
	return !isIPHost(host) && strings.HasSuffix(host, "."+d)
}

func pathMatch(reqPath, cp string) bool {
	if reqPath == "" {
		reqPath = "/"
	}
	if reqPath == cp {
		return true
	}
	if strings.HasPrefix(reqPath, cp) {
		return strings.HasSuffix(cp, "/") || reqPath[len(cp)] == '/'
	}
	return false
}

func defaultCookiePath(p string) string {
	if p == "" || p[0] != '/' {
		return "/"
	}
	i := strings.LastIndexByte(p, '/')
	if i == 0 {
		return "/"
	}
	return p[:i]
}

func cookieURLSecure(u *url.URL) bool {
	s := strings.ToLower(u.Scheme)
	return s == "https" || s == "wss" || IsPotentiallyTrustworthy(u)
}

func cookieID(name, domain, path string) string { return name + "\x00" + domain + "\x00" + path }

// SetCookies implements http.CookieJar (same-site HTTP context).
func (j *CookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.SetCookiesFromResponse(u, cookies, CookieContext{})
}

// Cookies implements http.CookieJar (same-site HTTP context).
func (j *CookieJar) Cookies(u *url.URL) []*http.Cookie {
	return j.CookiesForRequest(u, CookieContext{})
}

// SetCookiesFromResponse stores cookies received in a response to u.
func (j *CookieJar) SetCookiesFromResponse(u *url.URL, cookies []*http.Cookie, ctx CookieContext) {
	if len(cookies) > 200 {
		cookies = cookies[:200]
	}
	changed := false
	for _, c := range cookies {
		if _, p := j.setOneP(u, c, ctx); p {
			changed = true
		}
	}
	if changed {
		j.changed()
	}
}

func (j *CookieJar) changed() {
	if j.OnChange != nil {
		j.OnChange()
	}
}

// setOne stores one cookie; it reports whether the cookie was accepted.
func (j *CookieJar) setOne(u *url.URL, c *http.Cookie, ctx CookieContext) bool {
	ok, _ := j.setOneP(u, c, ctx)
	return ok
}

// setOneP is setOne that also reports whether persistent state changed
// (a persistent cookie was stored, or a stored persistent cookie was
// replaced or deleted).
func (j *CookieJar) setOneP(u *url.URL, c *http.Cookie, ctx CookieContext) (ok, persist bool) {
	if u == nil || c == nil {
		return false, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return false, false
	}
	host := canonicalHost(u)
	if host == "" {
		return false, false
	}
	maxSize := j.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxCookieSize
	}
	if len(c.Name)+len(c.Value) > maxSize || (c.Name == "" && c.Value == "") {
		return false, false
	}
	// A nameless cookie may not pose as a prefixed one (RFC 6265bis 5.7
	// step 20): "Cookie: __Host-x=evil" would be indistinguishable.
	if c.Name == "" {
		if lv := strings.ToLower(c.Value); strings.HasPrefix(lv, "__secure-") || strings.HasPrefix(lv, "__host-") {
			return false, false
		}
	}
	secureURL := cookieURLSecure(u)
	if ctx.FromScript && c.HttpOnly {
		return false, false
	}
	// Domain attribute.
	domain, hostOnly := host, true
	if d := strings.TrimPrefix(strings.ToLower(c.Domain), "."); d != "" && d != "." {
		if isPublicSuffix(d) {
			if d != host {
				return false, false
			}
		} else {
			if !domainMatch(host, d) {
				return false, false
			}
			if isIPHost(host) && d != host {
				return false, false
			}
			domain, hostOnly = d, d == host && isIPHost(host)
		}
	}
	path := c.Path
	if path == "" || path[0] != '/' {
		path = defaultCookiePath(u.EscapedPath())
	}
	if len(path) > maxCookiePathLen {
		return false, false
	}
	if c.Secure && !secureURL {
		return false, false
	}
	lname := strings.ToLower(c.Name)
	if strings.HasPrefix(lname, "__secure-") && (!c.Secure || !secureURL) {
		return false, false
	}
	if strings.HasPrefix(lname, "__host-") && (!c.Secure || !secureURL || !hostOnly || path != "/") {
		return false, false
	}
	if c.SameSite == http.SameSiteNoneMode && !c.Secure {
		return false, false
	}
	if c.SameSite != http.SameSiteNoneMode && !SameSite(u, ctx.SiteForCookies) && !(ctx.TopLevelNav && !ctx.FromScript) {
		return false, false
	}
	now := j.clock()
	var expires time.Time
	persistent := false
	switch {
	case c.MaxAge < 0:
		expires, persistent = time.Unix(0, 0), true
	case c.MaxAge > 0:
		age := time.Duration(c.MaxAge) * time.Second
		if age > maxCookieAge || age < 0 {
			age = maxCookieAge
		}
		expires, persistent = now.Add(age), true
	case !c.Expires.IsZero():
		expires, persistent = c.Expires, true
		if expires.After(now.Add(maxCookieAge)) {
			expires = now.Add(maxCookieAge)
		}
	}

	reg := registrableDomain(domain)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.byDomain == nil {
		j.byDomain = map[string]map[string]*Cookie{}
	}
	bucket := j.byDomain[reg]
	// Leave Secure Cookies Alone: insecure origins may not shadow Secure
	// cookies.
	if !c.Secure && !secureURL {
		for _, old := range bucket {
			if old.Secure && old.Name == c.Name && (domainMatch(domain, old.Domain) || domainMatch(old.Domain, domain)) && pathMatch(path, old.Path) {
				return false, false
			}
		}
	}
	id := cookieID(c.Name, domain, path)
	old := bucket[id]
	if old != nil && old.HttpOnly && ctx.FromScript {
		return false, false
	}
	if persistent && !expires.After(now) {
		if old != nil {
			delete(bucket, id)
			j.count--
			return true, old.Persistent
		}
		return true, false
	}
	nc := &Cookie{Name: c.Name, Value: c.Value, Domain: domain, Path: path, HostOnly: hostOnly,
		Secure: c.Secure, HttpOnly: c.HttpOnly, SameSite: c.SameSite, Persistent: persistent,
		Expires: expires, Created: now, LastAccess: now}
	if old != nil {
		nc.Created, nc.seq = old.Created, old.seq
	} else {
		j.seq++
		nc.seq = j.seq
	}
	if bucket == nil {
		bucket = map[string]*Cookie{}
		j.byDomain[reg] = bucket
	}
	if old == nil {
		j.count++
	}
	bucket[id] = nc
	before := j.count
	j.enforceLimits(reg, now)
	return true, persistent || (old != nil && old.Persistent) || j.count < before
}

// enforceLimits evicts expired, then least recently used cookies.
func (j *CookieJar) enforceLimits(reg string, now time.Time) {
	maxPer, maxTotal := j.MaxPerDomain, j.MaxTotal
	if maxPer <= 0 {
		maxPer = DefaultMaxCookiesPerDomain
	}
	if maxTotal <= 0 {
		maxTotal = DefaultMaxCookiesTotal
	}
	bucket := j.byDomain[reg]
	if len(bucket) > maxPer {
		j.purgeExpired(now)
		bucket = j.byDomain[reg]
		for len(bucket) > maxPer {
			j.evictLRU(bucket)
		}
	}
	if j.count > maxTotal {
		j.purgeExpired(now)
		for j.count > maxTotal {
			var oldest *Cookie
			var ob map[string]*Cookie
			for _, b := range j.byDomain {
				for _, c := range b {
					if oldest == nil || c.LastAccess.Before(oldest.LastAccess) {
						oldest, ob = c, b
					}
				}
			}
			if oldest == nil {
				break
			}
			delete(ob, cookieID(oldest.Name, oldest.Domain, oldest.Path))
			j.count--
		}
	}
}

// evictLRU removes the least recently used cookie of a domain bucket.
// Non-Secure cookies go first (RFC 6265bis section 5.7, eviction
// priority): otherwise an insecure origin of the domain (or a network
// attacker speaking plain http for it) could flood the bucket to push out
// the site's Secure cookies and then plant its own cookie of that name.
func (j *CookieJar) evictLRU(bucket map[string]*Cookie) {
	var oldest *Cookie
	for _, c := range bucket {
		switch {
		case oldest == nil:
			oldest = c
		case c.Secure != oldest.Secure:
			if !c.Secure {
				oldest = c
			}
		case c.LastAccess.Before(oldest.LastAccess) ||
			(c.LastAccess.Equal(oldest.LastAccess) && c.seq < oldest.seq):
			oldest = c
		}
	}
	if oldest != nil {
		delete(bucket, cookieID(oldest.Name, oldest.Domain, oldest.Path))
		j.count--
	}
}

func (j *CookieJar) purgeExpired(now time.Time) {
	for reg, b := range j.byDomain {
		for id, c := range b {
			if c.Persistent && !c.Expires.After(now) {
				delete(b, id)
				j.count--
			}
		}
		if len(b) == 0 {
			delete(j.byDomain, reg)
		}
	}
}

func safeMethod(m string) bool {
	switch strings.ToUpper(m) {
	case "", "GET", "HEAD", "OPTIONS", "TRACE":
		return true
	}
	return false
}

// matching returns the cookies to send to u in ctx, in RFC order.
func (j *CookieJar) matching(u *url.URL, ctx CookieContext) []*Cookie {
	if u == nil {
		return nil
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return nil
	}
	host := canonicalHost(u)
	secureURL := cookieURLSecure(u)
	sameSite := SameSite(u, ctx.SiteForCookies)
	now := j.clock()
	path := u.EscapedPath()
	j.mu.Lock()
	defer j.mu.Unlock()
	bucket := j.byDomain[registrableDomain(host)]
	var out []*Cookie
	for id, c := range bucket {
		if c.Persistent && !c.Expires.After(now) {
			delete(bucket, id)
			j.count--
			continue
		}
		if c.HostOnly {
			if host != c.Domain {
				continue
			}
		} else if !domainMatch(host, c.Domain) {
			continue
		}
		if !pathMatch(path, c.Path) || (c.Secure && !secureURL) || (c.HttpOnly && ctx.FromScript) {
			continue
		}
		if !sameSite {
			switch c.SameSite {
			case http.SameSiteNoneMode:
			case http.SameSiteStrictMode:
				continue
			default: // Lax (explicit or by default)
				if !ctx.TopLevelNav || !safeMethod(ctx.Method) {
					continue
				}
			}
		}
		c.LastAccess = now
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool {
		if len(out[a].Path) != len(out[b].Path) {
			return len(out[a].Path) > len(out[b].Path)
		}
		return out[a].seq < out[b].seq
	})
	return out
}

// CookiesForRequest returns the cookies to send with a request to u.
func (j *CookieJar) CookiesForRequest(u *url.URL, ctx CookieContext) []*http.Cookie {
	m := j.matching(u, ctx)
	out := make([]*http.Cookie, len(m))
	for i, c := range m {
		out[i] = &http.Cookie{Name: c.Name, Value: c.Value}
	}
	return out
}

// CookieHeader returns the Cookie header value for a request ("" if none).
func (j *CookieJar) CookieHeader(u *url.URL, ctx CookieContext) string {
	m := j.matching(u, ctx)
	var b strings.Builder
	for i, c := range m {
		if i > 0 {
			b.WriteString("; ")
		}
		if c.Name != "" {
			b.WriteString(c.Name)
			b.WriteByte('=')
		}
		b.WriteString(c.Value)
	}
	return b.String()
}

// DocumentCookie implements the document.cookie getter for a document at
// u whose top-level site is siteForCookies (HttpOnly cookies hidden).
func (j *CookieJar) DocumentCookie(u, siteForCookies *url.URL) string {
	return j.CookieHeader(u, CookieContext{SiteForCookies: siteForCookies, FromScript: true})
}

// SetDocumentCookie implements the document.cookie setter. It reports
// whether the cookie was stored (or deleted).
func (j *CookieJar) SetDocumentCookie(u, siteForCookies *url.URL, line string) bool {
	if len(line) > 2*DefaultMaxCookieSize {
		return false
	}
	c := parseSetCookie(line) // RFC 6265bis parsing, nameless cookies included
	if c == nil {
		return false
	}
	ok, p := j.setOneP(u, c, CookieContext{SiteForCookies: siteForCookies, FromScript: true})
	if p {
		j.changed()
	}
	return ok
}

// All returns a snapshot of all unexpired cookies.
func (j *CookieJar) All() []Cookie {
	now := j.clock()
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Cookie
	for _, b := range j.byDomain {
		for _, c := range b {
			if !c.Persistent || c.Expires.After(now) {
				out = append(out, *c)
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].seq < out[b].seq })
	return out
}

// Len returns the number of stored cookies (including not yet purged
// expired ones).
func (j *CookieJar) Len() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.count
}

// Clear removes all cookies.
func (j *CookieJar) Clear() {
	j.mu.Lock()
	j.byDomain = map[string]map[string]*Cookie{}
	j.count = 0
	j.mu.Unlock()
	j.changed()
}

// Import adds previously saved cookies (e.g. from a profile) without
// calling OnChange. Expired and malformed cookies are dropped, limits
// are enforced, and an existing cookie with the same name, domain and
// path is replaced. Imported cookies keep their Created/LastAccess times.
func (j *CookieJar) Import(cookies []Cookie) {
	now := j.clock()
	maxSize := j.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxCookieSize
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.byDomain == nil {
		j.byDomain = map[string]map[string]*Cookie{}
	}
	touched := map[string]bool{}
	for _, c := range cookies {
		domain := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(c.Domain), "."), ".")
		if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, "/ \t\r\n@;") ||
			len(c.Name)+len(c.Value) > maxSize || (c.Name == "" && c.Value == "") ||
			strings.ContainsAny(c.Name, ";=\r\n\x00") || strings.ContainsAny(c.Value, ";\r\n\x00") ||
			c.Path == "" || c.Path[0] != '/' || len(c.Path) > maxCookiePathLen ||
			(c.Persistent && !c.Expires.After(now)) {
			continue
		}
		if c.Persistent && c.Expires.After(now.Add(maxCookieAge)) {
			c.Expires = now.Add(maxCookieAge)
		}
		if !c.HostOnly && isPublicSuffix(domain) {
			continue
		}
		nc := c
		nc.Domain = domain
		if nc.Created.IsZero() || nc.Created.After(now) {
			nc.Created = now
		}
		if nc.LastAccess.IsZero() || nc.LastAccess.After(now) {
			nc.LastAccess = nc.Created
		}
		reg := registrableDomain(domain)
		bucket := j.byDomain[reg]
		if bucket == nil {
			bucket = map[string]*Cookie{}
			j.byDomain[reg] = bucket
		}
		id := cookieID(nc.Name, domain, nc.Path)
		if old := bucket[id]; old != nil {
			nc.seq = old.seq
		} else {
			j.seq++
			nc.seq = j.seq
			j.count++
		}
		bucket[id] = &nc
		touched[reg] = true
	}
	for reg := range touched {
		j.enforceLimits(reg, now)
	}
}

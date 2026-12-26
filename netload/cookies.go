package netload

import (
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Cookie limits. A registrable domain (eTLD+1, the PSL private section
// included) holding more than MaxPerDomain cookies is purged to 5/6 of it
// (Chromium: 180 -> 150) by priority, Secure-ness and recency; a jar
// holding more than MaxTotal is purged by 1/10 of it, first of cookies not
// used for cookieSafeAge, then from the registrable domains holding the
// most cookies, so one site cannot flush the others' cookies.
const (
	DefaultMaxCookiesPerDomain = 180
	DefaultMaxCookiesTotal     = 3000
	DefaultMaxCookieSize       = 4096 // name + value bytes
	maxCookiePathLen           = 1024
	maxCookieAge               = 400 * 24 * time.Hour
	cookieSafeAge              = 30 * 24 * time.Hour // Chromium kSafeFromGlobalPurgeDays
	laxAllowUnsafeMaxAge       = 2 * time.Minute     // Chromium kLaxAllowUnsafeMaxAge (Lax+POST)
)

// CookiePriority is the Priority attribute of a cookie (Chromium): the
// per-domain purge keeps quotas of medium and high priority cookies.
type CookiePriority int8

const (
	CookiePriorityMedium CookiePriority = 0 // the default
	CookiePriorityLow    CookiePriority = -1
	CookiePriorityHigh   CookiePriority = 1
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
	Priority    CookiePriority
	Expires     time.Time // zero for session cookies
	Created     time.Time
	LastAccess  time.Time
	// Partition is the cookie partition key (the top-level site the
	// cookie was set under, "https://example.com"; cookiepartition.go),
	// "" for unpartitioned cookies.
	Partition string
	laxPostAt time.Time // last set/update time for the 2-minute Lax+POST window
	seq       uint64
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
	// TopLevelSite is the top-level document's URL: its site is the
	// partition key of the operation (cookiepartition.go). Unlike
	// SiteForCookies it stays the real top-level site in nested
	// cross-site frames. nil: the request URL for top-level navigations,
	// else SiteForCookies.
	TopLevelSite *url.URL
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
	// policy decides third-party contexts (SetThirdPartyPolicy,
	// cookiepartition.go)
	policy atomic.Pointer[ThirdPartyCookiePolicy]
}

// SetThirdPartyBlocker installs fn, asked on every cookie operation in a
// third-party context (the request's or document's site for cookies is
// cross-site with the cookie URL; top-level navigations stay
// first-party): true blocks every cookie there, false allows
// unpartitioned ones (SetThirdPartyPolicy with ThirdPartyCookiesBlock or
// ThirdPartyCookiesAllow). nil removes the policy. Goroutine-safe; fn
// must be cheap and goroutine-safe.
func (j *CookieJar) SetThirdPartyBlocker(fn func() bool) {
	if fn == nil {
		j.SetThirdPartyPolicy(nil)
		return
	}
	j.SetThirdPartyPolicy(func(top, site string) ThirdPartyCookieMode {
		if fn() {
			return ThirdPartyCookiesBlock
		}
		return ThirdPartyCookiesAllow
	})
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

func isIPHost(h string) bool {
	if strings.IndexByte(h, ':') >= 0 {
		return net.ParseIP(h) != nil
	}
	// only digits and dots can parse as IPv4: other hosts skip net.ParseIP,
	// whose error allocates
	for i := 0; i < len(h); i++ {
		if c := h[i]; (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return net.ParseIP(h) != nil
}

// validCookieField reports whether s contains no C0 control characters
// (other than HTAB), DEL, or any byte in forbid.
func validCookieField(s, forbid string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t') || c == 0x7f || strings.IndexByte(forbid, c) >= 0 {
			return false
		}
	}
	return true
}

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
	if !validCookieField(c.Name, ";=") || !validCookieField(c.Value, ";") {
		return false, false
	}
	// A nameless cookie may not pose as a prefixed one (RFC 6265bis 5.7
	// step 20): "Cookie: __Host-x=evil" would be indistinguishable.
	if c.Name == "" {
		if lv := strings.ToLower(c.Value); strings.HasPrefix(lv, "__secure-") || strings.HasPrefix(lv, "__host-") || strings.HasPrefix(lv, "__http-") {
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
			// The Domain must name the host's own registrable domain or a
			// subdomain of it (Chromium, Firefox): a tenant of a private
			// public suffix (evil.s3.amazonaws.com, registrable domain
			// itself) may not set cookies for amazonaws.com.
			if registrableDomain(d) != registrableDomain(host) {
				return false, false
			}
			domain, hostOnly = d, d == host && isIPHost(host)
		}
	}
	path := c.Path
	if path == "" || path[0] != '/' {
		path = defaultCookiePath(u.EscapedPath())
	}
	if len(path) > maxCookiePathLen || !validCookieField(path, ";") {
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
	// __Http- and __Host-Http- cookies come from a Set-Cookie header only
	// and are HttpOnly and Secure (RFC 6265bis, Chromium): a server can
	// trust that no script planted them.
	if (strings.HasPrefix(lname, "__http-") || strings.HasPrefix(lname, "__host-http-")) && (ctx.FromScript || !c.HttpOnly || !c.Secure || !secureURL) {
		return false, false
	}
	if c.SameSite == http.SameSiteNoneMode && !c.Secure {
		return false, false
	}
	sameSiteCtx := SameSite(u, ctx.SiteForCookies)
	if c.SameSite != http.SameSiteNoneMode && !sameSiteCtx && !(ctx.TopLevelNav && !ctx.FromScript) {
		return false, false
	}
	// partitioning (cookiepartition.go): a Partitioned cookie (Secure
	// only, as in Chromium) goes to the top-level site's partition; so
	// does every cookie of a third-party context that only has one
	sc := j.scope(u, ctx, sameSiteCtx)
	if sc.none() || (c.Partitioned && !c.Secure) {
		return false, false
	}
	partition := ""
	if c.Partitioned || !sc.unpart {
		if sc.part == "" {
			return false, false
		}
		partition = sc.part
	}
	now := j.clock()
	var expires time.Time
	persistent := false
	switch {
	case c.MaxAge < 0:
		expires, persistent = time.Unix(0, 0), true
	case c.MaxAge > 0:
		const maxAgeSec = int(maxCookieAge / time.Second)
		age := maxCookieAge
		if c.MaxAge < maxAgeSec {
			age = time.Duration(c.MaxAge) * time.Second
		}
		expires, persistent = now.Add(age), true
	case !c.Expires.IsZero():
		expires, persistent = c.Expires, true
		if expires.After(now.Add(maxCookieAge)) {
			expires = now.Add(maxCookieAge)
		}
	}

	reg := bucketKey(registrableDomain(domain), partition)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.byDomain == nil {
		j.byDomain = map[string]map[string]*Cookie{}
	}
	bucket := j.byDomain[reg]
	// Leave Secure Cookies Alone: insecure origins may not shadow Secure
	// cookies on overlapping paths (RFC 6265bis §5.7).
	if !c.Secure && !secureURL {
		for _, old := range bucket {
			if old.Persistent && !old.Expires.After(now) {
				continue
			}
			if old.Secure && old.Name == c.Name &&
				(domainMatch(domain, old.Domain) || domainMatch(old.Domain, domain)) &&
				(pathMatch(path, old.Path) || pathMatch(old.Path, path)) {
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
		Priority: httpCookiePriority(c), Expires: expires, Created: now, LastAccess: now,
		Partition: partition, laxPostAt: now}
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

// enforceLimits applies the per-domain cap to reg and the jar-wide cap
// (Chromium's CookieMonster garbage collection).
func (j *CookieJar) enforceLimits(reg string, now time.Time) {
	maxPer, maxTotal := j.MaxPerDomain, j.MaxTotal
	if maxPer <= 0 {
		maxPer = DefaultMaxCookiesPerDomain
	}
	if maxTotal <= 0 {
		maxTotal = DefaultMaxCookiesTotal
	}
	if len(j.byDomain[reg]) > maxPer {
		j.purgeExpired(now)
		if b := j.byDomain[reg]; len(b) > maxPer {
			j.purgeDomain(b, maxPer)
		}
	}
	if b := j.byDomain[reg]; b != nil && bucketPartitioned(reg) {
		j.enforcePartitionBytes(b)
	}
	if j.count > maxTotal {
		j.purgeExpired(now)
		if j.count > maxTotal {
			j.purgeGlobal(maxTotal, now)
		}
	}
}

// cookiePurgeRound is one round of the per-domain purge: cookies of a
// priority, Secure ones spared or not.
type cookiePurgeRound struct {
	prio          CookiePriority
	protectSecure bool
}

// cookiePurgeRounds is Chromium's per-domain purge order. Non-Secure
// cookies go before Secure ones of the same priority (RFC 6265bis 5.7):
// otherwise an insecure origin of the domain (or a network attacker
// speaking plain http for it) could flood the bucket to push out the
// site's Secure cookies and then plant its own cookie of that name.
var cookiePurgeRounds = [...]cookiePurgeRound{
	{CookiePriorityLow, true},
	{CookiePriorityLow, false},
	{CookiePriorityMedium, true},
	{CookiePriorityHigh, true},
	{CookiePriorityMedium, false},
	{CookiePriorityHigh, false},
}

// cookieQuota is the number of the most recently used cookies of a
// priority the per-domain purge keeps (Chromium: 30 low, 50 medium, 70
// high of 180), scaled to maxPer.
func cookieQuota(p CookiePriority, maxPer int) int {
	switch p {
	case CookiePriorityLow:
		return maxPer * 30 / 180
	case CookiePriorityHigh:
		return maxPer * 70 / 180
	}
	return maxPer * 50 / 180
}

// lruCookies returns the cookies of bucket, least recently used first.
func lruCookies(bucket map[string]*Cookie) []*Cookie {
	out := make([]*Cookie, 0, len(bucket))
	for _, c := range bucket {
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].LastAccess.Equal(out[b].LastAccess) {
			return out[a].LastAccess.Before(out[b].LastAccess)
		}
		return out[a].seq < out[b].seq
	})
	return out
}

func (j *CookieJar) removeCookie(bucket map[string]*Cookie, c *Cookie) {
	id := cookieID(c.Name, c.Domain, c.Path)
	if bucket[id] == c {
		delete(bucket, id)
		j.count--
	}
}

// purgeDomain purges a registrable domain's bucket that holds more than
// maxPer cookies down to 5/6 of maxPer, in Chromium's order
// (PurgeLeastRecentMatches per cookiePurgeRounds, with quotas).
func (j *CookieJar) purgeDomain(bucket map[string]*Cookie, maxPer int) {
	keep := maxPer - maxPer/6
	goal := len(bucket) - keep
	lru := lruCookies(bucket)
	gone := make([]bool, len(lru))
	for _, r := range cookiePurgeRounds {
		if goal <= 0 {
			return
		}
		quota := cookieQuota(r.prio, maxPer)
		n, secure := 0, 0
		for i, c := range lru {
			if !gone[i] && c.Priority == r.prio {
				n++
				if c.Secure {
					secure++
				}
			}
		}
		if n <= quota {
			continue // the quota of this priority is kept
		}
		deletable := n - quota
		if r.protectSecure {
			deletable = n - max(secure, quota)
		}
		for i, c := range lru {
			if goal <= 0 || deletable <= 0 {
				break
			}
			if gone[i] || c.Priority != r.prio || (r.protectSecure && c.Secure) {
				continue
			}
			gone[i] = true
			j.removeCookie(bucket, c)
			goal--
			deletable--
		}
	}
	// the quotas add up to the target, so this is only a backstop
	for i, c := range lru {
		if goal <= 0 {
			break
		}
		if !gone[i] {
			gone[i] = true
			j.removeCookie(bucket, c)
			goal--
		}
	}
}

// purgeRank orders a domain's cookies for the jar-wide purge fallback:
// the round of cookiePurgeRounds that would remove the cookie.
func purgeRank(c *Cookie) int {
	for i, r := range cookiePurgeRounds {
		if c.Priority == r.prio && (!r.protectSecure || !c.Secure) {
			return i
		}
	}
	return len(cookiePurgeRounds)
}

// purgeGlobal purges a jar that holds more than maxTotal cookies by a
// tenth of maxTotal. As in Chromium, cookies not used for cookieSafeAge go
// first, non-Secure before Secure, least recently used first. Chromium
// stops there (the jar may grow past its cap); a hard cap needs more, and
// plain LRU would let one page flush every other site's cookies (one
// navigation through a redirect chain of 17 registrable domains setting
// 180 cookies each), so the rest comes from the registrable domain that
// holds the most cookies, in the per-domain purge order.
func (j *CookieJar) purgeGlobal(maxTotal int, now time.Time) {
	goal := j.count - (maxTotal - maxTotal/10)
	safe := now.Add(-cookieSafeAge)
	type old struct {
		c *Cookie
		b map[string]*Cookie
	}
	var stale []old
	for _, b := range j.byDomain {
		for _, c := range b {
			if c.LastAccess.Before(safe) {
				stale = append(stale, old{c, b})
			}
		}
	}
	sort.Slice(stale, func(a, b int) bool {
		x, y := stale[a].c, stale[b].c
		if x.Secure != y.Secure {
			return !x.Secure
		}
		if !x.LastAccess.Equal(y.LastAccess) {
			return x.LastAccess.Before(y.LastAccess)
		}
		return x.seq < y.seq
	})
	for _, o := range stale {
		if goal <= 0 {
			break
		}
		j.removeCookie(o.b, o.c)
		goal--
	}
	for goal > 0 {
		var big map[string]*Cookie
		for _, b := range j.byDomain {
			if len(b) > len(big) {
				big = b
			}
		}
		if len(big) == 0 {
			break
		}
		var victim *Cookie
		vr := 0
		for _, c := range big {
			r := purgeRank(c)
			if victim == nil || r < vr || (r == vr && (c.LastAccess.Before(victim.LastAccess) ||
				(c.LastAccess.Equal(victim.LastAccess) && c.seq < victim.seq))) {
				victim, vr = c, r
			}
		}
		j.removeCookie(big, victim)
		goal--
	}
	for reg, b := range j.byDomain {
		if len(b) == 0 {
			delete(j.byDomain, reg)
		}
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

// laxAllowUnsafe reports whether a cookie with no explicit SameSite
// attribute qualifies for Chromium's 2-minute Lax+POST intervention on
// cross-site top-level unsafe navigations (e.g. SAML/OAuth/3DS POST
// callbacks).
func (c *Cookie) laxAllowUnsafe(ctx CookieContext, now time.Time) bool {
	if (c.SameSite != 0 && c.SameSite != http.SameSiteDefaultMode) || !ctx.TopLevelNav || ctx.FromScript {
		return false
	}
	base := c.laxPostAt
	if base.IsZero() {
		base = c.Created
	}
	if base.IsZero() {
		return false
	}
	age := now.Sub(base)
	return age >= 0 && age <= laxAllowUnsafeMaxAge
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
	sc := j.scope(u, ctx, sameSite)
	if sc.none() {
		return nil
	}
	now := j.clock()
	path := u.EscapedPath()
	reg := registrableDomain(host)
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []*Cookie
	var buckets [2]map[string]*Cookie
	if sc.unpart {
		buckets[0] = j.byDomain[reg]
	}
	if sc.part != "" {
		buckets[1] = j.byDomain[bucketKey(reg, sc.part)]
	}
	for _, bucket := range buckets {
		out = j.matchBucket(out, bucket, host, path, secureURL, sameSite, ctx, now)
	}
	sort.Slice(out, func(a, b int) bool {
		if len(out[a].Path) != len(out[b].Path) {
			return len(out[a].Path) > len(out[b].Path)
		}
		return out[a].seq < out[b].seq
	})
	return out
}

// matchBucket appends the cookies of bucket to send to host/path
// (j.mu held); expired cookies are dropped on the way.
func (j *CookieJar) matchBucket(out []*Cookie, bucket map[string]*Cookie, host, path string, secureURL, sameSite bool, ctx CookieContext, now time.Time) []*Cookie {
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
				if !ctx.TopLevelNav || (!safeMethod(ctx.Method) && !c.laxAllowUnsafe(ctx, now)) {
					continue
				}
			}
		}
		c.LastAccess = now
		out = append(out, c)
	}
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

// DocumentCookieIn is DocumentCookie with the top-level document's URL,
// whose site is the cookie partition key (cookiepartition.go); nil
// means siteForCookies.
func (j *CookieJar) DocumentCookieIn(u, siteForCookies, topLevel *url.URL) string {
	return j.CookieHeader(u, CookieContext{SiteForCookies: siteForCookies, FromScript: true, TopLevelSite: topLevel})
}

// SetDocumentCookie implements the document.cookie setter. It reports
// whether the cookie was stored (or deleted).
func (j *CookieJar) SetDocumentCookie(u, siteForCookies *url.URL, line string) bool {
	return j.SetDocumentCookieIn(u, siteForCookies, nil, line)
}

// SetDocumentCookieIn is SetDocumentCookie with the top-level document's
// URL (DocumentCookieIn).
func (j *CookieJar) SetDocumentCookieIn(u, siteForCookies, topLevel *url.URL, line string) bool {
	if len(line) > 2*DefaultMaxCookieSize {
		return false
	}
	c := parseSetCookie(line) // RFC 6265bis parsing, nameless cookies included
	if c == nil {
		return false
	}
	ok, p := j.setOneP(u, c, CookieContext{SiteForCookies: siteForCookies, FromScript: true, TopLevelSite: topLevel})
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
		// a trailing dot is kept: "example.com." is another host than
		// "example.com" (canonicalHost)
		domain := strings.TrimPrefix(strings.ToLower(c.Domain), ".")
		if domain == "" || domain == "." || strings.HasSuffix(domain, "..") || len(domain) > 254 ||
			strings.ContainsAny(domain, "/ \t\r\n@;") ||
			len(c.Name)+len(c.Value) > maxSize || (c.Name == "" && c.Value == "") ||
			!validCookieField(c.Name, ";=") || !validCookieField(c.Value, ";") ||
			c.Path == "" || c.Path[0] != '/' || len(c.Path) > maxCookiePathLen || !validCookieField(c.Path, ";") ||
			(c.SameSite == http.SameSiteNoneMode && !c.Secure) ||
			(c.Persistent && !c.Expires.After(now)) {
			continue
		}
		if c.Persistent && c.Expires.After(now.Add(maxCookieAge)) {
			c.Expires = now.Add(maxCookieAge)
		}
		if !c.HostOnly && isPublicSuffix(domain) {
			continue
		}
		if !importPrefixOK(&c) {
			continue
		}
		if c.Priority < CookiePriorityLow || c.Priority > CookiePriorityHigh {
			c.Priority = CookiePriorityMedium
		}
		if c.Partition != "" && (!validPartitionKey(c.Partition) || !c.Secure) {
			continue
		}
		nc := c
		nc.Domain = domain
		if nc.Created.IsZero() || nc.Created.After(now) {
			nc.Created = now
		}
		nc.laxPostAt = nc.Created
		if nc.LastAccess.IsZero() || nc.LastAccess.After(now) {
			nc.LastAccess = nc.Created
		}
		reg := bucketKey(registrableDomain(domain), nc.Partition)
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

// importPrefixOK checks a saved cookie against the cookie name prefix
// rules setOneP enforces (a nameless one may not pose as prefixed).
func importPrefixOK(c *Cookie) bool {
	n := strings.ToLower(c.Name)
	if c.Name == "" {
		n = strings.ToLower(c.Value)
		return !strings.HasPrefix(n, "__secure-") && !strings.HasPrefix(n, "__host-") && !strings.HasPrefix(n, "__http-")
	}
	switch {
	case strings.HasPrefix(n, "__host-") && (!c.Secure || !c.HostOnly || c.Path != "/"):
		return false
	case strings.HasPrefix(n, "__secure-") && !c.Secure:
		return false
	case (strings.HasPrefix(n, "__http-") || strings.HasPrefix(n, "__host-http-")) && (!c.Secure || !c.HttpOnly):
		return false
	}
	return true
}

// httpCookiePriority returns the Priority attribute parseSetCookie kept in
// c.Unparsed ("Priority=low" / "Priority=high").
func httpCookiePriority(c *http.Cookie) CookiePriority {
	p := CookiePriorityMedium
	for _, a := range c.Unparsed {
		switch a {
		case "Priority=low":
			p = CookiePriorityLow
		case "Priority=high":
			p = CookiePriorityHigh
		case "Priority=medium":
			p = CookiePriorityMedium
		}
	}
	return p
}

package netload

import (
	"net/url"
	"sort"
	"strings"
)

// Cookie partitioning (Firefox's Total Cookie Protection, Chromium's
// CHIPS).
//
// Every cookie operation happens in a context: first-party (the request
// or document is same-site with the top-level site, or is a top-level
// navigation) or third-party. A cookie lives either in the unpartitioned
// jar or in a partition keyed by a top-level site (Cookie.Partition, the
// schemeful site "https://example.com").
//
//   - First-party contexts see the unpartitioned cookies and the
//     partitioned cookies of their own top-level site (a site's own
//     "Partitioned" cookies, CHIPS).
//   - A cookie set with the Partitioned attribute (Secure required, as in
//     Chromium) always goes to the partition of the current top-level
//     site, whatever the mode.
//   - Third-party contexts depend on the ThirdPartyCookieMode the jar's
//     policy returns for (top-level site, cookie site):
//     ThirdPartyCookiesAllow: unpartitioned cookies (SameSite=None
//     ones) plus the partition of the top-level site (Chromium's
//     default with third-party cookies allowed);
//     ThirdPartyCookiesPartition: only the partition of the top-level
//     site, and every cookie set there goes to it (Total Cookie
//     Protection), so an embedded tracker gets a separate, empty jar on
//     every site that embeds it; a cookie of the top-level site itself
//     in a cross-site frame (A embeds B embeds A) uses the unpartitioned
//     jar, as in Firefox;
//     ThirdPartyCookiesBlock: no cookies at all.
//   - An opaque top-level site (file:, data:, sandboxed) has no
//     partition: third-party contexts under it get no partitioned
//     cookies.
//
// SameSite is applied as before on top of this: a third-party context
// only ever sends or stores SameSite=None cookies.

// ThirdPartyCookieMode is how cookies behave in a third-party context.
type ThirdPartyCookieMode int8

const (
	// ThirdPartyCookiesAllow: unpartitioned cookies are available in
	// third-party contexts (plus CHIPS partitioned cookies).
	ThirdPartyCookiesAllow ThirdPartyCookieMode = iota
	// ThirdPartyCookiesPartition: third-party contexts get a jar keyed by
	// the top-level site.
	ThirdPartyCookiesPartition
	// ThirdPartyCookiesBlock: third-party contexts get no cookies.
	ThirdPartyCookiesBlock
)

// ThirdPartyCookiePolicy returns the mode for a cookie of site embedded
// under the top-level site top. Both are schemeful sites
// ("https://example.com", IPv6 in brackets, no trailing dot) so that a
// decision made for https is not applied to http; top is "" when the
// top-level site is opaque. It is called (outside the jar's
// lock) for every cookie operation in a third-party context, so it must
// be cheap and goroutine-safe; it may consult per-site exceptions and
// Storage Access API grants.
type ThirdPartyCookiePolicy func(top, site string) ThirdPartyCookieMode

// SetThirdPartyPolicy installs fn (nil: ThirdPartyCookiesAllow for every
// context, the default of a bare jar). Goroutine-safe.
func (j *CookieJar) SetThirdPartyPolicy(fn ThirdPartyCookiePolicy) {
	if fn == nil {
		j.policy.Store(nil)
		return
	}
	j.policy.Store(&fn)
}

// ThirdPartyMode returns the mode the jar's policy gives a cookie of u's
// site embedded under the top-level page top (the Storage Access API's
// hasStorageAccess asks it). A same-site u is always allowed.
func (j *CookieJar) ThirdPartyMode(u, top *url.URL) ThirdPartyCookieMode {
	key := CookiePartitionKey(top)
	if key != "" && key == CookiePartitionKey(u) {
		return ThirdPartyCookiesAllow
	}
	return j.thirdPartyMode(key, u)
}

func (j *CookieJar) thirdPartyMode(key string, u *url.URL) ThirdPartyCookieMode {
	fn := j.policy.Load()
	if fn == nil {
		return ThirdPartyCookiesAllow
	}
	return (*fn)(key, policySchemefulSite(u))
}

// policySchemefulSite is u's schemeful site as policies see it.
func policySchemefulSite(u *url.URL) string {
	scheme := "https://"
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		scheme = "http://"
	}
	return scheme + policySite(canonicalHost(u))
}

// policySite is a host's registrable domain as policies see it: no
// trailing dot, IPv6 in brackets.
func policySite(host string) string {
	d := strings.TrimSuffix(registrableDomain(host), ".")
	if strings.IndexByte(d, ':') >= 0 {
		return "[" + d + "]"
	}
	return d
}

// CookiePartitionKey returns the cookie partition key of a top-level
// document URL: its schemeful site ("https://example.com",
// "http://[::1]"), "" for opaque sites (anything but http(s) and ws(s);
// blob: URLs have their creator's site).
func CookiePartitionKey(top *url.URL) string {
	if top == nil {
		return ""
	}
	top = siteURL(top)
	var scheme string
	switch strings.ToLower(top.Scheme) {
	case "http", "ws":
		scheme = "http://"
	case "https", "wss":
		scheme = "https://"
	default:
		return ""
	}
	h := canonicalHost(top)
	if h == "" {
		return ""
	}
	return scheme + policySite(h)
}

// PartitionKeySite returns the site of a partition key without its
// scheme ("https://example.com" -> "example.com"), "" for "".
func PartitionKeySite(key string) string {
	if i := strings.Index(key, "://"); i >= 0 {
		return key[i+3:]
	}
	return ""
}

// validPartitionKey reports whether k looks like a CookiePartitionKey
// (for cookies read back from a profile).
func validPartitionKey(k string) bool {
	s := PartitionKeySite(k)
	if s == "" || len(k) > 300 || !(strings.HasPrefix(k, "https://") || strings.HasPrefix(k, "http://")) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == ':' || c == '[' || c == ']') {
			return false
		}
	}
	return true
}

// cookieScope is what a cookie operation may touch: the unpartitioned
// jar (unpart) and/or the partition key (part, never "").
type cookieScope struct {
	unpart bool
	part   string
	// firstParty: the context is first-party (same-site or a top-level
	// navigation)
	firstParty bool
}

func (s cookieScope) none() bool { return !s.unpart && s.part == "" }

// scope computes the cookie scope of an operation on u in ctx. sameSite
// is SameSite(u, ctx.SiteForCookies).
func (j *CookieJar) scope(u *url.URL, ctx CookieContext, sameSite bool) cookieScope {
	nav := ctx.TopLevelNav && !ctx.FromScript
	top := ctx.TopLevelSite
	if top == nil {
		if nav {
			top = u
		} else {
			top = ctx.SiteForCookies
		}
	}
	key := CookiePartitionKey(top)
	if sameSite || nav {
		if key == "" && ctx.TopLevelSite == nil {
			// a same-site context without a known top-level site (the
			// http.CookieJar methods): the top-level site is u's
			key = CookiePartitionKey(u)
		}
		return cookieScope{unpart: true, part: key, firstParty: true}
	}
	switch j.thirdPartyMode(key, u) {
	case ThirdPartyCookiesAllow:
		return cookieScope{unpart: true, part: key}
	case ThirdPartyCookiesPartition:
		if key == "" {
			return cookieScope{}
		}
		// the top-level site's own cookies in a cross-site frame:
		// its unpartitioned jar (Firefox), SameSite still applies
		return cookieScope{unpart: key == CookiePartitionKey(u), part: key}
	}
	return cookieScope{}
}

// bucketKey is the byDomain key of a registrable domain's cookies in a
// partition ("" = unpartitioned). A space never occurs in a domain.
func bucketKey(reg, partition string) string {
	if partition == "" {
		return reg
	}
	return reg + " " + partition
}

// bucketPartitioned reports whether a byDomain key is a partition's.
func bucketPartitioned(bk string) bool { return strings.IndexByte(bk, ' ') >= 0 }

// Partitioned cookie limits (Chromium: 180 cookies and 10 KiB of names
// and values per partition and registrable domain).
const maxPartitionedBucketBytes = 10 << 10

func cookieBytes(c *Cookie) int { return len(c.Name) + len(c.Value) }

// enforcePartitionBytes purges a partitioned bucket's least recently
// used cookies while its names and values exceed
// maxPartitionedBucketBytes.
func (j *CookieJar) enforcePartitionBytes(bucket map[string]*Cookie) {
	total := 0
	for _, c := range bucket {
		total += cookieBytes(c)
	}
	if total <= maxPartitionedBucketBytes {
		return
	}
	for _, c := range lruCookies(bucket) {
		if total <= maxPartitionedBucketBytes {
			break
		}
		total -= cookieBytes(c)
		j.removeCookie(bucket, c)
	}
}

// CookieSiteUsage is the cookie use of one site (SiteUsage).
type CookieSiteUsage struct {
	Site        string // registrable domain of the cookies, no trailing dot
	Count       int    // unexpired cookies, partitioned ones included
	Partitioned int    // of Count: cookies kept in a top-level site's partition
	Bytes       int    // names, values, domains and paths
}

// SiteUsage returns the cookie use per site, sorted by site.
func (j *CookieJar) SiteUsage() []CookieSiteUsage {
	now := j.clock()
	m := map[string]*CookieSiteUsage{}
	j.mu.Lock()
	for bk, b := range j.byDomain {
		reg, _, _ := strings.Cut(bk, " ")
		site := strings.TrimSuffix(reg, ".")
		for _, c := range b {
			if c.Persistent && !c.Expires.After(now) {
				continue
			}
			u := m[site]
			if u == nil {
				u = &CookieSiteUsage{Site: site}
				m[site] = u
			}
			u.Count++
			u.Bytes += len(c.Name) + len(c.Value) + len(c.Domain) + len(c.Path)
			if c.Partition != "" {
				u.Partitioned++
			}
		}
	}
	j.mu.Unlock()
	out := make([]CookieSiteUsage, 0, len(m))
	for _, u := range m {
		out = append(out, *u)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Site < out[b].Site })
	return out
}

// RemoveSite removes the cookies of site (a registrable domain or host;
// every subdomain, partition and scheme) and every cookie kept in a
// partition of site as the top-level site. It returns the number of
// cookies removed and calls OnChange if a persistent one went.
func (j *CookieJar) RemoveSite(site string) int {
	site = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(site)), ".")
	site = strings.TrimSuffix(strings.TrimPrefix(site, "["), "]")
	if site == "" {
		return 0
	}
	reg := strings.TrimSuffix(registrableDomain(site), ".")
	n, persist := 0, false
	j.mu.Lock()
	for bk, b := range j.byDomain {
		creg, part, _ := strings.Cut(bk, " ")
		creg = strings.TrimSuffix(creg, ".")
		psite := strings.TrimSuffix(strings.TrimPrefix(PartitionKeySite(part), "["), "]")
		if creg != reg && psite != reg {
			continue
		}
		for _, c := range b {
			n++
			persist = persist || c.Persistent
		}
		j.count -= len(b)
		delete(j.byDomain, bk)
	}
	j.mu.Unlock()
	if persist {
		j.changed()
	}
	return n
}

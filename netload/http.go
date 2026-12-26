package netload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"time"

	"browser/internal/whatwgurl"
)

// acceptFor returns the Accept header for a destination.
func acceptFor(d Destination) string {
	switch d {
	case DestDocument, DestIframe:
		return "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	case DestStyle:
		return "text/css,*/*;q=0.1"
	case DestImage:
		return "image/avif,image/webp,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
	case DestFont:
		return "font/woff2;q=1.0,font/woff;q=0.9,font/ttf;q=0.8,font/otf;q=0.8,*/*;q=0.5"
	}
	return "*/*"
}

// IsForbiddenRequestHeader reports whether scripts may not set a request
// header (Fetch "forbidden request-header"); webapi should filter
// script-supplied headers with it.
func IsForbiddenRequestHeader(name string) bool {
	n := strings.ToLower(name)
	if strings.HasPrefix(n, "proxy-") || strings.HasPrefix(n, "sec-") {
		return true
	}
	switch n {
	case "accept-charset", "accept-encoding", "access-control-request-headers",
		"access-control-request-method", "connection", "content-length", "cookie", "cookie2",
		"date", "dnt", "expect", "host", "keep-alive", "origin", "referer", "set-cookie", "te",
		"trailer", "transfer-encoding", "upgrade", "via":
		return true
	}
	return false
}

// loaderControlledHeader: headers the loader always sets itself.
func loaderControlledHeader(name string) bool {
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "connection", "accept-encoding",
		"cookie", "cookie2", "te", "trailer", "upgrade", "keep-alive", "referer":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "proxy-")
}

func isRedirectStatus(s int) bool {
	return s == 301 || s == 302 || s == 303 || s == 307 || s == 308
}

// hop is the result of one HTTP exchange (possibly from cache).
type hop struct {
	status     int
	statusText string
	header     http.Header
	body       []byte
	fromCache  bool
	proto      string
	space      AddressSpace // of the server address connected to (see Response)
	stream     *Stream      // the rest of the body (FetchStream)
}

// nullSite is a "site for cookies" that is cross-site with every URL
// (an opaque origin).
var nullSite = &url.URL{Scheme: "data"}

// siteURL returns the URL whose site u belongs to: the inner http(s) URL
// for blob: URLs, which have their creator's origin, and nullSite for
// other blob: URLs (opaque origin).
func siteURL(u *url.URL) *url.URL {
	if u != nil && strings.EqualFold(u.Scheme, "blob") {
		if inner := whatwgurl.BlobInner(u); inner != nil {
			return inner.NetURL()
		}
		return nullSite
	}
	return u
}

// initiatorInTopLevelSite reports whether the initiating document of a
// subresource/frame request belongs to the site of the top-level
// document. about: documents (about:blank, about:srcdoc) inherit their
// origin from their creator, so the engine-supplied TopLevel is trusted
// for them.
func initiatorInTopLevelSite(req *Request) bool {
	if req.CrossSiteAncestor {
		return false // the engine knows better than the URL (isolation.go)
	}
	ini := siteURL(req.Initiator)
	if ini == nil || req.TopLevel == nil || strings.EqualFold(ini.Scheme, "about") {
		return true
	}
	return SameSite(ini, siteURL(req.TopLevel))
}

func (l *Loader) cookieContext(req *Request, target *url.URL, method string) CookieContext {
	// SameSite is decided against the initiating document's site. For
	// subresources and frames the "site for cookies" is the top-level
	// site, but only when the initiating document itself belongs to that
	// site: a cross-site frame embedded in a page (or a document with an
	// opaque origin) is a cross-site context for every request it makes,
	// including requests back to the top-level site (RFC 6265bis
	// section 5.2.1).
	site := siteURL(req.Initiator)
	var top *url.URL // the partition key's site (cookiepartition.go)
	if req.Dest != DestDocument {
		topURL := req.TopLevel
		if topURL == nil {
			topURL = req.Initiator
		}
		if topURL != nil {
			site = siteURL(topURL)
			top = site
			if !initiatorInTopLevelSite(req) || req.crossSiteChain {
				site = nullSite
			}
		} else if req.CrossSiteAncestor || req.crossSiteChain {
			site = nullSite
		}
	}
	return CookieContext{SiteForCookies: site, TopLevelNav: req.Dest == DestDocument, Method: method, TopLevelSite: top}
}

// partitionSite serializes the schemeful site of u for cache partitioning.
func partitionSite(u *url.URL) string {
	u = siteURL(u)
	switch s := strings.ToLower(u.Scheme); s {
	case "http", "ws":
		return "http://" + registrableDomain(canonicalHost(u))
	case "https", "wss":
		return "https://" + registrableDomain(canonicalHost(u))
	default:
		return s + ":" // file:, data:, about: ...: opaque
	}
}

// cachePartition returns the HTTP cache partition of a request to target:
// the top-level site plus the site of the document the response is for.
// Without it, a response fetched with the user's cookies in a first-party
// context would be served from the cache to cross-site contexts whose own
// request would not have carried those cookies (SameSite), and cache hits
// would reveal the user's history across sites.
func cachePartition(req *Request, target *url.URL) string {
	self := partitionSite(target)
	if req.Dest == DestDocument {
		return self + " " + self
	}
	top := req.TopLevel
	if top == nil {
		top = req.Initiator
	}
	if top == nil {
		return self + " " + self // browser-initiated load
	}
	frame := req.Initiator
	if frame == nil || strings.EqualFold(frame.Scheme, "about") {
		frame = top
	}
	frameSite := partitionSite(frame)
	if req.Dest == DestIframe {
		frameSite = self // the response becomes a document of the target's site
	}
	topSite := partitionSite(top)
	if (!initiatorInTopLevelSite(req) || req.crossSiteChain) && frameSite == topSite {
		frameSite = crossSiteFrame + frameSite // A>B>A or cross-site redirect chain: not the top-level site's own partition (isolation.go)
	}
	return topSite + " " + frameSite
}

// netPartition returns the network partition key of a request to
// target, which keys the DNS and TLS session caches (netstate.go) and
// preconnected connections: the top-level site, plus a marker when the
// request comes from (or is) a frame of another site, like Chromium's
// NetworkAnonymizationKey (top frame site, is-cross-site). "" for an
// opaque top-level site (file:, data:, about: ...): no shared state.
func netPartition(req *Request, target *url.URL) string {
	cp := cachePartition(req, target)
	top, frame, _ := strings.Cut(cp, " ")
	if !strings.Contains(top, "://") {
		return ""
	}
	if frame != top {
		return top + " cross-site"
	}
	return top
}

func (l *Loader) credentialsAllowed(req *Request, target *url.URL) bool {
	switch req.Credentials {
	case CredentialsOmit:
		return false
	case CredentialsSameOrigin:
		return !req.crossOriginChain && (req.Initiator == nil || SameOrigin(req.Initiator, target))
	}
	return true
}

// redirectChainCrossOrigin reports whether any earlier hop of the fetch was
// cross-origin to the request's initiator (Fetch: a redirect-tainted
// CredentialsSameOrigin request stays uncredentialed even if a later hop
// returns to the initiator's origin).
func redirectChainCrossOrigin(req *Request, earlier []*url.URL) bool {
	if req.Initiator == nil || len(earlier) == 0 {
		return false
	}
	for _, u := range earlier {
		if u != nil && !SameOrigin(req.Initiator, u) {
			return true
		}
	}
	return false
}

func (l *Loader) fetchHTTP(ctx context.Context, req *Request, limit int64) (*Response, error) {
	if req.URL.User != nil {
		if !req.Dest.isNavigation() {
			return nil, ErrCredentialsInURL
		}
	}
	cur := StripFragment(req.URL)
	cur.User = nil
	fragment, rawFragment := req.URL.Fragment, req.URL.RawFragment
	method, body := req.Method, req.Body
	header := canonicalHeader(req.Header) // httpauth_fetch.go: "authorization" is Authorization
	referrer := req.Referrer
	if referrer == nil {
		referrer = req.Initiator
	}
	if req.NoReferrer {
		referrer = nil
	}
	var urlList []*url.URL
	var upgraded []*url.URL // the http URLs HTTPS-Only upgraded (httpsonly.go)
	start := 0
	if r := req.auth.takeResume(); r != nil { // httpauth_fetch.go: go on at the challenged hop
		cur, method, body, header, referrer = r.url, r.method, r.body, r.header, r.referrer
		urlList, start, fragment, rawFragment = r.urlList, r.redirects, r.fragment, r.rawFragment
		req.ReferrerPolicy, req.crossSiteChain = r.policy, r.crossSite
	}
	chRetried := false  // the Critical-CH retry was made
	chRetryHop := false // this hop is that retry
	for redirects := start; ; redirects++ {
		// Mixed Content block and bad-port checks run before content
		// blocking so a request that would fail unblocked never gets a
		// 200 local stand-in ($redirect).
		if !l.AllowMixedContent && MixedContentPolicy(req, cur) == MixedContentBlock {
			return nil, fmt.Errorf("%w: %s", ErrMixedContent, cur.Redacted())
		}
		if err := checkPort(cur); err != nil {
			return nil, err
		}
		// content blocking (blocker.go): every hop, before anything is
		// looked up or dialled; a blocked hop may get a local stand-in,
		// tracking parameters may be removed
		next, local, err := l.decide(ctx, req, cur)
		if err != nil {
			return nil, err
		}
		if local != nil {
			return localResponse(req, method, header, next, urlList, fragment, rawFragment, local), nil
		}
		cur = next
		beforeUpgrade := cur
		// Mixed Content upgrade, then HSTS upgrades known hosts (Fetch
		// "main fetch" order). Neither counts as a redirect.
		if !l.AllowMixedContent && MixedContentPolicy(req, cur) == MixedContentUpgrade {
			cur = upgradeToSecure(cur)
		}
		if l.HSTS != nil {
			if up, ok := l.HSTS.Upgrade(cur); ok {
				cur = up
			}
		}
		// HTTPS-Only mode (httpsonly.go), after HSTS
		upgradedFrom := (*url.URL)(nil)
		if up := httpsOnlyUpgrade(req, cur); up != nil {
			upgradedFrom, cur = cur, up
			upgraded = append(upgraded, upgradedFrom)
		}
		// If an upgrade changed the scheme, re-check the port and the
		// blocker so scheme-specific rules still apply to the upgraded URL.
		if cur != beforeUpgrade {
			if err := checkPort(cur); err != nil {
				return nil, err
			}
			if l.Blocker != nil {
				next, local, err := l.decide(ctx, req, cur)
				if err != nil {
					return nil, err
				}
				if local != nil {
					return localResponse(req, method, header, next, urlList, fragment, rawFragment, local), nil
				}
				cur = next
			}
		}
		earlier := urlList
		urlList = append(urlList, cur)
		req.crossSiteChain = redirectChainCrossSite(req, earlier) // isolation.go
		req.crossOriginChain = redirectChainCrossOrigin(req, earlier)
		// the Referer this hop sends (referrer.go)
		ref := ""
		if referrer != nil {
			ref = ReferrerFor(req.ReferrerPolicy, referrer, cur)
		}
		sentCH := l.acceptCH.hintsFor(req, cur) // acceptch.go
		h, err := l.httpHop(ctx, req, cur, earlier, method, header, body, ref, limit, redirects > 0, chRetryHop)
		chRetryHop = false
		if err != nil {
			if upgradedFrom != nil && httpsOnlyFailure(ctx, err) {
				return nil, &HTTPSOnlyError{URL: upgradedFrom, Err: err}
			}
			return nil, err
		}
		if l.authAfterHop(req, cur, h) { // httpauth_fetch.go: send again with credentials
			if h.stream != nil {
				h.stream.Close()
			}
			urlList = urlList[:len(urlList)-1]
			redirects--
			continue
		}
		// Accept-CH / Critical-CH (acceptch.go): a top-level navigation
		// whose response marks a hint it did not carry as critical is
		// sent again, once, with it (GET and HEAD only)
		// (not under an identity without client hints: Firefox, Safari
		// and the command-line tools ignore both headers, uaidentity.go)
		var missing chHint
		if UAProfileOf(l.userAgentFor(ctx, req, cur)).ClientHints {
			missing = l.acceptCH.noteResponse(req, cur, h.header, sentCH)
		}
		if missing != 0 && !chRetried &&
			(method == "" || method == "GET" || method == "HEAD") && !isRedirectStatus(h.status) &&
			h.status != http.StatusUnauthorized && h.status != http.StatusProxyAuthRequired &&
			(req.auth == nil || req.auth.pending == nil) {
			chRetried, chRetryHop = true, true
			if h.stream != nil {
				h.stream.Close()
			}
			urlList = urlList[:len(urlList)-1]
			redirects--
			continue
		}
		if err := l.authHold(req, h); err != nil {
			return nil, err
		}
		req.auth.saveResume(authResume{url: cur, method: method, body: body, header: header, referrer: referrer,
			urlList: urlList[:len(urlList)-1], redirects: redirects, fragment: fragment, rawFragment: rawFragment, policy: req.ReferrerPolicy,
			crossSite: req.crossSiteChain})
		loc := h.header.Get("Location")
		if isRedirectStatus(h.status) && loc != "" && req.Redirect != RedirectManual {
			if req.Redirect == RedirectError {
				return nil, ErrRedirect
			}
			if redirects >= l.maxRedirects() {
				return nil, ErrTooManyRedirects
			}
			next, err := Resolve(cur, loc)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrBadRedirect, err)
			}
			// a redirect back to http is no HTTPS-Only failure once HSTS
			// covers the host (an STS header on this very response
			// included): HSTS upgrades the next hop, and a server that
			// keeps redirecting fails with ErrTooManyRedirects, never
			// with an offer to continue over http that HSTS forbids
			if from := httpsOnlyLoop(upgraded, next); from != nil && !l.hstsCovers(next) {
				if h.stream != nil {
					h.stream.Close()
				}
				return nil, &HTTPSOnlyError{URL: from, Err: errHTTPSOnlyLoop}
			}
			if s := next.Scheme; s != "http" && s != "https" {
				// Never redirect to file:, data:, javascript: etc.
				return nil, fmt.Errorf("%w: %s", ErrBadRedirect, s)
			}
			if next.User != nil && !req.Dest.isNavigation() {
				return nil, ErrCredentialsInURL
			}
			// A Referrer-Policy delivered with the redirect governs the
			// following hops.
			if p := ParseReferrerPolicy(strings.Join(h.header.Values("Referrer-Policy"), ",")); p != "" {
				req.ReferrerPolicy = p
			}
			if next.Fragment != "" || next.RawFragment != "" {
				fragment, rawFragment = next.Fragment, next.RawFragment
			}
			next = StripFragment(next)
			next.User = nil
			if (h.status == 301 || h.status == 302) && method == "POST" || h.status == 303 && method != "GET" && method != "HEAD" {
				method, body = "GET", nil
				for _, k := range []string{"Content-Type", "Content-Encoding", "Content-Language", "Content-Location"} {
					header.Del(k)
				}
			}
			if !SameOrigin(cur, next) {
				header.Del("Authorization")
				if header.Get("Origin") != "" {
					header.Set("Origin", "null")
				}
			}
			// Fetch "main fetch" set the request's referrer to the value
			// this hop sent: the (possibly updated) policy is applied to it
			// for the next target, so a later hop never carries more than
			// an earlier one (Chromium: URLRequest::Redirect).
			referrer = referrerAfterHop(ref)
			if req.CheckRedirect != nil {
				if err := req.CheckRedirect(&RedirectHop{From: cur, URL: next, Status: h.status, Header: h.header,
					Method: method, Index: redirects + 1, ReferrerPolicy: req.ReferrerPolicy}); err != nil {
					if h.stream != nil {
						h.stream.Close()
					}
					return nil, err
				}
			}
			cur = next
			continue
		}
		final := *cur
		final.Fragment, final.RawFragment = fragment, rawFragment
		resp := &Response{URL: &final, URLList: urlList, Status: h.status, StatusText: h.statusText,
			Header: h.header, Body: h.body, Redirected: redirects > 0, FromCache: h.fromCache, Proto: h.proto, Method: method,
			AddressSpace: h.space, stream: h.stream, Referrer: ref}
		resp.finishType()
		return resp, nil
	}
}

// httpHop performs one request/response exchange, consulting the cache.
func (l *Loader) httpHop(ctx context.Context, req *Request, u *url.URL, earlier []*url.URL, method string, extra http.Header,
	body []byte, referer string, limit int64, redirected bool, chRetry bool) (*hop, error) {

	// The network class picks the transport (address rules and
	// connection pool, localnet.go); the dial info tells its dialer
	// whether the connection goes to a proxy and records the address
	// the request was sent to.
	if !netHostOK(u.Host) {
		return nil, ErrInvalidURL
	}
	class := l.netClassFor(req, u, method, redirected)
	ctx, di := withDialInfo(ctx)
	di.partition = netPartition(req, u)
	ctx = httptrace.WithClientTrace(ctx, l.muxTrace(di.trace(), u))
	ctx = l.withProxyAuth(ctx, req) // httpauth_fetch.go
	hreq, err := httpRequest(ctx, method, u)
	if err != nil {
		return nil, fmt.Errorf("netload: %w", err)
	}
	if body != nil {
		hreq.Body = http.NoBody
		hreq.GetBody = nil
		hreq.ContentLength = int64(len(body))
		hreq.Body = readCloser{bytes.NewReader(body)}
	}
	ua := l.userAgentFor(ctx, req, u) // (uaidentity.go: WithUserAgent, WithUserAgentFunc)
	uap := UAProfileOf(ua)            // the identity's header formats (the default's: acceptFor, ...)
	hreq.Header.Set("User-Agent", ua)
	hreq.Header.Set("Accept", uap.Accept(req.Dest))
	if al := l.acceptLanguageFor(uap); al != "" {
		hreq.Header.Set("Accept-Language", al)
	}
	for k, vs := range extra {
		if loaderControlledHeader(k) {
			continue
		}
		hreq.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if req.Download {
		hreq.Header.Set("Accept-Encoding", "identity") // byte ranges of the file itself (download.go)
	} else if ae := uap.AcceptEncoding(req.Dest); ae != "" {
		hreq.Header.Set("Accept-Encoding", ae)
	}
	l.setClientHintHeaders(hreq.Header, req, earlier, u) // clienthints.go
	if l.GPC != nil && l.GPC() {
		hreq.Header.Set("Sec-GPC", "1")
	}
	if referer != "" {
		hreq.Header.Set("Referer", referer)
	}
	useCookiesAllowed := l.credentialsAllowed(req, u) // else the uncredentialed pool (pools.go)
	useCookies := l.Jar != nil && useCookiesAllowed
	cctx := l.cookieContext(req, u, method)
	if useCookies {
		var ch string
		if j, ok := l.Jar.(*CookieJar); ok {
			ch = j.CookieHeader(u, cctx)
		} else {
			var parts []string
			for _, c := range l.Jar.Cookies(u) {
				parts = append(parts, c.Name+"="+c.Value)
			}
			ch = strings.Join(parts, "; ")
		}
		if ch != "" {
			hreq.Header.Set("Cookie", ch)
		}
	}
	l.setAuthorization(req, u, method, extra, hreq.Header) // httpauth_fetch.go

	// Cache lookup.
	cache := l.Cache
	mode := req.Cache
	if req.Download {
		cache = nil // downloads never touch the HTTP cache (download.go)
	}
	if chRetry && mode == CacheDefault {
		// the Critical-CH retry goes to the server with the hints it
		// asked for, even when the first response was stored without
		// Vary
		mode = CacheReload
	}
	if mode == CacheDefault {
		cc := cacheControl(hreq.Header)
		_, nc := cc["no-cache"]
		if nc || strings.Contains(strings.ToLower(hreq.Header.Get("Pragma")), "no-cache") {
			mode = CacheNoCache
		}
		if _, ns := cc["no-store"]; ns {
			mode = CacheNoStore
		}
	}
	if req.Dest.isNavigation() && l.client == nil && (mode == CacheDefault || mode == CacheForceCache) && !l.hostSpaceKnown(u.Hostname()) {
		// A document whose host this loader has never connected to would
		// have no address space (localnet.go); revalidate so the
		// connection records one.
		mode = CacheNoCache
	}
	var cached *cacheEntry
	// Each network class has its own cache partition, as it has its own
	// connection pool: a response fetched under a less restricted class
	// (a top-level navigation to a host rebound to 127.0.0.1, a typed
	// URL) is never served to a more restricted one (a public page's
	// fetch), which could not have fetched it itself.
	basePartition := cachePartition(req, u)
	partition := basePartition + class.cacheTag()
	if !useCookiesAllowed {
		partition += " #anon"
	}
	if opaquePartition(basePartition) {
		cache = nil // opaque top-level documents share no cache (isolation.go)
	}
	if cache != nil && method == "GET" && mode != CacheNoStore && mode != CacheReload && hreq.Header.Get("Range") == "" {
		cached = cache.lookupIn(partition, u, hreq.Header)
	}
	now := time.Now
	if cache != nil {
		now = cache.clock
	}
	if cached != nil {
		switch {
		case mode == CacheForceCache || mode == CacheOnlyIfCached:
			return cached.toHopLimited(limit)
		case mode == CacheDefault && cached.fresh(now()):
			return cached.toHopLimited(limit)
		}
		if cached.hasValidators() {
			if et := cached.header.Get("ETag"); et != "" {
				hreq.Header.Set("If-None-Match", et)
			}
			if lm := cached.header.Get("Last-Modified"); lm != "" {
				hreq.Header.Set("If-Modified-Since", lm)
			}
		} else {
			cached = nil
		}
	}
	if mode == CacheOnlyIfCached {
		return nil, ErrNotCached
	}

	reqTime := now()
	// net/http keeps contexts made from a request's beyond the request:
	// it gets one that holds nothing of ctx once the exchange is over
	// (hopctx.go)
	hctx, release := newHopContext(ctx, di)
	hreq = hreq.WithContext(hctx)
	hresp, err := l.doShared(hreq, class, di.partition, !useCookiesAllowed, h2ProfileFor(uap), poolIdentity(uap), u, body)
	if err != nil {
		release()
		if h := l.proxyChallengeHop(req); h != nil {
			return h, nil // a CONNECT answered 407 (httpauth_fetch.go)
		}
		return nil, fmt.Errorf("netload: %w", err)
	}
	hresp.Body = &hopBody{ReadCloser: hresp.Body, release: release}
	handedOff := false // the body belongs to a Stream
	defer func() {
		if !handedOff {
			hresp.Body.Close()
		}
	}()
	respTime := now()
	if hresp.ProtoMajor == 2 {
		l.mux.add(muxKey(u.Scheme, u.Host))
	}

	// Strict-Transport-Security counts only over https with a verified
	// certificate chain (RFC 6797 section 8.1).
	// Only top-level navigations and first-party requests set it, so
	// that third parties cannot store bits readable on other sites
	// (isolation.go).
	if l.HSTS != nil && hresp.TLS != nil && len(hresp.TLS.VerifiedChains) > 0 && hstsHeaderAllowed(req, u) {
		if v := hresp.Header.Values("Strict-Transport-Security"); len(v) > 0 {
			l.HSTS.ProcessHeader(u, v)
		}
	}

	if useCookies {
		if cs := responseCookies(hresp.Header); len(cs) > 0 {
			if j, ok := l.Jar.(*CookieJar); ok {
				j.SetCookiesFromResponse(u, cs, cctx)
			} else {
				l.Jar.SetCookies(u, cs)
			}
		}
	}

	if hresp.StatusCode == http.StatusNotModified && cached != nil {
		if e := cache.freshenWithReq(partition, u, hreq.Header, hresp.Header, reqTime, respTime, cached); e != nil {
			return e.toHopLimited(limit)
		}
		return cached.toHopLimited(limit)
	}

	var data []byte
	noBody := method == "HEAD" || hresp.StatusCode == 204 || hresp.StatusCode == 304 || (hresp.StatusCode >= 100 && hresp.StatusCode < 200)
	// a navigation response larger than the limit is still streamed: it
	// may turn into a download (Stream.ContinueAsDownload); the limit is
	// enforced as the document reads it
	// (a live body is bounded by its consumer, live.go)
	if !noBody && req.stream && (hresp.ContentLength <= limit || req.Dest.isNavigation() || req.Live) {
		codings := parseContentEncoding(hresp.Header.Values("Content-Encoding"))
		redirect := isRedirectStatus(hresp.StatusCode) && hresp.Header.Get("Location") != "" && req.Redirect != RedirectManual
		if streamable(codings) && !redirect {
			if len(codings) > 0 {
				hresp.Header.Del("Content-Encoding")
				hresp.Header.Del("Content-Length")
			}
			var store func([]byte)
			var maxStore int64
			if method == "GET" && mode != CacheNoStore {
				store, maxStore = l.cacheStoreFunc(cache, partition, u, hreq.Header, hresp.StatusCode, hresp.Header, reqTime, respTime, di.space())
			}
			pre, st, err := l.streamHop(hresp, codings, liveStreamLimit(req, limit), store, maxStore, req.Live)
			if err != nil {
				if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrDecompressionBomb) {
					return nil, err
				}
				return nil, fmt.Errorf("netload: %s: %w", u.Redacted(), err)
			}
			if cache != nil && !safeMethod(method) {
				cache.invalidateUnsafe(basePartition, u, hresp.StatusCode, hresp.Header)
			}
			h := &hop{status: hresp.StatusCode, statusText: http.StatusText(hresp.StatusCode), header: hresp.Header, body: pre, proto: hresp.Proto,
				space: di.space(), stream: st}
			handedOff = st != nil
			return h, nil
		}
	}
	if !noBody {
		if hresp.ContentLength > limit {
			return nil, ErrTooLarge
		}
		raw, err := readLimited(hresp.Body, limit, hresp.ContentLength)
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return nil, err
			}
			return nil, fmt.Errorf("netload: reading body: %w", err)
		}
		codings := parseContentEncoding(hresp.Header.Values("Content-Encoding"))
		data, err = decodeContent(raw, codings, limit)
		if err != nil {
			return nil, fmt.Errorf("netload: %s: %w", u.Redacted(), err)
		}
		if len(codings) > 0 {
			hresp.Header.Del("Content-Encoding")
			hresp.Header.Del("Content-Length")
		}
	}
	h := &hop{status: hresp.StatusCode, statusText: http.StatusText(hresp.StatusCode), header: hresp.Header, body: data, proto: hresp.Proto,
		space: di.space()}
	if cache != nil {
		switch {
		case method == "GET" && mode != CacheNoStore:
			cache.storeSpace(partition, u, hreq.Header, h.status, h.header, h.body, reqTime, respTime, h.space)
		case !safeMethod(method):
			cache.invalidateUnsafe(basePartition, u, h.status, h.header)
		}
	}
	return h, nil
}

// doShared sends hreq for a request of network class class in network
// partition part (credentialed or not: anon), trying the connection pools
// of stricter classes first (transportClasses); every pool is the
// partition's own (pools.go).
func (l *Loader) doShared(hreq *http.Request, class netClass, part string, anon bool, h2 h2Profile, ua string, u *url.URL, body []byte) (*http.Response, error) {
	if l.client != nil {
		return l.client.Do(hreq)
	}
	classes := l.transportClasses(class, u.Hostname())
	for i, c := range classes {
		r := hreq
		if i > 0 {
			r = hreq.Clone(hreq.Context())
			if body != nil {
				r.Body = readCloser{bytes.NewReader(body)}
			}
		}
		resp, err := l.poolFor(part, c, anon, h2, ua).client.Do(r)
		resend := body != nil || hreq.Body == nil || hreq.Body == http.NoBody
		for n := 0; resend && n < 2 && err != nil && errors.Is(err, ErrNetworkChanged) && hreq.Context().Err() == nil; n++ {
			// the connection was set up on a network state that changed
			// meanwhile (pools.go stale): the request never went out, so it
			// is sent again on the new state, as Chrome does for
			// ERR_NETWORK_CHANGED (e.g. Android's first network report
			// arriving while start-up downloads connect)
			r = hreq.Clone(hreq.Context())
			if body != nil {
				r.Body = readCloser{bytes.NewReader(body)}
			}
			resp, err = l.poolFor(part, c, anon, h2, ua).client.Do(r)
		}
		if err != nil && i < len(classes)-1 && refusedByClass(err) && hreq.Context().Err() == nil {
			continue
		}
		return resp, err
	}
	return nil, errors.New("netload: no transport") // not reached: classes ends with class
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

// toHopLimited is toHop with the request's body limit: a cached body
// larger than the limit fails as the network path would, before it is
// copied.
func (e *cacheEntry) toHopLimited(limit int64) (*hop, error) {
	if limit > 0 && int64(len(e.body)) > limit {
		return nil, ErrTooLarge
	}
	return e.toHop(), nil
}

func (e *cacheEntry) toHop() *hop {
	// Copy: callers own Response.Body and may modify it.
	return &hop{status: e.status, statusText: http.StatusText(e.status), header: e.header,
		body: append([]byte(nil), e.body...), fromCache: true, space: e.space}
}

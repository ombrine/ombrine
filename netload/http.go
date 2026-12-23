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
	if req.Dest != DestDocument && req.TopLevel != nil {
		site = siteURL(req.TopLevel)
		if !initiatorInTopLevelSite(req) {
			site = nullSite
		}
	}
	return CookieContext{SiteForCookies: site, TopLevelNav: req.Dest == DestDocument, Method: method}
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
	return partitionSite(top) + " " + frameSite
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
		return req.Initiator == nil || SameOrigin(req.Initiator, target)
	}
	return true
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
	header := req.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	referrer := req.Referrer
	if referrer == nil {
		referrer = req.Initiator
	}
	if req.NoReferrer {
		referrer = nil
	}
	var urlList []*url.URL
	for redirects := 0; ; redirects++ {
		// content blocking (blocker.go): every hop, before anything is
		// looked up or dialled; a blocked hop may get a local stand-in,
		// tracking parameters may be removed
		next, local, err := l.decide(ctx, req, cur)
		if err != nil {
			return nil, err
		}
		if local != nil {
			return localResponse(req, next, urlList, fragment, rawFragment, local), nil
		}
		cur = next
		// Mixed Content is checked on every hop (a redirect may lead an
		// https page's script to http), then HSTS upgrades known hosts
		// (Fetch "main fetch" order). Neither counts as a redirect.
		if !l.AllowMixedContent {
			switch MixedContentPolicy(req, cur) {
			case MixedContentBlock:
				return nil, fmt.Errorf("%w: %s", ErrMixedContent, cur.Redacted())
			case MixedContentUpgrade:
				cur = upgradeToSecure(cur)
			}
		}
		if l.HSTS != nil {
			if up, ok := l.HSTS.Upgrade(cur); ok {
				cur = up
			}
		}
		// Fetch "bad port" check, on every hop (localnet.go).
		if err := checkPort(cur); err != nil {
			return nil, err
		}
		urlList = append(urlList, cur)
		h, err := l.httpHop(ctx, req, cur, method, header, body, referrer, limit, redirects > 0)
		if err != nil {
			return nil, err
		}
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
			}
			// The referrer stays the original document; the policy is
			// re-applied for the new target in httpHop.
			cur = next
			continue
		}
		final := *cur
		final.Fragment, final.RawFragment = fragment, rawFragment
		resp := &Response{URL: &final, URLList: urlList, Status: h.status, StatusText: h.statusText,
			Header: h.header, Body: h.body, Redirected: redirects > 0, FromCache: h.fromCache, Proto: h.proto, Method: method,
			AddressSpace: h.space, stream: h.stream}
		resp.finishType()
		return resp, nil
	}
}

// httpHop performs one request/response exchange, consulting the cache.
func (l *Loader) httpHop(ctx context.Context, req *Request, u *url.URL, method string, extra http.Header,
	body []byte, referrer *url.URL, limit int64, redirected bool) (*hop, error) {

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
	hreq.Header.Set("User-Agent", l.userAgent())
	hreq.Header.Set("Accept", acceptFor(req.Dest))
	hreq.Header.Set("Accept-Language", l.acceptLanguage())
	for k, vs := range extra {
		if loaderControlledHeader(k) {
			continue
		}
		hreq.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if req.Download {
		hreq.Header.Set("Accept-Encoding", "identity") // byte ranges of the file itself (download.go)
	} else {
		hreq.Header.Set("Accept-Encoding", acceptEncodingFor(req.Dest))
	}
	l.setClientHintHeaders(hreq.Header, req, u) // clienthints.go
	if l.GPC != nil && l.GPC() {
		hreq.Header.Set("Sec-GPC", "1")
	}
	if referrer != nil {
		if ref := ReferrerFor(req.ReferrerPolicy, referrer, u); ref != "" {
			hreq.Header.Set("Referer", ref)
		}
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

	// Cache lookup.
	cache := l.Cache
	mode := req.Cache
	if req.Download {
		cache = nil // downloads never touch the HTTP cache (download.go)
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
	partition := cachePartition(req, u) + class.cacheTag()
	if cache != nil && method == "GET" && mode != CacheNoStore && mode != CacheReload {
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
	hresp, err := l.doShared(hreq, class, di.partition, !useCookiesAllowed, u, body)
	if err != nil {
		return nil, fmt.Errorf("netload: %w", err)
	}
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
	if l.HSTS != nil && hresp.TLS != nil && len(hresp.TLS.VerifiedChains) > 0 {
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
		if e := cache.freshen(partition, u, hresp.Header, reqTime, respTime); e != nil {
			return e.toHopLimited(limit)
		}
		return cached.toHopLimited(limit)
	}

	var data []byte
	noBody := method == "HEAD" || hresp.StatusCode == 204 || hresp.StatusCode == 304 || (hresp.StatusCode >= 100 && hresp.StatusCode < 200)
	// a navigation response larger than the limit is still streamed: it
	// may turn into a download (Stream.ContinueAsDownload); the limit is
	// enforced as the document reads it
	if !noBody && req.stream && (hresp.ContentLength <= limit || req.Dest.isNavigation()) {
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
			pre, st, err := l.streamHop(hresp, codings, limit, store, maxStore)
			if err != nil {
				if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrDecompressionBomb) {
					return nil, err
				}
				return nil, fmt.Errorf("netload: %s: %w", u.Redacted(), err)
			}
			if cache != nil && method != "GET" && method != "HEAD" && hresp.StatusCode < 400 {
				cache.Invalidate(u)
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
		case method != "GET" && method != "HEAD" && h.status < 400:
			cache.Invalidate(u)
		}
	}
	return h, nil
}

// doShared sends hreq for a request of network class class in network
// partition part (credentialed or not: anon), trying the connection pools
// of stricter classes first (transportClasses); every pool is the
// partition's own (pools.go).
func (l *Loader) doShared(hreq *http.Request, class netClass, part string, anon bool, u *url.URL, body []byte) (*http.Response, error) {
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
		resp, err := l.pool(part, c, anon).client.Do(r)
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

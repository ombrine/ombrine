package webapi

// fetch(), Request, Response, the Body mixin and the CORS logic shared
// with XMLHttpRequest.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
)

// ---------------------------------------------------------------------------
// Network layer (goroutine-safe; no JS access)

// netRequest is a request ready for the network.
type netRequest struct {
	url         *url.URL
	method      string
	header      http.Header
	body        []byte
	mode        string // cors, no-cors, same-origin
	credentials string // omit, same-origin, include
	cache       string
	redirect    string // follow, error, manual
	referrer    string // "client", "" (no referrer) or an absolute URL
	refPolicy   string
	docURL      *url.URL
	origin      string               // serialized request origin ("null" if opaque)
	org         origin.Origin        // the request origin: the document's effective origin
	blobClient  blobClient           // the requesting global's storage identity (blob: URLs, network_blob.go)
	topURL      *url.URL             // top-level document URL (site for cookies)
	crossSite   bool                 // netload.Request.CrossSiteAncestor (crosssite.go)
	coi         *coiFetch            // embedder policy, CORP reporting (coi.go)
	preflight   bool                 // use-CORS-preflight flag (XHR upload listeners)
	space       netload.AddressSpace // the document's IP address space (Window.addrSpace)
	loader      *netload.Loader
	maxBody     int64 // response body limit (the scheduler's reservation, netbudget.go); 0: netload's
	live        bool  // stream the body (fetch_live.go): netResponse.stream continues it
	bufferBody  bool  // buffer full body before resolving (scriptlets_json.go)
	// csp, if set, checks the redirect hops against connect-src
	// (doFetch); cspReport receives their violations (any goroutine)
	csp       *csp.List
	cspReport func([]csp.Violation)
	// integrity is fetch()'s SRI metadata (sri.go): the body is then
	// buffered whole and checked before the response is delivered;
	// sriLog receives the metadata's parse errors (any goroutine)
	integrity string
	sriLog    func(string)
	// sw is the controlled client the request comes from: doFetch
	// hands it to the client's service worker first (sw_fetch.go);
	// swDest is the request's destination for the FetchEvent
	sw     *SWClient
	swDest string
	// keepInternal keeps the unfiltered response of an opaque or
	// opaque-redirect response (netResponse.internal), for service
	// worker realms that hand it back to a page (FetchEvent.respondWith)
	keepInternal bool
}

// netResponse is a filtered response.
type netResponse struct {
	typ        string // basic, cors, opaque, opaqueredirect, error, default
	url        string
	urlList    []string
	status     int
	statusText string
	header     *headers
	body       []byte
	nullBody   bool
	redirected bool
	stream     *netload.Stream // the rest of the body (live requests); the receiver closes it
	// internal is the unfiltered response behind an opaque or
	// opaque-redirect one (netRequest.keepInternal): never exposed to
	// script, only handed back to the page a service worker answers
	internal *netResponse
	// credsIncluded records whether the fetch that produced this response
	// sent credentials on the network (used for COEP credentialless).
	credsIncluded bool
}

// netError is a network error with a diagnostic for the console.
type netError struct {
	msg      string
	aborted  bool
	timeout  bool
	tooLarge bool // the body exceeded the request's limit (netload.ErrTooLarge)
	sri      bool // blocked by Subresource Integrity: msg is the console message
}

func (e *netError) Error() string { return e.msg }

func isSimpleMethod(m string) bool { return m == "GET" || m == "HEAD" || m == "POST" }

func isNullBodyStatus(s int) bool { return s == 101 || s == 103 || s == 204 || s == 205 || s == 304 }

func isRedirectStatus(s int) bool {
	return s == 301 || s == 302 || s == 303 || s == 307 || s == 308
}

var corsSafelistedResponse = map[string]bool{
	"cache-control": true, "content-language": true, "content-length": true, "content-type": true,
	"expires": true, "last-modified": true, "pragma": true,
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = trimHTTPWS(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// corsCheck implements the CORS check on a response.
func corsCheck(h http.Header, origin string, include bool) error {
	return secfetch.Check(h, origin, include)
}

func credMode(s string) netload.CredentialsMode {
	switch s {
	case "omit":
		return netload.CredentialsOmit
	case "include":
		return netload.CredentialsInclude
	}
	return netload.CredentialsSameOrigin
}

func cacheMode(s string) netload.CacheMode {
	switch s {
	case "no-store":
		return netload.CacheNoStore
	case "reload":
		return netload.CacheReload
	case "no-cache":
		return netload.CacheNoCache
	case "force-cache":
		return netload.CacheForceCache
	case "only-if-cached":
		return netload.CacheOnlyIfCached
	}
	return netload.CacheDefault
}

func (r *netRequest) loadReq() netload.Request {
	lr := netload.Request{
		URL:                   r.url,
		Method:                r.method,
		Header:                r.header,
		Body:                  r.body,
		Dest:                  netload.DestEmpty,
		Initiator:             r.docURL,
		TopLevel:              r.docURL,
		InitiatorAddressSpace: r.space,
		ReferrerPolicy:        r.refPolicy,
		Cache:                 cacheMode(r.cache),
		Credentials:           credMode(r.credentials),
		CrossSiteAncestor:     r.crossSite,
	}
	if r.mode != "" {
		// the real request mode for netload's Fetch Metadata headers
		// (Sec-Fetch-Mode, netload/clienthints.go); scripts cannot set
		// Sec-* headers themselves
		h := r.header.Clone()
		if h == nil {
			h = http.Header{}
		}
		h.Set("Sec-Fetch-Mode", r.mode)
		lr.Header = h
	}
	switch r.redirect {
	case "error":
		lr.Redirect = netload.RedirectError
	case "manual":
		lr.Redirect = netload.RedirectManual
	}
	switch r.referrer {
	case "client":
	case "":
		lr.NoReferrer = true
	default:
		if u, err := netload.ParseURL(r.referrer); err == nil {
			lr.Referrer = u
		}
	}
	return lr
}

// unsafeHeaderNames returns the sorted lowercase names of headers that
// are not CORS-safelisted.
func unsafeHeaderNames(h http.Header) []string {
	var out []string
	for k, vs := range h {
		v := strings.Join(vs, ", ")
		if !isCORSSafelistedRequestHeader(k, v) {
			out = append(out, strings.ToLower(k))
		}
	}
	sort.Strings(out)
	return out
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// doFetch performs a request with the Fetch Standard's mode/CORS rules.
// Every decision (same-origin shortcut, credentials, CORS check, Origin
// header, preflight, redirect tainting) is made against the request's
// origin r.org, the document's effective origin: an opaque origin (a
// sandboxed document without allow-same-origin, a data: document) is
// cross-origin with every URL, including its own document URL, and sends
// "Origin: null". It may be called from any goroutine.
func doFetch(ctx context.Context, r *netRequest) (*netResponse, error) {
	if r.loader == nil {
		return nil, &netError{msg: "no network loader"}
	}
	if r.sw != nil {
		// a controlled client's request goes to its service worker
		// first (sw_fetch.go); handled false: the network
		if resp, handled, err := r.sw.interceptFetch(ctx, r); handled {
			return resp, err
		}
	}
	if r.org.IsZero() {
		// callers always set the origin; fail closed if one does not
		r.org = origin.NewOpaque()
	}
	scheme := strings.ToLower(r.url.Scheme)
	switch scheme {
	case "http", "https", "data", "about":
	case "blob":
		resp, err := r.blobFetch()
		if err == nil && r.integrity != "" {
			if ierr := checkIntegrity(r.integrity, resp.body, true, r.url, r.sriLog); ierr != nil {
				return nil, &netError{msg: ierr.Error(), sri: true}
			}
		}
		return resp, err
	case "file":
		if !origin.SameOriginURL(r.org, r.url) {
			return nil, &netError{msg: "Not allowed to load local resource: " + r.url.String()}
		}
	default:
		return nil, &netError{msg: "URL scheme \"" + scheme + "\" is not supported."}
	}
	hdr := r.header
	if r.mode == "no-cors" && len(hdr) > 0 {
		// Fetch: no-cors requests must never carry non-no-CORS-safelisted
		// headers (for example a Request reconstituted from Cache.keys()).
		filtered := http.Header{}
		for k, vs := range hdr {
			v := strings.Join(vs, ", ")
			if isNoCORSSafelistedName(k) && isCORSSafelistedRequestHeader(k, v) {
				filtered[k] = append([]string(nil), vs...)
			}
		}
		hdr = filtered
	}
	sr := secfetch.Request{
		URL: r.url, Method: r.method, Header: hdr, Body: r.body, Dest: netload.DestEmpty,
		Origin: r.org, Initiator: r.docURL, TopLevel: r.topURL, InitiatorAddressSpace: r.space,
		ReferrerPolicy: r.refPolicy, Cache: cacheMode(r.cache), CrossSiteAncestor: r.crossSite,
		UnsafeHeaders: unsafeHeaderNames(hdr), ForcePreflight: r.preflight,
		MaxBodySize: r.maxBody,
	}
	if sr.TopLevel == nil {
		sr.TopLevel = r.docURL
	}
	switch r.mode {
	case "no-cors":
		sr.Mode = secfetch.NoCORS
	case "same-origin", "navigate":
		// a navigation request refetched by a service worker
		// (fetch(event.request)): same-origin, redirects come back as
		// opaque-redirect responses (its redirect mode is manual)
		sr.Mode = secfetch.SameOrigin
	default:
		sr.Mode = secfetch.CORS
	}
	switch r.credentials {
	case "omit":
		sr.Credentials = secfetch.CredOmit
	case "include":
		sr.Credentials = secfetch.CredInclude
	}
	switch r.redirect {
	case "error":
		sr.Redirect = netload.RedirectError
	case "manual":
		sr.Redirect = netload.RedirectManual
	}
	switch r.referrer {
	case "client":
	case "":
		sr.NoReferrer = true
	default:
		if u, err := netload.ParseURL(r.referrer); err == nil {
			sr.Referrer = u
		}
	}
	var sresp *secfetch.Response
	var stream *netload.Stream
	var err error
	// COEP credentialless (coi.go)
	r.coi.adjust(&sr)
	cspSecfetch(&sr, r.csp, csp.Request{Directive: csp.ConnectSrc}, r.cspReport) // each redirect, before it is followed
	if r.live {
		sr.Live = true
		sresp, stream, err = secfetch.FetchStream(ctx, r.loader, sr)
	} else {
		sresp, err = secfetch.Fetch(ctx, r.loader, sr)
	}
	if err != nil {
		return nil, wrapNetErr(ctx, err)
	}
	keepStream := false
	defer func() {
		if stream != nil && !keepStream {
			stream.Close()
		}
	}()
	if err := r.coi.check(r.org, sr, sresp); err != nil {
		return nil, &netError{msg: "blocked by Cross-Origin-Resource-Policy"} // CORP / COEP (coi.go)
	}
	resp := sresp.Response
	if r.csp != nil {
		// again on the final URL list (silent: the hook reported)
		res := cspCheckHops(r.csp, csp.Request{Directive: csp.ConnectSrc}, resp.URLList)
		if !res.Allowed {
			return nil, &netError{msg: "a redirect was blocked by the Content Security Policy"}
		}
	}
	noteFetchResponse(ctx, resp) // resource timing (perf_net.go)
	out := &netResponse{
		typ:           "basic",
		status:        resp.Status,
		statusText:    resp.StatusText,
		body:          resp.Body,
		redirected:    resp.Redirected,
		credsIncluded: sr.Credentials == secfetch.CredInclude,
	}
	if resp.URL != nil {
		out.url = netload.StripFragment(resp.URL).String()
	}
	for _, u := range resp.URLList {
		out.urlList = append(out.urlList, u.String())
	}
	if r.integrity != "" {
		// Subresource Integrity (sri.go): an opaque or opaque-redirect
		// response cannot be checked, so it fails
		eligible := sresp.Tainting != secfetch.Opaque &&
			!(r.redirect == "manual" && isRedirectStatus(resp.Status) && resp.Header.Get("Location") != "")
		if ierr := checkIntegrity(r.integrity, resp.Body, eligible, resp.URL, r.sriLog); ierr != nil {
			return nil, &netError{msg: ierr.Error(), sri: true}
		}
	}
	var internal *netResponse
	if r.keepInternal {
		in := *out
		in.header = headersFromHTTP(resp.Header)
		in.header.del("set-cookie")
		in.header.del("set-cookie2")
		internal = &in
	}
	if r.redirect == "manual" && isRedirectStatus(resp.Status) && resp.Header.Get("Location") != "" {
		return &netResponse{typ: "opaqueredirect", url: out.url, urlList: out.urlList, header: &headers{}, nullBody: true, internal: internal}, nil
	}
	switch sresp.Tainting {
	case secfetch.Opaque:
		return &netResponse{typ: "opaque", header: &headers{}, nullBody: true, internal: internal, credsIncluded: out.credsIncluded}, nil
	case secfetch.CORSOK:
		out.typ = "cors"
		include := r.credentials == "include"
		exposed := splitList(strings.Join(resp.Header.Values("Access-Control-Expose-Headers"), ","))
		all := !include && containsFold(exposed, "*")
		h := &headers{}
		for _, kv := range headersFromHTTP(resp.Header).list {
			if isForbiddenResponseHeader(kv.name) {
				continue
			}
			if corsSafelistedResponse[kv.name] || all || containsFold(exposed, kv.name) {
				h.list = append(h.list, kv)
			}
		}
		out.header = h
	default:
		h := headersFromHTTP(resp.Header)
		h.del("set-cookie")
		h.del("set-cookie2")
		out.header = h
	}
	if isNullBodyStatus(out.status) || r.method == "HEAD" {
		out.nullBody = len(out.body) == 0
	} else if stream != nil {
		out.stream, keepStream = stream, true
	}
	return out, nil
}

// blobFetch serves a blob: URL from the blob URL store. A blob URL can only
// be fetched by globals with its creator's storage identity: origin
// (compared as origins, so a blob URL created by one opaque document is
// not readable by another, and a sandboxed document cannot read blob URLs
// of its URL's origin), profile namespace and storage partition
// (blobClientMatches; FF-1).
func (r *netRequest) blobFetch() (*netResponse, error) {
	if r.method != "" && r.method != "GET" {
		return nil, &netError{msg: "blob URLs only support GET"}
	}
	e := lookupBlobURLFor(r.url.String(), r.blobClient)
	if e == nil {
		return nil, &netError{msg: "Failed to fetch: blob URL not found"}
	}
	if r.maxBody > 0 && int64(len(e.blob.data)) > r.maxBody {
		return nil, &netError{msg: netload.ErrTooLarge.Error(), tooLarge: true}
	}
	h := http.Header{}
	h.Set("Content-Length", strconv.Itoa(len(e.blob.data)))
	if e.blob.typ != "" {
		h.Set("Content-Type", e.blob.typ)
	}
	u := netload.StripFragment(r.url).String()
	return &netResponse{typ: "basic", url: u, urlList: []string{u}, status: 200, statusText: "OK",
		header: headersFromHTTP(h), body: append([]byte(nil), e.blob.data...)}, nil
}

func wrapNetErr(ctx context.Context, err error) error {
	if ctx.Err() == context.Canceled {
		return &netError{msg: "The operation was aborted.", aborted: true}
	}
	if ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return &netError{msg: "The request timed out.", timeout: true}
	}
	return &netError{msg: err.Error(), tooLarge: errors.Is(err, netload.ErrTooLarge)}
}

// addrSpace is the IP address space of the document (or, in a worker,
// of the document that created the worker) for local network access;
// unknown lets netload derive it from the document URL.
func (w *Window) addrSpace() netload.AddressSpace {
	if w.wk != nil {
		return w.wk.creatorSpace
	}
	if as, ok := w.host.(AddressSpacer); ok {
		return as.AddressSpace()
	}
	return netload.AddressUnknown
}

// netContext returns the document URL and effective origin for requests.
func (w *Window) netContext() (*url.URL, origin.Origin) {
	return w.docURL(), w.effOrigin()
}

// topDocURL is the top-level document's URL (site for cookies).
func (w *Window) topDocURL() *url.URL {
	if w.wk != nil { // a worker: its creator's top-level document (worker_scope.go)
		return w.wk.topURL
	}
	return w.topWindow().docURL()
}

// toLoadURL converts a URL record to a netload URL.
func toLoadURL(rec *urlRec) (*url.URL, error) {
	return netload.ParseURL(rec.String())
}

// ---------------------------------------------------------------------------
// Body

type body struct {
	data []byte
	null bool
	used bool
	// stream is the body's ReadableStream once script asked for it, or
	// the stream it was built from (streamOnly: data is unknown until
	// the stream is read). streams_fetch.go.
	stream     *readableStream
	streamOnly bool
	// live is a fetch() response body still arriving from the network
	// (fetch_live.go); data is empty then. Once script asks for the
	// stream, stream is built over it (streamOnly).
	live *liveBody
}

// extractBody implements "extract a body" for BodyInit values.
func (c *Call) extractBody(v js.Value) (data []byte, ctype string) {
	if b, ok := blobOf(v); ok {
		return b.data, b.typ
	}
	if o := v.Object(); o != nil {
		switch h := o.Host().(type) {
		case *formData:
			b, ct, err := encodeMultipartChecked(h.entries(), "UTF-8")
			c.Check(err)
			return b, ct
		case *searchParams:
			return []byte(serializeURLEncoded(h.list)), "application/x-www-form-urlencoded;charset=UTF-8"
		}
		if b, ok, err := c.W.BytesOf(v); ok {
			c.Check(err)
			return b, ""
		}
	}
	return []byte(c.W.toStr(v)), "text/plain;charset=UTF-8"
}

// bodyMIME returns the MIME type for Body.blob()/formData().
func bodyMIME(h *headers) string {
	v, ok := h.getRaw("content-type")
	if !ok {
		return ""
	}
	m, ok := netload.ExtractMIMEType([]string{v})
	if !ok {
		return ""
	}
	return m.String()
}

// consumeBody implements the Body mixin's "consume body" with kind:
// text, json, arraybuffer, blob, formdata, bytes.
func (w *Window) consumeBody(b *body, h *headers, kind string) js.Value {
	if w.bodyUnusable(b) {
		return w.RejectedPromise(TypeErr("Failed to execute '%s': body stream already read", kind))
	}
	if b.live != nil && b.stream == nil && !b.null {
		return w.consumeLiveBody(b, h, kind) // fetch_live.go
	}
	if b.stream != nil && !b.null {
		return w.consumeStreamBody(b, h, kind)
	}
	var data []byte
	if !b.null {
		b.used = true
		data = b.data
		b.data = nil // a used body is never read again; let the bytes go
	}
	v, err := w.bodyValue(data, h, kind)
	if err != nil {
		return w.RejectedPromise(err)
	}
	return w.ResolvedPromise(v)
}

func (w *Window) bodyValue(data []byte, h *headers, kind string) (js.Value, error) {
	switch kind {
	case "text":
		return Str(decodeUTF8BOM(data)), nil
	case "json":
		v, err := w.rt.JSONParse(decodeUTF8BOM(data))
		if err == nil && w.scr != nil && (len(w.scr.jsonPrune) > 0 || len(w.scr.jsonEdit) > 0) {
			w.applyJSONPruneAll(v)
		}
		return v, err
	case "arrayBuffer":
		return w.NewArrayBuffer(data)
	case "bytes":
		return w.NewUint8Array(data)
	case "blob":
		return w.newBlob(&blobData{data: data, typ: normalizeBlobType(bodyMIME(h))}), nil
	case "formData":
		entries, err := parseFormBody(data, bodyMIME(h))
		if err != nil {
			return js.Undefined, err
		}
		return w.newFormDataFrom(entries), nil
	}
	return js.Undefined, nil
}

// bodyMixin adds the Body members to a class. get returns the body and
// headers of `this`.
func (w *Window) bodyMixin(cl *Class, get func(c *Call) (*body, *headers)) {
	for _, k := range []string{"text", "json", "arrayBuffer", "blob", "formData", "bytes"} {
		kind := k
		cl.PromiseMethod(kind, 0, func(c *Call) js.Value {
			b, h := get(c)
			return w.consumeBody(b, h, kind)
		})
	}
	cl.Getter("bodyUsed", func(c *Call) js.Value { b, _ := get(c); return Bool(w.bodyUsedFlag(b)) })
	cl.Getter("body", func(c *Call) js.Value { b, _ := get(c); return w.bodyStreamValue(b) })
}

// ---------------------------------------------------------------------------
// Request

type request struct {
	method      string
	url         string
	headers     *headers
	hobj        *js.Object
	body        body
	mode        string
	credentials string
	cache       string
	redirect    string
	referrer    string // "client", "" or URL
	refPolicy   string
	integrity   string
	keepalive   bool
	signal      *AbortSignal
	duplex      string
	// destination, reload and history are set for FetchEvent.request
	// (sw_fetch.go)
	destination     string
	reload, history bool
}

var forbiddenMethods = map[string]bool{"CONNECT": true, "TRACE": true, "TRACK": true}

func normalizeMethodName(m string) string {
	switch u := strings.ToUpper(m); u {
	case "DELETE", "GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH":
		if u == "PATCH" {
			return m // PATCH is not normalized (Fetch Standard)
		}
		return u
	}
	return m
}

func enumMember(c *Call, o *js.Object, key string, allowed ...string) (string, bool) {
	v := c.Get(o, key)
	if v.IsUndefined() {
		return "", false
	}
	s := c.W.toStr(v)
	for _, a := range allowed {
		if s == a {
			return s, true
		}
	}
	c.TypeError("Failed to construct 'Request': Failed to read the '%s' property from 'RequestInit': The provided value '%s' is not a valid enum value of type Request%s.", key, s, strings.ToUpper(key[:1])+key[1:])
	return "", false
}

// buildRequest implements the Request constructor steps.
func (w *Window) buildRequest(c *Call, input, init js.Value) *request {
	r := &request{method: "GET", mode: "cors", credentials: "same-origin", cache: "default", redirect: "follow", referrer: "client"}
	var src *request
	if o := input.Object(); o != nil {
		if s, ok := o.Host().(*request); ok {
			src = s
		}
	}
	var fallbackSignal *AbortSignal
	if src != nil {
		cp := *src
		r = &cp
		r.headers = src.headers.clone()
		r.body = src.body
		fallbackSignal = src.signal
	} else {
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(w.toStr(input), base)
		if !ok {
			c.TypeError("Failed to construct 'Request': Failed to parse URL from %s", w.toStr(input))
		}
		if rec.IncludesCredentials() {
			c.TypeError("Failed to construct 'Request': Request cannot be constructed from a URL that includes credentials: %s", rec.String())
		}
		r.url = rec.String()
		r.headers = &headers{}
	}
	io := init.Object()
	if !init.IsNullish() && io == nil {
		c.TypeError("Failed to construct 'Request': The provided value is not of type 'RequestInit'.")
	}
	if io != nil && src != nil {
		// Request constructor, init not empty: a navigation request
		// becomes same-origin and loses its navigation flags
		if r.mode == "navigate" {
			r.mode = "same-origin"
		}
		r.reload, r.history = false, false
	}
	var initBody js.Value = js.Undefined
	hasInitHeaders := false
	var initHeaders js.Value
	if io != nil {
		if v := c.Get(io, "window"); !v.IsNullish() {
			c.TypeError("Failed to construct 'Request': 'window' must be null")
		}
		initBody = c.Get(io, "body")
		if s, ok := enumMember(c, io, "cache", "default", "no-store", "reload", "no-cache", "force-cache", "only-if-cached"); ok {
			r.cache = s
		}
		if s, ok := enumMember(c, io, "credentials", "omit", "same-origin", "include"); ok {
			r.credentials = s
		}
		if s, ok := enumMember(c, io, "duplex", "half"); ok {
			r.duplex = s
		}
		if v := c.Get(io, "headers"); !v.IsUndefined() {
			hasInitHeaders = true
			initHeaders = v
		}
		if v := c.Get(io, "integrity"); !v.IsUndefined() {
			r.integrity = w.toStr(v)
		}
		if v := c.Get(io, "keepalive"); !v.IsUndefined() {
			r.keepalive = c.RT.ToBoolean(v)
		}
		if v := c.Get(io, "method"); !v.IsUndefined() {
			m, ok := byteString(w.toStr(v))
			if !ok || !isToken(m) {
				c.TypeError("Failed to construct 'Request': '%s' is not a valid HTTP method.", w.toStr(v))
			}
			if forbiddenMethods[strings.ToUpper(m)] {
				c.TypeError("Failed to construct 'Request': '%s' HTTP method is unsupported.", m)
			}
			r.method = normalizeMethodName(m)
		}
		if s, ok := enumMember(c, io, "mode", "navigate", "same-origin", "no-cors", "cors"); ok {
			if s == "navigate" {
				c.TypeError("Failed to construct 'Request': Cannot construct a Request with a RequestInit whose mode member is set as 'navigate'.")
			}
			r.mode = s
		}
		if s, ok := enumMember(c, io, "redirect", "follow", "error", "manual"); ok {
			r.redirect = s
		}
		if v := c.Get(io, "referrer"); !v.IsUndefined() {
			s := w.toStr(v)
			if s == "" {
				r.referrer = ""
			} else {
				base, _ := parseURL(w.baseURL().String(), nil)
				rec, ok := parseURL(s, base)
				if !ok {
					c.TypeError("Failed to construct 'Request': Referrer '%s' is not a valid URL.", s)
				}
				ru, rerr := netload.ParseURL(rec.String())
				if rec.String() == "about:client" || rerr != nil || !origin.SameOriginURL(w.effOrigin(), ru) {
					r.referrer = "client"
				} else {
					r.referrer = rec.String()
				}
			}
		}
		if s, ok := enumMember(c, io, "referrerPolicy", "", "no-referrer", "no-referrer-when-downgrade", "same-origin", "origin", "strict-origin", "origin-when-cross-origin", "strict-origin-when-cross-origin", "unsafe-url"); ok {
			r.refPolicy = s
		}
		if v := c.Get(io, "signal"); !v.IsUndefined() {
			if v.IsNull() {
				fallbackSignal = nil
			} else {
				s, ok := w.abortSignalOf(v)
				if !ok {
					c.TypeError("Failed to construct 'Request': Failed to read the 'signal' property from 'RequestInit': Failed to convert value to 'AbortSignal'.")
				}
				fallbackSignal = s
			}
		}
	}
	if r.cache == "only-if-cached" && r.mode != "same-origin" {
		c.TypeError("Failed to construct 'Request': 'only-if-cached' can be set only with 'same-origin' mode")
	}
	// signal following the input/init signal
	sig := w.NewAbortSignal()
	if fallbackSignal != nil {
		if fallbackSignal.Aborted {
			sig.Abort(fallbackSignal.Reason)
		} else {
			fs := fallbackSignal
			fs.AddAlgorithm(func() { sig.Abort(fs.Reason) })
		}
	}
	r.signal = sig
	// headers
	if r.mode == "no-cors" {
		if !isSimpleMethod(r.method) {
			c.TypeError("Failed to construct 'Request': '%s' is unsupported in no-cors mode.", r.method)
		}
	}
	if hasInitHeaders || r.mode == "no-cors" {
		old := r.headers
		r.headers = &headers{guard: guardRequest}
		if r.mode == "no-cors" {
			r.headers.guard = guardRequestNoCORS
		}
		if hasInitHeaders {
			c.fillHeaders(r.headers, initHeaders)
		} else {
			for _, kv := range old.list {
				c.Check(r.headers.add(kv.name, kv.value))
			}
		}
	} else {
		r.headers.guard = guardRequest
	}
	// body
	if src != nil && w.bodyUnusable(&src.body) {
		c.TypeError("Failed to construct 'Request': Cannot construct a Request with a Request object that has already been used.")
	}
	inputBody := body{null: true}
	if src != nil {
		inputBody = body{data: src.body.data, null: src.body.null, stream: src.body.stream, streamOnly: src.body.streamOnly}
	}
	if (!initBody.IsNullish() || !inputBody.null) && (r.method == "GET" || r.method == "HEAD") {
		c.TypeError("Failed to construct 'Request': Request with GET/HEAD method cannot have body.")
	}
	if rsb := c.streamBodyArg(initBody); rsb != nil {
		if r.keepalive {
			c.TypeError("Failed to construct 'Request': keepalive cannot be set with a ReadableStream body")
		}
		if r.duplex == "" {
			c.TypeError("Failed to construct 'Request': The duplex member must be specified for a request with a streaming body")
		}
		r.body = body{stream: rsb, streamOnly: true}
	} else if !initBody.IsNullish() {
		data, ct := c.extractBody(initBody)
		r.body = body{data: data}
		if ct != "" && !r.headers.has("content-type") {
			c.Check(r.headers.add("Content-Type", ct))
		}
	} else {
		r.body = inputBody
		if src != nil && !src.body.null && initBody.IsUndefined() {
			src.body.used = true
		}
	}
	r.hobj = w.newHeadersObject(r.headers)
	return r
}

// ---------------------------------------------------------------------------
// Response

type response struct {
	nr   *netResponse
	body body
	hobj *js.Object
}

func (w *Window) newResponseObject(nr *netResponse, guard int) js.Value {
	if nr.header == nil {
		nr.header = &headers{}
	}
	nr.header.guard = guard
	r := &response{nr: nr, body: body{data: nr.body, null: nr.nullBody}}
	nr.body = nil // one reference: consuming the body can drop it (netbudget.go charges)
	r.hobj = w.newHeadersObject(nr.header)
	return w.rt.NewHostObject(w.classes["Response"].JS, r).Value()
}

func validReasonPhrase(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == '\t' || c >= 0x20 && c != 0x7f) {
			return false
		}
	}
	return true
}

// initResponse implements "initialize a response".
func (c *Call) initResponse(r *response, init js.Value, data []byte, ct string, hasBody bool) {
	status, statusText := 200, ""
	var hinit js.Value = js.Undefined
	if !init.IsNullish() {
		o := init.Object()
		if o == nil {
			c.TypeError("Failed to construct 'Response': The provided value is not of type 'ResponseInit'.")
		}
		if v := c.Get(o, "headers"); !v.IsUndefined() {
			hinit = v
		}
		if v := c.Get(o, "status"); !v.IsUndefined() {
			f := c.W.toNum(v)
			status = int(toUint32(f) & 0xffff)
		}
		if v := c.Get(o, "statusText"); !v.IsUndefined() {
			s, ok := byteString(c.W.toStr(v))
			if !ok {
				c.TypeError("Failed to construct 'Response': Invalid statusText")
			}
			statusText = s
		}
	}
	if status < 200 || status > 599 {
		c.RangeError("Failed to construct 'Response': The status provided (%d) is outside the range [200, 599].", status)
	}
	if !validReasonPhrase(statusText) {
		c.TypeError("Failed to construct 'Response': Invalid statusText")
	}
	r.nr.status, r.nr.statusText = status, statusText
	h := &headers{guard: guardResponse}
	c.fillHeaders(h, hinit)
	r.nr.header = h
	if hasBody {
		if isNullBodyStatus(status) {
			c.TypeError("Failed to construct 'Response': Response with null body status cannot have body")
		}
		r.body = body{data: data}
		if ct != "" && !h.has("content-type") {
			h.list = append(h.list, kvPair{"content-type", ct})
		}
	} else {
		r.body = body{null: true}
	}
	r.hobj = c.W.newHeadersObject(h)
}

func (w *Window) installFetch() {
	// Request
	rq := w.DefineClass("Request", "", func(c *Call) js.Value {
		c.Need(1)
		r := w.buildRequest(c, c.Arg(0), c.Arg(1))
		c.This.Object().SetHost(r)
		return js.Undefined
	}, 1)
	rh := func(c *Call) *request { return HostAs[*request](c) }
	rstr := func(f func(r *request) string) Fn { return func(c *Call) js.Value { return Str(f(rh(c))) } }
	rq.Getter("method", rstr(func(r *request) string { return r.method }))
	rq.Getter("url", rstr(func(r *request) string { return r.url }))
	rq.Getter("headers", func(c *Call) js.Value { return rh(c).hobj.Value() })
	rq.Getter("destination", rstr(func(r *request) string { return r.destination }))
	rq.Getter("referrer", rstr(func(r *request) string {
		if r.referrer == "client" {
			return "about:client"
		}
		return r.referrer
	}))
	rq.Getter("referrerPolicy", rstr(func(r *request) string { return r.refPolicy }))
	rq.Getter("mode", rstr(func(r *request) string { return r.mode }))
	rq.Getter("credentials", rstr(func(r *request) string { return r.credentials }))
	rq.Getter("cache", rstr(func(r *request) string { return r.cache }))
	rq.Getter("redirect", rstr(func(r *request) string { return r.redirect }))
	rq.Getter("integrity", rstr(func(r *request) string { return r.integrity }))
	rq.Getter("keepalive", func(c *Call) js.Value { return Bool(rh(c).keepalive) })
	rq.Getter("isReloadNavigation", func(c *Call) js.Value { return Bool(rh(c).reload) })
	rq.Getter("isHistoryNavigation", func(c *Call) js.Value { return Bool(rh(c).history) })
	rq.Getter("signal", func(c *Call) js.Value { return rh(c).signal.obj.Value() })
	rq.Getter("duplex", rstr(func(r *request) string { return "half" }))
	rq.Method("clone", 0, func(c *Call) js.Value {
		r := rh(c)
		if w.bodyUnusable(&r.body) {
			c.TypeError("Failed to execute 'clone' on 'Request': Request body is already used")
		}
		cp := *r
		cp.body = w.cloneBody(&r.body)
		cp.headers = r.headers.clone()
		cp.hobj = w.newHeadersObject(cp.headers)
		sig := w.NewAbortSignal()
		if r.signal.Aborted {
			sig.Abort(r.signal.Reason)
		} else {
			src := r.signal
			src.AddAlgorithm(func() { sig.Abort(src.Reason) })
		}
		cp.signal = sig
		return w.rt.NewHostObject(w.classes["Request"].JS, &cp).Value()
	})
	w.bodyMixin(rq, func(c *Call) (*body, *headers) { r := rh(c); return &r.body, r.headers })

	// Response
	rs := w.DefineClass("Response", "", func(c *Call) js.Value {
		r := &response{nr: &netResponse{typ: "default"}}
		var data []byte
		ct := ""
		hasBody := !c.Arg(0).IsNullish()
		rsb := c.streamBodyArg(c.Arg(0))
		if hasBody && rsb == nil {
			data, ct = c.extractBody(c.Arg(0))
		}
		c.initResponse(r, c.Arg(1), data, ct, hasBody)
		if rsb != nil {
			r.body.stream, r.body.streamOnly = rsb, true
		}
		c.This.Object().SetHost(r)
		return js.Undefined
	}, 0)
	sh := func(c *Call) *response { return HostAs[*response](c) }
	rs.Getter("type", func(c *Call) js.Value { return Str(sh(c).nr.typ) })
	rs.Getter("url", func(c *Call) js.Value { return Str(sh(c).nr.url) })
	rs.Getter("redirected", func(c *Call) js.Value { return Bool(sh(c).nr.redirected) })
	rs.Getter("status", func(c *Call) js.Value { return Int(sh(c).nr.status) })
	rs.Getter("ok", func(c *Call) js.Value { s := sh(c).nr.status; return Bool(s >= 200 && s <= 299) })
	rs.Getter("statusText", func(c *Call) js.Value { return Str(latin1([]byte(sh(c).nr.statusText))) })
	rs.Getter("headers", func(c *Call) js.Value { return sh(c).hobj.Value() })
	rs.Method("clone", 0, func(c *Call) js.Value {
		r := sh(c)
		if w.bodyUnusable(&r.body) {
			c.TypeError("Failed to execute 'clone' on 'Response': Response body is already used")
		}
		nr := *r.nr
		nr.header = r.nr.header.clone()
		cp := &response{nr: &nr, body: w.cloneBody(&r.body)}
		cp.hobj = w.newHeadersObject(nr.header)
		return w.rt.NewHostObject(w.classes["Response"].JS, cp).Value()
	})
	w.bodyMixin(rs, func(c *Call) (*body, *headers) { r := sh(c); return &r.body, r.nr.header })
	rs.Static("error", 0, func(c *Call) js.Value {
		return w.newResponseObject(&netResponse{typ: "error", nullBody: true}, guardImmutable)
	})
	rs.Static("redirect", 1, func(c *Call) js.Value {
		c.Need(1)
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(c.Str(0), base)
		if !ok {
			c.TypeError("Failed to execute 'redirect' on 'Response': Invalid URL")
		}
		status := 302
		if c.Has(1) {
			status = int(c.ULong(1) & 0xffff)
		}
		if !isRedirectStatus(status) {
			c.RangeError("Failed to execute 'redirect' on 'Response': Invalid status code")
		}
		h := &headers{list: []kvPair{{"location", rec.String()}}}
		return w.newResponseObject(&netResponse{typ: "default", status: status, header: h, nullBody: true}, guardImmutable)
	})
	rs.Static("json", 1, func(c *Call) js.Value {
		s, err := c.RT.JSONStringify(c.Arg(0))
		c.Check(err)
		if s == "" && (c.Arg(0).IsUndefined() || c.Arg(0).IsCallable() || c.Arg(0).IsSymbol()) {
			c.TypeError("Failed to execute 'json' on 'Response': The data is not JSON serializable")
		}
		r := &response{nr: &netResponse{typ: "default"}}
		c.initResponse(r, c.Arg(1), []byte(s), "application/json", true)
		return w.rt.NewHostObject(w.classes["Response"].JS, r).Value()
	})

	// fetch()
	w.classes["Window"].PromiseMethod("fetch", 1, func(c *Call) js.Value {
		// Argument errors reject the returned promise instead of throwing.
		var r *request
		var argErr error
		func() {
			defer func() {
				if x := recover(); x != nil {
					ts, ok := x.(throwSignal)
					if !ok {
						panic(x)
					}
					argErr = ts.err
				}
			}()
			r = w.buildRequest(c, c.Arg(0), c.Arg(1))
		}()
		if argErr != nil {
			return w.RejectedPromise(argErr)
		}
		return w.startFetch(r)
	})
}

// startFetch runs the fetch of r and returns the response promise.
func (w *Window) startFetch(r *request) js.Value {
	if w.scr != nil && !r.signal.Aborted {
		if p, blocked := w.scriptletPreventFetch(r); blocked {
			return p
		}
	}
	p, resolve, reject := w.NewPromise()
	if r.signal.Aborted {
		reject(r.signal.Reason)
		return p.Value()
	}
	u, err := netload.ParseURL(r.url)
	if err != nil {
		reject(w.ErrorValue(TypeErr("Failed to fetch")))
		return p.Value()
	}
	// CSP (csp.go): upgrade-insecure-requests, then connect-src
	u = w.cspUpgrade(u)
	if !w.cspAllowsRequest(csp.ConnectSrc, u) {
		w.consoleOut("error", "Fetch API cannot load "+cspConsoleURL(u)+". Refused to connect because it violates the document's Content Security Policy.")
		reject(w.ErrorValue(TypeErr("Failed to fetch")))
		return p.Value()
	}
	docURL, org := w.netContext()
	nr := &netRequest{
		url: u, method: r.method, header: r.headers.toHTTP(), mode: r.mode, credentials: r.credentials,
		cache: r.cache, redirect: r.redirect, referrer: w.clientReferrer(r.referrer), refPolicy: w.refPolicyOr(r.refPolicy), // referrer.go
		docURL: docURL, origin: org.Serialize(), org: org, topURL: w.topDocURL(), loader: w.host.Loader(),
		space: w.addrSpace(), crossSite: w.crossSiteAncestor(), blobClient: w.blobClient(),
		coi: w.coiFetch(), // coi.go
	}
	if r.integrity != "" { // Subresource Integrity (sri.go)
		nr.integrity = r.integrity
		nr.sriLog = func(m string) { w.Post("networking", func() { w.consoleOut("error", m) }) }
	}
	w.cspNetRequest(nr)
	w.swNetRequest(nr, "") // sw_fetch.go: through the controlling service worker
	if !r.body.null {
		if r.body.streamOnly {
			return w.fetchStreamBody(r) // reads the stream, then fetches
		}
		nr.body = r.body.data
		r.body.used = true
		if r.body.stream != nil {
			w.streams().lockConsumed(r.body.stream)
		}
	}
	var plan *fetchResponsePlan
	if w.scr != nil {
		plan = w.matchFetchResponseRules(r)
		if plan != nil {
			nr.bufferBody = true
		}
	}
	w.startFetchLive(r, nr, plan, resolve, reject) // fetch_live.go: resolves at the headers
	return p.Value()
}

// Package netload loads resources for the browser: http(s) via net/http
// (pure-Go TLS), file:, data:, about:blank and registered schemes (e.g.
// blob: from webapi). It handles redirects, cookies, an in-memory HTTP
// cache, Content-Encoding with decompression-bomb protection, MIME
// sniffing, charset sniffing/decoding and WHATWG-style URL parsing. It
// also enforces HSTS (preload list + Strict-Transport-Security) and the
// Mixed Content rules for requests made by https documents.
//
// All input from the network is treated as hostile: every body, header,
// URL and label is size-capped before buffering, and malformed input
// yields errors, never panics.
package netload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Defaults.
const (
	DefaultMaxBodySize     = 50 << 20
	DefaultMaxImageSize    = 32 << 20
	DefaultMaxScriptSize   = 16 << 20
	DefaultMaxRedirects    = 20
	DefaultTimeout         = 60 * time.Second
	DefaultAcceptLanguage  = "en-US,en;q=0.9" // default; the GUI follows the OS locale (locale.go)
	maxResponseHeaderBytes = 256 << 10
	dialTimeout            = 15 * time.Second
	tlsHandshakeTimeout    = 15 * time.Second
	responseHeaderTimeout  = 30 * time.Second
	idleConnTimeout        = 90 * time.Second
	// http2MaxReadFrame is the SETTINGS_MAX_FRAME_SIZE we advertise.
	// net/http would advertise 1 MiB, and its framer keeps a read buffer
	// of the largest frame a connection has carried for as long as the
	// connection lives: up to 1 MiB per idle connection to a server
	// that fills its frames (356 KB on average over the 31 connections
	// of a ten-tab session against such a server). 64 KiB bounds that
	// and downloads as fast over loopback (0.5 GB/s and more; the
	// protocol's default of 16 KiB, which Chromium and Firefox keep, is
	// about a tenth slower there against a server that fills frames).
	http2MaxReadFrame = 64 << 10
)

// DefaultUserAgent is Firefox's UA string for the host OS followed by
// the product token (clienthints.go); Firefox for Android's in the
// Android app (mobileua.go).
var DefaultUserAgent = defaultUserAgent()

// Destination is the Fetch request destination; it selects Accept
// headers and size limits.
type Destination int

const (
	DestEmpty    Destination = iota // fetch() / XMLHttpRequest
	DestDocument                    // top-level navigation
	DestIframe                      // nested navigation
	DestStyle
	DestScript
	DestImage
	DestFont
	DestMedia
	DestObject
)

func (d Destination) String() string {
	switch d {
	case DestDocument:
		return "document"
	case DestIframe:
		return "iframe"
	case DestStyle:
		return "style"
	case DestScript:
		return "script"
	case DestImage:
		return "image"
	case DestFont:
		return "font"
	case DestMedia:
		return "media"
	case DestObject:
		return "object"
	}
	return "empty"
}

func (d Destination) isNavigation() bool { return d == DestDocument || d == DestIframe }

// CacheMode is the Fetch request cache mode.
type CacheMode int

const (
	CacheDefault CacheMode = iota
	CacheNoStore
	CacheReload
	CacheNoCache
	CacheForceCache
	CacheOnlyIfCached
)

// CredentialsMode controls cookies (Fetch credentials mode).
type CredentialsMode int

const (
	CredentialsInclude    CredentialsMode = iota // send/store cookies (default)
	CredentialsSameOrigin                        // only for same-origin requests
	CredentialsOmit                              // never
)

// RedirectMode is the Fetch redirect mode.
type RedirectMode int

const (
	RedirectFollow RedirectMode = iota
	RedirectError
	RedirectManual // return the 3xx response itself
)

// Request describes a resource load.
type Request struct {
	URL        *url.URL
	Method     string // default GET
	FormSubmit bool   // document navigation from a form, for password save offers
	Header     http.Header
	Body       []byte
	Dest       Destination

	// Initiator is the URL of the document that started the request; nil
	// means a browser-initiated navigation (typed URL, command line).
	// It drives the file: policy, the default referrer, credentials
	// same-origin checks and SameSite.
	Initiator *url.URL
	// TopLevel is the top-level document URL ("site for cookies") for
	// subresource and iframe loads; if nil, Initiator is used. It is
	// ignored for DestDocument (a top-level navigation is judged against
	// its Initiator).
	TopLevel *url.URL
	// Referrer overrides the referrer URL (default: Initiator).
	// NoReferrer suppresses it.
	Referrer       *url.URL
	NoReferrer     bool
	ReferrerPolicy string

	Cache       CacheMode
	Credentials CredentialsMode
	Redirect    RedirectMode
	// MaxBodySize overrides the loader's per-destination limit if > 0.
	MaxBodySize int64
	// InitiatorAddressSpace is the IP address space of the initiating
	// document, if the caller knows it. Unknown means: derived from the
	// initiator URL (localnet.go, Loader.HostAddressSpace).
	InitiatorAddressSpace AddressSpace
	// Download marks a request of the download manager (download.go): no
	// overall fetch timeout (the caller detects stalls), the HTTP cache
	// is neither read nor written, "Accept-Encoding: identity" (so that
	// Content-Length and a Range header refer to the file's bytes), a
	// streamed body the network cut short ends with io.ErrUnexpectedEOF,
	// and the body limit is MaxBodySize (set it).
	Download bool
	// Live marks a body consumed incrementally for as long as it lasts
	// (fetch() response streams, EventSource; live.go): FetchStream
	// returns as soon as the final response's headers are in (no sniff
	// prefix), the fetch timeout covers only the wait for them, and a
	// body the network cut short ends with io.ErrUnexpectedEOF. The
	// streamed body is bounded only by MaxBodySize if set (the
	// destination's default limit, sized for buffered bodies, does not
	// apply: the caller bounds what it keeps); bodies read whole
	// (nested codings, cache hits) keep the normal limit. Ignored by
	// Fetch.
	Live bool
	// UpgradeHTTP, if set, is asked for each http hop of the fetch that
	// HTTPSOnlyExempt does not exempt: true upgrades it to https, and a
	// failure of the upgraded hop is an *HTTPSOnlyError (httpsonly.go;
	// HTTPS-Only mode for navigations).
	UpgradeHTTP func(u *url.URL) bool
	// CheckRedirect, if set, is called before a redirect is followed:
	// after netload's own checks of the Location (scheme, credentials,
	// redirect count) and before the next hop reaches the content
	// blocker, Mixed Content, HSTS or the network. A non-nil error ends
	// the fetch with that error, returned as is (the redirect response is
	// discarded). Used for CSP per hop (Chromium checks every redirect
	// before following it); also suited to CORS/SRI per hop. Called on
	// the fetching goroutine.
	CheckRedirect func(h *RedirectHop) error
	// CrossSiteAncestor: the initiating document, or one of its
	// ancestor frames, is cross-site with the top-level site, or its
	// origin is opaque (sandboxed without allow-same-origin): the request
	// is cross-site for SameSite cookies, HTTP auth and the cache/network
	// partition, whatever its Initiator URL (about:srcdoc and about:blank
	// documents of a cross-site frame, A>B>A nesting; isolation.go).
	CrossSiteAncestor bool
	// MixedContext, if set, is the real document context the Mixed
	// Content rules judge the request by (mixed.go) when Initiator or
	// TopLevel is a stand-in for an opaque document's (a tab-process
	// broker passes about:blank there, for SameSite, Sec-Fetch-Site
	// and the cache partition): the committed URLs, as the engine
	// inside the tab would pass. nil: judge by Initiator and TopLevel.
	MixedContext *MixedContext
	// Earlier: the URLs of the redirect hops a caller that follows
	// redirects itself (RedirectManual, internal/secfetch) already
	// fetched for this request, oldest first. They count as earlier hops
	// of this fetch for Sec-Fetch-Site, SameSite cookies, HTTP auth and
	// the cache partition, so an A -> B -> A chain stays cross-site.
	Earlier []*url.URL

	crossSiteChain   bool       // an earlier hop of this fetch was cross-site (isolation.go)
	crossOriginChain bool       // an earlier hop of this fetch was cross-origin to Initiator
	stream           bool       // FetchStream (stream.go)
	auth             *authState // HTTP authentication of this Fetch (httpauth_fetch.go)
}

// RedirectHop describes a redirect about to be followed
// (Request.CheckRedirect). Read-only for the callee.
type RedirectHop struct {
	From   *url.URL    // the URL that answered with the redirect
	URL    *url.URL    // the resolved Location (no fragment, no credentials), before the next hop's blocker, Mixed Content, HSTS and HTTPS-Only steps
	Status int         // 301, 302, 303, 307 or 308
	Header http.Header // the redirect response's headers
	Method string      // the next hop's method (POST becomes GET after 301/302/303)
	Index  int         // 1 for the first redirect of the fetch
	// ReferrerPolicy is the policy for the next hop (after a
	// Referrer-Policy header on this response).
	ReferrerPolicy string
}

// Response is a loaded resource. Non-2xx HTTP statuses are returned as
// responses, not errors.
type Response struct {
	WidgetInvalidated <-chan struct{} `json:"-"` // local app file or approval changed
	Client            uint64

	CertificateChain CertificateChain

	gallery    *LocalGallery
	URL        *url.URL   // final URL (after redirects)
	URLList    []*url.URL // every URL fetched, in order
	Status     int
	StatusText string
	Header     http.Header
	Body       []byte
	// ContentType is the computed MIME type essence after sniffing, e.g.
	// "text/html"; Charset is the charset parameter of the Content-Type
	// header ("" if absent or if sniffing changed the type).
	ContentType string
	Charset     string
	MIMEType    MIMEType
	Redirected  bool
	FromCache   bool
	NoSniff     bool
	// Proto is the protocol of the final response ("HTTP/2.0",
	// "HTTP/1.1"); empty for cached and non-HTTP responses.
	Proto string
	// AddressSpace is the IP address space of the server that sent the
	// final response (http(s): the address connected to, also recorded
	// with cache entries; file: loopback). Unknown when it went through a
	// proxy, for data:/about: and other schemes, and for entries loaded
	// from a CacheStore. Callers store it with the document and pass it
	// as Request.InitiatorAddressSpace for the document's requests.
	AddressSpace AddressSpace
	// Method is the method of the final HTTP request: a 301/302 redirect
	// of a POST and a 303 redirect turn it into "GET". Empty for
	// non-HTTP responses.
	Method string
	// Referrer is the Referer header value the final request carried
	// ("" for none), after the referrer policy of every redirect hop
	// (referrer.go): a navigated document's document.referrer. For data:
	// URLs it is the value an HTTP request would have carried.
	Referrer string

	stream *Stream // the rest of the body (FetchStream)
}

// OK reports a 2xx status.
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// ContentTypeHeader returns the effective Content-Type header value across
// all Content-Type headers per Fetch's "extract a MIME type", without letting
// an oversized earlier header truncate a later one.
func (r *Response) ContentTypeHeader() string {
	if r == nil {
		return ""
	}
	return contentTypeHeader(r.Header)
}

func contentTypeHeader(h http.Header) string {
	if h == nil {
		return ""
	}
	vals := h.Values("Content-Type")
	if len(vals) == 0 {
		return ""
	}
	if len(vals) == 1 {
		return vals[0]
	}
	mt, ok := ExtractMIMEType(vals)
	if !ok {
		return ""
	}
	if s := mt.String(); len(s) <= maxMIMELen {
		return s
	}
	// Keep essence and charset within maxMIMELen if parameter quoting expanded it.
	slim := MIMEType{Type: mt.Type, Subtype: mt.Subtype}
	if cs := mt.Param("charset"); cs != "" {
		slim.Params = []MIMEParam{{Name: "charset", Value: cs}}
	}
	return slim.String()
}

// finishType computes ContentType/Charset/MIMEType from headers + body.
func (r *Response) finishType() {
	r.NoSniff = strings.EqualFold(trimHTTPWhitespace(firstToken(r.Header.Get("X-Content-Type-Options"))), "nosniff")
	computed := SniffMIMEValues(r.Header.Values("Content-Type"), r.NoSniff, r.Body)
	mt, ok := ParseMIMEType(computed)
	if !ok {
		mt = MIMEType{Type: "application", Subtype: "octet-stream"}
	}
	r.MIMEType = mt
	r.ContentType = mt.Essence()
	r.Charset = strings.ToLower(mt.Param("charset"))
}

func firstToken(s string) string {
	if i := strings.IndexByte(s, ','); i >= 0 {
		return s[:i]
	}
	return s
}

// Text decodes the body to a string: HTML via DecodeHTML (encoding
// sniffing), CSS via the CSS rules, other types via the charset parameter
// (default UTF-8). A BOM always wins.
func (r *Response) Text() (string, error) {
	switch {
	case r.ContentType == "text/html":
		return DecodeHTML(r.Body, contentTypeHeader(r.Header))
	case r.ContentType == "text/css":
		return DecodeCSS(r.Body, r.Charset, "")
	}
	if r.Charset != "" {
		if s, err := DecodeText(r.Body, r.Charset); err == nil {
			return s, nil
		}
	}
	return DecodeText(r.Body, "")
}

// SchemeHandler loads a URL of a registered scheme.
type SchemeHandler func(ctx context.Context, req *Request) (*Response, error)

var (
	globalSchemesMu sync.RWMutex
	globalSchemes   = map[string]SchemeHandler{}
)

// RegisterScheme registers a handler for a URL scheme for all loaders
// (e.g. "blob" from webapi). Built-in schemes cannot be overridden.
func RegisterScheme(name string, h SchemeHandler) {
	globalSchemesMu.Lock()
	defer globalSchemesMu.Unlock()
	globalSchemes[strings.ToLower(name)] = h
}

// Errors.
var (
	ErrTooManyRedirects  = errors.New("netload: too many redirects")
	ErrRedirect          = errors.New("netload: redirect not allowed (redirect mode error)")
	ErrBadRedirect       = errors.New("netload: redirect to disallowed scheme or invalid URL")
	ErrUnsupportedScheme = errors.New("netload: unsupported URL scheme")
	ErrCredentialsInURL  = errors.New("netload: subresource URL with embedded credentials")
	ErrNotCached         = errors.New("netload: not in cache (only-if-cached)")
	ErrNilURL            = errors.New("netload: request without URL")
	ErrBadMethod         = errors.New("netload: invalid request method")
)

// Loader fetches resources. The zero value is usable (no cookies, no
// cache); NewLoader returns one with a cookie jar and cache. Fields must
// not be changed after the first Fetch. All methods are goroutine-safe.
type Loader struct {
	// InlineOnly confines this loader to inline data and blob resources.
	InlineOnly bool
	Remote     RemoteNet

	// Widgets looks up installed widgets for the widget policy
	// (widget.go, docs/widgets.md). Nil: every widget gets the offline
	// rules. The policy itself always runs.
	Widgets WidgetLookup

	// Client performs HTTP requests. If nil a hardened client is built
	// (TLS >= 1.2, staged timeouts, 256 KiB header cap). A supplied
	// client is copied with redirects and its Jar disabled (the loader
	// handles both).
	Client *http.Client
	// Jar stores cookies; *CookieJar gets full SameSite/HttpOnly
	// semantics, other jars the plain http.CookieJar interface.
	Jar   http.CookieJar
	Cache *Cache
	// HSTS upgrades http requests to known HSTS hosts before connecting
	// and learns Strict-Transport-Security headers. nil disables HSTS.
	HSTS *HSTS
	// AllowMixedContent disables the Mixed Content checks (see
	// MixedContentPolicy), which are otherwise applied to every request
	// and redirect hop.
	AllowMixedContent bool

	// GPC, if set, is asked for every http(s) request: true sends the
	// Global Privacy Control header "Sec-GPC: 1". Goroutine-safe and cheap
	// (the profile reads its prefs, so a change applies to the next
	// request).
	GPC func() bool

	UserAgent      string
	AcceptLanguage string
	// MaxBodySize caps every body (default 50 MiB); images are further
	// capped at 32 MiB and scripts/styles at 16 MiB.
	MaxBodySize  int64
	MaxRedirects int
	// Timeout bounds a whole Fetch including redirects and body
	// (default 60s).
	Timeout time.Duration

	// FilePolicy decides whether a request may load a file: URL. If nil,
	// file: is allowed for browser-initiated loads (Initiator nil) and
	// for subresources and frames of file: documents, but never for
	// their fetch()/XHR (DestEmpty): every file: document has its own
	// opaque origin, as in Chrome. ProtectedPaths and the system
	// directories are refused to page-initiated loads either way
	// (filepolicy.go).
	FilePolicy func(req *Request) bool
	// ProtectedPaths are directories (and their contents) that pages may
	// never load as file: URLs, after symlink resolution: the browser
	// profile directory (profile.ConfigureLoader adds it). The default
	// profile location, /proc, /sys and /dev are always protected.
	ProtectedPaths []string

	// AllowPrivateNetwork disables local network protection: pages on
	// public addresses may then reach private and loopback addresses
	// (test harnesses with loopback servers and public-looking document
	// URLs). Bad ports and cloud metadata stay blocked.
	AllowPrivateNetwork bool
	localDevices        atomic.Pointer[func(initiator, top *url.URL) bool]
	// StrictEgress holds every request to the rules of a public page,
	// whatever its initiator: browser-initiated navigations (a headless
	// or MCP operator's URL) and their redirects can then reach neither
	// loopback, private and link-local addresses nor cloud metadata,
	// checked against the resolved addresses at connect time, and file:
	// URLs are refused. It overrides AllowPrivateNetwork and FilePolicy.
	// SetStrictEgress turns it on for every Loader (EMBED-02).
	StrictEgress bool
	// LookupIP, if set, replaces the system resolver for connections
	// made by the default transport (tests, custom DNS). Every address
	// it returns is still checked when connecting.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
	// Net holds the DNS cache and the TLS session cache (netstate.go),
	// shared by the loaders of a profile. If nil the loader gets its
	// own, with TLS session resumption. Not used with a supplied Client.
	Net *NetworkState
	// Blocker, if set, may refuse requests before they are dialled
	// (content blocking, blocker.go): they fail with ErrBlockedByClient.
	Blocker Blocker
	// Observer, if set, sees every Fetch and its outcome (developer
	// tooling: the MCP server's network panel; observer.go).
	Observer Observer
	// Auth holds the session's HTTP authentication credentials
	// (httpauth_cache.go); loaders sharing one share the sign-ins. nil:
	// the loader makes its own.
	Auth *AuthCache
	// AuthPrompt asks the user for HTTP authentication credentials when
	// the request context carries no prompter (WithAuthPrompter). nil:
	// challenges that need the user fail with their 401 response.
	AuthPrompt AuthPrompter
	// PrepareClearSiteData stops affected contexts before any deletion.
	// The returned function schedules reloads after clearing completes.
	PrepareClearSiteData func(*url.URL, ClearSiteData) (func(), error)
	// OnClearSiteData, if set, is invoked when a potentially trustworthy
	// HTTP(S) response carries a valid Clear-Site-Data header (W3C Clear
	// Site Data). Cookies and HTTP cache are cleared directly by the
	// loader; the callback clears origin storage and execution state.
	OnClearSiteData func(u *url.URL, d ClearSiteData)

	once     sync.Once
	authOnce sync.Once
	client   *http.Client // a supplied Client (no address checks)
	pools    poolSet      // connection pools by partition and class (pools.go)
	spaces   hostSpaces
	mux      muxHosts      // origins seen speaking HTTP/2 (connhints.go)
	acceptCH acceptCHStore // Accept-CH lists of origins (acceptch.go)
	schemes  sync.Map      // string -> SchemeHandler

	preflights PreflightCache // without a NetworkState (supplied Client; isolation.go)
}

// NewLoader returns a Loader with a CookieJar, a 64 MiB Cache and an HSTS
// store (built-in preload list, memory only). Use package profile for
// persistent state.
func NewLoader() *Loader {
	return &Loader{Jar: NewCookieJar(), Cache: NewCache(0), HSTS: NewHSTS()}
}

// NewTransport returns the hardened HTTP transport used by default. It
// dials with DialContext: names resolve with the default network state's
// resolver (browsernet.go), never around secure DNS.
func NewTransport() *http.Transport {
	return &http.Transport{
		Proxy:                  http.ProxyFromEnvironment,
		DialContext:            DialContext,
		TLSClientConfig:        NewTLSConfig(), // tlsconfig.go
		TLSHandshakeTimeout:    tlsHandshakeTimeout,
		ResponseHeaderTimeout:  responseHeaderTimeout,
		ExpectContinueTimeout:  time.Second,
		IdleConnTimeout:        idleConnTimeout,
		MaxIdleConns:           100,
		MaxIdleConnsPerHost:    6,
		MaxResponseHeaderBytes: maxResponseHeaderBytes,
		DisableCompression:     true, // we decode Content-Encoding ourselves (with limits)
		ForceAttemptHTTP2:      true,
		HTTP2:                  &http.HTTP2Config{MaxReadFrameSize: http2MaxReadFrame},
	}
}

func (l *Loader) init() {
	l.once.Do(func() {
		noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		if l.Client != nil {
			c := *l.Client
			c.Jar = nil
			c.CheckRedirect = noRedirect
			l.client = &c
			return
		}
		if l.Net == nil {
			l.Net = newNetworkState(true, true)
		}
		l.Net.register(l)
		l.pools.newPool = l.newPool
		l.pools.limits.relieve = l.pools.relieve
	})
}

// RegisterScheme registers a scheme handler on this loader only.
func (l *Loader) RegisterScheme(name string, h SchemeHandler) {
	l.schemes.Store(strings.ToLower(name), h)
}

func (l *Loader) userAgent() string {
	if l.UserAgent != "" {
		return l.UserAgent
	}
	return DefaultUserAgent
}

func (l *Loader) maxRedirects() int {
	if l.MaxRedirects > 0 {
		return l.MaxRedirects
	}
	return DefaultMaxRedirects
}

// bodyLimit returns the size cap for a request.
func (l *Loader) bodyLimit(req *Request) int64 {
	if req.MaxBodySize > 0 {
		return req.MaxBodySize
	}
	limit := l.MaxBodySize
	if limit <= 0 {
		limit = DefaultMaxBodySize
	}
	switch req.Dest {
	case DestImage:
		limit = min(limit, DefaultMaxImageSize)
	case DestScript, DestStyle:
		limit = min(limit, DefaultMaxScriptSize)
	}
	return limit
}

func (l *Loader) fileAllowed(req *Request) bool {
	if l.FilePolicy != nil {
		return l.FilePolicy(req)
	}
	if req.Initiator == nil {
		return true
	}
	// file: documents have opaque, per-document origins: they may embed
	// other files (img, script, style, frames: cross-origin, so tainted
	// or muted) but never read them with fetch()/XHR.
	return strings.EqualFold(req.Initiator.Scheme, "file") && req.Dest != DestEmpty
}

var ErrInlineOnly = errors.New("HTML preview: external resources are disabled")

// Fetch loads req. It is safe for concurrent use; cancel ctx to abort.
func (l *Loader) Fetch(ctx context.Context, req Request) (*Response, error) {
	if l.InlineOnly && (req.URL == nil || req.URL.Scheme != "data" && req.URL.Scheme != "blob") {
		return nil, ErrInlineOnly
	}
	if l.Remote != nil && remoteURL(req.URL) {
		// The broker enforces the widget policy from its own records;
		// the tab checks too, so a widget never even asks (widget.go).
		if err := l.checkWidget(req.Initiator, req.TopLevel, req.URL, req.Dest, false); err != nil {
			return nil, err
		}
		return l.Remote.Fetch(ctx, &req)
	}
	if l.Observer != nil {
		return l.observedFetch(ctx, req) // observer.go
	}
	return l.fetch(ctx, req)
}

func (l *Loader) fetch(ctx context.Context, req Request) (*Response, error) {
	l.init()
	if req.URL == nil {
		return nil, ErrNilURL
	}
	if err := l.checkWidget(req.Initiator, req.TopLevel, req.URL, req.Dest, false); err != nil {
		return nil, err // widget.go
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	if !isToken(req.Method) {
		return nil, ErrBadMethod
	}
	req.Method = normalizeMethod(req.Method)
	switch strings.ToUpper(req.Method) {
	case "CONNECT", "TRACE", "TRACK":
		// Fetch "forbidden methods": CONNECT would turn the response into
		// a raw tunnel, TRACE/TRACK reflect credentials.
		return nil, ErrBadMethod
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	scheme := strings.ToLower(req.URL.Scheme)
	var cancel context.CancelFunc
	var ft *fetchTimer // a navigation stream may become a download (download.go)
	parent := ctx      // without the fetch timeout (HTTP authentication prompts)
	switch {
	case req.Download:
		ctx, cancel = context.WithCancel(ctx)
	default:
		ctx, cancel, ft = newFetchTimer(ctx, timeout)
	}
	streaming := false
	defer func() {
		if !streaming {
			cancel()
		}
	}()
	limit := l.bodyLimit(&req)
	switch scheme {
	case "http", "https":
		l.authBegin(parent, &req) // httpauth_fetch.go
		resp, err := l.fetchHTTP(ctx, &req, limit)
		if err == nil && req.auth.pending != nil {
			// credentials wanted: ask without the fetch timeout running,
			// then start over with a fresh one
			cancel()
			ft.stop()
			return l.authPromptRetry(&req, resp)
		}
		if resp != nil && resp.stream != nil {
			// the timeout keeps running until the stream is closed
			resp.stream.cancel, streaming = cancel, true
			resp.stream.ft = ft
			resp.stream.strictEOF = req.Download || req.Live
			if req.Live && !resp.stream.liveHeadersIn() {
				return nil, ErrTimeout
			}
			if req.Dest == DestMedia && !req.Live && !req.Download {
				// Progressive media streams use an idle timeout so long
				// downloads are not cut off while bytes keep arriving.
				resp.stream.idleTimeout = timeout
				ft.reset(timeout)
			}
		}
		return resp, ft.timeoutErr(err)
	case "data":
		d, err := decodeDataURLContext(ctx, req.URL, limit)
		if err != nil {
			return nil, err
		}
		resp := &Response{URL: req.URL, URLList: []*url.URL{req.URL}, Status: 200, StatusText: "OK",
			Header: http.Header{"Content-Type": {d.MIMEType.String()}}, Body: d.Data, Referrer: RequestReferrer(&req, req.URL)}
		resp.finishType()
		// data: URLs carry an authoritative type; don't let sniffing
		// rewrite it except for the unknown types.
		return resp, nil
	case "file":
		if l.strictEgress() {
			return nil, fmt.Errorf("%w (strict egress)", ErrFileNotAllowed)
		}
		if !l.fileAllowed(&req) {
			return nil, ErrFileNotAllowed
		}
		resp, err := l.fetchFile(ctx, &req, limit)
		if resp != nil {
			resp.URLList = []*url.URL{resp.URL}
		}
		return resp, err
	case "about":
		if strings.EqualFold(req.URL.Opaque, "blank") || (req.URL.Opaque == "" && strings.EqualFold(req.URL.Path, "blank")) {
			resp := &Response{URL: req.URL, URLList: []*url.URL{req.URL}, Status: 200, StatusText: "OK",
				Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}}
			resp.finishType()
			return resp, nil
		}
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedScheme, req.URL.String())
	}
	if h, ok := l.schemes.Load(scheme); ok {
		return h.(SchemeHandler)(ctx, &req)
	}
	globalSchemesMu.RLock()
	h := globalSchemes[scheme]
	globalSchemesMu.RUnlock()
	if h != nil {
		return h(ctx, &req)
	}
	return nil, fmt.Errorf("%w: %q", ErrUnsupportedScheme, scheme)
}

func normalizeMethod(m string) string {
	switch u := strings.ToUpper(m); u {
	case "DELETE", "GET", "HEAD", "OPTIONS", "POST", "PUT":
		return u
	}
	return m
}

// Result is the outcome of FetchAsync.
type Result struct {
	Response *Response
	Err      error
}

// FetchAsync starts Fetch in a goroutine; the channel receives exactly
// one Result and is then closed.
func (l *Loader) FetchAsync(ctx context.Context, req Request) <-chan Result {
	ch := make(chan Result, 1)
	go func() {
		defer close(ch)
		resp, err := l.Fetch(ctx, req)
		ch <- Result{resp, err}
	}()
	return ch
}

// Package secfetch is the security-aware resource fetch path shared by the
// engine and the Web API bindings. It layers the Fetch Standard's request
// mode, credentials mode, response tainting, CORS checks, CORS preflight
// (with a preflight cache) and cross-origin redirect tainting on top of
// netload.Loader, deciding every one of them from the request's origin
// (the initiating document's effective origin, which may be opaque), not
// from the document URL.
//
// Redirects are followed here, one hop at a time (netload is asked for
// manual redirects), so that each hop gets its own credentials decision,
// CORS check and origin tainting.
package secfetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"browser/internal/origin"
	"browser/netload"
)

// Mode is the Fetch request mode.
type Mode int

const (
	NoCORS     Mode = iota // embedding (classic scripts, images without crossorigin)
	CORS                   // fetch(), XHR, module scripts, crossorigin elements
	SameOrigin             // fetch({mode: "same-origin"})
)

func (m Mode) String() string {
	switch m {
	case CORS:
		return "cors"
	case SameOrigin:
		return "same-origin"
	}
	return "no-cors"
}

// Credentials is the Fetch credentials mode.
type Credentials int

const (
	CredSameOrigin Credentials = iota // default: only for same-origin hops
	CredOmit
	CredInclude
)

// Tainting is the response tainting of a completed request.
type Tainting int

const (
	Basic  Tainting = iota // same-origin (or data:) response: fully readable
	CORSOK                 // cross-origin response that passed the CORS check
	Opaque                 // cross-origin no-cors response: embeddable, never readable
)

func (t Tainting) String() string {
	switch t {
	case CORSOK:
		return "cors"
	case Opaque:
		return "opaque"
	}
	return "basic"
}

// Request is a resource request.
type Request struct {
	URL    *url.URL
	Method string // default GET
	Header http.Header
	Body   []byte
	Dest   netload.Destination

	Mode        Mode
	Credentials Credentials
	Redirect    netload.RedirectMode

	// Origin is the request's origin: the effective origin of the
	// initiating document. An opaque origin is serialized as "null" and
	// is never same-origin with the target.
	Origin origin.Origin
	// Initiator is the initiating document's URL (referrer, file: policy).
	Initiator *url.URL
	// TopLevel is the top-level document URL (site for cookies).
	TopLevel *url.URL
	// InitiatorAddressSpace is the initiating document's IP address
	// space (netload.Request.InitiatorAddressSpace), passed on every
	// hop and preflight.
	InitiatorAddressSpace netload.AddressSpace

	Referrer       *url.URL
	NoReferrer     bool
	ReferrerPolicy string
	Cache          netload.CacheMode
	MaxBodySize    int64

	// UnsafeHeaders are the lower-case names of request headers that are
	// not CORS-safelisted (they require a preflight in CORS mode).
	UnsafeHeaders []string
	// ForcePreflight requests a preflight even for a simple request (the
	// "use-CORS-preflight flag", e.g. XHR upload listeners).
	ForcePreflight bool
	// Live is netload.Request.Live for FetchStream: every hop returns at
	// its headers and the final body is consumed as it arrives, with no
	// overall timeout (fetch() bodies, EventSource).
	Live bool
	// CrossSiteAncestor is netload.Request.CrossSiteAncestor: the
	// initiating document or one of its ancestor frames is cross-site
	// with the top-level site (SameSite, auth, partitions, the preflight
	// cache).
	CrossSiteAncestor bool
	// CheckRedirect is netload.Request.CheckRedirect for the redirects
	// secfetch follows itself: called before each one is followed (CSP
	// per hop); a non-nil error ends the fetch with it.
	CheckRedirect func(h *netload.RedirectHop) error
	// UpgradeHTTP is netload.Request.UpgradeHTTP, passed on every hop
	// (CSP upgrade-insecure-requests on redirects).
	UpgradeHTTP func(u *url.URL) bool
}

// Response is a fetched response with its tainting.
type Response struct {
	*netload.Response
	Tainting Tainting
	// TaintedOrigin reports that a cross-origin redirect tainted the
	// request origin (later hops were sent with "Origin: null").
	TaintedOrigin bool
}

// Error is a network error caused by the fetch policy (CORS failure, mode
// violation, bad redirect). Loader errors are returned unwrapped.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func policyErr(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// IsPolicyError reports whether err was produced by the fetch policy.
func IsPolicyError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// nullSite is a "site for cookies" that is cross-site with every URL: the
// requests of documents with an opaque origin are cross-site requests.
var nullSite = &url.URL{Scheme: "data", Opaque: "opaque-origin"}

const maxRedirects = 20

func isRedirectStatus(s int) bool {
	return s == 301 || s == 302 || s == 303 || s == 307 || s == 308
}

// IsSimpleMethod reports a CORS-safelisted method.
func IsSimpleMethod(m string) bool { return m == "GET" || m == "HEAD" || m == "POST" }

// SerializedOrigin is the value of the Origin header for o.
func SerializedOrigin(o origin.Origin) string { return o.Serialize() }

// Fetch performs req with the Fetch Standard's policy. It may be called
// from any goroutine.
func Fetch(ctx context.Context, l *netload.Loader, req Request) (*Response, error) {
	r, _, err := doFetch(ctx, l, req, false)
	return r, err
}

// FetchStream is Fetch for a body that is streamed (media): every hop
// gets the same policy, and the final response's body continues in the
// returned stream (nil when it was complete in Response.Body). The
// caller closes the stream.
func FetchStream(ctx context.Context, l *netload.Loader, req Request) (*Response, *netload.Stream, error) {
	return doFetch(ctx, l, req, true)
}

func doFetch(ctx context.Context, l *netload.Loader, req Request, stream bool) (_ *Response, _ *netload.Stream, retErr error) {
	var hop *netload.Stream // body stream of the current hop (stream mode)
	defer func() {
		// a policy failure after the hop was opened
		if hop != nil && retErr != nil {
			hop.Close()
		}
	}()
	if l == nil {
		return nil, nil, errors.New("secfetch: no loader")
	}
	if req.URL == nil {
		return nil, nil, netload.ErrNilURL
	}
	method := req.Method
	switch strings.ToUpper(method) {
	case "":
		method = "GET"
	case "DELETE", "GET", "HEAD", "OPTIONS", "POST", "PUT":
		method = strings.ToUpper(method) // Fetch "normalize a method"
	}
	header := req.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	body := req.Body
	refPolicy := req.ReferrerPolicy
	referrer, noReferrer := req.Referrer, req.NoReferrer
	cur := req.URL
	fragment, rawFragment := cur.Fragment, cur.RawFragment
	var urlList []*url.URL
	tainting := Basic
	taintedOrigin := false
	unsafe := req.UnsafeHeaders

	for redirects := 0; ; redirects++ {
		// netload upgrades mixed passive content and HSTS hosts to https
		// inside Fetch; apply the same upgrades first so that tainting,
		// CORS and redirect resolution use the URL actually fetched.
		cur = upgradedURL(l, req, cur)
		scheme := strings.ToLower(cur.Scheme)
		httpish := scheme == "http" || scheme == "https"
		// main fetch: decide the response tainting of this hop
		same := !taintedOrigin && origin.SameOriginURL(req.Origin, cur)
		switch {
		case scheme == "data" || scheme == "about":
			// data: URLs have the basic tainting (Fetch "scheme fetch");
			// redirects never lead here (netload refuses them)
		case same && tainting == Basic:
		case req.Mode == SameOrigin:
			return nil, nil, policyErr("Request mode is \"same-origin\" but the URL's origin is not same as the request origin %s.", serialized(req.Origin, taintedOrigin))
		case req.Mode == NoCORS:
			if req.Redirect != netload.RedirectFollow {
				return nil, nil, policyErr("no-cors requests must follow redirects")
			}
			tainting = Opaque
		case !httpish:
			return nil, nil, policyErr("Cross origin requests are only supported for HTTP.")
		default:
			tainting = CORSOK
		}
		include := req.Credentials == CredInclude || req.Credentials == CredSameOrigin && tainting == Basic
		ser := serialized(req.Origin, taintedOrigin)
		header.Del("Origin")
		if httpish && (tainting == CORSOK || method != "GET" && method != "HEAD") {
			header.Set("Origin", ser)
		}
		if httpish && tainting == CORSOK && (req.ForcePreflight || !IsSimpleMethod(method) || len(unsafe) > 0) {
			if err := preflight(ctx, l, &req, cur, method, unsafe, ser); err != nil {
				return nil, nil, err
			}
		}
		lr := netload.Request{
			URL: cur, Method: method, Header: header, Body: body, Dest: req.Dest,
			Initiator: req.Initiator, TopLevel: req.TopLevel, InitiatorAddressSpace: req.InitiatorAddressSpace,
			Referrer: referrer, NoReferrer: noReferrer, ReferrerPolicy: refPolicy,
			Cache: req.Cache, Redirect: netload.RedirectManual, MaxBodySize: req.MaxBodySize,
			Credentials: netload.CredentialsOmit, Live: req.Live, CrossSiteAncestor: req.CrossSiteAncestor,
			UpgradeHTTP: req.UpgradeHTTP,
		}
		if include {
			lr.Credentials = netload.CredentialsInclude
		}
		if req.Origin.IsOpaque() && !strings.EqualFold(schemeOf(req.Initiator), "file") {
			// an opaque origin is cross-site with everything (SameSite)
			lr.TopLevel = nullSite
		}
		var resp *netload.Response
		var err error
		if stream {
			resp, hop, err = l.FetchStream(ctx, lr)
		} else {
			resp, err = l.Fetch(ctx, lr)
		}
		if err != nil {
			return nil, nil, err
		}
		if resp.URL != nil && resp.URL.String() != cur.String() && len(resp.URLList) <= 1 {
			// an upgrade netload applied that upgradedURL did not
			// predict: the response URL is the current URL
			if same && !origin.SameOriginURL(req.Origin, resp.URL) && tainting == Basic {
				return nil, nil, policyErr("request was upgraded to another origin")
			}
			cur = netload.StripFragment(resp.URL)
		}
		urlList = append(urlList, cur)
		if tainting == CORSOK {
			if err := Check(resp.Header, ser, req.Credentials == CredInclude); err != nil {
				return nil, nil, policyErr("Access to resource at '%s' from origin '%s' has been blocked by CORS policy: %s", redact(req.URL), ser, err.Error())
			}
		}
		loc := resp.Header.Get("Location")
		if httpish && isRedirectStatus(resp.Status) && loc != "" {
			switch req.Redirect {
			case netload.RedirectError:
				return nil, nil, netload.ErrRedirect
			case netload.RedirectManual:
				resp.URLList = urlList
				s := hop
				hop = nil
				return &Response{Response: resp, Tainting: tainting, TaintedOrigin: taintedOrigin}, s, nil
			}
			if redirects >= maxRedirects {
				return nil, nil, netload.ErrTooManyRedirects
			}
			next, err := netload.Resolve(cur, loc)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: %v", netload.ErrBadRedirect, err)
			}
			if s := strings.ToLower(next.Scheme); s != "http" && s != "https" {
				return nil, nil, fmt.Errorf("%w: %s", netload.ErrBadRedirect, s)
			}
			if next.User != nil && (tainting == CORSOK || req.Dest != netload.DestDocument && req.Dest != netload.DestIframe) {
				return nil, nil, netload.ErrCredentialsInURL
			}
			crossHop := !origin.FromURL(cur).SameOrigin(origin.FromURL(next))
			if crossHop && !origin.SameOriginURL(req.Origin, cur) {
				// Fetch "HTTP-redirect fetch": a cross-origin redirect
				// from a URL that is itself cross-origin to the request
				// origin taints the origin ("Origin: null" from now on)
				taintedOrigin = true
			}
			if p := netload.ParseReferrerPolicy(strings.Join(resp.Header.Values("Referrer-Policy"), ",")); p != "" {
				refPolicy = p
			}
			// Fetch "main fetch": the next hop's referrer is the value this
			// hop sent, so a later hop never carries more (netload does the
			// same for the redirects it follows itself)
			referrer, noReferrer = nextReferrer(resp.Referrer)
			if next.Fragment != "" || next.RawFragment != "" {
				fragment, rawFragment = next.Fragment, next.RawFragment
			}
			next = netload.StripFragment(next)
			if (resp.Status == 301 || resp.Status == 302) && method == "POST" || resp.Status == 303 && method != "GET" && method != "HEAD" {
				method, body = "GET", nil
				for _, k := range []string{"Content-Type", "Content-Encoding", "Content-Language", "Content-Location"} {
					header.Del(k)
				}
				unsafe = dropBodyHeaders(unsafe)
			}
			if crossHop {
				header.Del("Authorization")
			}
			if hop != nil {
				hop.Close() // a redirect's body is not read
				hop = nil
			}
			if req.CheckRedirect != nil {
				if err := req.CheckRedirect(&netload.RedirectHop{From: cur, URL: next, Status: resp.Status, Header: resp.Header,
					Method: method, Index: redirects + 1, ReferrerPolicy: refPolicy}); err != nil {
					return nil, nil, err
				}
			}
			cur = next
			continue
		}
		final := *cur
		final.Fragment, final.RawFragment = fragment, rawFragment
		resp.URL = &final
		resp.URLList = urlList
		resp.Redirected = redirects > 0
		s := hop
		hop = nil
		return &Response{Response: resp, Tainting: tainting, TaintedOrigin: taintedOrigin}, s, nil
	}
}

// upgradedURL applies netload's in-Fetch upgrades (Mixed Content
// autoupgrade of images/media, HSTS) to u.
func upgradedURL(l *netload.Loader, req Request, u *url.URL) *url.URL {
	if !l.AllowMixedContent {
		nr := netload.Request{URL: u, Dest: req.Dest, Initiator: req.Initiator, TopLevel: req.TopLevel, InitiatorAddressSpace: req.InitiatorAddressSpace}
		if netload.MixedContentPolicy(&nr, u) == netload.MixedContentUpgrade {
			u = toSecure(u)
		}
	}
	if l.HSTS != nil {
		if up, ok := l.HSTS.Upgrade(u); ok {
			u = up
		}
	}
	return u
}

// toSecure rewrites http→https and ws→wss (port 80 → default port).
func toSecure(u *url.URL) *url.URL {
	c := *u
	switch strings.ToLower(c.Scheme) {
	case "http":
		c.Scheme = "https"
	case "ws":
		c.Scheme = "wss"
	default:
		return u
	}
	if c.Port() == "80" {
		c.Host = c.Hostname()
		if strings.Contains(c.Host, ":") {
			c.Host = "[" + c.Host + "]"
		}
	}
	return &c
}

func dropBodyHeaders(unsafe []string) []string {
	var out []string
	for _, n := range unsafe {
		switch n {
		case "content-type", "content-encoding", "content-language", "content-location":
			continue
		}
		out = append(out, n)
	}
	return out
}

func schemeOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Scheme
}

func serialized(o origin.Origin, tainted bool) string {
	if tainted {
		return "null"
	}
	return o.Serialize()
}

func redact(u *url.URL) string {
	c := *u
	c.User = nil
	c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment = "", false, "", ""
	return c.String()
}

func trimWS(s string) string { return strings.Trim(s, " \t\r\n") }

// Check implements the CORS check of a response for a request whose
// serialized origin is origin; include reports credentials mode
// "include" (then the wildcard is not accepted and
// Access-Control-Allow-Credentials: true is required).
func Check(h http.Header, origin string, include bool) error {
	acao := h.Values("Access-Control-Allow-Origin")
	if len(acao) != 1 {
		return errors.New("No 'Access-Control-Allow-Origin' header is present on the requested resource.")
	}
	v := trimWS(acao[0])
	if !include && v == "*" {
		return nil
	}
	if v != origin {
		if v == "*" {
			return errors.New("The value of the 'Access-Control-Allow-Origin' header in the response must not be the wildcard '*' when the request's credentials mode is 'include'.")
		}
		return errors.New("The 'Access-Control-Allow-Origin' header has a value '" + v + "' that is not equal to the supplied origin.")
	}
	if !include {
		return nil
	}
	if trimWS(h.Get("Access-Control-Allow-Credentials")) != "true" {
		return errors.New("The value of the 'Access-Control-Allow-Credentials' header in the response is not 'true' when the request's credentials mode is 'include'.")
	}
	return nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = trimWS(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// containsMethod reports whether list (Access-Control-Allow-Methods)
// names method. Methods are case-sensitive tokens (Fetch: byte-case
// match); Fetch has already normalised the six standard methods to upper
// case, so a grant of PATCH does not allow patch, fresh or cached.
func containsMethod(list []string, method string) bool {
	for _, x := range list {
		if x == method {
			return true
		}
	}
	return false
}

// containsFold reports whether list names s, ignoring ASCII case (header
// names).
func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// CORS preflight

func preflight(ctx context.Context, l *netload.Loader, req *Request, u *url.URL, method string, unsafe []string, ser string) error {
	include := req.Credentials == CredInclude
	key := pfKey(req, ser, u, include)
	if preflightAllowed(l, key, include, method, unsafe) {
		return nil
	}
	ph := http.Header{}
	ph.Set("Origin", ser)
	ph.Set("Access-Control-Request-Method", method)
	if len(unsafe) > 0 {
		ph.Set("Access-Control-Request-Headers", strings.Join(unsafe, ","))
	}
	pr := netload.Request{URL: u, Method: "OPTIONS", Header: ph, Dest: req.Dest, Initiator: req.Initiator, TopLevel: req.TopLevel, CrossSiteAncestor: req.CrossSiteAncestor,
		Credentials: netload.CredentialsOmit, InitiatorAddressSpace: req.InitiatorAddressSpace, Redirect: netload.RedirectError, Cache: netload.CacheNoStore,
		NoReferrer: req.NoReferrer, Referrer: req.Referrer, ReferrerPolicy: req.ReferrerPolicy}
	presp, err := l.Fetch(ctx, pr)
	if err != nil {
		return err
	}
	if presp.Status < 200 || presp.Status > 299 {
		return policyErr("Response to preflight request doesn't pass access control check: It does not have HTTP ok status.")
	}
	if err := Check(presp.Header, ser, include); err != nil {
		return policyErr("Response to preflight request doesn't pass access control check: %s", err.Error())
	}
	methods := splitList(strings.Join(presp.Header.Values("Access-Control-Allow-Methods"), ","))
	headers := splitList(strings.Join(presp.Header.Values("Access-Control-Allow-Headers"), ","))
	if !IsSimpleMethod(method) && !containsMethod(methods, method) && !(!include && containsMethod(methods, "*")) {
		return policyErr("Method %s is not allowed by Access-Control-Allow-Methods in preflight response.", method)
	}
	for _, n := range unsafe {
		if containsFold(headers, n) || !include && containsFold(headers, "*") && n != "authorization" {
			continue
		}
		return policyErr("Request header field %s is not allowed by Access-Control-Allow-Headers in preflight response.", n)
	}
	maxAge := 5 * time.Second
	if v := trimWS(presp.Header.Get("Access-Control-Max-Age")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			maxAge = time.Duration(min(max(n, 0), 7200)) * time.Second
		}
	}
	if maxAge > 0 && key != "" {
		l.Preflights().Put(key, netload.PreflightEntry{Methods: methods, Headers: headers, Expires: now().Add(maxAge)}, now())
	}
	return nil
}

// The CORS-preflight cache is the profile's (netload.Loader.Preflights,
// on its NetworkState: containers and private windows have their own,
// clearing site data empties it), keyed by the network partition of the
// request (top-level site, cross-site frame marker), its serialized
// origin, the URL and the credentials mode. Requests of an opaque origin
// ("null": data:, sandboxed frames) or from an opaque top-level document
// are never cached: unrelated documents share that serialization.

// now is the clock of the preflight cache (tests).
var now = time.Now

func pfKey(req *Request, ser string, u *url.URL, include bool) string {
	if ser == "null" || req.Origin.IsOpaque() {
		return ""
	}
	part := netload.NetworkPartition(&netload.Request{Dest: req.Dest, Initiator: req.Initiator, TopLevel: req.TopLevel,
		CrossSiteAncestor: req.CrossSiteAncestor}, u)
	if part == "" {
		return ""
	}
	return part + "\n" + ser + " " + netload.StripFragment(u).String() + " " + strconv.FormatBool(include)
}

func preflightAllowed(l *netload.Loader, key string, include bool, method string, unsafe []string) bool {
	if key == "" {
		return false
	}
	e, ok := l.Preflights().Get(key, now())
	if !ok {
		return false
	}
	if !IsSimpleMethod(method) && !containsMethod(e.Methods, method) && !(!include && containsMethod(e.Methods, "*")) {
		return false
	}
	for _, n := range unsafe {
		if !containsFold(e.Headers, n) && !(!include && containsFold(e.Headers, "*") && n != "authorization") {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Script MIME types

// IsJavaScriptMIME reports whether essence (a lower-case MIME type essence)
// is a JavaScript MIME type (module scripts require one: strict MIME type
// checking).
func IsJavaScriptMIME(essence string) bool {
	switch strings.ToLower(essence) {
	case "application/ecmascript", "application/javascript", "application/x-ecmascript",
		"application/x-javascript", "text/ecmascript", "text/javascript", "text/javascript1.0",
		"text/javascript1.1", "text/javascript1.2", "text/javascript1.3", "text/javascript1.4",
		"text/javascript1.5", "text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// ScriptMIMEOK checks a module script response's MIME type: the
// Content-Type header (not the sniffed type) must be a JavaScript MIME
// type.
func ScriptMIMEOK(resp *netload.Response) bool {
	if resp == nil {
		return false
	}
	vals := resp.Header.Values("Content-Type")
	if resp.Header.Get("Content-Type") == "" && resp.URL != nil && !strings.HasPrefix(strings.ToLower(resp.URL.Scheme), "http") {
		vals = []string{resp.ContentType}
	}
	// Fetch's "extract a MIME type": a combined value such as
	// "application/javascript, text/javascript; charset=utf-8" (TikTok's
	// service worker script) is its last valid type, as in Chromium
	m, ok := netload.ExtractMIMEType(vals)
	if !ok {
		return false
	}
	return IsJavaScriptMIME(m.Essence())
}

// nextReferrer is the referrer of the hop after a redirect whose request
// sent the Referer value sent ("" = none).
func nextReferrer(sent string) (*url.URL, bool) {
	if sent == "" {
		return nil, true
	}
	u, err := url.Parse(sent)
	if err != nil {
		return nil, true
	}
	return u, false
}

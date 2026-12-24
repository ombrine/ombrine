package netload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// HTTP authentication in the loader: which requests send stored
// credentials, how a 401 (or a proxy's 407) is answered, and when the
// user is asked.
//
//   - Stored credentials (AuthCache) are sent with requests that may carry
//     credentials (Request.Credentials) in a first-party context: top-level
//     navigations, and requests to the top-level document's site made by a
//     document of that site. Cross-site subresources never get them (the
//     credentials would be a tracking vector, as third-party cookies are).
//     A page's own Authorization header (XMLHttpRequest.open with a user,
//     fetch headers) always wins and is never answered with a prompt.
//   - A 401 is answered without asking when possible: a stale Digest nonce
//     is refreshed, credentials stored for the realm (another path of the
//     protection space), credentials of the navigation URL
//     (https://user:pass@host/, used once and then stripped, as Chromium
//     does) or credentials provided by automation (AuthCache.Provide).
//   - Otherwise the user is asked (an AuthPrompter riding in the request
//     context, else Loader.AuthPrompt) only for top-level navigations,
//     and frames and subresources of the top-level document's origin.
//     Cross-origin subresources and frames (same-site ones too) fail
//     with the 401, silently, as in Chromium.
//   - Every Fetch is bounded: maxAuthPrompts prompts (wrong passwords),
//     maxAuthRetries automatic retries; the prompter is expected to
//     rate-limit per page (engine/httpauth.go).
//   - Proxies (from the environment) that answer 407 get Basic credentials,
//     asked for top-level navigations only. Digest proxies are not
//     supported.

// Per-Fetch bounds.
const (
	maxAuthPrompts = 3 // prompts per Fetch: wrong passwords
	maxAuthRetries = 6 // automatic retries per Fetch
	maxAuthHeaders = 8 << 10
)

// AuthPrompt describes a request for credentials for the UI.
type AuthPrompt struct {
	// URL is the URL that was challenged (no userinfo, no fragment).
	URL *url.URL
	// Origin is the serialized origin of the server that asks, or of the
	// proxy (Proxy). It is the identity the UI must show prominently.
	Origin string
	// Realm is the server-provided realm (untrusted text; may be empty).
	Realm string
	// Scheme is "Basic" or "Digest".
	Scheme string
	Proxy  bool
	// Insecure: the connection to the server (or proxy) is not encrypted;
	// with Basic the password itself crosses the network readable.
	Insecure bool
	// Dest is the destination of the request (document, iframe, or a
	// same-origin subresource).
	Dest Destination
	// Failed: credentials for this server were just rejected.
	Failed bool
	// Username is the username of the rejected attempt, for the field.
	Username string
}

// AuthAnswer is the user's answer to an AuthPrompt.
type AuthAnswer struct {
	Username, Password string
	OK                 bool // false: cancelled (the 401 response is used)
	// Accepted, if set, is called (from a network goroutine; it must not
	// block) when the server accepted the credentials: the UI may then
	// offer to save them.
	Accepted func()
}

// AuthPrompter asks the user for credentials and blocks until the
// answer, or until ctx is done (the navigation or document went away).
type AuthPrompter func(ctx context.Context, p *AuthPrompt) AuthAnswer

type authPrompterKey struct{}

// WithAuthPrompter returns ctx carrying f: fetches made with it (or a
// context derived from it) ask f for credentials. It takes precedence
// over Loader.AuthPrompt.
func WithAuthPrompter(ctx context.Context, f AuthPrompter) context.Context {
	return context.WithValue(ctx, authPrompterKey{}, f)
}

func (l *Loader) prompterFor(ctx context.Context) AuthPrompter {
	if f, _ := ctx.Value(authPrompterKey{}).(AuthPrompter); f != nil {
		return f
	}
	return l.AuthPrompt
}

// authState is the authentication state of one Fetch (Request.auth),
// kept across the restart after a prompt.
type authState struct {
	parent context.Context // the caller's context: prompts outlive the fetch timeout
	orig   Request         // the request as the caller made it (restart)

	urlID  *authIdentity // credentials of the navigation URL, not tried yet
	urlKey string

	retries, prompts int
	next             *authEntry // credentials for the next request to next.key
	nextProxy        *authEntry
	sent             *authEntry // credentials the last hop carried
	proxy            *proxyAuth // the last hop's proxy state
	pending          *authPending
	answer           *authEntry // prompted credentials not accepted yet
	accepted         func()
	lastUser         string
	synth407         bool        // the last hop is a CONNECT refused with 407
	pageAuth         bool        // the last hop carried the page's own Authorization
	resume           *authResume // where the restarted fetch goes on
}

type authPending struct {
	prompt AuthPrompt
	key    string
	ch     AuthChallenge
	path   string
	resume *authResume // the challenged hop
}

// authResume is the state of fetchHTTP at a challenged hop: after a
// prompt the fetch goes on there, with the redirects before it kept,
// instead of starting again from the first URL (which would send the
// credentials to the redirecting URL outside the protection space,
// count its answer as their acceptance, and send a POST again).
type authResume struct {
	url, referrer         *url.URL
	method                string
	body                  []byte
	header                http.Header
	urlList               []*url.URL
	redirects             int
	fragment, rawFragment string
	policy                string
	crossSite             bool // Request.crossSiteChain
}

// saveResume records r as the place to go on after the pending prompt.
func (st *authState) saveResume(r authResume) {
	if st == nil || st.pending == nil {
		return
	}
	r.header = r.header.Clone()
	r.urlList = append([]*url.URL(nil), r.urlList...)
	u := *r.url
	r.url = &u
	st.pending.resume = &r
}

// takeResume returns (once) the hop a restarted fetch goes on at.
func (st *authState) takeResume() *authResume {
	if st == nil {
		return nil
	}
	r := st.resume
	st.resume = nil
	return r
}

// authBegin sets up req's authentication state on the first attempt.
func (l *Loader) authBegin(ctx context.Context, req *Request) {
	if req.auth != nil {
		return
	}
	st := &authState{parent: ctx, orig: *req}
	if req.URL.User != nil && req.Dest.isNavigation() {
		pass, _ := req.URL.User.Password()
		if user := cleanAuthInput(req.URL.User.Username()); user != "" {
			st.urlID = &authIdentity{user, cleanAuthInput(pass)}
			st.urlKey = authOriginKey(req.URL)
		}
	}
	req.auth = st
}

// authUseAllowed reports whether a request to u may carry stored
// credentials.
func (l *Loader) authUseAllowed(req *Request, u *url.URL) bool {
	if req.Credentials == CredentialsOmit || !l.credentialsAllowed(req, u) {
		return false
	}
	if req.Dest == DestDocument {
		return true
	}
	if req.crossSiteChain {
		return false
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

// authPromptAllowed reports whether a challenge of a request to u may
// prompt the user.
func authPromptAllowed(req *Request, u *url.URL, proxy bool) bool {
	if req.Download || req.Credentials == CredentialsOmit {
		return false
	}
	if req.Dest != DestDocument && (req.crossSiteChain || req.CrossSiteAncestor) {
		return false
	}
	switch {
	case req.Dest == DestDocument:
		return true
	case proxy:
		return false
	case req.Dest == DestIframe:
		// only for a frame of the top-level document's origin, created
		// by a document of that origin (Chromium: no prompts from
		// cross-origin frames, same-site ones included)
		return req.TopLevel != nil && req.Initiator != nil &&
			SameOrigin(u, siteURL(req.TopLevel)) && SameOrigin(u, siteURL(req.Initiator))
	}
	// subresources: only same-origin with the top-level document (and
	// requested by a document of that origin)
	if req.Initiator == nil || req.TopLevel == nil {
		return false
	}
	return SameOrigin(u, siteURL(req.Initiator)) && SameOrigin(u, siteURL(req.TopLevel))
}

// setAuthorization adds stored credentials for u to the request
// headers h (httpHop).
func (l *Loader) setAuthorization(req *Request, u *url.URL, method string, extra, h http.Header) {
	st := req.auth
	if st == nil {
		return
	}
	st.sent = nil
	st.pageAuth = len(extra.Values("Authorization")) > 0
	if st.pageAuth || !l.authUseAllowed(req, u) {
		return // the page's own credentials win
	}
	key := authOriginKey(u)
	c := l.authCache()
	e := st.next
	if e != nil && e.key == key {
		st.next = nil
	} else {
		e = c.preemptive(key, u.EscapedPath())
	}
	if e == nil {
		return
	}
	h.Set("Authorization", c.authorization(e, method, u.RequestURI()))
	st.sent = e
}

// authAfterHop handles the authentication outcome of a hop to u: it
// marks credentials accepted or drops rejected ones, and decides how to
// answer a challenge. true means: send the request again (the
// credentials to use are set); a prompt is left in req.auth.pending.
func (l *Loader) authAfterHop(req *Request, u *url.URL, h *hop) bool {
	st := req.auth
	if st == nil {
		return false
	}
	st.pending = nil
	sent := st.sent
	st.sent = nil
	var pa *proxyAuth
	var sentProxy *authEntry
	var proxyURL *url.URL
	if st.proxy != nil {
		pa = st.proxy
		st.proxy = nil
		pa.mu.Lock()
		sentProxy, proxyURL = pa.used, pa.url
		pa.mu.Unlock()
	}
	c := l.authCache()
	// On https URLs, a 407 is only a proxy challenge when it came from the
	// CONNECT handshake (st.synth407), never from the origin inside the tunnel.
	proxy := h.status == 407 && proxyURL != nil && (!strings.EqualFold(u.Scheme, "https") || st.synth407)
	if sentProxy != nil && h.status != 407 {
		c.accepted(sentProxy, "")
		st.acceptedAnswer(sentProxy)
	}
	if h.status != 401 && !proxy {
		if sent != nil && !h.fromCache {
			c.accepted(sent, authDir(u.EscapedPath()))
			st.acceptedAnswer(sent)
		}
		return false
	}
	if st.retries >= maxAuthRetries {
		return false
	}
	var key, path, hdr string
	rejected := sent
	if proxy {
		key, hdr, rejected = authProxyKey(proxyURL), "Proxy-Authenticate", sentProxy
	} else {
		if st.pageAuth || !l.authUseAllowed(req, u) {
			return false // the page answers its own challenges
		}
		key, path, hdr = authOriginKey(u), authDir(u.EscapedPath()), "WWW-Authenticate"
	}
	ch, ok := selectAuthChallenge(ParseAuthChallenges(h.header.Values(hdr)))
	if !ok || proxy && ch.Scheme != "basic" {
		return false
	}
	retry := func(e *authEntry) bool {
		st.retries++
		if proxy {
			st.nextProxy = e
		} else {
			st.next = e
		}
		return true
	}
	failed := false
	if e := rejected; e != nil {
		if e.scheme == "digest" && ch.Scheme == "digest" && e.realm == ch.Realm() && strings.EqualFold(ch.Params["stale"], "true") {
			c.rechallenged(e, ch, path) // the credentials were right, the nonce old
			return retry(e)
		}
		c.drop(e)
		failed = true
		st.lastUser = e.user
		if st.answer == e {
			st.answer, st.accepted = nil, nil
		}
	}
	if e := c.find(key, ch.Realm(), ch.Scheme); e != nil {
		c.rechallenged(e, ch, path)
		return retry(e)
	}
	if !proxy {
		if st.urlID != nil && st.urlKey == key {
			id := *st.urlID
			st.urlID = nil
			return retry(c.put(key, ch, id.user, id.pass, path))
		}
		if id, ok := c.takeProvided(key); ok {
			return retry(c.put(key, ch, id.user, id.pass, path))
		}
	}
	if !authPromptAllowed(req, u, proxy) || st.prompts >= maxAuthPrompts || l.prompterFor(st.parent) == nil {
		return false
	}
	shown := *u
	shown.User, shown.Fragment, shown.RawFragment = nil, "", ""
	p := AuthPrompt{URL: &shown, Origin: Origin(u), Realm: ch.Realm(), Scheme: "Basic", Dest: req.Dest,
		Insecure: !IsPotentiallyTrustworthy(u), Failed: failed, Username: st.lastUser}
	if ch.Scheme == "digest" {
		p.Scheme = "Digest"
	}
	if proxy {
		p.Proxy, p.Origin = true, Origin(proxyURL)
		p.Insecure = !strings.EqualFold(proxyURL.Scheme, "https")
	}
	st.pending = &authPending{prompt: p, key: key, ch: ch, path: path}
	return false
}

func (st *authState) acceptedAnswer(e *authEntry) {
	if st.answer != e {
		return
	}
	f := st.accepted
	st.answer, st.accepted = nil, nil
	if f != nil {
		f()
	}
}

// maxAuthHeldBody caps the challenged response body kept behind a
// prompt (shown if the user cancels).
const maxAuthHeldBody = 1 << 20

// ErrProxyAuth: the proxy wants credentials that were not given (a
// CONNECT answered 407).
var ErrProxyAuth = errors.New("netload: proxy authentication required")

// authHold prepares the response of a hop that is not retried: a
// challenged response that will be shown behind a prompt has the rest of
// its body read (at most maxAuthHeldBody), so that its stream and fetch
// timer are not left running while the user types; a CONNECT refused
// with 407 and not answered fails the fetch.
func (l *Loader) authHold(req *Request, h *hop) error {
	st := req.auth
	if st == nil {
		return nil
	}
	if st.pending == nil {
		if st.synth407 {
			return ErrProxyAuth
		}
		return nil
	}
	s := h.stream
	if s == nil {
		return nil
	}
	h.stream = nil
	defer s.Close()
	for len(h.body) < maxAuthHeldBody {
		b, err := s.Next()
		h.body = append(h.body, b...)
		if err == io.EOF {
			break
		}
		if err != nil {
			st.pending = nil
			return err
		}
	}
	if len(h.body) > maxAuthHeldBody {
		h.body = h.body[:maxAuthHeldBody]
	}
	return nil
}

// authPromptRetry asks the user for the credentials req.auth.pending
// wants and, if given, restarts the fetch with them (a fresh timeout);
// cancelled, resp (the 401/407 response) is the result.
func (l *Loader) authPromptRetry(req *Request, resp *Response) (*Response, error) {
	st := req.auth
	pend := st.pending
	st.pending = nil
	cancelled := func() (*Response, error) {
		if st.synth407 {
			return nil, ErrProxyAuth
		}
		return resp, nil
	}
	prompt := l.prompterFor(st.parent)
	if prompt == nil || st.parent.Err() != nil {
		return cancelled()
	}
	st.prompts++
	p := pend.prompt
	ans := prompt(st.parent, &p)
	if !ans.OK || st.parent.Err() != nil {
		return cancelled()
	}
	user, pass := cleanAuthInput(ans.Username), cleanAuthInput(ans.Password)
	if user == "" && pass == "" {
		return cancelled()
	}
	e := l.authCache().put(pend.key, pend.ch, user, pass, pend.path)
	if p.Proxy {
		st.nextProxy = e
	} else {
		st.next = e
	}
	st.answer, st.accepted, st.lastUser = e, ans.Accepted, user
	st.resume = pend.resume
	again := st.orig
	again.auth = st
	return l.fetch(st.parent, again)
}

// proxyAuth is the proxy authentication state of one hop, in the
// request context: the proxy function adds stored Basic credentials to
// the proxy URL (the transport sends them as Proxy-Authorization), and a
// CONNECT answered 407 records the challenge.
type proxyAuth struct {
	cache *AuthCache
	next  *authEntry // credentials to try (a retry)

	mu        sync.Mutex
	url       *url.URL   // proxy used (without userinfo)
	used      *authEntry // credentials sent to it
	connect   http.Header
	connected bool // a CONNECT answer was seen
}

type proxyAuthKey struct{}

// withProxyAuth returns ctx carrying the proxy state of a hop of req.
func (l *Loader) withProxyAuth(ctx context.Context, req *Request) context.Context {
	st := req.auth
	if st == nil || l.client != nil {
		return ctx
	}
	pa := &proxyAuth{cache: l.authCache(), next: st.nextProxy}
	st.proxy, st.synth407 = pa, false
	return context.WithValue(ctx, proxyAuthKey{}, pa)
}

// proxyWithAuth is applied to the proxy URL the transport is about to
// use (localnet.go proxyFunc): stored credentials for that proxy are
// put in its userinfo.
func proxyWithAuth(ctx context.Context, pu *url.URL) *url.URL {
	pa, _ := ctx.Value(proxyAuthKey{}).(*proxyAuth)
	if pa == nil || pu == nil {
		return pu
	}
	clean := *pu
	clean.User = nil
	key := authProxyKey(&clean)
	e := pa.next
	if e == nil || e.key != key {
		e = pa.cache.proxyEntry(key)
	}
	pa.mu.Lock()
	pa.url, pa.used = &clean, e
	pa.mu.Unlock()
	if e == nil {
		return pu
	}
	pa.cache.mu.Lock()
	user, pass := e.user, e.pass
	pa.cache.mu.Unlock()
	withUser := clean
	withUser.User = url.UserPassword(user, pass)
	return &withUser
}

// proxyConnectResponse is the transport's OnProxyConnectResponse: a
// 407 answer to CONNECT is recorded for the hop (the transport then
// fails the request; httpHop turns it into a 407 response).
func proxyConnectResponse(ctx context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
	pa, _ := ctx.Value(proxyAuthKey{}).(*proxyAuth)
	if pa == nil || resp == nil || resp.StatusCode != http.StatusProxyAuthRequired {
		return nil
	}
	h := http.Header{}
	n := 0
	for _, v := range resp.Header.Values("Proxy-Authenticate") {
		if n+len(v) > maxAuthHeaders {
			break
		}
		n += len(v)
		h.Add("Proxy-Authenticate", v)
	}
	pa.mu.Lock()
	pa.connect, pa.connected = h, true
	pa.mu.Unlock()
	return nil
}

// proxyChallengeHop returns the 407 response of a CONNECT the proxy
// refused for want of credentials, or nil.
func (l *Loader) proxyChallengeHop(req *Request) *hop {
	st := req.auth
	if st == nil || st.proxy == nil {
		return nil
	}
	pa := st.proxy
	pa.mu.Lock()
	defer pa.mu.Unlock()
	if !pa.connected || pa.url == nil {
		return nil
	}
	st.synth407 = true
	return &hop{status: http.StatusProxyAuthRequired, statusText: http.StatusText(http.StatusProxyAuthRequired),
		header: pa.connect.Clone()}
}

// ClearAuth forgets the loader's HTTP authentication credentials.
func (l *Loader) ClearAuth() {
	l.authCache().Clear()
	if l.Cache != nil {
		l.Cache.dropAuthed() // responses to the forgotten sign-ins
	}
}

// canonicalHeader copies the caller's request headers with canonical
// names, so that the redirect and credential checks, which look names up
// canonically (header.Del("Authorization") on a cross-origin redirect),
// see every spelling: httpHop canonicalises names when it sends them.
func canonicalHeader(h http.Header) http.Header {
	out := make(http.Header, len(h))
	for k, vs := range h {
		ck := http.CanonicalHeaderKey(k)
		out[ck] = append(out[ck], vs...)
	}
	return out
}

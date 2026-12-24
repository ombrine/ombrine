package engine

// Service Workers, the engine side (the API, the registry and the
// workers are webapi's, sw_*.go): one registry per profile (per loader
// without a profile) shared by its pages and closed with the last one;
// a service worker client for every document with a storage key;
// navigation requests and the subresource requests of controlled
// documents go through the service worker first.
//
// Security: a navigation or subresource request reaches the worker only
// after the document's own checks (CSP before the request, mixed
// content, sandbox), the content blocker's refusals stand even if the
// worker would answer (webapi checks the blocker first), the CSP checks
// of the response (redirect hops) run on the worker's response too, and
// the JavaScript setting of the site applies to its workers (blocked:
// requests go to the network, nothing runs). Private profiles keep
// registrations in memory only (their buckets are memory buckets).

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"browser/dom"
	"browser/netload"
	"browser/profile"
	"browser/profile/swstore"
	"browser/webapi"
)

// swRegistries maps a profile (or a loader) to its registry.
var swRegistries = struct {
	mu sync.Mutex
	m  map[any]*swRegEntry
}{m: map[any]*swRegEntry{}}

type swRegEntry struct {
	r    *webapi.SWRegistry
	refs int
}

// pageSW is a page's service worker state.
type pageSW struct {
	mu    sync.Mutex
	r     *webapi.SWRegistry
	owner any // the swRegistries key
	done  bool
	// next is the client reserved by the navigation being committed
	// (its id and controller), taken by the new top-level document
	next *swReserved
	// frameNext: the same for frame navigations, by frame element
	frameNext map[*dom.Node]*swReserved
}

type swReserved struct {
	url *url.URL
	id  string
	ctl *webapi.ServiceWorkerVersion
}

// swRegistry returns the page's registry, acquiring it on first use
// (nil when the page has no scripting). Goroutine-safe.
func (p *Page) swRegistry() *webapi.SWRegistry {
	s := &p.sw
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.r != nil || s.done || !p.cfg.ScriptingEnabled {
		return s.r
	}
	var owner any = p.loader
	if prof := p.cfg.Profile; prof != nil {
		owner = prof
	}
	swRegistries.mu.Lock()
	e := swRegistries.m[owner]
	if e == nil {
		e = &swRegEntry{r: webapi.NewSWRegistry(p.swConfig())}
		swRegistries.m[owner] = e
	}
	e.refs++
	swRegistries.mu.Unlock()
	s.r, s.owner = e.r, owner
	return s.r
}

// swShutdown releases the page's registry (Page shutdown).
func (p *Page) swShutdown() {
	s := &p.sw
	s.mu.Lock()
	r, owner := s.r, s.owner
	s.r, s.done, s.next, s.frameNext = nil, true, nil, nil
	s.mu.Unlock()
	if r == nil {
		return
	}
	swRegistries.mu.Lock()
	e := swRegistries.m[owner]
	last := false
	if e != nil && e.r == r {
		e.refs--
		if e.refs <= 0 {
			delete(swRegistries.m, owner)
			last = true
		}
	}
	swRegistries.mu.Unlock()
	if last {
		r.Close()
	}
}

// swConfig builds the registry's configuration from the first page of
// the profile (the configuration callbacks are the browser's, the same
// for every page).
func (p *Page) swConfig() webapi.SWConfig {
	prof := p.cfg.Profile
	// the settings only: the registry outlives the page. The page's own
	// callbacks (a tab's temporary JavaScript choices) are reached
	// through a weak pointer, and only while the page is open: held
	// strongly, they kept the profile's first tab, its page and that
	// page's last documents alive for as long as the browser ran.
	wp := weak.Make(p)
	own := func() *Config {
		p := wp.Value()
		if p == nil {
			return nil
		}
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return nil
		}
		return &p.cfg
	}
	settings := &Page{cfg: Config{Profile: prof}}
	if p.cfg.SiteJSTier != nil {
		settings.cfg.SiteJSTier = func(top *url.URL) (profile.JSTier, bool) {
			if c := own(); c != nil {
				return c.SiteJSTier(top)
			}
			return 0, false
		}
	}
	if p.cfg.SiteJavaScript != nil {
		settings.cfg.SiteJavaScript = func(top *url.URL) (allow, ok bool) {
			if c := own(); c != nil {
				return c.SiteJavaScript(top)
			}
			return false, false
		}
	}
	// the browser identity of each partition's top-level site
	// (uaidentity.go), for the workers and their script fetches
	var idPrefs *profile.PrefStore
	if prof != nil {
		idPrefs = prof.Prefs()
	}
	fixedUA := p.cfg.UserAgent
	cfg := webapi.SWConfig{
		Loader: p.loader,
		Fonts:  p.fonts,
		Options: webapi.Options{
			UserAgent:        p.loader.UserAgent,
			StorageNamespace: prof.Namespace(),
			NetContext: netload.WithUserAgentFunc(context.Background(), func(top *url.URL) string {
				if top == nil {
					return swUserAgent(idPrefs, fixedUA, "")
				}
				return swUserAgent(idPrefs, fixedUA, top.Scheme+"://"+top.Host)
			}),
		},
		ScriptAllowed: func(key webapi.SWKey, script *url.URL) bool { return settings.swScriptAllowed(key, script) },
		UserAgent:     func(key webapi.SWKey) string { return swUserAgent(idPrefs, fixedUA, key.TopSite) },
	}
	if prof != nil {
		bucket := func(key webapi.SWKey) *profile.Bucket {
			if key.TopSite == "" {
				return nil
			}
			return prof.StorageBucket(profile.StorageKey{TopSite: key.TopSite, Origin: key.Origin})
		}
		cfg.Store = func(key webapi.SWKey) *swstore.Store {
			if b := bucket(key); b != nil {
				return b.ServiceWorkers()
			}
			return nil
		}
		cfg.Bucket = func(key webapi.SWKey) webapi.StorageBucket {
			if b := bucket(key); b != nil {
				return b
			}
			return nil
		}
		cfg.Keys = func() []webapi.SWKey {
			var out []webapi.SWKey
			for _, k := range prof.ServiceWorkerKeys() {
				out = append(out, webapi.SWKey{TopSite: k.TopSite, Origin: k.Origin})
			}
			return out
		}
	} else {
		mb := &memBuckets{m: map[string]*memBucket{}}
		cfg.Bucket = func(key webapi.SWKey) webapi.StorageBucket {
			if b := mb.get(key.TopSite + "\x00" + key.Origin); b != nil {
				return b
			}
			return nil
		}
	}
	return cfg
}

// swScriptAllowed is the JavaScript setting for a worker of key: the
// site's setting (blocked: no worker runs) and the first-party tier (a
// worker of another site than the top-level one does not run).
func (p *Page) swScriptAllowed(key webapi.SWKey, script *url.URL) bool {
	top, err := url.Parse(key.TopSite + "/")
	if err != nil || key.TopSite == "" {
		return false
	}
	eff := p.siteSettings(top, nil)
	if !eff.JavaScript || eff.JSTier == profile.JSBlocked {
		return false
	}
	if eff.JSTier == profile.JSFirstParty && script != nil && profile.SiteOf(script.Scheme+"://"+script.Host) != key.TopSite {
		return false
	}
	return true
}

// swTopKey is the storage key of a top-level document at u.
func swTopKey(u *url.URL) (webapi.SWKey, bool) {
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return webapi.SWKey{}, false
	}
	o := u.Scheme + "://" + strings.ToLower(u.Host)
	if (u.Scheme == "https" && strings.HasSuffix(o, ":443")) || (u.Scheme == "http" && strings.HasSuffix(o, ":80")) {
		o = o[:strings.LastIndexByte(o, ':')]
	}
	site := profile.SiteOf(o)
	if site == "" {
		return webapi.SWKey{}, false
	}
	return webapi.SWKey{TopSite: site, Origin: o}, true
}

// swWindowOptions returns the registry and the new document's client
// for its window (newWebWindow; the loop).
func (ds *docState) swWindowOptions() (*webapi.SWRegistry, *webapi.SWClient) {
	p := ds.p
	if !ds.scripting || ds.url == nil || (ds.url.Scheme != "https" && ds.url.Scheme != "http") {
		return nil, nil
	}
	key, _, ok := (&host{ds: ds}).storageKey()
	if !ok || key.TopSite == "" {
		return nil, nil
	}
	r := p.swRegistry()
	if r == nil {
		return nil, nil
	}
	in := webapi.SWClientInit{Key: webapi.SWKey{TopSite: key.TopSite, Origin: key.Origin}, URL: ds.url,
		FrameType: "top-level", Secure: ds.isSecureContext(), ContextID: swContextID(ds)}
	if ds.parent != nil {
		in.FrameType = "nested"
	}
	s := &p.sw
	s.mu.Lock()
	if n := s.next; n != nil && ds.parent == nil {
		s.next = nil
		if n.url != nil && n.url.String() == ds.url.String() {
			in.ID, in.Controller = n.id, n.ctl
		}
	}
	if n := s.frameNext[ds.frameEl]; n != nil && ds.parent != nil {
		delete(s.frameNext, ds.frameEl)
		if n.url != nil && n.url.String() == ds.url.String() {
			in.ID, in.Controller = n.id, n.ctl
		}
	}
	s.mu.Unlock()
	c := r.NewClient(in)
	if c == nil {
		return r, nil
	}
	ds.sw.c.Store(c)
	return r, c
}

// swContextID identifies ds's browsing context (WindowClient.navigate).
func swContextID(ds *docState) string {
	if ds.parent == nil {
		return "page:" + itoaPtr(ds.p)
	}
	return "frame:" + itoaPtr(ds.frameEl)
}

// swDocState is a document's service worker state (docState.sw).
type swDocState struct {
	c atomic.Pointer[webapi.SWClient]
}

// swClientOf returns the client of the document a fetch context belongs
// to (any goroutine).
func swClientOf(ctx context.Context) *webapi.SWClient {
	ds := cspDocOf(ctx)
	if ds == nil {
		return nil
	}
	c := ds.sw.c.Load()
	if c.Closed() {
		return nil
	}
	return c
}

// swNavFetch fetches a top-level navigation, through the service worker
// whose registration matches the URL (falling back to the network), and
// records the client the new document reserves. It runs on the
// navigation's goroutine.
func (p *Page) swNavFetch(nav *pendingNav, loader *netload.Loader, ctx context.Context, nreq netload.Request) (*netload.Response, *netload.Stream, error) {
	nav.perf.begin() // fetchStart precedes the service worker (perftiming.go)
	r := nav.swReg
	req := nav.req
	if r == nil || req.viewSource || req.reader != nil {
		return nav.perf.fetchStream(loader, ctx, nreq)
	}
	u := nreq.URL
	for hop := 0; hop < 20; hop++ {
		key, ok := swTopKey(u)
		if !ok {
			break
		}
		v := r.MatchNavigation(key, u)
		if v == nil {
			break
		}
		id := webapi.NewSWClientID()
		p.sw.mu.Lock()
		p.sw.next = &swReserved{url: u, id: id, ctl: v}
		p.sw.mu.Unlock()
		sreq := swNavRequest(nreq, u, req, id, loader)
		sresp, err := r.HandleFetch(ctx, v, sreq)
		if err != nil {
			return nil, nil, err
		}
		if sresp == nil {
			nreq.URL = u
			return nav.perf.fetchStream(loader, ctx, nreq)
		}
		if sresp.Type == "opaqueredirect" {
			loc := sresp.Header.Get("Location")
			next, perr := u.Parse(loc)
			if loc == "" || perr != nil || (next.Scheme != "http" && next.Scheme != "https") {
				return nil, nil, errSWBadRedirect
			}
			if sresp.Status == 303 || ((sresp.Status == 301 || sresp.Status == 302) && nreq.Method == "POST") {
				nreq.Method, nreq.Body = "GET", nil
			}
			u = next
			continue
		}
		return swNetloadResponse(sresp), nil, nil
	}
	nreq.URL = u
	return nav.perf.fetchStream(loader, ctx, nreq)
}

// swNavRequest builds the FetchEvent request of a navigation.
func swNavRequest(nreq netload.Request, u *url.URL, req navRequest, id string, loader *netload.Loader) *webapi.SWFetchRequest {
	m := nreq.Method
	if m == "" {
		m = "GET"
	}
	h := nreq.Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	sreq := &webapi.SWFetchRequest{URL: u, Method: m, Header: h, Body: nreq.Body, Mode: "navigate",
		Credentials: "include", Cache: "default", Redirect: "manual", ReferrerPolicy: nreq.ReferrerPolicy,
		Destination: "document", IsReload: req.reload, IsHistory: req.traversal, ResultingClientID: id,
		Loader: loader, Initiator: nreq.Initiator, TopLevel: u}
	if req.reload {
		sreq.Cache = "no-cache"
	}
	if nreq.Referrer != nil && !nreq.NoReferrer {
		sreq.Referrer = nreq.Referrer.String()
	}
	sreq.Preload = func(ctx context.Context, header string) (*webapi.SWFetchResponse, error) {
		pr := nreq
		pr.URL = u
		pr.Header = h.Clone()
		pr.Header.Set("Service-Worker-Navigation-Preload", header)
		pr.Redirect = netload.RedirectManual
		resp, err := loader.Fetch(ctx, pr)
		if err != nil {
			return nil, err
		}
		out := &webapi.SWFetchResponse{Type: "basic", URL: resp.URL, Status: resp.Status, StatusText: resp.StatusText,
			Header: resp.Header, Body: resp.Body, Redirected: resp.Redirected}
		for _, x := range resp.URLList {
			out.URLList = append(out.URLList, x.String())
		}
		if resp.Status >= 300 && resp.Status < 400 && resp.Header.Get("Location") != "" {
			out.Type = "opaqueredirect"
		}
		return out, nil
	}
	return sreq
}

// swNetloadResponse converts a worker's response for the engine.
func swNetloadResponse(s *webapi.SWFetchResponse) *netload.Response {
	resp := &netload.Response{URL: s.URL, Status: s.Status, StatusText: s.StatusText, Header: s.Header, Body: s.Body,
		Redirected: s.Redirected}
	if resp.Header == nil {
		resp.Header = http.Header{}
	}
	for _, x := range s.URLList {
		if u, err := url.Parse(x); err == nil {
			resp.URLList = append(resp.URLList, u)
		}
	}
	if len(resp.URLList) == 0 && resp.URL != nil {
		resp.URLList = []*url.URL{resp.URL}
	}
	resp.NoSniff = strings.EqualFold(strings.TrimSpace(strings.Split(resp.Header.Get("X-Content-Type-Options"), ",")[0]), "nosniff")
	computed := netload.SniffMIME(strings.Join(resp.Header.Values("Content-Type"), ", "), resp.NoSniff, resp.Body)
	mt, ok := netload.ParseMIMEType(computed)
	if !ok {
		mt = netload.MIMEType{Type: "application", Subtype: "octet-stream"}
	}
	resp.MIMEType = mt
	resp.ContentType = mt.Essence()
	resp.Charset = strings.ToLower(mt.Param("charset"))
	resp.Method = "GET"
	return resp
}

// swSubresource hands a document's subresource request to its
// controller (fetcher.run, after the CSP gate): handled false sends it
// to the network.
func swSubresource(ctx context.Context, j *fetchJob, loader *netload.Loader) (*netload.Response, bool, error) {
	if j.req.Dest == netload.DestIframe {
		return swFrameNavigate(ctx, j, loader)
	}
	c := swClientOf(j.ctx)
	if c == nil || !c.Controlled() || j.req.URL == nil || (j.req.URL.Scheme != "http" && j.req.URL.Scheme != "https") {
		return nil, false, nil
	}
	m := j.req.Method
	if m == "" {
		m = "GET"
	}
	sreq := &webapi.SWFetchRequest{URL: j.req.URL, Method: m, Header: j.req.Header.Clone(), Body: j.req.Body,
		Mode: "no-cors", Credentials: "include", Cache: "default", Redirect: "follow",
		ReferrerPolicy: j.req.ReferrerPolicy, Destination: swDestName(j.req.Dest), Loader: loader,
		Initiator: j.req.Initiator, TopLevel: j.req.TopLevel}
	if sreq.Header == nil {
		sreq.Header = http.Header{}
	}
	if j.do != nil {
		sreq.Mode = "cors"
		switch j.req.Credentials {
		case netload.CredentialsOmit:
			sreq.Credentials = "omit"
		case netload.CredentialsSameOrigin:
			sreq.Credentials = "same-origin"
		}
	}
	if j.req.Referrer != nil && !j.req.NoReferrer {
		sreq.Referrer = j.req.Referrer.String()
	} else if !j.req.NoReferrer && j.req.Initiator != nil {
		sreq.Referrer = j.req.Initiator.String()
	}
	sresp, err := c.Fetch(ctx, sreq)
	if err != nil {
		return nil, true, err
	}
	if sresp == nil {
		return nil, false, nil
	}
	return swNetloadResponse(sresp), true, nil
}

// swDestName is the Fetch destination name of a netload destination.
func swDestName(d netload.Destination) string {
	if d == netload.DestEmpty {
		return ""
	}
	return d.String()
}

// swRegPtr names the registry type for pendingNav (nav.go).
type swRegPtr = *webapi.SWRegistry

// itoaPtr formats a pointer as an identifier.
func itoaPtr(p any) string { return fmt.Sprintf("%p", p) }

type swError string

func (e swError) Error() string { return string(e) }

const errSWBadRedirect = swError("the service worker's redirect is invalid")

type swFrameKey struct{}

// withSWFrame marks a fetch context as the navigation of frame el
// (frames.go). The value is a weak reference, like the context's
// document (withCSPDoc): the timer of a fetch timeout derived from the
// context stays in the runtime's timer heap until its deadline, and a
// frame element keeps its document, and that one's frame tree, alive.
func withSWFrame(ctx context.Context, el *dom.Node) context.Context {
	return context.WithValue(ctx, swFrameKey{}, weak.Make(el))
}

// swFrameOf returns the frame element ctx navigates (withSWFrame), or
// nil (none, or its document is gone).
func swFrameOf(ctx context.Context) *dom.Node {
	el, _ := ctx.Value(swFrameKey{}).(weak.Pointer[dom.Node])
	return el.Value()
}

// swFrameNavigate sends a frame navigation through the service worker
// whose registration matches the frame's URL in the frame's partition
// (the top-level site), reserving the new document's client.
func swFrameNavigate(ctx context.Context, j *fetchJob, loader *netload.Loader) (*netload.Response, bool, error) {
	el := swFrameOf(j.ctx)
	parent := cspDocOf(j.ctx)
	u := j.req.URL
	if el == nil || parent == nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, false, nil
	}
	p := parent.p
	p.sw.mu.Lock()
	r := p.sw.r
	p.sw.mu.Unlock()
	if r == nil {
		return nil, false, nil
	}
	top, ok := swTopKey(j.req.TopLevel)
	if !ok {
		return nil, false, nil
	}
	own, ok := swTopKey(u)
	if !ok {
		return nil, false, nil
	}
	key := webapi.SWKey{TopSite: top.TopSite, Origin: own.Origin}
	v := r.MatchNavigation(key, u)
	if v == nil {
		return nil, false, nil
	}
	id := webapi.NewSWClientID()
	p.sw.mu.Lock()
	if p.sw.frameNext == nil {
		p.sw.frameNext = map[*dom.Node]*swReserved{}
	}
	if len(p.sw.frameNext) < 256 {
		p.sw.frameNext[el] = &swReserved{url: u, id: id, ctl: v}
	}
	p.sw.mu.Unlock()
	sreq := swNavRequest(j.req, u, navRequest{}, id, loader)
	sreq.Destination = "iframe"
	sreq.TopLevel = j.req.TopLevel
	sresp, err := r.HandleFetch(ctx, v, sreq)
	if err != nil {
		return nil, true, err
	}
	if sresp == nil || sresp.Type == "opaqueredirect" {
		return nil, false, nil // the network (it follows the redirect itself)
	}
	return swNetloadResponse(sresp), true, nil
}

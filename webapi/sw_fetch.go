package webapi

// Service Workers, fetch interception: Handle Fetch for navigations and
// for the requests of controlled clients (the embedder's subresources
// through SWClient.Fetch, fetch() and XMLHttpRequest through doFetch),
// the FetchEvent interface, respondWith's checks and navigation preload.
//
// Security: every check made before a request reaches the network
// (CSP, mixed content, the request's own mode) is made by the caller
// before HandleFetch; a request the content blocker refuses never
// reaches the service worker (it is blocked on the normal path, even if
// the worker would answer it), and the worker's own fetches go through
// the blocker like any other. A navigation whose worker does not answer
// within swNavTimeout is loaded from the network.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"browser/dom"
	"browser/internal/coi"
	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// SWFetchRequest is a request handed to a service worker.
type SWFetchRequest struct {
	URL            *url.URL
	Method         string
	Header         http.Header
	Body           []byte
	Mode           string // navigate, same-origin, no-cors, cors
	Credentials    string // omit, same-origin, include
	Cache          string
	Redirect       string // follow, error, manual (navigations: manual)
	Referrer       string // the referrer URL, "" for none
	ReferrerPolicy string
	Integrity      string
	Destination    string // "", document, iframe, image, script, style, font, ...
	Keepalive      bool
	IsReload       bool
	IsHistory      bool
	// ClientID is the requesting client's id (subresources);
	// ResultingClientID the id reserved for the client a navigation
	// creates (NewSWClientID).
	ClientID, ResultingClientID string
	// Loader is the requester's loader: the content blocker's check.
	Loader *netload.Loader
	// Initiator and TopLevel describe the requester for the blocker.
	Initiator, TopLevel *url.URL
	// Preload, for navigations, makes the navigation request with the
	// Service-Worker-Navigation-Preload header set to header (navigation
	// preload); nil: none.
	Preload func(ctx context.Context, header string) (*SWFetchResponse, error)
}

// SWFetchResponse is a service worker's response. Type is basic, cors,
// opaque or opaqueredirect; for opaque responses Header and Body are the
// unfiltered ones (an <img> can show an opaque image), which the
// embedder must never expose to script.
type SWFetchResponse struct {
	Type       string
	URL        *url.URL // the response URL (the request's when the worker made it up)
	URLList    []string
	Status     int
	StatusText string
	Header     http.Header
	Body       []byte
	Redirected bool
}

// swFetchOutcome is the result of a fetch event.
type swFetchOutcome struct {
	resp     *netResponse
	err      error
	fallback bool
}

// swFetchState is a FetchEvent's state (worker goroutine).
type swFetchState struct {
	w          *Window
	req        *SWFetchRequest
	entered    bool // respondWith called
	sent       bool
	out        chan swFetchOutcome
	handledRes func(js.Value)
	handledRej func(js.Value)
}

func (fs *swFetchState) send(o swFetchOutcome) {
	if fs.sent {
		return
	}
	fs.sent = true
	fs.out <- o
	if o.fallback || o.err != nil {
		fs.handledRej(fs.w.ErrorValue(TypeErr("The fetch event was not handled.")))
	} else {
		fs.handledRes(js.Undefined)
	}
}

// swPreload is a navigation preload request in flight.
type swPreload struct {
	done chan struct{}
	resp *SWFetchResponse
	err  error
	used atomic.Bool
}

// HandleFetch dispatches a navigation request to v (MatchNavigation).
// It returns (nil, nil) when the request goes to the network, an error
// for a network error.
func (r *SWRegistry) HandleFetch(ctx context.Context, v *ServiceWorkerVersion, req *SWFetchRequest) (*SWFetchResponse, error) {
	if r == nil || v == nil || v.v == nil || req == nil || req.URL == nil {
		return nil, nil
	}
	resp, handled, err := r.dispatchFetch(ctx, v.v, req)
	if !handled {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return swResponseOut(resp, req.URL), nil
}

// Fetch dispatches a request of the client to its controller. It
// returns (nil, nil) when the request goes to the network (not
// controlled, no fetch handler, fallback), an error for a network
// error.
func (c *SWClient) Fetch(ctx context.Context, req *SWFetchRequest) (*SWFetchResponse, error) {
	if c == nil || req == nil || req.URL == nil || c.closed.Load() {
		return nil, nil
	}
	v := c.ctl.Load()
	if v == nil || !swFetchScheme(req.URL) {
		return nil, nil
	}
	req.ClientID = c.id
	resp, handled, err := c.r.dispatchFetch(ctx, v, req)
	if !handled {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return swResponseOut(resp, req.URL), nil
}

// swFetchScheme reports whether requests to u can go to a service
// worker (http and https only: data:, blob:, about: never do).
func swFetchScheme(u *url.URL) bool {
	s := strings.ToLower(u.Scheme)
	return s == "http" || s == "https"
}

// swResponseOut converts a worker's response for the embedder.
func swResponseOut(nr *netResponse, reqURL *url.URL) *SWFetchResponse {
	src := nr
	if (nr.typ == "opaque" || nr.typ == "opaqueredirect") && nr.internal != nil {
		src = nr.internal
	}
	out := &SWFetchResponse{Type: nr.typ, Status: src.status, StatusText: src.statusText, Body: src.body, Redirected: nr.redirected}
	if out.Type == "default" {
		out.Type = "basic"
	}
	if src.header != nil {
		out.Header = src.header.toHTTP()
	} else {
		out.Header = http.Header{}
	}
	out.URLList = append(out.URLList, src.urlList...)
	if src.url != "" {
		out.URL, _ = url.Parse(src.url)
	}
	if out.URL == nil {
		u := netload.StripFragment(reqURL)
		out.URL = u
	}
	if len(out.URLList) == 0 {
		out.URLList = []string{out.URL.String()}
	}
	return out
}

// swResponseIn converts an embedder's response (navigation preload) to
// a netResponse for the worker's realm.
func swResponseIn(sr *SWFetchResponse) *netResponse {
	nr := &netResponse{typ: sr.Type, status: sr.Status, statusText: sr.StatusText, body: sr.Body, redirected: sr.Redirected}
	if nr.typ == "" {
		nr.typ = "basic"
	}
	nr.urlList = append(nr.urlList, sr.URLList...)
	if sr.URL != nil {
		nr.url = netload.StripFragment(sr.URL).String()
	}
	h := headersFromHTTP(sr.Header)
	h.del("set-cookie")
	h.del("set-cookie2")
	nr.header = h
	nr.nullBody = len(sr.Body) == 0 && isNullBodyStatus(sr.Status)
	if nr.typ == "opaqueredirect" {
		in := *nr
		nr.internal = &in
		nr.header, nr.body, nr.status, nr.statusText, nr.nullBody = &headers{}, nil, 0, "", true
	}
	return nr
}

// swNetRequest routes a window's fetch()/XMLHttpRequest request through
// its controlling service worker (doFetch), and marks requests of a
// service worker realm to keep opaque responses' internals.
func (w *Window) swNetRequest(nr *netRequest, dest string) {
	if w.wk != nil {
		if w.wk.sw != nil {
			nr.keepInternal = true
		}
		return
	}
	if c := w.swClient; c != nil {
		nr.sw, nr.swDest = c, dest
	}
}

// interceptFetch implements doFetch's service worker step for a
// controlled window's request.
func (c *SWClient) interceptFetch(ctx context.Context, nr *netRequest) (*netResponse, bool, error) {
	v := c.ctl.Load()
	if v == nil || c.closed.Load() || nr.url == nil || !swFetchScheme(nr.url) {
		return nil, false, nil
	}
	req := &SWFetchRequest{
		URL: nr.url, Method: nr.method, Header: nr.header.Clone(), Body: nr.body, Mode: nr.mode,
		Credentials: nr.credentials, Cache: nr.cache, Redirect: nr.redirect, ReferrerPolicy: nr.refPolicy,
		Integrity: nr.integrity, Destination: nr.swDest, ClientID: c.id, Loader: nr.loader,
		Initiator: nr.docURL, TopLevel: nr.topURL,
	}
	switch nr.referrer {
	case "":
	case "client":
		if nr.docURL != nil {
			req.Referrer = netload.StripFragment(nr.docURL).String()
		}
	default:
		req.Referrer = nr.referrer
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	resp, handled, err := c.r.dispatchFetch(ctx, v, req)
	if !handled {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, &netError{msg: err.Error()}
	}
	if resp.typ == "opaque" {
		var coep coi.EmbedderPolicy
		var rep func(level, msg string)
		if nr.coi != nil {
			coep, rep = nr.coi.coep, nr.coi.report
		}
		ru := nr.url
		hdr := http.Header{}
		org := nr.org
		creds := true // fail closed when credentials status is unknown (e.g. cached opaque response)
		if resp.internal != nil {
			if resp.internal.url != "" {
				if pu, perr := url.Parse(resp.internal.url); perr == nil {
					ru = pu
				}
			}
			if resp.internal.header != nil {
				hdr = resp.internal.header.toHTTP()
			}
			creds = resp.internal.credsIncluded
		} else {
			if resp.url != "" {
				if pu, perr := url.Parse(resp.url); perr == nil {
					ru = pu
				}
			}
			// An opaque response without internal metadata (e.g. from Cache
			// Storage) is cross-origin by definition even if the intercepted
			// request URL was same-origin; use an opaque origin so CORP and
			// COEP require-corp / credentialless fail closed.
			org = origin.NewOpaque()
		}
		v := coi.CheckCORP(coi.CORPCheck{
			Origin: org, Embedder: coep, URL: ru,
			Header: hdr, CredentialsIncluded: creds,
		})
		if v.ReportOnly && rep != nil {
			rep("warn", "[Report Only] "+coi.CORPBlockMessage(v, ru))
		}
		if !v.Allowed {
			if rep != nil {
				rep("error", coi.CORPBlockMessage(v, ru))
			}
			return nil, true, &netError{msg: "net::ERR_BLOCKED_BY_RESPONSE"}
		}
	}
	out := *resp
	out.internal = nil
	if out.typ == "default" {
		out.typ = "basic"
	}
	if out.url == "" {
		out.url = netload.StripFragment(nr.url).String()
	}
	if len(out.urlList) == 0 {
		out.urlList = []string{out.url}
	}
	if out.header == nil {
		out.header = &headers{}
	}
	if nr.integrity != "" {
		if ierr := checkIntegrity(nr.integrity, out.body, out.typ != "opaque" && out.typ != "opaqueredirect", nr.url, nr.sriLog); ierr != nil {
			return nil, true, &netError{msg: ierr.Error(), sri: true}
		}
	}
	return &out, true, nil
}

// swBlockedByClient reports whether the content blocker refuses req:
// such a request skips the service worker (and fails on the network
// path).
func swBlockedByClient(ctx context.Context, req *SWFetchRequest) bool {
	l := req.Loader
	if l == nil || l.Blocker == nil {
		return false
	}
	lr := &netload.Request{URL: req.URL, Method: req.Method, Header: req.Header, Dest: swDestination(req.Destination),
		Initiator: req.Initiator, TopLevel: req.TopLevel}
	if d, ok := l.Blocker.(netload.Decider); ok {
		return d.Decide(ctx, lr, req.URL).Block
	}
	return l.Blocker.Block(ctx, lr, req.URL, netload.BlockFetch)
}

// swDestination maps a request destination to netload's.
func swDestination(d string) netload.Destination {
	switch d {
	case "document":
		return netload.DestDocument
	case "iframe", "frame":
		return netload.DestIframe
	case "style":
		return netload.DestStyle
	case "script", "worker", "sharedworker", "serviceworker":
		return netload.DestScript
	case "image":
		return netload.DestImage
	case "font":
		return netload.DestFont
	case "audio", "video", "track":
		return netload.DestMedia
	case "object", "embed":
		return netload.DestObject
	}
	return netload.DestEmpty
}

var errSWNetwork = errors.New("the service worker's response was a network error")

// dispatchFetch implements Handle Fetch: handled false sends the
// request to the network; otherwise resp or a network error.
func (r *SWRegistry) dispatchFetch(ctx context.Context, v *swVersion, req *SWFetchRequest) (*netResponse, bool, error) {
	r.mu.Lock()
	reg := v.reg
	hasFetch := v.hasFetch
	gone := r.closed || v.state == "redundant"
	preloadOn, preloadHdr := reg.navPreload, reg.navPreloadHeader
	r.mu.Unlock()
	if gone || !hasFetch {
		return nil, false, nil
	}
	if swBlockedByClient(ctx, req) {
		return nil, false, nil
	}
	navigate := req.Mode == "navigate"
	var pre *swPreload
	if navigate && preloadOn && req.Preload != nil && req.Method == "GET" {
		pre = &swPreload{done: make(chan struct{})}
		if preloadHdr == "" {
			preloadHdr = "true"
		}
		go func() {
			defer close(pre.done)
			pre.resp, pre.err = req.Preload(ctx, preloadHdr)
		}()
	}
	evCtx := ctx
	if navigate {
		var cancel context.CancelFunc
		evCtx, cancel = context.WithTimeout(ctx, swNavTimeout)
		defer cancel()
	}
	out := make(chan swFetchOutcome, 1)
	done, err := r.runEvent(evCtx, v, swStartTimeout, func(sw *Window, finish func()) {
		sw.swDispatchFetch(req, pre, out, finish)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		// the worker could not start (blocked, failed, timed out): the
		// network, as Chromium does
		return r.fetchFallback(ctx, pre)
	}
	var o swFetchOutcome
	select {
	case o = <-out:
	case <-done:
		select {
		case o = <-out:
		default:
			o = swFetchOutcome{err: errSWStopped}
		}
	case <-evCtx.Done():
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		r.console(reg.key, "warn", "The service worker of scope "+reg.scopeStr+" did not answer the navigation to "+
			redactForConsole(req.URL)+" in time: it is loaded from the network.")
		return r.fetchFallback(ctx, pre)
	}
	if o.fallback {
		return r.fetchFallback(ctx, pre)
	}
	if o.err != nil {
		return nil, true, o.err
	}
	return o.resp, true, nil
}

// fetchFallback is the network path of a fetch event that did not
// respond: a navigation preload response if one was made, else the
// network.
func (r *SWRegistry) fetchFallback(ctx context.Context, pre *swPreload) (*netResponse, bool, error) {
	if pre == nil || pre.used.Load() {
		return nil, false, nil
	}
	select {
	case <-pre.done:
	case <-ctx.Done():
		return nil, true, ctx.Err()
	}
	if pre.err != nil || pre.resp == nil {
		return nil, false, nil
	}
	return swResponseIn(pre.resp), true, nil
}

// swDispatchFetch creates and dispatches the FetchEvent (worker loop).
func (w *Window) swDispatchFetch(req *SWFetchRequest, pre *swPreload, out chan swFetchOutcome, finish func()) {
	fs := &swFetchState{w: w, req: req, out: out}
	hp, hres, hrej := w.NewPromise()
	fs.handledRes, fs.handledRej = hres, hrej
	noop := func(js.Value) {}
	w.whenSettled(hp.Value(), noop, noop) // no unhandled rejection report
	pv := js.Undefined
	if pre == nil {
		pv = w.ResolvedPromise(js.Undefined)
	} else {
		pp, pres, prej := w.NewPromise()
		pv = pp.Value()
		go func() {
			<-pre.done
			w.Post("networking", func() {
				if pre.err != nil || pre.resp == nil {
					msg := "The service worker navigation preload request failed with a network error."
					prej(w.ErrorValue(DOMErr("NetworkError", msg)))
					return
				}
				pre.used.Store(true) // the worker has it: no fallback use
				nr := swResponseIn(pre.resp)
				resolveVal := w.newResponseObject(nr, guardImmutable)
				pres(resolveVal)
			})
		}()
		w.whenSettled(pv, noop, noop)
	}
	rq := &request{
		method: req.Method, url: req.URL.String(), headers: headersFromHTTP(req.Header), mode: req.Mode,
		credentials: req.Credentials, cache: req.Cache, redirect: req.Redirect, referrer: req.Referrer,
		refPolicy: req.ReferrerPolicy, integrity: req.Integrity, keepalive: req.Keepalive,
		destination: req.Destination, reload: req.IsReload, history: req.IsHistory,
	}
	for _, def := range [...]struct {
		p   *string
		val string
	}{{&rq.method, "GET"}, {&rq.mode, "no-cors"}, {&rq.credentials, "include"}, {&rq.cache, "default"}, {&rq.redirect, "follow"}} {
		if *def.p == "" {
			*def.p = def.val
		}
	}
	rq.headers.guard = guardImmutable
	rq.body = body{null: len(req.Body) == 0, data: req.Body}
	rq.hobj = w.newHeadersObject(rq.headers)
	rq.signal = w.NewAbortSignal()
	rqv := w.rt.NewHostObject(w.classes["Request"].JS, rq).Value()
	d := &EventData{Values: map[string]js.Value{
		"request": rqv, "clientId": Str(req.ClientID), "resultingClientId": Str(req.ResultingClientID),
		"replacesClientId": Str(""), "preloadResponse": pv, "handled": hp.Value(),
	}}
	st := &swEventState{done: func(bool) { finish() }, fetch: fs}
	w.swDispatchState(st, "fetch", "FetchEvent", true, d)
}

// swFetchDispatched runs after the FetchEvent's dispatch: without
// respondWith the request falls back to the network, or fails if a
// listener canceled the event.
func (w *Window) swFetchDispatched(st *swEventState) {
	fs := st.fetch
	if fs.entered {
		return
	}
	if st.ev.DefaultPrevented() {
		w.consoleOut("error", "The FetchEvent for \""+redactForConsole(fs.req.URL)+"\" resulted in a network error response: preventDefault() was called without calling respondWith().")
		fs.send(swFetchOutcome{err: errSWNetwork})
		return
	}
	fs.send(swFetchOutcome{fallback: true})
}

// swRespond handles respondWith's promise result (worker loop).
func (w *Window) swRespond(st *swEventState, ok bool, v js.Value) {
	fs := st.fetch
	req := fs.req
	fail := func(why string) {
		w.consoleOut("error", "The FetchEvent for \""+redactForConsole(req.URL)+"\" resulted in a network error response: "+why)
		fs.send(swFetchOutcome{err: errSWNetwork})
	}
	if !ok {
		fail("the promise was rejected.")
		return
	}
	var rs *response
	if o := v.Object(); o != nil {
		rs, _ = o.Host().(*response)
	}
	switch {
	case rs == nil:
		fail("an object that was not a Response was passed to respondWith().")
		return
	case rs.nr.typ == "error":
		fail("a Response whose \"type\" is \"error\" was passed to respondWith().")
		return
	case w.bodyUnusable(&rs.body):
		fail("a Response whose \"bodyUsed\" is \"true\" cannot be used to satisfy a request.")
		return
	case rs.nr.typ == "opaque" && req.Mode != "no-cors":
		fail("an \"opaque\" response was used for a request whose type is not no-cors")
		return
	case rs.nr.typ == "opaqueredirect" && req.Redirect != "manual":
		fail("an \"opaqueredirect\" type response was used for a request whose redirect mode is not \"manual\".")
		return
	case rs.nr.typ == "cors" && req.Mode == "same-origin":
		fail("a \"cors\" type response was used for a request whose mode is \"same-origin\".")
		return
	case req.Redirect != "follow" && len(rs.nr.urlList) > 1:
		fail("a redirected response was used for a request whose redirect mode is not \"follow\".")
		return
	}
	nr := *rs.nr
	nr.header = rs.nr.header.clone()
	st.pending++ // the event lasts until the body is read
	end := func() {
		st.pending--
		w.swMaybeFinish(st)
	}
	w.readBodyAll(&rs.body, func(data []byte) {
		nr.body = data
		nr.nullBody = data == nil
		nr.stream = nil
		fs.send(swFetchOutcome{resp: &nr})
		end()
	}, func(js.Value) {
		fail("the response body could not be read.")
		end()
	})
}

// installFetchEventClass defines FetchEvent.
func (w *Window) installFetchEventClass(mk func(name, parent string, init func(c *Call, e *dom.Event, d *EventData, dict *js.Object)) *Class,
	evh func(c *Call) *dom.Event, dataOf func(e *dom.Event) *EventData) {
	fe := mk("FetchEvent", "ExtendableEvent", func(c *Call, e *dom.Event, d *EventData, dict *js.Object) {
		var rq js.Value = js.Undefined
		if dict != nil {
			rq = c.Get(dict, "request")
		}
		if o := rq.Object(); o == nil {
			if rq.IsUndefined() {
				c.TypeError("Failed to construct 'FetchEvent': Failed to read the 'request' property from 'FetchEventInit': Required member is undefined.")
			}
			c.TypeError("Failed to construct 'FetchEvent': Failed to read the 'request' property from 'FetchEventInit': Failed to convert value to 'Request'.")
		} else if _, ok := o.Host().(*request); !ok {
			c.TypeError("Failed to construct 'FetchEvent': Failed to read the 'request' property from 'FetchEventInit': Failed to convert value to 'Request'.")
		}
		d.Values["request"] = rq
		str := func(k string) js.Value {
			if dict != nil {
				if v := c.Get(dict, k); !v.IsUndefined() {
					return Str(w.toStr(v))
				}
			}
			return Str("")
		}
		d.Values["clientId"] = str("clientId")
		d.Values["resultingClientId"] = str("resultingClientId")
		d.Values["replacesClientId"] = str("replacesClientId")
		pv := js.Undefined
		if dict != nil {
			pv = c.Get(dict, "preloadResponse")
		}
		if pv.IsUndefined() {
			pv = w.ResolvedPromise(js.Undefined)
		} else if p, err := w.callHelper("makePromiseResolved", pv); err == nil {
			pv = p
		}
		d.Values["preloadResponse"] = pv
		hp, _, _ := w.NewPromise()
		d.Values["handled"] = hp.Value()
	})
	val := func(name string) Fn {
		return func(c *Call) js.Value {
			if v, ok := dataOf(evh(c)).Values[name]; ok {
				return v
			}
			return js.Undefined
		}
	}
	for _, k := range []string{"request", "clientId", "resultingClientId", "replacesClientId", "preloadResponse", "handled"} {
		fe.Getter(k, val(k))
	}
	fe.Method("respondWith", 1, func(c *Call) js.Value {
		c.Need(1)
		ev := evh(c)
		st := w.swEventOf(ev)
		if st == nil || st.fetch == nil || !ev.IsTrusted || !st.dispatching {
			c.DOMError("InvalidStateError", "Failed to execute 'respondWith' on 'FetchEvent': The event handler is already finished.")
		}
		if st.fetch.entered {
			c.DOMError("InvalidStateError", "Failed to execute 'respondWith' on 'FetchEvent': The event has already been responded to.")
		}
		st.fetch.entered = true
		ev.StopPropagation()
		ev.StopImmediatePropagation()
		w.swWaitUntil(c, ev, c.Arg(0), func(ok bool, v js.Value) { w.swRespond(st, ok, v) })
		return js.Undefined
	})
}

// swSameOrigin reports whether u has the origin o.
func swSameOrigin(o origin.Origin, u *url.URL) bool { return u != nil && origin.SameOriginURL(o, u) }

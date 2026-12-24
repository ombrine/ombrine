package webapi

// EventSource (HTML "Server-sent events"), matching Chromium.
//
// Each EventSource has one goroutine for its whole life: it fetches the
// stream (secfetch, CORS mode, credentials per withCredentials, cache
// mode no-store, "Accept: text/event-stream", Last-Event-ID on
// reconnection), parses it (sse_parse.go) and posts the events to the
// event loop in order; between connections it waits the reconnection
// time. Responses are netload Live streams: handed over at the headers,
// no fetch timeout once they arrived.
//
// Outcome of a connection attempt (Chromium's EventSource):
//   - 200 with Content-Type text/event-stream (charset absent or utf-8):
//     announce (readyState OPEN, open event), then events;
//   - any other status (204 included) or type: fail the connection
//     (readyState CLOSED, error event, no reconnection);
//   - a CORS/policy failure, a blocked or invalid request: fail;
//   - a network error, or the end of the stream: reestablish
//     (readyState CONNECTING, error event, wait, connect again with
//     Last-Event-ID).
//
// Bounds (hostile servers): a line or an event's data above
// sseMaxBuffer fails the connection; at most esMaxPending event batches
// (esMaxPendingBytes of data) are posted and not yet delivered, beyond
// which reading pauses (TCP backpressure), and they are charged to the
// page's network budget; the reconnection time is clamped to
// [esMinRetry, esMaxRetry]; at most esMaxPerPage / esMaxPerHost
// EventSources per page and esMaxProcess in the process are connected
// (beyond: the connection fails at once, as WebSocket does).
//
// Lifetime: the connection lives no longer than its window (Window.Close
// cancels w.ctx); a connected EventSource keeps the document out of the
// back/forward cache ("outstanding-network-request-others"), and the
// goroutine keeps the object alive while it is not CLOSED.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
)

const (
	esConnecting = 0
	esOpen       = 1
	esClosed     = 2

	esDefaultRetry    = 3 * time.Second // Chromium's default reconnection time
	esMinRetry        = 200 * time.Millisecond
	esMaxRetry        = 24 * time.Hour
	esMaxPending      = 64      // posted, undelivered event batches
	esMaxPendingBytes = 8 << 20 // their data bytes
	esBudgetWait      = 30 * time.Second
	esMaxPerPage      = 32
	esMaxPerHost      = 16
	esMaxProcess      = 256
)

var esProcessCount atomic.Int64

// esCounts counts a page's connected EventSources (netBudget.es, under
// netBudget.mu).
type esCounts struct {
	n      int
	host   map[string]int
	window map[*Window]int // per window: back/forward cache blocker
}

func (b *netBudget) esAcquire(w *Window, host string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := &b.es
	if c.n >= esMaxPerPage || c.host[host] >= esMaxPerHost {
		return false
	}
	if esProcessCount.Add(1) > esMaxProcess {
		esProcessCount.Add(-1)
		return false
	}
	if c.host == nil {
		c.host, c.window = map[string]int{}, map[*Window]int{}
	}
	c.n++
	c.host[host]++
	c.window[w]++
	return true
}

func (b *netBudget) esRelease(w *Window, host string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := &b.es
	c.n--
	if c.host[host]--; c.host[host] <= 0 {
		delete(c.host, host)
	}
	if c.window[w]--; c.window[w] <= 0 {
		delete(c.window, w)
	}
	esProcessCount.Add(-1)
}

// eventSourcesOpen reports whether w has a connected EventSource
// (bfcache.go).
func (w *Window) eventSourcesOpen() bool {
	b := w.netBudget()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.es.window[w] > 0
}

type eventSource struct {
	Target
	w         *Window
	url       string
	withCreds bool
	state     int // event loop only
	conn      *esConn
}

// esConn is the goroutine side of an EventSource.
type esConn struct {
	ctx     context.Context
	cancel  context.CancelFunc
	closed  atomic.Bool // close() was called, or the connection failed
	release func()      // returns the connection count (once)

	mu        sync.Mutex
	pend      int
	pendBytes int64
	drained   chan struct{} // closed and replaced on each delivery
	nb        *netBudget
	csp       *csp.List // the creator's CSP list: redirect hops are checked (nil: none)
}

func (w *Window) installEventSource() {
	cl := w.DefineClass("EventSource", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(c.Str(0), base)
		if !ok {
			c.DOMError("SyntaxError", "Failed to construct 'EventSource': Cannot open an EventSource to '"+c.Str(0)+"'. The URL is invalid.")
		}
		withCreds := false
		if init := c.Arg(1); !init.IsNullish() {
			o := init.Object()
			if o == nil {
				c.TypeError("Failed to construct 'EventSource': The provided value is not of type 'EventSourceInit'.")
			}
			withCreds = c.RT.ToBoolean(c.Get(o, "withCredentials"))
		}
		es := &eventSource{w: w, url: rec.String(), withCreds: withCreds}
		es.SetJSObject(c.This.Object())
		c.This.Object().SetHost(es)
		w.esStart(es)
		return js.Undefined
	}, 1)
	cl.Const("CONNECTING", esConnecting).Const("OPEN", esOpen).Const("CLOSED", esClosed)
	eh := func(c *Call) *eventSource { return HostAs[*eventSource](c) }
	cl.Getter("url", func(c *Call) js.Value { return Str(eh(c).url) })
	cl.Getter("withCredentials", func(c *Call) js.Value { return Bool(eh(c).withCreds) })
	cl.Getter("readyState", func(c *Call) js.Value { return Int(eh(c).state) })
	cl.Handlers("open", "message", "error")
	cl.Method("close", 0, func(c *Call) js.Value {
		es := eh(c)
		es.state = esClosed
		if es.conn != nil {
			es.conn.stop()
		}
		return js.Undefined
	})
}

// stop ends the connection (close(), failure): no more events, no
// reconnection.
func (c *esConn) stop() {
	c.closed.Store(true)
	c.cancel()
	c.release()
}

// esStart starts the connection goroutine of a new EventSource.
func (w *Window) esStart(es *eventSource) {
	ctx, cancel := context.WithCancel(w.ctx)
	nb := w.netBudget()
	conn := &esConn{ctx: ctx, cancel: cancel, nb: nb, drained: make(chan struct{}), release: func() {}}
	es.conn = conn
	u, err := netload.ParseURL(es.url)
	if err == nil {
		// CSP (csp.go): upgrade-insecure-requests, then connect-src; a
		// blocked EventSource fails from a task (readyState CLOSED and an
		// error event), as in Chromium
		u = w.cspUpgrade(u)
		if !w.cspAllowsRequest(csp.ConnectSrc, u) {
			conn.closed.Store(true)
			cancel()
			w.Post("networking", func() { w.esFail(es) })
			return
		}
		conn.csp = w.CSPList()
	}
	host := netHostKey(u)
	if err != nil || !nb.esAcquire(w, host) {
		msg := "the URL is invalid"
		if err == nil {
			msg = fmt.Sprintf("Insufficient resources (at most %d EventSources per page, %d per host)", esMaxPerPage, esMaxPerHost)
		}
		conn.closed.Store(true)
		cancel()
		w.Post("networking", func() {
			w.consoleOut("error", "EventSource connection to '"+es.url+"' failed: "+msg)
			w.esFail(es)
		})
		return
	}
	var once sync.Once
	conn.release = func() { once.Do(func() { nb.esRelease(w, host) }) }
	docURL, org := w.netContext()
	tmpl := secfetch.Request{
		URL: u, Method: "GET", Dest: netload.DestEmpty, Mode: secfetch.CORS, Credentials: secfetch.CredSameOrigin,
		Origin: org, Initiator: docURL, TopLevel: w.topDocURL(), InitiatorAddressSpace: w.addrSpace(),
		Cache: netload.CacheNoStore, Live: true, CrossSiteAncestor: w.crossSiteAncestor(),
		ReferrerPolicy: w.docReferrerPolicy(), // referrer.go
	}
	if ref := w.clientReferrer("client"); ref != "client" { // srcdoc, opaque origin (referrer.go)
		tmpl.Referrer, _ = netload.ParseURL(ref)
		tmpl.NoReferrer = ref == ""
	}
	if org.IsZero() {
		tmpl.Origin = origin.NewOpaque()
	}
	if tmpl.TopLevel == nil {
		tmpl.TopLevel = docURL
	}
	if es.withCreds {
		tmpl.Credentials = secfetch.CredInclude
	}
	ld := w.host.Loader()
	go func() {
		defer cancel()
		defer conn.release()
		defer func() {
			if r := recover(); r != nil {
				conn.post(w, 0, func() {
					w.consoleOut("error", fmt.Sprintf("EventSource: internal error: %v", r))
					w.esFail(es)
				})
			}
		}()
		w.esRun(es, conn, tmpl, ld)
	}()
}

// esOutcome is the end of one connection attempt.
type esOutcome int

const (
	esReconnect esOutcome = iota
	esFailed              // the fail task is posted
	esGone                // closed, or the window went away
)

// esRun is the connection goroutine: connect, read, reconnect.
func (w *Window) esRun(es *eventSource, conn *esConn, tmpl secfetch.Request, ld *netload.Loader) {
	p := newSSEParser()
	retry := esDefaultRetry
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			t := time.NewTimer(retry)
			select {
			case <-t.C:
			case <-conn.ctx.Done():
				t.Stop()
				return
			}
		}
		if conn.closed.Load() || !w.freezeGate() {
			return
		}
		p.Reset()
		switch w.esConnectOnce(es, conn, tmpl, ld, p, &retry) {
		case esFailed, esGone:
			return
		}
		if conn.closed.Load() {
			return
		}
		// reestablish: readyState CONNECTING and an error event, then
		// wait the reconnection time
		if !conn.post(w, 0, func() {
			if es.state == esClosed {
				return
			}
			es.state = esConnecting
			w.FireEvent(es, "error", false, false)
		}) {
			return
		}
	}
}

// esFutile reports request errors that a reconnection cannot fix (the
// connection fails instead).
func esFutile(err error) bool {
	if secfetch.IsPolicyError(err) || errors.Is(err, errCSPBlocked) {
		return true
	}
	for _, e := range []error{netload.ErrBlockedByClient, netload.ErrMixedContent, netload.ErrFileNotAllowed,
		netload.ErrUnsupportedScheme, netload.ErrCredentialsInURL, netload.ErrBadRedirect, netload.ErrTooManyRedirects,
		netload.ErrRedirect, netload.ErrBadPort, netload.ErrLocalNetworkAccess, netload.ErrCloudMetadata,
		netload.ErrInvalidURL, netload.ErrBadDataURL, netload.ErrHTTPSOnly, netload.ErrProtectedPath,
		netload.ErrUnsupportedEncoding, netload.ErrTooManyEncodings, netload.ErrTooLarge, netload.ErrDecompressionBomb} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// esHeaderValue reports bytes net/http allows in a header value (an
// event ID that is not is not sent: the request would fail every time).
func esHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

// esConnectOnce makes one connection and reads it to its end.
func (w *Window) esConnectOnce(es *eventSource, conn *esConn, tmpl secfetch.Request, ld *netload.Loader, p *sseParser, retry *time.Duration) esOutcome {
	fail := func(msg string) esOutcome {
		conn.closed.Store(true)
		conn.post(w, 0, func() {
			if msg != "" {
				w.consoleOut("error", msg)
			}
			w.esFail(es)
		})
		return esFailed
	}
	if ld == nil {
		return fail("EventSource: no network loader")
	}
	req := tmpl
	req.Header = http.Header{
		"Accept":         {"text/event-stream"},
		"Cache-Control":  {"no-cache"},
		"Sec-Fetch-Mode": {"cors"},
	}
	if p.LastID != "" && esHeaderValue(p.LastID) {
		req.Header.Set("Last-Event-ID", p.LastID)
	}
	cspSecfetch(&req, conn.csp, csp.Request{Directive: csp.ConnectSrc}, w.cspPostReport) // redirects (csp.go)
	resp, stream, err := secfetch.FetchStream(conn.ctx, ld, req)
	if err != nil {
		if conn.closed.Load() || conn.ctx.Err() != nil {
			return esGone
		}
		if esFutile(err) {
			return fail("EventSource's request to '" + redactURL(tmpl.URL) + "' failed: " + strings.TrimPrefix(err.Error(), "netload: "))
		}
		return esReconnect
	}
	if stream != nil {
		defer stream.Close()
	}
	if conn.csp != nil {
		r := cspCheckHops(conn.csp, csp.Request{Directive: csp.ConnectSrc}, resp.URLList) // silent: the hook reported
		if !r.Allowed {
			return fail("") // a redirect hop connect-src blocks
		}
	}
	ct := resp.Header.Values("Content-Type")
	mt, okType := netload.ExtractMIMEType(ct)
	switch {
	case resp.Status != 200:
		return fail("")
	case !okType || mt.Essence() != "text/event-stream":
		ess := ""
		if okType {
			ess = mt.Essence()
		}
		return fail(`EventSource's response has a MIME type ("` + ess + `") that is not "text/event-stream". Aborting the connection.`)
	case mt.Param("charset") != "" && !strings.EqualFold(mt.Param("charset"), "utf-8"):
		return fail(`EventSource's response has a charset ("` + mt.Param("charset") + `") that is not UTF-8. Aborting the connection.`)
	}
	evOrigin := "null"
	if resp.URL != nil {
		evOrigin = origin.FromURL(resp.URL).Serialize()
	}
	// announce the connection
	if !conn.post(w, 0, func() {
		if es.state == esClosed {
			return
		}
		es.state = esOpen
		w.FireEvent(es, "open", false, false)
	}) {
		return esGone
	}
	feed := func(b []byte) esOutcome {
		evs, perr := p.Feed(b)
		if p.Retry >= 0 {
			*retry = min(max(time.Duration(min(p.Retry, int64(esMaxRetry/time.Millisecond)))*time.Millisecond, esMinRetry), esMaxRetry)
		}
		if len(evs) > 0 && !w.esDeliver(es, conn, evs, evOrigin) {
			return esGone
		}
		if perr != nil {
			return fail("EventSource connection to '" + es.url + "' failed: " + perr.Error())
		}
		return esReconnect // keep reading
	}
	if len(resp.Body) > 0 {
		if o := feed(resp.Body); o != esReconnect {
			return o
		}
	}
	if stream == nil {
		return esReconnect // complete body (data: URL): reconnect
	}
	for {
		b, err := stream.Next()
		if len(b) > 0 {
			if o := feed(b); o != esReconnect {
				return o
			}
		}
		if err != nil {
			if conn.closed.Load() || conn.ctx.Err() != nil {
				return esGone
			}
			if errors.Is(err, netload.ErrDecompressionBomb) || errors.Is(err, netload.ErrTooLarge) {
				return fail("EventSource connection to '" + es.url + "' failed: " + err.Error())
			}
			return esReconnect // end of stream or network error
		}
	}
}

// redactURL is the URL without credentials, query and fragment.
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	return redactForConsole(u)
}

// esDeliver posts a batch of events, waiting for room in the pending
// bounds. It reports false if the connection went away meanwhile.
func (w *Window) esDeliver(es *eventSource, conn *esConn, evs []sseEvent, evOrigin string) bool {
	var n int64
	for _, e := range evs {
		n += int64(len(e.Data) + len(e.Type) + len(e.LastEventID) + 64)
	}
	return conn.post(w, n, func() {
		for _, e := range evs {
			if es.state == esClosed {
				return
			}
			w.FireEventData(es, e.Type, "MessageEvent", false, false, &EventData{Origin: evOrigin, LastEventID: e.LastEventID,
				Values: map[string]js.Value{"data": Str(e.Data), "source": js.Null, "ports": w.NewArray()}})
		}
	})
}

// post queues fn on the event loop as one pending batch of n bytes,
// waiting while the pending bounds are reached (backpressure) and for
// room in the page's budget. It reports false if the connection went
// away first.
func (c *esConn) post(w *Window, n int64, fn func()) bool {
	for {
		c.mu.Lock()
		if c.pend == 0 || c.pend < esMaxPending && c.pendBytes+n <= esMaxPendingBytes {
			c.pend++
			c.pendBytes += n
			c.mu.Unlock()
			break
		}
		ch := c.drained
		c.mu.Unlock()
		select {
		case <-ch:
		case <-c.ctx.Done():
			return false
		}
	}
	charged := n > 0 && c.nb.waitCharge(n, esBudgetWait, c.ctx.Done())
	if n > 0 && !charged {
		c.done(n, false)
		return false
	}
	w.Post("networking", func() {
		c.done(n, charged)
		fn()
	})
	return true
}

// done ends a pending batch.
func (c *esConn) done(n int64, charged bool) {
	c.mu.Lock()
	c.pend--
	c.pendBytes -= n
	close(c.drained)
	c.drained = make(chan struct{})
	c.mu.Unlock()
	if charged {
		c.nb.uncharge(n)
	}
}

// esFail is "fail the connection" (event loop).
func (w *Window) esFail(es *eventSource) {
	if es.state == esClosed {
		return
	}
	es.state = esClosed
	if es.conn != nil {
		es.conn.stop()
	}
	w.FireEvent(es, "error", false, false)
}

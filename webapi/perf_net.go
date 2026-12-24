package webapi

// Network timing collection for Resource Timing: NetTimer records the
// phases of a fetch through net/http/httptrace (DNS, connect, TLS,
// request, first byte) plus the response metadata Resource Timing needs.
// The engine uses it for subresources and the document fetch; webapi
// uses it for fetch() and XMLHttpRequest (timedFetch).

import (
	"context"
	"crypto/tls"
	"net/http/httptrace"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/netload"
)

// NetTimer collects the timing of one fetch. All methods are
// goroutine-safe and nil-safe. Times use time.Now (the engine's
// Host.Now clock).
type NetTimer struct {
	mu       sync.Mutex
	start    time.Time
	hops     []netHop
	interim  time.Time
	end      time.Time
	finished bool
	onFinish func()

	hasResp     bool
	urls        []string
	tao         []string
	proto       string
	status      int
	contentType string
	encoding    string
	fromCache   bool
	decoded     int64
	encoded     int64
	headerBytes int64
}

// netHop is one request/response exchange (redirects and CORS preflights
// add hops; the last one carries the final response).
type netHop struct {
	start, dnsStart, dnsEnd, connStart, connEnd, tlsStart, req, firstByte time.Time
}

const maxNetHops = 32

// NewNetTimer starts a timer: the fetch's startTime is now.
func NewNetTimer() *NetTimer { return &NetTimer{start: time.Now()} }

// Restart moves the fetch's startTime to now, while no request was made
// yet: the engine creates a navigation's timer when the navigation
// starts (the time origin) and restarts it when the document fetch
// begins, so fetchStart follows beforeunload and the hop to the network
// goroutine as in Navigation Timing (and Chromium) instead of equalling
// the time origin.
func (t *NetTimer) Restart() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if len(t.hops) == 0 && !t.finished {
		t.start = time.Now()
	}
	t.mu.Unlock()
}

type netTimerKey struct{}

func netTimerFrom(ctx context.Context) *NetTimer {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(netTimerKey{}).(*NetTimer)
	return t
}

func (t *NetTimer) hop() *netHop {
	if len(t.hops) == 0 {
		t.hops = append(t.hops, netHop{start: t.start})
	}
	return &t.hops[len(t.hops)-1]
}

// Context returns ctx carrying an httptrace.ClientTrace that records the
// connection phases into t.
func (t *NetTimer) Context(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, netTimerKey{}, t)
	at := func(f func(h *netHop, now time.Time)) {
		now := time.Now()
		t.mu.Lock()
		if !t.finished {
			f(t.hop(), now)
		}
		t.mu.Unlock()
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) {
			now := time.Now()
			t.mu.Lock()
			if !t.finished && len(t.hops) < maxNetHops {
				t.hops = append(t.hops, netHop{start: now})
			}
			t.mu.Unlock()
		},
		DNSStart: func(httptrace.DNSStartInfo) { at(func(h *netHop, now time.Time) { h.dnsStart = now }) },
		DNSDone:  func(httptrace.DNSDoneInfo) { at(func(h *netHop, now time.Time) { h.dnsEnd = now }) },
		ConnectStart: func(string, string) {
			at(func(h *netHop, now time.Time) {
				if h.connStart.IsZero() {
					h.connStart = now
				}
			})
		},
		ConnectDone:       func(string, string, error) { at(func(h *netHop, now time.Time) { h.connEnd = now }) },
		TLSHandshakeStart: func() { at(func(h *netHop, now time.Time) { h.tlsStart = now }) },
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			at(func(h *netHop, now time.Time) { h.connEnd = now })
		},
		GotConn: func(httptrace.GotConnInfo) { at(func(h *netHop, now time.Time) { h.req = now }) },
		Got1xxResponse: func(int, textproto.MIMEHeader) error {
			at(func(h *netHop, now time.Time) {
				if t.interim.IsZero() {
					t.interim = now
				}
			})
			return nil
		},
		GotFirstResponseByte: func() { at(func(h *netHop, now time.Time) { h.firstByte = now }) },
	})
}

// SetResponse records the metadata of the final response.
func (t *NetTimer) SetResponse(r *netload.Response) {
	if t == nil || r == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hasResp = true
	t.urls = t.urls[:0]
	for i, u := range r.URLList {
		if i >= maxNetHops {
			break
		}
		if u != nil {
			t.urls = append(t.urls, u.String())
		}
	}
	if len(t.urls) == 0 && r.URL != nil {
		t.urls = append(t.urls, r.URL.String())
	}
	t.tao = append([]string(nil), r.Header.Values("Timing-Allow-Origin")...)
	t.proto = alpnID(r.Proto)
	t.status = r.Status
	t.contentType = r.ContentType
	t.encoding = strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	t.fromCache = r.FromCache
	t.decoded = int64(len(r.Body))
	t.encoded = t.decoded
	if n, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Content-Length")), 10, 64); err == nil && n >= 0 && t.encoding != "" {
		t.encoded = n
	}
	t.headerBytes = 0
	for k, vs := range r.Header {
		for _, v := range vs {
			t.headerBytes += int64(len(k) + len(v) + 4)
		}
	}
	if t.headerBytes > 0 {
		t.headerBytes += 17 // status line
	}
}

// alpnID maps a Go protocol string ("HTTP/1.1", "HTTP/2.0") to the ALPN
// identifier nextHopProtocol reports.
func alpnID(p string) string {
	switch p {
	case "":
		return ""
	case "HTTP/2.0", "HTTP/2":
		return "h2"
	case "HTTP/3.0", "HTTP/3":
		return "h3"
	case "HTTP/1.0":
		return "http/1.0"
	}
	return strings.ToLower(p)
}

// Finish marks the end of the fetch (responseEnd is now) and records r
// (nil: keep a response recorded with SetResponse). A function registered
// with OnFinish runs now, on the calling goroutine.
func (t *NetTimer) Finish(r *netload.Response) {
	if t == nil {
		return
	}
	if r != nil {
		t.SetResponse(r)
	}
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	t.end = time.Now()
	fn := t.onFinish
	t.onFinish = nil
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// OnFinish registers fn to run once the fetch finished: immediately (on
// the calling goroutine) if it already has, else on the goroutine calling
// Finish. Only one function is kept.
func (t *NetTimer) OnFinish(fn func()) {
	if t == nil || fn == nil {
		return
	}
	t.mu.Lock()
	if !t.finished {
		t.onFinish = fn
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	fn()
}

// HasResponse reports whether a response was recorded.
func (t *NetTimer) HasResponse() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hasResp
}

// Timing returns the collected timing. The caller fills Name,
// InitiatorType and CORSSameOrigin.
func (t *NetTimer) Timing() ResourceTiming {
	if t == nil {
		return ResourceTiming{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	end := t.end
	if end.IsZero() {
		end = time.Now()
	}
	r := ResourceTiming{
		StartTime: t.start, FetchStart: t.start, ResponseEnd: end,
		NextHopProtocol: t.proto, ResponseStatus: t.status, ContentType: t.contentType, ContentEncoding: t.encoding,
		DecodedBodySize: t.decoded, EncodedBodySize: t.encoded,
		URLList: append([]string(nil), t.urls...), TimingAllowOrigin: append([]string(nil), t.tao...),
		FirstInterimResponseStart: t.interim,
	}
	if t.fromCache {
		r.DeliveryType = "cache"
	} else if t.hasResp && len(t.hops) > 0 {
		r.TransferSize = t.encoded + t.headerBytes
	}
	if len(t.hops) > 0 {
		h := t.hops[len(t.hops)-1]
		if len(t.urls) > 1 && len(t.hops) > 1 {
			r.RedirectStart, r.RedirectEnd, r.FetchStart = t.start, h.start, h.start
		}
		r.DomainLookupStart, r.DomainLookupEnd = h.dnsStart, h.dnsEnd
		r.ConnectStart, r.ConnectEnd = h.connStart, h.connEnd
		r.SecureConnectionStart = h.tlsStart
		r.RequestStart, r.ResponseStart = h.req, h.firstByte
		if r.DomainLookupStart.IsZero() != r.DomainLookupEnd.IsZero() {
			r.DomainLookupStart, r.DomainLookupEnd = time.Time{}, time.Time{}
		}
		if r.ConnectStart.IsZero() || r.ConnectEnd.IsZero() {
			r.ConnectStart, r.ConnectEnd, r.SecureConnectionStart = time.Time{}, time.Time{}, time.Time{}
		}
	}
	return r
}

// noteFetchResponse records the netload response of a fetch made with a
// NetTimer context (doFetch hook).
func noteFetchResponse(ctx context.Context, r *netload.Response) { netTimerFrom(ctx).SetResponse(r) }

// timedFetch runs doFetch with a NetTimer and adds a resource timing entry
// (initiatorType initiator) for a successful network response. It may run
// on any goroutine: the entry is added from a posted task.
func (w *Window) timedFetch(ctx context.Context, nr *netRequest, initiator string) (*netResponse, error) {
	t := NewNetTimer()
	resp, err := doFetch(t.Context(ctx), nr)
	t.Finish(nil)
	if err != nil || resp == nil || nr == nil || nr.url == nil || !t.HasResponse() {
		return resp, err
	}
	rt := t.Timing()
	rt.Name = nr.url.String()
	rt.InitiatorType = initiator
	rt.CORSSameOrigin = resp.typ == "basic" || resp.typ == "cors"
	w.Post("networking", func() {
		// map the real clock onto the host clock (identical in the
		// engine; virtual in tests)
		rt.shift(w.host.Now().Sub(time.Now()))
		w.AddResourceTiming(rt)
	})
	return resp, err
}

// shift moves every set time of r by d.
func (r *ResourceTiming) shift(d time.Duration) {
	if d == 0 {
		return
	}
	for _, p := range []*time.Time{&r.StartTime, &r.RedirectStart, &r.RedirectEnd, &r.FetchStart, &r.DomainLookupStart,
		&r.DomainLookupEnd, &r.ConnectStart, &r.ConnectEnd, &r.SecureConnectionStart, &r.RequestStart,
		&r.FirstInterimResponseStart, &r.ResponseStart, &r.ResponseEnd} {
		if !p.IsZero() {
			*p = p.Add(d)
		}
	}
}

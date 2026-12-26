package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"browser/netload"
)

// Fetch limits for web content.
const (
	maxPerHost         = 6 // HTTP/1.1 origins
	maxConcurrent      = 32
	maxResourcesPerDoc = 3000
	maxBytesPerDoc     = 256 << 20
)

var errResourceLimit = errors.New("engine: per-page resource limit reached")

// docBytes counts the response body bytes a document's fetches received.
// It rides in the document's context (docState.ctx, which every fetch
// job carries): the fetcher adds each body when the fetch completes and
// fails a queued job without fetching once the count reached
// maxBytesPerDoc. The loop-side checks (resCount/resBytes) only run when
// a fetch is queued, so a burst queued before any response arrived (100
// images of a 16 KiB gzip body inflating to 8 MiB each) used to get past
// the cap many times over.
type docBytes struct{ n atomic.Int64 }

type docBytesKey struct{}

func withDocBytes(ctx context.Context, b *docBytes) context.Context {
	return context.WithValue(ctx, docBytesKey{}, b)
}

func docBytesOf(ctx context.Context) *docBytes {
	b, _ := ctx.Value(docBytesKey{}).(*docBytes)
	return b
}

// future is the result of an asynchronous fetch. It may be waited on
// synchronously (parser-blocking scripts) or observed with then().
type future struct {
	done chan struct{}
	resp *netload.Response
	err  error
	url  string
	nt   *netTimer // resource timing (perftiming.go)
	// early: the compile of a preloaded classic script started when its
	// fetch completes (scripts.go compileWhenFetched); set before the
	// future is shared
	early *earlyCompile
	// refPol: the referrer policy a preload was fetched with (set before
	// the future is shared; referrer.go preloadRefOK)
	refPol string
	// sriInteg: the integrity metadata a preload was fetched for (set
	// before the future is shared; sri.go preloadSRIOK)
	sriInteg string
}

func newFuture(u string) *future {
	return &future{done: make(chan struct{}), url: u, nt: newNetTimer()}
}

func (f *future) resolve(r *netload.Response, err error) {
	f.resp, f.err = r, err
	close(f.done)
}

func (f *future) ready() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// withoutBody returns a completed future like f whose response has no
// body, for holders that keep a future for its outcome and provenance
// after the bytes were consumed. The response is a shallow copy: f and
// its response may be shared (the fetch observer, a preload's other
// holders) and are not modified. A future that is not complete, failed
// or has no body is returned as is.
func (f *future) withoutBody() *future {
	if f == nil || !f.ready() || f.resp == nil || len(f.resp.Body) == 0 {
		return f
	}
	r := *f.resp
	r.Body = nil
	return &future{done: f.done, resp: &r, err: f.err, url: f.url, nt: f.nt, refPol: f.refPol, sriInteg: f.sriInteg}
}

// wait blocks until the fetch completes, ctx is cancelled or d elapses.
func (f *future) wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-f.done:
		return true
	case <-ctx.Done():
		return false
	case <-t.C:
		return false
	}
}

// fetcher schedules fetches with a per-host and a global concurrency limit,
// highest priority first (FIFO within a priority), as Chrome's resource
// scheduler does: render-blocking style sheets and fonts before
// parser-blocking scripts, those before images and async scripts.
// Origins the loader has seen speaking HTTP/2 get many concurrent
// requests (streams on one connection) instead of HTTP/1.1's six. While
// a style sheet is pending, low-priority requests are limited to
// maxDelayable at a time so they do not take the bandwidth the first
// paint waits for.
// It is shared by all documents of a Page; each job carries its document's
// context so navigation cancels everything that is pending or in flight.
type fetcher struct {
	loader *netload.Loader

	mu        sync.Mutex
	active    map[string]int
	total     int
	waiting   [numPrio][]*fetchJob
	proto     map[string]int // origin -> protoH1/protoMux, once known
	styles    int            // style sheet jobs queued or running
	important int            // jobs of priority >= prioMedium queued or running
	lowActive int            // running jobs of priority <= prioLow

	inflight atomic.Int64 // queued + running (for idle detection)
}

// Fetch priorities (higher runs first).
const (
	prioLowest   = iota // favicons
	prioLow             // images, async/defer scripts
	prioMedium          // deferred and module scripts
	prioHigh            // parser-blocking scripts, frames
	prioVeryHigh        // style sheets, fonts
	numPrio
)

const (
	maxPerHostMux    = 32 // HTTP/2 origins
	maxDelayable     = 2  // low-priority jobs while a style sheet is pending
	maxDelayableBusy = 6  // low-priority jobs while important ones are pending
)

// prioFor is the default priority of a destination.
func prioFor(d netload.Destination) int {
	switch d {
	case netload.DestStyle, netload.DestFont, netload.DestDocument:
		return prioVeryHigh
	case netload.DestScript, netload.DestIframe, netload.DestEmpty:
		return prioHigh
	}
	return prioLow
}

// adjustPrio applies a fetchpriority attribute value to p.
func adjustPrio(p int, fetchPriority string) int {
	switch strings.ToLower(strings.TrimSpace(fetchPriority)) {
	case "high":
		return min(p+1, prioVeryHigh)
	case "low":
		return max(p-1, prioLowest)
	}
	return p
}

type fetchJob struct {
	ctx   context.Context
	req   netload.Request
	fut   *future
	host  string
	prio  int
	style bool // counted in fetcher.styles
	// admitted: pump counted the job in active/total/lowActive
	admitted bool
	done     func() // called after resolve (on the worker goroutine)
	// do, if set, performs the fetch instead of loader.Fetch (policy
	// fetches through secfetch: CORS mode, redirect tainting)
	do func(ctx context.Context) (*netload.Response, error)
}

func newFetcher(l *netload.Loader) *fetcher {
	return &fetcher{loader: l, active: map[string]int{}}
}

func hostKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https":
		return u.Scheme + "://" + strings.ToLower(u.Host)
	}
	return u.Scheme // data:, file:, about: share one generous pool
}

// start queues a fetch. done (may be nil) runs on a worker goroutine after
// the future is resolved.
func (f *fetcher) start(ctx context.Context, req netload.Request, done func()) *future {
	fut := newFuture(req.URL.String())
	f.queue(&fetchJob{ctx: ctx, req: req, fut: fut, done: done, prio: prioFor(req.Dest)})
	return fut
}

// startObserved is start with a completion observer that receives the
// fetch error (on the worker goroutine).
func (f *fetcher) startObserved(ctx context.Context, req netload.Request, obs func(err error)) *future {
	return f.startObservedPrio(ctx, req, prioFor(req.Dest), obs)
}

// startObservedPrio is startObserved with an explicit priority.
func (f *fetcher) startObservedPrio(ctx context.Context, req netload.Request, prio int, obs func(err error)) *future {
	fut := newFuture(req.URL.String())
	j := &fetchJob{ctx: ctx, req: req, fut: fut, prio: prio}
	if obs != nil {
		j.done = func() { obs(fut.err) }
	}
	f.queue(j)
	return fut
}

// startFunc queues a fetch of u for destination dest performed by do
// (under the same concurrency limits as start).
func (f *fetcher) startFunc(ctx context.Context, u *url.URL, dest netload.Destination, prio int, do func(ctx context.Context) (*netload.Response, error), done func()) *future {
	fut := newFuture(u.String())
	f.queue(&fetchJob{ctx: ctx, req: netload.Request{URL: u, Dest: dest}, fut: fut, done: done, do: do, prio: prio})
	return fut
}

func (f *fetcher) queue(j *fetchJob) {
	j.host = hostKey(j.req.URL)
	j.prio = min(max(j.prio, 0), numPrio-1)
	// a style sheet fetched at low priority (non-matching media) blocks
	// nothing, so it does not hold back the delayable jobs
	j.style = j.req.Dest == netload.DestStyle && j.prio > prioLow
	f.inflight.Add(1)
	f.mu.Lock()
	f.waiting[j.prio] = append(f.waiting[j.prio], j)
	if j.style {
		f.styles++
	}
	if j.prio >= prioMedium {
		f.important++
	}
	f.mu.Unlock()
	f.pump()
}

// delayableLimit is how many low-priority jobs may run at once (f.mu
// held): few while a style sheet is pending (the first paint waits for
// it), a handful while more important jobs are queued or running (an
// HTTP/2 server shares its bandwidth between all open streams, so a
// burst of images would slow a deferred script or a font), else no
// limit beyond the per-host ones.
func (f *fetcher) delayableLimit() int {
	switch {
	case f.styles > 0:
		return maxDelayable
	case f.important > 0:
		return maxDelayableBusy
	}
	return maxConcurrent
}

func (f *fetcher) limitFor(j *fetchJob, mux map[string]bool) int {
	switch j.host {
	case "data", "about", "file":
		return maxConcurrent
	}
	m, ok := mux[j.host]
	if !ok {
		m = f.proto[j.host] == protoMux || f.loader != nil && f.loader.Multiplexed(j.req.URL)
		mux[j.host] = m
	}
	switch {
	case m:
		return maxPerHostMux
	case f.proto[j.host] == protoH1 || j.req.URL == nil || j.req.URL.Scheme != "https":
		return maxPerHost
	}
	// an https origin of unknown protocol: one request until its
	// connection is up (noteConn), so a burst does not dial six TLS
	// connections to an HTTP/2 server that needs one
	return 1
}

// Origin protocols learned by the fetcher (fetcher.proto).
const (
	protoUnknown = iota
	protoH1
	protoMux
)

const maxProtoOrigins = 1024

// connTrace returns ctx with a trace that records the protocol of the
// connection j's request gets, for an origin whose protocol is unknown.
func (f *fetcher) connTrace(ctx context.Context, j *fetchJob) context.Context {
	if j.req.URL == nil || j.req.URL.Scheme != "https" {
		return ctx
	}
	f.mu.Lock()
	known := f.proto[j.host] != protoUnknown
	f.mu.Unlock()
	if known {
		return ctx
	}
	var first atomic.Bool // later hops may be redirects to other origins
	// The trace is a value of the request's context, and the HTTP
	// transport keeps that context with the connection it dials for the
	// request (the dial is detached from the request's cancellation, not
	// from its values), for as long as the connection is pooled. So the
	// closure holds the host and the fetcher weakly, never the job: the
	// job's request carries the document's hooks, and kept destroyed
	// documents and closed pages alive behind idle connections.
	host, wf := j.host, weak.Make(f)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(ci httptrace.GotConnInfo) {
		f := wf.Value()
		if f == nil || first.Swap(true) {
			return
		}
		p := protoH1
		if tc, ok := ci.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok && tc.ConnectionState().NegotiatedProtocol == "h2" {
			p = protoMux
		}
		f.noteProto(host, p)
	}})
}

// noteProto records the protocol of an origin and starts the jobs it
// may now run.
func (f *fetcher) noteProto(host string, p int) {
	f.mu.Lock()
	changed := f.proto[host] != p
	if changed {
		if f.proto == nil || len(f.proto) >= maxProtoOrigins {
			f.proto = map[string]int{}
		}
		f.proto[host] = p
	}
	f.mu.Unlock()
	if changed {
		f.pump()
	}
}

// pump starts queued jobs that fit within the limits, highest priority
// first.
func (f *fetcher) pump() {
	f.mu.Lock()
	var run []*fetchJob
	mux := map[string]bool{}
	for p := numPrio - 1; p >= 0; p-- {
		q := f.waiting[p]
		keep := q[:0]
		for _, j := range q {
			if j.ctx.Err() != nil {
				run = append(run, j) // resolves immediately with the ctx error
				continue
			}
			if f.total < maxConcurrent && f.active[j.host] < f.limitFor(j, mux) &&
				(p > prioLow || f.lowActive < f.delayableLimit()) {
				j.admitted = true
				f.active[j.host]++
				f.total++
				if p <= prioLow {
					f.lowActive++
				}
				run = append(run, j)
				continue
			}
			keep = append(keep, j)
		}
		clear(q[len(keep):])
		f.waiting[p] = keep
	}
	f.mu.Unlock()
	for _, j := range run {
		go f.run(j)
	}
}

func (f *fetcher) run(j *fetchJob) {
	var resp *netload.Response
	var err error
	nb := docBytesOf(j.ctx)
	if err = j.ctx.Err(); err == nil && nb != nil && nb.n.Load() >= maxBytesPerDoc {
		err = errResourceLimit
	}
	if err == nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = errors.New("engine: fetch panicked")
				}
			}()
			ctx := f.connTrace(j.fut.nt.Context(j.ctx), j)
			handled := false
			if arc := archiveOf(j.ctx); arc != nil { // an opened archive: its parts only (mhtmlview.go)
				resp, handled, err = arc.respond(j.req.URL)
			}
			if !handled {
				// Content Security Policy of the requesting document
				// (csp.go): before the request, each redirect before it
				// is followed (netload CheckRedirect), the final URL list
				// again
				if err = cspGate(j.ctx, &j.req); err != nil {
					handled = true
				} else if j.do == nil {
					if j.req.Dest == netload.DestScript {
						if ds := cspDocOf(j.ctx); ds != nil && ds.fpOnly {
							j.req.CheckRedirect = chainRedirectCheck(j.req.CheckRedirect, ds.fpScriptRedirectHook())
						}
					}
					coiGateRequest(j.ctx, &j.req) // COEP credentialless + redirect CORP (coi.go)
				}
			}
			if !handled {
				// a controlled document's request goes to its
				// service worker first (serviceworker.go)
				resp, handled, err = swSubresource(ctx, j, f.loader)
				if handled && err == nil && resp != nil {
					if e := cspGateResponse(j.ctx, &j.req, resp); e != nil {
						resp, err = nil, e
					}
				}
			}
			switch {
			case handled:
			case j.do != nil:
				resp, err = j.do(ctx)
			default:
				resp, err = f.loader.Fetch(ctx, j.req)
			}
			if err == nil && resp != nil && !handled {
				if e := cspGateResponse(j.ctx, &j.req, resp); e != nil {
					resp, err = nil, e
				} else if j.do == nil {
					if e := coiGateResponse(j.ctx, &j.req, resp); e != nil { // CORP/COEP (coi.go)
						resp, err = nil, e
					}
				}
			}
		}()
	}
	if resp != nil && !resp.FromCache && !resp.Redirected && j.req.URL != nil && j.req.URL.Scheme == "https" {
		// (the connection trace normally knew first)
		p := protoH1
		if strings.HasPrefix(resp.Proto, "HTTP/2") {
			p = protoMux
		}
		f.mu.Lock()
		if f.proto[j.host] == protoUnknown {
			if f.proto == nil || len(f.proto) >= maxProtoOrigins {
				f.proto = map[string]int{}
			}
			f.proto[j.host] = p
		}
		f.mu.Unlock()
	}
	if nb != nil && resp != nil {
		nb.n.Add(int64(len(resp.Body)))
	}
	f.mu.Lock()
	if j.admitted {
		// (a job admitted by pump whose context was cancelled before
		// this goroutine ran still gives its slot back)
		f.active[j.host]--
		if f.active[j.host] <= 0 {
			delete(f.active, j.host)
		}
		f.total--
		if j.prio <= prioLow {
			f.lowActive--
		}
	}
	if j.style {
		f.styles--
	}
	if j.prio >= prioMedium {
		f.important--
	}
	f.mu.Unlock()
	j.fut.nt.Finish(resp) // before resolve: the timing entry is queued first
	j.fut.resolve(resp, err)
	if j.done != nil {
		func() {
			defer func() { recover() }()
			j.done()
		}()
	}
	f.inflight.Add(-1)
	f.pump()
}

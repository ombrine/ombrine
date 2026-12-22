package engine

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/netload"
)

// Fetch limits for web content.
const (
	maxPerHost         = 6
	maxConcurrent      = 24
	maxResourcesPerDoc = 3000
	maxBytesPerDoc     = 256 << 20
)

var errResourceLimit = errors.New("engine: per-page resource limit reached")

// future is the result of an asynchronous fetch. It may be waited on
// synchronously (parser-blocking scripts) or observed with then().
type future struct {
	done chan struct{}
	resp *netload.Response
	err  error
	url  string
	nt   *netTimer // resource timing (perftiming.go)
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

// fetcher schedules fetches with a per-host and a global concurrency limit.
// It is shared by all documents of a Page; each job carries its document's
// context so navigation cancels everything that is pending or in flight.
type fetcher struct {
	loader *netload.Loader

	mu      sync.Mutex
	active  map[string]int
	total   int
	waiting []*fetchJob

	inflight atomic.Int64 // queued + running (for idle detection)
}

type fetchJob struct {
	ctx  context.Context
	req  netload.Request
	fut  *future
	host string
	done func() // called after resolve (on the worker goroutine)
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
	j := &fetchJob{ctx: ctx, req: req, fut: fut, host: hostKey(req.URL), done: done}
	f.inflight.Add(1)
	f.mu.Lock()
	f.waiting = append(f.waiting, j)
	f.mu.Unlock()
	f.pump()
	return fut
}

// startObserved is start with a completion observer that receives the
// fetch error (on the worker goroutine).
func (f *fetcher) startObserved(ctx context.Context, req netload.Request, obs func(err error)) *future {
	fut := newFuture(req.URL.String())
	j := &fetchJob{ctx: ctx, req: req, fut: fut, host: hostKey(req.URL)}
	if obs != nil {
		j.done = func() { obs(fut.err) }
	}
	f.inflight.Add(1)
	f.mu.Lock()
	f.waiting = append(f.waiting, j)
	f.mu.Unlock()
	f.pump()
	return fut
}

// startFunc queues a fetch of u performed by do (under the same
// concurrency limits as start).
func (f *fetcher) startFunc(ctx context.Context, u *url.URL, do func(ctx context.Context) (*netload.Response, error), done func()) *future {
	fut := newFuture(u.String())
	j := &fetchJob{ctx: ctx, req: netload.Request{URL: u}, fut: fut, host: hostKey(u), done: done, do: do}
	f.inflight.Add(1)
	f.mu.Lock()
	f.waiting = append(f.waiting, j)
	f.mu.Unlock()
	f.pump()
	return fut
}

func (f *fetcher) limitFor(host string) int {
	if host == "data" || host == "about" || host == "file" {
		return maxConcurrent
	}
	return maxPerHost
}

// pump starts queued jobs that fit within the limits.
func (f *fetcher) pump() {
	f.mu.Lock()
	var run []*fetchJob
	keep := f.waiting[:0]
	for _, j := range f.waiting {
		if j.ctx.Err() != nil {
			run = append(run, j) // resolves immediately with the ctx error
			continue
		}
		if f.total < maxConcurrent && f.active[j.host] < f.limitFor(j.host) {
			f.active[j.host]++
			f.total++
			run = append(run, j)
			continue
		}
		keep = append(keep, j)
	}
	for i := len(keep); i < len(f.waiting); i++ {
		f.waiting[i] = nil
	}
	f.waiting = keep
	f.mu.Unlock()
	for _, j := range run {
		go f.run(j)
	}
}

func (f *fetcher) run(j *fetchJob) {
	started := j.ctx.Err() == nil
	var resp *netload.Response
	var err error
	if !started {
		err = j.ctx.Err()
	} else {
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = errors.New("engine: fetch panicked")
				}
			}()
			if j.do != nil {
				resp, err = j.do(j.fut.nt.Context(j.ctx))
			} else {
				resp, err = f.loader.Fetch(j.fut.nt.Context(j.ctx), j.req)
			}
		}()
		f.mu.Lock()
		f.active[j.host]--
		if f.active[j.host] <= 0 {
			delete(f.active, j.host)
		}
		f.total--
		f.mu.Unlock()
	}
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

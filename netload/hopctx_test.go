package netload

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptrace"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"
)

type ctxPayloadKey struct{}

// ctxPayload stands for what a request context carries for whoever
// asked: hooks and timers that reach a document.
type ctxPayload struct {
	buf []byte
	n   atomic.Int64
}

// fetchWithPayload fetches once with a context that carries a fresh
// payload as a value and another one through a ClientTrace, and returns
// weak pointers to both. With cancelAfter > 0 the context is cancelled
// after that long and the fetch may fail.
func fetchWithPayload(t *testing.T, ts *netTestServer, l *Loader, host string, cancelAfter time.Duration) (val, traced weak.Pointer[ctxPayload]) {
	t.Helper()
	v := &ctxPayload{buf: make([]byte, 1<<20)}
	tr := &ctxPayload{buf: make([]byte, 1<<20)}
	ctx := context.WithValue(context.Background(), ctxPayloadKey{}, v)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:      func(string) { tr.n.Add(1) },
		GotConn:      func(httptrace.GotConnInfo) { tr.n.Add(1) },
		ConnectStart: func(string, string) { tr.n.Add(1) },
	})
	// No context.WithTimeout or time.AfterFunc here: their timer would
	// hold the context (see ctxTestFetchTimeout). A goroutine that ends
	// with the fetch bounds it instead.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		limit := 20 * time.Second
		if cancelAfter > 0 {
			limit = cancelAfter
		}
		tm := time.NewTimer(limit)
		defer tm.Stop()
		select {
		case <-tm.C:
			cancel()
		case <-ctx.Done():
		}
	}()
	doc := mustURL(t, ts.url(host, "/doc"))
	_, err := l.Fetch(ctx, Request{URL: mustURL(t, ts.url(host, "/r")), Dest: DestEmpty, Initiator: doc, TopLevel: doc,
		InitiatorAddressSpace: AddressLoopback})
	if err != nil && cancelAfter == 0 {
		t.Error(err)
	}
	if tr.n.Load() == 0 {
		t.Error("the request's ClientTrace saw nothing")
	}
	return weak.Make(v), weak.Make(tr)
}

// ctxTestFetchTimeout is the fetch timeout (Loader.Timeout) of the tests
// that check what stays reachable of a request's context. Go keeps a
// stopped timer, with the function it would have run, in the runtime's
// timer heap until the timer's deadline, unless the heap is tidied
// before (which depends on scheduling): the context.WithTimeout of a
// fetch can keep the request's context reachable for up to the fetch
// timeout after the fetch, a bounded delay that is not what these tests
// look for. A short timeout bounds it well within waitCollected's wait,
// and well below the idle connection timeout, so a context that the
// pool keeps for as long as its connections live still fails.
const ctxTestFetchTimeout = 10 * time.Second

// waitCollected collects garbage until no value of vals is reachable, or
// 30 s have passed (more than ctxTestFetchTimeout), and returns how many
// are still reachable.
func waitCollected(vals []weak.Pointer[ctxPayload]) (alive int) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		alive = 0
		for _, w := range vals {
			if w.Value() != nil {
				alive++
			}
		}
		if alive == 0 || time.Now().After(deadline) {
			return alive
		}
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
}

// A connection in the pool keeps nothing of the requests it served or
// was dialed for: their contexts carry the hooks of whoever asked (the
// engine's CSP and auth prompt hooks, resource timing, the trace of the
// fetch), which reach a document. net/http queues a request that waits
// for a connection with a context made from the request's, and with the
// connections per host all in use it forgets a queued request only when
// a connection of the host closes: a closed page stayed in memory while
// its pool's connections idled (hopctx.go).
func TestPooledConnectionKeepsNoRequestContext(t *testing.T) {
	const burst = 4 * maxConnsPerGroup
	for _, h2 := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			n      int
			cancel bool // half of the requests are cancelled on the way
		}{{"one", 1, false}, {"burst", burst, false}, {"cancelled", burst, true}} {
			t.Run(fmt.Sprintf("h2=%v/%s", h2, tc.name), func(t *testing.T) {
				ts := newNetTestServer(t, h2)
				if tc.n > 1 {
					ts.delay.Store(int64(30 * time.Millisecond))
				}
				l := ts.loader(t, nil)
				l.Timeout = ctxTestFetchTimeout
				// the dial path still sees the request's values
				var dialSaw atomic.Int64
				lookup := l.LookupIP
				l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
					if p, _ := ctx.Value(ctxPayloadKey{}).(*ctxPayload); p != nil {
						dialSaw.Add(1)
					}
					return lookup(ctx, host)
				}
				vals := make([]weak.Pointer[ctxPayload], 2*tc.n)
				var wg sync.WaitGroup
				for i := 0; i < tc.n; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						var after time.Duration
						if tc.cancel && i%2 == 1 {
							after = time.Duration(5+i) * time.Millisecond
						}
						vals[2*i], vals[2*i+1] = fetchWithPayload(t, ts, l, "a.test", after)
					}()
				}
				wg.Wait()
				if dialSaw.Load() == 0 {
					t.Error("no dial saw the value of its request's context")
				}
				if alive := waitCollected(vals); alive > 0 {
					t.Errorf("%d of %d request context values are still reachable with the connections idle", alive, len(vals))
				}
				// the connections were in the pool all along
				before := ts.conns.Load()
				if !tc.cancel && before > maxConnsPerGroup {
					t.Errorf("%d connections", before)
				}
				fetchWithPayload(t, ts, l, "a.test", 0)
				if !tc.cancel && ts.conns.Load() != before {
					t.Error("no connection was left in the pool")
				}
			})
		}
	}
}

// The context net/http gets behaves as the request's does while the
// exchange lasts, and holds nothing of it afterwards.
func TestHopContext(t *testing.T) {
	type key struct{}
	di := &dialInfo{partition: "p"}
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), key{}, "v"))
	parent = context.WithValue(parent, dialInfoKey{}, di)
	c, release := newHopContext(parent, di)
	if c.Value(key{}) != "v" || dialInfoFrom(c) != di {
		t.Error("values of the request's context are not visible")
	}
	if _, ok := c.Deadline(); ok || c.Err() != nil {
		t.Error("deadline or error out of nowhere")
	}
	// contexts made from it (as the transport does for its dial) follow
	child, cancelChild := context.WithCancel(context.WithoutCancel(c))
	defer cancelChild()
	if child.Value(key{}) != "v" || dialInfoFrom(child) != di {
		t.Error("values not visible through a derived context")
	}
	release()
	release() // idempotent
	if c.Value(key{}) != nil || child.Value(key{}) != nil {
		t.Error("a value of the request's context is visible after release")
	}
	if dialInfoFrom(c) != di || dialInfoFrom(child) != di {
		t.Error("the dial info must stay: a dial under way checks addresses with it")
	}
	if !errors.Is(c.Err(), context.Canceled) || child.Err() != nil {
		t.Errorf("after release: err %v, detached child err %v", c.Err(), child.Err())
	}
	cancelParent()

	// cancellation is the request's
	parent, cancelParent = context.WithCancel(context.Background())
	c, release = newHopContext(parent, di)
	sub, cancelSub := context.WithCancel(c)
	defer cancelSub()
	cancelParent()
	select {
	case <-sub.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the request's context did not cancel")
	}
	if !errors.Is(c.Err(), context.Canceled) || !errors.Is(sub.Err(), context.Canceled) {
		t.Errorf("err %v, %v", c.Err(), sub.Err())
	}
	release()

	// a timeout stays a timeout, with the same deadline
	parent, cancelParent = context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelParent()
	c, release = newHopContext(parent, di)
	defer release()
	pd, _ := parent.Deadline()
	if d, ok := c.Deadline(); !ok || !d.Equal(pd) {
		t.Errorf("deadline %v %v, want %v", d, ok, pd)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("no timeout")
	}
	if !errors.Is(c.Err(), context.DeadlineExceeded) {
		t.Errorf("err after the deadline: %v", c.Err())
	}

	// a deadline that is only advice (the fetch timeout of a streamed
	// navigation, download.go): nothing ends when it passes
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	c, release = newHopContext(deadlineCtx{Context: live, dl: time.Now().Add(20 * time.Millisecond)}, di)
	if _, ok := c.Deadline(); !ok {
		t.Error("the request's deadline is not reported")
	}
	time.Sleep(60 * time.Millisecond)
	if c.Err() != nil {
		t.Errorf("ended at a deadline the request's context did not end at: %v", c.Err())
	}
	release()

	// a context that is over already
	parent, cancelParent = context.WithCancel(context.Background())
	cancelParent()
	c, release = newHopContext(parent, di)
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled request's context did not cancel")
	}
	release()
}

// Deriving contexts from a hopContext starts no goroutine (package
// context finds its cancellation), and release leaves none behind.
func TestHopContextNoGoroutines(t *testing.T) {
	di := &dialInfo{}
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	before := runtime.NumGoroutine()
	var releases []func()
	for i := 0; i < 200; i++ {
		c, release := newHopContext(parent, di)
		_, cancel := context.WithCancel(c)
		_, cancel2 := context.WithCancelCause(c)
		releases = append(releases, release, cancel, func() { cancel2(nil) })
	}
	if n := runtime.NumGoroutine(); n > before+20 {
		t.Errorf("%d goroutines for 200 contexts (%d before)", n, before)
	}
	for _, f := range releases {
		f()
	}
	// what package context registered is run or dropped
	c, release := newHopContext(parent, di)
	sub, cancelSub := context.WithCancel(c)
	gone, cancelGone := context.WithCancel(c)
	cancelGone()
	c.mu.Lock()
	n := len(c.after)
	c.mu.Unlock()
	if n != 1 {
		t.Errorf("%d contexts attached, want 1 (the other one was cancelled)", n)
	}
	release()
	select {
	case <-sub.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a derived context was not cancelled at release")
	}
	if !errors.Is(gone.Err(), context.Canceled) || !errors.Is(context.Cause(sub), context.Canceled) {
		t.Errorf("errors %v, %v", gone.Err(), context.Cause(sub))
	}
	// attaching to a context that is over
	late, cancelLate := context.WithCancel(c)
	defer cancelLate()
	cancelSub()
	select {
	case <-late.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a context derived after the end was not cancelled")
	}
	ran := make(chan struct{})
	if stop := c.AfterFunc(func() { close(ran) }); stop() {
		t.Error("stop reported it kept a function from running on a context that is over")
	}
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterFunc on a context that is over did not run")
	}
}

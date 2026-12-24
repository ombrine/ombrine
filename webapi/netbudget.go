package webapi

// Per-page network budget: request scheduling and accounting of the
// bytes the network bindings buffer in Go memory (outside the JS heap,
// which js memory accounting does not see).
//
// One netBudget is shared by every window of a top-level page (the top
// window, its frames, and the dedicated workers they create, nested
// workers included). It bounds:
//
//   - requests in flight (fetch, XMLHttpRequest, sendBeacon, FontFace
//     loads): netMaxInflight per page and netMaxPerHost per origin
//     (scheme, host, port); further requests wait in a FIFO queue of at
//     most netMaxQueued entries, beyond which they fail with a network
//     error. Waiting requests cost no goroutine.
//   - buffered bytes: netload buffers whole bodies, so a request in
//     flight may grow up to its body size limit before webapi sees a
//     byte. Each request therefore reserves its limit when it starts
//     (netload's Request.MaxBodySize is set to it): an eighth of the
//     free budget, at least netMinReserve and at most netMaxReserve.
//     When the response arrives the reservation becomes a charge for the
//     bytes actually held. Request bodies, undelivered WebSocket
//     messages and queued WebSocket sends are charged too. Everything
//     together stays below netBudgetBytes per page.
//   - WebSocket connections: wsMaxPerPage per page, wsMaxPerHost per
//     host, wsMaxProcess in the process.
//
// Charges for response bodies are tied to the lifetime of the Go byte
// slice (runtime.AddCleanup on its backing array): they are released
// when the bytes become unreachable, however many Response clones,
// streams or XHR objects shared them. When the budget is exhausted by
// such charges alone, a garbage collection is forced (rate-limited
// process-wide by internal/gctune.ForceGC) before requests fail.
//
// A response larger than its reservation fails inside netload with
// ErrTooLarge; a GET/HEAD request whose reservation was below
// netMaxReserve is then retried once with a full-size reservation (it
// waits until the budget has room for one).

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/gctune"
)

// Network budget limits (per top-level page unless noted).
const (
	netBudgetBytes = 512 << 20 // buffered bytes: responses, request bodies, WebSocket queues
	netMaxInflight = 256       // concurrent requests
	netMaxPerHost  = 16        // concurrent requests per origin
	netMaxQueued   = 4096      // requests waiting for a slot
	netMinReserve  = 256 << 10 // smallest body limit given to a request
	netMaxReserve  = 50 << 20  // = netload.DefaultMaxBodySize
	// syncFetchTimeout bounds a synchronous request, waiting included
	syncFetchTimeout = 90 * time.Second

	wsMaxPerPage = 200  // WebSocket objects not yet closed
	wsMaxPerHost = 30   // per host
	wsMaxProcess = 1024 // in the whole process
)

// errNetBudget is the network error of a request that does not fit in
// the page's network budget.
var errNetBudget = &netError{msg: "network buffer budget of the page exhausted (net::ERR_INSUFFICIENT_RESOURCES)"}

// errNetQueue is the network error of a request beyond the queue limit.
var errNetQueue = &netError{msg: "too many pending network requests (net::ERR_INSUFFICIENT_RESOURCES)"}

// wsProcessCount counts the open WebSockets of the process.
var wsProcessCount atomic.Int64

// netBudget is the shared network state of a page (goroutine-safe).
type netBudget struct {
	mu       sync.Mutex
	limit    int64
	held     int64 // charged bytes
	reserved int64 // reservations of requests in flight
	inflight int
	perHost  map[string]int
	queue    []*netTicket
	changed  chan struct{} // closed and replaced when bytes are released
	gcBusy   bool

	blobURLs int // blob URL store entries registered by the page

	ws     int
	wsHost map[string]int
	es     esCounts // EventSource connections (eventsource.go)
}

// Browser-wide ceiling (RES-01, RES-02). Every page budget also counts
// its held and reserved bytes in netProcUsed, and nothing is admitted
// that would take the total past netProcLimit, whatever the page's own
// room: a few pages at their full budget cannot together exhaust the
// process. A request blocked by the ceiling behaves as one blocked by
// its page's budget (it waits for the page's own requests in flight, or
// fails after a collection with net::ERR_INSUFFICIENT_RESOURCES).
var (
	netProcUsed  atomic.Int64
	netProcLimit atomic.Int64
)

func init() {
	if strconv.IntSize == 32 {
		netProcLimit.Store(512 << 20)
	} else {
		netProcLimit.Store(1536 << 20) // three pages at their full budget
	}
}

// addHeld and addReserved change the page's figures and the process
// total together (b.mu held).
func (b *netBudget) addHeld(n int64) {
	b.held += n
	netProcUsed.Add(n)
}

func (b *netBudget) addReserved(n int64) {
	b.reserved += n
	netProcUsed.Add(n)
}

// fitsLocked reports whether n more bytes fit in the page's budget and
// under the process ceiling.
func (b *netBudget) fitsLocked(n int64) bool {
	return b.held+b.reserved+n <= b.limit && netProcUsed.Load()+n <= netProcLimit.Load()
}

// freeLocked returns the bytes the page may still take.
func (b *netBudget) freeLocked() int64 {
	return min(b.limit-b.held-b.reserved, netProcLimit.Load()-netProcUsed.Load())
}

func newNetBudget() *netBudget {
	return &netBudget{limit: netBudgetBytes, perHost: map[string]int{}, wsHost: map[string]int{}, changed: make(chan struct{})}
}

// netBudget returns the budget of w's page: the top-level window's for
// windows and frames, the creator's for workers.
func (w *Window) netBudget() *netBudget {
	if w.wk != nil {
		if w.nb == nil {
			w.nb = newNetBudget()
		}
		return w.nb
	}
	top := w.topWindow()
	if top.nb == nil {
		top.nb = newNetBudget()
	}
	return top.nb
}

// netHostKey is the per-host scheduling key of u.
func netHostKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// Ticket states.
const (
	ticketQueued = iota
	ticketRunning
	ticketDone
)

// netTicket is one scheduled request.
type netTicket struct {
	b        *netBudget
	owner    *Window // compared only (dropOwner)
	host     string
	reqBytes int64 // request body bytes, charged while the ticket lives
	need     int64 // smallest acceptable reservation
	reserve  int64 // body limit while running
	retried  bool
	state    int
	// run does the work on its own goroutine once admitted and must
	// call finish; reject reports a request that cannot be admitted (any
	// goroutine). Both must be goroutine-safe.
	run    func(t *netTicket)
	reject func(err error)
}

// schedule queues a request of w for owner-host key host. reqBytes is
// the size of its request body. run starts on a new goroutine once a
// slot and a reservation are free; reject is called instead if the
// request cannot be admitted. The returned ticket can be cancelled
// while it waits.
func (w *Window) schedule(host string, reqBytes int, run func(t *netTicket), reject func(error)) *netTicket {
	b := w.netBudget()
	t := &netTicket{b: b, owner: w, host: host, reqBytes: int64(reqBytes), need: netMinReserve, run: run, reject: reject}
	if !w.freezeGate() { // a worker of a page in the back/forward cache
		t.state = ticketDone
		reject(errWorkerTerminated)
		return t
	}
	b.mu.Lock()
	if len(b.queue) >= netMaxQueued {
		b.mu.Unlock()
		t.state = ticketDone
		reject(errNetQueue)
		return t
	}
	if t.reqBytes > 0 {
		if !b.fitsLocked(t.reqBytes) {
			gc := b.held > 0
			b.mu.Unlock()
			t.state = ticketDone
			reject(errNetBudget)
			if gc {
				// dropped response bodies may hold the budget: collect
				// them for the next request (rate-limited)
				b.collect()
			}
			return t
		}
		b.addHeld(t.reqBytes)
	}
	b.queue = append(b.queue, t)
	start, fail, gc := b.pumpLocked(false)
	b.mu.Unlock()
	b.launch(start, fail, gc)
	return t
}

// pumpLocked admits queued tickets in FIFO order (a ticket whose host is
// at its limit is skipped; one that needs more bytes than are free stops
// the scan so that it is not starved). It returns the tickets to start,
// those to fail (only when failBlocked), and whether a collection might
// free the bytes the queue waits for.
func (b *netBudget) pumpLocked(failBlocked bool) (start, fail []*netTicket, gc bool) {
	keep := b.queue[:0]
	blocked := false
	for _, t := range b.queue {
		if blocked || b.inflight >= netMaxInflight || b.perHost[t.host] >= netMaxPerHost {
			keep = append(keep, t)
			continue
		}
		free := b.freeLocked()
		if free < t.need {
			if failBlocked && b.reserved == 0 {
				fail = append(fail, t)
				continue
			}
			blocked = true
			keep = append(keep, t)
			continue
		}
		r := min(max(free/8, t.need), max(t.need, netMaxReserve), free)
		t.reserve = r
		t.state = ticketRunning
		b.addReserved(r)
		b.inflight++
		b.perHost[t.host]++
		start = append(start, t)
	}
	clear(b.queue[len(keep):])
	b.queue = keep
	for _, t := range fail {
		t.state = ticketDone
		b.addHeld(-t.reqBytes)
	}
	// nothing in flight will return a reservation: only a collection
	// (dropped responses) can make room
	gc = blocked && b.reserved == 0
	return start, fail, gc
}

// launch starts admitted tickets, fails rejected ones and schedules a
// collection (outside the lock).
func (b *netBudget) launch(start, fail []*netTicket, gc bool) {
	for _, t := range start {
		go b.runTicket(t)
	}
	for _, t := range fail {
		t.reject(errNetBudget)
	}
	if gc {
		b.collect()
	}
}

func (b *netBudget) runTicket(t *netTicket) {
	defer func() {
		if r := recover(); r != nil {
			t.finish(nil)
			if t.reject != nil {
				t.reject(&netError{msg: fmt.Sprintf("internal error: %v", r)})
			}
		}
	}()
	t.run(t)
}

// collect forces a garbage collection so that the cleanups of dropped
// response bodies release their charges, then retries the queue and
// fails what still does not fit. Forced collections are rate-limited
// process-wide (internal/gctune.ForceGC): blocked requests wait for the
// next one the limit allows, so a collection goroutine may outlive the
// page by up to gctune.ForceGCInterval.
func (b *netBudget) collect() {
	b.mu.Lock()
	if b.gcBusy {
		b.mu.Unlock()
		return
	}
	b.gcBusy = true
	b.mu.Unlock()
	go func() {
		if ran, _ := gctune.ForceGC(); !ran {
			// one ran recently or is running: wait for the limit (if
			// another caller takes that slot, its collection serves)
			time.Sleep(min(gctune.ForceGCDelay(), gctune.ForceGCInterval()))
			gctune.ForceGC()
		}
		time.Sleep(20 * time.Millisecond) // cleanups run on their own goroutine
		b.mu.Lock()
		b.gcBusy = false
		start, fail, _ := b.pumpLocked(true)
		b.notifyLocked()
		b.mu.Unlock()
		b.launch(start, fail, false)
	}()
}

// cancel withdraws a waiting ticket (abort before it started). It
// reports whether the ticket was still queued.
func (t *netTicket) cancel() bool {
	b := t.b
	b.mu.Lock()
	if t.state != ticketQueued {
		b.mu.Unlock()
		return false
	}
	for i, x := range b.queue {
		if x == t {
			copy(b.queue[i:], b.queue[i+1:])
			b.queue[len(b.queue)-1] = nil
			b.queue = b.queue[:len(b.queue)-1]
			break
		}
	}
	t.state = ticketDone
	b.addHeld(-t.reqBytes)
	start, fail, gc := b.pumpLocked(false)
	b.mu.Unlock()
	b.launch(start, fail, gc)
	return true
}

// dropOwner withdraws the waiting tickets of a closed window.
func (b *netBudget) dropOwner(w *Window) {
	b.mu.Lock()
	keep := b.queue[:0]
	for _, t := range b.queue {
		if t.owner == w {
			t.state = ticketDone
			b.addHeld(-t.reqBytes)
			continue
		}
		keep = append(keep, t)
	}
	clear(b.queue[len(keep):])
	b.queue = keep
	start, fail, gc := b.pumpLocked(false)
	b.mu.Unlock()
	b.launch(start, fail, gc)
}

// releaseSlotLocked returns a running ticket's slot and reservation.
func (b *netBudget) releaseSlotLocked(t *netTicket) {
	b.addReserved(-t.reserve)
	t.reserve = 0
	b.inflight--
	if b.perHost[t.host]--; b.perHost[t.host] <= 0 {
		delete(b.perHost, t.host)
	}
}

// finish ends a running ticket: its slot, reservation and request body
// charge are returned, and body (the response bytes, may be nil) is
// charged instead. It fails with errNetBudget, charging nothing, if the
// bytes do not fit (the caller then drops them). Idempotent.
func (t *netTicket) finish(body []byte) error {
	b := t.b
	b.mu.Lock()
	if t.state != ticketRunning {
		b.mu.Unlock()
		return nil
	}
	t.state = ticketDone
	b.releaseSlotLocked(t)
	b.addHeld(-t.reqBytes)
	var err error
	if cap(body) > 0 {
		if !b.chargeBufLocked(body, false) {
			err = errNetBudget
		}
	}
	start, fail, gc := b.pumpLocked(false)
	b.notifyLocked()
	b.mu.Unlock()
	b.launch(start, fail, gc)
	return err
}

// retry puts a running ticket back at the head of the queue, asking for a
// full-size reservation (a GET whose response outgrew its reservation).
// It reports false if the ticket already had a full one or was retried.
func (t *netTicket) retry() bool {
	b := t.b
	b.mu.Lock()
	full := min(netMaxReserve, b.limit/2)
	if t.state != ticketRunning || t.retried || t.reserve >= full {
		b.mu.Unlock()
		return false
	}
	t.retried = true
	b.releaseSlotLocked(t)
	t.need = full
	t.state = ticketQueued
	b.queue = append(b.queue, nil)
	copy(b.queue[1:], b.queue)
	b.queue[0] = t
	start, fail, gc := b.pumpLocked(false)
	b.notifyLocked()
	b.mu.Unlock()
	b.launch(start, fail, gc)
	return true
}

// netCharge is a release-once charge on a budget.
type netCharge struct {
	b    *netBudget
	n    int64
	done atomic.Bool
}

func (c *netCharge) release() {
	if c == nil || !c.done.CompareAndSwap(false, true) {
		return
	}
	b := c.b
	b.mu.Lock()
	b.addHeld(-c.n)
	start, fail, gc := b.pumpLocked(false)
	b.notifyLocked()
	b.mu.Unlock()
	b.launch(start, fail, gc)
}

// chargeBufLocked charges cap(buf) bytes until buf's backing array is
// garbage. Unless force, it fails when the bytes do not fit.
func (b *netBudget) chargeBufLocked(buf []byte, force bool) bool {
	_, ok := b.chargeBufRefLocked(buf, force)
	return ok
}

func (b *netBudget) chargeBufRefLocked(buf []byte, force bool) (*netCharge, bool) {
	n := int64(cap(buf))
	if n == 0 {
		return nil, true
	}
	if !force && !b.fitsLocked(n) {
		return nil, false
	}
	b.addHeld(n)
	c := &netCharge{b: b, n: n}
	full := buf[:cap(buf)]
	runtime.AddCleanup(&full[0], (*netCharge).release, c)
	return c, true
}

// chargeBuf charges buf (see chargeBufLocked); the charge can also be
// released early with release.
func (b *netBudget) chargeBuf(buf []byte, force bool) (*netCharge, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.chargeBufRefLocked(buf, force)
}

// tryCharge charges n bytes if they fit.
func (b *netBudget) tryCharge(n int64) bool {
	if n <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.fitsLocked(n) {
		return false
	}
	b.addHeld(n)
	return true
}

// allocCharged returns a zeroed n-byte buffer charged to b until its
// backing array is garbage (script-built Blob/File bytes, which neither
// the JS heap walk nor any other budget sees). The bytes are charged
// (chargeSync) before they are allocated. It reports false when they do
// not fit.
func (b *netBudget) allocCharged(n int) ([]byte, bool) {
	if n <= 0 {
		return nil, true
	}
	if !b.chargeSync(int64(n)) {
		return nil, false
	}
	buf := make([]byte, n)
	c := &netCharge{b: b, n: int64(n)}
	runtime.AddCleanup(&buf[0], (*netCharge).release, c)
	return buf, true
}

// chargeSync charges n bytes (to be returned with uncharge). When they
// do not fit and charged buffers exist, one synchronous collection
// (rate-limited process-wide via gctune.ForceGC) gives the cleanups of
// dropped buffers a chance to return their charges first; if a forced
// collection ran recently it fails closed immediately.
func (b *netBudget) chargeSync(n int64) bool {
	if n <= 0 {
		return true
	}
	for try := 0; ; try++ {
		b.mu.Lock()
		if b.fitsLocked(n) {
			b.addHeld(n)
			b.mu.Unlock()
			return true
		}
		// only charges (dropped buffers) can be collected
		short := n - b.freeLocked()
		garbage := b.held >= short || netProcUsed.Load() >= short
		b.mu.Unlock()
		if try > 0 || !garbage {
			return false
		}
		if !b.syncCollect(n) {
			return false
		}
	}
}

// syncCollect runs a process-wide rate-limited collection and, if it
// ran, waits briefly (cleanups run on their own goroutine) until n bytes
// are free.
func (b *netBudget) syncCollect(n int64) bool {
	ran, _ := gctune.ForceGC()
	if !ran {
		return false
	}
	deadline := time.NewTimer(50 * time.Millisecond)
	defer deadline.Stop()
	for {
		b.mu.Lock()
		ok := b.fitsLocked(n)
		ch := b.changed
		b.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-ch:
		case <-deadline.C:
			return true
		}
	}
}

// uncharge returns n bytes charged with tryCharge.
func (b *netBudget) uncharge(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	b.addHeld(-n)
	start, fail, gc := b.pumpLocked(false)
	b.notifyLocked()
	b.mu.Unlock()
	b.launch(start, fail, gc)
}

// waitCharge charges n bytes, waiting up to d for room (backpressure).
// It gives up early when stop is closed.
func (b *netBudget) waitCharge(n int64, d time.Duration, stop <-chan struct{}) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		b.mu.Lock()
		if b.fitsLocked(n) {
			b.addHeld(n)
			b.mu.Unlock()
			return true
		}
		ch := b.changed
		// dropped charged buffers may hold the room: collect (rate-
		// limited) even while reservations are out, since those may
		// belong to requests that cannot finish before this wait does
		// (a fetch waiting for one of the connections that bodies
		// blocked here hold)
		gc := b.held > 0
		b.mu.Unlock()
		if gc {
			b.collectBytes()
		}
		select {
		case <-ch:
		case <-stop:
			return false
		case <-deadline.C:
			return false
		}
	}
}

// collectBytes forces a collection for byte waiters (WebSocket reads).
func (b *netBudget) collectBytes() { b.collect() }

func (b *netBudget) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// usage reports the charged and reserved bytes and the requests in
// flight and queued (tests).
func (b *netBudget) usage() (held, reserved int64, inflight, queued int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held, b.reserved, b.inflight, len(b.queue)
}

// ---------------------------------------------------------------------------
// WebSocket connection counts

var errWSLimit = errors.New("Insufficient resources")

// wsAcquire counts a new WebSocket of host; false when a limit is
// reached.
func (b *netBudget) wsAcquire(host string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ws >= wsMaxPerPage || b.wsHost[host] >= wsMaxPerHost {
		return false
	}
	if wsProcessCount.Add(1) > wsMaxProcess {
		wsProcessCount.Add(-1)
		return false
	}
	b.ws++
	b.wsHost[host]++
	return true
}

func (b *netBudget) wsRelease(host string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ws--
	if b.wsHost[host]--; b.wsHost[host] <= 0 {
		delete(b.wsHost, host)
	}
	wsProcessCount.Add(-1)
}

// ---------------------------------------------------------------------------
// Scheduled fetches

// fetchScheduled runs nr through the page's request scheduler: it starts
// once admitted, with the reservation as its body limit, and its response
// bytes are charged to the budget. deliver runs the completion (w.Post
// for asynchronous callers); done receives the response or the error.
// Cancel the returned ticket (and ctx) to abort.
func (w *Window) fetchScheduled(ctx context.Context, nr *netRequest, initiator string, deliver func(func()), done func(*netResponse, error)) *netTicket {
	idempotent := nr.method == "" || nr.method == "GET" || nr.method == "HEAD"
	// on the network until done is queued (back/forward cache blocker)
	netDone := w.trackNet(initiator)
	deliver0 := deliver
	deliver = func(fn func()) { netDone(); deliver0(fn) }
	if initiator == "fetch" || initiator == "xmlhttprequest" {
		done0 := done
		done = func(r *netResponse, err error) { w.noteNoStore(r); done0(r, err) }
	}
	return w.schedule(netHostKey(nr.url), len(nr.body), func(t *netTicket) {
		if ctx.Err() != nil {
			t.finish(nil)
			deliver(func() { done(nil, wrapNetErr(ctx, ctx.Err())) })
			return
		}
		req := *nr
		req.maxBody = t.reserve
		resp, err := w.timedFetch(ctx, &req, initiator)
		if err != nil {
			if ne, ok := err.(*netError); ok && ne.tooLarge && idempotent && ctx.Err() == nil && t.retry() {
				return // runs again once a full-size reservation is free
			}
			t.finish(nil)
			deliver(func() { done(nil, err) })
			return
		}
		var body []byte
		if resp != nil {
			body = resp.body
		}
		if ferr := t.finish(body); ferr != nil {
			deliver(func() { done(nil, ferr) })
			return
		}
		deliver(func() { done(resp, nil) })
	}, func(err error) { deliver(func() { done(nil, err) }) })
}

// errSyncInterrupted is the error of a synchronous request abandoned
// because its script was interrupted.
var errSyncInterrupted = &netError{msg: "the script was terminated"}

// fetchSync is the scheduled fetch of a synchronous request (sync XHR):
// it blocks the calling goroutine until the response, an error, or ctx
// expires (a request still waiting for a slot is then withdrawn). An
// interrupt of the running script (Stop, page close, the script time
// limit) abandons the request at once.
func (w *Window) fetchSync(ctx context.Context, nr *netRequest, initiator string) (*netResponse, error) {
	type result struct {
		resp *netResponse
		err  error
	}
	// the event loop is blocked meanwhile: bound the wait for a slot too
	ctx, stop := context.WithTimeout(ctx, syncFetchTimeout)
	defer stop()
	ch := make(chan result, 1)
	t := w.fetchScheduled(ctx, nr, initiator, func(fn func()) { fn() }, func(resp *netResponse, err error) {
		ch <- result{resp, err}
	})
	tick := time.NewTicker(blockingPoll)
	defer tick.Stop()
wait:
	for {
		select {
		case r := <-ch:
			return r.resp, r.err
		case <-tick.C:
			// no bytecode runs meanwhile, so the runtime cannot notice an
			// interrupt by itself (hostinterrupt.go)
			if w.pollInterrupt() {
				stop() // aborts a running request
				t.cancel()
				return nil, errSyncInterrupted
			}
		case <-ctx.Done():
			break wait
		}
	}
	if t.cancel() {
		return nil, wrapNetErr(ctx, ctx.Err())
	}
	select {
	case r := <-ch: // finished meanwhile (or failed with ctx's error)
		return r.resp, r.err
	case <-time.After(5 * time.Second):
		return nil, wrapNetErr(ctx, ctx.Err())
	}
}

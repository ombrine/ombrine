package webapi

// Service Workers, running a worker: the realm on its own goroutine
// (a worker global without a creating window), the initial evaluation,
// events with their extended lifetime, idle termination and restart.
//
// A version's worker starts on demand (an event needs it) from the
// version's script resources (the main script, imported scripts and
// modules recorded while it was installed), never from the network once
// installed. It stops after swIdleTimeout without events, when an event
// outlives swMaxEventTime, when the version becomes redundant or the
// registry closes. Each entry into its JS is bounded by swTaskTimeLimit
// (the js time limit, as for windows), and termination interrupts
// running JS like Worker.terminate().

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"browser/internal/coi"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
	"browser/profile/swstore"
)

// swWorker is a running instance of a version.
type swWorker struct {
	r     *SWRegistry
	v     *swVersion
	h     *workerHandle
	ready chan struct{} // closed after the initial evaluation
	err   error         // evaluation failure, set before ready closes

	// guarded by r.mu
	pending   int  // events dispatched or queued, not finished
	waiting   int  // events waiting for readiness (runEvent, beginWait)
	watchdog  bool // a start timeout is armed for an abandoned wait
	idle      *time.Timer
	stopped   bool
	stopOnce  sync.Once
	lastEvent time.Time

	win *Window // the realm (worker goroutine only; set before ready closes)
}

// swEvalError is a failed initial evaluation (message for the console
// and the register() rejection).
type swEvalError struct{ msg string }

func (e *swEvalError) Error() string { return "evaluation failed: " + e.msg }

var (
	errSWStopped  = errors.New("the service worker was stopped")
	errSWBusy     = errors.New("too many events are waiting for the service worker")
	errSWBlocked  = errors.New("JavaScript is blocked for the service worker's site")
	errSWTimedOut = errors.New("the service worker did not respond in time")
)

// startWorker returns v's running worker, starting it if needed.
// install is set for the evaluation of a version being installed.
func (r *SWRegistry) startWorker(v *swVersion, install bool) (*swWorker, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errSWStopped
	}
	if sw := v.worker; sw != nil && !sw.stopped {
		return sw, nil
	}
	if v.state == "redundant" {
		return nil, errSWStopped
	}
	if !install && r.cfg.ScriptAllowed != nil && !r.cfg.ScriptAllowed(v.reg.key, v.scriptURL) {
		return nil, errSWBlocked
	}
	sw := &swWorker{r: r, v: v, ready: make(chan struct{}), lastEvent: time.Now()}
	sw.h = r.newHandle(v)
	v.worker = sw
	go sw.run()
	return sw, nil
}

// newHandle creates the worker-style handle of a service worker realm:
// no creating window, its own group (no page budget, no bfcache).
func (r *SWRegistry) newHandle(v *swVersion) *workerHandle {
	key := v.reg.key
	org := key.origin()
	top := swTopURL(key, v.scriptURL)
	crossSite := key.TopSite != "" && key.TopSite != siteKey(org)
	cfg := workerConfig{url: v.scriptURL, module: v.typ == "module", credentials: 0, origin: org, creatorOrigin: org,
		creatorURL: v.scriptURL, topURL: top, partition: key.TopSite, secure: true, loader: r.cfg.Loader, fonts: r.cfg.Fonts,
		crossSite: crossSite}
	if crossSite {
		cfg.siteCookies = crossSiteForCookies()
	} else {
		cfg.siteCookies = top
	}
	if r.cfg.Bucket != nil {
		cfg.bucket = r.cfg.Bucket(key)
	}
	o := r.cfg.Options
	if f := r.cfg.UserAgent; f != nil {
		if ua := f(key); ua != "" {
			// the site's browser identity, for navigator and fetches
			o.UserAgent = ua
			base := o.NetContext
			if base == nil {
				base = context.Background()
			}
			o.NetContext = netload.WithUserAgent(base, ua)
		}
	}
	if o.UserAgent == "" && r.cfg.Loader != nil {
		o.UserAgent = r.cfg.Loader.UserAgent
	}
	o.TimeLimit = swTaskTimeLimit
	o.MemoryLimit = DefaultWorkerMemoryLimit
	o.MaxWorkers = -1 // no dedicated workers in service workers
	cfg.opts = o
	return &workerHandle{outside: &portCore{}, inside: &portCore{}, group: &workerGroup{max: 1},
		loop: newWorkerLoop(), cfg: cfg, done: make(chan struct{})}
}

// waitReady waits for the initial evaluation.
func (sw *swWorker) waitReady(d time.Duration) error {
	return sw.waitReadyCtx(context.Background(), d)
}

// waitReadyCtx is waitReady, giving up early when ctx is done. A worker
// still starting when its waiter gives up is stopped at the end of the
// start timeout all the same (one timer per worker, no goroutine).
func (sw *swWorker) waitReadyCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-sw.ready:
		return sw.err
	case <-sw.h.done:
		select {
		case <-sw.ready:
			return sw.err
		default:
		}
		return errSWStopped
	case <-t.C:
		sw.stop("start timeout")
		return errSWTimedOut
	case <-ctx.Done():
		sw.r.mu.Lock()
		arm := !sw.watchdog
		sw.watchdog = true
		sw.r.mu.Unlock()
		if arm {
			time.AfterFunc(d, func() {
				select {
				case <-sw.ready:
				case <-sw.h.done:
				default:
					sw.stop("start timeout")
				}
			})
		}
		return ctx.Err()
	}
}

// beginWait admits an event waiting for the worker's readiness; false
// past swMaxQueued waiters. endWait undoes it.
func (sw *swWorker) beginWait() bool {
	sw.r.mu.Lock()
	defer sw.r.mu.Unlock()
	if sw.stopped || sw.waiting >= swMaxQueued {
		return false
	}
	sw.waiting++
	return true
}

func (sw *swWorker) endWait() {
	sw.r.mu.Lock()
	if sw.waiting > 0 {
		sw.waiting--
	}
	sw.r.mu.Unlock()
}

// run is the worker goroutine.
func (sw *swWorker) run() {
	h := sw.h
	readyDone := false
	setReady := func(err error) {
		if !readyDone {
			readyDone = true
			sw.err = err
			close(sw.ready)
		}
	}
	defer sw.finish()
	h.group.enterRun()
	defer h.group.leaveRun()
	var w *Window
	defer func() {
		if x := recover(); x != nil {
			msg := fmt.Sprintf("internal error in service worker: %v", x)
			sw.r.console(sw.v.reg.key, "error", msg)
			setReady(&swEvalError{msg: msg})
		}
		setReady(errSWStopped)
		if w != nil {
			func() {
				defer func() { recover() }()
				w.Close()
			}()
		}
	}()
	res, err := sw.r.versionResources(sw.v)
	if err != nil || len(res) == 0 {
		setReady(&swEvalError{msg: "the service worker's scripts are missing"})
		return
	}
	if h.terminated.Load() {
		return
	}
	w = newSWWindow(sw)
	sw.win = w
	h.mu.Lock()
	h.rt, h.cancel = w.rt, w.cancelCtx
	h.mu.Unlock()
	if h.terminated.Load() {
		return
	}
	main := res[0]
	mainHdr := resourceHeader(&main)
	w.setWorkerCSP(cspListFromResponse(mainHdr, sw.v.scriptURL))
	w.opts.EmbedderPolicy = coi.ParseEmbedderPolicy(mainHdr)
	w.setWorkerRefPolicy("", &netload.Response{Header: mainHdr})
	src := decodeUTF8BOM(main.Body)
	var evalErr error
	if sw.v.typ == "module" {
		evalErr = w.runSWModule(src, sw.v.scriptURL.String())
	} else {
		evalErr = w.runSWClassic(src, sw.v.scriptURL.String())
	}
	if h.terminated.Load() {
		return
	}
	if evalErr != nil {
		setReady(evalErr)
		return
	}
	hasFetch := w.listeners.HasType("fetch")
	sw.r.mu.Lock()
	if !sw.v.evaluated {
		sw.v.evaluated = true
		sw.v.hasFetch = hasFetch
	}
	sw.r.mu.Unlock()
	setReady(nil)
	sw.armIdle()
	w.wk.runLoop()
}

// runSWClassic evaluates a classic service worker script; an exception
// fails the evaluation.
func (w *Window) runSWClassic(src, u string) (err error) {
	defer w.guard("service worker script", w.depth)
	w.enter()
	_, e := w.rt.RunScript(u, src)
	if e != nil {
		w.reportException(e)
		err = &swEvalError{msg: w.errorMessage(e)}
	}
	w.exit()
	return err
}

// runSWModule evaluates a module service worker script.
func (w *Window) runSWModule(src, u string) (err error) {
	defer w.guard("service worker module", w.depth)
	w.enter()
	_, e := w.rt.RunModule(u, src)
	if e != nil {
		w.reportException(e)
		err = &swEvalError{msg: w.errorMessage(e)}
	}
	w.exit()
	return err
}

// newSWWindow creates the ServiceWorkerGlobalScope (worker goroutine).
func newSWWindow(sw *swWorker) *Window {
	h := sw.h
	cfg := &h.cfg
	u := *cfg.url
	wk := &workerScope{h: h, url: &u, topURL: cfg.topURL, siteCookies: cfg.siteCookies, crossSite: cfg.crossSite,
		partition: cfg.partition, module: cfg.module, secure: true, loop: h.loop, creatorSpace: netload.AddressSpace(0)}
	wk.sw = &swScope{sw: sw, v: sw.v, reg: sw.v.reg, r: sw.r, events: map[any]*swEventState{}}
	key := sw.v.reg.key
	host := &workerHost{wk: wk, loader: cfg.loader, fonts: cfg.fonts}
	host.console = func(level, s string) { sw.r.console(key, level, s) }
	w := newWindowCore(host, cfg.opts)
	w.wk, wk.w = wk, w
	w.SetEffectiveOrigin(cfg.origin)
	w.installWorkerScope()
	w.installCompileHooks()
	return w
}

// finish runs when the worker goroutine exits.
func (sw *swWorker) finish() {
	h := sw.h
	h.terminated.Store(true)
	h.inside.close()
	h.loop.shutdown()
	r := sw.r
	r.mu.Lock()
	sw.stopped = true
	if sw.idle != nil {
		sw.idle.Stop()
		sw.idle = nil
	}
	if sw.v.worker == sw {
		sw.v.worker = nil
	}
	reg := sw.v.reg
	r.mu.Unlock()
	close(h.done)
	// a waiting worker may activate, an uninstalling registration go,
	// now that this one has no events left
	r.afterClientGone(reg)
}

// stop terminates the worker (any goroutine).
func (sw *swWorker) stop(reason string) {
	sw.stopOnce.Do(func() {
		sw.r.mu.Lock()
		sw.stopped = true
		if sw.idle != nil {
			sw.idle.Stop()
			sw.idle = nil
		}
		sw.r.mu.Unlock()
		sw.h.terminate()
	})
}

// busyLocked reports events in flight (r.mu held).
func (sw *swWorker) busyLocked() bool { return sw.pending > 0 }

// beginEvent counts an event; false if the worker is stopping or full.
func (sw *swWorker) beginEvent() bool {
	sw.r.mu.Lock()
	defer sw.r.mu.Unlock()
	if sw.stopped || sw.pending >= swMaxEventsInLoop {
		return false
	}
	sw.pending++
	sw.lastEvent = time.Now()
	if sw.idle != nil {
		sw.idle.Stop()
		sw.idle = nil
	}
	return true
}

// endEvent uncounts an event and arms the idle timer when none is left.
func (sw *swWorker) endEvent() {
	sw.r.mu.Lock()
	if sw.pending > 0 {
		sw.pending--
	}
	idle := sw.pending == 0 && !sw.stopped
	reg := sw.v.reg
	sw.r.mu.Unlock()
	if idle {
		sw.armIdle()
		sw.r.afterClientGone(reg) // Try Activate / Try Clear once events are done
	}
}

// armIdle starts the idle timer.
func (sw *swWorker) armIdle() {
	sw.r.mu.Lock()
	defer sw.r.mu.Unlock()
	if sw.stopped || sw.pending > 0 {
		return
	}
	if sw.idle != nil {
		sw.idle.Stop()
	}
	sw.idle = time.AfterFunc(swIdleTimeout, func() {
		sw.r.mu.Lock()
		stop := sw.pending == 0 && !sw.stopped
		sw.r.mu.Unlock()
		if stop {
			sw.stop("idle")
		}
	})
}

// runEvent dispatches a functional or lifecycle event: start the worker
// if needed, then run dispatch on its loop. dispatch must call finish
// exactly once when the event (and its extended lifetime) is over. The
// event is abandoned (the worker stopped) after swMaxEventTime. The
// returned channel is closed when finish ran or the worker stopped.
func (r *SWRegistry) runEvent(ctx context.Context, v *swVersion, startTimeout time.Duration, dispatch func(w *Window, finish func())) (<-chan struct{}, error) {
	sw, err := r.startWorker(v, false)
	if err != nil {
		return nil, err
	}
	// admission before any wait (security re-audit W2): at most
	// swMaxQueued events wait for one worker's readiness, each on its
	// caller's goroutine (the wait starts none)
	if !sw.beginWait() {
		return nil, errSWBusy
	}
	err = sw.waitReadyCtx(ctx, startTimeout)
	sw.endWait()
	if err != nil {
		return nil, err
	}
	if !sw.beginEvent() {
		return nil, errSWStopped
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func() {
		once.Do(func() {
			close(done)
			sw.endEvent()
		})
	}
	timer := time.AfterFunc(swMaxEventTime, func() {
		select {
		case <-done:
		default:
			r.console(v.reg.key, "warn", "A service worker event of scope "+v.reg.scopeStr+" took longer than 5 minutes; the worker was stopped.")
			sw.stop("event timeout")
			finish()
		}
	})
	go func() {
		select {
		case <-done:
		case <-sw.h.done:
			finish()
		}
		timer.Stop()
	}()
	posted := sw.h.loop.post(func() {
		w := sw.win
		if w == nil || w.halted() {
			finish()
			return
		}
		dispatch(w, finish)
	})
	if !posted {
		finish()
		return nil, errSWStopped
	}
	return done, nil
}

// dispatchLifecycle dispatches install or activate and waits for it;
// ok is false if a waitUntil promise rejected (install fails).
func (r *SWRegistry) dispatchLifecycle(v *swVersion, typ string) (bool, error) {
	ok := true
	var mu sync.Mutex
	sw, err := r.startWorker(v, typ == "install")
	if err != nil {
		return false, err
	}
	if err := sw.waitReady(swStartTimeout); err != nil {
		return false, err
	}
	if !sw.beginEvent() {
		return false, errSWStopped
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func(success bool) {
		once.Do(func() {
			mu.Lock()
			ok = success
			mu.Unlock()
			close(done)
			sw.endEvent()
		})
	}
	sw.h.loop.post(func() {
		w := sw.win
		if w == nil || w.halted() {
			finish(false)
			return
		}
		iface := "ExtendableEvent"
		if typ == "install" {
			iface = "InstallEvent"
		}
		w.swDispatchExtendable(typ, iface, nil, func(rejected bool) { finish(!rejected) })
	})
	t := time.NewTimer(swMaxEventTime)
	defer t.Stop()
	select {
	case <-done:
	case <-sw.h.done:
		finish(false)
	case <-t.C:
		r.console(v.reg.key, "warn", "The "+typ+" event of the service worker of scope "+v.reg.scopeStr+" took longer than 5 minutes.")
		sw.stop("event timeout")
		finish(false)
	}
	mu.Lock()
	defer mu.Unlock()
	if typ == "activate" {
		return true, nil // activation never fails
	}
	return ok, nil
}

// ---------------------------------------------------------------------------
// Script resources of the realm (importScripts, module graph)

// swScope is the service worker part of a worker global (worker
// goroutine only, except the immutable fields).
type swScope struct {
	sw     *swWorker
	v      *swVersion
	reg    *swRegistration
	r      *SWRegistry
	objs   *swObjects
	events map[any]*swEventState // extendable events in dispatch or extended
	cliObj *js.Object            // self.clients
	// window interaction (clients.openWindow, Client.focus) is allowed
	// until this time (a notificationclick being handled)
	interactUntil time.Time
}

// swScriptResource returns the source of an imported script or module
// u: during installation it is fetched (with the update's cache mode)
// and recorded in the version's script resource map; afterwards only
// recorded resources are served (a network error otherwise, as in
// Chromium).
func (w *Window) swScriptResource(u string, module bool) (string, bool, error) {
	s := w.wk.sw
	r, v := s.r, s.v
	pu, err := netload.ParseURL(u)
	if err != nil {
		return "", false, err
	}
	key := netload.StripFragment(pu).String()
	r.mu.Lock()
	state := v.state
	for i := range v.resources {
		if v.resources[i].URL == key && (i > 0 || module) {
			body := v.resources[i].Body
			muted := !module && (v.muted[key] || !origin.SameOriginURL(w.effOrigin(), pu))
			r.mu.Unlock()
			return decodeUTF8BOM(body), muted, nil
		}
	}
	r.mu.Unlock()
	if state != "parsed" && state != "installing" {
		return "", false, fmt.Errorf("the script was not imported while the service worker was installed")
	}
	if !w.freezeGate() {
		return "", false, errWorkerTerminated
	}
	fetchOpts := swScriptFetchOpts{
		csp:       w.CSPList(),
		cspReport: w.cspPostReport,
		coep:      w.opts.EmbedderPolicy,
		coiReport: w.coiReporter(),
	}
	resp, err := r.scriptFetch(w.ctx, s.reg, pu, false, module, v.scriptURL, false, fetchOpts)
	if err != nil {
		return "", false, err
	}
	muted := !module && resp.Tainting == secfetch.Opaque
	res := resourceOf(netload.StripFragment(pu), resp)
	r.mu.Lock()
	total := int64(0)
	for _, x := range v.resources {
		total += int64(len(x.Body))
	}
	if len(v.resources) >= swstore.MaxResources || total+int64(len(res.Body)) > swstore.MaxVersionBytes {
		r.mu.Unlock()
		return "", false, fmt.Errorf("the service worker imports too many scripts")
	}
	v.resources = append(v.resources, res)
	if muted {
		if v.muted == nil {
			v.muted = map[string]bool{}
		}
		v.muted[key] = true
	}
	r.mu.Unlock()
	return decodeUTF8BOM(res.Body), muted, nil
}

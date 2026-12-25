package webapi

// Service Workers, the registry: registrations per storage key, the job
// queue (register, update, unregister), the update algorithm (script
// fetch, byte comparison, Service-Worker-Allowed, 24-hour staleness),
// install and activate, persistence in the storage bucket
// (profile/swstore) and the clients (windows) that may be controlled.
// The worker side (realm, events, idle termination) is in sw_worker.go
// and sw_scope.go, the window side (navigator.serviceWorker) in
// sw_container.go, fetch interception in sw_fetch.go.
//
// One SWRegistry serves one profile (the embedder keeps one per profile,
// or per loader for pages without a profile). Everything here is
// goroutine-safe: state is guarded by SWRegistry.mu, jobs run on their
// own goroutines, realms are reached by posting tasks to their loops.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/gfx/text"
	"browser/internal/coi"
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/profile/swstore"
)

// Service worker limits and timings (Chromium's where it has them).
const (
	swIdleTimeout     = 30 * time.Second // an idle worker is stopped
	swMaxEventTime    = 5 * time.Minute  // an event (and its waitUntil promises) may last this long
	swStartTimeout    = 30 * time.Second // evaluating the script
	swNavTimeout      = 10 * time.Second // a navigation falls back to the network after this
	swStaleAfter      = 24 * time.Hour   // update check bypasses the HTTP cache after this
	swScriptTimeout   = 30 * time.Second // fetching one script
	swTaskTimeLimit   = 30 * time.Second // one entry into the worker's JS
	swMaxJobs         = 64               // queued jobs per registration
	swMaxClients      = 4096             // clients known to a registry
	swMaxQueued       = 1000             // events waiting for a worker
	swMaxEventsInLoop = 2000             // events dispatched but not finished
	swSoftUpdateDelay = 1 * time.Second  // Chromium delays the post-navigation update
)

// SWKey is a storage key: the partition (schemeful top-level site) and
// the origin, as profile.StorageKey.
type SWKey struct{ TopSite, Origin string }

func (k SWKey) id() string { return k.TopSite + "\x00" + k.Origin }

// origin returns the key's origin (opaque if it does not parse).
func (k SWKey) origin() origin.Origin {
	u, err := netload.ParseURL(k.Origin + "/")
	if err != nil || k.Origin == "" {
		return origin.NewOpaque()
	}
	return origin.FromURL(u)
}

// SWConfig configures a registry. Callbacks may be called on any
// goroutine and must not block for long.
type SWConfig struct {
	Loader *netload.Loader
	Fonts  *text.FontDB
	// Options are the base options of service worker realms (user agent,
	// language, StorageNamespace, NetContext, ScriptURLAllowed);
	// limits are set by the registry.
	Options Options
	// Store returns the persistent registration store of key (the
	// storage bucket's, profile/swstore); nil keeps the key's
	// registrations in the registry's memory (no profile, opaque
	// partitions).
	Store func(key SWKey) *swstore.Store
	// Bucket returns the storage bucket a worker of key uses for
	// IndexedDB and the Cache API (nil: none).
	Bucket func(key SWKey) StorageBucket
	// Keys lists the storage keys that have stored registrations
	// (List, the about: page).
	Keys func() []SWKey
	// ScriptAllowed is the site's JavaScript setting: false keeps the
	// key's workers from running (fetches go to the network,
	// register() rejects). Called from the registry's and the
	// workers' goroutines: must be goroutine-safe and not block.
	ScriptAllowed func(key SWKey, script *url.URL) bool
	// OpenWindow opens u in a new tab for clients.openWindow (only
	// called while window interaction is allowed); done gets the new
	// client's id ("" if it is not a client of key) or an error.
	OpenWindow func(key SWKey, u *url.URL, done func(clientID string, err error))
	// ShowNotification shows a persistent notification
	// (ServiceWorkerRegistration.showNotification); events gets
	// "click", "close" or "error". 0, err when refused.
	ShowNotification func(key SWKey, n NotificationData, events func(kind string)) (uint64, error)
	// NotificationPermission is the origin's notification permission.
	NotificationPermission func(key SWKey) string
	// Console receives the workers' console output.
	Console func(key SWKey, level, msg string)
	// UserAgent is the User-Agent of key's workers (navigator.userAgent
	// and their fetches): the browser identity of its top-level site
	// (netload/uaidentity.go). nil or "": Options.UserAgent.
	UserAgent func(key SWKey) string
}

// SWRegistry holds the service worker registrations of one profile.
type SWRegistry struct {
	cfg SWConfig

	mu      sync.Mutex
	regs    map[string]*swRegistration // key.id() + "\x00" + scope
	loaded  map[string]bool            // key.id() whose store was read
	mem     map[string]*swstore.Store  // memory stores (no profile)
	subs    map[string]func()          // store subscriptions
	clients map[string]*SWClient
	realms  map[*swObjects]struct{} // realms holding registration/worker objects
	queues  map[string]*swQueue     // job queues by regID
	nextVer uint64
	nextCli uint64
	closed  bool
}

// NewSWRegistry creates a registry.
func NewSWRegistry(cfg SWConfig) *SWRegistry {
	return &SWRegistry{cfg: cfg, regs: map[string]*swRegistration{}, loaded: map[string]bool{},
		mem: map[string]*swstore.Store{}, subs: map[string]func(){}, clients: map[string]*SWClient{},
		realms: map[*swObjects]struct{}{}, queues: map[string]*swQueue{}}
}

// Close stops every running worker and drops the registry's memory
// state (stored registrations stay in the profile).
func (r *SWRegistry) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	var ws []*swWorker
	for _, reg := range r.regs {
		for _, v := range reg.versions() {
			if v.worker != nil {
				ws = append(ws, v.worker)
			}
		}
	}
	subs := r.subs
	r.subs = map[string]func(){}
	r.mu.Unlock()
	for _, cancel := range subs {
		cancel()
	}
	for _, w := range ws {
		w.stop("registry closed")
	}
}

// swRegistration is a service worker registration.
type swRegistration struct {
	r        *SWRegistry
	key      SWKey
	scope    *url.URL
	scopeStr string
	store    *swstore.Store

	// guarded by r.mu
	updateViaCache              string
	lastUpdateCheck             time.Time
	navPreload                  bool
	navPreloadHeader            string
	installing, waiting, active *swVersion
	uninstalling                bool
	removed                     bool
	softTimer                   *time.Timer
	gen                         uint64 // bumped by each Update Registration State
	// Background Sync (sw_scope.go queueSync): tags waiting for their
	// sync event, and whether the registration's dispatcher runs
	syncTags    []string
	syncRunning bool
}

// versions returns the registration's versions (r.mu held).
func (reg *swRegistration) versions() []*swVersion {
	var out []*swVersion
	for _, v := range []*swVersion{reg.installing, reg.waiting, reg.active} {
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// newest is the newest worker (r.mu held).
func (reg *swRegistration) newest() *swVersion {
	switch {
	case reg.installing != nil:
		return reg.installing
	case reg.waiting != nil:
		return reg.waiting
	}
	return reg.active
}

// swVersion is a service worker (one version of a registration's script).
type swVersion struct {
	reg       *swRegistration
	id        uint64 // process-unique
	storeID   int64  // swstore version ID, 0 until stored
	scriptURL *url.URL
	typ       string // classic or module

	// guarded by r.mu
	state       string // parsed, installing, installed, activating, activated, redundant
	resources   []swstore.Resource
	muted       map[string]bool // imported classic scripts whose response was opaque (error muting)
	resLoaded   bool
	hasFetch    bool
	skipWaiting bool
	installedAt time.Time
	worker      *swWorker
	evaluated   bool // the initial evaluation ran (set of event types known)

	// msgWaiting counts message events posted to the version that have
	// not reached its worker yet (swPostToWorker admission)
	msgWaiting atomic.Int32
}

// ServiceWorkerVersion identifies a service worker for the embedder (a
// navigation's controller). Opaque.
type ServiceWorkerVersion struct{ v *swVersion }

// SWRegistrationInfo describes a registration for the about: page.
type SWRegistrationInfo struct {
	Key            SWKey
	Scope          string
	ScriptURL      string
	State          string // the newest worker's state
	Running        bool
	Clients        int
	LastUpdate     time.Time
	Installing     bool
	Waiting        bool
	UpdateViaCache string
}

// ---------------------------------------------------------------------------
// Keys, stores and loading

// storeFor returns the store of key, loading its registrations into the
// map on first use (r.mu held).
func (r *SWRegistry) storeForLocked(key SWKey) *swstore.Store {
	var st *swstore.Store
	if r.cfg.Store != nil {
		st = r.cfg.Store(key)
	}
	if st == nil {
		st = r.mem[key.id()]
		if st == nil {
			st = swstore.New(swstore.Options{})
			r.mem[key.id()] = st
		}
	}
	if !r.loaded[key.id()] {
		r.loaded[key.id()] = true
		r.loadLocked(key, st)
		if _, ok := r.subs[key.id()]; !ok {
			k := key
			r.subs[key.id()] = st.Subscribe(func() { go r.storeChanged(k, st) })
		}
	}
	return st
}

// loadLocked creates the registrations stored for key (r.mu held).
func (r *SWRegistry) loadLocked(key SWKey, st *swstore.Store) {
	list, err := st.List()
	if err != nil {
		return
	}
	for _, sr := range list {
		u, err := netload.ParseURL(sr.Scope)
		if err != nil || !origin.SameOriginURL(key.origin(), u) {
			continue
		}
		id := key.id() + "\x00" + sr.Scope
		if r.regs[id] != nil {
			continue
		}
		reg := &swRegistration{r: r, key: key, scope: u, scopeStr: sr.Scope, store: st,
			updateViaCache: orDefault(sr.UpdateViaCache, "imports"), lastUpdateCheck: sr.LastUpdateCheck,
			navPreload: sr.NavPreload, navPreloadHeader: orDefault(sr.NavPreloadHeader, "true")}
		mk := func(sv *swstore.Version, state string) *swVersion {
			if sv == nil {
				return nil
			}
			su, err := netload.ParseURL(sv.ScriptURL)
			if err != nil {
				return nil
			}
			r.nextVer++
			return &swVersion{reg: reg, id: r.nextVer, storeID: sv.ID, scriptURL: su, typ: orDefault(sv.Type, "classic"),
				state: state, resources: sv.Resources, hasFetch: sv.HasFetchHandler, installedAt: sv.InstalledAt, evaluated: true}
		}
		reg.active = mk(sr.Active, "activated")
		reg.waiting = mk(sr.Waiting, "installed")
		if reg.active == nil && reg.waiting == nil {
			continue
		}
		r.regs[id] = reg
	}
}

// storeChanged drops registrations whose stored record went away (site
// data cleared): their workers stop and their clients lose their
// controller.
func (r *SWRegistry) storeChanged(key SWKey, st *swstore.Store) {
	list, err := st.List()
	if err != nil {
		return
	}
	have := map[string]bool{}
	for _, sr := range list {
		have[sr.Scope] = true
	}
	r.mu.Lock()
	var gone []*swRegistration
	for _, reg := range r.regs {
		if reg.key != key || reg.store != st || have[reg.scopeStr] {
			continue
		}
		// a registration that was never stored yet (first install
		// running) stays
		stored := false
		for _, v := range reg.versions() {
			if v.storeID != 0 {
				stored = true
			}
		}
		if stored {
			gone = append(gone, reg)
		}
	}
	for _, reg := range gone {
		r.clearRegistrationLocked(reg, false)
	}
	r.mu.Unlock()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// regID is the map key of a registration.
func regID(key SWKey, scope string) string { return key.id() + "\x00" + scope }

// getLocked returns the registration of (key, scope) (r.mu held).
func (r *SWRegistry) getLocked(key SWKey, scope string) *swRegistration {
	r.storeForLocked(key)
	return r.regs[regID(key, scope)]
}

// matchLocked implements Match Service Worker Registration: the
// registration of key whose scope is the longest prefix of u (r.mu held).
func (r *SWRegistry) matchLocked(key SWKey, u *url.URL) *swRegistration {
	r.storeForLocked(key)
	s := netload.StripFragment(u).String()
	var best *swRegistration
	for _, reg := range r.regs {
		if reg.key != key || reg.uninstalling || reg.removed {
			continue
		}
		if strings.HasPrefix(s, reg.scopeStr) && (best == nil || len(reg.scopeStr) > len(best.scopeStr)) {
			best = reg
		}
	}
	return best
}

// keyRegsLocked returns the registrations of key in scope order (r.mu held).
func (r *SWRegistry) keyRegsLocked(key SWKey) []*swRegistration {
	r.storeForLocked(key)
	var out []*swRegistration
	for _, reg := range r.regs {
		if reg.key == key && !reg.uninstalling && !reg.removed {
			out = append(out, reg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].scopeStr < out[j].scopeStr })
	return out
}

// List describes every registration of the profile (stored and live).
func (r *SWRegistry) List() []SWRegistrationInfo {
	var keys []SWKey
	if r.cfg.Keys != nil {
		keys = r.cfg.Keys()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range keys {
		r.storeForLocked(k)
	}
	var out []SWRegistrationInfo
	for _, reg := range r.regs {
		if reg.removed {
			continue
		}
		n := reg.newest()
		info := SWRegistrationInfo{Key: reg.key, Scope: reg.scopeStr, LastUpdate: reg.lastUpdateCheck,
			Installing: reg.installing != nil, Waiting: reg.waiting != nil, UpdateViaCache: reg.updateViaCache}
		if n != nil {
			info.ScriptURL, info.State = n.scriptURL.String(), n.state
		}
		if reg.uninstalling {
			info.State = "uninstalling"
		}
		for _, v := range reg.versions() {
			if v.worker != nil {
				info.Running = true
			}
		}
		for _, c := range r.clients {
			if c.controller() != nil && c.controller().reg == reg {
				info.Clients++
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key.id() < out[j].Key.id()
		}
		return out[i].Scope < out[j].Scope
	})
	return out
}

// Unregister unregisters (key, scope) as the about: page's button does.
func (r *SWRegistry) Unregister(key SWKey, scope string, done func(bool)) {
	r.schedule(&swJob{kind: jobUnregister, key: key, scope: scope, doneBool: func(ok bool, err error) {
		if done != nil {
			done(ok && err == nil)
		}
	}})
}

// ---------------------------------------------------------------------------
// Clients

// SWClientInit describes a new client (a window's environment).
type SWClientInit struct {
	ID        string // reserved id (NewSWClientID), or "" for a fresh one
	Key       SWKey
	URL       *url.URL
	FrameType string // "top-level", "nested", "auxiliary"
	Secure    bool   // the window is a secure context
	// Controller is the service worker the navigation request went
	// through (nil: none); a client created for a matching blob: or
	// about:blank URL may take its creator's.
	Controller *ServiceWorkerVersion
	// ContextID identifies the browsing context (tab or frame): the
	// client a WindowClient.navigate() creates is found by it.
	ContextID string
}

// SWClient is a service worker client (a window). Fields are
// goroutine-safe.
type SWClient struct {
	r         *SWRegistry
	id        string
	key       SWKey
	url       atomic.Pointer[url.URL]
	frameType string
	secure    bool
	seq       uint64 // creation order
	ctl       atomic.Pointer[swVersion]
	hidden    atomic.Bool
	focused   atomic.Bool
	focusTime atomic.Int64
	closed    atomic.Bool
	ready     atomic.Bool
	frozenF   atomic.Bool // in the back/forward cache
	ctxID     string
	created   time.Time
	mu        sync.Mutex
	w         *Window // the window, once attached (Post only)
}

// SetFrozen records that the client's page entered (or left) the
// back/forward cache: frozen clients are not exposed to service workers.
func (c *SWClient) SetFrozen(f bool) {
	if c != nil {
		c.frozenF.Store(f)
	}
}

func (c *SWClient) frozen() bool { return c.frozenF.Load() }

// evict removes the client's page from the back/forward cache.
func (c *SWClient) evict(reason string) {
	c.mu.Lock()
	w := c.w
	c.mu.Unlock()
	if w != nil {
		w.bfEvict(reason)
	}
}

// NewSWClientID returns a fresh client id (navigation requests reserve
// the id of the client they create: FetchEvent.resultingClientId).
func NewSWClientID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// NewClient registers a client. It returns nil when the registry is
// closed or full.
func (r *SWRegistry) NewClient(in SWClientInit) *SWClient {
	if r == nil || in.URL == nil {
		return nil
	}
	id := in.ID
	if id == "" {
		id = NewSWClientID()
	}
	c := &SWClient{r: r, id: id, key: in.Key, frameType: orDefault(in.FrameType, "top-level"), secure: in.Secure,
		ctxID: in.ContextID, created: time.Now()}
	u := *in.URL
	c.url.Store(&u)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.clients) >= swMaxClients {
		return nil
	}
	r.nextCli++
	c.seq = r.nextCli
	if in.Controller != nil && in.Controller.v != nil && in.Secure {
		v := in.Controller.v
		if v.reg.key == in.Key && v.state != "redundant" {
			c.ctl.Store(v)
		}
	}
	r.clients[id] = c
	return c
}

// ID returns the client id.
func (c *SWClient) ID() string { return c.id }

// Closed reports whether the client was closed.
func (c *SWClient) Closed() bool { return c == nil || c.closed.Load() }

func (c *SWClient) controller() *swVersion { return c.ctl.Load() }

// Controlled reports whether a service worker controls the client.
func (c *SWClient) Controlled() bool { return c != nil && c.ctl.Load() != nil }

// SetHidden records the client's visibility (Client.visibilityState).
func (c *SWClient) SetHidden(h bool) {
	if c != nil {
		c.hidden.Store(h)
	}
}

// SetFocused records whether the client has focus (WindowClient.focused).
func (c *SWClient) SetFocused(f bool) {
	if c == nil {
		return
	}
	c.focused.Store(f)
	if f {
		c.focusTime.Store(time.Now().UnixNano())
	}
}

// SetURL records the client's URL (history.pushState, fragment changes).
func (c *SWClient) SetURL(u *url.URL) {
	if c != nil && u != nil {
		cu := *u
		c.url.Store(&cu)
	}
}

// Close removes the client (its document was unloaded or discarded):
// a waiting worker may activate, an unregistered registration may go.
func (c *SWClient) Close() {
	if c == nil || c.closed.Swap(true) {
		return
	}
	r := c.r
	r.mu.Lock()
	delete(r.clients, c.id)
	v := c.ctl.Load()
	r.mu.Unlock()
	if v != nil {
		r.afterClientGone(v.reg)
	}
}

// attach binds the client to its window (the window's loop).
func (c *SWClient) attach(w *Window) {
	c.mu.Lock()
	c.w = w
	c.mu.Unlock()
}

// detach drops the client's window (Window.Close): a client object a
// service worker still holds must not keep the document alive.
func (c *SWClient) detach() {
	c.mu.Lock()
	c.w = nil
	c.mu.Unlock()
}

// post runs fn on the client's window loop; false if gone.
func (c *SWClient) post(fn func(w *Window)) bool {
	c.mu.Lock()
	w := c.w
	c.mu.Unlock()
	if w == nil || c.closed.Load() {
		return false
	}
	w.Post("dom-manipulation", func() {
		if !w.closed {
			fn(w)
		}
	})
	return true
}

// usesLocked reports whether some client is controlled by a version of
// reg (r.mu held).
func (r *SWRegistry) usesLocked(reg *swRegistration) bool {
	for _, c := range r.clients {
		if v := c.ctl.Load(); v != nil && v.reg == reg && !c.closed.Load() {
			return true
		}
	}
	return false
}

// afterClientGone runs Try Activate and Try Clear Registration after a
// client stopped using reg.
func (r *SWRegistry) afterClientGone(reg *swRegistration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.usesLocked(reg) {
		return
	}
	if reg.uninstalling {
		r.tryClearLocked(reg)
		return
	}
	r.tryActivateLocked(reg)
}

// clientsOfKeyLocked returns the live clients of key in creation order
// (r.mu held).
func (r *SWRegistry) clientsOfKeyLocked(key SWKey) []*SWClient {
	var out []*SWClient
	for _, c := range r.clients {
		if c.key == key && !c.closed.Load() {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// MatchNavigation returns the active worker that handles a navigation
// to u in the partition of key (nil: none or no fetch handler needed).
// The caller dispatches the fetch event with HandleFetch.
func (r *SWRegistry) MatchNavigation(key SWKey, u *url.URL) *ServiceWorkerVersion {
	if r == nil || u == nil || !swSchemeOK(u) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	reg := r.matchLocked(key, u)
	if reg == nil || reg.active == nil {
		return nil
	}
	if r.cfg.ScriptAllowed != nil && !r.cfg.ScriptAllowed(key, reg.active.scriptURL) {
		return nil
	}
	return &ServiceWorkerVersion{v: reg.active}
}

// swSchemeOK reports whether u may have a service worker: https, or
// http on a potentially trustworthy host (localhost, loopback).
func swSchemeOK(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		return netload.IsPotentiallyTrustworthy(u)
	}
	return false
}

// ---------------------------------------------------------------------------
// Jobs

type swJobKind int

const (
	jobRegister swJobKind = iota
	jobUpdate
	jobUnregister
)

// swJob is a register, update or unregister job.
type swJob struct {
	kind           swJobKind
	key            SWKey
	scope          string
	scopeURL       *url.URL
	scriptURL      *url.URL
	typ            string
	updateViaCache string
	clientURL      *url.URL // the requesting client (referrer)
	soft           bool     // soft update: no promise
	forceBypass    bool
	// done is called (any goroutine) with the registration or an error;
	// doneBool for unregister jobs
	done     func(reg *swRegistration, err error)
	doneBool func(ok bool, err error)
	extra    []*swJob // equivalent jobs coalesced into this one
}

// swError is a job failure with its JS exception name.
type swError struct{ name, msg string }

func (e *swError) Error() string { return e.name + ": " + e.msg }

func swErr(name, format string, a ...any) error { return &swError{name, fmt.Sprintf(format, a...)} }

// jsError converts a job error to a JS exception.
func swJSError(prefix string, err error) error {
	var se *swError
	if errors.As(err, &se) {
		if se.name == "TypeError" {
			return TypeErr("%s%s", prefix, se.msg)
		}
		return DOMErr(se.name, prefix+se.msg)
	}
	return DOMErr("AbortError", prefix+err.Error())
}

// swQueue is the job queue of one (key, scope).
type swQueue struct {
	jobs    []*swJob
	running bool
}

// schedule implements Schedule Job: equivalent jobs are coalesced; jobs
// run one at a time per (key, scope).
func (r *SWRegistry) schedule(j *swJob) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		j.fail(swErr("InvalidStateError", "The service worker system is shutting down."))
		return
	}
	id := regID(j.key, j.scope)
	q := r.queues[id]
	if q == nil {
		q = &swQueue{}
		r.queues[id] = q
	}
	if n := len(q.jobs); n > 0 {
		last := q.jobs[n-1]
		if last.equivalent(j) && n > 1 {
			if len(last.extra) >= swMaxJobs {
				r.mu.Unlock()
				j.fail(swErr("InvalidStateError", "Too many pending service worker jobs."))
				return
			}
			last.extra = append(last.extra, j)
			r.mu.Unlock()
			return
		}
		if n >= swMaxJobs {
			r.mu.Unlock()
			j.fail(swErr("InvalidStateError", "Too many pending service worker jobs."))
			return
		}
	}
	q.jobs = append(q.jobs, j)
	start := !q.running
	q.running = true
	r.mu.Unlock()
	if start {
		go r.runJobs(id, q)
	}
}

func (j *swJob) equivalent(o *swJob) bool {
	if j.kind != o.kind || j.kind == jobUnregister || j.soft != o.soft {
		return false
	}
	if j.scriptURL == nil || o.scriptURL == nil {
		return j.kind == jobUpdate && j.scriptURL == nil && o.scriptURL == nil
	}
	return j.scriptURL.String() == o.scriptURL.String() && j.typ == o.typ && j.updateViaCache == o.updateViaCache
}

func (j *swJob) resolve(reg *swRegistration) {
	for _, x := range append([]*swJob{j}, j.extra...) {
		if x.done != nil {
			x.done(reg, nil)
		}
	}
}

func (j *swJob) fail(err error) {
	for _, x := range append([]*swJob{j}, j.extra...) {
		if x.done != nil {
			x.done(nil, err)
		}
		if x.doneBool != nil {
			x.doneBool(false, err)
		}
	}
}

func (j *swJob) resolveBool(ok bool) {
	for _, x := range append([]*swJob{j}, j.extra...) {
		if x.doneBool != nil {
			x.doneBool(ok, nil)
		}
	}
}

// runJobs runs queue q of id until it is empty.
func (r *SWRegistry) runJobs(id string, q *swQueue) {
	for {
		r.mu.Lock()
		if len(q.jobs) == 0 {
			q.running = false
			if r.queues[id] == q {
				delete(r.queues, id)
			}
			r.mu.Unlock()
			return
		}
		j := q.jobs[0]
		r.mu.Unlock()
		func() {
			defer func() {
				if x := recover(); x != nil {
					j.fail(swErr("AbortError", "internal error: %v", x))
				}
			}()
			switch j.kind {
			case jobRegister:
				r.runRegister(j)
			case jobUpdate:
				r.runUpdate(j)
			case jobUnregister:
				r.runUnregister(j)
			}
		}()
		r.mu.Lock()
		q.jobs[0] = nil
		q.jobs = q.jobs[1:]
		r.mu.Unlock()
	}
}

// Register implements the Register algorithm's validation (Start
// Register); clientURL is the caller's URL. done runs on any goroutine.
func (r *SWRegistry) register(key SWKey, clientURL, scriptURL, scopeURL *url.URL, typ, updateViaCache string, done func(*swRegistration, error)) {
	j := &swJob{kind: jobRegister, key: key, scriptURL: scriptURL, scopeURL: scopeURL, scope: scopeURL.String(),
		typ: typ, updateViaCache: updateViaCache, clientURL: clientURL, done: done}
	r.schedule(j)
}

// runRegister implements Register.
func (r *SWRegistry) runRegister(j *swJob) {
	org := j.key.origin()
	if !origin.SameOriginURL(org, j.scriptURL) {
		j.fail(swErr("SecurityError", "The origin of the provided scriptURL ('%s') does not match the current origin ('%s').", origin.FromURL(j.scriptURL).Serialize(), j.key.Origin))
		return
	}
	if !origin.SameOriginURL(org, j.scopeURL) {
		j.fail(swErr("SecurityError", "The origin of the provided scope ('%s') does not match the current origin ('%s').", origin.FromURL(j.scopeURL).Serialize(), j.key.Origin))
		return
	}
	if r.cfg.ScriptAllowed != nil && !r.cfg.ScriptAllowed(j.key, j.scriptURL) {
		j.fail(swErr("SecurityError", "JavaScript is blocked for this site."))
		return
	}
	r.mu.Lock()
	reg := r.getLocked(j.key, j.scope)
	if reg != nil && !reg.uninstalling {
		if n := reg.newest(); n != nil && n.scriptURL.String() == j.scriptURL.String() && reg.updateViaCache == j.updateViaCache && n.typ == j.typ {
			r.mu.Unlock()
			j.resolve(reg)
			return
		}
	}
	if reg == nil {
		if len(r.keyRegsLocked(j.key)) >= swstore.MaxRegistrations {
			r.mu.Unlock()
			j.fail(swErr("QuotaExceededError", "Too many service worker registrations for this origin."))
			return
		}
		st := r.storeForLocked(j.key)
		reg = &swRegistration{r: r, key: j.key, scope: j.scopeURL, scopeStr: j.scope, store: st,
			updateViaCache: j.updateViaCache, navPreloadHeader: "true"}
		r.regs[regID(j.key, j.scope)] = reg
	} else {
		reg.uninstalling = false
		reg.updateViaCache = j.updateViaCache
		if n := reg.newest(); n != nil && n.storeID != 0 {
			r.saveMetaLocked(reg)
		}
	}
	r.mu.Unlock()
	r.update(j, reg)
}

// runUpdate implements the Update job (and Soft Update).
func (r *SWRegistry) runUpdate(j *swJob) {
	r.mu.Lock()
	reg := r.getLocked(j.key, j.scope)
	if reg == nil || reg.uninstalling {
		r.mu.Unlock()
		j.fail(swErr("InvalidStateError", "Failed to update a ServiceWorker: The registration is not valid."))
		return
	}
	n := reg.newest()
	if n == nil {
		r.mu.Unlock()
		j.fail(swErr("InvalidStateError", "Failed to update a ServiceWorker: The registration has no worker."))
		return
	}
	if j.scriptURL == nil {
		j.scriptURL, j.typ = n.scriptURL, n.typ
	} else if j.scriptURL.String() != n.scriptURL.String() {
		r.mu.Unlock()
		j.fail(swErr("TypeError", "The script URL changed."))
		return
	}
	if j.typ == "" {
		j.typ = n.typ
	}
	if r.cfg.ScriptAllowed != nil && !r.cfg.ScriptAllowed(j.key, j.scriptURL) {
		r.mu.Unlock()
		j.fail(swErr("SecurityError", "JavaScript is blocked for this site."))
		return
	}
	r.mu.Unlock()
	r.update(j, reg)
}

// stale reports whether reg's last update check is older than 24 h (r.mu held).
func (reg *swRegistration) staleLocked() bool {
	return !reg.lastUpdateCheck.IsZero() && time.Since(reg.lastUpdateCheck) > swStaleAfter
}

// swScriptFetchOpts carries a service worker's CSP and COEP policies into
// scriptFetch for imported scripts and module graph fetches.
type swScriptFetchOpts struct {
	csp       *csp.List
	cspReport func([]csp.Violation)
	coep      coi.EmbedderPolicy
	coiReport func(level, msg string)
}

// scriptFetch fetches a script of a version being installed: the main
// script (top) or an imported script / module of the graph.
func (r *SWRegistry) scriptFetch(ctx context.Context, reg *swRegistration, u *url.URL, top bool, module bool, clientURL *url.URL, bypass bool, opts swScriptFetchOpts) (*secfetch.Response, error) {
	ld := r.cfg.Loader
	if ld == nil {
		return nil, swErr("TypeError", "No network loader.")
	}
	org := reg.key.origin()
	if a := r.cfg.Options.ScriptURLAllowed; a != nil && !scriptURLsAllowed(a, u) {
		return nil, swErr("SecurityError", "The script is blocked by this site's JavaScript setting.")
	}
	r.mu.Lock()
	uvc, stale := reg.updateViaCache, reg.staleLocked()
	r.mu.Unlock()
	cache := netload.CacheDefault
	if top {
		if uvc != "all" || bypass || stale {
			cache = netload.CacheNoCache
		}
	} else if uvc == "none" || bypass || stale {
		cache = netload.CacheNoCache
	}
	crossSite := reg.key.TopSite != "" && reg.key.TopSite != siteKey(org)
	req := secfetch.Request{URL: u, Dest: netload.DestScript, Header: http.Header{"Service-Worker": {"script"}},
		Mode: secfetch.SameOrigin, Credentials: secfetch.CredSameOrigin, Origin: org,
		Initiator: clientURL, TopLevel: swTopURL(reg.key, u), CrossSiteAncestor: crossSite,
		Cache: cache, MaxBodySize: swstore.MaxScriptSize + 1}
	cspBase := csp.Request{Directive: csp.ScriptSrcElem}
	if !top {
		req.Header = nil
		if !module {
			req.Mode = secfetch.NoCORS
			req.Credentials = secfetch.CredInclude
			coiNoCORSRequest(opts.coep, &req)
		} else {
			req.Mode = secfetch.CORS
		}
		if !opts.csp.Empty() {
			cspSecfetch(&req, opts.csp, cspBase, opts.cspReport)
		}
	} else {
		req.Redirect = netload.RedirectError
		if module {
			req.Credentials = secfetch.CredOmit
		}
	}
	if req.Initiator == nil {
		req.Initiator = u
	}
	if nc := r.cfg.Options.NetContext; nc != nil {
		ctx = swValueCtx{ctx, nc}
	}
	fctx, cancel := context.WithTimeout(ctx, swScriptTimeout)
	defer cancel()
	resp, err := secfetch.Fetch(fctx, ld, req)
	if err != nil {
		return nil, swErr("TypeError", "An unknown error occurred when fetching the script.")
	}
	if !top && !module {
		if err := coiCheckResponse(opts.coep, org, req, resp, opts.coiReport); err != nil {
			return nil, swErr("TypeError", "The script was blocked by Cross-Origin-Resource-Policy.")
		}
	}
	if !top && !opts.csp.Empty() {
		if cr := cspCheckHops(opts.csp, cspBase, resp.URLList); !cr.Allowed {
			return nil, swErr("TypeError", "The script was blocked by Content Security Policy.")
		}
	}
	if a := r.cfg.Options.ScriptURLAllowed; a != nil && !scriptURLsAllowed(a, append(resp.URLList, u)...) {
		return nil, swErr("SecurityError", "The script is blocked by this site's JavaScript setting.")
	}
	if !resp.OK() {
		return nil, swErr("TypeError", "A bad HTTP response code (%d) was received when fetching the script.", resp.Status)
	}
	if !secfetch.ScriptMIMEOK(resp.Response) {
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			return nil, swErr("SecurityError", "The script does not have a MIME type.")
		}
		return nil, swErr("SecurityError", "The script has an unsupported MIME type ('%s').", ct)
	}
	if int64(len(resp.Body)) > swstore.MaxScriptSize {
		return nil, swErr("TypeError", "The script is too large.")
	}
	return resp, nil
}

// swValueCtx takes values from vals and cancellation from the embedded
// context (the embedder's NetContext carries values only).
type swValueCtx struct {
	context.Context
	vals context.Context
}

func (c swValueCtx) Value(k any) any {
	if v := c.Context.Value(k); v != nil {
		return v
	}
	return c.vals.Value(k)
}

// swTopURL is the top-level URL of key's partition for requests made on
// its behalf (site for cookies).
func swTopURL(key SWKey, fallback *url.URL) *url.URL {
	if key.TopSite != "" {
		if u, err := netload.ParseURL(key.TopSite + "/"); err == nil {
			return u
		}
	}
	return fallback
}

// keptHeaders are the response headers stored with a script resource.
var keptHeaders = []string{"Content-Type", "Content-Security-Policy", "Content-Security-Policy-Report-Only",
	"Referrer-Policy", "Cross-Origin-Embedder-Policy", "Service-Worker-Allowed", "Last-Modified", "ETag"}

func resourceOf(u *url.URL, resp *secfetch.Response) swstore.Resource {
	res := swstore.Resource{URL: u.String(), Body: resp.Body, Size: int64(len(resp.Body))}
	for _, k := range keptHeaders {
		for _, v := range resp.Header.Values(k) {
			if len(res.Header) < swstore.MaxHeaders && len(v) <= swstore.MaxURLLen {
				res.Header = append(res.Header, swstore.Header{Name: k, Value: v})
			}
		}
	}
	return res
}

func resourceHeader(res *swstore.Resource) http.Header {
	h := http.Header{}
	for _, kv := range res.Header {
		h.Add(kv.Name, kv.Value)
	}
	return h
}

// update implements the Update algorithm.
func (r *SWRegistry) update(j *swJob, reg *swRegistration) {
	ctx := context.Background()
	r.mu.Lock()
	newest := reg.newest()
	r.mu.Unlock()
	resp, err := r.scriptFetch(ctx, reg, j.scriptURL, true, j.typ == "module", j.clientURL, j.forceBypass, swScriptFetchOpts{})
	if err == nil {
		err = checkMaxScope(j.scriptURL, reg.scope, resp.Header)
	}
	if err != nil {
		r.updateFailed(j, reg, newest, err)
		return
	}
	r.mu.Lock()
	reg.lastUpdateCheck = time.Now()
	if newest != nil && newest.storeID != 0 {
		r.saveMetaLocked(reg)
	}
	r.mu.Unlock()
	main := resourceOf(j.scriptURL, resp)
	if newest != nil && newest.typ == j.typ {
		if same, err := r.sameScripts(ctx, reg, newest, &main, j); err == nil && same {
			j.resolve(reg)
			return
		}
	}
	r.mu.Lock()
	r.nextVer++
	v := &swVersion{reg: reg, id: r.nextVer, scriptURL: j.scriptURL, typ: j.typ, state: "parsed",
		resources: []swstore.Resource{main}, resLoaded: true}
	r.mu.Unlock()
	// run the worker: the initial evaluation (importScripts and the
	// module graph fetch from the network now and are recorded)
	w, err := r.startWorker(v, true)
	if err == nil {
		err = w.waitReady(swStartTimeout)
	}
	if err != nil {
		if w != nil {
			w.stop("evaluation failed")
		}
		msg := "ServiceWorker script evaluation failed"
		if ee := (*swEvalError)(nil); errors.As(err, &ee) && ee.msg != "" {
			msg = ee.msg
		}
		r.updateFailed(j, reg, newest, swErr("TypeError", "%s", msg))
		return
	}
	r.install(j, reg, v)
}

// updateFailed rejects the job; a registration without any worker goes.
func (r *SWRegistry) updateFailed(j *swJob, reg *swRegistration, newest *swVersion, err error) {
	r.mu.Lock()
	if reg.newest() == nil && !reg.removed {
		delete(r.regs, regID(reg.key, reg.scopeStr))
		reg.removed = true
	}
	r.mu.Unlock()
	if j.soft {
		r.console(reg.key, "warn", "Service worker update failed for scope "+reg.scopeStr+": "+err.Error())
	}
	j.fail(err)
}

// checkMaxScope applies the scope restriction: the scope path must be
// under the script's directory, or under Service-Worker-Allowed.
func checkMaxScope(script, scope *url.URL, h http.Header) error {
	max, err := netload.Resolve(script, ".")
	if err != nil {
		return swErr("SecurityError", "Invalid script URL.")
	}
	if v := h.Get("Service-Worker-Allowed"); v != "" {
		m, err := netload.Resolve(script, strings.TrimSpace(v))
		if err != nil {
			return swErr("SecurityError", "The Service-Worker-Allowed header value ('%s') is invalid.", v)
		}
		if !origin.SameOriginURL(origin.FromURL(script), m) {
			return swErr("SecurityError", "The Service-Worker-Allowed header value ('%s') is not same-origin.", v)
		}
		max = m
	}
	if !strings.HasPrefix(scope.EscapedPath(), max.EscapedPath()) {
		return swErr("SecurityError", "The path of the provided scope ('%s') is not under the max scope allowed ('%s'). Adjust the scope, move the Service Worker script, or use the Service-Worker-Allowed HTTP header to allow the scope.", scope.EscapedPath(), max.EscapedPath())
	}
	return nil
}

// sameScripts reports whether a fetched main script equals newest's,
// and for classic scripts whether every imported script is unchanged
// (refetched with the update's cache mode).
func (r *SWRegistry) sameScripts(ctx context.Context, reg *swRegistration, newest *swVersion, main *swstore.Resource, j *swJob) (bool, error) {
	res, err := r.versionResources(newest)
	if err != nil || len(res) == 0 {
		return false, err
	}
	if string(res[0].Body) != string(main.Body) {
		return false, nil
	}
	mainHdr := resourceHeader(&res[0])
	fetchOpts := swScriptFetchOpts{
		csp:  cspListFromResponse(mainHdr, newest.scriptURL),
		coep: coi.ParseEmbedderPolicy(mainHdr),
	}
	for _, x := range res[1:] {
		u, err := netload.ParseURL(x.URL)
		if err != nil {
			return false, err
		}
		resp, err := r.scriptFetch(ctx, reg, u, false, newest.typ == "module", j.clientURL, j.forceBypass, fetchOpts)
		if err != nil {
			return false, err
		}
		if string(resp.Body) != string(x.Body) {
			return false, nil
		}
	}
	return true, nil
}

// versionResources returns v's script resources with bodies, loading
// them from the store for a stored version.
func (r *SWRegistry) versionResources(v *swVersion) ([]swstore.Resource, error) {
	r.mu.Lock()
	if v.resLoaded {
		res := v.resources
		r.mu.Unlock()
		return res, nil
	}
	id, st := v.storeID, v.reg.store
	r.mu.Unlock()
	if st == nil || id == 0 {
		return nil, swErr("InvalidStateError", "The service worker's scripts are missing.")
	}
	res, err := st.LoadResources(id)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if !v.resLoaded {
		v.resources, v.resLoaded = res, true
	}
	res = v.resources
	r.mu.Unlock()
	return res, nil
}

// install implements Install.
func (r *SWRegistry) install(j *swJob, reg *swRegistration, v *swVersion) {
	r.mu.Lock()
	if old := reg.installing; old != nil && old != v {
		r.makeRedundantLocked(old)
	}
	reg.installing = v
	r.setStateLocked(v, "installing")
	r.mu.Unlock()
	j.resolve(reg) // the promise resolves before the install event
	r.broadcastLocked(reg, func(o *swObjects) { o.fireUpdateFound(reg) })
	ok, _ := r.dispatchLifecycle(v, "install")
	r.mu.Lock()
	if reg.installing != v || v.state == "redundant" {
		r.mu.Unlock()
		return
	}
	if !ok {
		reg.installing = nil
		r.makeRedundantLocked(v)
		if reg.newest() == nil && !reg.removed {
			delete(r.regs, regID(reg.key, reg.scopeStr))
			reg.removed = true
		}
		r.notifyRegLocked(reg)
		r.mu.Unlock()
		return
	}
	if old := reg.waiting; old != nil {
		r.makeRedundantLocked(old)
	}
	reg.waiting, reg.installing = v, nil
	v.installedAt = time.Now()
	r.setStateLocked(v, "installed")
	err := r.saveLocked(reg)
	r.mu.Unlock()
	if err != nil {
		r.console(reg.key, "warn", "The service worker of scope "+reg.scopeStr+" could not be stored: "+err.Error())
	}
	r.mu.Lock()
	r.tryActivateLocked(reg)
	r.mu.Unlock()
}

// tryActivateLocked implements Try Activate (r.mu held).
func (r *SWRegistry) tryActivateLocked(reg *swRegistration) {
	w := reg.waiting
	if w == nil || reg.installing != nil && false {
		return
	}
	a := reg.active
	if a != nil && !w.skipWaiting {
		if r.usesLocked(reg) || (a.worker != nil && a.worker.busyLocked()) {
			return
		}
	}
	go r.activate(reg)
}

// activate implements Activate.
func (r *SWRegistry) activate(reg *swRegistration) {
	r.mu.Lock()
	v := reg.waiting
	if v == nil || reg.removed {
		r.mu.Unlock()
		return
	}
	if old := reg.active; old != nil {
		r.makeRedundantLocked(old)
	}
	reg.active, reg.waiting = v, nil
	r.setStateLocked(v, "activating")
	// clients controlled by this registration (the old active worker)
	// get the new one
	var moved []*SWClient
	for _, c := range r.clients {
		if cv := c.ctl.Load(); cv != nil && cv.reg == reg && cv != v {
			c.ctl.Store(v)
			moved = append(moved, c)
		}
	}
	err := r.saveLocked(reg)
	r.mu.Unlock()
	if err != nil {
		r.console(reg.key, "warn", "The service worker of scope "+reg.scopeStr+" could not be stored: "+err.Error())
	}
	for _, c := range moved {
		c.post(func(w *Window) { w.swControllerChanged(c) })
	}
	r.dispatchLifecycle(v, "activate")
	r.mu.Lock()
	if reg.active == v && v.state == "activating" {
		r.setStateLocked(v, "activated")
	}
	r.mu.Unlock()
	r.broadcastLocked(reg, func(o *swObjects) { o.checkReady() })
}

// makeRedundantLocked sets v redundant and stops its worker (r.mu held).
func (r *SWRegistry) makeRedundantLocked(v *swVersion) {
	if v.state == "redundant" {
		return
	}
	r.setStateLocked(v, "redundant")
	reg := v.reg
	switch v {
	case reg.installing:
		reg.installing = nil
	case reg.waiting:
		reg.waiting = nil
	case reg.active:
		reg.active = nil
	}
	if w := v.worker; w != nil {
		go w.stop("redundant")
	}
	for _, c := range r.clients {
		if c.ctl.Load() == v {
			c.ctl.Store(nil)
		}
	}
	r.notifyRegLocked(reg)
}

// setStateLocked updates v's state in every realm of v's storage key (r.mu held).
func (r *SWRegistry) setStateLocked(v *swVersion, state string) {
	v.state = state
	r.notifyRegLocked(v.reg)
	key := v.reg.key
	for o := range r.realms {
		if o.key == key {
			o.post(func() { o.updateWorkerState(v, state) })
		}
	}
}

// notifyRegLocked queues Update Registration State in every realm of reg's storage key (r.mu held).
func (r *SWRegistry) notifyRegLocked(reg *swRegistration) {
	reg.gen++
	snap := swRegSnapshot{installing: reg.installing, waiting: reg.waiting, active: reg.active, gen: reg.gen}
	key := reg.key
	for o := range r.realms {
		if o.key == key {
			o.post(func() { o.updateRegistration(reg, snap) })
		}
	}
}

// broadcastLocked runs fn in every realm of reg's storage key (takes r.mu).
func (r *SWRegistry) broadcastLocked(reg *swRegistration, fn func(o *swObjects)) {
	key := reg.key
	r.mu.Lock()
	list := make([]*swObjects, 0, len(r.realms))
	for o := range r.realms {
		if o.key == key {
			list = append(list, o)
		}
	}
	r.mu.Unlock()
	for _, o := range list {
		o.post(func() { fn(o) })
	}
}

// runUnregister implements Unregister.
func (r *SWRegistry) runUnregister(j *swJob) {
	r.mu.Lock()
	reg := r.getLocked(j.key, j.scope)
	if reg == nil || reg.uninstalling {
		r.mu.Unlock()
		j.resolveBool(false)
		return
	}
	reg.uninstalling = true
	used := r.usesLocked(reg)
	if !used {
		r.tryClearLocked(reg)
	} else {
		delete(r.regs, regID(reg.key, reg.scopeStr)) // no longer matched; cleared when unused
		reg.removed = true
		if reg.store != nil {
			reg.store.Delete(reg.scopeStr)
		}
	}
	r.mu.Unlock()
	j.resolveBool(true)
}

// tryClearLocked implements Try Clear Registration (r.mu held).
func (r *SWRegistry) tryClearLocked(reg *swRegistration) {
	if r.usesLocked(reg) {
		return
	}
	for _, v := range reg.versions() {
		if v.worker != nil && v.worker.busyLocked() {
			return
		}
	}
	r.clearRegistrationLocked(reg, true)
}

// clearRegistrationLocked implements Clear Registration (r.mu held):
// every version becomes redundant, the registration leaves the map and
// the store.
func (r *SWRegistry) clearRegistrationLocked(reg *swRegistration, del bool) {
	for _, v := range reg.versions() {
		r.makeRedundantLocked(v)
	}
	if r.regs[regID(reg.key, reg.scopeStr)] == reg {
		delete(r.regs, regID(reg.key, reg.scopeStr))
	}
	reg.removed = true
	if del && reg.store != nil {
		reg.store.Delete(reg.scopeStr)
	}
	r.notifyRegLocked(reg)
}

// saveLocked persists reg (r.mu held; the store write happens under the
// lock: it is a local kv transaction).
func (r *SWRegistry) saveLocked(reg *swRegistration) error {
	if reg.store == nil || reg.removed {
		return nil
	}
	sr := &swstore.Registration{Scope: reg.scopeStr, UpdateViaCache: reg.updateViaCache, LastUpdateCheck: reg.lastUpdateCheck,
		NavPreload: reg.navPreload, NavPreloadHeader: reg.navPreloadHeader}
	conv := func(v *swVersion) *swstore.Version {
		if v == nil {
			return nil
		}
		sv := &swstore.Version{ID: v.storeID, ScriptURL: v.scriptURL.String(), Type: v.typ, HasFetchHandler: v.hasFetch, InstalledAt: v.installedAt}
		if v.storeID == 0 {
			sv.Resources = v.resources
		}
		return sv
	}
	sr.Active, sr.Waiting = conv(reg.active), conv(reg.waiting)
	if sr.Active == nil && sr.Waiting == nil {
		return nil
	}
	if err := reg.store.Put(sr); err != nil {
		return err
	}
	if reg.active != nil && sr.Active != nil {
		reg.active.storeID = sr.Active.ID
	}
	if reg.waiting != nil && sr.Waiting != nil {
		reg.waiting.storeID = sr.Waiting.ID
	}
	return nil
}

// saveMetaLocked persists reg's metadata only (r.mu held).
func (r *SWRegistry) saveMetaLocked(reg *swRegistration) {
	if reg.store == nil || reg.removed {
		return
	}
	uvc, last, np, nph := reg.updateViaCache, reg.lastUpdateCheck, reg.navPreload, reg.navPreloadHeader
	reg.store.SetMeta(reg.scopeStr, func(sr *swstore.Registration) {
		sr.UpdateViaCache, sr.LastUpdateCheck, sr.NavPreload, sr.NavPreloadHeader = uvc, last, np, nph
	})
}

// softUpdate implements Soft Update (no promise), delayed like
// Chromium's update after navigation.
func (r *SWRegistry) softUpdate(reg *swRegistration, delay time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg.softTimer != nil || reg.removed || reg.uninstalling || r.closed {
		return
	}
	reg.softTimer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		reg.softTimer = nil
		n := reg.newest()
		ok := !reg.removed && !reg.uninstalling && n != nil
		r.mu.Unlock()
		if ok {
			r.schedule(&swJob{kind: jobUpdate, key: reg.key, scope: reg.scopeStr, soft: true})
		}
	})
}

func (r *SWRegistry) console(key SWKey, level, msg string) {
	if r.cfg.Console != nil {
		r.cfg.Console(key, level, msg)
	}
}

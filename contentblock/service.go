package contentblock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"

	"browser/netload"
)

// Options configures a Service.
type Options struct {
	// Dir is where lists, their metadata and the compiled engine are
	// kept (the profile's "contentblock" directory). "" keeps everything
	// in memory.
	Dir string
	// ReadOnlyDir is read when Dir is "" (private windows: the regular
	// profile's copies), never written.
	ReadOnlyDir string
	// Fetch downloads lists; nil disables downloads (tests, headless).
	Fetch FetchFunc
	// Policy is the initial policy (default: enabled, default lists).
	Policy *Policy
	// Now is the clock (tests); default time.Now.
	Now func() time.Time
	// Rules are extra filter rules applied with the lists (the user's
	// own filters; tests). Bounded like a list.
	Rules string
	// threatsFrom is the regular profile's blocker a private one shares
	// its compiled threat index with (NewPrivate).
	threatsFrom *Service
}

// Policy is what the user chose.
type Policy struct {
	Enabled bool     // global switch
	Lists   []string // enabled list IDs (empty: DefaultLists)
	// EnabledFor, if set, returns whether blocking is on for a page
	// (per-site overrides); otherwise Enabled applies everywhere.
	EnabledFor func(top *url.URL) bool
	// SomeSite: blocking is off globally but a site override turns it on
	// (lists are still kept up to date then).
	SomeSite bool
}

// listMeta is the stored state of one list.
type listMeta struct {
	Updated    time.Time `json:"updated,omitzero"`
	Attempt    time.Time `json:"attempt,omitzero"`
	Failures   int       `json:"failures,omitempty"`
	Error      string    `json:"error,omitempty"`
	Expires    int       `json:"expiresHours,omitempty"`
	SHA        string    `json:"sha256,omitempty"`
	Size       int       `json:"size,omitempty"`
	Title      string    `json:"title,omitempty"`
	Network    int       `json:"network,omitempty"`
	Cosmetic   int       `json:"cosmetic,omitempty"`
	Scriptlets int       `json:"scriptlets,omitempty"`
	Ignored    int       `json:"ignored,omitempty"`
}

const (
	metaFile   = "lists.json"
	engineFile = "engine.bin"
	listsDir   = "lists"
	maxMeta    = 1 << 20
	maxBypass  = 1000
	pageCacheN = 64
)

// Service is the content blocker of a profile: it implements
// netload.Blocker and hands out per-page state. Goroutine-safe.
type Service struct {
	opts Options
	now  func() time.Time
	bg   sync.WaitGroup // background rebuilds (goRebuild, Close)
	pass sync.Mutex     // held by an update pass (run); Close waits for it

	eng atomic.Pointer[Engine]
	pol atomic.Pointer[Policy]
	gen atomic.Uint64 // bumped on policy and engine changes (page cache)
	// polGen is bumped on policy changes only: live pages (NewPage) made
	// under an older policy no longer stand for requests without a Page
	polGen atomic.Uint64
	// pauseUntil: blocking paused everywhere until this time (Unix ns),
	// pauseForever until Resume, 0 not paused (pause.go)
	pauseUntil atomic.Int64

	lisMu  sync.Mutex
	lis    map[uint64]func() bool // OnEngineChange
	lisSeq uint64

	mu       sync.Mutex
	meta     map[string]*listMeta
	mem      map[string][]byte // lists kept in memory (no Dir)
	builtFP  string            // fingerprint of the current engine
	building bool
	again    bool
	loading  map[string]bool // downloads in progress
	bypass   map[string]bool // hosts the user let through a $document block
	started  bool
	wake     chan struct{}
	builtCh  chan struct{} // closed and replaced after every build (tests)

	total atomic.Int64

	// user is the user's own filters ("My filters", userrules.go)
	user string
	// styles are the user's site styles (userstyles.go)
	styles userStyleState

	threat threatState // phishing and malware lists (threat_service.go)

	pageSeq  atomic.Uint64
	cacheMu  sync.Mutex
	cacheGen uint64
	cache    map[string]*Page
	live     map[string]*Page // NewPage pages by top-level URL (livePage)
	byID     map[uint64]*Page // NewPage pages by ID (PageByID), the latest maxIDPages
}

// New returns a Service. It loads the cached engine (or the built-in
// starter list) synchronously; parsing lists, if needed, happens in the
// background.
func New(opts Options) *Service {
	s := &Service{opts: opts, now: opts.Now, meta: map[string]*listMeta{}, mem: map[string][]byte{},
		loading: map[string]bool{}, bypass: map[string]bool{}, wake: make(chan struct{}, 1),
		builtCh: make(chan struct{})}
	if s.now == nil {
		s.now = time.Now
	}
	p := Policy{Enabled: true}
	if opts.Policy != nil {
		p = *opts.Policy
	}
	p.Lists = effectiveLists(p.Lists)
	s.pol.Store(&p)
	s.loadMeta()
	s.loadUserRules()
	s.loadUserStyles()
	if !s.loadCache() {
		s.eng.Store(starterEngine())
		switch {
		case s.haveListData():
			s.goRebuild()
		case opts.Rules != "" || s.user != "":
			s.buildOnce() // small: the starter list and the own rules
		}
	}
	if opts.threatsFrom != nil {
		s.shareThreats(opts.threatsFrom) // before startThreats: no second build
	}
	s.startThreats()
	return s
}

var (
	starterOnce sync.Once
	starterEng  *Engine
)

func starterEngine() *Engine {
	starterOnce.Do(func() {
		b := NewBuilder()
		b.AddList(BuiltinID, []byte(starterList))
		starterEng = b.Build()
	})
	return starterEng
}

// Engine returns the current engine.
func (s *Service) Engine() *Engine { return s.eng.Load() }

// Policy returns the current policy.
func (s *Service) Policy() Policy { return *s.pol.Load() }

// SetPolicy changes the policy. A change of lists rebuilds the engine
// (in the background) and downloads newly enabled lists.
func (s *Service) SetPolicy(p Policy) {
	p.Lists = effectiveLists(p.Lists)
	old := s.pol.Swap(&p)
	s.polGen.Add(1)
	s.gen.Add(1)
	if strings.Join(old.Lists, ",") != strings.Join(p.Lists, ",") {
		s.goRebuild()
	}
	s.poke()
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// enabledFor reports whether blocking applies to a page.
func (s *Service) enabledFor(top *url.URL) bool {
	if s.paused() {
		return false
	}
	p := s.pol.Load()
	if p.EnabledFor != nil && top != nil {
		return p.EnabledFor(top)
	}
	return p.Enabled
}

// ---------------------------------------------------------------------------
// Request checks (netload.Blocker)

// typeFor maps a netload request to a filter request type.
func typeFor(d netload.Destination, kind netload.BlockKind) ReqType {
	switch kind {
	case netload.BlockWebSocket:
		return TypeWebSocket
	case netload.BlockPreconnect:
		return networkTypes // any rule for the host stops the connection
	}
	switch d {
	case netload.DestDocument:
		return TypeDocument
	case netload.DestIframe:
		return TypeSubdocument
	case netload.DestStyle:
		return TypeStylesheet
	case netload.DestScript:
		return TypeScript
	case netload.DestImage:
		return TypeImage
	case netload.DestFont:
		return TypeFont
	case netload.DestMedia:
		return TypeMedia
	case netload.DestObject:
		return TypeObject
	}
	return TypeXHR
}

// Block implements netload.Blocker: it reports whether a request (or a
// redirect hop, a WebSocket, a preconnect) must not be made.
func (s *Service) Block(ctx context.Context, req *netload.Request, target *url.URL, kind netload.BlockKind) bool {
	return s.decide(ctx, req, target, kind, false).Block
}

// Decide implements netload.Decider: Block for a fetch hop, plus the
// local stand-in of a $redirect rule and the URL without the parameters
// $removeparam rules strip.
func (s *Service) Decide(ctx context.Context, req *netload.Request, target *url.URL) netload.BlockResult {
	return s.decide(ctx, req, target, netload.BlockFetch, true)
}

func (s *Service) decide(ctx context.Context, req *netload.Request, target *url.URL, kind netload.BlockKind, full bool) netload.BlockResult {
	e := s.eng.Load()
	if e == nil || target == nil || req == nil {
		return netload.BlockResult{}
	}
	switch strings.ToLower(target.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return netload.BlockResult{}
	}
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if host == "" {
		return netload.BlockResult{}
	}
	rewritten := netload.IsBlockRewritten(ctx)
	typ := typeFor(req.Dest, kind)
	raw := target.String()
	if typ == TypeDocument {
		if s.threatBlock(nil, req, target, host, typ, kind) {
			return netload.BlockResult{Block: true} // a phishing or malware site (threat_service.go)
		}
		// a top-level navigation: blocked only by $document rules, and
		// judged as the page it would become
		if !s.enabledFor(target) || s.bypassed(host) {
			return netload.BlockResult{}
		}
		// a $document exception allows the page, except against an
		// $important rule (Check: DocAllowed still blocks those)
		r := &Request{URL: raw, Type: TypeDocument, SourceHost: host, DocAllowed: e.CheckPage(raw, "", false).Document}
		if e.Check(r).Blocked {
			return netload.BlockResult{Block: true}
		}
		if full && !rewritten { // DocAllowed: only $important removeparam rules apply (RemoveParams)
			if nu, _, ok := e.RemoveParams(r); ok {
				if u, err := url.Parse(nu); err == nil {
					return netload.BlockResult{Rewrite: u}
				}
			}
		}
		return netload.BlockResult{}
	}
	pg := PageFrom(ctx)
	if pg == nil {
		top := req.TopLevel
		if top == nil {
			top = req.Initiator
		}
		if pg = s.livePage(top); pg == nil {
			pg = s.cachedPage(top)
		}
	}
	logIt := kind != netload.BlockPreconnect && pg.id != 0
	if s.threatBlock(pg, req, target, host, typ, kind) {
		return netload.BlockResult{Block: true} // whatever the blocking switches say
	}
	if typ == TypeScript && kind == netload.BlockFetch && pg.scriptRefused(target, raw, logIt) {
		return netload.BlockResult{Block: true} // scriptlimit.go: the JavaScript tier
	}
	if !pg.enabled || s.paused() {
		if logIt && !rewritten {
			pg.record(LogEntry{URL: raw, Type: typ, Action: ActionNotFiltered})
		}
		return netload.BlockResult{}
	}
	src, srcSite := pg.host, pg.site
	if in := req.Initiator; in != nil && req.Dest != netload.DestDocument {
		if h := strings.ToLower(strings.TrimSuffix(in.Hostname(), ".")); h != "" && h != src {
			src, srcSite = h, pg.siteOf(h)
		}
	}
	third := srcSite == "" || !(host == srcSite || strings.HasSuffix(host, "."+srcSite))
	r := &Request{URL: raw, Type: typ, SourceHost: src, ThirdParty: third, DocAllowed: pg.flags.Document}
	d := e.Check(r)
	if !d.Blocked {
		if full && !rewritten {
			if nu, pd, ok := e.RemoveParams(r); ok {
				if u, err := url.Parse(nu); err == nil {
					if logIt {
						pg.record(LogEntry{URL: raw, Type: typ, Action: ActionParamsRemoved, NewURL: nu,
							Rule: e.RuleText(pd), List: e.RuleList(pd), Frame: src})
					}
					return netload.BlockResult{Rewrite: u}
				}
			}
		}
		if logIt && !rewritten {
			en := LogEntry{URL: raw, Type: typ, Action: ActionAllowed, Frame: src}
			if d.Exception {
				en.Action, en.Rule, en.List = ActionException, e.RuleText(d), e.RuleList(d)
			}
			pg.record(en)
		}
		return netload.BlockResult{}
	}
	var local *netload.LocalResponse
	if full && d.Redirect != "" {
		if res, ok := lookupResource(d.Redirect); ok && res.Types&typ != 0 {
			local = &netload.LocalResponse{ContentType: res.ContentType, Body: res.Body()}
		}
	}
	// the CORS preflight of a request answered by a stand-in gets one too
	// (netload grants it): the request itself is counted and logged next
	preflight := local != nil && req.Method == "OPTIONS" && req.Header.Get("Access-Control-Request-Method") != ""
	if kind != netload.BlockPreconnect && !preflight {
		pg.blocked.Add(1)
		s.total.Add(1)
		if logIt {
			en := LogEntry{URL: raw, Type: typ, Action: ActionBlocked, Rule: e.RuleText(d), List: e.RuleList(d), Frame: src}
			if local != nil {
				en.Action, en.Redirect = ActionRedirected, d.Redirect
			}
			pg.record(en)
		}
		pg.notifyBlocked()
	}
	return netload.BlockResult{Block: true, Local: local}
}

// DocumentFilter returns the $document rule that blocks a navigation to
// u ("" if none), for the block page.
func (s *Service) DocumentFilter(u *url.URL) string {
	e := s.eng.Load()
	if e == nil || u == nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return e.Check(&Request{URL: u.String(), Type: TypeDocument, SourceHost: host}).Filter
}

// DocumentList returns the name of the list whose $document rule blocks
// a navigation to u ("" if none), for the block page: list text itself
// is never shown there.
func (s *Service) DocumentList(u *url.URL) string {
	e := s.eng.Load()
	if e == nil || u == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	d := e.Check(&Request{URL: u.String(), Type: TypeDocument, SourceHost: host})
	if !d.Blocked {
		return ""
	}
	return ListName(e.RuleList(d))
}

// setEngine installs a new compiled engine and tells the listeners
// (OnEngineChange).
func (s *Service) setEngine(e *Engine) {
	s.eng.Store(e)
	s.gen.Add(1)
	s.lisMu.Lock()
	fns := make([]func() bool, 0, len(s.lis))
	ids := make([]uint64, 0, len(s.lis))
	for id, fn := range s.lis {
		fns, ids = append(fns, fn), append(ids, id)
	}
	s.lisMu.Unlock()
	for i, fn := range fns {
		if !fn() {
			s.lisMu.Lock()
			delete(s.lis, ids[i])
			s.lisMu.Unlock()
		}
	}
}

// maxListeners bounds OnEngineChange registrations (one per open tab).
const maxListeners = 4096

// OnEngineChange calls fn (on a background goroutine) after the blocker
// installs a new engine: the lists or the user's filters changed and
// open documents should apply the new cosmetic filters. fn returns false
// to stop being called (its page closed). cancel removes the listener at
// once (idempotent): a page calls it when it closes, since the next
// engine change may never come and the service would keep fn, and what
// it references, until then. Goroutine-safe.
func (s *Service) OnEngineChange(fn func() bool) (cancel func()) {
	s.lisMu.Lock()
	defer s.lisMu.Unlock()
	if s.lis == nil {
		s.lis = map[uint64]func() bool{}
	}
	if len(s.lis) >= maxListeners {
		return func() {}
	}
	s.lisSeq++
	id := s.lisSeq
	s.lis[id] = fn
	return func() {
		s.lisMu.Lock()
		delete(s.lis, id)
		s.lisMu.Unlock()
	}
}

// Listeners returns the number of OnEngineChange listeners (diagnostics
// and tests: about one per open tab).
func (s *Service) Listeners() int {
	s.lisMu.Lock()
	defer s.lisMu.Unlock()
	return len(s.lis)
}

// ownListID is the list of Options.Rules.
const ownListID = "own"

// ListName returns the display name of a list ID (RuleList).
func ListName(id string) string {
	switch id {
	case "":
		return ""
	case BuiltinID:
		return "Built-in starter list"
	case UserListID:
		return "My filters"
	case ownListID:
		return "Browser configuration"
	}
	if l, ok := LookupList(id); ok {
		return l.Name
	}
	return id
}

// AllowDocument lets navigations to host through $document rules for
// the rest of the session (the block page's "Proceed").
func (s *Service) AllowDocument(host string) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return
	}
	s.mu.Lock()
	if len(s.bypass) >= maxBypass {
		s.bypass = map[string]bool{}
	}
	s.bypass[host] = true
	s.mu.Unlock()
}

func (s *Service) bypassed(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bypass[host]
}

// BlockedTotal is the number of requests blocked since start.
func (s *Service) BlockedTotal() int64 { return s.total.Load() }

// ---------------------------------------------------------------------------
// Pages

// Page is the content-blocking state of one top-level document (and its
// frames): whether blocking applies, its page exceptions and the number
// of requests blocked. Goroutine-safe.
type Page struct {
	svc     *Service
	id      uint64 // NewPage pages: > 0 (PageByID, request log)
	polGen  uint64 // Service.polGen when made
	key     string // topKey (Service.live), "" if none
	enabled bool
	host    string // top-level host
	site    string // its registrable domain
	flags   PageFlags
	blocked atomic.Int64
	onBlock atomic.Pointer[func()]      // nil once closed (Close)
	scripts atomic.Pointer[scriptLimit] // LimitScripts (scriptlimit.go)

	mu    sync.Mutex
	sites map[string]string // registrable domains of frame hosts

	logMu   sync.Mutex
	log     []LogEntry // ring of the latest maxLogEntries requests
	logNext int        // next slot once the ring is full
	logged  int64      // requests recorded in all
}

// NewPage returns the state of a new top-level document at top.
// onBlock, if set, is called (on a network goroutine) after each
// blocked request.
func (s *Service) NewPage(top *url.URL, onBlock func()) *Page {
	pg := s.newPage(top)
	if onBlock != nil {
		pg.onBlock.Store(&onBlock)
	}
	pg.id = s.pageSeq.Add(1)
	s.cacheMu.Lock()
	if s.byID == nil {
		s.byID = map[uint64]*Page{}
	}
	s.byID[pg.id] = pg
	delete(s.byID, pg.id-maxIDPages)
	s.cacheMu.Unlock()
	if k := topKey(top); k != "" {
		// requests without the Page in their context (script fetches)
		// are counted for the latest document at their top-level URL
		pg.key = k
		s.cacheMu.Lock()
		if s.live == nil || len(s.live) >= maxLivePages {
			s.live = map[string]*Page{}
		}
		s.live[k] = pg
		s.cacheMu.Unlock()
	}
	return pg
}

// Close tells the blocker the page's document is gone: requests without
// a Page in their context are no longer attributed to it, and its
// callbacks (onBlock, the script limit's onBlock) are dropped: they
// belong to the document, and the service still holds the Page.
// PageByID keeps finding it, for the request log of a tab that was just
// closed or navigated, until maxIDPages newer pages were made: a closed
// Page is its counters and its log, and references nothing of its
// document. A script limit keeps refusing (its allow function, which
// must not reference the document). Goroutine-safe; idempotent.
func (p *Page) Close() {
	if p == nil || p.svc == nil || p.id == 0 {
		return
	}
	p.onBlock.Store(nil)
	if lim := p.scripts.Load(); lim != nil && lim.onBlock != nil {
		p.scripts.CompareAndSwap(lim, &scriptLimit{allow: lim.allow})
	}
	s := p.svc
	s.cacheMu.Lock()
	if p.key != "" && s.live[p.key] == p {
		delete(s.live, p.key)
	}
	s.cacheMu.Unlock()
}

// notifyBlocked calls the page's onBlock, if it still has one.
func (p *Page) notifyBlocked() {
	if fn := p.onBlock.Load(); fn != nil {
		(*fn)()
	}
}

const maxLivePages = 256

// maxIDPages is how many of the latest pages PageByID finds.
const maxIDPages = 64

// PageByID returns a recent page by its ID (Page.ID), nil if unknown or
// too old: the request log page (about:blocked) shows a tab's log.
func (s *Service) PageByID(id uint64) *Page {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	return s.byID[id]
}

// topKey is the key of a top-level URL in the live and cached page
// maps: without its fragment, "" if too long.
func topKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	k := u.String()
	if i := strings.IndexByte(k, '#'); i >= 0 {
		k = k[:i]
	}
	if len(k) > 512 {
		return ""
	}
	return k
}

func (s *Service) livePage(top *url.URL) *Page {
	k := topKey(top)
	if k == "" {
		return nil
	}
	s.cacheMu.Lock()
	pg := s.live[k]
	s.cacheMu.Unlock()
	if pg != nil && pg.polGen != s.polGen.Load() {
		return nil // made under an older policy (blocking switched off, ...)
	}
	return pg
}

func (s *Service) newPage(top *url.URL) *Page {
	gen := s.polGen.Load()
	pg := &Page{svc: s, enabled: s.enabledFor(top), polGen: gen}
	if top != nil {
		pg.host = strings.ToLower(strings.TrimSuffix(top.Hostname(), "."))
		pg.site = siteOf(pg.host)
		if pg.enabled {
			switch strings.ToLower(top.Scheme) {
			case "http", "https":
				pg.flags = s.eng.Load().CheckPage(top.String(), "", false)
			}
		}
	}
	return pg
}

// cachedPage returns a (non-counting) page for requests that carry no
// Page in their context.
func (s *Service) cachedPage(top *url.URL) *Page {
	key := ""
	if top != nil {
		key = top.String()
	}
	if len(key) > 512 {
		return s.newPage(top)
	}
	gen := s.gen.Load()
	s.cacheMu.Lock()
	if s.cacheGen != gen || len(s.cache) >= pageCacheN {
		s.cache, s.cacheGen = map[string]*Page{}, gen
	}
	pg := s.cache[key]
	s.cacheMu.Unlock()
	if pg != nil {
		return pg
	}
	pg = s.newPage(top)
	s.cacheMu.Lock()
	if s.cacheGen == gen && s.cache != nil {
		s.cache[key] = pg
	}
	s.cacheMu.Unlock()
	return pg
}

// Enabled reports whether blocking applies to the page.
func (p *Page) Enabled() bool { return p != nil && p.enabled }

// Blocked returns the number of requests blocked for the page.
func (p *Page) Blocked() int64 {
	if p == nil {
		return 0
	}
	return p.blocked.Load()
}

// Flags returns the page exceptions of the top-level document.
func (p *Page) Flags() PageFlags { return p.flags }

func (p *Page) siteOf(h string) string {
	if h == p.host {
		return p.site
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.sites[h]; ok {
		return s
	}
	s := siteOf(h)
	if p.sites == nil || len(p.sites) >= 64 {
		p.sites = map[string]string{}
	}
	p.sites[h] = s
	return s
}

// Cosmetic returns the cosmetic filter state of a document of the page
// (the top-level document or a frame), nil when nothing is hidden.
// parent is the embedding document's URL (nil for the top level).
func (p *Page) Cosmetic(doc, parent *url.URL) *Cosmetic {
	c, _ := p.CosmeticFor(doc, parent, PageFlags{})
	return c
}

// CosmeticFor is Cosmetic for a document whose embedding frames carry
// page flags of their own (inherited: the parent document's flags, as
// this returns them): a frame keeps the $elemhide / $generichide /
// $specifichide of the page and of every frame around it. It also
// returns the document's flags, for its own frames.
func (p *Page) CosmeticFor(doc, parent *url.URL, inherited PageFlags) (*Cosmetic, PageFlags) {
	if p == nil || !p.enabled || p.flags.Document || doc == nil || p.svc.paused() {
		return nil, PageFlags{}
	}
	switch strings.ToLower(doc.Scheme) {
	case "http", "https":
	default:
		return nil, PageFlags{}
	}
	e := p.svc.eng.Load()
	host := strings.ToLower(strings.TrimSuffix(doc.Hostname(), "."))
	flags := p.flags
	if parent != nil {
		ph := strings.ToLower(strings.TrimSuffix(parent.Hostname(), "."))
		ps := p.siteOf(ph)
		third := ps == "" || !(host == ps || strings.HasSuffix(host, "."+ps))
		own := e.CheckPage(doc.String(), ph, third)
		flags = PageFlags{Document: own.Document || inherited.Document,
			ElemHide:     own.ElemHide || inherited.ElemHide || p.flags.ElemHide,
			GenericHide:  own.GenericHide || inherited.GenericHide || p.flags.GenericHide,
			SpecificHide: own.SpecificHide || inherited.SpecificHide || p.flags.SpecificHide}
		if flags.Document {
			return nil, flags
		}
	}
	return e.Cosmetic(host, flags), flags
}

// Scriptlets returns the scriptlets for a document of the page (the
// top-level document or a frame), nil when blocking is off, paused or
// exempted by a $document rule. parent is the embedding document's URL
// (nil for the top level).
func (p *Page) Scriptlets(doc, parent *url.URL) []Scriptlet {
	return p.ScriptletsFor(doc, parent, PageFlags{})
}

// ScriptletsFor is Scriptlets for a document whose embedding frames
// carry page flags of their own (inherited: the parent document's
// flags, as CosmeticFor returns them). $elemhide/$generichide/
// $specifichide do not suppress scriptlets (following uBO semantics);
// $document, per-site allow-listing and Pause do.
func (p *Page) ScriptletsFor(doc, parent *url.URL, inherited PageFlags) []Scriptlet {
	if p == nil || !p.enabled || p.flags.Document || doc == nil || p.svc.paused() {
		return nil
	}
	switch strings.ToLower(doc.Scheme) {
	case "http", "https":
	default:
		return nil
	}
	e := p.svc.eng.Load()
	if e == nil {
		return nil
	}
	host := strings.ToLower(strings.TrimSuffix(doc.Hostname(), "."))
	if parent != nil {
		if inherited.Document {
			return nil
		}
		ph := strings.ToLower(strings.TrimSuffix(parent.Hostname(), "."))
		ps := p.siteOf(ph)
		third := ps == "" || !(host == ps || strings.HasSuffix(host, "."+ps))
		if e.CheckPage(doc.String(), ph, third).Document {
			return nil
		}
	}
	return e.ScriptletsFor(host)
}

type pageKey struct{}

// WithPage returns a context carrying pg: requests made with it are
// judged and counted for that page.
func WithPage(ctx context.Context, pg *Page) context.Context {
	if pg == nil {
		return ctx
	}
	return context.WithValue(ctx, pageKey{}, pg)
}

// PageFrom returns the Page of a context (nil if none).
func PageFrom(ctx context.Context) *Page {
	if ctx == nil {
		return nil
	}
	pg, _ := ctx.Value(pageKey{}).(*Page)
	return pg
}

// siteOf returns the registrable domain of a host (the host itself for
// IP addresses and hosts without one).
func siteOf(h string) string {
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "[") || net.ParseIP(h) != nil {
		return h
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return d
	}
	return h
}

// ---------------------------------------------------------------------------
// Lists: storage, compilation, updates

func (s *Service) readDir() string {
	if s.opts.Dir != "" {
		return s.opts.Dir
	}
	return s.opts.ReadOnlyDir
}

func readFileMax(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("contentblock: file too large")
	}
	return b, nil
}

func (s *Service) loadMeta() {
	dir := s.readDir()
	if dir == "" {
		return
	}
	b, err := readFileMax(filepath.Join(dir, metaFile), maxMeta)
	if err != nil {
		return
	}
	var m map[string]*listMeta
	if json.Unmarshal(b, &m) != nil {
		return
	}
	for id, lm := range m {
		if _, ok := LookupList(id); ok && lm != nil {
			if lm.SHA != "" {
				if fi, err := os.Stat(filepath.Join(dir, listsDir, id+".txt")); err != nil || !fi.Mode().IsRegular() {
					// the stored copy is gone (a partial restore, a
					// cleanup): forget it, so it is downloaded again and
					// no engine claims to be built from it
					lm.SHA, lm.Updated, lm.Attempt, lm.Failures, lm.Size = "", time.Time{}, time.Time{}, 0, 0
				}
			}
			if len(lm.Error) > 512 {
				lm.Error = lm.Error[:512]
			}
			if len(lm.Title) > 128 {
				lm.Title = lm.Title[:128]
			}
			s.meta[id] = lm
		}
	}
}

// saveMetaLocked writes lists.json (Dir only). s.mu must be held.
func (s *Service) saveMetaLocked() {
	if s.opts.Dir == "" {
		return
	}
	b, err := json.MarshalIndent(s.meta, "", " ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(filepath.Join(s.opts.Dir, metaFile), b)
}

// readList returns the stored text of a list (nil if none).
func (s *Service) readList(id string) []byte {
	s.mu.Lock()
	b := s.mem[id]
	s.mu.Unlock()
	if b != nil {
		return b
	}
	for _, dir := range []string{s.opts.Dir, s.opts.ReadOnlyDir} {
		if dir == "" {
			continue
		}
		if b, err := readFileMax(filepath.Join(dir, listsDir, id+".txt"), int64(listMaxBytes(id))); err == nil {
			return b
		}
		if s.opts.Dir != "" {
			break // a regular profile never reads another's lists
		}
	}
	return nil
}

func (s *Service) haveListData() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.pol.Load().Lists {
		if m := s.meta[id]; m != nil && m.SHA != "" {
			return true
		}
		if s.mem[id] != nil {
			return true
		}
	}
	return false
}

// fingerprintLocked identifies the inputs of an engine: format version,
// starter list and the content hashes of the enabled lists with data.
func (s *Service) fingerprintLocked(lists []string) string {
	var b strings.Builder
	b.WriteString("v")
	b.WriteString(strconv.Itoa(formatVersion))
	sum := sha256.Sum256([]byte(starterList))
	b.WriteString("|builtin:" + hex.EncodeToString(sum[:8]))
	if s.opts.Rules != "" {
		sum = sha256.Sum256([]byte(s.opts.Rules))
		b.WriteString("|own:" + hex.EncodeToString(sum[:8]))
	}
	if s.user != "" {
		sum = sha256.Sum256([]byte(s.user))
		b.WriteString("|user:" + hex.EncodeToString(sum[:8]))
	}
	for _, id := range lists {
		if IsThreatList(id) {
			continue // not in the Engine (threat_service.go)
		}
		if m := s.meta[id]; m != nil && m.SHA != "" {
			b.WriteString("|" + id + ":" + m.SHA)
		}
	}
	return b.String()
}

// loadCache installs the cached engine if it was built from the current
// lists.
func (s *Service) loadCache() bool {
	dir := s.readDir()
	if dir == "" {
		return false
	}
	s.mu.Lock()
	fp := s.fingerprintLocked(s.pol.Load().Lists)
	s.mu.Unlock()
	b, err := readFileMax(filepath.Join(dir, engineFile), maxCacheBytes)
	if err != nil {
		return false
	}
	if m, err := DecodeMeta(b); err != nil || m != fp {
		return false
	}
	e, _, err := Decode(b)
	if err != nil {
		return false
	}
	s.mu.Lock()
	s.builtFP = fp
	s.mu.Unlock()
	s.setEngine(e)
	return true
}

// rebuild compiles the enabled lists into a new engine (one build at a
// time; a request during a build runs another one after it).
// goRebuild rebuilds in the background, tracked for Close.
func (s *Service) goRebuild() {
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		s.rebuild()
	}()
}

// Close waits for the background rebuilds started so far and for an
// update pass in progress (they write the lists, their state and the
// compiled engine to Dir): call it before Dir goes away (tests, profile
// switch), after cancelling Start's context, which keeps the updater
// from starting another pass. The Service stays usable.
func (s *Service) Close() {
	s.bg.Wait()
	s.pass.Lock()
	s.pass.Unlock() // (only waits for the pass)
	s.bg.Wait()
}

func (s *Service) rebuild() {
	s.rebuildThreats()
	s.mu.Lock()
	if s.building {
		s.again = true
		s.mu.Unlock()
		return
	}
	s.building = true
	s.mu.Unlock()
	for {
		s.buildOnce()
		s.mu.Lock()
		if !s.again {
			s.building = false
			close(s.builtCh)
			s.builtCh = make(chan struct{})
			s.mu.Unlock()
			return
		}
		s.again = false
		s.mu.Unlock()
	}
}

func (s *Service) buildOnce() {
	lists := withoutThreats(s.pol.Load().Lists) // threat lists: rebuildThreats
	s.mu.Lock()
	fp := s.fingerprintLocked(lists)
	same := fp == s.builtFP
	user := s.user
	s.mu.Unlock()
	if same {
		return
	}
	b := NewBuilder()
	b.AddList(BuiltinID, []byte(starterList))
	if s.opts.Rules != "" {
		b.AddList(ownListID, []byte(s.opts.Rules))
	}
	if user != "" {
		b.AddList(UserListID, []byte(user))
	}
	for _, id := range lists {
		if text := s.readList(id); text != nil {
			ls := b.AddList(id, text)
			s.mu.Lock()
			if m := s.meta[id]; m != nil {
				m.Network, m.Cosmetic, m.Scriptlets, m.Ignored = ls.Network, ls.Cosmetic, ls.Scriptlets, ls.Ignored
				if ls.Title != "" {
					m.Title = ls.Title
				}
				if ls.ExpiresHours > 0 {
					m.Expires = ls.ExpiresHours
				}
			}
			s.mu.Unlock()
		}
	}
	e := b.Build()
	s.setEngine(e)
	s.mu.Lock()
	s.builtFP = fp
	s.saveMetaLocked()
	s.mu.Unlock()
	if s.opts.Dir != "" {
		_ = writeFileAtomic(filepath.Join(s.opts.Dir, engineFile), e.Encode(fp))
	}
}

// Start begins downloading and updating the enabled lists (on first
// enable, then as their "! Expires:" headers ask, within bounds) until
// ctx is done. Without Options.Fetch it does nothing.
func (s *Service) Start(ctx context.Context) {
	if s.opts.Fetch == nil {
		return
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.run(ctx)
}

// UpdateNow downloads every enabled list again (settings page).
func (s *Service) UpdateNow() {
	s.mu.Lock()
	for _, id := range s.pol.Load().Lists {
		if m := s.meta[id]; m != nil {
			m.Updated = time.Time{}
			m.Attempt = time.Time{}
			m.Failures = 0
		}
	}
	s.mu.Unlock()
	s.poke()
}

func (s *Service) run(ctx context.Context) {
	for {
		// (a cancelled updater starts no pass: with a wake-up pending,
		// the select below may take it instead of the cancellation, and
		// the pass then wrote to Dir after the owner had stopped the
		// service)
		s.pass.Lock()
		if ctx.Err() != nil {
			s.pass.Unlock()
			return
		}
		next := s.updateDue(ctx)
		s.pass.Unlock()
		d := next.Sub(s.now())
		if d < time.Second {
			d = time.Second
		}
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// dueAt returns when list id should be downloaded next.
func (s *Service) dueAtLocked(id string) time.Time {
	m := s.meta[id]
	if m == nil {
		return time.Time{}
	}
	var due time.Time
	if m.Updated.IsZero() || m.SHA == "" && s.mem[id] == nil {
		due = time.Time{}
	} else {
		due = m.Updated.Add(expiry(m.Expires))
	}
	if m.Failures > 0 {
		if r := m.Attempt.Add(retryDelay(m.Failures)); r.After(due) {
			due = r
		}
	}
	if g := m.Attempt.Add(minAttemptGap); g.After(due) {
		due = g
	}
	return due
}

// updateDue downloads the lists that are due and returns when to look
// again.
func (s *Service) updateDue(ctx context.Context) time.Time {
	now := s.now()
	next := now.Add(24 * time.Hour)
	p := s.pol.Load()
	off := !p.Enabled && !p.SomeSite
	if off && len(enabledThreatLists(p)) == 0 {
		return next // blocking is off: no downloads
	}
	changed := false
	for _, id := range p.Lists {
		info, ok := LookupList(id)
		if !ok || off && info.Threat == ThreatNone {
			continue // (threat lists apply while blocking is off)
		}
		s.mu.Lock()
		due := s.dueAtLocked(id)
		s.mu.Unlock()
		if due.After(now) {
			if due.Before(next) {
				next = due
			}
			continue
		}
		if s.download(ctx, info) {
			changed = true
		}
		if ctx.Err() != nil {
			return next
		}
		s.mu.Lock()
		if d := s.dueAtLocked(id); d.Before(next) {
			next = d
		}
		s.mu.Unlock()
	}
	if changed {
		s.rebuild()
	}
	return next
}

// download fetches one list; it reports whether the stored text changed.
func (s *Service) download(ctx context.Context, info ListInfo) bool {
	s.mu.Lock()
	if s.loading[info.ID] {
		s.mu.Unlock()
		return false
	}
	s.loading[info.ID] = true
	m := s.meta[info.ID]
	if m == nil {
		m = &listMeta{}
		s.meta[info.ID] = m
	}
	m.Attempt = s.now()
	s.mu.Unlock()
	body, err := s.opts.Fetch(ctx, info.URL)
	if err == nil && (len(body) > listMaxBytes(info.ID) || !looksLikeFilterList(body)) {
		err = errors.New("not a filter list")
	}
	if err == nil {
		// parse before storing: an error page served with 200, or an
		// update whose rules collapsed, keeps the stored copy
		var n int
		if info.Threat != ThreatNone {
			n = NewThreatBuilder().AddList(info.ID, info.Threat, body).Entries()
		} else {
			lb := NewBuilder()
			ls := lb.AddList(info.ID, body)
			n = ls.Network + ls.Cosmetic + ls.Scriptlets
		}
		s.mu.Lock()
		prev := 0
		if m.SHA != "" {
			prev = m.Network + m.Cosmetic + m.Scriptlets
		}
		s.mu.Unlock()
		switch {
		case n == 0:
			err = errors.New("the download has no filter rules")
		case prev >= 100 && n < prev/2 && (info.Threat == ThreatNone || n < prev/10):
			// threat feeds of active sites shrink a lot when campaigns
			// go offline: only a collapse keeps the stored copy
			err = fmt.Errorf("the update has %d rules, the stored list %d: kept the stored list", n, prev)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.loading, info.ID)
	if err != nil {
		m.Failures++
		m.Error = truncate(err.Error(), 256)
		s.saveMetaLocked()
		return false
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	changed := sha != m.SHA || s.readDir() == "" && s.mem[info.ID] == nil
	m.Updated, m.Failures, m.Error, m.Size = s.now(), 0, "", len(body)
	var ls ListStats
	parseHeaders(body, &ls)
	m.Expires = ls.ExpiresHours
	if ls.Title != "" {
		m.Title = ls.Title
	}
	stored := false
	if s.opts.Dir != "" {
		dir := filepath.Join(s.opts.Dir, listsDir)
		if os.MkdirAll(dir, 0o700) == nil && writeFileAtomic(filepath.Join(dir, info.ID+".txt"), body) == nil {
			stored = true
			delete(s.mem, info.ID)
		}
	}
	if !stored {
		s.mem[info.ID] = body // private window, or the disk refused
	}
	m.SHA = sha
	s.saveMetaLocked()
	return changed
}

// parseHeaders reads the leading comment headers of a list.
func parseHeaders(b []byte, ls *ListStats) {
	for n := 0; len(b) > 0 && n < 64; n++ {
		var line []byte
		if i := indexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			line, b = b, nil
		}
		t := strings.TrimSpace(string(line))
		if t == "" || t[0] == '[' {
			continue
		}
		if t[0] != '!' {
			return
		}
		parseHeader(t, ls)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// writeFileAtomic writes via a temporary file and rename, so readers
// (a private window reading the regular profile) see the old or the new
// file, never a mix.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// Status

// ListStatus is the state of one list for the settings page.
type ListStatus struct {
	ListInfo
	Enabled     bool
	Network     int // network rules in use
	Cosmetic    int // cosmetic rules in use
	Scriptlets  int // scriptlet rules in use
	Updated     time.Time
	NextUpdate  time.Time
	Error       string
	Downloading bool
	Stored      bool // the list has been downloaded
}

// Status is the blocker's state for the settings page.
type Status struct {
	Enabled      bool
	Lists        []ListStatus // the catalog, in order
	Engine       EngineStats
	BlockedTotal int64
	Storage      string // "profile", "read-only" (private window) or "memory"
	Building     bool
}

// Status returns the current state.
func (s *Service) Status() Status {
	p := s.pol.Load()
	st := Status{Enabled: p.Enabled, Engine: s.eng.Load().Stats(), BlockedTotal: s.total.Load()}
	switch {
	case s.opts.Dir != "":
		st.Storage = "profile"
	case s.opts.ReadOnlyDir != "":
		st.Storage = "read-only"
	default:
		st.Storage = "memory"
	}
	on := map[string]bool{}
	for _, id := range p.Lists {
		on[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Building = s.building
	for _, info := range Catalog {
		ls := ListStatus{ListInfo: info, Enabled: on[info.ID], Downloading: s.loading[info.ID]}
		if m := s.meta[info.ID]; m != nil {
			ls.Network, ls.Cosmetic, ls.Scriptlets, ls.Updated, ls.Error = m.Network, m.Cosmetic, m.Scriptlets, m.Updated, m.Error
			ls.Stored = m.SHA != ""
			if ls.Enabled {
				ls.NextUpdate = s.dueAtLocked(info.ID)
			}
			if m.Title != "" && ls.Name == "" {
				ls.Name = m.Title
			}
		}
		st.Lists = append(st.Lists, ls)
	}
	sort.SliceStable(st.Lists, func(i, j int) bool { return st.Lists[i].Enabled && !st.Lists[j].Enabled })
	return st
}

// waitBuilt returns a channel closed after the next completed build
// (tests).
func (s *Service) waitBuilt() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.builtCh
}

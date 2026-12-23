package contentblock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
}

// Policy is what the user chose.
type Policy struct {
	Enabled bool     // global switch
	Lists   []string // enabled list IDs (empty: DefaultLists)
	// EnabledFor, if set, returns whether blocking is on for a page
	// (per-site overrides); otherwise Enabled applies everywhere.
	EnabledFor func(top *url.URL) bool
}

// listMeta is the stored state of one list.
type listMeta struct {
	Updated  time.Time `json:"updated,omitzero"`
	Attempt  time.Time `json:"attempt,omitzero"`
	Failures int       `json:"failures,omitempty"`
	Error    string    `json:"error,omitempty"`
	Expires  int       `json:"expiresHours,omitempty"`
	SHA      string    `json:"sha256,omitempty"`
	Size     int       `json:"size,omitempty"`
	Title    string    `json:"title,omitempty"`
	Network  int       `json:"network,omitempty"`
	Cosmetic int       `json:"cosmetic,omitempty"`
	Ignored  int       `json:"ignored,omitempty"`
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

	eng atomic.Pointer[Engine]
	pol atomic.Pointer[Policy]
	gen atomic.Uint64 // bumped on policy and engine changes (page cache)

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

	cacheMu  sync.Mutex
	cacheGen uint64
	cache    map[string]*Page
	live     map[string]*Page // NewPage pages by top-level URL (livePage)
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
	if !s.loadCache() {
		s.eng.Store(starterEngine())
		switch {
		case s.haveListData():
			go s.rebuild()
		case opts.Rules != "":
			s.buildOnce() // small: the starter list and the own rules
		}
	}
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
	s.gen.Add(1)
	if strings.Join(old.Lists, ",") != strings.Join(p.Lists, ",") {
		go s.rebuild()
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
	e := s.eng.Load()
	if e == nil || target == nil || req == nil {
		return false
	}
	switch strings.ToLower(target.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if host == "" {
		return false
	}
	typ := typeFor(req.Dest, kind)
	raw := target.String()
	if typ == TypeDocument {
		// a top-level navigation: blocked only by $document rules, and
		// judged as the page it would become
		if !s.enabledFor(target) || s.bypassed(host) {
			return false
		}
		if e.CheckPage(raw, "", false).Document {
			return false
		}
		return e.Check(&Request{URL: raw, Type: TypeDocument, SourceHost: host}).Blocked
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
	if !pg.enabled {
		return false
	}
	src, srcSite := pg.host, pg.site
	if in := req.Initiator; in != nil && req.Dest != netload.DestDocument {
		if h := strings.ToLower(strings.TrimSuffix(in.Hostname(), ".")); h != "" && h != src {
			src, srcSite = h, pg.siteOf(h)
		}
	}
	third := srcSite == "" || !(host == srcSite || strings.HasSuffix(host, "."+srcSite))
	d := e.Check(&Request{URL: raw, Type: typ, SourceHost: src, ThirdParty: third, DocAllowed: pg.flags.Document})
	if !d.Blocked {
		return false
	}
	if kind != netload.BlockPreconnect {
		pg.blocked.Add(1)
		s.total.Add(1)
		if fn := pg.onBlock; fn != nil {
			fn()
		}
	}
	return true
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
	enabled bool
	host    string // top-level host
	site    string // its registrable domain
	flags   PageFlags
	blocked atomic.Int64
	onBlock func()

	mu    sync.Mutex
	sites map[string]string // registrable domains of frame hosts
}

// NewPage returns the state of a new top-level document at top.
// onBlock, if set, is called (on a network goroutine) after each
// blocked request.
func (s *Service) NewPage(top *url.URL, onBlock func()) *Page {
	pg := s.newPage(top)
	pg.onBlock = onBlock
	if k := topKey(top); k != "" {
		// requests without the Page in their context (script fetches)
		// are counted for the latest document at their top-level URL
		s.cacheMu.Lock()
		if s.live == nil || len(s.live) >= maxLivePages {
			s.live = map[string]*Page{}
		}
		s.live[k] = pg
		s.cacheMu.Unlock()
	}
	return pg
}

const maxLivePages = 256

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
	defer s.cacheMu.Unlock()
	return s.live[k]
}

func (s *Service) newPage(top *url.URL) *Page {
	pg := &Page{svc: s, enabled: s.enabledFor(top)}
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
	if p == nil || !p.enabled || p.flags.Document || doc == nil {
		return nil
	}
	switch strings.ToLower(doc.Scheme) {
	case "http", "https":
	default:
		return nil
	}
	e := p.svc.eng.Load()
	host := strings.ToLower(strings.TrimSuffix(doc.Hostname(), "."))
	flags := p.flags
	if parent != nil {
		ph := strings.ToLower(parent.Hostname())
		ps := p.siteOf(ph)
		third := ps == "" || !(host == ps || strings.HasSuffix(host, "."+ps))
		flags = e.CheckPage(doc.String(), ph, third)
		if flags.Document {
			return nil
		}
	}
	return e.Cosmetic(host, flags)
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
		if b, err := readFileMax(filepath.Join(dir, listsDir, id+".txt"), MaxListBytes); err == nil {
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
	for _, id := range lists {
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
	s.eng.Store(e)
	s.gen.Add(1)
	return true
}

// rebuild compiles the enabled lists into a new engine (one build at a
// time; a request during a build runs another one after it).
func (s *Service) rebuild() {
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
	lists := s.pol.Load().Lists
	s.mu.Lock()
	fp := s.fingerprintLocked(lists)
	same := fp == s.builtFP
	s.mu.Unlock()
	if same {
		return
	}
	b := NewBuilder()
	b.AddList(BuiltinID, []byte(starterList))
	if s.opts.Rules != "" {
		b.AddList("own", []byte(s.opts.Rules))
	}
	for _, id := range lists {
		if text := s.readList(id); text != nil {
			ls := b.AddList(id, text)
			s.mu.Lock()
			if m := s.meta[id]; m != nil {
				m.Network, m.Cosmetic, m.Ignored = ls.Network, ls.Cosmetic, ls.Ignored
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
	s.eng.Store(e)
	s.gen.Add(1)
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
		next := s.updateDue(ctx)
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
	if !p.Enabled && p.EnabledFor == nil {
		return next
	}
	changed := false
	for _, id := range p.Lists {
		info, ok := LookupList(id)
		if !ok {
			continue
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
	if err == nil && (len(body) > MaxListBytes || !looksLikeFilterList(body)) {
		err = errors.New("not a filter list")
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
			ls.Network, ls.Cosmetic, ls.Updated, ls.Error = m.Network, m.Cosmetic, m.Updated, m.Error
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

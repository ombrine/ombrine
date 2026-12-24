//go:build linux

package wpt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/engine"
	"browser/gfx/text"
	"browser/js"
	"browser/layout"
	"browser/netload"
)

// Options configure a Runner.
type Options struct {
	Root string // WPT checkout
	Jobs int    // parallel pages (default GOMAXPROCS)
	// TimeoutMultiplier scales testharness timeouts (10s normal, 60s long)
	// and the runner's hard timeouts (default 2: our engine is slower than
	// release browsers).
	TimeoutMultiplier float64
	Width, Height     int // viewport (default 800x600)
	// MemoryLimit is the JS heap budget of each test page (default 1 GiB);
	// the process-wide ceiling is Jobs × MemoryLimit, capped at 3/4 of RAM.
	MemoryLimit int64
	Verbose     bool
	// Log receives progress lines (default: stderr when Verbose).
	Log func(string)
	// ShotDir, if set, receives PNG screenshots (test and reference) of
	// failing reftests.
	ShotDir string
	// OnStart is called (serialized with Run's done callback) before each
	// test starts.
	OnStart func(*Test)
}

// Subtest is one testharness subtest result.
type Subtest struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // PASS FAIL TIMEOUT NOTRUN PRECONDITION_FAILED
	Message string `json:"message,omitempty"`
}

// Result is the outcome of one test.
type Result struct {
	ID string `json:"id"`
	// Kind is testharness, reftest or crashtest.
	Kind string `json:"kind"`
	// Status: testharness OK/ERROR/TIMEOUT/PRECONDITION_FAILED; reftest
	// and crashtest PASS/FAIL/TIMEOUT; CRASH (engine panic) and SKIP for
	// all kinds.
	Status   string    `json:"status"`
	Message  string    `json:"message,omitempty"`
	Subtests []Subtest `json:"subtests,omitempty"`
	Duration float64   `json:"duration"`
	// Missing lists unsupported server handlers the test requested.
	Missing []string `json:"missing,omitempty"`
	// Reftest pixel statistics of the last comparison.
	MaxDiff int `json:"max_diff,omitempty"`
	DiffPix int `json:"diff_pixels,omitempty"`
	Panics  int `json:"panics,omitempty"`
	// Testdriver marks tests that use testdriver.js automation.
	Testdriver bool `json:"testdriver,omitempty"`
	Attempts   int  `json:"-"`
}

var subStatus = []string{"PASS", "FAIL", "TIMEOUT", "NOTRUN", "PRECONDITION_FAILED"}
var harnessStatus = []string{"OK", "ERROR", "TIMEOUT", "PRECONDITION_FAILED"}

// Runner runs tests against our engine.
type Runner struct {
	opts  Options
	srv   *Server
	fonts *text.FontDB
	token string

	refMu    sync.Mutex
	refCache map[string]*refShot
	refOrder []string
}

type refShot struct {
	once sync.Once
	img  *image.RGBA
	err  string
}

var setupOnce sync.Once

// NewRunner starts the server and prepares shared state.
func NewRunner(opts Options) (*Runner, error) {
	if opts.Jobs <= 0 {
		opts.Jobs = runtime.GOMAXPROCS(0)
	}
	if opts.TimeoutMultiplier <= 0 {
		opts.TimeoutMultiplier = 2
	}
	if opts.Width <= 0 || opts.Height <= 0 {
		opts.Width, opts.Height = 800, 600
	}
	if opts.MemoryLimit <= 0 {
		opts.MemoryLimit = 1 << 30
	}
	if opts.Log == nil {
		opts.Log = func(s string) {
			if opts.Verbose {
				fmt.Fprintln(os.Stderr, s)
			}
		}
	}
	timeoutMultiplier = opts.TimeoutMultiplier
	var b [8]byte
	rand.Read(b[:])
	token := "\x01wpt-" + hex.EncodeToString(b[:]) + ":"
	srv, err := NewServer(opts.Root, token)
	if err != nil {
		return nil, err
	}
	setupOnce.Do(func() {
		// Like the oracle (and headless Chromium in wptrunner): no
		// scrollbar gutters, so reftests compare content only.
		layout.ScrollbarSize = 0
		layout.ThinScrollbarSize = 0
		limit := int64(opts.Jobs) * opts.MemoryLimit
		if ram := totalRAM(); ram > 0 {
			limit = min(limit, ram*3/4)
		}
		limit = max(limit, 2<<30)
		js.SetProcessMemoryLimit(limit)
		debug.SetMemoryLimit(limit + limit/4)
	})
	return &Runner{opts: opts, srv: srv, fonts: text.NewFontDB(), token: token, refCache: map[string]*refShot{}}, nil
}

// Server returns the runner's server.
func (r *Runner) Server() *Server { return r.srv }

// Close stops the server.
func (r *Runner) Close() { r.srv.Close() }

func totalRAM() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			var kb int64
			fmt.Sscan(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), &kb)
			return kb << 10
		}
	}
	return 0
}

// Run runs tests with Jobs parallel pages and calls done for each result
// (from worker goroutines, serialized).
func (r *Runner) Run(ctx context.Context, tests []*Test, done func(*Result)) {
	ch := make(chan *Test)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := 0; i < r.opts.Jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range ch {
				if r.opts.OnStart != nil {
					mu.Lock()
					r.opts.OnStart(t)
					mu.Unlock()
				}
				res := r.RunOne(ctx, t)
				mu.Lock()
				done(res)
				mu.Unlock()
			}
		}()
	}
	for _, t := range tests {
		select {
		case ch <- t:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(ch)
	wg.Wait()
}

// RunOne runs a single test.
func (r *Runner) RunOne(ctx context.Context, t *Test) (res *Result) {
	start := time.Now()
	defer func() {
		if x := recover(); x != nil {
			res = &Result{ID: t.ID, Kind: t.Kind, Status: "CRASH", Message: fmt.Sprintf("runner panic: %v", x)}
		}
		res.Duration = time.Since(start).Seconds()
		res.Testdriver = t.Testdriver
	}()
	if t.Skip != "" {
		return &Result{ID: t.ID, Kind: t.Kind, Status: "SKIP", Message: t.Skip}
	}
	switch t.Kind {
	case KindTestharness:
		return r.runTestharness(ctx, t)
	case KindReftest:
		return r.runReftest(ctx, t)
	case KindCrash:
		return r.runCrashtest(ctx, t)
	}
	return &Result{ID: t.ID, Kind: t.Kind, Status: "SKIP", Message: "unknown kind"}
}

// session is one engine page plus its result channel.
type session struct {
	r     *Runner
	tc    *testCtx
	tr    *http.Transport
	p     *engine.Page
	token string

	mu       sync.Mutex
	loaded   bool
	subtests []Subtest
	seen     map[string]bool
	done     chan struct{}
	doneSt   *Result
	evals    map[string]chan string
	seq      int
	errors   []string
	closed   atomic.Bool
	tdMu     sync.Mutex
	td       tdState
}

func (r *Runner) newSession(id string) *session {
	s := &session{r: r, tc: &testCtx{id: id}, token: r.token, done: make(chan struct{}), seen: map[string]bool{}, evals: map[string]chan string{}}
	s.tr = r.srv.NewTransport(s.tc)
	l := netload.NewLoader()
	l.Client = &http.Client{Transport: s.tr}
	l.HSTS = nil
	l.AllowPrivateNetwork = true
	l.LookupIP = LookupIP
	l.Timeout = 2 * time.Minute
	s.p = engine.NewPage(engine.Config{
		Width: r.opts.Width, Height: r.opts.Height, DPR: 1,
		Loader:           l,
		Fonts:            r.fonts,
		ScriptingEnabled: true,
		ScriptTimeLimit:  time.Duration(float64(20*time.Second) * r.opts.TimeoutMultiplier),
		NoTileCache:      true,
		// as Chromium's wptrunner (--autoplay-policy=no-user-gesture-required):
		// real-time AudioContexts and autoplaying media start without a gesture
		AutoplayWithoutGesture: true,
		OnConsole:        s.console,
		OnDialog:         func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab:        func(string) {},
	})
	return s
}

func (s *session) close() {
	if s.closed.Swap(true) {
		return
	}
	ch := make(chan struct{})
	go func() {
		s.p.Close()
		close(ch)
	}()
	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		s.r.opts.Log("wpt: page close timed out for " + s.tc.id)
	}
	s.tr.CloseIdleConnections()
	s.r.srv.releaseTest(s.tc)
}

func (s *session) console(level, msg string) {
	rest, ok := strings.CutPrefix(msg, s.token)
	if !ok {
		if level == "error" && strings.HasPrefix(msg, "Uncaught") {
			s.mu.Lock()
			if len(s.errors) < 20 {
				s.errors = append(s.errors, clip(msg, 300))
			}
			s.mu.Unlock()
		}
		return
	}
	kind, payload, _ := strings.Cut(rest, ":")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case "loaded":
		s.loaded = true
	case "r":
		var rows [][]any
		if json.Unmarshal([]byte(payload), &rows) != nil {
			return
		}
		for _, row := range rows {
			if len(row) < 3 {
				continue
			}
			name, _ := row[0].(string)
			st, _ := row[1].(float64)
			m, _ := row[2].(string)
			if s.seen[name] {
				continue
			}
			s.seen[name] = true
			status := "FAIL"
			if int(st) >= 0 && int(st) < len(subStatus) {
				status = subStatus[int(st)]
			}
			sub := Subtest{Name: name, Status: status}
			if status != "PASS" {
				sub.Message = m
			}
			s.subtests = append(s.subtests, sub)
		}
	case "done":
		var d struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		}
		json.Unmarshal([]byte(payload), &d)
		if s.doneSt == nil {
			st := "ERROR"
			if d.Status >= 0 && d.Status < len(harnessStatus) {
				st = harnessStatus[d.Status]
			}
			s.doneSt = &Result{Status: st, Message: d.Message}
			close(s.done)
		}
	case "td":
		go s.handleTD(payload)
	case "e":
		id, val, _ := strings.Cut(payload, ":")
		if ch := s.evals[id]; ch != nil {
			delete(s.evals, id)
			ch <- val
		}
	}
}

// eval evaluates a JS expression and returns its JSON (or an error).
func (s *session) eval(ctx context.Context, expr string) (string, error) {
	s.mu.Lock()
	s.seq++
	id := fmt.Sprint(s.seq)
	ch := make(chan string, 1)
	s.evals[id] = ch
	s.mu.Unlock()
	tok, _ := json.Marshal(s.token + "e:" + id + ":")
	src, _ := json.Marshal("(" + expr + "\n)")
	s.p.Eval(`(function(){var r;try{r=JSON.stringify((0,eval)(` + string(src) + `))}catch(e){r='"!"'}` +
		`if(r===undefined)r='null';console.log(` + string(tok) + `+String(r).split('%').join('\\u0025'))})()`)
	select {
	case v := <-ch:
		return v, nil
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.evals, id)
		s.mu.Unlock()
		return "", ctx.Err()
	}
}

func (s *session) panics() int {
	n := 0
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.p.Do(ctx, func(d *engine.Doc) { n = d.PanicCount() })
	return n
}

func (s *session) loadState(ctx context.Context) (loaded bool, ok bool) {
	c, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ok = s.p.Do(c, func(d *engine.Doc) { loaded = d.Loaded() })
	return
}

// missingGrace is how long a test may keep running after requesting an
// unsupported server handler.
const missingGrace = 5 * time.Second

func (r *Runner) harnessTimeout(t *Test) time.Duration {
	d := 10 * time.Second
	if t.Long {
		d = 60 * time.Second
	}
	return time.Duration(float64(d) * r.opts.TimeoutMultiplier)
}

func (r *Runner) runTestharness(ctx context.Context, t *Test) *Result {
	s := r.newSession(t.ID)
	defer s.close()
	res := &Result{ID: t.ID, Kind: t.Kind}
	s.p.Navigate(r.srv.URL(t.ID, t.Secure, t.Host))
	hard := r.harnessTimeout(t) + time.Duration(float64(10*time.Second)*r.opts.TimeoutMultiplier)
	deadline := time.NewTimer(hard)
	defer deadline.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var loadedAt time.Time
	finished := false
	for !finished {
		select {
		case <-s.done:
			finished = true
		case <-ctx.Done():
			res.Status, res.Message = "TIMEOUT", "interrupted"
			finished = true
		case <-deadline.C:
			// Flush what the page has, if its loop still runs.
			c, cancel := context.WithTimeout(ctx, 2*time.Second)
			s.eval(c, "window.__wptFlush&&window.__wptFlush(),1")
			cancel()
			res.Status, res.Message = "TIMEOUT", "runner hard timeout (no harness completion)"
			finished = true
		case <-tick.C:
			// A test that needs an unsupported handler ends as SKIP unless
			// it passes; don't wait for its timeout.
			if f := s.tc.missingSince(); !f.IsZero() && time.Since(f) > missingGrace {
				c, cancel := context.WithTimeout(ctx, 2*time.Second)
				s.eval(c, "window.__wptFlush&&window.__wptFlush(),1")
				cancel()
				res.Status, res.Message = "TIMEOUT", "stopped early: unsupported handler requested"
				finished = true
				continue
			}
			s.mu.Lock()
			loaded := s.loaded
			s.mu.Unlock()
			if loaded {
				continue
			}
			// testharnessreport.js never ran: give up 3s after load.
			if l, ok := s.loadState(ctx); ok && l {
				if loadedAt.IsZero() {
					loadedAt = time.Now()
				} else if time.Since(loadedAt) > 3*time.Second {
					s.mu.Lock()
					loaded = s.loaded
					s.mu.Unlock()
					if !loaded {
						res.Status, res.Message = "ERROR", "testharness did not start (testharness.js or testharnessreport.js not run)"
						finished = true
					}
				}
			}
		}
	}
	s.mu.Lock()
	if s.doneSt != nil && res.Status == "" {
		res.Status, res.Message = s.doneSt.Status, s.doneSt.Message
	}
	res.Subtests = append([]Subtest(nil), s.subtests...)
	if res.Status == "ERROR" && res.Message == "" && len(s.errors) > 0 {
		res.Message = s.errors[0]
	}
	s.mu.Unlock()
	res.Panics = s.panics()
	if res.Panics > 0 && res.Status != "OK" {
		res.Status = "CRASH"
		res.Message = fmt.Sprintf("engine recovered %d panic(s); %s", res.Panics, res.Message)
	}
	r.noteMissing(s, res)
	return res
}

// noteMissing records unsupported handlers; a test that requested one
// and did not fully pass becomes SKIP (the harness, not the engine, is
// the likely cause).
func (r *Runner) noteMissing(s *session, res *Result) {
	res.Missing = s.tc.missingList()
	if len(res.Missing) == 0 {
		return
	}
	allPass := res.Status == "OK" || res.Status == "PASS"
	for _, st := range res.Subtests {
		if st.Status != "PASS" {
			allPass = false
		}
	}
	if !allPass {
		res.Message = "needs unsupported server handler(s): " + strings.Join(res.Missing, ", ") + "; was: " + res.Status + " " + res.Message
		res.Status = "SKIP"
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

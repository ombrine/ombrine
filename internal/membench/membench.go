//go:build linux

// Package membench is the memory benchmark (cmd/membench): it loads a
// fixed page set in the real browser (ui and engine, in a headless
// window), one fresh process per scenario, and measures what a tab
// costs once the page has settled and again after a forced collection:
// resident and private memory of the process, the Go heap, and the live
// heap attributed to its owners (DOM, style, layout, paint, raster,
// frame buffers, images, fonts, JS, network; heap.go). The same pages
// are loaded in Chromium for reference (chrome.go). Pages come from
// the perfbench replay server (soak serve), the same bytes to both.
//
// Like internal/perfbench and internal/soak it is a linux-only
// developer tool, never linked into the browser.
package membench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"syscall"
	"time"
	"unicode"

	"browser/engine"
	"browser/internal/memstats"
	"browser/internal/soak"
	"browser/netload"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
	"browser/ui"
)

// Scenario is a set of pages, one tab each.
type Scenario struct {
	Name string
	URLs []string
}

const (
	urlWikiEN  = "https://en.wikipedia.org/wiki/Pythagorean_theorem"
	urlWikiFR  = "https://fr.wikipedia.org/wiki/Wikip%C3%A9dia:Accueil_principal"
	urlAmazon  = "https://www.amazon.fr/s/ref=nb_sb_noss_1?__mk_fr_FR=%C3%85M%C3%85%C5%BD%C3%95%C3%91&url=search-alias%3Daps&field-keywords=dentifrice&crid=2AP6YHXNE2MWN&sprefix=dentifrice%2Caps%2C166"
	urlLeMonde = "https://www.lemonde.fr/"
	urlYouTube = "https://www.youtube.com/watch?v=aqz-KE-bpKQ"
)

// Scenarios are the fixed page sets. The recorded archives are
// perfbench's and soak's (youtube-watch and wikipedia-long are soak
// recordings).
var Scenarios = []Scenario{
	{"blank", []string{"about:blank"}},
	{"wikipedia-en", []string{urlWikiEN}},
	{"wikipedia-fr", []string{urlWikiFR}},
	{"wikipedia-long", []string{"https://en.wikipedia.org/wiki/World_War_II"}},
	{"amazon-search", []string{urlAmazon}},
	{"lemonde", []string{urlLeMonde}},
	{"guardian", []string{"https://www.theguardian.com/international"}},
	{"youtube-watch", []string{urlYouTube}},
	{"bsky", []string{"https://bsky.app/profile/bsky.app"}},
	{"mastodon", []string{"https://mastodon.social/explore"}},
	{"github-repo", []string{"https://github.com/golang/go"}},
	// a browsing session for "membench nav": ten sites, heavy ones first
	{"session10", []string{
		urlAmazon, urlLeMonde, "https://www.theguardian.com/international", "https://bsky.app/profile/bsky.app",
		"https://github.com/golang/go", urlWikiEN, urlYouTube, "https://en.wikipedia.org/wiki/World_War_II",
		"https://www.bbc.com/news", "https://stripe.com/fr",
	}},
	{"mix10", []string{
		urlWikiEN, urlAmazon, urlLeMonde, "https://www.theguardian.com/international", urlWikiFR,
		"https://github.com/golang/go", "https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array",
		"https://bsky.app/profile/bsky.app", "https://www.bbc.com/news", "https://stripe.com/fr",
	}},
}

// FindScenario returns the scenario called name.
func FindScenario(name string) (Scenario, bool) {
	for _, s := range Scenarios {
		if s.Name == name {
			return s, true
		}
	}
	return Scenario{}, false
}

// Config is one run.
type Config struct {
	Out      string // output directory (result-<browser>-<scenario>.json, heap profiles)
	Replay   string // file written by `soak serve` ("": the real network)
	Scenario Scenario
	Width    int           // page area, device px (default 1280x800)
	Height   int           //
	DPR      float64       // page scale (default 1)
	Settle   time.Duration // after each load (default 6 s)
	Final    time.Duration // after the last tab, before measuring (default 12 s)
	Idle     time.Duration // extra idle period measured at the end (0: none)
	Tag      string        // appended to the result's file name
	Chrome   string        // Chromium executable (chrome runs)
	// Nav: every URL in ONE tab, one after the other, sampling after
	// each (nav.go) instead of one tab per URL.
	Nav bool
	// Trim: report memory pressure to the pages (engine.Page.TrimMemory)
	// after the last measurement, and sample again.
	Trim bool
	// Close: then open a blank tab, close every other one, sample, and
	// explain what keeps closed pages and documents alive (nav.go).
	Close bool
	// HiddenLayout: hidden tabs give their layout back after this long
	// (engine.SetHiddenLayoutDelay; 0: never, as the browser, which
	// waits for memory pressure).
	HiddenLayout time.Duration
	// Behind: open an empty tab in front of the scenario's tabs before
	// measuring, so that every page is hidden.
	Behind bool
	// Show: after the measurements, show every hidden tab again and
	// time its first frame (Result.ShowMS).
	Show bool
	Logf func(string, ...any)
}

func (c *Config) defaults() {
	if c.Width <= 0 {
		c.Width = 1280
	}
	if c.Height <= 0 {
		c.Height = 800
	}
	if c.DPR <= 0 {
		c.DPR = 1
	}
	if c.Settle <= 0 {
		c.Settle = 6 * time.Second
	}
	if c.Final <= 0 {
		c.Final = 12 * time.Second
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

// Sample is one measurement of a browser.
type Sample struct {
	Phase string  `json:"phase"` // baseline, nav-NN, settled, gc, idle, trimmed, closed
	URL   string  `json:"url,omitempty"`
	T     float64 `json:"t"`
	Procs []Proc  `json:"procs"`
	// sums over Procs
	RSS, PSS, Anon, Private int64
	RendererAnon            int64            `json:",omitempty"` // Chromium: renderers only
	Go                      *Go              `json:"go,omitempty"`
	Heap                    *Breakdown       `json:"heap,omitempty"`
	Gauges                  map[string]int64 `json:"gauges,omitempty"` // internal/memstats, bytes
	TabWeight               int64            `json:",omitempty"`       // sum of engine.Page.MemoryWeight
	Pages, Docs             int64            `json:",omitempty"`
	// documents the open tabs hold on purpose (current trees; the
	// back/forward caches: documents and entries), destroyed documents
	// and closed pages that are still reachable
	CurDocs, CachedDocs, BFEntries int `json:",omitempty"`
	StrayDocs, ClosedPages         int `json:",omitempty"`
	// engine.HiddenLayoutStats: hidden pages that gave their layout
	// back, and those that had to lay out again while hidden
	LayoutDrops, LayoutRebuilds int64 `json:",omitempty"`
}

func (s *Sample) sum() {
	s.RSS, s.PSS, s.Anon, s.Private, s.RendererAnon = 0, 0, 0, 0, 0
	for _, p := range s.Procs {
		s.RSS += p.RSS
		s.PSS += p.PSS
		s.Anon += p.Anon
		s.Private += p.Private
		if p.Type == "renderer" {
			s.RendererAnon += p.Anon
		}
	}
}

// Result is the outcome of one scenario in one browser.
type Result struct {
	Browser  string    `json:"browser"` // ours, chrome
	Version  string    `json:"version,omitempty"`
	Scenario string    `json:"scenario"`
	Tag      string    `json:"tag,omitempty"`
	Tabs     int       `json:"tabs"`
	Width    int       `json:"width"`
	Height   int       `json:"height"`
	DPR      float64   `json:"dpr"`
	When     time.Time `json:"when"`
	Samples  []Sample  `json:"samples"`
	Errors   []string  `json:"errors,omitempty"`
	LoadMS   []float64 `json:"load_ms,omitempty"`
	// ShowMS: for every tab shown again (Config.Show), in tab order, the
	// time from the tab switch to its first frame (-1: none in 30 s),
	// and the processor time the whole process used meanwhile
	ShowMS    []float64 `json:"show_ms,omitempty"`
	ShowCPUMS []float64 `json:"show_cpu_ms,omitempty"`
}

// Sample returns the sample of phase (nil if missing).
func (r *Result) Sample(phase string) *Sample {
	for i := range r.Samples {
		if r.Samples[i].Phase == phase {
			return &r.Samples[i]
		}
	}
	return nil
}

func (r *Result) write(dir string) error {
	name := "result-" + r.Browser + "-" + r.Scenario
	if r.Tag != "" {
		name += "-" + r.Tag
	}
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".json"), b, 0o644)
}

// chromeHeight is the ui's chrome above the page (tab strip + toolbar).
const chromeHeight = 70

type runner struct {
	ctx   context.Context
	c     *Config
	h     *ui.DevHandle
	win   *headless.Window
	start time.Time
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (r *runner) key(key, code string, mods platform.Mods) {
	text := ""
	if rs := []rune(key); len(rs) == 1 && mods&(platform.ModCtrl|platform.ModAlt) == 0 && unicode.IsPrint(rs[0]) {
		text = key
	}
	r.win.Inject(platform.KeyEvent{Key: key, Code: code, Text: text, Mods: mods, Down: true})
	r.win.Inject(platform.KeyEvent{Key: key, Code: code, Mods: mods, Down: false})
}

func (r *runner) ctrl(key string) { r.key(key, "Key"+strings.ToUpper(key), platform.ModCtrl) }

func (r *runner) typeText(s string) {
	for _, c := range s {
		k := string(c)
		code := ""
		if c >= 'a' && c <= 'z' {
			code = "Key" + strings.ToUpper(k)
		}
		r.key(k, code, 0)
		sleep(r.ctx, 3*time.Millisecond)
	}
}

func (r *runner) snapshot() ui.DevSnapshot {
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	return r.h.Snapshot(ctx)
}

func (r *runner) active() (ui.DevTab, bool) {
	for _, t := range r.snapshot().Tabs {
		if t.Active {
			return t, true
		}
	}
	return ui.DevTab{}, false
}

// waitLoad waits until the active tab has stopped loading.
func (r *runner) waitLoad(timeout time.Duration) error {
	sleep(r.ctx, 300*time.Millisecond)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && r.ctx.Err() == nil {
		if t, ok := r.active(); ok && !t.Loading {
			return nil
		}
		sleep(r.ctx, 200*time.Millisecond)
	}
	return fmt.Errorf("still loading after %v", timeout)
}

// open loads u in the active tab (first) or in a new tab, as a person
// does: the address bar, then a short read (scroll down and back up).
func (r *runner) open(u string, first bool) (time.Duration, error) {
	if first {
		r.ctrl("l")
		sleep(r.ctx, 50*time.Millisecond)
		r.ctrl("a")
	} else {
		r.ctrl("t")
		sleep(r.ctx, 200*time.Millisecond)
	}
	r.typeText(u)
	t0 := time.Now()
	r.key("Enter", "Enter", 0)
	err := r.waitLoad(60 * time.Second)
	load := time.Since(t0)
	sleep(r.ctx, r.c.Settle)
	x, y := r.c.Width/2, chromeHeight+r.c.Height/2
	for i := 0; i < 12; i++ {
		r.win.Inject(platform.WheelEvent{X: x, Y: y, DY: 100, DeltaMode: platform.DeltaPixel})
		sleep(r.ctx, 40*time.Millisecond)
	}
	sleep(r.ctx, time.Second)
	for i := 0; i < 14; i++ {
		r.win.Inject(platform.WheelEvent{X: x, Y: y, DY: -100, DeltaMode: platform.DeltaPixel})
		sleep(r.ctx, 40*time.Millisecond)
	}
	sleep(r.ctx, time.Second)
	return load, err
}

// collect forces the collector to finish (twice, so that the heap
// profile is current) and returns free memory to the OS.
func collect() {
	runtime.GC()
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(500 * time.Millisecond)
}

func (r *runner) sample(phase string, heap bool) Sample {
	s := Sample{Phase: phase, T: time.Since(r.start).Seconds(), Procs: []Proc{readProc(os.Getpid(), "ours")}}
	s.sum()
	g := readGo()
	s.Go = &g
	if heap {
		b := HeapBreakdown()
		s.Heap = &b
	}
	s.Gauges = map[string]int64{}
	for _, m := range memstats.Snapshot() {
		if m.Bytes != 0 {
			s.Gauges[m.Name] = m.Bytes
		}
	}
	var n docCounts
	n, _, s.TabWeight = r.tabDocs()
	s.CurDocs, s.CachedDocs, s.BFEntries = n.cur, n.cached, n.entries
	s.Pages, s.Docs = engine.LiveCounts()
	s.StrayDocs, s.ClosedPages = len(engine.StrayDocAddrs()), len(engine.ClosedPageAddrs())
	s.LayoutDrops, s.LayoutRebuilds = engine.HiddenLayoutStats()
	return s
}

// cpuTime is the processor time the process has used (user and system).
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// show makes every hidden tab the active one in turn, as a click on its
// tab does, and records how long its first frame takes: a hidden tab has
// none (engine/framemem.go), and one that gave its layout back lays out
// first.
func (r *runner) show(res *Result) {
	for _, t := range r.snapshot().Tabs {
		if t.Active || r.ctx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		t0, c0 := time.Now(), cpuTime()
		err := r.h.Activate(ctx, t.Window, t.Index)
		cancel()
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("show tab %d: %v", t.Index+1, err))
			continue
		}
		ms := -1.0
		for time.Since(t0) < 30*time.Second && r.ctx.Err() == nil {
			has := false
			t.Page.ReadFrame(func(img *image.RGBA, _ image.Rectangle) { has = img != nil })
			if has {
				ms = float64(time.Since(t0).Microseconds()) / 1000
				break
			}
			time.Sleep(time.Millisecond)
		}
		cpu := float64((cpuTime() - c0).Microseconds()) / 1000
		res.ShowMS = append(res.ShowMS, ms)
		res.ShowCPUMS = append(res.ShowCPUMS, cpu)
		r.c.Logf("ours: tab %d shown again: first frame after %.0f ms (%.0f ms of processor time, all threads): %s", t.Index+1, ms, cpu, short(t.URL))
		sleep(r.ctx, 2*time.Second)
	}
}

func writeHeapProfile(path string) {
	f, err := os.Create(path)
	if err != nil {
		return
	}
	pprof.Lookup("heap").WriteTo(f, 0)
	f.Close()
}

// writeGoroutines writes the goroutine stacks, identical ones merged.
func writeGoroutines(path string) {
	f, err := os.Create(path)
	if err != nil {
		return
	}
	pprof.Lookup("goroutine").WriteTo(f, 1)
	f.Close()
}

// Run runs c.Scenario in our browser, in this process, and writes
// result-ours-<scenario>.json and heap-ours-<scenario>.pprof to c.Out.
func Run(ctx context.Context, c Config) error {
	c.defaults()
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		return err
	}
	var loaderHook func(*netload.Loader)
	if c.Replay != "" {
		ri, err := soak.LoadReplayInfo(c.Replay)
		if err != nil {
			return err
		}
		client, err := soak.ReplayClient(ri)
		if err != nil {
			return err
		}
		loaderHook = func(l *netload.Loader) { l.Client = client }
	}
	pdir, err := os.MkdirTemp(c.Out, "profile-")
	if err != nil {
		return err
	}
	prof, err := profile.Open(profile.Options{Dir: pdir})
	if err != nil {
		return err
	}
	defer prof.Close()
	if c.HiddenLayout > 0 {
		engine.SetHiddenLayoutDelay(c.HiddenLayout)
	}
	r := &runner{ctx: ctx, c: &c, start: time.Now()}
	r.win = headless.New(c.Width, c.Height+chromeHeight)
	hch := make(chan *ui.DevHandle, 1)
	cfg := ui.Config{
		Width: c.Width, Height: c.Height, DPR: c.DPR, Scripting: true, Home: "about:blank", Quiet: true,
		Profile: prof, Window: r.win,
		Dev: &ui.DevHooks{
			NewWindow: func(string, int, int) (platform.Window, error) { return nil, errors.New("membench: one window") },
			Loader:    loaderHook,
			Started:   func(h *ui.DevHandle) { hch <- h },
		},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- ui.Run(cfg) }()
	select {
	case r.h = <-hch:
	case err := <-runDone:
		return fmt.Errorf("ui.Run ended at start: %v", err)
	case <-time.After(30 * time.Second):
		return errors.New("the browser did not start")
	}
	for i := 0; i < 100 && len(r.snapshot().Tabs) == 0; i++ {
		sleep(ctx, 100*time.Millisecond)
	}
	res := &Result{Browser: "ours", Scenario: c.Scenario.Name, Tag: c.Tag, Tabs: len(c.Scenario.URLs),
		Width: c.Width, Height: c.Height, DPR: c.DPR, When: time.Now()}
	tag := c.Scenario.Name
	if c.Tag != "" {
		tag += "-" + c.Tag
	}

	sleep(ctx, 3*time.Second)
	collect()
	res.Samples = append(res.Samples, r.sample("baseline", true))

	if c.Nav {
		r.navigate(res)
	}
	for i, u := range c.Scenario.URLs {
		if ctx.Err() != nil || c.Nav {
			break
		}
		if u == "about:blank" {
			continue
		}
		load, err := r.open(u, i == 0)
		res.LoadMS = append(res.LoadMS, float64(load.Milliseconds()))
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", u, err))
		}
		c.Logf("ours: tab %d loaded in %.1f s: %s %v", i+1, load.Seconds(), short(u), errStr(err))
	}
	if c.Behind && !c.Nav {
		r.ctrl("t")
		sleep(ctx, time.Second)
	}
	sleep(ctx, c.Final)
	res.Samples = append(res.Samples, r.sample("settled", false))
	collect()
	res.Samples = append(res.Samples, r.sample("gc", true))
	writeHeapProfile(filepath.Join(c.Out, "heap-ours-"+tag+".pprof"))
	writeGoroutines(filepath.Join(c.Out, "goroutines-"+tag+".txt"))
	if c.Idle > 0 {
		sleep(ctx, c.Idle)
		res.Samples = append(res.Samples, r.sample("idle", false))
		collect()
		res.Samples = append(res.Samples, r.sample("idle-gc", true))
	}
	if c.Nav || c.Close {
		// with the tabs still open: documents navigated away from (or
		// evicted from the back/forward cache) that something keeps
		g := res.Sample("gc")
		if g.StrayDocs+g.ClosedPages > 0 {
			r.explain(tag+"-open", fmt.Sprintf("%s: tabs still open: live heap %d MB", tag, g.Go.HeapLive>>20), g.Go.HeapLive)
		}
	}
	if c.Trim {
		r.trim(res)
	}
	if c.Show {
		r.show(res)
	}
	if c.Close {
		r.closeAndExplain(res, tag)
	}
	if err := res.write(c.Out); err != nil {
		return err
	}
	if c.Nav || c.Trim || c.Close {
		os.WriteFile(filepath.Join(c.Out, "steps-"+tag+".md"), []byte(StepsTable(res)), 0o644)
	}
	b, g, s := res.Sample("baseline"), res.Sample("gc"), res.Sample("settled")
	c.Logf("ours: %s: %d tabs: settled anon %d MB (+%d), after gc anon %d MB (+%d), live heap %d MB (+%d)", c.Scenario.Name, res.Tabs,
		s.Anon>>20, (s.Anon-b.Anon)>>20, g.Anon>>20, (g.Anon-b.Anon)>>20, g.Go.HeapLive>>20, (g.Go.HeapLive-b.Go.HeapLive)>>20)
	if g.LayoutDrops > 0 {
		c.Logf("ours: %d hidden tabs gave their layout back, %d laid out again while hidden", g.LayoutDrops, g.LayoutRebuilds)
	}
	r.ctrl("q")
	select {
	case <-runDone:
	case <-time.After(20 * time.Second):
	}
	return nil
}

func short(u string) string {
	if len(u) > 70 {
		return u[:70] + "..."
	}
	return u
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return "(" + err.Error() + ")"
}

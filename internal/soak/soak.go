//go:build linux

// Package soak is the long-session harness (cmd/soak): it runs the real
// browser (ui and engine, in headless windows) through hours of scripted
// browsing on recorded sites, with many tabs, and samples memory, the
// garbage collector, caches and responsiveness over time. See
// docs/testing.md "Long sessions (soak)".
//
// Like internal/perfbench it is a linux-only developer tool, never linked
// into the browser.
package soak

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sync"
	"syscall"
	"time"

	"browser/contentblock"
	"browser/engine"
	"browser/internal/retain"
	"browser/js"
	"browser/netload"
	"browser/profile"
	"browser/ui"
)

// Config is one soak run.
type Config struct {
	Out       string        // output directory
	Replay    string        // file written by Serve
	Profile   Profile       // session shape
	Seed      uint64        // randomises the session
	Width     int           // page area (CSS px at DPR 1); default 1280x800
	Height    int           //
	Interval  time.Duration // sampling period (default 15 s)
	HeapEvery time.Duration // heap profile period (default 30 min; <0: none)
	// LowMem simulates a machine with this much memory (bytes): the soft
	// memory limit and the process DOM budget are set as gctune and the
	// engine would set them there.
	LowMem int64
	// JSLimit overrides the JS process ceiling (bytes; 0: the browser's).
	JSLimit int64
	// THPOffAfterClose, if positive, turns transparent huge pages off for
	// the process (prctl PR_SET_THP_DISABLE) that long into the close-all
	// watch: whether khugepaged stops re-collapsing released heap when
	// the flag is set mid-run.
	THPOffAfterClose time.Duration
	// CloseUse, if positive, keeps the tab left after close-all in use
	// during the watch (a page scrolled or reloaded at this period).
	CloseUse time.Duration
	Logf     func(string, ...any)
}

func (c *Config) logf(f string, a ...any) {
	if c.Logf != nil {
		c.Logf(f, a...)
	}
}

// chromeHeight is the ui's chrome above the page (tab strip + toolbar).
const chromeHeight = 70

// Run runs the session and writes samples.jsonl, samples.csv,
// events.jsonl, heap profiles, summary.json and report.html to c.Out.
func Run(ctx context.Context, c Config) error {
	if c.Width <= 0 {
		c.Width = 1280
	}
	if c.Height <= 0 {
		c.Height = 800
	}
	if c.Interval <= 0 {
		c.Interval = 15 * time.Second
	}
	if c.HeapEvery == 0 {
		c.HeapEvery = 30 * time.Minute
	}
	ri, err := waitReplayInfo(ctx, c.Replay)
	if err != nil {
		return err
	}
	client, err := ReplayClient(ri)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		return err
	}
	if c.LowMem > 0 {
		debug.SetMemoryLimit(int64(float64(c.LowMem) * 0.7)) // gctune's MemoryFraction
		engine.ScaleProcessBudgets(c.LowMem)                 // DOM limit, JS ceiling
	}
	if c.JSLimit > 0 {
		js.SetProcessMemoryLimit(c.JSLimit)
	}
	engine.ForceAutoplayMode(engine.AutoplayStandard) // Chromium's autoplay policy, as the reference runs
	prof, err := profile.Open(profile.Options{Dir: filepath.Join(c.Out, "profile")})
	if err != nil {
		return err
	}
	defer prof.Close()
	evf, err := os.Create(filepath.Join(c.Out, "events.jsonl"))
	if err != nil {
		return err
	}
	defer evf.Close()
	start := time.Now()
	ev := &eventLog{f: evf, start: start}
	d := &driver{ctx: ctx, ev: ev, lat: &latency{}, tr: &tabTracker{}}
	first, _ := d.newPlatformWindow("", c.Width, c.Height+chromeHeight)
	hch := make(chan *ui.DevHandle, 1)
	cfg := ui.Config{
		Width: c.Width, Height: c.Height, DPR: 1, Scripting: true, Home: "about:blank", Quiet: true,
		Profile: prof, Window: first,
		// the content blocker of a real window (enabled, default lists;
		// no downloads: replay only): its per-page listeners are a class
		// of closed-page retainers
		ContentBlock: contentblock.New(contentblock.Options{Dir: filepath.Join(c.Out, "profile", contentblock.DirName)}),
		Dev: &ui.DevHooks{
			NewWindow: d.newPlatformWindow,
			Loader:    func(l *netload.Loader) { l.Client = client },
			Started:   func(h *ui.DevHandle) { hch <- h },
		},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- ui.Run(cfg) }()
	select {
	case d.h = <-hch:
	case err := <-runDone:
		return fmt.Errorf("ui.Run ended at start: %v", err)
	case <-time.After(30 * time.Second):
		return errors.New("the browser did not start")
	}
	ev.log("start", "profile", c.Profile.Name, "seed", c.Seed, "archives", ri.Archives, "lowmem", c.LowMem,
		"gomaxprocs", runtime.GOMAXPROCS(0), "memlimit", debug.SetMemoryLimit(-1))
	for i := 0; i < 100 && len(d.snapshot().Tabs) == 0; i++ {
		sleep(ctx, 100*time.Millisecond)
	}

	smp := newSampler(start, prof, d, d.tr)
	sw, err := newSampleWriter(c.Out)
	if err != nil {
		return err
	}
	defer sw.close()
	sctx, stopSampling := context.WithCancel(ctx)
	samplerDone := make(chan struct{})
	var smu sync.Mutex
	takeSample := func() Sample {
		smu.Lock()
		defer smu.Unlock()
		x := smp.sample(true)
		sw.write(x)
		return x
	}
	go func() {
		defer close(samplerDone)
		t := time.NewTicker(c.Interval)
		defer t.Stop()
		lastLog := time.Now()
		lastHeap := time.Now()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				x := takeSample()
				if time.Since(lastLog) >= 5*time.Minute {
					lastLog = time.Now()
					c.logf("t=%4.0fm %-8s tabs %3d (disc %2d) rss %5d MB pss %5d heap %5d/%5d MB gc p99 %.1f ms docs %d pages %d gor %d",
						x.T/60, x.Phase, x.Tabs, x.Discarded, x.RSS>>20, x.PSS>>20, x.HeapLive>>20, x.HeapGoal>>20, x.GCPauseP99, x.DocsLive, x.PagesLive, x.Goroutines)
				}
				if c.HeapEvery > 0 && time.Since(lastHeap) >= c.HeapEvery {
					lastHeap = time.Now()
					writeProfiles(c.Out, fmt.Sprintf("%04.0fm", x.T/60))
				}
			}
		}
	}()

	// baseline: one blank tab, settled
	smp.setPhase("baseline")
	sleep(ctx, 20*time.Second)
	takeSample()
	writeProfiles(c.Out, "baseline")

	s := &session{d: d, p: c.Profile, cat: newCatalog(ri.Archives), r: rand.New(rand.NewPCG(c.Seed, c.Seed^0x5eed)), smp: smp, start: time.Now(), seed: c.Seed, out: c.Out}
	if len(s.cat.sites) == 0 && !s.cat.amazon {
		stopSampling()
		return errors.New("no usable archives")
	}
	s.run()
	smp.setPhase("end")
	takeSample()
	writeProfiles(c.Out, "end")
	if c.Profile.CloseAll > 0 && ctx.Err() == nil {
		if c.THPOffAfterClose > 0 {
			t := time.AfterFunc(c.THPOffAfterClose, func() {
				_, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, 41, 1, 0) // PR_SET_THP_DISABLE
				ev.log("thp-off", "errno", int(e))
			})
			defer t.Stop()
		}
		s.closeUse = c.CloseUse
		s.closeAll(c.Profile.CloseAll, func(string) { takeSample() })
		smp.setPhase("closed-settled")
		takeSample()
		writeProfiles(c.Out, "closed")
		// what a forced collection and returning every free page to
		// the OS can still get back
		runtime.GC()
		debug.FreeOSMemory()
		sleep(ctx, 5*time.Second)
		smp.setPhase("forced-gc")
		takeSample()
		writeProfiles(c.Out, "forced")
		// closed pages still alive: what keeps them (internal/retain).
		// The dump is parsed in memory: skip it for a big heap.
		if addrs := engine.ClosedPageAddrs(); len(addrs) > 0 {
			smp.setPhase("retain") // (samples taken meanwhile count the parse)
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			var why string
			var err error
			if ms.HeapAlloc < retainMaxHeap {
				why, err = retain.Why(addrs[:min(len(addrs), 8)]...)
			} else {
				err = fmt.Errorf("retainer search skipped: live heap %d MB (the dump would take as much again)", ms.HeapAlloc>>20)
			}
			os.WriteFile(filepath.Join(c.Out, "retained.txt"), []byte(fmt.Sprintf("%d closed pages alive\n%s%v\n", len(addrs), why, err)), 0o644)
			c.logf("%d closed pages still alive: see retained.txt", len(addrs))
		}
	}
	stopSampling()
	<-samplerDone
	ev.log("quit")
	d.quit()
	select {
	case err = <-runDone:
	case <-time.After(60 * time.Second):
		err = errors.New("the browser did not quit within 60 s")
	}
	sw.close()
	if rerr := WriteReport(c.Out); rerr != nil {
		c.logf("report: %v", rerr)
	}
	return err
}

// writeProfiles writes heap (in use at the last collection; no
// collection is forced, so the run's GC rhythm is unchanged) and
// goroutine profiles named after tag.
// retainMaxHeap is the largest live heap the closing retainer search
// runs for (it parses a heap dump in memory).
const retainMaxHeap = 3 << 30

func writeProfiles(dir, tag string) {
	for _, p := range []string{"heap", "goroutine"} {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("%s-%s.pprof", p, tag)))
		if err != nil {
			continue
		}
		pprof.Lookup(p).WriteTo(f, 0)
		f.Close()
	}
}

func waitReplayInfo(ctx context.Context, path string) (ReplayInfo, error) {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		ri, err := LoadReplayInfo(path)
		if err == nil && ri.TLSAddr != "" {
			return ri, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return ri, fmt.Errorf("replay info %s: %v", path, err)
		}
		sleep(ctx, time.Second)
	}
}

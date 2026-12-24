//go:build linux

package membench

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"browser/engine"
	"browser/internal/retain"
)

// Retention: what stays alive that should not.
//
// "membench nav" takes ONE tab through every URL of the scenario (the
// address bar each time, as a person does) and samples after each: the
// live heap after a collection, its owners, the documents the tab still
// holds (current tree, back/forward cache) and the ones nothing should
// hold any more (engine.StrayDocAddrs). Then it reports memory pressure
// to the tab (-trim), and finally (-close, also for "run") opens a blank
// tab, closes every other one and samples again: closed pages and their
// documents that are still reachable are explained with internal/retain
// (reference paths from the GC roots) in retained-<name>.txt.

// docCounts is what the open tabs hold on purpose.
type docCounts struct{ cur, cached, entries int }

// tabDocs sums engine.Doc.DocCounts over the open tabs. It returns no
// page pointers (a caller's stack must not keep a page alive).
func (r *runner) tabDocs() (n docCounts, tabs int, weight int64) {
	for _, t := range r.snapshot().Tabs {
		tabs++
		weight += t.Weight
		ch := make(chan docCounts, 1)
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		if t.Page.Do(ctx, func(d *engine.Doc) {
			var c docCounts
			c.cur, c.cached, c.entries = d.DocCounts()
			ch <- c
		}) {
			c := <-ch
			n.cur += c.cur
			n.cached += c.cached
			n.entries += c.entries
		}
		cancel()
	}
	return n, tabs, weight
}

// navigate runs the scenario's URLs through the active tab, sampling
// after each.
func (r *runner) navigate(res *Result) {
	c := r.c
	for i, u := range c.Scenario.URLs {
		if r.ctx.Err() != nil {
			return
		}
		load, err := r.open(u, true)
		res.LoadMS = append(res.LoadMS, float64(load.Milliseconds()))
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", u, err))
		}
		collect()
		s := r.sample(fmt.Sprintf("nav-%02d", i+1), true)
		s.URL = u
		res.Samples = append(res.Samples, s)
		c.Logf("ours: nav %d (%.1f s): live heap %d MB, anon %d MB, docs %d (current %d, cached %d in %d entries, stray %d), bfcache charged %d MB, weight %d MB: %s %v",
			i+1, load.Seconds(), s.Go.HeapLive>>20, s.Anon>>20, s.Docs, s.CurDocs, s.CachedDocs, s.BFEntries, s.StrayDocs,
			s.Gauges["engine/bfcache"]>>20, s.TabWeight>>20, short(u), errStr(err))
	}
}

// trim reports memory pressure to every tab's page (engine.Page.TrimMemory,
// as ui/mempressure.go does for the visible tab) and samples.
func (r *runner) trim(res *Result) {
	func() {
		for _, t := range r.snapshot().Tabs {
			t.Page.TrimMemory(!t.Active)
		}
	}()
	sleep(r.ctx, 3*time.Second)
	collect()
	s := r.sample("trimmed", true)
	res.Samples = append(res.Samples, s)
	r.c.Logf("ours: after TrimMemory: live heap %d MB, anon %d MB, docs %d (cached %d in %d entries)", s.Go.HeapLive>>20, s.Anon>>20, s.Docs, s.CachedDocs, s.BFEntries)
}

// closeOthers opens a blank tab and closes every other tab. It reports
// the number of tabs left.
func (r *runner) closeOthers() int {
	r.ctrl("t")
	sleep(r.ctx, time.Second)
	for try := 0; try < 200 && r.ctx.Err() == nil; try++ {
		wi, ti := -1, -1
		tabs := 0
		for _, t := range r.snapshot().Tabs {
			tabs++
			if !t.Active {
				wi, ti = t.Window, t.Index // (the last one: closing from the end)
			}
		}
		if ti < 0 {
			return tabs
		}
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		r.h.CloseTab(ctx, wi, ti)
		cancel()
		sleep(r.ctx, 300*time.Millisecond)
	}
	return len(r.snapshot().Tabs)
}

// closeAndExplain closes every tab but a blank one, samples, and writes
// what keeps closed pages and destroyed documents alive.
func (r *runner) closeAndExplain(res *Result, tag string) {
	c := r.c
	left := r.closeOthers()
	// the pages' loops exit and their cleanups run on other goroutines
	var pages int64
	for i := 0; i < 20; i++ {
		sleep(r.ctx, 500*time.Millisecond)
		collect()
		if pages, _ = engine.LiveCounts(); pages <= int64(left) && len(engine.StrayDocAddrs()) == 0 {
			break
		}
	}
	s := r.sample("closed", true)
	res.Samples = append(res.Samples, s)
	writeHeapProfile(filepath.Join(c.Out, "heap-ours-"+tag+"-closed.pprof"))
	writeGoroutines(filepath.Join(c.Out, "goroutines-"+tag+"-closed.txt"))
	b := res.Sample("baseline")
	c.Logf("ours: after closing: %d tabs left, live heap %d MB (baseline %d MB), anon %d MB (baseline %d MB), pages alive %d, documents alive %d (current %d, stray %d), closed pages alive %d",
		left, s.Go.HeapLive>>20, b.Go.HeapLive>>20, s.Anon>>20, b.Anon>>20, s.Pages, s.Docs, s.CurDocs, s.StrayDocs, s.ClosedPages)

	r.explain(tag, fmt.Sprintf("%s: after closing every tab but a blank one: live heap %d MB (baseline %d MB); %d pages alive for %d tabs",
		tag, s.Go.HeapLive>>20, b.Go.HeapLive>>20, s.Pages, left), s.Go.HeapLive)
}

// explain writes retained-<name>.txt: what keeps the closed pages and
// the destroyed documents alive (internal/retain: a heap dump, parsed
// in memory, so not above maxDump of live heap).
func (r *runner) explain(name, head string, live int64) {
	const maxDump = 6 << 30
	closed, stray := engine.ClosedPageAddrs(), engine.StrayDocAddrs()
	var out strings.Builder
	fmt.Fprintf(&out, "%s; %d closed pages and %d destroyed documents still reachable\n\n", head, len(closed), len(stray))
	one := func(what string, addrs []uintptr) {
		if len(addrs) == 0 {
			return
		}
		if len(addrs) > 8 {
			addrs = addrs[:8]
		}
		fmt.Fprintf(&out, "%s (first %d), shortest reference path from a GC root:\n", what, len(addrs))
		if live > maxDump {
			out.WriteString("(live heap too large for a heap dump)\n\n")
			return
		}
		why, err := retain.Why(addrs...)
		if err != nil {
			fmt.Fprintf(&out, "retain: %v\n", err)
		}
		out.WriteString(why)
		out.WriteString("\n")
	}
	one("closed pages", closed)
	one("destroyed documents", stray)
	os.WriteFile(filepath.Join(r.c.Out, "retained-"+name+".txt"), []byte(out.String()), 0o644)
	if len(closed)+len(stray) > 0 {
		r.c.Logf("ours: RETAINED: %d closed pages, %d destroyed documents: see retained-%s.txt", len(closed), len(stray), name)
	}
}

// StepsTable is the per-step table of a result (markdown): one row per
// sample.
func StepsTable(res *Result) string {
	var b strings.Builder
	b.WriteString("| phase | live heap MB | anon MB | goal MB | GC cycles | GC CPU s | docs | current | cached (entries) | stray | pages | closed pages | bfcache charged MB | weight MB | js heap | js code | style | layout | images | raster | other | url |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range res.Samples {
		if s.Go == nil {
			continue
		}
		o := func(names ...string) string {
			if s.Heap == nil {
				return ""
			}
			var n int64
			for _, k := range names {
				n += s.Heap.Owners[k]
			}
			return fmt.Sprint(n >> 20)
		}
		other := ""
		if s.Heap != nil {
			n := s.Heap.Total
			for _, k := range []string{"js heap", "js code", "style", "layout", "images", "raster tiles", "frame buffers"} {
				n -= s.Heap.Owners[k]
			}
			other = fmt.Sprint(n >> 20)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %.1f | %d | %d | %d (%d) | %d | %d | %d | %d | %d | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			s.Phase, s.Go.HeapLive>>20, s.Anon>>20, s.Go.HeapGoal>>20, s.Go.GCCycles, s.Go.GCCPU, s.Docs, s.CurDocs, s.CachedDocs, s.BFEntries,
			s.StrayDocs, s.Pages, s.ClosedPages, s.Gauges["engine/bfcache"]>>20, s.TabWeight>>20,
			o("js heap"), o("js code"), o("style"), o("layout"), o("images"), o("raster tiles", "frame buffers"), other, short(s.URL))
	}
	return b.String()
}

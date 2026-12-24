//go:build linux

package soak

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"runtime/metrics"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"browser/engine"
	"browser/internal/gctune"
	"browser/internal/memstats"
	"browser/profile"
	"browser/ui"
)

// Sample is one measurement of the browser process. Sizes are bytes,
// times milliseconds, CPU seconds over the period since the previous
// sample.
type Sample struct {
	T     float64 `json:"t"`  // seconds since the session started
	DT    float64 `json:"dt"` // seconds since the previous sample
	Phase string  `json:"phase"`

	RSS, PSS, PSSAnon, HWM int64
	Threads, FDs           int
	Goroutines             int64

	HeapLive, HeapGoal, HeapObjects        int64
	HeapFree, HeapReleased, HeapUnused     int64
	Stacks, Metadata, OtherRT, TotalRT     int64
	MemLimit                               int64 // the runtime's (gctune raises it over a live heap)
	SoftLimit                              int64 // gctune's policy limit
	AnonHuge                               int64 // transparent huge pages in RSS
	GCCycles                               int64
	GCForced                               int64 // of GCCycles: runtime.GC calls
	GCPauseP50, GCPauseP99, GCPauseMax     float64
	GCCPU, ProcCPU, GCFrac                 float64
	GCIdleCPU                              float64 // of GCCPU: mark work on otherwise idle Ps
	AllocMB                                float64 // allocated in the period
	Tabs, Windows, Discarded, Loading      int
	TabWeight, MaxTabWeight                int64
	GovStops, Discards, Restores           int
	PagesLive, DocsLive                    int64
	HTTPMemN, HTTPMem, HTTPDiskN, HTTPDisk int64

	WheelP50, WheelP95, WheelMax float64
	KeyP50, KeyP95               float64
	FrameP50, FrameP95           float64
	ProbeWheelP50, ProbeWheelP95 float64
	ProbeKeyP50, ProbeFrameP95   float64
	LatN, LatMisses              int

	Caches  map[string][2]int64 `json:"caches,omitempty"` // name -> bytes, count
	TabList []TabSample         `json:"tab_list,omitempty"`
}

// TabSample is one tab as the governor sees it.
type TabSample struct {
	ID     uint64 `json:"id"`
	W      int    `json:"w"`
	Site   string `json:"site"`
	Weight int64  `json:"weight"`
	Disc   bool   `json:"disc,omitempty"`
	Active bool   `json:"active,omitempty"`
}

var rtNames = []string{
	"/gc/heap/live:bytes",
	"/gc/heap/goal:bytes",
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/free:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/unused:bytes",
	"/memory/classes/heap/stacks:bytes",
	"/memory/classes/os-stacks:bytes",
	"/memory/classes/metadata/other:bytes",
	"/memory/classes/metadata/mspan/inuse:bytes",
	"/memory/classes/metadata/mcache/inuse:bytes",
	"/memory/classes/other:bytes",
	"/memory/classes/profiling/buckets:bytes",
	"/memory/classes/total:bytes",
	"/gc/gomemlimit:bytes",
	"/gc/cycles/total:gc-cycles",
	"/gc/cycles/forced:gc-cycles",
	"/sched/goroutines:goroutines",
	"/cpu/classes/gc/total:cpu-seconds",
	"/cpu/classes/gc/mark/idle:cpu-seconds",
	"/gc/heap/allocs:bytes",
	"/sched/pauses/total/gc:seconds",
}

// sampler measures the process every period.
type sampler struct {
	start time.Time
	prof  *profile.Profile
	drv   *driver
	tr    *tabTracker

	mu    sync.Mutex
	phase string

	rt         []metrics.Sample
	prevPause  []uint64
	prevGC     float64
	prevGCIdle float64
	prevCPU    float64
	prevAlloc  uint64
	prevT      float64
	n          int
}

func newSampler(start time.Time, prof *profile.Profile, d *driver, tr *tabTracker) *sampler {
	s := &sampler{start: start, prof: prof, drv: d, tr: tr, phase: "start"}
	for _, n := range rtNames {
		s.rt = append(s.rt, metrics.Sample{Name: n})
	}
	s.read() // baseline for the deltas
	return s
}

func (s *sampler) setPhase(p string) {
	s.mu.Lock()
	s.phase = p
	s.mu.Unlock()
}

func (s *sampler) getPhase() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase
}

func rtU(v metrics.Value) int64 {
	switch v.Kind() {
	case metrics.KindUint64:
		return int64(v.Uint64())
	case metrics.KindFloat64:
		return int64(v.Float64())
	}
	return 0
}

func rtF(v metrics.Value) float64 {
	switch v.Kind() {
	case metrics.KindUint64:
		return float64(v.Uint64())
	case metrics.KindFloat64:
		return v.Float64()
	}
	return 0
}

// read refreshes the runtime metrics.
func (s *sampler) read() { metrics.Read(s.rt) }

func (s *sampler) val(name string) metrics.Value {
	for _, m := range s.rt {
		if m.Name == name {
			return m.Value
		}
	}
	return metrics.Value{}
}

// sample takes one measurement (withTabs: include the per-tab list).
func (s *sampler) sample(withTabs bool) Sample {
	s.read()
	x := Sample{T: time.Since(s.start).Seconds(), Phase: s.getPhase()}
	x.HeapLive = rtU(s.val("/gc/heap/live:bytes"))
	x.HeapGoal = rtU(s.val("/gc/heap/goal:bytes"))
	x.HeapObjects = rtU(s.val("/memory/classes/heap/objects:bytes"))
	x.HeapFree = rtU(s.val("/memory/classes/heap/free:bytes"))
	x.HeapReleased = rtU(s.val("/memory/classes/heap/released:bytes"))
	x.HeapUnused = rtU(s.val("/memory/classes/heap/unused:bytes"))
	x.Stacks = rtU(s.val("/memory/classes/heap/stacks:bytes")) + rtU(s.val("/memory/classes/os-stacks:bytes"))
	x.Metadata = rtU(s.val("/memory/classes/metadata/other:bytes")) + rtU(s.val("/memory/classes/metadata/mspan/inuse:bytes")) + rtU(s.val("/memory/classes/metadata/mcache/inuse:bytes"))
	x.OtherRT = rtU(s.val("/memory/classes/other:bytes")) + rtU(s.val("/memory/classes/profiling/buckets:bytes"))
	x.TotalRT = rtU(s.val("/memory/classes/total:bytes"))
	x.MemLimit = rtU(s.val("/gc/gomemlimit:bytes"))
	x.SoftLimit = gctune.SoftLimit()
	x.GCCycles = rtU(s.val("/gc/cycles/total:gc-cycles"))
	x.GCForced = rtU(s.val("/gc/cycles/forced:gc-cycles"))
	x.Goroutines = rtU(s.val("/sched/goroutines:goroutines"))
	gc := rtF(s.val("/cpu/classes/gc/total:cpu-seconds"))
	gcIdle := rtF(s.val("/cpu/classes/gc/mark/idle:cpu-seconds"))
	cpu := procCPU()
	alloc := uint64(rtU(s.val("/gc/heap/allocs:bytes")))
	if s.n > 0 {
		x.GCCPU, x.ProcCPU = gc-s.prevGC, cpu-s.prevCPU
		x.GCIdleCPU = gcIdle - s.prevGCIdle
		if x.ProcCPU > 0 {
			x.GCFrac = x.GCCPU / x.ProcCPU
		}
		x.AllocMB = float64(alloc-s.prevAlloc) / (1 << 20)
	}
	x.DT = x.T - s.prevT
	s.prevGC, s.prevCPU, s.prevAlloc, s.prevT = gc, cpu, alloc, x.T
	s.prevGCIdle = gcIdle
	if h := s.val("/sched/pauses/total/gc:seconds"); h.Kind() == metrics.KindFloat64Histogram {
		hist := h.Float64Histogram()
		if s.prevPause != nil && len(s.prevPause) == len(hist.Counts) {
			d := make([]uint64, len(hist.Counts))
			for i := range d {
				d[i] = hist.Counts[i] - s.prevPause[i]
			}
			x.GCPauseP50 = histQ(d, hist.Buckets, 0.5) * 1000
			x.GCPauseP99 = histQ(d, hist.Buckets, 0.99) * 1000
			x.GCPauseMax = histQ(d, hist.Buckets, 1) * 1000
		}
		s.prevPause = append(s.prevPause[:0], hist.Counts...)
	}
	s.n++

	st := procStatus()
	x.RSS, x.HWM, x.Threads = st["VmRSS"], st["VmHWM"], int(st["Threads"]/1024)
	sm := smapsRollup()
	x.PSS, x.PSSAnon, x.AnonHuge = sm["Pss"], sm["Pss_Anon"], sm["AnonHugePages"]
	if ents, err := os.ReadDir("/proc/self/fd"); err == nil {
		x.FDs = len(ents)
	}

	snap := s.drv.snapshot()
	x.Tabs, x.Windows, x.GovStops = len(snap.Tabs), snap.Windows, snap.GovernorStops
	for _, t := range snap.Tabs {
		if t.Discarded {
			x.Discarded++
		}
		if t.Loading {
			x.Loading++
		}
		x.TabWeight += t.Weight
		x.MaxTabWeight = max(x.MaxTabWeight, t.Weight)
		if withTabs {
			x.TabList = append(x.TabList, TabSample{ID: t.ID, W: t.Window, Site: siteOf(t.URL), Weight: t.Weight, Disc: t.Discarded, Active: t.Active})
		}
	}
	x.Discards, x.Restores = s.tr.counts()
	x.PagesLive, x.DocsLive = engine.LiveCounts()
	if c := s.prof.Cache(); c != nil {
		x.HTTPMemN, x.HTTPMem = int64(c.Len()), c.Size()
	}
	if dc := s.prof.DiskCache(); dc != nil {
		x.HTTPDiskN, x.HTTPDisk = int64(dc.Len()), dc.Size()
	}
	x.Caches = map[string][2]int64{}
	for _, m := range memstats.Snapshot() {
		x.Caches[m.Name] = [2]int64{m.Bytes, m.Count}
	}

	l := s.drv.lat.drain()
	x.WheelP50, x.WheelP95, x.WheelMax = q(l.Wheel, .5), q(l.Wheel, .95), q(l.Wheel, 1)
	x.KeyP50, x.KeyP95 = q(l.Key, .5), q(l.Key, .95)
	x.FrameP50, x.FrameP95 = q(l.Frame, .5), q(l.Frame, .95)
	x.ProbeWheelP50, x.ProbeWheelP95 = q(l.ProbeWheel, .5), q(l.ProbeWheel, .95)
	x.ProbeKeyP50, x.ProbeFrameP95 = q(l.ProbeKey, .5), q(l.ProbeFrame, .95)
	x.LatN, x.LatMisses = len(l.Wheel)+len(l.Key)+len(l.ProbeWheel)+len(l.ProbeKey), l.Misses
	return x
}

// q is the p-quantile of ds in milliseconds (0 when empty).
func q(ds []time.Duration, p float64) float64 {
	if len(ds) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(math.Ceil(p*float64(len(s)))) - 1
	i = max(0, min(i, len(s)-1))
	return float64(s[i]) / float64(time.Millisecond)
}

// histQ is the p-quantile of a histogram (the upper bound of the bucket
// that holds it; the lower bound for an unbounded last bucket).
func histQ(counts []uint64, buckets []float64, p float64) float64 {
	var total uint64
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		return 0
	}
	want := uint64(math.Ceil(p * float64(total)))
	var acc uint64
	for i, c := range counts {
		acc += c
		if acc >= want && c > 0 {
			hi := buckets[i+1]
			if math.IsInf(hi, 1) {
				return buckets[i]
			}
			return hi
		}
	}
	return 0
}

func siteOf(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		if len(u) > 40 {
			u = u[:40]
		}
		return u
	}
	return p.Host
}

// procCPU is the process's user + system CPU time in seconds.
func procCPU() float64 {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return float64(ru.Utime.Sec+ru.Stime.Sec) + float64(ru.Utime.Usec+ru.Stime.Usec)/1e6
}

// procStatus reads /proc/self/status: kB fields in bytes, plain numbers
// (Threads) times 1024.
func procStatus() map[string]int64 { return kbFile("/proc/self/status") }

func smapsRollup() map[string]int64 { return kbFile("/proc/self/smaps_rollup") }

func kbFile(path string) map[string]int64 {
	out := map[string]int64{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fs[0], 10, 64)
		if err != nil {
			continue
		}
		out[k] = n * 1024
	}
	return out
}

// tabTracker counts discards and restores from the snapshots it sees.
type tabTracker struct {
	mu                 sync.Mutex
	disc               map[uint64]bool
	discards, restores int
}

func (t *tabTracker) update(s ui.DevSnapshot) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.disc == nil {
		t.disc = map[uint64]bool{}
	}
	seen := make(map[uint64]bool, len(s.Tabs))
	for _, tb := range s.Tabs {
		seen[tb.ID] = true
		was, known := t.disc[tb.ID]
		switch {
		case tb.Discarded && (!known || !was):
			t.discards++
		case !tb.Discarded && known && was:
			t.restores++
		}
		t.disc[tb.ID] = tb.Discarded
	}
	for id := range t.disc {
		if !seen[id] {
			delete(t.disc, id)
		}
	}
}

func (t *tabTracker) counts() (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.discards, t.restores
}

// sampleWriter appends samples as JSON lines and CSV rows.
type sampleWriter struct {
	jf, cf *os.File
	cols   []string // cache columns of the CSV, fixed by the first sample
}

func newSampleWriter(dir string) (*sampleWriter, error) {
	jf, err := os.Create(dir + "/samples.jsonl")
	if err != nil {
		return nil, err
	}
	cf, err := os.Create(dir + "/samples.csv")
	if err != nil {
		jf.Close()
		return nil, err
	}
	return &sampleWriter{jf: jf, cf: cf}, nil
}

var csvHead = []string{"t", "phase", "rss", "pss", "pss_anon", "hwm", "threads", "fds", "goroutines",
	"heap_live", "heap_goal", "heap_objects", "heap_free", "heap_released", "heap_unused", "stacks", "metadata", "other_rt", "total_rt", "memlimit",
	"gc_cycles", "gc_pause_p50_ms", "gc_pause_p99_ms", "gc_pause_max_ms", "gc_cpu_s", "proc_cpu_s", "gc_frac", "alloc_mb",
	"tabs", "windows", "discarded", "loading", "tab_weight", "max_tab_weight", "gov_stops", "discards", "restores", "pages_live", "docs_live",
	"http_mem_n", "http_mem", "http_disk_n", "http_disk",
	"wheel_p50_ms", "wheel_p95_ms", "wheel_max_ms", "key_p50_ms", "key_p95_ms", "frame_p50_ms", "frame_p95_ms",
	"probe_wheel_p50_ms", "probe_wheel_p95_ms", "probe_key_p50_ms", "probe_frame_p95_ms", "lat_n", "lat_misses", "gc_idle_cpu_s", "soft_limit", "anon_huge", "gc_forced"}

func (w *sampleWriter) write(x Sample) {
	b, _ := json.Marshal(x)
	w.jf.Write(append(b, '\n'))
	if w.cols == nil {
		for k := range x.Caches {
			w.cols = append(w.cols, k)
		}
		sort.Strings(w.cols)
		h := append([]string(nil), csvHead...)
		for _, c := range w.cols {
			h = append(h, c+"_bytes", c+"_n")
		}
		fmt.Fprintln(w.cf, strings.Join(h, ","))
	}
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }
	i := func(v int64) string { return strconv.FormatInt(v, 10) }
	row := []string{f(x.T), x.Phase, i(x.RSS), i(x.PSS), i(x.PSSAnon), i(x.HWM), i(int64(x.Threads)), i(int64(x.FDs)), i(x.Goroutines),
		i(x.HeapLive), i(x.HeapGoal), i(x.HeapObjects), i(x.HeapFree), i(x.HeapReleased), i(x.HeapUnused), i(x.Stacks), i(x.Metadata), i(x.OtherRT), i(x.TotalRT), i(x.MemLimit),
		i(x.GCCycles), f(x.GCPauseP50), f(x.GCPauseP99), f(x.GCPauseMax), f(x.GCCPU), f(x.ProcCPU), f(x.GCFrac), f(x.AllocMB),
		i(int64(x.Tabs)), i(int64(x.Windows)), i(int64(x.Discarded)), i(int64(x.Loading)), i(x.TabWeight), i(x.MaxTabWeight), i(int64(x.GovStops)), i(int64(x.Discards)), i(int64(x.Restores)), i(x.PagesLive), i(x.DocsLive),
		i(x.HTTPMemN), i(x.HTTPMem), i(x.HTTPDiskN), i(x.HTTPDisk),
		f(x.WheelP50), f(x.WheelP95), f(x.WheelMax), f(x.KeyP50), f(x.KeyP95), f(x.FrameP50), f(x.FrameP95),
		f(x.ProbeWheelP50), f(x.ProbeWheelP95), f(x.ProbeKeyP50), f(x.ProbeFrameP95), i(int64(x.LatN)), i(int64(x.LatMisses)), f(x.GCIdleCPU), i(x.SoftLimit), i(x.AnonHuge), i(x.GCForced)}
	for _, c := range w.cols {
		v := x.Caches[c]
		row = append(row, i(v[0]), i(v[1]))
	}
	fmt.Fprintln(w.cf, strings.Join(row, ","))
}

func (w *sampleWriter) close() {
	w.jf.Close()
	w.cf.Close()
}

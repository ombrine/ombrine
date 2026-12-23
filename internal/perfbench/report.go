//go:build linux

package perfbench

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// agg is the aggregate of one browser's runs of a scenario.
type agg struct {
	n       int
	errs    []string
	fp, fcp float64
	load    float64
	rss     float64
	steps   []aggStep
	phases  map[string]float64 // instrumented run, all steps
	files   []string
	misses  float64
	reqs    float64
	spans   map[string]float64
	spanPh  map[string]float64 // ours: span/phase, instrumented run, all steps
	cover   []float64          // ours: profile coverage per step (before scaling)
	trunc   float64            // ours: max share of truncated stacks
}

type aggStep struct {
	name, do       string
	quiet          float64 // median, -1 none
	capped         int
	lat            []float64 // pooled
	main, proc     float64   // median
	wall           float64   // median
	idleMain       float64   // median ms/s, -1 none
	idleProc       float64
	phases         map[string]float64
	spanPh         map[string]float64 // ours, instrumented run
	skipped, error string
	why            string // cap reason
}

func aggregate(runs []RunResult, browser string) *agg {
	var timing, inst []RunResult
	for _, r := range runs {
		if r.Browser != browser {
			continue
		}
		if r.Instrumented {
			inst = append(inst, r)
		} else {
			timing = append(timing, r)
		}
	}
	if len(timing) == 0 {
		timing = inst
	}
	if len(timing) == 0 {
		return nil
	}
	a := &agg{n: len(timing), phases: map[string]float64{}}
	var fp, fcp, load, rss, miss, reqs []float64
	nsteps := 0
	for _, r := range timing {
		if r.Error != "" {
			a.errs = append(a.errs, r.Error)
		}
		fp = append(fp, r.FP)
		fcp = append(fcp, r.FCP)
		load = append(load, r.LoadEvent)
		rss = append(rss, float64(r.PeakRSSKB)/1024)
		miss = append(miss, float64(r.Server.Misses))
		reqs = append(reqs, float64(r.Server.Requests))
		nsteps = max(nsteps, len(r.Steps))
	}
	a.fp, a.fcp, a.load, a.rss, a.misses, a.reqs = median(fp), median(fcp), median(load), median(rss), median(miss), median(reqs)
	for i := 0; i < nsteps; i++ {
		var st aggStep
		var q, mc, pc, wl, im, ip []float64
		for _, r := range timing {
			if i >= len(r.Steps) {
				continue
			}
			s := r.Steps[i]
			st.name, st.do = s.Name, s.Do
			if s.Quiet >= 0 {
				q = append(q, s.Quiet)
			}
			if s.Capped {
				st.capped++
				if st.why == "" {
					st.why = s.CapWhy
				}
			}
			st.lat = append(st.lat, s.Lat...)
			mc = append(mc, s.MainCPU)
			pc = append(pc, s.ProcCPU)
			if s.Wall > 0 {
				wl = append(wl, s.Wall)
			}
			if s.IdleMain >= 0 && s.IdleProc >= 0 && (s.IdleMain > 0 || s.IdleProc > 0) {
				im = append(im, s.IdleMain)
				ip = append(ip, s.IdleProc)
			}
			if s.Skipped != "" {
				st.skipped = s.Skipped
			}
			if s.Error != "" {
				st.error = s.Error
			}
		}
		st.quiet = -1
		if len(q) > 0 {
			st.quiet = median(q)
		}
		st.main, st.proc = median(mc), median(pc)
		st.wall, st.idleMain, st.idleProc = median(wl), median(im), median(ip)
		a.steps = append(a.steps, st)
	}
	if len(inst) > 0 {
		r := inst[0]
		a.files = r.Files
		a.spans = r.Spans
		a.spanPh = map[string]float64{}
		for i, s := range r.Steps {
			for k, v := range s.Phases {
				a.phases[k] += v
			}
			for k, v := range s.SpanPhases {
				a.spanPh[k] += v
			}
			if s.ProfCoverage > 0 {
				a.cover = append(a.cover, s.ProfCoverage)
			}
			a.trunc = max(a.trunc, s.ProfTruncated)
			if i < len(a.steps) {
				a.steps[i].phases = s.Phases
				a.steps[i].spanPh = s.SpanPhases
			}
		}
	}
	return a
}

func fmtMS(v float64) string {
	switch {
	case v < 0 || math.IsNaN(v):
		return "–"
	case v >= 10000:
		return fmt.Sprintf("%.1f s", v/1000)
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	default:
		return fmt.Sprintf("%.1f", v)
	}
}

// quietRatio is ratio for quiet times: below 50 ms Chromium is quiet at
// once and a ratio means nothing; ours is shown as far slower or equal.
func quietRatio(a, b float64) string {
	if b >= 0 && b < 50 && a >= 0 {
		if a > 500 {
			return "**≫**"
		}
		return "≈"
	}
	return ratio(a, b)
}

func fmtRate(v float64) string {
	if v < 0 || math.IsNaN(v) {
		return "–"
	}
	return fmt.Sprintf("%.0f", v)
}

func ratio(a, b float64) string {
	if a < 0 || b <= 0 || math.IsNaN(a) || math.IsNaN(b) {
		return "–"
	}
	r := a / b
	if r >= 10 {
		return fmt.Sprintf("**%.0f×**", r)
	}
	if r >= 2 {
		return fmt.Sprintf("**%.1f×**", r)
	}
	return fmt.Sprintf("%.2f×", r)
}

func sumQuiet(a *agg) float64 {
	t := 0.0
	for _, s := range a.steps {
		if s.quiet > 0 {
			t += s.quiet
		}
	}
	return t
}

func sumCPU(a *agg) (float64, float64) {
	m, p := 0.0, 0.0
	for _, s := range a.steps {
		m += s.main
		p += s.proc
	}
	return m, p
}

func capMark(s aggStep) string {
	if s.capped > 0 {
		return " (cap)"
	}
	return ""
}

// WriteScoreboard writes RunDir/scoreboard.md and Root/scoreboard.md.
func WriteScoreboard(c *Config, res *Results) error {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("# perfbench scoreboard\n\n")
	w("Run %s on %s, commit %s, Chromium %s. Runs per browser: %d (run 0 instrumented, the others give the timings: medians). ",
		res.Started.Format("2006-01-02 15:04"), res.Host, orDash(res.Commit), orDash(chromeVersion(c, res)), c.Runs)
	var loads []float64
	for _, sr := range res.Scenarios {
		for _, r := range sr.Runs {
			if r.HostLoad > 0 {
				loads = append(loads, r.HostLoad)
			}
		}
	}
	if len(loads) > 0 {
		sort.Float64s(loads)
		w("Host 1-min load average at run start: median %.1f, max %.1f (runs wait while it is above %.1f). ", median(loads), loads[len(loads)-1], defaultMaxLoad())
	}
	w("Raw results, profiles and traces: `%s` (results.json; per scenario: `<browser>-<run>.json`, `ours-cpu-0-stepNN.pprof` (go tool pprof), `chromium-trace-0.json.gz` (Perfetto / DevTools)).\n\n", c.RunDir)
	w("Times in ms unless marked. ratio = ours / Chromium (> 1: we are slower). quiet = time from the step's start until the first 1 s window with no network and ≤ 250 ms main-thread work, POST beacons, blob: and data: URLs ignored, an open request stops counting after 10 s (listed as expired in the run JSON) (cap %s; [not quiet: ...] says what kept it busy). Chromium runs without site isolation (one renderer for the page and its iframes, like ours). idle ms/s = CPU per second over the 2 s after quiet (background animations and timers). Latency = input dispatch to the end of the next frame (rAF + task). CPU until quiet (load steps) or the end of the step. Memory: ours = peak RSS of the child process; Chromium = peak sum of PSS over all its processes.\n\n", fmtMS(float64(defaultCap(c))))
	w("Re-run one scenario: `go run ./cmd/perfbench -filter '^amazon-search$'`; compare two builds of ours: `-browsers ours -baseline %s`.\n\n", filepath.Join(c.Root, "runs", "<date>"))

	var base *Results
	if c.Baseline != "" {
		base = loadResults(c.Baseline)
	}
	var named, pages []ScenarioResult
	for _, sr := range res.Scenarios {
		if _, ok := Scenarios[sr.Scenario]; ok {
			named = append(named, sr)
		} else {
			pages = append(pages, sr)
		}
	}
	for _, sr := range named {
		writeScenarioDetail(&b, sr, base, true)
	}
	if len(pages) > 0 {
		w("## Recorded pages: summary\n\n")
		w("| page | cat | load-quiet ours | Chr | ratio | main CPU ours | Chr | ratio | proc CPU ours | Chr | ratio | FCP ours | Chr | mem MB ours | Chr | idle main ms/s ours | Chr | idle proc ms/s ours | Chr | scroll p95 ours | Chr | hover p50 ours | Chr | click p50 ours | Chr | type p50 ours | Chr | misses o/c |\n")
		w("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		for _, sr := range pages {
			o, ch := aggregate(sr.Runs, "ours"), aggregate(sr.Runs, "chromium")
			if sr.Error != "" || o == nil || ch == nil {
				w("| %s | %s | %s |\n", sr.Scenario, sr.Category, orDash(sr.Error))
				continue
			}
			if failed := allFailed(sr.Runs, "ours"); failed != "" {
				w("| %s | %s | ours failed in every run: %s |\n", sr.Scenario, sr.Category, mdEscape(trunc(failed, 120)))
				continue
			}
			ls := func(a *agg, i int) aggStep {
				if i < len(a.steps) {
					return a.steps[i]
				}
				return aggStep{quiet: -1, idleMain: -1, idleProc: -1}
			}
			lo, lc := ls(o, 0), ls(ch, 0)
			lat := func(a *agg, do string, p float64) float64 {
				for _, s := range a.steps {
					if s.do == do || do == "click" && s.do == "clicktext" {
						return percentile(s.lat, p)
					}
				}
				return -1
			}
			w("| %s | %s | %s%s | %s%s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %.0f | %.0f | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %.0f/%.0f |\n",
				sr.Scenario, sr.Category, fmtMS(lo.quiet), capMark(lo), fmtMS(lc.quiet), capMark(lc), ratio(lo.quiet, lc.quiet),
				fmtMS(lo.main), fmtMS(lc.main), ratio(lo.main, lc.main), fmtMS(lo.proc), fmtMS(lc.proc), ratio(lo.proc, lc.proc),
				fmtMS(o.fcp), fmtMS(ch.fcp), o.rss, ch.rss,
				fmtRate(lo.idleMain), fmtRate(lc.idleMain), fmtRate(lo.idleProc), fmtRate(lc.idleProc),
				fmtMS(lat(o, "wheel", 95)), fmtMS(lat(ch, "wheel", 95)), fmtMS(lat(o, "hover", 50)), fmtMS(lat(ch, "hover", 50)),
				fmtMS(lat(o, "click", 50)), fmtMS(lat(ch, "click", 50)), fmtMS(lat(o, "type", 50)), fmtMS(lat(ch, "type", 50)),
				o.misses, ch.misses)
		}
		w("\n")
		writePhaseTotals(&b, pages)
		if base != nil {
			writeBaseline(&b, res, base)
		}
		w("## Recorded pages: per-phase CPU of the load step (instrumented run, ms)\n\n")
		w("%s", "| page | "+strings.Join(phaseHeaders(), " | ")+" |\n|---|"+strings.Repeat("---|", len(Phases))+"\n")
		for _, sr := range pages {
			o, ch := aggregate(sr.Runs, "ours"), aggregate(sr.Runs, "chromium")
			if o == nil || ch == nil || len(o.steps) == 0 || len(ch.steps) == 0 {
				continue
			}
			w("| %s |", sr.Scenario)
			for _, p := range Phases {
				w(" %s / %s |", fmtMS(o.steps[0].phases[p]), fmtMS(ch.steps[0].phases[p]))
			}
			w("\n")
		}
		w("\n(each cell: ours / Chromium)\n\n")
		writePageRuntime(&b, pages)
	}
	if len(res.Bench) > 0 {
		writeBench(&b, res.Bench)
	}
	w("## Method notes\n\n%s\n", methodNotes)
	out := []byte(b.String())
	if err := os.WriteFile(filepath.Join(c.RunDir, "scoreboard.md"), out, 0o644); err != nil {
		return err
	}
	if c.Baseline == "" || true {
		os.WriteFile(filepath.Join(c.Root, "scoreboard.md"), out, 0o644)
	}
	return nil
}

func defaultCap(c *Config) float64 {
	if c.Cap > 0 {
		return float64(c.Cap.Milliseconds())
	}
	return float64(defaultRunOpts().Cap.Milliseconds())
}

func phaseHeaders() []string {
	var h []string
	for _, p := range Phases {
		h = append(h, p)
	}
	return h
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

func chromeVersion(c *Config, res *Results) string {
	if b, err := os.ReadFile(filepath.Join(c.RunDir, "chrome-version.txt")); err == nil {
		return strings.TrimSpace(string(b))
	}
	for _, sr := range res.Scenarios {
		for _, r := range sr.Runs {
			if r.Browser == "chromium" && r.Version != "" {
				return r.Version
			}
		}
	}
	return ""
}

func writeScenarioDetail(b *strings.Builder, sr ScenarioResult, base *Results, flagship bool) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	w("## Scenario %s\n\n", sr.Scenario)
	if sr.Error != "" {
		w("Not run: %s\n\n", sr.Error)
		return
	}
	o, ch := aggregate(sr.Runs, "ours"), aggregate(sr.Runs, "chromium")
	if o == nil && ch == nil {
		w("No results.\n\n")
		return
	}
	if o == nil {
		o = &agg{}
	}
	if ch == nil {
		ch = &agg{}
	}
	var bo *agg
	if base != nil {
		for _, bs := range base.Scenarios {
			if bs.Scenario == sr.Scenario {
				bo = aggregate(bs.Runs, "ours")
			}
		}
	}
	for _, e := range o.errs {
		w("- ours error: %s\n", e)
	}
	for _, e := range ch.errs {
		w("- Chromium error: %s\n", e)
	}
	w("\n| step | quiet ours | Chr | ratio | latency p50 ours | Chr | p95 ours | Chr | n | main CPU ours | Chr | ratio | proc CPU ours | Chr | ratio |")
	if bo != nil {
		w(" quiet base | main CPU base |")
	}
	w("\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|")
	if bo != nil {
		w("---|---|")
	}
	w("\n")
	n := max(len(o.steps), len(ch.steps))
	for i := 0; i < n; i++ {
		so, sc := aggStep{quiet: -1}, aggStep{quiet: -1}
		if i < len(o.steps) {
			so = o.steps[i]
		}
		if i < len(ch.steps) {
			sc = ch.steps[i]
		}
		name := so.name
		if name == "" {
			name = sc.name
		}
		note := ""
		if so.skipped != "" || so.error != "" {
			note += " (ours: " + strings.TrimSpace(so.skipped+" "+so.error) + ")"
		}
		if sc.skipped != "" || sc.error != "" {
			note += " (Chr: " + strings.TrimSpace(sc.skipped+" "+sc.error) + ")"
		}
		if so.why != "" {
			note += " [ours not quiet: " + so.why + "]"
		}
		if sc.why != "" {
			note += " [Chr not quiet: " + sc.why + "]"
		}
		w("| %s%s | %s%s | %s%s | %s | %s | %s | %s | %s | %d/%d | %s | %s | %s | %s | %s | %s |", name, note,
			fmtMS(so.quiet), capMark(so), fmtMS(sc.quiet), capMark(sc), quietRatio(so.quiet, sc.quiet),
			fmtMS(percentile(so.lat, 50)), fmtMS(percentile(sc.lat, 50)), fmtMS(percentile(so.lat, 95)), fmtMS(percentile(sc.lat, 95)),
			len(so.lat), len(sc.lat),
			fmtMS(so.main), fmtMS(sc.main), ratio(so.main, sc.main), fmtMS(so.proc), fmtMS(sc.proc), ratio(so.proc, sc.proc))
		if bo != nil {
			bq, bm := -1.0, -1.0
			for _, bst := range bo.steps {
				if bst.name == name {
					bq, bm = bst.quiet, bst.main
					break
				}
			}
			w(" %s | %s |", fmtMS(bq), fmtMS(bm))
		}
		w("\n")
	}
	om, op := sumCPU(o)
	cm, cp := sumCPU(ch)
	w("| **total** | %s | %s | %s | | | | | | %s | %s | %s | %s | %s | %s |\n\n", fmtMS(sumQuiet(o)), fmtMS(sumQuiet(ch)), ratio(sumQuiet(o), sumQuiet(ch)),
		fmtMS(om), fmtMS(cm), ratio(om, cm), fmtMS(op), fmtMS(cp), ratio(op, cp))
	w("First load: FP %s / %s, FCP %s / %s, load event %s / %s (ours / Chromium). Peak memory: ours %.0f MB RSS, Chromium %.0f MB PSS. Requests ours %.0f (%.0f not in archive), Chromium %.0f (%.0f).\n\n",
		fmtMS(o.fp), fmtMS(ch.fp), fmtMS(o.fcp), fmtMS(ch.fcp), fmtMS(o.load), fmtMS(ch.load), o.rss, ch.rss, o.reqs, o.misses, ch.reqs, ch.misses)
	w("CPU rates (ms of CPU per s of wall time; median over runs). \"step\" is the step until quiet; \"idle\" is the %s window after quiet (or after the cap): the background cost of the page (Chromium ticks animations too).\n\n", defaultRunOpts().IdleWindow)
	w("| step | main ms/s ours | Chr | proc ms/s ours | Chr | idle main ms/s ours | Chr | idle proc ms/s ours | Chr |\n|---|---|---|---|---|---|---|---|---|\n")
	rate := func(cpu, wall float64) float64 {
		if wall <= 0 || cpu < 0 {
			return -1
		}
		return cpu / wall * 1000
	}
	for i := 0; i < n; i++ {
		so, sc := aggStep{quiet: -1, idleMain: -1, idleProc: -1}, aggStep{quiet: -1, idleMain: -1, idleProc: -1}
		if i < len(o.steps) {
			so = o.steps[i]
		}
		if i < len(ch.steps) {
			sc = ch.steps[i]
		}
		name := so.name
		if name == "" {
			name = sc.name
		}
		w("| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", name,
			fmtRate(rate(so.main, so.wall)), fmtRate(rate(sc.main, sc.wall)), fmtRate(rate(so.proc, so.wall)), fmtRate(rate(sc.proc, sc.wall)),
			fmtRate(so.idleMain), fmtRate(sc.idleMain), fmtRate(so.idleProc), fmtRate(sc.idleProc))
	}
	w("\n")
	writeRuntimeTable(b, sr.Runs)
	w("CPU by phase, all steps (instrumented run, ms):\n\n| phase | ours | Chromium | ratio |\n|---|---|---|---|\n")
	for _, p := range Phases {
		w("| %s | %s | %s | %s |\n", p, fmtMS(o.phases[p]), fmtMS(ch.phases[p]), ratio(o.phases[p], ch.phases[p]))
	}
	w("%s", "\nPer step (ours / Chromium):\n\n| step | "+strings.Join(phaseHeaders(), " | ")+" |\n|---|"+strings.Repeat("---|", len(Phases))+"\n")
	for i := 0; i < n; i++ {
		var po, pc map[string]float64
		name := ""
		if i < len(o.steps) {
			po, name = o.steps[i].phases, o.steps[i].name
		}
		if i < len(ch.steps) {
			pc = ch.steps[i].phases
			if name == "" {
				name = ch.steps[i].name
			}
		}
		w("| %s |", name)
		for _, p := range Phases {
			w(" %s / %s |", fmtMS(po[p]), fmtMS(pc[p]))
		}
		w("\n")
	}
	if len(o.spans) > 0 {
		type kv struct {
			k string
			v float64
		}
		var l []kv
		for k, v := range o.spans {
			l = append(l, kv{k, v})
		}
		sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
		w("\nOurs, main-thread wall time by engine span (exclusive, instrumented run): ")
		for i, e := range l {
			if i >= 12 {
				break
			}
			w("%s %s; ", e.k, fmtMS(e.v))
		}
		w("\n")
	}
	if len(o.spanPh) > 0 {
		type kv struct {
			k string
			v float64
		}
		var l []kv
		tot := 0.0
		for k, v := range o.spanPh {
			l = append(l, kv{k, v})
			tot += v
		}
		sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
		w("\nOurs, CPU by event-loop task and phase (instrumented run, all steps; the task is the engine span the loop was in when sampled, \"-\" off the loop: GC workers, decoders, raster helpers). \"script / style\" and \"script / layout\" are style and layout forced synchronously by script (geometry reads):\n\n| task / phase | ms | share |\n|---|---|---|\n")
		for i, e := range l {
			if i >= 15 {
				break
			}
			w("| %s | %s | %.0f%% |\n", strings.Replace(e.k, "/", " / ", 1), fmtMS(e.v), 100*e.v/max(tot, 1))
		}
	}
	if len(o.spanPh) > 0 {
		w("\nOurs, top tasks / phases per step (instrumented run, ms):\n\n| step | CPU | top entries |\n|---|---|---|\n")
		for _, st := range o.steps {
			if len(st.spanPh) == 0 {
				continue
			}
			type kv struct {
				k string
				v float64
			}
			var l []kv
			tot := 0.0
			for k, v := range st.spanPh {
				l = append(l, kv{k, v})
				tot += v
			}
			sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
			var parts []string
			for i, e := range l {
				if i >= 5 {
					break
				}
				parts = append(parts, fmt.Sprintf("%s %s (%.0f%%)", strings.Replace(e.k, "/", " / ", 1), fmtMS(e.v), 100*e.v/max(tot, 1)))
			}
			w("| %s | %s | %s |\n", st.name, fmtMS(tot), strings.Join(parts, "; "))
		}
	}
	if len(o.cover) > 0 {
		w("\nOurs' CPU profiles sampled %.0f%% of the measured process CPU (median per step); phases are scaled to it. Deepest stacks: %.0f%% of samples hit the profiler's 64-frame limit (attributed by their task when no frame classifies).\n", 100*median(o.cover), 100*o.trunc)
	}
	if len(o.files)+len(ch.files) > 0 {
		w("\nProfiles: %s\n", strings.Join(append(append([]string{}, o.files...), ch.files...), ", "))
	}
	w("\n")
}

func writePhaseTotals(b *strings.Builder, pages []ScenarioResult) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	to, tc := map[string]float64{}, map[string]float64{}
	type gap struct {
		page string
		d    float64
	}
	gaps := map[string][]gap{}
	np := 0
	for _, sr := range pages {
		o, ch := aggregate(sr.Runs, "ours"), aggregate(sr.Runs, "chromium")
		if o == nil || ch == nil || len(o.phases) == 0 || len(ch.phases) == 0 {
			continue
		}
		np++
		for _, p := range Phases {
			to[p] += o.phases[p]
			tc[p] += ch.phases[p]
			gaps[p] = append(gaps[p], gap{sr.Scenario, o.phases[p] - ch.phases[p]})
		}
	}
	if np == 0 {
		return
	}
	w("## Recorded pages: CPU by phase, summed over %d pages (all steps, instrumented run)\n\n| phase | ours ms | Chromium ms | ratio | ours − Chr | largest gaps (ms) |\n|---|---|---|---|---|---|\n", np)
	so, sc := 0.0, 0.0
	for _, p := range Phases {
		g := gaps[p]
		sort.Slice(g, func(i, j int) bool { return g[i].d > g[j].d })
		var top []string
		for i := 0; i < len(g) && i < 4; i++ {
			if g[i].d > 0 {
				top = append(top, fmt.Sprintf("%s +%.0f", g[i].page, g[i].d))
			}
		}
		w("| %s | %.0f | %.0f | %s | %+.0f | %s |\n", p, to[p], tc[p], ratio(to[p], tc[p]), to[p]-tc[p], strings.Join(top, ", "))
		so += to[p]
		sc += tc[p]
	}
	w("| **total** | %.0f | %.0f | %s | %+.0f | |\n\n", so, sc, ratio(so, sc), so-sc)
}

// LoadResults reads dir/results.json (or dir itself if it is a file).
func LoadResults(dir string) (*Results, error) {
	r := loadResults(dir)
	if r == nil {
		return nil, fmt.Errorf("no readable results.json in %s", dir)
	}
	return r, nil
}

func loadResults(dir string) *Results {
	p := dir
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		p = filepath.Join(dir, "results.json")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var r Results
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

func writeBaseline(b *strings.Builder, res, base *Results) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	w("## Ours vs baseline (%s, commit %s)\n\n| scenario | quiet base | now | ratio | main CPU base | now | ratio | proc CPU base | now | ratio |\n|---|---|---|---|---|---|---|---|---|---|\n",
		base.Started.Format("2006-01-02 15:04"), orDash(base.Commit))
	for _, sr := range res.Scenarios {
		var bsr *ScenarioResult
		for i := range base.Scenarios {
			if base.Scenarios[i].Scenario == sr.Scenario {
				bsr = &base.Scenarios[i]
			}
		}
		if bsr == nil {
			continue
		}
		n, o := aggregate(sr.Runs, "ours"), aggregate(bsr.Runs, "ours")
		if n == nil || o == nil {
			continue
		}
		nm, np := sumCPU(n)
		om, op := sumCPU(o)
		w("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", sr.Scenario, fmtMS(sumQuiet(o)), fmtMS(sumQuiet(n)), ratio(sumQuiet(n), sumQuiet(o)),
			fmtMS(om), fmtMS(nm), ratio(nm, om), fmtMS(op), fmtMS(np), ratio(np, op))
	}
	w("\n")
}

const methodNotes = `- Replay: every response comes from a local archive (recorded once from the live site with Chromium, then gaps filled by our engine), over HTTPS with a local CA, the same bytes to both browsers. Misses are answered 404 and counted (misses o/c). Query strings that differ (cache busters, request ids) are matched to the recorded URL with the same host and path and the most shared parameters.
- Determinism: Math.random is a fixed-seed PRNG and Date starts at a fixed instant in every replayed document; CSP headers are dropped so that this script runs.
- Both browsers: 1280×800, DPR 1, scrollbars hidden, fresh profile per run, Chrome-like User-Agent (ours too, so pages take the same code paths).
- Chromium main-thread CPU is Performance.getMetrics TaskDuration (thread time); ours is the event-loop thread's schedstat time (the loop goroutine is locked to its thread). Process CPU: ours the child's getrusage, Chromium the sum over all its processes (/proc).
- Phases: ours from a CPU profile per step (every sample attributed by its innermost classified frame: browser/html → html_parse, js/syntax and the bytecode compiler → script_compile, js and webapi → script_exec, css/style/anim → style, layout → layout (paint*.go → paint), gfx/svg/canvas → paint, imagecodec → image_decode, net/http/crypto/netload/brotli/zstd → network, runtime GC workers and assists → gc). Chromium from a DevTools trace (self time of trace events mapped by name, scaled to thread time; the network service process counts as network). Chromium's GPU/compositor/raster threads count under paint; its JIT compilers under script_compile.
- Ours runs in a child process of perfbench (no harness work in its process apart from the console result channel and a 50 ms sampler).`

// allFailed returns the first error if every run of browser ended without
// step results (child crashed, hung or timed out), else "".
func allFailed(runs []RunResult, browser string) string {
	first := ""
	for _, r := range runs {
		if r.Browser != browser {
			continue
		}
		if len(r.Steps) > 0 || r.Error == "" {
			return ""
		}
		if first == "" {
			first = r.Error
			if strings.Contains(first, "goroutine") || strings.Contains(first, "runtime.") {
				first = "hung (goroutine dump in ours-stderr-N.txt)"
			}
		}
	}
	return first
}

func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.Join(strings.Fields(s), " ")
}

// writeRuntimeTable writes ours' Go runtime activity per step (median over
// the timing runs): allocation, GC CPU and its split, GC cycles and live
// heap; then the per-run totals and, from the instrumented run, the
// event-loop CPU spent in the allocator.
func writeRuntimeTable(b *strings.Builder, runs []RunResult) {
	type acc struct{ alloc, objs, gc, assist, ded, idle, pause, cyc, live []float64 }
	var names []string
	by := map[string]*acc{}
	var tot acc // per timing run
	var settled, stw []float64
	var mainAlloc, mainCPU float64
	for _, r := range runs {
		if r.Browser != "ours" {
			continue
		}
		if r.Instrumented {
			for _, st := range r.Steps {
				mainAlloc += st.MainAlloc
				mainCPU += st.MainCPU
			}
			continue
		}
		var t StepRuntime
		for _, st := range r.Steps {
			if st.Runtime == nil {
				continue
			}
			a := by[st.Name]
			if a == nil {
				a = &acc{}
				by[st.Name] = a
				names = append(names, st.Name)
			}
			rt := st.Runtime
			a.alloc = append(a.alloc, rt.AllocMB)
			a.objs = append(a.objs, rt.AllocObjs)
			a.gc = append(a.gc, rt.GCCPU)
			a.assist = append(a.assist, rt.Assist)
			a.ded = append(a.ded, rt.Dedicated)
			a.idle = append(a.idle, rt.Idle)
			a.pause = append(a.pause, rt.Pause)
			a.cyc = append(a.cyc, float64(rt.GCCycles))
			a.live = append(a.live, rt.LiveMB)
			t.AllocMB += rt.AllocMB
			t.AllocObjs += rt.AllocObjs
			t.GCCPU += rt.GCCPU
			t.Assist += rt.Assist
			t.Dedicated += rt.Dedicated
			t.Idle += rt.Idle
			t.Pause += rt.Pause
			t.GCCycles += rt.GCCycles
			t.LiveMB = max(t.LiveMB, rt.LiveMB)
		}
		tot.alloc = append(tot.alloc, t.AllocMB)
		tot.objs = append(tot.objs, t.AllocObjs)
		tot.gc = append(tot.gc, t.GCCPU)
		tot.assist = append(tot.assist, t.Assist)
		tot.ded = append(tot.ded, t.Dedicated)
		tot.idle = append(tot.idle, t.Idle)
		tot.pause = append(tot.pause, t.Pause)
		tot.cyc = append(tot.cyc, float64(t.GCCycles))
		tot.live = append(tot.live, t.LiveMB)
		if r.SettledRSSKB > 0 {
			settled = append(settled, float64(r.SettledRSSKB)/1024)
		}
		stw = append(stw, r.MaxSTWms)
	}
	if len(names) == 0 {
		return
	}
	fmt.Fprintf(b, "Ours, Go runtime per step (median of the timing runs). GC CPU counts all threads: assist (allocating goroutines, the main thread among them), dedicated and idle-priority background mark workers (idle: spare CPU only), pauses:\n\n")
	fmt.Fprintf(b, "| step | allocated MB | objects M | GC CPU ms | assist | dedicated | idle | pause | GC cycles | live heap MB |\n|---|---|---|---|---|---|---|---|---|---|\n")
	row := func(n string, a *acc, live string) {
		fmt.Fprintf(b, "| %s | %.0f | %.2f | %s | %s | %s | %s | %s | %.0f | %s |\n", n, median(a.alloc), median(a.objs), fmtMS(median(a.gc)),
			fmtMS(median(a.assist)), fmtMS(median(a.ded)), fmtMS(median(a.idle)), fmtMS(median(a.pause)), median(a.cyc), live)
	}
	for _, n := range names {
		a := by[n]
		row(n, a, fmt.Sprintf("%.0f", median(a.live)))
	}
	row("**run (median of run totals)**", &tot, fmt.Sprintf("max %.0f", median(tot.live)))
	fmt.Fprintf(b, "\n")
	var notes []string
	if len(stw) > 0 {
		notes = append(notes, fmt.Sprintf("longest stop-the-world pause %.2f ms (median over runs)", median(stw)))
	}
	if len(settled) > 0 {
		notes = append(notes, fmt.Sprintf("resident size %v after the last step %.0f MB", settleWait, median(settled)))
	}
	if mainAlloc > 0 {
		notes = append(notes, fmt.Sprintf("event-loop CPU in the allocator (mallocgc, instrumented run, booked under the phases above) %s of %s main CPU (%.1f%%)",
			fmtMS(mainAlloc), fmtMS(mainCPU), 100*mainAlloc/max(mainCPU, 1)))
	}
	if len(notes) > 0 {
		fmt.Fprintf(b, "%s.\n\n", strings.Join(notes, "; "))
	}
}

// writePageRuntime writes ours' Go runtime activity per recorded page:
// the median over the timing runs of each run's totals (allocation, GC
// CPU and its split, cycles), the largest live heap, the longest
// stop-the-world pause, peak and settled resident size, and the
// instrumented run's event-loop CPU in the allocator.
func writePageRuntime(b *strings.Builder, pages []ScenarioResult) {
	head := false
	for _, sr := range pages {
		var alloc, objs, gc, assist, ded, idle, pause, cyc, live, stw, peak, settled []float64
		var mainAlloc, mainCPU float64
		for _, r := range sr.Runs {
			if r.Browser != "ours" {
				continue
			}
			if r.Instrumented {
				for _, st := range r.Steps {
					mainAlloc += st.MainAlloc
					mainCPU += st.MainCPU
				}
				continue
			}
			var t StepRuntime
			n := 0
			for _, st := range r.Steps {
				if rt := st.Runtime; rt != nil {
					n++
					t.AllocMB += rt.AllocMB
					t.AllocObjs += rt.AllocObjs
					t.GCCPU += rt.GCCPU
					t.Assist += rt.Assist
					t.Dedicated += rt.Dedicated
					t.Idle += rt.Idle
					t.Pause += rt.Pause
					t.GCCycles += rt.GCCycles
					t.LiveMB = max(t.LiveMB, rt.LiveMB)
				}
			}
			if n == 0 {
				continue
			}
			alloc, objs, gc = append(alloc, t.AllocMB), append(objs, t.AllocObjs), append(gc, t.GCCPU)
			assist, ded, idle, pause = append(assist, t.Assist), append(ded, t.Dedicated), append(idle, t.Idle), append(pause, t.Pause)
			cyc, live, stw = append(cyc, float64(t.GCCycles)), append(live, t.LiveMB), append(stw, r.MaxSTWms)
			peak, settled = append(peak, float64(r.PeakRSSKB)/1024), append(settled, float64(r.SettledRSSKB)/1024)
		}
		if len(alloc) == 0 {
			continue
		}
		if !head {
			head = true
			fmt.Fprintf(b, "## Recorded pages: ours' Go runtime per run (median of the timing runs' totals; GC CPU on all threads: assist, dedicated and idle-priority mark workers, pauses; settled: resident size %v after the last step; alloc share: event-loop CPU in mallocgc, instrumented run)\n\n", settleWait)
			fmt.Fprintf(b, "| page | allocated MB | objects M | GC CPU ms | assist | dedicated | idle | pause | GC cycles | max live MB | longest STW ms | peak RSS MB | settled RSS MB | alloc share |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		}
		share := "–"
		if mainAlloc > 0 && mainCPU > 0 {
			share = fmt.Sprintf("%.1f%%", 100*mainAlloc/mainCPU)
		}
		fmt.Fprintf(b, "| %s | %.0f | %.2f | %s | %s | %s | %s | %s | %.0f | %.0f | %.2f | %.0f | %.0f | %s |\n", sr.Scenario, median(alloc), median(objs), fmtMS(median(gc)),
			fmtMS(median(assist)), fmtMS(median(ded)), fmtMS(median(idle)), fmtMS(median(pause)), median(cyc), median(live), median(stw), median(peak), median(settled), share)
	}
	if head {
		fmt.Fprintf(b, "\n")
	}
}

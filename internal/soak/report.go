//go:build linux

package soak

import (
	"bufio"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Summary is the digest of a run (summary.json).
type Summary struct {
	Samples  int     `json:"samples"`
	Hours    float64 `json:"hours"`
	MaxTabs  int     `json:"max_tabs"`
	Baseline Point   `json:"baseline"`
	Peak     Point   `json:"peak"` // the sample with the largest PSS
	End      Point   `json:"end"`  // last sample of the session proper
	// Close-all check: right after closing, +1 min, +5 min, at the end
	// of the watch, and after a forced collection + FreeOSMemory.
	Closed, Closed1m, Closed5m, ClosedEnd, Forced *Point `json:",omitempty"`

	GCCycles       int64   `json:"gc_cycles"`
	GCPauseP99Max  float64 `json:"gc_pause_p99_max_ms"` // worst per-sample p99
	GCPauseMax     float64 `json:"gc_pause_max_ms"`
	GCFrac         float64 `json:"gc_cpu_fraction"`         // GC CPU / process CPU over the session
	GCFracBusy     float64 `json:"gc_cpu_fraction_no_idle"` // the same without the idle-P mark workers (CPU nobody else wanted)
	AllocGB        float64 `json:"alloc_gb"`
	Discards       int     `json:"discards"`
	Restores       int     `json:"restores"`
	GovStops       int     `json:"governor_stops"`
	IdleCPU        float64 `json:"idle_cpu_pct"` // process CPU during idle phases, % of one core
	IdleTabs       float64 `json:"idle_tabs"`    // mean open tabs then
	HeapSlopeMBh   float64 `json:"heap_slope_mb_per_h"`
	ProbeFirst     Probe   `json:"probe_first"`
	ProbeLast      Probe   `json:"probe_last"`
	WheelP95Median float64 `json:"wheel_p95_median_ms"`
	LatMisses      int     `json:"lat_misses"`
}

// Point is the memory picture at one sample.
type Point struct {
	T                   float64 `json:"t_min"`
	Tabs                int     `json:"tabs"`
	RSSMB, PSSMB        float64
	HeapLiveMB, HeapMB  float64 // live heap; heap objects
	TotalRTMB           float64 // memory mapped by the Go runtime
	Goroutines          int64
	Threads, FDs        int
	PagesLive, DocsLive int64
}

// Probe is a latency probe reading.
type Probe struct {
	T        float64 `json:"t_min"`
	WheelP50 float64 `json:"wheel_p50_ms"`
	WheelP95 float64 `json:"wheel_p95_ms"`
	KeyP50   float64 `json:"key_p50_ms"`
	FrameP95 float64 `json:"frame_p95_ms"`
}

func point(x Sample) Point {
	mb := func(v int64) float64 { return math.Round(float64(v)/(1<<20)*10) / 10 }
	return Point{T: math.Round(x.T/6) / 10, Tabs: x.Tabs, RSSMB: mb(x.RSS), PSSMB: mb(x.PSS), HeapLiveMB: mb(x.HeapLive), HeapMB: mb(x.HeapObjects),
		TotalRTMB: mb(x.TotalRT), Goroutines: x.Goroutines, Threads: x.Threads, FDs: x.FDs, PagesLive: x.PagesLive, DocsLive: x.DocsLive}
}

// LoadSamples reads dir/samples.jsonl.
func LoadSamples(dir string) ([]Sample, error) {
	f, err := os.Open(filepath.Join(dir, "samples.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Sample
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var x Sample
		if json.Unmarshal(sc.Bytes(), &x) == nil {
			out = append(out, x)
		}
	}
	return out, sc.Err()
}

// Summarize digests the samples.
func Summarize(xs []Sample) Summary {
	var s Summary
	s.Samples = len(xs)
	if len(xs) == 0 {
		return s
	}
	s.Hours = xs[len(xs)-1].T / 3600
	var gc, gcIdle, cpu, idleCPU, idleT, idleTabs float64
	var idleN int
	var closedAt = -1.0
	var wheel95 []float64
	var ht, hv []float64
	for i, x := range xs {
		s.MaxTabs = max(s.MaxTabs, x.Tabs)
		if x.Phase == "baseline" && s.Baseline.T == 0 {
			s.Baseline = point(x)
		}
		if x.PSS > int64(s.Peak.PSSMB*(1<<20)) && x.Phase != "retain" {
			s.Peak = point(x)
		}
		switch x.Phase {
		case "end":
			s.End = point(x)
		case "close-all":
			p := point(x)
			if closedAt < 0 && i > 0 && xs[i-1].Phase == "close-all" && x.Tabs <= 1 {
				closedAt = x.T
				s.Closed = &p
			}
			if closedAt >= 0 {
				if s.Closed1m == nil && x.T-closedAt >= 60 {
					s.Closed1m = &p
				}
				if s.Closed5m == nil && x.T-closedAt >= 300 {
					s.Closed5m = &p
				}
				s.ClosedEnd = &p
			}
		case "closed-settled":
			p := point(x)
			s.ClosedEnd = &p
		case "forced-gc":
			if s.Forced == nil { // (the first one: later ones may count the retainer search)
				p := point(x)
				s.Forced = &p
			}
		case "idle":
			idleCPU += x.ProcCPU
			idleTabs += float64(x.Tabs)
			idleN++
			if i > 0 {
				idleT += x.T - xs[i-1].T
			}
		case "steady", "fill":
			ht = append(ht, x.T/3600)
			hv = append(hv, float64(x.HeapLive)/(1<<20))
		}
		s.GCPauseP99Max = max(s.GCPauseP99Max, x.GCPauseP99)
		s.GCPauseMax = max(s.GCPauseMax, x.GCPauseMax)
		gc += x.GCCPU
		gcIdle += x.GCIdleCPU
		cpu += x.ProcCPU
		s.AllocGB += x.AllocMB / 1024
		if x.WheelP95 > 0 {
			wheel95 = append(wheel95, x.WheelP95)
		}
		if x.ProbeWheelP50 > 0 {
			p := Probe{T: math.Round(x.T/6) / 10, WheelP50: x.ProbeWheelP50, WheelP95: x.ProbeWheelP95, KeyP50: x.ProbeKeyP50, FrameP95: x.ProbeFrameP95}
			if s.ProbeFirst.T == 0 {
				s.ProbeFirst = p
			}
			s.ProbeLast = p
		}
		s.LatMisses += x.LatMisses
	}
	last := xs[len(xs)-1]
	s.GCCycles = last.GCCycles - xs[0].GCCycles
	s.Discards, s.Restores, s.GovStops = last.Discards, last.Restores, last.GovStops
	if cpu > 0 {
		s.GCFrac = gc / cpu
		s.GCFracBusy = (gc - gcIdle) / cpu
	}
	if idleT > 0 {
		s.IdleCPU = idleCPU / idleT * 100
		s.IdleTabs = idleTabs / float64(idleN)
	}
	s.HeapSlopeMBh = slope(ht, hv)
	if len(wheel95) > 0 {
		sort.Float64s(wheel95)
		s.WheelP95Median = wheel95[len(wheel95)/2]
	}
	return s
}

// slope is the least-squares slope of y over x.
func slope(x, y []float64) float64 {
	n := float64(len(x))
	if n < 3 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
		sxx += x[i] * x[i]
		sxy += x[i] * y[i]
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / d
}

// chart is one small-multiple panel: up to four series on one axis.
type chart struct {
	ID, Title, Unit string
	Series          []series
}

type series struct {
	Name string
	Get  func(Sample) float64
}

func mbOf(f func(Sample) int64) func(Sample) float64 {
	return func(x Sample) float64 { return float64(f(x)) / (1 << 20) }
}

func charts(xs []Sample) []chart {
	cs := []chart{
		{"mem", "Process memory", "MB", []series{
			{"PSS", mbOf(func(x Sample) int64 { return x.PSS })},
			{"RSS", mbOf(func(x Sample) int64 { return x.RSS })},
			{"Go runtime mapped", mbOf(func(x Sample) int64 { return x.TotalRT })},
		}},
		{"heap", "Go heap", "MB", []series{
			{"Live heap", mbOf(func(x Sample) int64 { return x.HeapLive })},
			{"Heap goal", mbOf(func(x Sample) int64 { return x.HeapGoal })},
			{"Free + unused", mbOf(func(x Sample) int64 { return x.HeapFree + x.HeapUnused })},
			{"Stacks", mbOf(func(x Sample) int64 { return x.Stacks })},
		}},
		{"gcpause", "GC pauses (per sample)", "ms", []series{
			{"p50", func(x Sample) float64 { return x.GCPauseP50 }},
			{"p99", func(x Sample) float64 { return x.GCPauseP99 }},
			{"max", func(x Sample) float64 { return x.GCPauseMax }},
		}},
		{"cpu", "CPU per sample period", "% of a core", []series{
			{"Process", func(x Sample) float64 { return pct(x.ProcCPU, x.DT) }},
			{"GC", func(x Sample) float64 { return pct(x.GCCPU, x.DT) }},
		}},
		{"tabs", "Tabs", "count", []series{
			{"Open", func(x Sample) float64 { return float64(x.Tabs) }},
			{"Discarded", func(x Sample) float64 { return float64(x.Discarded) }},
			{"Pages alive", func(x Sample) float64 { return float64(x.PagesLive) }},
			{"Documents alive", func(x Sample) float64 { return float64(x.DocsLive) }},
		}},
		{"weight", "Tab weight (governor's view)", "MB", []series{
			{"All tabs", mbOf(func(x Sample) int64 { return x.TabWeight })},
			{"Heaviest tab", mbOf(func(x Sample) int64 { return x.MaxTabWeight })},
		}},
		{"res", "Goroutines, threads, fds", "count", []series{
			{"Goroutines", func(x Sample) float64 { return float64(x.Goroutines) }},
			{"Threads", func(x Sample) float64 { return float64(x.Threads) }},
			{"Open fds", func(x Sample) float64 { return float64(x.FDs) }},
		}},
		{"lat", "Input to frame (foreground tab)", "ms", []series{
			{"Wheel p95", func(x Sample) float64 { return x.WheelP95 }},
			{"Probe wheel p95", func(x Sample) float64 { return x.ProbeWheelP95 }},
			{"Key p95", func(x Sample) float64 { return x.KeyP95 }},
			{"Frame interval p95", func(x Sample) float64 { return x.FrameP95 }},
		}},
		{"http", "HTTP cache", "MB", []series{
			{"Memory", mbOf(func(x Sample) int64 { return x.HTTPMem })},
			{"Disk", mbOf(func(x Sample) int64 { return x.HTTPDisk })},
		}},
	}
	// the caches: the four largest at their peak, then the next four
	var names []string
	peak := map[string]int64{}
	for _, x := range xs {
		for k, v := range x.Caches {
			if v[0] > peak[k] {
				peak[k] = v[0]
			}
		}
	}
	for k, v := range peak {
		if v > 0 {
			names = append(names, k)
		}
	}
	sort.Slice(names, func(i, j int) bool { return peak[names[i]] > peak[names[j]] })
	for g := 0; g*4 < len(names) && g < 3; g++ {
		c := chart{ID: fmt.Sprintf("caches%d", g), Title: fmt.Sprintf("Caches (%d)", g+1), Unit: "MB"}
		for _, n := range names[g*4 : min(len(names), g*4+4)] {
			n := n
			c.Series = append(c.Series, series{n, func(x Sample) float64 { return float64(x.Caches[n][0]) / (1 << 20) }})
		}
		cs = append(cs, c)
	}
	return cs
}

// palette: the dataviz reference categorical slots 1-4, light surface
// (static SVG) and dark steps (HTML in dark mode).
var (
	seriesLight = []string{"#257de0", "#f47230", "#00b894", "#f2a600"}
	seriesDark  = []string{"#338ced", "#e76624", "#00a888", "#d28e05"}
)

const svgW, svgH, padL, padR, padT, padB = 640, 260, 56, 16, 16, 34

// svgChart renders c over xs; static picks inline colours (for .svg
// files) instead of CSS variables.
func svgChart(c chart, xs []Sample, static bool) string {
	var b strings.Builder
	tmax := xs[len(xs)-1].T / 60
	ymax := 0.0
	for _, s := range c.Series {
		for _, x := range xs {
			ymax = max(ymax, s.Get(x))
		}
	}
	ymax = niceCeil(ymax)
	px := func(t float64) float64 { return padL + t/math.Max(tmax, 1e-9)*(svgW-padL-padR) }
	py := func(v float64) float64 { return svgH - padB - v/math.Max(ymax, 1e-9)*(svgH-padT-padB) }
	ink, ink2, grid, bg := "var(--text-primary)", "var(--text-secondary)", "var(--grid)", "var(--surface-1)"
	if static {
		ink, ink2, grid, bg = "#191919", "#666666", "#e6e6e6", "#ffffff"
	}
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" font-family="system-ui,sans-serif" font-size="11" data-chart="%s">`, svgW, svgH+22, svgW, svgH+22, c.ID)
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" fill="%s"/>`, bg)
	for i := 0; i <= 4; i++ {
		v := ymax * float64(i) / 4
		y := py(v)
		fmt.Fprintf(&b, `<line x1="%d" x2="%d" y1="%.1f" y2="%.1f" stroke="%s" stroke-width="1"/>`, padL, svgW-padR, y, y, grid)
		fmt.Fprintf(&b, `<text x="%d" y="%.1f" text-anchor="end" fill="%s">%s</text>`, padL-6, y+4, ink2, fmtNum(v))
	}
	step := niceStep(tmax / 6)
	for t := 0.0; t <= tmax+1e-9; t += step {
		fmt.Fprintf(&b, `<text x="%.1f" y="%d" text-anchor="middle" fill="%s">%s</text>`, px(t), svgH-padB+16, ink2, fmtNum(t))
	}
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="end" fill="%s">minutes</text>`, svgW-padR, svgH-padB+30, ink2)
	fmt.Fprintf(&b, `<text x="%d" y="%d" fill="%s">%s</text>`, padL+4, padT-4, ink2, html.EscapeString(c.Unit))
	for i, s := range c.Series {
		col := fmt.Sprintf("var(--series-%d)", i+1)
		if static {
			col = seriesLight[i]
		}
		var pts []string
		for _, x := range xs {
			pts = append(pts, fmt.Sprintf("%.1f,%.1f", px(x.T/60), py(s.Get(x))))
		}
		fmt.Fprintf(&b, `<polyline fill="none" stroke="%s" stroke-width="2" stroke-linejoin="round" points="%s"/>`, col, strings.Join(pts, " "))
		// legend below the plot (text in text ink, a colour swatch beside it)
		lx := padL + i*150
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="12" height="4" rx="2" fill="%s"/><text x="%d" y="%d" fill="%s">%s</text>`,
			lx, svgH+10, col, lx+16, svgH+15, ink, html.EscapeString(s.Name))
	}
	if !static {
		fmt.Fprintf(&b, `<line class="xh" x1="0" x2="0" y1="%d" y2="%d" stroke="%s" stroke-width="1" visibility="hidden"/>`, padT, svgH-padB, ink2)
		fmt.Fprintf(&b, `<rect class="hit" x="%d" y="%d" width="%d" height="%d" fill="transparent"/>`, padL, padT, svgW-padL-padR, svgH-padT-padB)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func pct(cpu, dt float64) float64 {
	if dt <= 0 {
		return 0
	}
	return cpu / dt * 100
}

func niceCeil(v float64) float64 {
	if v <= 0 {
		return 1
	}
	e := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if m*e >= v {
			return m * e
		}
	}
	return 10 * e
}

func niceStep(v float64) float64 {
	if v <= 0 {
		return 1
	}
	e := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 5, 10} {
		if m*e >= v {
			return m * e
		}
	}
	return 10 * e
}

func fmtNum(v float64) string {
	switch {
	case v >= 100 || v == math.Trunc(v):
		return fmt.Sprintf("%.0f", v)
	case v >= 10:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// WriteReport writes summary.json, report.html and one static SVG per
// chart (chart-<id>.svg) from dir/samples.jsonl.
func WriteReport(dir string) error {
	xs, err := LoadSamples(dir)
	if err != nil {
		return err
	}
	// samples taken during the closing retainer search measure the
	// search (a heap dump parsed in memory), not the browser
	kept := xs[:0]
	for _, x := range xs {
		if x.Phase != "retain" {
			kept = append(kept, x)
		}
	}
	xs = kept
	if len(xs) < 2 {
		return fmt.Errorf("%d samples", len(xs))
	}
	sum := Summarize(xs)
	if err := writeJSONFile(filepath.Join(dir, "summary.json"), sum); err != nil {
		return err
	}
	cs := charts(xs)
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><head><meta charset="utf-8"><title>Soak run</title><style>
.viz-root{color-scheme:light;--surface-1:#fff;--text-primary:#191919;--text-secondary:#666;--grid:#e6e6e6;` + cssSeries(seriesLight) + `}
@media (prefers-color-scheme:dark){:root:where(:not([data-theme="light"])) .viz-root{color-scheme:dark;--surface-1:#191919;--text-primary:#efefef;--text-secondary:#9c9c9c;--grid:#333;` + cssSeries(seriesDark) + `}}
:root[data-theme="dark"] .viz-root{color-scheme:dark;--surface-1:#191919;--text-primary:#efefef;--text-secondary:#9c9c9c;--grid:#333;` + cssSeries(seriesDark) + `}
body{margin:0}.viz-root{background:var(--surface-1);color:var(--text-primary);font:14px system-ui,sans-serif;padding:16px}
.grid{display:flex;flex-wrap:wrap;gap:16px}.panel{position:relative}.panel h3{font-size:13px;font-weight:600;margin:4px 0}
.tip{position:absolute;pointer-events:none;background:var(--surface-1);border:1px solid var(--grid);padding:4px 6px;font-size:12px;display:none;white-space:nowrap}
table{border-collapse:collapse;font-size:12px}td,th{padding:2px 8px;text-align:right;border-bottom:1px solid var(--grid)}th:first-child,td:first-child{text-align:left}
</style></head><body><div class="viz-root"><h2>Soak run</h2>`)
	sj, _ := json.MarshalIndent(sum, "", " ")
	fmt.Fprintf(&b, "<details open><summary>Summary</summary><pre>%s</pre></details>", html.EscapeString(string(sj)))
	b.WriteString(`<p>Raw data (table view): <a href="samples.csv">samples.csv</a>, <a href="samples.jsonl">samples.jsonl</a>, <a href="events.jsonl">events.jsonl</a>.</p><div class="grid">`)
	data := map[string]any{"t": nil}
	var ts []float64
	for _, x := range xs {
		ts = append(ts, math.Round(x.T/6)/10)
	}
	data["t"] = ts
	for _, c := range cs {
		fmt.Fprintf(&b, `<div class="panel"><h3>%s</h3>%s<div class="tip"></div></div>`, html.EscapeString(c.Title), svgChart(c, xs, false))
		os.WriteFile(filepath.Join(dir, "chart-"+c.ID+".svg"), []byte(svgChart(c, xs, true)), 0o644)
		var ser []map[string]any
		for _, s := range c.Series {
			var vs []float64
			for _, x := range xs {
				vs = append(vs, math.Round(s.Get(x)*100)/100)
			}
			ser = append(ser, map[string]any{"name": s.Name, "v": vs})
		}
		data[c.ID] = ser
	}
	b.WriteString(`</div>`)
	dj, _ := json.Marshal(data)
	fmt.Fprintf(&b, `<script>const D=%s;`, dj)
	fmt.Fprintf(&b, `const W=%d,PL=%d,PR=%d;`, svgW, padL, padR)
	b.WriteString(`document.querySelectorAll('.panel').forEach(p=>{const svg=p.querySelector('svg'),id=svg.dataset.chart,hit=svg.querySelector('.hit'),xh=svg.querySelector('.xh'),tip=p.querySelector('.tip');
const T=D.t,tmax=T[T.length-1]||1;
hit.addEventListener('mousemove',e=>{const r=svg.getBoundingClientRect(),x=(e.clientX-r.left)*W/r.width,t=(x-PL)/(W-PL-PR)*tmax;let i=0,best=1e18;
for(let k=0;k<T.length;k++){const d=Math.abs(T[k]-t);if(d<best){best=d;i=k}}const sx=PL+T[i]/tmax*(W-PL-PR);xh.setAttribute('x1',sx);xh.setAttribute('x2',sx);xh.setAttribute('visibility','visible');
tip.innerHTML='<b>'+T[i]+' min</b><br>'+D[id].map(s=>s.name+': '+s.v[i]).join('<br>');tip.style.display='block';tip.style.left=Math.min(e.clientX-r.left+12,r.width-160)+'px';tip.style.top=(e.clientY-r.top+12)+'px'});
hit.addEventListener('mouseleave',()=>{xh.setAttribute('visibility','hidden');tip.style.display='none'})});</script>`)
	b.WriteString(`</div></body></html>`)
	return os.WriteFile(filepath.Join(dir, "report.html"), []byte(b.String()), 0o644)
}

func cssSeries(cols []string) string {
	var b strings.Builder
	for i, c := range cols {
		fmt.Fprintf(&b, "--series-%d:%s;", i+1, c)
	}
	return b.String()
}

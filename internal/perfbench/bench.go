//go:build linux

package perfbench

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"browser/internal/oracle"
)

// BenchResult is one benchmark (or sub-test) in both browsers.
type BenchResult struct {
	Group    string  `json:"group"` // speedometer3, jetstream, motionmark
	Name     string  `json:"name"`
	Unit     string  `json:"unit"` // "ms" (lower is better) or "score" (higher is better)
	Ours     float64 `json:"ours"` // -1: did not run
	Chromium float64 `json:"chromium"`
	OursErr  string  `json:"ours_error,omitempty"`
	ChromErr string  `json:"chromium_error,omitempty"`
}

// benchServer serves the benchmark clones on loopback (plain HTTP).
type benchServer struct {
	ln  net.Listener
	srv *http.Server
}

func newBenchServer(dir string) (*benchServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	fs := http.FileServer(http.Dir(dir))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".mjs") {
			w.Header().Set("Content-Type", "text/javascript")
		}
		w.Header().Set("Cache-Control", "no-store")
		fs.ServeHTTP(w, r)
	})
	s := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	go s.Serve(ln)
	return &benchServer{ln: ln, srv: s}, nil
}

func (b *benchServer) url(p string) string { return "http://" + b.ln.Addr().String() + "/" + p }

// benchRun runs a benchmark scenario in one browser and returns the value
// of its last (evaljs) step.
func benchRun(ctx context.Context, c *Config, browser string, sc Scenario, outDir string) (json.RawMessage, string) {
	o := defaultRunOpts()
	load := c.waitQuietHost()
	var rr RunResult
	switch browser {
	case "ours":
		rr = runOurs(ctx, oursRunConfig{Exe: c.Exe, OutDir: outDir, Opts: o}, sc, 0)
	default:
		rr = runChrome(ctx, chromeRunConfig{Exe: c.Chrome, TmpRoot: filepath.Join(c.Root, "tmp"), OutDir: outDir, Opts: o}, sc, 0)
	}
	rr.HostLoad = load
	writeJSON(filepath.Join(outDir, fmt.Sprintf("%s-%s.json", sanitize(sc.Name), browser)), rr)
	for _, s := range rr.Steps {
		if s.Error != "" {
			e := s.Name + ": " + s.Error
			if len(rr.JSErrors) > 0 {
				e = trunc(rr.JSErrors[0], 300) + "; " + e
			}
			return nil, e
		}
	}
	if rr.Error != "" {
		return nil, rr.Error
	}
	if n := len(rr.Steps); n > 0 && rr.Steps[n-1].Do == "evaljs" {
		return rr.Steps[n-1].Value, ""
	}
	return nil, "no result"
}

var sanitizeRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitize(s string) string { return sanitizeRe.ReplaceAllString(s, "_") }

// RunBenchmarks runs the selected public benchmarks (c.Bench: sp3,
// jetstream, motionmark or all) in both browsers.
func RunBenchmarks(ctx context.Context, c *Config) []BenchResult {
	if c.Chrome == "" {
		c.Chrome = oracle.FindChromium()
	}
	bs, err := newBenchServer(c.BenchDir)
	if err != nil {
		return []BenchResult{{Group: "bench", Name: "server", OursErr: err.Error()}}
	}
	defer bs.srv.Close()
	outDir := filepath.Join(c.RunDir, "bench")
	os.MkdirAll(outDir, 0o755)
	want := func(n string) bool {
		for _, b := range c.Bench {
			if b == n || b == "all" {
				return true
			}
		}
		return false
	}
	var out []BenchResult
	if want("sp3") || want("speedometer") {
		out = append(out, runSpeedometer(ctx, c, bs, outDir)...)
	}
	if want("jetstream") || want("js") {
		out = append(out, runJetStream(ctx, c, bs, outDir)...)
	}
	if want("motionmark") || want("mm") {
		out = append(out, runMotionMark(ctx, c, bs, outDir)...)
	}
	return out
}

// speedometerSuites lists the default suites from the clone's suite file.
func speedometerSuites(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "speedometer", "suites", "default-suites.mjs"))
	if err != nil {
		return nil
	}
	re := regexp.MustCompile(`name: "([^"]+)",[\s\S]*?tags: \[([^\]]*)\]`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		if strings.Contains(m[2], `"default"`) {
			out = append(out, m[1])
		}
	}
	return out
}

func geomean(v []float64) float64 {
	if len(v) == 0 {
		return -1
	}
	s := 0.0
	for _, x := range v {
		s += math.Log(x)
	}
	return math.Exp(s / float64(len(v)))
}

func (c *Config) benchFilter(name string) bool {
	if c.Filter == "" || !c.NoPages {
		return true
	}
	re, err := regexp.Compile(c.Filter)
	return err != nil || re.MatchString(name)
}

// runSpeedometer runs each default Speedometer 3 suite on its own page
// (2 iterations), so a suite that fails in ours does not hide the others.
// Values are the suite's mean time per iteration (ms); the summary row is
// 1000 / geomean over the suites both browsers completed (Speedometer's
// score formula).
func runSpeedometer(ctx context.Context, c *Config, bs *benchServer, outDir string) []BenchResult {
	suites := speedometerSuites(c.BenchDir)
	if len(suites) == 0 {
		return []BenchResult{{Group: "speedometer3", Name: "all", Ours: -1, Chromium: -1, OursErr: "clone missing under " + c.BenchDir}}
	}
	var out []BenchResult
	var go_, gc []float64
	for _, s := range suites {
		if ctx.Err() != nil {
			break
		}
		if !c.benchFilter("sp3-" + s) {
			continue
		}
		sc := Scenario{Name: "sp3-" + s, Steps: []Step{
			{Name: "load", Do: "load", URL: bs.url("speedometer/index.html?iterationCount=2&startAutomatically&suites=" + s), NoQuiet: true},
			{Name: "run", Do: "waitjs", Text: `window.benchmarkClient&&(benchmarkClient._state==='DONE'||benchmarkClient._state==='ERROR')`, Timeout: 10 * time.Minute},
			{Name: "result", Do: "evaljs", Text: `(function(){var c=benchmarkClient;if(c._state!=='DONE'){var e=document.querySelector('#error-message, .error-message, #result-number');return {error:'state '+c._state+(e?': '+e.textContent:'')};}
var m=c._metrics,o={};for(var k in m){if(k.indexOf('/')<0)o[k]=m[k].mean;}return o;})()`},
		}}
		r := BenchResult{Group: "speedometer3", Name: s, Unit: "ms", Ours: -1, Chromium: -1}
		for _, b := range []string{"chromium", "ours"} {
			if !c.has(b) {
				continue
			}
			v, errS := benchRun(ctx, c, b, sc, outDir)
			val := -1.0
			if errS == "" {
				var m map[string]any
				json.Unmarshal(v, &m)
				if e, ok := m["error"].(string); ok {
					errS = e
				} else if t, ok := m[s].(float64); ok {
					val = t
				} else {
					errS = "no suite time in result"
				}
			}
			if b == "ours" {
				r.Ours, r.OursErr = val, errS
			} else {
				r.Chromium, r.ChromErr = val, errS
			}
		}
		c.logf("speedometer %s: ours %.1f ms (%s), chromium %.1f ms (%s)", s, r.Ours, r.OursErr, r.Chromium, r.ChromErr)
		if r.Ours > 0 && r.Chromium > 0 {
			go_ = append(go_, r.Ours)
			gc = append(gc, r.Chromium)
		}
		out = append(out, r)
	}
	if len(go_) > 0 {
		out = append([]BenchResult{{Group: "speedometer3", Name: fmt.Sprintf("score (%d/%d suites both ran)", len(go_), len(suites)), Unit: "score",
			Ours: 1000 / geomean(go_), Chromium: 1000 / geomean(gc)}}, out...)
	}
	return out
}

// runJetStream runs each default JetStream test tagged "js" (no Wasm) on
// its own page.
func runJetStream(ctx context.Context, c *Config, bs *benchServer, outDir string) []BenchResult {
	// the list comes from the driver itself, in Chromium
	list := Scenario{Name: "jetstream-list", Steps: []Step{
		{Name: "load", Do: "load", URL: bs.url("jetstream/index.html"), NoQuiet: true},
		{Name: "ready", Do: "waitjs", Text: `window.JetStream&&JetStream.benchmarks&&JetStream.benchmarks.length>0`, Timeout: time.Minute},
		{Name: "result", Do: "evaljs", Text: `JetStream.benchmarks.filter(function(b){return b.hasAnyTag('js')&&b.hasAnyTag('default')&&!b.hasAnyTag('wasm')}).map(function(b){return b.name})`},
	}}
	v, errS := benchRun(ctx, c, "chromium", list, outDir)
	var names []string
	if errS == "" {
		json.Unmarshal(v, &names)
	}
	if len(names) == 0 {
		return []BenchResult{{Group: "jetstream", Name: "all", Ours: -1, Chromium: -1, ChromErr: "test list: " + errS}}
	}
	sort.Strings(names)
	var out []BenchResult
	var go_, gc []float64
	skipOurs := "" // set when the JetStream driver itself fails in ours
	for _, n := range names {
		if ctx.Err() != nil {
			break
		}
		if !c.benchFilter("js-" + n) {
			continue
		}
		sc := Scenario{Name: "js-" + n, Steps: []Step{
			{Name: "load", Do: "load", URL: bs.url("jetstream/index.html?startAutomatically&iterationCount=5&worstCaseCount=2&test=" + n), NoQuiet: true},
			{Name: "run", Do: "waitjs", Text: `window.JetStream&&JetStream.isDone`, Timeout: 5 * time.Minute, FailOnError: true},
			{Name: "result", Do: "evaljs", Text: `JetStream.simpleResultsObject()`},
		}}
		r := BenchResult{Group: "jetstream", Name: n, Unit: "score", Ours: -1, Chromium: -1}
		for _, b := range []string{"chromium", "ours"} {
			if !c.has(b) {
				continue
			}
			if b == "ours" && skipOurs != "" {
				r.OursErr = "not run: driver failed on an earlier test (" + skipOurs + ")"
				continue
			}
			v, errS := benchRun(ctx, c, b, sc, outDir)
			if b == "ours" && strings.Contains(errS, "JetStreamDriver.js") {
				skipOurs = trunc(errS, 200)
			}
			val := -1.0
			if errS == "" {
				var m map[string]any
				json.Unmarshal(v, &m)
				switch x := m[n].(type) {
				case map[string]any:
					if s, ok := x["Score"].(float64); ok {
						val = s
					}
				case string:
					errS = x
				default:
					errS = "no result"
				}
			}
			if b == "ours" {
				r.Ours, r.OursErr = val, errS
			} else {
				r.Chromium, r.ChromErr = val, errS
			}
		}
		c.logf("jetstream %s: ours %.2f (%s), chromium %.2f (%s)", n, r.Ours, r.OursErr, r.Chromium, r.ChromErr)
		if r.Ours > 0 && r.Chromium > 0 {
			go_ = append(go_, r.Ours)
			gc = append(gc, r.Chromium)
		}
		out = append(out, r)
	}
	if len(go_) > 0 {
		out = append([]BenchResult{{Group: "jetstream", Name: fmt.Sprintf("geomean score (%d/%d tests both ran)", len(go_), len(names)), Unit: "score",
			Ours: geomean(go_), Chromium: geomean(gc)}}, out...)
	}
	return out
}

// runMotionMark runs the MotionMark suite with 10 s per test.
func runMotionMark(ctx context.Context, c *Config, bs *benchServer, outDir string) []BenchResult {
	sc := Scenario{Name: "motionmark", Steps: []Step{
		{Name: "load", Do: "load", URL: bs.url("motionmark/MotionMark/index.html"), NoQuiet: true},
		{Name: "ready", Do: "waitjs", Text: `window.benchmarkController&&document.getElementById('start-button')&&!document.getElementById('start-button').disabled`, Timeout: 2 * time.Minute},
		{Name: "start", Do: "evaljs", Text: `(function(){var bc=benchmarkController;bc.benchmarkDefaultParameters['test-interval']=10;var o=bc.showResults.bind(bc);bc.showResults=function(){window.__mmDone=true;return o();};bc.startBenchmark();return true;})()`},
		{Name: "run", Do: "waitjs", Text: `window.__mmDone===true`, Timeout: 15 * time.Minute},
		{Name: "result", Do: "evaljs", Text: `(function(){var s=benchmarkController.runnerClient.scoreCalculator;return {score:s.score};})()`},
	}}
	r := BenchResult{Group: "motionmark", Name: "score (10 s per test)", Unit: "score", Ours: -1, Chromium: -1}
	for _, b := range []string{"chromium", "ours"} {
		if !c.has(b) {
			continue
		}
		v, errS := benchRun(ctx, c, b, sc, outDir)
		val := -1.0
		if errS == "" {
			var m struct {
				Score float64 `json:"score"`
			}
			if json.Unmarshal(v, &m) == nil && m.Score > 0 {
				val = m.Score
			} else {
				errS = "no score"
			}
		}
		if b == "ours" {
			r.Ours, r.OursErr = val, errS
		} else {
			r.Chromium, r.ChromErr = val, errS
		}
	}
	c.logf("motionmark: ours %.2f (%s), chromium %.2f (%s)", r.Ours, r.OursErr, r.Chromium, r.ChromErr)
	return []BenchResult{r}
}

func writeBench(b *strings.Builder, res []BenchResult) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	w("## Public benchmarks\n\nRun from local clones under ~/.cache/perfbench/bench (served on loopback, nothing fetched). Speedometer 3: each default suite on its own page, 2 iterations, value = mean ms per iteration (lower is better; summary = 1000/geomean over suites both browsers ran). JetStream: each default test tagged js (no Wasm), 5 iterations, score (higher is better). MotionMark: 10 s per test, score.\n\n")
	w("| group | test | unit | ours | Chromium | ours/Chromium time | ours error | Chromium error |\n|---|---|---|---|---|---|---|---|\n")
	for _, r := range res {
		rt := "–"
		if r.Ours > 0 && r.Chromium > 0 {
			if r.Unit == "ms" {
				rt = ratio(r.Ours, r.Chromium)
			} else {
				rt = ratio(r.Chromium, r.Ours) // time ratio from scores
			}
		}
		f := func(v float64) string {
			if v < 0 {
				return "–"
			}
			return fmt.Sprintf("%.2f", v)
		}
		w("| %s | %s | %s | %s | %s | %s | %s | %s |\n", r.Group, r.Name, r.Unit, f(r.Ours), f(r.Chromium), rt, trunc(r.OursErr, 120), trunc(r.ChromErr, 120))
	}
	w("\n")
}

func trunc(s string, n int) string {
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

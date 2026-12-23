//go:build linux

package perfbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"browser/internal/oracle"
)

// Config configures cmd/perfbench.
type Config struct {
	Root       string   // ~/.cache/perfbench
	ArchiveDir string   // Root/archives
	RunDir     string   // Root/runs/<date>
	Filter     string   // regexp on scenario names
	Scenarios  []string // named scenarios to include (also matched by Filter)
	Runs       int      // runs per browser (the first is instrumented)
	Browsers   []string // "ours", "chromium"
	Chrome     string   // Chromium executable
	Exe        string   // this binary, for the child
	Cap        time.Duration
	Baseline   string  // a previous run dir to compare ours against
	Resume     bool    // reuse scenarios whose runs are all in RunDir
	MaxLoad    float64 // wait while the 1-min load average is above (0: 2 + cores/4, <0: never)
	NoLock     bool    // do not take the host lock (hostcheck.go)
	NoPages    bool    // skip the recorded sites
	Bench      []string
	BenchDir   string
	Log        func(format string, args ...any)
}

func (c *Config) logf(format string, args ...any) {
	if c.Log != nil {
		c.Log(format, args...)
	}
}

// AllScenarios returns the named scenarios first, then one per default
// site.
func AllScenarios() []Scenario {
	var out []Scenario
	for _, n := range ScenarioNames() {
		out = append(out, Scenarios[n])
	}
	for _, s := range DefaultSites {
		out = append(out, pageScenario(s))
	}
	return out
}

// selectScenarios applies the filter.
func (c *Config) selectScenarios() ([]Scenario, error) {
	var re *regexp.Regexp
	if c.Filter != "" {
		var err error
		if re, err = regexp.Compile(c.Filter); err != nil {
			return nil, err
		}
	}
	var out []Scenario
	for _, sc := range AllScenarios() {
		named := false
		for _, n := range c.Scenarios {
			if n == sc.Name {
				named = true
			}
		}
		_, isNamed := Scenarios[sc.Name]
		switch {
		case named:
		case len(c.Scenarios) > 0 && re == nil:
			continue
		case re != nil && !re.MatchString(sc.Name):
			continue
		case c.NoPages && !isNamed:
			continue
		}
		out = append(out, sc)
	}
	return out, nil
}

func (c *Config) has(browser string) bool {
	for _, b := range c.Browsers {
		if b == browser {
			return true
		}
	}
	return false
}

// ScenarioResult holds every run of one scenario.
type ScenarioResult struct {
	Scenario string      `json:"scenario"`
	Category string      `json:"category"`
	Archive  string      `json:"archive"`
	Error    string      `json:"error,omitempty"`
	Runs     []RunResult `json:"runs"`
}

// Results is everything one perfbench invocation measured.
type Results struct {
	Started   time.Time        `json:"started"`
	Host      string           `json:"host"`
	Commit    string           `json:"commit,omitempty"`
	Chrome    string           `json:"chrome,omitempty"`
	Scenarios []ScenarioResult `json:"scenarios"`
	Bench     []BenchResult    `json:"bench,omitempty"`
}

// Run replays the selected scenarios in both browsers, runs the
// benchmarks and writes results.json and scoreboard.md into RunDir.
func Run(ctx context.Context, c *Config) (*Results, error) {
	scs, err := c.selectScenarios()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.RunDir, 0o755); err != nil {
		return nil, err
	}
	ca, err := LoadOrCreateCA(filepath.Join(c.Root, "ca"))
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	res := &Results{Started: time.Now(), Host: host, Commit: gitCommit()}
	if c.Chrome == "" {
		c.Chrome = oracle.FindChromium()
	}
	if c.Chrome == "" && c.has("chromium") {
		return nil, errors.New("chromium not found (set -chrome)")
	}
	if c.Runs <= 0 {
		c.Runs = 3
	}
	o := defaultRunOpts()
	if c.Cap > 0 {
		o.Cap = c.Cap
	}
	tmpRoot := filepath.Join(c.Root, "tmp")
	if !c.NoLock {
		unlock, err := c.acquireHostLock()
		if err != nil {
			return nil, fmt.Errorf("host lock: %v", err)
		}
		defer unlock()
	}
	for _, sc := range scs {
		if ctx.Err() != nil {
			break
		}
		sr := ScenarioResult{Scenario: sc.Name, Category: sc.Category, Archive: ArchivePath(c.ArchiveDir, sc.Site)}
		if c.Resume {
			if runs := c.loadRuns(sc.Name); runs != nil {
				c.logf("%s: reusing %d runs from %s", sc.Name, len(runs), filepath.Join(c.RunDir, sc.Name))
				sr.Runs = runs
				res.Scenarios = append(res.Scenarios, sr)
				continue
			}
		}
		a, err := LoadArchive(sr.Archive)
		if err != nil {
			sr.Error = "no archive: " + err.Error()
			c.logf("%s: %s", sc.Name, sr.Error)
			res.Scenarios = append(res.Scenarios, sr)
			continue
		}
		srv, err := NewServer(a, ca)
		if err != nil {
			return nil, err
		}
		outDir := filepath.Join(c.RunDir, sc.Name)
		os.MkdirAll(outDir, 0o755)
		for run := 0; run < c.Runs; run++ {
			order := []string{"ours", "chromium"}
			if run%2 == 1 {
				order = []string{"chromium", "ours"}
			}
			for _, b := range order {
				if !c.has(b) {
					continue
				}
				load := c.waitQuietHost()
				srv.SetRunStart(time.Now())
				srv.ResetStats()
				var rr RunResult
				inst := run == 0
				switch b {
				case "ours":
					rr = runOurs(ctx, oursRunConfig{Exe: c.Exe, Server: srv, CA: ca, Instrumented: inst, OutDir: outDir, Opts: o}, sc, run)
				case "chromium":
					rr = runChrome(ctx, chromeRunConfig{Exe: c.Chrome, TmpRoot: tmpRoot, Server: srv, Instrumented: inst, OutDir: outDir, Opts: o}, sc, run)
				}
				rr.Server = srv.ResetStats()
				rr.HostLoad = load
				c.logf("%s %s run %d: %s", sc.Name, b, run, summarizeRun(rr))
				sr.Runs = append(sr.Runs, rr)
				writeJSON(filepath.Join(outDir, fmt.Sprintf("%s-%d.json", b, run)), rr)
			}
		}
		srv.Close()
		res.Scenarios = append(res.Scenarios, sr)
		writeJSON(filepath.Join(c.RunDir, "results.json"), res)
		if err := WriteScoreboard(c, res); err != nil {
			c.logf("scoreboard: %v", err)
		}
	}
	if len(c.Bench) > 0 {
		res.Bench = RunBenchmarks(ctx, c)
	}
	writeJSON(filepath.Join(c.RunDir, "results.json"), res)
	return res, WriteScoreboard(c, res)
}

func summarizeRun(r RunResult) string {
	var b strings.Builder
	if r.Error != "" {
		fmt.Fprintf(&b, "ERROR %s; ", r.Error)
	}
	for _, s := range r.Steps {
		fmt.Fprintf(&b, "%s:", s.Name)
		if s.Quiet >= 0 {
			fmt.Fprintf(&b, " quiet %.0f", s.Quiet)
			if s.Capped {
				b.WriteString("(cap)")
			}
		}
		if len(s.Lat) > 0 {
			fmt.Fprintf(&b, " p50 %.0f p95 %.0f", percentile(s.Lat, 50), percentile(s.Lat, 95))
		}
		if s.Skipped != "" {
			fmt.Fprintf(&b, " skip(%s)", s.Skipped)
		}
		if s.Error != "" {
			fmt.Fprintf(&b, " err(%s)", s.Error)
		}
		b.WriteString("; ")
	}
	fmt.Fprintf(&b, "misses %d/%d, %.0fs", r.Server.Misses, r.Server.Requests, r.WallSecs)
	return b.String()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// gitCommit reads HEAD of the repository the binary runs in (best effort,
// no git binary).
func gitCommit() string {
	if c := os.Getenv("PERFBENCH_COMMIT"); c != "" { // trees exported with git archive
		return c
	}
	dir, _ := os.Getwd()
	for i := 0; i < 6 && dir != "/"; i++ {
		b, err := os.ReadFile(filepath.Join(dir, ".git", "HEAD"))
		if err == nil {
			s := strings.TrimSpace(string(b))
			if ref, ok := strings.CutPrefix(s, "ref: "); ok {
				if h, err := os.ReadFile(filepath.Join(dir, ".git", ref)); err == nil {
					return strings.TrimSpace(string(h))[:12]
				}
				if pr, err := os.ReadFile(filepath.Join(dir, ".git", "packed-refs")); err == nil {
					for _, line := range strings.Split(string(pr), "\n") {
						if strings.HasSuffix(line, " "+ref) && len(line) > 12 {
							return line[:12]
						}
					}
				}
				return ""
			}
			if len(s) >= 12 {
				return s[:12]
			}
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

// Record records the selected scenarios: Chromium first, every request
// fetched live (the last response wins); then our engine against the
// archive with misses fetched live. One archive per scenario.
func Record(ctx context.Context, c *Config, force bool) error {
	scs, err := c.selectScenarios()
	if err != nil {
		return err
	}
	ca, err := LoadOrCreateCA(filepath.Join(c.Root, "ca"))
	if err != nil {
		return err
	}
	if c.Chrome == "" {
		c.Chrome = oracle.FindChromium()
	}
	o := defaultRunOpts()
	o.Cap = 45 * time.Second
	if c.Cap > 0 {
		o.Cap = c.Cap
	}
	logDir := filepath.Join(c.Root, "record-logs")
	os.MkdirAll(logDir, 0o755)
	for _, sc := range scs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		path := ArchivePath(c.ArchiveDir, sc.Site)
		if _, err := os.Stat(path); err == nil && !force {
			c.logf("%s: archive exists, skipped (-force to record again)", sc.Name)
			continue
		}
		start := sc.Steps[0].URL
		a := &Archive{Site: sc.Site, URL: start, Recorded: time.Now()}
		srv, err := NewServer(a, ca)
		if err != nil {
			return err
		}
		srv.SetMode(ModeLive, "chromium")
		rr := runChrome(ctx, chromeRunConfig{Exe: c.Chrome, TmpRoot: filepath.Join(c.Root, "tmp"), Server: srv, OutDir: logDir, Opts: o}, sc, 0)
		rr.Server = srv.ResetStats()
		c.logf("%s: chromium recorded %d responses (%d MB): %s", sc.Name, a.Len(), a.Bytes()>>20, summarizeRun(rr))
		writeJSON(filepath.Join(logDir, sc.Name+"-chromium.json"), rr)
		if c.has("ours") {
			srv.SetMode(ModeFill, "ours")
			n0 := a.Len()
			or := runOurs(ctx, oursRunConfig{Exe: c.Exe, Server: srv, CA: ca, OutDir: logDir, Opts: o}, sc, 0)
			or.Server = srv.ResetStats()
			c.logf("%s: ours added %d responses: %s", sc.Name, a.Len()-n0, summarizeRun(or))
			writeJSON(filepath.Join(logDir, sc.Name+"-ours.json"), or)
		}
		srv.Close()
		if err := a.Save(path); err != nil {
			return err
		}
		c.logf("%s: saved %s (%d entries, %d MB)", sc.Name, path, a.Len(), a.Bytes()>>20)
	}
	return nil
}

// loadRuns returns the complete set of per-run results of a scenario
// already in c.RunDir (every browser, every run), or nil.
func (c *Config) loadRuns(name string) []RunResult {
	var runs []RunResult
	for run := 0; run < c.Runs; run++ {
		for _, b := range []string{"ours", "chromium"} {
			if !c.has(b) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(c.RunDir, name, fmt.Sprintf("%s-%d.json", b, run)))
			if err != nil {
				return nil
			}
			var rr RunResult
			if json.Unmarshal(data, &rr) != nil {
				return nil
			}
			runs = append(runs, rr)
		}
	}
	return runs
}

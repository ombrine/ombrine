//go:build linux

// Command wpt runs web-platform-tests against our engine headlessly. See
// internal/wpt (doc.go) for usage.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"browser/internal/wpt"
)

func main() {
	home, _ := os.UserHomeDir()
	defRoot := os.Getenv("BROWSER_WPT")
	if defRoot == "" {
		defRoot = filepath.Join(home, ".cache", "wpt")
	}
	root := flag.String("wpt", defRoot, "WPT checkout (default $BROWSER_WPT or ~/.cache/wpt)")
	suites := flag.String("suite", "", "comma-separated suites: "+strings.Join(append(append([]string{}, wpt.SuiteOrder...), "smoke", "all"), ", "))
	jobs := flag.Int("j", 0, "parallel test pages (default GOMAXPROCS)")
	mult := flag.Float64("timeout-mult", 2, "timeout multiplier (testharness 10s/60s and runner hard timeouts)")
	out := flag.String("out", "", "output directory for results.jsonl, results.json, summary.txt/json (default: none, summary to stdout)")
	expDir := flag.String("expectations", "testdata/wpt/expectations", "expectations directory")
	update := flag.Bool("update", false, "rewrite the expectations of the tests that ran")
	noCompare := flag.Bool("no-compare", false, "do not compare against expectations")
	resume := flag.Bool("resume", false, "skip tests already in -out/results.jsonl (restart after a crash)")
	kinds := flag.String("kinds", "testharness,reftest,crashtest", "test kinds to run")
	shard := flag.String("shard", "", "run shard i of n (\"i/n\", 1-based)")
	limit := flag.Int("limit", 0, "run at most N tests")
	depth := flag.Int("depth", 2, "directory depth of the summary table")
	list := flag.Bool("list", false, "list the tests and exit")
	verbose := flag.Bool("v", false, "print every result")
	exclude := flag.String("exclude", "", "comma-separated path prefixes to leave out")
	from := flag.String("from", "", "comma-separated results.json/.jsonl files: summarize/compare/update from them instead of running (filtered by -suite/paths if given)")
	shots := flag.String("shots", "", "write PNGs of failing reftests (test and reference) to this directory")
	memLimit := flag.Int64("mem", 1024, "JS heap limit per test page in MiB")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: wpt [flags] [-suite s1,s2] [path ...]\n\npaths are relative to the WPT root (dirs, files or globs)\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	var names []string
	if *suites != "" {
		names = append(names, strings.Split(*suites, ",")...)
	}
	names = append(names, flag.Args()...)
	if len(names) == 0 && *from == "" {
		flag.Usage()
		os.Exit(2)
	}
	paths := wpt.ExpandPaths(*root, names)
	tests, err := wpt.Discover(*root, paths)
	if err != nil {
		fatal(err)
	}
	want := map[string]bool{}
	for _, k := range strings.Split(*kinds, ",") {
		want[strings.TrimSpace(k)] = true
	}
	excl := wpt.Excludes(names)
	for _, e := range strings.Split(*exclude, ",") {
		if e = strings.Trim(strings.TrimSpace(e), "/"); e != "" {
			excl = append(excl, "/"+e)
		}
	}
	var sel []*wpt.Test
	for _, t := range tests {
		if want[t.Kind] && !wpt.Excluded(t.ID, excl) {
			sel = append(sel, t)
		}
	}
	if *shard != "" {
		var i, n int
		if _, err := fmt.Sscanf(*shard, "%d/%d", &i, &n); err != nil || n < 1 || i < 1 || i > n {
			fatal(fmt.Errorf("bad -shard %q", *shard))
		}
		var s []*wpt.Test
		for k, t := range sel {
			if k%n == i-1 {
				s = append(s, t)
			}
		}
		sel = s
	}
	if *limit > 0 && len(sel) > *limit {
		sel = sel[:*limit]
	}
	if *list {
		for _, t := range sel {
			extra := ""
			if t.Skip != "" {
				extra = "  SKIP: " + t.Skip
			}
			fmt.Printf("%-11s %s%s\n", t.Kind, t.ID, extra)
		}
		return
	}
	commit := wpt.Commit(*root)
	if *from != "" {
		results, c := loadResults(*from)
		if c != "" {
			commit = c
		}
		if len(names) > 0 {
			keep := map[string]bool{}
			for _, t := range sel {
				keep[t.ID] = true
			}
			var f []*wpt.Result
			for _, r := range results {
				if keep[r.ID] {
					f = append(f, r)
				}
			}
			results = f
		}
		os.Exit(finish(results, commit, *depth, *out, *expDir, *noCompare, *update))
	}

	var logw *wpt.ResultLog
	done := map[string]*wpt.Result{}
	if *out != "" {
		if err := os.MkdirAll(*out, 0o755); err != nil {
			fatal(err)
		}
		jl := filepath.Join(*out, "results.jsonl")
		if *resume {
			prev, starts, err := wpt.ReadResultLog(jl)
			if err != nil {
				fatal(err)
			}
			for _, t := range sel {
				if r := prev[t.ID]; r != nil {
					done[t.ID] = r
				} else if starts[t.ID] >= 2 {
					// Started twice without a result: it takes the process down.
					done[t.ID] = &wpt.Result{ID: t.ID, Kind: t.Kind, Status: "CRASH", Message: "test crashed the runner process"}
				}
			}
		} else if _, err := os.Stat(jl); err == nil {
			// Fresh run: keep the old log next to the new one.
			os.Rename(jl, jl+".old")
		}
		logw, err = wpt.OpenResultLog(jl)
		if err != nil {
			fatal(err)
		}
		defer logw.Close()
		for _, r := range done {
			if r.Status == "CRASH" && r.Message == "test crashed the runner process" {
				logw.Add(r)
			}
		}
	}
	var todo []*wpt.Test
	for _, t := range sel {
		if done[t.ID] == nil {
			todo = append(todo, t)
		}
	}

	opts := wpt.Options{Root: *root, Jobs: *jobs, TimeoutMultiplier: *mult, Verbose: *verbose, MemoryLimit: *memLimit << 20, ShotDir: *shots}
	if logw != nil {
		opts.OnStart = func(t *wpt.Test) { logw.Start(t.ID) }
	}
	r, err := wpt.NewRunner(opts)
	if err != nil {
		fatal(err)
	}
	defer r.Close()
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		fmt.Fprintln(os.Stderr, "wpt: interrupted, finishing running tests")
		cancel()
		<-sig
		os.Exit(130)
	}()

	fmt.Fprintf(os.Stderr, "wpt: %d tests (%d already done), WPT %s, ports %v\n", len(todo), len(sel)-len(todo), short(commit), r.Server().Ports())
	start := time.Now()
	n := 0
	results := make([]*wpt.Result, 0, len(sel))
	for _, t := range sel {
		if d := done[t.ID]; d != nil {
			results = append(results, d)
		}
	}
	// Start lines are written as tests start, so a process crash leaves a
	// start without a result (-resume retries it once, then marks CRASH).
	r.Run(ctx, todo, func(res *wpt.Result) {
		n++
		if ctx.Err() != nil && res.Message == "interrupted" {
			return
		}
		results = append(results, res)
		if logw != nil {
			logw.Add(res)
		}
		if *verbose || res.Status == "CRASH" {
			fmt.Fprintf(os.Stderr, "[%d/%d] %-8s %s %s\n", n, len(todo), res.Status, res.ID, oneLine(res))
		} else if n%200 == 0 {
			fmt.Fprintf(os.Stderr, "wpt: %d/%d done, %.0fs\n", n, len(todo), time.Since(start).Seconds())
		}
	})
	fmt.Fprintf(os.Stderr, "wpt: ran %d tests in %.0fs\n", n, time.Since(start).Seconds())

	if logw != nil {
		logw.Close()
	}
	os.Exit(finish(results, commit, *depth, *out, *expDir, *noCompare, *update))
}

// finish prints and writes the summary, compares with or updates the
// expectations, and returns the exit status.
func finish(results []*wpt.Result, commit string, depth int, out, expDir string, noCompare, update bool) int {
	sort.Slice(results, func(i, j int) bool { return results[i].ID < results[j].ID })
	sums := wpt.Summarize(results, depth)
	table := wpt.FormatSummary(sums)
	fmt.Print(table)
	if out != "" {
		writeJSON(filepath.Join(out, "results.json"), map[string]any{"wpt_commit": commit, "results": results})
		writeJSON(filepath.Join(out, "summary.json"), sums)
		os.WriteFile(filepath.Join(out, "summary.txt"), []byte("WPT "+commit+"\n"+table), 0o644)
	}
	exit := 0
	if !noCompare && !update {
		c, err := wpt.Compare(expDir, results)
		if err != nil {
			fatal(err)
		}
		for _, l := range c.Fixed {
			fmt.Println("FIXED      " + l)
		}
		for _, l := range c.Regressions {
			fmt.Println("REGRESSION " + l)
		}
		if len(c.NoBaseline) > 0 {
			fmt.Printf("no expectations yet for: %s (run with -update)\n", strings.Join(c.NoBaseline, ", "))
		}
		fmt.Printf("%d regressions, %d fixed\n", len(c.Regressions), len(c.Fixed))
		if len(c.Regressions) > 0 {
			exit = 1
		}
	}
	if update {
		files, err := wpt.UpdateExpectations(expDir, commit, results)
		if err != nil {
			fatal(err)
		}
		for _, f := range files {
			fmt.Println("wrote " + f)
		}
	}
	return exit
}

// loadResults reads results.json files (or results.jsonl logs); later
// files win for the same test ID.
func loadResults(files string) ([]*wpt.Result, string) {
	byID := map[string]*wpt.Result{}
	commit := ""
	for _, f := range strings.Split(files, ",") {
		if strings.HasSuffix(f, ".jsonl") {
			m, _, err := wpt.ReadResultLog(f)
			if err != nil {
				fatal(err)
			}
			for id, r := range m {
				byID[id] = r
			}
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			fatal(err)
		}
		var d struct {
			Commit  string        `json:"wpt_commit"`
			Results []*wpt.Result `json:"results"`
		}
		if err := json.Unmarshal(b, &d); err != nil {
			fatal(fmt.Errorf("%s: %v", f, err))
		}
		if d.Commit != "" {
			commit = d.Commit
		}
		for _, r := range d.Results {
			byID[r.ID] = r
		}
	}
	out := make([]*wpt.Result, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	return out, commit
}

func oneLine(r *wpt.Result) string {
	if r.Kind == wpt.KindTestharness {
		pass := 0
		for _, s := range r.Subtests {
			if s.Status == "PASS" {
				pass++
			}
		}
		return fmt.Sprintf("%d/%d %s", pass, len(r.Subtests), clip(r.Message, 160))
	}
	return clip(r.Message, 160)
}

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func short(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

func writeJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "wpt:", err)
	os.Exit(1)
}

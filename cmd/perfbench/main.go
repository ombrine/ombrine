//go:build linux

// Command perfbench compares the speed of our engine with Chromium on
// recorded real pages, named multi-step scenarios and public benchmarks.
// See internal/perfbench for the method.
//
//	perfbench record [-filter RE] [-scenario NAME] [-force]   record archives from the live sites
//	perfbench report -out DIR [-baseline DIR]                re-render DIR/scoreboard.md from DIR/results.json
//	perfbench run [-filter RE] [-scenario NAME] [-runs N] [-browsers ours,chromium] [-baseline DIR] [-bench sp3,js,mm]
//	perfbench list                                            list scenarios and archives
//
// Data lives under ~/.cache/perfbench (archives/, runs/<date>/,
// scoreboard.md); nothing goes into the repository.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"browser/internal/oracle"
	"browser/internal/perfbench"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == perfbench.ChildFlag {
		os.Exit(perfbench.ChildMain())
	}
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	home, _ := os.UserHomeDir()
	fs := flag.NewFlagSet("perfbench", flag.ExitOnError)
	root := fs.String("root", filepath.Join(home, ".cache", "perfbench"), "data directory")
	filter := fs.String("filter", "", "regexp: only scenarios / pages whose name matches")
	scenario := fs.String("scenario", "", "comma-separated named scenarios to run (e.g. amazon-search); alone, nothing else runs")
	runs := fs.Int("runs", 3, "runs per browser and scenario (run 0 is instrumented)")
	browsers := fs.String("browsers", "ours,chromium", "browsers to run")
	chrome := fs.String("chrome", "", "Chromium executable (default: $CHROME or chromium on PATH)")
	baseline := fs.String("baseline", "", "previous run directory (or results.json) to compare ours against")
	capFlag := fs.Duration("cap", 0, "time limit per step while waiting for quiet (default 30s, 45s when recording)")
	runDir := fs.String("out", "", "run directory (default <root>/runs/<date-time>)")
	bench := fs.String("bench", "", "benchmarks to run: sp3,jetstream,motionmark (or all)")
	noPages := fs.Bool("no-pages", false, "skip the recorded sites (named scenarios and benchmarks only)")
	force := fs.Bool("force", false, "record: replace existing archives")
	resume := fs.Bool("resume", false, "run: reuse scenarios whose runs are all already in the -out dir")
	maxLoad := fs.Float64("max-load", 0, "run: wait before each browser run while the 1-min load average is above this (0: 2 + cores/4, -1: never)")
	noLock := fs.Bool("no-lock", false, "run: do not take the host-wide perfbench lock (runs on one host are serialised by default)")
	fs.Parse(args)

	exe, _ := os.Executable()
	c := &perfbench.Config{
		Root:       *root,
		ArchiveDir: filepath.Join(*root, "archives"),
		Filter:     *filter,
		Runs:       *runs,
		Chrome:     *chrome,
		Exe:        exe,
		Cap:        *capFlag,
		Baseline:   *baseline,
		Resume:     *resume,
		MaxLoad:    *maxLoad,
		NoLock:     *noLock,
		NoPages:    *noPages,
		BenchDir:   filepath.Join(*root, "bench"),
		Log: func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, "%s "+format+"\n", append([]any{time.Now().Format("15:04:05")}, a...)...)
		},
	}
	for _, b := range strings.Split(*browsers, ",") {
		if b = strings.TrimSpace(b); b != "" {
			c.Browsers = append(c.Browsers, b)
		}
	}
	if *scenario != "" {
		c.Scenarios = strings.Split(*scenario, ",")
	}
	if *bench != "" {
		c.Bench = strings.Split(*bench, ",")
	}
	c.RunDir = *runDir
	if c.RunDir == "" {
		c.RunDir = filepath.Join(*root, "runs", time.Now().Format("2006-01-02-1504"))
	}

	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sig
		cancel()
		oracle.KillAll()
		os.Exit(130)
	}()
	defer oracle.KillAll()

	var err error
	switch cmd {
	case "record":
		err = perfbench.Record(ctx, c, *force)
	case "run":
		_, err = perfbench.Run(ctx, c)
		if err == nil {
			fmt.Fprintf(os.Stderr, "scoreboard: %s\n", filepath.Join(c.RunDir, "scoreboard.md"))
		}
	case "report":
		// re-render the scoreboard of an existing run dir (-out)
		var res *perfbench.Results
		if res, err = perfbench.LoadResults(c.RunDir); err == nil {
			err = perfbench.WriteScoreboard(c, res)
		}
	case "list":
		for _, sc := range perfbench.AllScenarios() {
			have := "no archive"
			if _, e := os.Stat(perfbench.ArchivePath(c.ArchiveDir, sc.Site)); e == nil {
				have = "archived"
			}
			fmt.Printf("%-24s %-10s %d steps  %s\n", sc.Name, sc.Category, len(sc.Steps), have)
		}
	default:
		err = fmt.Errorf("unknown command %q (record, run, report, list)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "perfbench:", err)
		os.Exit(1)
	}
}

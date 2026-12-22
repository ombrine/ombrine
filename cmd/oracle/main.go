//go:build linux

// Command oracle runs the differential test corpus (testdata/oracle) on our
// engine and on headless Chromium and compares the results.
//
//	go run ./cmd/oracle [-filter re] [-update-known] [-report out.json] [-v]
//
// It is a developer tool, never linked into the browser, and (with
// internal/oracle) the only code in the module allowed to use os/exec: it
// launches Chromium. See internal/oracle for the case format.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"

	"browser/internal/oracle"
)

func main() {
	filter := flag.String("filter", "", "only run cases whose name (category/name) matches this regexp")
	update := flag.Bool("update-known", false, "mark failing cases known_failure and unmark XPASS cases in their JSON specs")
	report := flag.String("report", "", "write the machine-readable JSON report here")
	text := flag.String("text", "", "also write the human-readable report here")
	corpus := flag.String("corpus", "testdata/oracle", "corpus directory")
	chrome := flag.String("chrome", "", "Chromium executable (default $CHROME, /bin/chromium, chromium on $PATH)")
	tmp := flag.String("tmp", defaultTmp(), "directory for temporary Chromium profiles")
	artifacts := flag.String("artifacts", "", "write chromium/ours/diff PNGs of failing pixel probes here")
	workers := flag.Int("j", 0, "parallel engine pages (default GOMAXPROCS)")
	tabs := flag.Int("tabs", 4, "parallel Chromium tabs")
	self := flag.Bool("selftest", false, "run the harness self-test even with -filter (always run on full runs)")
	verbose := flag.Bool("v", false, "show expected vs actual for XFAIL cases too")
	flag.Parse()

	var re *regexp.Regexp
	if *filter != "" {
		var err error
		if re, err = regexp.Compile(*filter); err != nil {
			fmt.Fprintln(os.Stderr, "oracle: bad -filter:", err)
			os.Exit(2)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		s := <-sig
		fmt.Fprintf(os.Stderr, "oracle: %v: stopping chromium\n", s)
		cancel()
		oracle.KillAll()
		os.Exit(130)
	}()
	code := run(ctx, oracle.Options{
		Corpus: *corpus, Filter: re, Chrome: *chrome, TmpRoot: *tmp, Artifacts: *artifacts,
		Workers: *workers, ChromeWorkers: *tabs,
		SelfTest: re == nil || *self, ViewportCheck: re == nil,
		Log: os.Stderr,
	}, *update, *report, *text, *verbose)
	oracle.KillAll()
	os.Exit(code)
}

func run(ctx context.Context, opts oracle.Options, update bool, reportPath, textPath string, verbose bool) (code int) {
	defer func() {
		if r := recover(); r != nil {
			oracle.KillAll()
			panic(r)
		}
	}()
	if oracle.FindChromium() == "" && opts.Chrome == "" {
		fmt.Fprintln(os.Stderr, "oracle: chromium not found (set $CHROME or -chrome)")
		return 2
	}
	rep, err := oracle.Run(ctx, opts)
	if rep != nil {
		for _, l := range rep.SelfTest {
			fmt.Fprintln(os.Stderr, "  self-test:", l)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	rep.WriteText(os.Stdout, verbose)
	if textPath != "" {
		f, err := os.Create(textPath)
		if err == nil {
			rep.WriteText(f, true)
			f.Close()
		}
	}
	if reportPath != "" {
		if err := rep.WriteJSON(reportPath); err != nil {
			fmt.Fprintln(os.Stderr, "oracle:", err)
			return 1
		}
	}
	if update {
		cases, err := oracle.LoadCorpus(opts.Corpus)
		if err != nil {
			fmt.Fprintln(os.Stderr, "oracle:", err)
			return 1
		}
		changed, err := oracle.UpdateKnown(cases, rep)
		for _, n := range changed {
			fmt.Println("updated known_failure:", n)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "oracle:", err)
			return 1
		}
		return 0
	}
	if !rep.OK() {
		return 1
	}
	return 0
}

func defaultTmp() string {
	if d := os.Getenv("ORACLE_TMP"); d != "" {
		return d
	}
	if d := "/tmp/claude-1000/s/968943146601/scratchpad"; dirExists(d) {
		return filepath.Join(d, "oracle")
	}
	return filepath.Join(os.TempDir(), "browser-oracle")
}

func dirExists(d string) bool {
	st, err := os.Stat(d)
	return err == nil && st.IsDir()
}

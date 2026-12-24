//go:build linux

// Command membench measures what tabs cost in memory, in our browser and
// in Chromium, on recorded pages (internal/membench; docs/testing.md
// "Memory benchmark").
//
//	soak serve -info FILE                         replay server (cmd/soak)
//	membench run    -replay FILE -out DIR -scenario NAME   our browser, this process
//	membench chrome -replay FILE -out DIR -scenario NAME   Chromium reference
//	membench nav    -replay FILE -out DIR -scenario NAME   ONE tab through the URLs, then closed: what stays
//	membench report -out DIR                               report.md from the results
//	membench list                                          scenario names
//
// One process per scenario: a shell loop runs the set.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"browser/internal/gctune"
	"browser/internal/membench"
	"browser/internal/oracle"
)

func main() {
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("membench", flag.ExitOnError)
	replay := fs.String("replay", "", "file written by `soak serve` (empty: the real network)")
	out := fs.String("out", "", "output directory")
	name := fs.String("scenario", "wikipedia-en", "scenario name (membench list)")
	urls := fs.String("urls", "", "comma-separated URLs instead of a named scenario's (named by -scenario)")
	w := fs.Int("w", 1280, "page width (device px)")
	h := fs.Int("h", 800, "page height (device px)")
	dpr := fs.Float64("dpr", 1, "page scale (ours)")
	settle := fs.Duration("settle", 6*time.Second, "pause after each load")
	final := fs.Duration("final", 12*time.Second, "pause after the last tab, before measuring")
	idle := fs.Duration("idle", 0, "extra idle period measured at the end")
	tag := fs.String("tag", "", "appended to the result file name")
	chrome := fs.String("chrome", "", "Chromium executable (default: chromium on PATH)")
	rate := fs.Int("memprofilerate", 8192, "run: heap profile sampling period in bytes")
	nogctune := fs.Bool("nogctune", false, "run: do not install the browser's GC policy")
	closeTabs := fs.Bool("close", false, "run: then close every tab but a blank one and report what stays alive (always for nav)")
	trim := fs.Bool("trim", false, "run, nav: report memory pressure to the pages before closing, and sample")
	boostMax := fs.Int64("gc-boost-max", 0, "run, nav: gctune.Config.BoostMax in MB (0: the browser's default)")
	boostPct := fs.Int("gc-boost-percent", 0, "run, nav: gctune.Config.BoostPercent (0: default; negative: no load boost)")
	headMax := fs.Int64("gc-headroom-max", 0, "run, nav: gctune.Config.MaxHeadroom in MB (0: the browser's default; negative: no cap)")
	hidLayout := fs.Duration("hidden-layout", 0, "run: hidden tabs give their layout back after this long (0: never, as the browser, which waits for memory pressure: -trim)")
	behind := fs.Bool("behind", false, "run: open an empty tab in front before measuring (every page hidden)")
	show := fs.Bool("show", false, "run: at the end show every hidden tab again and time its first frame")
	fs.Parse(args)

	logf := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s "+format+"\n", append([]any{time.Now().Format("15:04:05")}, a...)...)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sig
		cancel()
		time.Sleep(30 * time.Second)
		oracle.KillAll()
		os.Exit(130)
	}()
	defer oracle.KillAll()

	sc, ok := membench.FindScenario(*name)
	if *urls != "" {
		sc, ok = membench.Scenario{Name: *name, URLs: strings.Split(*urls, ",")}, true
	}
	c := membench.Config{Out: *out, Replay: *replay, Scenario: sc, Width: *w, Height: *h, DPR: *dpr,
		Settle: *settle, Final: *final, Idle: *idle, Tag: *tag, Chrome: *chrome, Logf: logf,
		Nav: cmd == "nav", Trim: *trim, Close: *closeTabs || cmd == "nav",
		HiddenLayout: *hidLayout, Behind: *behind, Show: *show}
	if c.Nav && c.Tag == "" {
		c.Tag = "nav"
	}
	var err error
	switch cmd {
	case "list":
		for _, s := range membench.Scenarios {
			fmt.Println(s.Name)
		}
	case "run", "nav", "chrome":
		if !ok {
			err = fmt.Errorf("unknown scenario %q", *name)
			break
		}
		if *out == "" {
			err = fmt.Errorf("%s needs -out", cmd)
			break
		}
		if cmd == "chrome" {
			err = membench.Chrome(ctx, c)
			break
		}
		runtime.MemProfileRate = *rate
		if !*nogctune {
			// as cmd/browser does, unless a variant of the policy is measured
			gctune.Start(gctune.Config{BoostMax: *boostMax << 20, BoostPercent: *boostPct, MaxHeadroom: *headMax << 20})
		}
		err = membench.Run(ctx, c)
	case "report":
		var s string
		if s, err = membench.Report(*out); err == nil {
			fmt.Print(s)
		}
	default:
		err = fmt.Errorf("unknown command %q (run, nav, chrome, report, list)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "membench:", err)
		oracle.KillAll()
		os.Exit(1)
	}
	if cmd == "run" || cmd == "nav" {
		os.Exit(0) // the ui may still hold goroutines
	}
}

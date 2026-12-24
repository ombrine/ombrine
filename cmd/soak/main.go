//go:build linux

// Command soak runs the browser through long scripted sessions on
// recorded sites and samples memory, the garbage collector, caches and
// responsiveness over time (internal/soak; docs/testing.md "Long
// sessions (soak)").
//
//	soak serve  -info FILE [-archives a,b]       replay server (own process: its archives stay out of the measured heap)
//	soak run    -replay FILE -out DIR [-profile a|b|c|e|smoke|compare] [-seed N] [-memory 8G]
//	soak report -out DIR                          re-render DIR/report.html and summary.json
//	soak record -site NAME [-loads 2]             record a soak-only site with our engine (live, polite)
//	soak chrome -replay FILE -out DIR [-tabs 20]  the compare session in Chromium (PSS reference)
//
// Archives and the CA are perfbench's (~/.cache/perfbench); nothing goes
// into the repository.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"browser/internal/gctune"
	"browser/internal/oracle"
	"browser/internal/soak"
)

func main() {
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	home, _ := os.UserHomeDir()
	root := filepath.Join(home, ".cache", "perfbench")
	fs := flag.NewFlagSet("soak", flag.ExitOnError)
	archives := fs.String("archive-dir", filepath.Join(root, "archives"), "archive directory (perfbench's)")
	caDir := fs.String("ca", filepath.Join(root, "ca"), "replay CA directory (perfbench's)")
	info := fs.String("info", "", "serve: file to write the server's addresses to")
	names := fs.String("archives", "", "serve: comma-separated archive names (default: all)")
	replay := fs.String("replay", "", "run, chrome: the file written by soak serve")
	out := fs.String("out", "", "run, report, chrome: output directory")
	prof := fs.String("profile", "smoke", "run: session profile (smoke, a, b, c, e, compare)")
	dur := fs.Duration("duration", 0, "run: override the profile's duration")
	tabs := fs.Int("tabs", 0, "run, chrome: override the profile's tab count")
	seed := fs.Uint64("seed", 1, "run, chrome: session seed")
	interval := fs.Duration("interval", 15*time.Second, "run: sampling period")
	closeUse := fs.Duration("close-use", 0, "run: keep the tab left after close-all in use during the watch (scroll or reload at this period)")
	thpOff := fs.Duration("thp-off-after-close", 0, "run: turn transparent huge pages off this long into the close-all watch (experiment)")
	jsLimit := fs.String("js-limit", "", "run: override the JS process ceiling (e.g. 4G, the old fixed value)")
	machine := fs.String("memory", "", "run: simulate a machine with this much memory (e.g. 8G): the soft memory limit and DOM budget it would get")
	site := fs.String("site", "", "record: soak site name (youtube-watch, osm-map, wikipedia-long)")
	loads := fs.Int("loads", 2, "record: page loads (at most 5)")
	chrome := fs.String("chrome", "", "chrome: Chromium executable (default: chromium on PATH)")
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
		time.Sleep(90 * time.Second)
		oracle.KillAll()
		os.Exit(130)
	}()
	defer oracle.KillAll()

	var err error
	switch cmd {
	case "serve":
		var ns []string
		if *names != "" {
			ns = strings.Split(*names, ",")
		}
		if *info == "" {
			err = fmt.Errorf("serve needs -info")
			break
		}
		err = soak.Serve(ctx, *archives, *caDir, *info, ns, logf)
	case "run":
		p, ok := soak.Profiles[*prof]
		if !ok {
			err = fmt.Errorf("unknown profile %q", *prof)
			break
		}
		if *dur > 0 {
			p.Duration = *dur
		}
		if *tabs > 0 {
			p.Tabs = *tabs
		}
		var lm, jl int64
		if lm, err = parseSize(*machine); err != nil {
			break
		}
		if jl, err = parseSize(*jsLimit); err != nil {
			break
		}
		if *out == "" || *replay == "" {
			err = fmt.Errorf("run needs -out and -replay")
			break
		}
		gctune.Start(gctune.Config{}) // as cmd/browser does
		err = soak.Run(ctx, soak.Config{Out: *out, Replay: *replay, Profile: p, Seed: *seed, Interval: *interval, LowMem: lm, JSLimit: jl, THPOffAfterClose: *thpOff, CloseUse: *closeUse, Logf: logf})
	case "report":
		err = soak.WriteReport(*out)
	case "record":
		s, ok := soak.SoakSite(*site)
		if !ok {
			err = fmt.Errorf("unknown site %q", *site)
			break
		}
		err = soak.Record(ctx, *archives, *caDir, s, *loads, logf)
	case "chrome":
		n := *tabs
		if n <= 0 {
			n = soak.Profiles["compare"].Tabs
		}
		err = soak.Chrome(ctx, *chrome, filepath.Join(*out, "chrome-tmp"), *out, *replay, n, *seed, logf)
	default:
		err = fmt.Errorf("unknown command %q (serve, run, report, record, chrome)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "soak:", err)
		os.Exit(1)
	}
}

// parseSize parses 8G, 512M or a byte count ("" is 0).
func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	mul := int64(1)
	switch strings.ToUpper(s[len(s)-1:]) {
	case "G":
		mul, s = 1<<30, s[:len(s)-1]
	case "M":
		mul, s = 1<<20, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mul, nil
}

//go:build linux

package soak

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"browser/internal/oracle"
)

// The Chromium comparison (rough reference only): the "compare" session
// opens the same URLs in the same order in both browsers, one tab each,
// scrolls each a little, then leaves them idle; Chromium's memory is the
// PSS summed over all its processes (browser, renderers, GPU, utility).

// compareURLs is the URL list of the compare session.
func compareURLs(cat *catalog, n int, seed uint64) []string {
	r := rand.New(rand.NewPCG(seed, seed^0xc0)) // independent of the session's stream
	var out []string
	for len(out) < n {
		out = append(out, cat.pick(r).Acts[0].URL)
	}
	return out
}

// ChromeSample is one measurement of Chromium.
type ChromeSample struct {
	T     float64 `json:"t"`
	Phase string  `json:"phase"`
	Tabs  int     `json:"tabs"`
	Procs int     `json:"procs"`
	PSS   int64   `json:"pss"`
	RSS   int64   `json:"rss"`
}

// Chrome runs the compare session in Chromium and writes
// chrome-samples.jsonl to out.
func Chrome(ctx context.Context, exe, tmp, out, replay string, tabs int, seed uint64, logf func(string, ...any)) error {
	ri, err := waitReplayInfo(ctx, replay)
	if err != nil {
		return err
	}
	if exe == "" {
		exe = oracle.FindChromium()
	}
	ch, err := oracle.LaunchChromeOpts(exe, tmp, oracle.ChromeOptions{ExtraArgs: ri.ChromeArgs()})
	if err != nil {
		return err
	}
	defer ch.Close()
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(out, "chrome-samples.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	start := time.Now()
	phase, open := "fill", 0
	sample := func() ChromeSample {
		pss, rss, n := chromeMemory(ch.Profile())
		x := ChromeSample{T: time.Since(start).Seconds(), Phase: phase, Tabs: open, Procs: n, PSS: pss, RSS: rss}
		b, _ := json.Marshal(x)
		f.Write(append(b, '\n'))
		return x
	}
	urls := compareURLs(newCatalog(ri.Archives), tabs, seed)
	for _, u := range urls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		t, err := ch.NewTab(cctx, 1280, 800)
		if err == nil {
			err = t.Navigate(cctx, u)
		}
		if err == nil {
			// load event, at most 30 s, then let it settle
			for i := 0; i < 60; i++ {
				v, e := t.Eval(cctx, `document.readyState`)
				if e == nil && strings.Contains(string(v), "complete") {
					break
				}
				sleep(cctx, 500*time.Millisecond)
			}
			sleep(cctx, time.Second)
			for i := 0; i < 10; i++ {
				t.Call(cctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": 640, "y": 400, "deltaX": 0, "deltaY": 100}, nil)
				sleep(cctx, 40*time.Millisecond)
			}
		}
		cancel()
		open++
		x := sample()
		logf("chromium: %d tabs (%s): pss %d MB in %d processes %s", open, siteOf(u), x.PSS>>20, x.Procs, errStr(err))
	}
	phase = "compare-idle"
	for i := 0; i < 8 && ctx.Err() == nil; i++ {
		sleep(ctx, 15*time.Second)
		sample()
	}
	return nil
}

// chromeMemory sums PSS and RSS over the processes whose command line
// names profile.
func chromeMemory(profile string) (pss, rss int64, n int) {
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil || !strings.Contains(string(cl), profile) {
			continue
		}
		sm := kbFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
		pss += sm["Pss"]
		rss += sm["Rss"]
		n++
	}
	return pss, rss, n
}

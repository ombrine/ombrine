//go:build linux

package membench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"browser/internal/oracle"
	"browser/internal/soak"
)

// The Chromium reference: the same pages in the same order, one tab
// each, in a fresh headless Chromium with a new profile and site
// isolation as shipped. Its memory is summed over all its processes
// (browser, renderers, GPU, utility); the renderers' private footprint
// is also reported on its own.

// chromeProcs measures the processes whose command line names profile.
func chromeProcs(profile string) []Proc {
	var out []Proc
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
		typ := "browser"
		for _, a := range strings.Split(string(cl), "\x00") {
			if v, ok := strings.CutPrefix(a, "--type="); ok {
				typ = v
			}
		}
		out = append(out, readProc(pid, typ))
	}
	return out
}

// Chrome runs c.Scenario in Chromium and writes
// result-chrome-<scenario>.json to c.Out.
func Chrome(ctx context.Context, c Config) error {
	c.defaults()
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		return err
	}
	exe := c.Chrome
	if exe == "" {
		exe = oracle.FindChromium()
	}
	var args []string
	if c.Replay != "" {
		ri, err := soak.LoadReplayInfo(c.Replay)
		if err != nil {
			return err
		}
		args = ri.ChromeArgs()
	}
	ch, err := oracle.LaunchChromeOpts(exe, filepath.Join(c.Out, "chrome-tmp"), oracle.ChromeOptions{ExtraArgs: args})
	if err != nil {
		return err
	}
	defer ch.Close()
	start := time.Now()
	res := &Result{Browser: "chrome", Scenario: c.Scenario.Name, Tag: c.Tag, Tabs: len(c.Scenario.URLs),
		Width: c.Width, Height: c.Height, DPR: c.DPR, When: time.Now()}
	var ver struct {
		Product string `json:"product"`
	}
	vctx, vcancel := context.WithTimeout(ctx, 10*time.Second)
	if ch.Call(vctx, "", "Browser.getVersion", nil, &ver) == nil {
		res.Version = ver.Product
	}
	vcancel()
	sample := func(phase string) {
		s := Sample{Phase: phase, T: time.Since(start).Seconds(), Procs: chromeProcs(ch.Profile())}
		s.sum()
		res.Samples = append(res.Samples, s)
	}
	var tabs []*oracle.Tab
	// scale gives a new tab the device pixel ratio of the run: c.Width x
	// c.Height are device pixels, as for our own window, so the page is
	// laid out at Width/DPR x Height/DPR like ours.
	scale := func(t *oracle.Tab) {
		if c.DPR == 1 || t == nil {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		t.Call(sctx, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": int(float64(c.Width)/c.DPR + 0.5), "height": int(float64(c.Height)/c.DPR + 0.5),
			"deviceScaleFactor": c.DPR, "mobile": false}, nil)
	}
	gc := func() {
		for _, t := range tabs {
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			t.Call(cctx, "HeapProfiler.collectGarbage", nil, nil)
			cancel()
		}
		sleep(ctx, 2*time.Second)
	}
	// baseline: one blank tab
	bctx, bcancel := context.WithTimeout(ctx, 60*time.Second)
	first, err := ch.NewTab(bctx, c.Width, c.Height)
	bcancel()
	if err != nil {
		return err
	}
	tabs = append(tabs, first)
	scale(first)
	sleep(ctx, 3*time.Second)
	gc()
	sample("baseline")
	for i, u := range c.Scenario.URLs {
		if ctx.Err() != nil {
			break
		}
		if u == "about:blank" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
		t := first
		var err error
		if i > 0 {
			if t, err = ch.NewTab(cctx, c.Width, c.Height); err == nil {
				tabs = append(tabs, t)
				scale(t)
			}
		}
		t0 := time.Now()
		if err == nil {
			err = t.Navigate(cctx, u)
		}
		if err == nil {
			for j := 0; j < 120; j++ {
				v, e := t.Eval(cctx, `document.readyState`)
				if e == nil && strings.Contains(string(v), "complete") {
					break
				}
				sleep(cctx, 250*time.Millisecond)
			}
		}
		load := time.Since(t0)
		res.LoadMS = append(res.LoadMS, float64(load.Milliseconds()))
		if err == nil {
			sleep(cctx, c.Settle)
			wheel := func(dy, n int) {
				for j := 0; j < n; j++ {
					t.Call(cctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": c.Width / 2, "y": c.Height / 2, "deltaX": 0, "deltaY": dy}, nil)
					sleep(cctx, 40*time.Millisecond)
				}
			}
			wheel(100, 12)
			sleep(cctx, time.Second)
			wheel(-100, 14)
			sleep(cctx, time.Second)
		} else {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", u, err))
		}
		view := ""
		if err == nil && c.DPR != 1 {
			// (read back: the override is what makes the comparison fair)
			if v, e := t.Eval(cctx, `innerWidth+"x"+innerHeight+"@"+devicePixelRatio`); e == nil {
				view = " viewport " + strings.Trim(string(v), `"`)
			}
		}
		cancel()
		c.Logf("chrome: tab %d loaded in %.1f s: %s %v%s", i+1, load.Seconds(), short(u), errStr(err), view)
	}
	sleep(ctx, c.Final)
	sample("settled")
	gc()
	sample("gc")
	if c.Idle > 0 {
		sleep(ctx, c.Idle)
		sample("idle")
	}
	if err := res.write(c.Out); err != nil {
		return err
	}
	b, s, g := res.Sample("baseline"), res.Sample("settled"), res.Sample("gc")
	c.Logf("chrome: %s: %d tabs, %d processes: settled anon %d MB (+%d), pss %d MB (+%d); after gc anon +%d", c.Scenario.Name, res.Tabs, len(s.Procs),
		s.Anon>>20, (s.Anon-b.Anon)>>20, s.PSS>>20, (s.PSS-b.PSS)>>20, (g.Anon-b.Anon)>>20)
	return nil
}

// loadResult reads one result file.
func loadResult(path string) (*Result, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r := &Result{}
	return r, json.Unmarshal(b, r)
}

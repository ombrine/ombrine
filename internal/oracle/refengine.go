//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Reference engine names.
const (
	EngineChromium = "chromium"
	EngineFirefox  = "firefox"
	EngineWebKit   = "webkit"
)

// RefBrowser is a running reference engine (Chromium over CDP, Firefox
// over WebDriver BiDi, WebKitGTK over classic WebDriver).
type RefBrowser interface {
	Name() string    // EngineChromium, EngineFirefox, EngineWebKit
	Version() string // product and version
	// NewPage opens a fresh page whose viewport is exactly width×height
	// CSS px at DPR 1, before anything is navigated.
	NewPage(ctx context.Context, width, height int) (RefPage, error)
	// Parallel is the number of pages that may be open at once.
	Parallel() int
	Close()
}

// RefPage is one page (tab, browsing context or WebDriver session window).
type RefPage interface {
	Navigate(ctx context.Context, url string) error
	// Eval evaluates a JS expression in the top-level document and
	// returns its value as JSON (undefined → null). Exceptions are errors.
	Eval(ctx context.Context, expr string) (json.RawMessage, error)
	// Screenshot captures the viewport as PNG bytes.
	Screenshot(ctx context.Context) ([]byte, error)
	// Activate gives the page focus before input steps.
	Activate(ctx context.Context) error
	// Dispatch sends real input events (see inputAction).
	Dispatch(ctx context.Context, acts []inputAction) error
	// SupportsStep reports whether the driver can perform a step kind.
	SupportsStep(do string) bool
	// ProtocolErrors returns uncaught exceptions / unhandled rejections
	// reported over the protocol (independently of the in-page monitor)
	// since navigation; nil if the protocol has no such channel.
	ProtocolErrors() []string
	Close()
}

// closer is anything KillAll must stop.
type closer interface{ Close() }

var (
	liveMu sync.Mutex
	live   = map[closer]bool{}
)

func registerLive(c closer) {
	liveMu.Lock()
	live[c] = true
	liveMu.Unlock()
}

func unregisterLive(c closer) {
	liveMu.Lock()
	delete(live, c)
	liveMu.Unlock()
}

// KillAll stops every browser (and helper process: WebDriver servers,
// Xvfb) this process launched. Safe to call from a signal handler
// goroutine.
func KillAll() {
	liveMu.Lock()
	cs := make([]closer, 0, len(live))
	for c := range live {
		cs = append(cs, c)
	}
	liveMu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}

// removeProfile deletes a browser's temporary directory (about 110 MB for
// Chromium). It retries: processes just sent SIGKILL may still be writing.
func removeProfile(dir string) {
	var err error
	for i := 0; i < 20; i++ {
		if err = os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "oracle: cannot remove profile %s: %v\n", dir, err)
}

// DefaultProfileRoot is where browser profiles go by default:
// $ORACLE_TMP, else <user cache dir>/oracle-profiles, else "" (caller
// picks a temp dir).
func DefaultProfileRoot() string {
	if d := os.Getenv("ORACLE_TMP"); d != "" {
		return d
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "oracle-profiles")
	}
	return ""
}

// LaunchOptions locates the reference engines.
type LaunchOptions struct {
	Chrome  string // Chromium executable ("" = FindChromium)
	Firefox string // Firefox executable ("" = FindFirefox)
	WebKit  string // WebKitWebDriver executable ("" = FindWebKitDriver)
	TmpRoot string // where profiles go
}

// LaunchRef starts the named reference engine.
func LaunchRef(name string, o LaunchOptions) (RefBrowser, error) {
	switch name {
	case EngineChromium, "":
		exe := o.Chrome
		if exe == "" {
			exe = FindChromium()
		}
		ch, err := LaunchChrome(exe, o.TmpRoot)
		if err != nil {
			return nil, err
		}
		return chromeRef{ch}, nil
	case EngineFirefox:
		exe := o.Firefox
		if exe == "" {
			exe = FindFirefox()
		}
		return LaunchFirefox(exe, o.TmpRoot)
	case EngineWebKit:
		exe := o.WebKit
		if exe == "" {
			exe = FindWebKitDriver()
		}
		return LaunchWebKit(exe, o.TmpRoot)
	}
	return nil, fmt.Errorf("unknown engine %q (chromium, firefox, webkit)", name)
}

// sharedFocus is implemented by engines whose pages compete for window
// focus (Firefox): an interact case then runs with no other page open.
type sharedFocus interface{ SharedFocus() bool }

var (
	focusMu    sync.Mutex
	focusLocks = map[RefBrowser]*sync.RWMutex{}
)

// focusLock serializes interact cases against every other page of the
// browser (exclusive) while static cases share it. It returns the unlock
// function (a no-op for engines with independent focus).
func focusLock(b RefBrowser, exclusive bool) func() {
	sf, ok := b.(sharedFocus)
	if !ok || !sf.SharedFocus() {
		return func() {}
	}
	focusMu.Lock()
	l := focusLocks[b]
	if l == nil {
		l = &sync.RWMutex{}
		focusLocks[b] = l
	}
	focusMu.Unlock()
	if exclusive {
		l.Lock()
		return l.Unlock
	}
	l.RLock()
	return l.RUnlock
}

// pageDriver adapts a RefPage to the step runner.
type pageDriver struct{ p RefPage }

func (d pageDriver) evalJSON(ctx context.Context, expr string) (string, error) {
	v, err := d.p.Eval(ctx, expr)
	return string(v), err
}
func (d pageDriver) dispatch(ctx context.Context, acts []inputAction) error {
	return d.p.Dispatch(ctx, acts)
}
func (d pageDriver) supports(do string) bool { return d.p.SupportsStep(do) }

// runRef runs a case in a reference engine: fresh page with the viewport
// set before navigation, load/settle, optional wait condition, input
// steps, viewport check, probes, then the error monitor.
func runRef(ctx context.Context, b RefBrowser, srv *Server, c *Case) (res sideResult) {
	name := b.Name()
	w := c.Width()
	unlock := focusLock(b, len(c.Spec.Steps) > 0)
	defer unlock()
	tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	page, err := b.NewPage(tctx, w, DefaultHeight)
	if err != nil {
		res.Fatal = err
		return
	}
	defer page.Close()
	if c.Spec.ColorScheme == "dark" || c.Spec.Scrollbars {
		em, ok := page.(emulator)
		if !ok {
			res.Fatal = fmt.Errorf("%s: color_scheme/scrollbars: %w", name, errStepUnsupported)
			res.Unsupported = true
			return
		}
		if err := em.Emulate(tctx, c.Spec.ColorScheme == "dark", c.Spec.Scrollbars); err != nil {
			res.Fatal = err
			return
		}
	}
	if err := page.Navigate(tctx, srv.URL(c)); err != nil {
		res.Fatal = err
		return
	}
	ev := func(ctx context.Context, expr string) (string, error) {
		v, err := page.Eval(ctx, expr)
		return string(v), err
	}
	errorsNow := func() []string { return refErrors(tctx, page) }
	if err := pollTrue(tctx, "load/settle", ev, settledCond, 20*time.Second); err != nil {
		res.Fatal = err
		res.Errors = errorsNow()
		return
	}
	if c.Spec.Wait != "" {
		if err := pollTrue(tctx, "wait condition", ev, c.Spec.Wait, 10*time.Second); err != nil {
			res.Fatal = err
			res.Errors = errorsNow()
			return
		}
	}
	vp, err := page.Eval(tctx, "[innerWidth,innerHeight]")
	if err != nil || string(vp) != fmt.Sprintf("[%d,%d]", w, DefaultHeight) {
		res.Fatal = fmt.Errorf("%s viewport is %s (%v), want [%d,%d]", name, vp, err, w, DefaultHeight)
		return
	}
	if len(c.Spec.Steps) > 0 {
		if err := page.Activate(tctx); err != nil {
			res.Fatal = fmt.Errorf("activate: %v", err)
			return
		}
		if err := runSteps(tctx, pageDriver{page}, c.Spec.Steps); err != nil {
			res.Fatal = err
			res.Unsupported = errors.Is(err, errStepUnsupported)
			res.Errors = errorsNow()
			return
		}
	}
	res.Probes = make([]probeResult, len(c.Spec.Probes))
	if needsShot(c) {
		png, err := page.Screenshot(tctx)
		if err != nil {
			res.Fatal = err
			return
		}
		img, err := decodePNG(png)
		if err != nil {
			res.Fatal = fmt.Errorf("screenshot: %v", err)
			return
		}
		if b := img.Bounds(); b.Dx() != w || b.Dy() != DefaultHeight {
			res.Fatal = fmt.Errorf("%s screenshot is %dx%d, want %dx%d", name, b.Dx(), b.Dy(), w, DefaultHeight)
			return
		}
		res.Shot = img
	}
	// Same order as our engine: geometry probes, then css/js.
	for _, goSide := range []bool{true, false} {
		var idx []int
		var jps []jsProbe
		for i := range c.Spec.Probes {
			p := &c.Spec.Probes[i]
			if p.goSide() != goSide {
				continue
			}
			switch p.Kind() {
			case "paint":
				res.Probes[i] = probeResult{Value: paintBBox(res.Shot, p.Paint)}
				continue
			case "pixels":
				res.Probes[i] = probeResult{Img: crop(res.Shot, p.Clip)}
				continue
			}
			idx = append(idx, i)
			jps = append(jps, toJSProbe(p))
		}
		if len(jps) == 0 {
			continue
		}
		raw, err := page.Eval(tctx, runnerCall(jps))
		if err != nil {
			res.Fatal = fmt.Errorf("probe runner: %v", err)
			return
		}
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil {
			res.Fatal = fmt.Errorf("probe runner returned %.200s", raw)
			return
		}
		rs, err := decodeRunnerReport(inner, len(jps))
		if err != nil {
			res.Fatal = err
			return
		}
		for k, i := range idx {
			res.Probes[i] = rs[k]
		}
	}
	// Late script loads (inserted after load) must finish before the
	// monitor is read, so their failures are not missed.
	pollTrue(tctx, "pending scripts", ev, scriptsDoneCond, 10*time.Second)
	res.Errors = errorsNow()
	return
}

// refErrors reads the in-page monitor and, if it saw nothing, the
// protocol's own exception channel.
func refErrors(ctx context.Context, page RefPage) []string {
	ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var errs []string
	raw, err := page.Eval(ectx, errorsExpr)
	if err != nil {
		errs = []string{"cannot read error monitor: " + err.Error()}
	} else if json.Unmarshal(raw, &errs) != nil {
		errs = []string{"bad error monitor report: " + string(raw)}
	}
	if len(errs) == 0 {
		for _, e := range page.ProtocolErrors() {
			errs = append(errs, "protocol: "+e)
			if len(errs) >= 50 {
				break
			}
		}
	}
	return errs
}

// viewportCase is the self-check page for one viewport width: a
// full-width block, and a tall page so a scrollbar gutter (if any) would
// show as clientWidth < innerWidth.
func viewportCase(w int) *Case {
	return &Case{Name: fmt.Sprintf("selftest/viewport-%d", w), Category: "selftest",
		HTML: []byte(`<!doctype html><title>viewport</title><body style="margin:0"><div id=x style="width:100%;height:10px"></div><div style="height:3000px"></div>`),
		Spec: Spec{Width: w, Probes: []Probe{
			{JS: "[innerWidth, innerHeight, document.documentElement.clientWidth, document.documentElement.clientHeight, devicePixelRatio, matchMedia('(width: " + fmt.Sprint(w) + "px)').matches]"},
			{Layout: "#x"},
		}}}
}

// viewportChecks asserts the exact viewport (and DPR 1, no scrollbar
// gutters) on alternating widths in the reference engine and in ours
// (headless window sizes are restored asynchronously and have minimums;
// device metrics must win).
func viewportChecks(ctx context.Context, b RefBrowser, srv *Server, withEngine bool) error {
	for _, w := range []int{800, 480, 1000, 600, 800} {
		c := viewportCase(w)
		srv.AddCase(c)
		want := []any{float64(w), float64(DefaultHeight), float64(w), float64(DefaultHeight), 1.0, true}
		wantRect := []any{0.0, 0.0, float64(w), 10.0}
		sides := []struct {
			name string
			run  func() sideResult
		}{{b.Name(), func() sideResult { return runRef(ctx, b, srv, c) }}}
		if withEngine {
			sides = append(sides, struct {
				name string
				run  func() sideResult
			}{"engine", func() sideResult { return runEngine(ctx, srv, c) }})
		}
		for _, side := range sides {
			r := side.run()
			if r.Fatal != nil {
				return fmt.Errorf("viewport %d (%s): %v", w, side.name, r.Fatal)
			}
			if len(r.Errors) > 0 {
				return fmt.Errorf("viewport %d (%s): script errors %v", w, side.name, r.Errors)
			}
			if got := r.Probes[0].Value; !jsonEqual(got, want) {
				return fmt.Errorf("viewport %d (%s): [innerWidth, innerHeight, clientWidth, clientHeight, dpr, (width) query] = %v, want %v", w, side.name, short(got), short(want))
			}
			if got := normRect(r.Probes[1].Value, 1); !jsonEqual(got, wantRect) {
				return fmt.Errorf("viewport %d (%s): full-width block is %v, want %v", w, side.name, got, wantRect)
			}
		}
	}
	return nil
}

// faultChecks runs the fault fixtures on one side and returns an error if
// any fault was not reported.
func faultChecks(ctx context.Context, name string, run func(c *Case) sideResult, srv *Server, channel bool) ([]string, error) {
	var lines []string
	faults := faultCases
	if channel {
		faults = append(faults[:len(faults):len(faults)], channelFaults...)
	}
	for _, f := range faults {
		c := faultCase(f.name, f.html)
		srv.AddCase(c)
		r := run(c)
		if r.Fatal != nil {
			return lines, fmt.Errorf("%s: %s: unexpected fatal: %v", c.Name, name, r.Fatal)
		}
		if len(r.Errors) == 0 {
			return lines, fmt.Errorf("%s: %s did not report the script error", c.Name, name)
		}
		if v := r.Probes[0].Value; v != "ready" {
			return lines, fmt.Errorf("%s: %s probe returned %v", c.Name, name, v)
		}
		lines = append(lines, fmt.Sprintf("fault %-17s detected by %s (%s)", f.name, name, firstLine(r.Errors[0])))
	}
	return lines, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}

// chromeRef adapts *Chrome to RefBrowser.
type chromeRef struct{ c *Chrome }

func (r chromeRef) Name() string    { return EngineChromium }
func (r chromeRef) Version() string { return r.c.Version }
func (r chromeRef) Parallel() int   { return 4 }
func (r chromeRef) Close()          { r.c.Close() }

// HasErrorChannel: Runtime.exceptionThrown.
func (r chromeRef) HasErrorChannel() bool { return true }
func (r chromeRef) NewPage(ctx context.Context, width, height int) (RefPage, error) {
	return r.c.NewTab(ctx, width, height)
}

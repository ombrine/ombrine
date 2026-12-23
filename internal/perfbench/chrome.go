//go:build linux

package perfbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/oracle"
)

// chromeTraceCategories are the trace categories of instrumented runs
// (the DevTools performance panel's set plus V8 GC and compile detail).
var chromeTraceCategories = []string{
	"toplevel", "devtools.timeline", "disabled-by-default-devtools.timeline", "disabled-by-default-devtools.timeline.frame",
	"v8", "v8.execute", "disabled-by-default-v8.compile", "disabled-by-default-v8.gc", "blink", "blink.user_timing",
	"loading", "cc", "gpu", "blink_gc", "disabled-by-default-blink_gc",
}

// chromeDriver drives one Chromium tab (Driver).
type chromeDriver struct {
	ch       *oracle.Chrome
	tab      *oracle.Tab
	session  atomic.Value    // string
	children map[string]bool // attached worker / iframe sessions (under mu)
	ps       *procSampler

	mu       sync.Mutex
	inflight map[string]inflightReq
	expired  []string // requests still open after inflightMax (diagnostics)
	lastNet  time.Time
	loads    int
	traceCh  chan string // Tracing.tracingComplete stream handles

	instrumented bool
	outDir       string
	markers      []string
	busy         time.Duration // running total of TaskDuration
	busyRaw      time.Duration // last raw value
	busyBase     time.Duration // sum of the values before resets
	busyMu       sync.Mutex
}

// autoAttach attaches to a target's workers and out-of-process iframes
// without pausing them.
var autoAttach = map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}

// ownSession reports whether events of sessionID belong to the page: its
// own session or one of its attached children.
func (cd *chromeDriver) ownSession(sessionID string) bool {
	s, _ := cd.session.Load().(string)
	if s == "" {
		return false
	}
	if sessionID == s {
		return true
	}
	cd.mu.Lock()
	defer cd.mu.Unlock()
	return cd.children[sessionID]
}

func (cd *chromeDriver) onEvent(sessionID, method string, params json.RawMessage) {
	if method == "Tracing.tracingComplete" {
		var p struct {
			Stream string `json:"stream"`
		}
		json.Unmarshal(params, &p)
		select {
		case cd.traceCh <- p.Stream:
		default:
		}
		return
	}
	if !cd.ownSession(sessionID) {
		return
	}
	switch method {
	case "Target.attachedToTarget":
		// a worker or out-of-process iframe of the page: its network
		// events arrive on its own session (auto-attach, flatten)
		var p struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				Type string `json:"type"`
			} `json:"targetInfo"`
		}
		json.Unmarshal(params, &p)
		if p.SessionID == "" {
			return
		}
		cd.mu.Lock()
		if len(cd.children) < 200 {
			cd.children[p.SessionID] = true
		}
		cd.mu.Unlock()
		if ch := cd.ch; ch != nil {
			go func(sid, typ string) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ch.Call(ctx, sid, "Network.enable", nil, nil)
				if typ == "iframe" || typ == "page" {
					ch.Call(ctx, sid, "Target.setAutoAttach", autoAttach, nil)
				}
				ch.Call(ctx, sid, "Runtime.runIfWaitingForDebugger", nil, nil)
			}(p.SessionID, p.TargetInfo.Type)
		}
		return
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(params, &p)
		cd.mu.Lock()
		delete(cd.children, p.SessionID)
		cd.mu.Unlock()
		return
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Request   struct {
				Method string `json:"method"`
				URL    string `json:"url"`
			} `json:"request"`
		}
		json.Unmarshal(params, &p)
		if p.Request.Method == "POST" || p.Type == "Ping" {
			return // beacons and logging do not delay quiet (see quiet in scenario.go)
		}
		if strings.HasPrefix(p.Request.URL, "blob:") || strings.HasPrefix(p.Request.URL, "data:") {
			return // no network (and Chromium sends no loadingFinished for blob: scripts)
		}
		cd.mu.Lock()
		if _, ok := cd.inflight[p.RequestID]; !ok {
			cd.inflight[p.RequestID] = inflightReq{time.Now(), p.Type + " " + trunc(p.Request.URL, 200)}
		}
		cd.lastNet = time.Now()
		cd.mu.Unlock()
	case "Network.dataReceived", "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
		}
		json.Unmarshal(params, &p)
		cd.mu.Lock()
		if _, ok := cd.inflight[p.RequestID]; ok {
			cd.lastNet = time.Now()
		}
		cd.mu.Unlock()
	case "Network.loadingFinished", "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
		}
		json.Unmarshal(params, &p)
		cd.mu.Lock()
		if _, ok := cd.inflight[p.RequestID]; ok {
			delete(cd.inflight, p.RequestID)
			cd.lastNet = time.Now()
		}
		cd.mu.Unlock()
	case "Page.loadEventFired":
		cd.mu.Lock()
		cd.loads++
		cd.mu.Unlock()
	}
}

func (cd *chromeDriver) Navigate(ctx context.Context, url string) error {
	return cd.tab.Navigate(ctx, url)
}

func (cd *chromeDriver) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	ctx, cancel := boundCtx(ctx)
	defer cancel()
	return cd.tab.Eval(ctx, expr)
}

func (cd *chromeDriver) Mouse(ctx context.Context, kind string, x, y float64) error {
	p := map[string]any{"x": x, "y": y, "button": "none", "buttons": 0}
	switch kind {
	case "move":
		p["type"] = "mouseMoved"
	case "down":
		p["type"], p["button"], p["buttons"], p["clickCount"] = "mousePressed", "left", 1, 1
	case "up":
		p["type"], p["button"], p["buttons"], p["clickCount"] = "mouseReleased", "left", 0, 1
	}
	return cd.tab.Call(ctx, "Input.dispatchMouseEvent", p, nil)
}

func (cd *chromeDriver) Wheel(ctx context.Context, x, y, dx, dy float64) error {
	return cd.tab.Call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy}, nil)
}

func (cd *chromeDriver) Key(ctx context.Context, k KeySpec) error {
	text := k.Text
	if k.Key == "Enter" {
		text = "\r" // the char event that triggers implicit submission
	}
	down := map[string]any{"type": "keyDown", "key": k.Key, "code": k.Code, "windowsVirtualKeyCode": k.KeyCode, "nativeVirtualKeyCode": k.KeyCode}
	if text != "" {
		down["text"], down["unmodifiedText"] = text, text
	} else {
		down["type"] = "rawKeyDown"
	}
	if err := cd.tab.Call(ctx, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return cd.tab.Call(ctx, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.Key, "code": k.Code,
		"windowsVirtualKeyCode": k.KeyCode, "nativeVirtualKeyCode": k.KeyCode}, nil)
}

// taskDuration reads the main thread's cumulative task time
// (Performance.getMetrics TaskDuration).
func (cd *chromeDriver) taskDuration(ctx context.Context) time.Duration {
	cd.busyMu.Lock()
	defer cd.busyMu.Unlock()
	var r struct {
		Metrics []struct {
			Name  string  `json:"name"`
			Value float64 `json:"value"`
		} `json:"metrics"`
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := cd.tab.Call(c, "Performance.getMetrics", nil, &r); err != nil {
		return cd.busy
	}
	for _, m := range r.Metrics {
		if m.Name == "TaskDuration" {
			v := time.Duration(m.Value * float64(time.Second))
			// the counter restarts with a new document (navigation):
			// keep a running total
			if v < cd.busyRaw {
				cd.busyBase += cd.busyRaw
			}
			cd.busyRaw = v
			cd.busy = cd.busyBase + v
		}
	}
	return cd.busy
}

type inflightReq struct {
	t    time.Time
	what string // resource type and URL
}

func (cd *chromeDriver) Sample(ctx context.Context) Sample {
	busy := cd.taskDuration(ctx)
	cd.mu.Lock()
	defer cd.mu.Unlock()
	n := 0
	for id, r := range cd.inflight {
		if time.Since(r.t) < inflightMax {
			n++
		} else {
			if len(cd.expired) < 40 {
				cd.expired = append(cd.expired, r.what)
			}
			delete(cd.inflight, id)
		}
	}
	return Sample{Busy: busy, Inflight: n, LastNet: cd.lastNet, Loads: cd.loads}
}

func (cd *chromeDriver) CPU() (time.Duration, time.Duration) {
	main := cd.taskDuration(context.Background())
	var proc time.Duration
	if cd.ps != nil {
		proc, _ = cd.ps.cpu()
	}
	return main, proc
}

func (cd *chromeDriver) StepBoundary(ctx context.Context, i int, name string) {
	if !cd.instrumented {
		return
	}
	id := fmt.Sprintf("pb-step-%d", i)
	if i < 0 {
		id = "pb-end"
	}
	cd.ch.Call(ctx, "", "Tracing.recordClockSyncMarker", map[string]any{"syncId": id}, nil)
}

// chromeRunConfig configures one Chromium run.
type chromeRunConfig struct {
	Exe          string
	TmpRoot      string
	Server       *Server
	Instrumented bool
	OutDir       string // where the trace goes
	Opts         runOpts
}

// runChrome runs sc once in a fresh Chromium.
func runChrome(ctx context.Context, cfg chromeRunConfig, sc Scenario, run int) (res RunResult) {
	res = RunResult{Browser: "chromium", Scenario: sc.Name, Run: run, Instrumented: cfg.Instrumented}
	start := time.Now()
	defer func() { res.WallSecs = time.Since(start).Seconds() }()
	cd := &chromeDriver{inflight: map[string]inflightReq{}, children: map[string]bool{}, traceCh: make(chan string, 1), instrumented: cfg.Instrumented, outDir: cfg.OutDir}
	cd.session.Store("")
	var args []string
	if cfg.Server != nil {
		args = cfg.Server.ChromeReplayArgs()
	} else {
		args = []string{"--disable-component-update", "--no-pings"}
	}
	args = append(args, fmt.Sprintf("--window-size=%d,%d", cfg.Opts.Width, cfg.Opts.Height))
	ch, err := oracle.LaunchChromeOpts(cfg.Exe, cfg.TmpRoot, oracle.ChromeOptions{ExtraArgs: args, OnEvent: cd.onEvent})
	if err != nil {
		res.Error = "launch: " + err.Error()
		return
	}
	defer ch.Close()
	cd.ch = ch
	res.Version = ch.Version
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	tab, err := ch.NewTab(tctx, cfg.Opts.Width, cfg.Opts.Height)
	cancel()
	if err != nil {
		res.Error = "tab: " + err.Error()
		return
	}
	defer tab.Close()
	cd.tab = tab
	cd.session.Store(tab.SessionID())
	for _, c := range []struct {
		m string
		p any
	}{
		{"Network.enable", nil},
		{"Performance.enable", map[string]any{"timeDomain": "threadTicks"}},
		{"Network.setBypassServiceWorker", map[string]any{"bypass": true}},
		{"Network.setUserAgentOverride", map[string]any{"userAgent": RecordUA, "acceptLanguage": "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7", "platform": "Linux x86_64"}},
		{"Target.setAutoAttach", autoAttach},
	} {
		if err := tab.Call(ctx, c.m, c.p, nil); err != nil {
			// threadTicks may be unsupported: fall back to the default
			if c.m == "Performance.enable" && tab.Call(ctx, c.m, nil, nil) == nil {
				continue
			}
			res.Error = c.m + ": " + err.Error()
			return
		}
	}
	if cfg.Instrumented {
		err := ch.Call(ctx, "", "Tracing.start", map[string]any{
			"traceConfig":       map[string]any{"recordMode": "recordAsMuchAsPossible", "includedCategories": chromeTraceCategories},
			"transferMode":      "ReturnAsStream",
			"streamFormat":      "json",
			"streamCompression": "gzip",
		}, nil)
		if err != nil {
			res.Error = "Tracing.start: " + err.Error()
			return
		}
	}
	cd.ps = newProcSampler(ch.Profile())
	defer cd.ps.close()
	total := time.Duration(len(sc.Steps)+2) * (cfg.Opts.Cap + 30*time.Second)
	for _, st := range sc.Steps {
		total += st.Timeout
	}
	rctx, rcancel := context.WithTimeout(ctx, total)
	runScenario(rctx, cd, sc, cfg.Opts, &res)
	rcancel()
	cd.mu.Lock()
	res.Expired = append([]string(nil), cd.expired...)
	cd.mu.Unlock()
	for i, e := range tab.ProtocolErrors() {
		if i >= 20 {
			break
		}
		res.JSErrors = append(res.JSErrors, trunc(e, 300))
	}
	_, byKind := cd.ps.cpu()
	res.ProcByKind = map[string]float64{}
	for k, v := range byKind {
		res.ProcByKind[k] = ms(v)
	}
	res.PeakPSSKB, res.RendererKB = cd.ps.peaks()
	res.PeakRSSKB = res.PeakPSSKB
	if cfg.Instrumented {
		path := filepath.Join(cfg.OutDir, fmt.Sprintf("chromium-trace-%d.json.gz", run))
		if err := cd.saveTrace(ctx, path); err != nil {
			res.Error = joinErr(res.Error, "trace: "+err.Error())
		} else {
			res.Files = append(res.Files, filepath.Base(path))
			phases, err := analyzeChromeTrace(path)
			if err != nil {
				res.Error = joinErr(res.Error, "trace analysis: "+err.Error())
			} else {
				for i := range res.Steps {
					if i < len(phases) {
						res.Steps[i].Phases = phases[i]
					}
				}
			}
		}
	}
	return
}

func joinErr(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// saveTrace ends tracing and streams the trace to path.
func (cd *chromeDriver) saveTrace(ctx context.Context, path string) error {
	if err := cd.ch.Call(ctx, "", "Tracing.end", nil, nil); err != nil {
		return err
	}
	var handle string
	select {
	case handle = <-cd.traceCh:
	case <-time.After(120 * time.Second):
		return errors.New("no tracingComplete")
	}
	if handle == "" {
		return errors.New("trace without stream")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		var r struct {
			Data          string `json:"data"`
			EOF           bool   `json:"eof"`
			Base64Encoded bool   `json:"base64Encoded"`
		}
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		err := cd.ch.Call(c, "", "IO.read", map[string]any{"handle": handle, "size": 4 << 20}, &r)
		cancel()
		if err != nil {
			return err
		}
		b := []byte(r.Data)
		if r.Base64Encoded {
			if b, err = base64.StdEncoding.DecodeString(r.Data); err != nil {
				return err
			}
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
		if r.EOF {
			break
		}
	}
	cd.ch.Call(ctx, "", "IO.close", map[string]any{"handle": handle}, nil)
	return nil
}

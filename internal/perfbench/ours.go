//go:build linux

package perfbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec" // developer tool: see the package doc
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"browser/engine"
	"browser/internal/oracle"
	"browser/netload"
	"browser/platform"
)

// ChildFlag is the command-line flag that makes cmd/perfbench run as the
// child that hosts our engine (config JSON on stdin, result on stdout).
const ChildFlag = "-perfbench-child"

const resultPrefix = "PERFBENCH-RESULT "

// childConfig is what the parent tells the child.
type childConfig struct {
	Scenario     Scenario `json:"scenario"`
	Run          int      `json:"run"`
	TLSAddr      string   `json:"tls_addr"`
	HTTPAddr     string   `json:"http_addr"`
	CAPEM        []byte   `json:"ca_pem"`
	Instrumented bool     `json:"instrumented"`
	OutDir       string   `json:"out_dir"`
	Opts         runOpts  `json:"opts"`
	UA           string   `json:"ua"`
	Direct       bool     `json:"direct"`
}

// countingTransport counts requests in flight and the last network
// activity (quiet detection), and sends every connection to the replay
// server.
type countingTransport struct {
	base    http.RoundTripper
	mu      sync.Mutex
	active  map[uint64]inflightReq
	next    uint64
	lastNet time.Time
	expired []string // requests still open after inflightMax (diagnostics)
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost {
		return t.base.RoundTrip(req) // beacons and logging do not delay quiet
	}
	t.mu.Lock()
	t.next++
	id := t.next
	t.active[id] = inflightReq{time.Now(), trunc(req.URL.String(), 200)}
	t.lastNet = time.Now()
	t.mu.Unlock()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		t.done(id)
		return nil, err
	}
	resp.Body = &countingBody{rc: resp.Body, t: t, id: id}
	return resp, nil
}

func (t *countingTransport) done(id uint64) {
	t.mu.Lock()
	delete(t.active, id)
	t.lastNet = time.Now()
	t.mu.Unlock()
}

func (t *countingTransport) state() (int, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for id, r := range t.active {
		if time.Since(r.t) < inflightMax {
			n++
		} else {
			if len(t.expired) < 40 {
				t.expired = append(t.expired, r.what)
			}
			delete(t.active, id)
		}
	}
	return n, t.lastNet
}

type countingBody struct {
	rc   io.ReadCloser
	t    *countingTransport
	id   uint64
	once sync.Once
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.t.mu.Lock()
		b.t.lastNet = time.Now()
		b.t.mu.Unlock()
	}
	if err != nil {
		b.once.Do(func() { b.t.done(b.id) })
	}
	return n, err
}

func (b *countingBody) Close() error {
	b.once.Do(func() { b.t.done(b.id) })
	return b.rc.Close()
}

// oursDriver drives an in-process engine.Page (Driver).
type oursDriver struct {
	p     *engine.Page
	tr    *loopTracer
	net   *countingTransport
	token string
	url   atomic.Value // current document URL (string), for diagnostics

	mu       sync.Mutex
	waiters  map[string]chan string
	seq      int
	jsErrors []string

	loads      atomic.Int32
	loading    atomic.Bool
	navStart   atomic.Int64 // UnixNano of the first navigation
	firstFrame atomic.Int64 // UnixNano of the first frame after it

	instrumented bool
	outDir       string
	run          int
	profFile     *os.File
	profStep     int
	profPaths    map[int]string
	profCPU      map[int]time.Duration // process CPU of each profiled interval
	rtCur        int                   // step of the open runtime-metrics interval (-1 none)
	rt0          [9]float64
	rtBy         map[int]StepRuntime
	profCPU0     time.Duration
}

func (od *oursDriver) console(level, msg string) {
	rest, ok := strings.CutPrefix(msg, od.token)
	if !ok {
		// a script terminated by the time or memory limit is a failure too
		// (the page waits forever for a result that never comes)
		if level == "error" && strings.HasPrefix(msg, "Uncaught") || level == "warn" && strings.HasPrefix(msg, "Script terminated") {
			od.mu.Lock()
			if len(od.jsErrors) < 200 {
				od.jsErrors = append(od.jsErrors, trunc(msg, 300))
			}
			od.mu.Unlock()
		}
		return
	}
	id, payload, _ := strings.Cut(rest, ":")
	od.mu.Lock()
	ch := od.waiters[id]
	delete(od.waiters, id)
	od.mu.Unlock()
	if ch != nil {
		ch <- payload
	}
}

func jsStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (od *oursDriver) Navigate(ctx context.Context, url string) error {
	od.navStart.CompareAndSwap(0, time.Now().UnixNano())
	od.p.Navigate(url)
	return nil
}

// Eval runs expr in the page; the (awaited) result travels back through
// console.log tagged with a random token, using the pristine helpers the
// replay server's script saved (window.__pb).
func (od *oursDriver) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	ctx, cancel := boundCtx(ctx)
	defer cancel()
	od.mu.Lock()
	od.seq++
	id := fmt.Sprint(od.seq)
	ch := make(chan string, 1)
	od.waiters[id] = ch
	od.mu.Unlock()
	tag := jsStr(od.token + id + ":")
	src := `(function(){var K=window.__pb||{J:JSON.stringify,log:function(m){console.log(m)},P:Promise};` +
		`function out(s){K.log(` + tag + `+s.split('%').join('\\u0025'))}` +
		`try{K.P.resolve((0,eval)(` + jsStr("("+expr+"\n)") + `)).then(function(v){var s;try{s=K.J(v===undefined?null:v)}catch(e){s='null'}out('='+(s===undefined?'null':s))},` +
		`function(e){out('!'+String(e&&e.message!==undefined?e.message:e))})}catch(e){out('!'+String(e&&e.message!==undefined?e.message:e))}})()`
	// Page.Eval may block while the event loop is stuck in a long task;
	// the select below must still honour ctx
	go od.p.Eval(src)
	select {
	case s := <-ch:
		if rest, ok := strings.CutPrefix(s, "!"); ok {
			return nil, fmt.Errorf("evaluation threw: %s", rest)
		}
		return json.RawMessage(strings.TrimPrefix(s, "=")), nil
	case <-ctx.Done():
		od.mu.Lock()
		delete(od.waiters, id)
		od.mu.Unlock()
		u, _ := od.url.Load().(string)
		return nil, fmt.Errorf("evaluation timed out (page at %s)", trunc(u, 160))
	}
}

func px(v float64) int { return int(v + 0.5) }

// errorCount and errorAt implement jsErrorer: uncaught page errors so far.
func (od *oursDriver) errorCount() int {
	od.mu.Lock()
	defer od.mu.Unlock()
	return len(od.jsErrors)
}

func (od *oursDriver) errorAt(i int) string {
	od.mu.Lock()
	defer od.mu.Unlock()
	if i < len(od.jsErrors) {
		return od.jsErrors[i]
	}
	return ""
}

func (od *oursDriver) Mouse(ctx context.Context, kind string, x, y float64) error {
	ev := platform.MouseEvent{X: px(x), Y: px(y), Kind: platform.MouseMove}
	switch kind {
	case "down":
		ev.Kind, ev.Buttons = platform.MouseDown, 1
	case "up":
		ev.Kind = platform.MouseUp
	}
	od.p.SendInput(ev)
	return nil
}

func (od *oursDriver) Wheel(ctx context.Context, x, y, dx, dy float64) error {
	od.p.SendInput(platform.WheelEvent{X: px(x), Y: px(y), DX: dx, DY: dy, DeltaMode: platform.DeltaPixel})
	return nil
}

func (od *oursDriver) Key(ctx context.Context, k KeySpec) error {
	od.p.SendInput(platform.KeyEvent{Key: k.Key, Code: k.Code, Text: k.Text, Down: true})
	od.p.SendInput(platform.KeyEvent{Key: k.Key, Code: k.Code, Down: false})
	return nil
}

func (od *oursDriver) Sample(ctx context.Context) Sample {
	n, last := od.net.state()
	return Sample{Busy: od.tr.mainCPU(), Inflight: n, LastNet: last, Loads: int(od.loads.Load())}
}

func (od *oursDriver) CPU() (time.Duration, time.Duration) { return od.tr.mainCPU(), selfCPU() }

func (od *oursDriver) StepBoundary(ctx context.Context, i int, name string) {
	od.rtStep(i)
	if !od.instrumented {
		return
	}
	if od.profFile != nil {
		pprof.StopCPUProfile()
		od.profFile.Close()
		od.profFile = nil
		od.profCPU[od.profStep] = selfCPU() - od.profCPU0
	}
	if i < 0 {
		return
	}
	path := filepath.Join(od.outDir, fmt.Sprintf("ours-cpu-%d-step%02d.pprof", od.run, i))
	f, err := os.Create(path)
	if err != nil {
		return
	}
	// 200 Hz instead of 100 Hz: steps are short. Not more: per-thread
	// CPU timers fire at most once per kernel tick (CONFIG_HZ=250 on the
	// lab hosts) while each sample is booked as 1/rate, so higher rates
	// under-count. Phases are scaled to the measured process CPU anyway
	// (StartCPUProfile then warns that the rate is already set, harmlessly).
	runtime.SetCPUProfileRate(200)
	if pprof.StartCPUProfile(f) != nil {
		f.Close()
		return
	}
	od.profFile = f
	od.profPaths[i] = path
	od.profStep, od.profCPU0 = i, selfCPU()
}

// rtSamples are the Go runtime metrics recorded per step (all runs).
var rtSamples = []metrics.Sample{
	{Name: "/gc/heap/allocs:bytes"},
	{Name: "/cpu/classes/gc/total:cpu-seconds"},
	{Name: "/gc/cycles/total:gc-cycles"},
	{Name: "/gc/heap/live:bytes"},
	{Name: "/cpu/classes/gc/mark/assist:cpu-seconds"},
	{Name: "/cpu/classes/gc/mark/dedicated:cpu-seconds"},
	{Name: "/cpu/classes/gc/mark/idle:cpu-seconds"},
	{Name: "/cpu/classes/gc/pause:cpu-seconds"},
	{Name: "/gc/heap/allocs:objects"},
}

// settleWait is how long after the last step the child reads its
// settled resident size.
const settleWait = 6 * time.Second

// maxSTW returns the upper bound (ms) of the highest non-empty bucket of
// the stop-the-world GC pause histogram.
func maxSTW() float64 {
	s := []metrics.Sample{{Name: "/sched/pauses/total/gc:seconds"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindFloat64Histogram {
		return 0
	}
	h := s[0].Value.Float64Histogram()
	for i := len(h.Counts) - 1; i >= 0; i-- {
		if h.Counts[i] > 0 {
			ub := h.Buckets[i+1]
			if math.IsInf(ub, 1) {
				ub = h.Buckets[i]
			}
			return math.Round(ub*1e5) / 100
		}
	}
	return 0
}

// rtLive is the index of the live heap in rtSamples (a level, not a
// counter).
const rtLive = 3

func rtRead() [9]float64 {
	metrics.Read(rtSamples)
	var v [9]float64
	for i, s := range rtSamples {
		switch s.Value.Kind() {
		case metrics.KindUint64:
			v[i] = float64(s.Value.Uint64())
		case metrics.KindFloat64:
			v[i] = s.Value.Float64()
		}
	}
	return v
}

// rtStep closes the runtime-metrics interval of the previous step and
// opens step i's (i < 0: end).
func (od *oursDriver) rtStep(i int) {
	now := rtRead()
	if od.rtCur >= 0 {
		d := now
		for k := range d {
			if k != rtLive {
				d[k] -= od.rt0[k]
			}
		}
		msec := func(s float64) float64 { return math.Round(s*1e4) / 10 }
		od.rtBy[od.rtCur] = StepRuntime{AllocMB: math.Round(d[0]/1e5) / 10, GCCPU: math.Round(d[1] * 1e3), GCCycles: int(d[2]), LiveMB: math.Round(now[3]/1e5) / 10,
			Assist: msec(d[4]), Dedicated: msec(d[5]), Idle: msec(d[6]), Pause: msec(d[7]), AllocObjs: math.Round(d[8]/1e4) / 100}
	}
	od.rtCur, od.rt0 = i, now
}

// ChildMain runs a scenario in our engine as the child process: it reads
// a childConfig from stdin and prints the RunResult. It returns the exit
// code.
// childRuntimeSetup configures the Go runtime of the child like
// cmd/browser (runtime_tuning.go); nil leaves the defaults.
var childRuntimeSetup func()

func ChildMain() int {
	if childRuntimeSetup != nil {
		childRuntimeSetup()
	}
	var cfg childConfig
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		fmt.Fprintln(os.Stderr, "perfbench child: bad config:", err)
		return 2
	}
	res := childRun(cfg)
	b, _ := json.Marshal(res)
	fmt.Fprintf(os.Stdout, "\n%s%s\n", resultPrefix, b)
	return 0
}

func childRun(cfg childConfig) (res RunResult) {
	res = RunResult{Browser: "ours", Scenario: cfg.Scenario.Name, Run: cfg.Run, Instrumented: cfg.Instrumented}
	start := time.Now()
	defer func() { res.WallSecs = time.Since(start).Seconds() }()
	defer func() {
		if r := recover(); r != nil {
			res.Error = fmt.Sprintf("panic: %v", r)
		}
	}()
	oracle.HideScrollbars() // as Chromium --hide-scrollbars
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cfg.CAPEM)
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			target := cfg.TLSAddr
			if _, port, _ := net.SplitHostPort(addr); port == "80" {
				target = cfg.HTTPAddr
			}
			if cfg.Direct {
				target = addr // benchmarks: a plain loopback server
			}
			return dialer.DialContext(ctx, "tcp", target)
		},
		TLSClientConfig:        &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		MaxIdleConnsPerHost:    6,
		MaxResponseHeaderBytes: 256 << 10,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  30 * time.Second,
		IdleConnTimeout:        90 * time.Second,
	}
	ct := &countingTransport{base: base, active: map[uint64]inflightReq{}}
	loader := netload.NewLoader()
	loader.Client = &http.Client{Transport: ct}
	loader.HSTS = nil
	var tok [8]byte
	for i := range tok {
		tok[i] = byte(rand.IntN(256))
	}
	od := &oursDriver{tr: newLoopTracer(), net: ct, token: "\x01pb-" + hex.EncodeToString(tok[:]) + ":",
		waiters: map[string]chan string{}, instrumented: cfg.Instrumented, outDir: cfg.OutDir, run: cfg.Run, profPaths: map[int]string{}, profCPU: map[int]time.Duration{}, rtCur: -1, rtBy: map[int]StepRuntime{}}
	od.tr.labels = cfg.Instrumented
	ua := cfg.UA
	if ua == "" {
		ua = RecordUA
	}
	od.p = engine.NewPage(engine.Config{
		Width: cfg.Opts.Width, Height: cfg.Opts.Height, DPR: 1,
		Loader:           loader,
		ScriptingEnabled: true,
		UserAgent:        ua,
		OnConsole:        od.console,
		OnDialog:         func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab:        func(string) {},
		OnURL:            func(u string) { od.url.Store(u) },
		Tracer:           od.tr,
		OnLoading: func(l bool) {
			if od.loading.Swap(l) && !l {
				od.loads.Add(1)
			}
		},
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			if ns := od.navStart.Load(); ns != 0 && od.firstFrame.Load() == 0 {
				od.firstFrame.Store(time.Now().UnixNano())
			}
		},
		// Chromium never terminates a long task, and single JetStream tasks
		// (WSL, typescript-lib) run for minutes here: let the step timeouts
		// bound runs instead of the engine's 30 s default.
		ScriptTimeLimit: 15 * time.Minute,
		// Chromium does not animate CDP wheel events (precise pixel
		// deltas): wheel scrolls jump here too
		NoSmoothScroll: true,
	})
	defer od.p.Close()
	ictx, ic := context.WithTimeout(context.Background(), 10*time.Second)
	od.p.WaitIdle(ictx)
	ic()
	od.p.SendInput(platform.FocusEvent{Focused: true})
	od.loads.Store(0)
	o := cfg.Opts
	total := time.Duration(len(cfg.Scenario.Steps)+2) * (o.Cap + 30*time.Second)
	for _, st := range cfg.Scenario.Steps {
		total += st.Timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), total)
	defer cancel()
	runScenario(ctx, od, cfg.Scenario, o, &res)
	// why the page scrolled on the loop (no tile cache, declined wheel
	// events): engine ScrollStats, in the run's stderr log
	od.p.Do(ctx, func(d *engine.Doc) { fmt.Fprintf(os.Stderr, "scroll-stats: %s\n", d.ScrollStats()) })
	if ff, ns := od.firstFrame.Load(), od.navStart.Load(); ff != 0 && ns != 0 {
		res.FirstFrame = ms(time.Duration(ff - ns))
	}
	res.Spans = od.tr.spans()
	od.mu.Lock()
	res.JSErrors = append([]string(nil), od.jsErrors...)
	ct.mu.Lock()
	res.Expired = append([]string(nil), ct.expired...)
	ct.mu.Unlock()
	od.mu.Unlock()
	res.PeakRSSKB = statusKB(0, "status", "VmHWM")
	res.MaxSTWms = maxSTW()
	// steady state: the page is quiet after its last step; what the GC
	// policy keeps resident a few seconds later
	time.Sleep(settleWait)
	res.SettledRSSKB = statusKB(0, "status", "VmRSS")
	if cfg.Instrumented && cfg.OutDir != "" {
		// Whole-run allocation profile (runtime default sampling, one
		// sample per 512 KB): go tool pprof -sample_index=alloc_space.
		if f, err := os.Create(filepath.Join(cfg.OutDir, fmt.Sprintf("ours-allocs-%d.pprof", cfg.Run))); err == nil {
			if pprof.Lookup("allocs").WriteTo(f, 0) == nil {
				res.Files = append(res.Files, filepath.Base(f.Name()))
			}
			f.Close()
		}
	}
	for i := range res.Steps {
		if r, ok := od.rtBy[i]; ok {
			res.Steps[i].Runtime = &r
		}
	}
	if cfg.Instrumented {
		for i := range res.Steps {
			if p := od.profPaths[i]; p != "" {
				res.Files = append(res.Files, filepath.Base(p))
				if st, err := analyzeProfile(p); err == nil && st.total > 0 {
					f := 1.0
					if c := ms(od.profCPU[i]); c > 0 {
						f = c / st.total
						res.Steps[i].ProfCoverage = math.Round(st.total/c*1000) / 1000
					}
					res.Steps[i].Phases = scaleMS(st.phases, f)
					res.Steps[i].SpanPhases = scaleMS(st.spanPh, f)
					res.Steps[i].ProfTruncated = math.Round(st.truncated*1000) / 1000
					res.Steps[i].MainAlloc = math.Round(st.mainAlloc*f*10) / 10
				}
			}
		}
	}
	return res
}

// oursRunConfig configures a run of our engine in a child process.
type oursRunConfig struct {
	Exe          string // this binary (os.Executable)
	Server       *Server
	CA           *CA
	Instrumented bool
	OutDir       string
	Opts         runOpts
	Env          []string
}

// runOurs runs sc once in a fresh child process.
func runOurs(ctx context.Context, cfg oursRunConfig, sc Scenario, run int) (res RunResult) {
	res = RunResult{Browser: "ours", Scenario: sc.Name, Run: run, Instrumented: cfg.Instrumented}
	cc := childConfig{Scenario: sc, Run: run, Instrumented: cfg.Instrumented, OutDir: cfg.OutDir, Opts: cfg.Opts}
	if cfg.Server != nil {
		cc.TLSAddr, cc.HTTPAddr, cc.CAPEM = cfg.Server.TLSAddr(), cfg.Server.HTTPAddr(), cfg.CA.CertPEM
	} else {
		cc.Direct = true
	}
	in, _ := json.Marshal(cc)
	limit := time.Duration(len(sc.Steps)+3) * (cfg.Opts.Cap + 40*time.Second)
	for _, st := range sc.Steps {
		limit += st.Timeout
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(cctx, cfg.Exe, ChildFlag)
	cmd.Stdin = bytes.NewReader(in)
	cmd.Env = append(os.Environ(), cfg.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = 15 * time.Second // after a kill, do not wait on the pipes forever
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 64 << 10}
	out, err := cmd.Output()
	sc2 := bufio.NewScanner(bytes.NewReader(out))
	sc2.Buffer(make([]byte, 1<<20), 64<<20)
	found := false
	for sc2.Scan() {
		if rest, ok := strings.CutPrefix(sc2.Text(), resultPrefix); ok {
			if json.Unmarshal([]byte(rest), &res) == nil {
				found = true
			}
		}
	}
	if cmd.ProcessState != nil {
		if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && int64(ru.Maxrss) > res.PeakRSSKB {
			res.PeakRSSKB = int64(ru.Maxrss) // int32 on 32-bit
		}
	}
	if !found {
		msg := "child failed"
		if err != nil {
			msg += ": " + err.Error()
		}
		if cctx.Err() != nil {
			msg = "child timed out"
		}
		tail := stderr.String()
		if strings.Contains(tail, "SIGQUIT: quit") {
			// killed by a watchdog for hanging: the tail is a goroutine dump
			tail = fmt.Sprintf("(hung; goroutine dump in ours-stderr-%d.txt)", run)
		}
		if len(tail) > 600 {
			tail = tail[len(tail)-600:]
		}
		res.Error = msg + " " + strings.TrimSpace(tail)
	}
	if cfg.OutDir != "" && stderr.Len() > 0 {
		os.WriteFile(filepath.Join(cfg.OutDir, fmt.Sprintf("ours-stderr-%d.txt", run)), stderr.Bytes(), 0o644)
	}
	return res
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	q := p
	if len(q) > l.n {
		q = q[:l.n]
	}
	l.n -= len(q)
	l.w.Write(q)
	return len(p), nil
}

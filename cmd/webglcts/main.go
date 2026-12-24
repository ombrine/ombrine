//go:build linux

// Command webglcts runs the Khronos WebGL conformance suite against our
// engine, headlessly, one fresh engine.Page per test file, and records
// pass/fail per file like the WPT runs. Developer tool: never linked into
// the browser.
//
// The suite is never vendored. Make a shallow clone (on a lab host):
//
//	git clone --depth 1 https://github.com/KhronosGroup/WebGL ~/webgl
//
// Usage:
//
//	go build -o /tmp/webglcts ./cmd/webglcts
//	webglcts -cts ~/webgl/sdk/tests -out DIR                 # WebGL 1 (conformance/) and WebGL 2 (conformance2/)
//	webglcts -cts ... -suite webgl1 conformance/glsl         # one suite, path prefixes
//	webglcts -from DIR/results.jsonl -base OLD/results.jsonl # summary and per-file diff of earlier runs
//
// Each test page gets a small harness object injected before its scripts
// (window.webglTestHarness, which js-test-pre.js reports to when the page
// is its own parent). A file passes when it finishes with no failed
// assertion; it times out when it never calls notifyFinished.
//
// The M1 gate is the per-file pass rate over the core directories
// (coreDirs).
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/gfx/text"
	"browser/js"
	"browser/netload"
	gpuclient "browser/platform/gpu/client"
	gpuhelper "browser/platform/gpu/helper"
	_ "browser/platform/gpu/helper/glesbackend" // the GPU server for the helper role (purego, helper only)
	"browser/webgl"
)

// coreDirs are the directories of the M1 gate (per-file pass rate >= 85%).
var coreDirs = []string{
	"conformance/glsl", "conformance/ogles", "conformance/rendering", "conformance/buffers",
	"conformance/textures/misc", "conformance/context", "conformance/state", "conformance/uniforms",
	"conformance/attribs",
	"conformance2/glsl3", "conformance2/rendering", "conformance2/buffers", "conformance2/textures/misc",
	"conformance2/context", "conformance2/state", "conformance2/uniforms", "conformance2/attribs",
}

// Result is the outcome of one test file.
type Result struct {
	File    string   `json:"file"`
	Suite   string   `json:"suite"`  // webgl1 or webgl2
	Status  string   `json:"status"` // PASS FAIL TIMEOUT CRASH
	Pass    int      `json:"pass"`
	Fail    int      `json:"fail"`
	Skip    int      `json:"skip,omitempty"`
	Dur     float64  `json:"dur"`
	Fails   []string `json:"fails,omitempty"`
	Errors  []string `json:"errors,omitempty"`
	Message string   `json:"message,omitempty"`
}

type suite struct {
	name    string
	version string // harness version for --min/--max-version filtering
	major   int    // webglVersion URL option
	list    string // top-level list file
}

var suites = []suite{
	{"webgl1", "1.0.4", 1, "conformance/00_test_list.txt"},
	{"webgl2", "2.0.1", 2, "conformance2/00_test_list.txt"},
}

func main() {
	// The sandboxed GPU helper role: GPU WebGL (BROWSER_GPU=1) re-executes
	// this binary (platform/gpu/client); it never returns.
	if gpuhelper.IsHelperInvocation() {
		gpuhelper.Main()
		return
	}
	cts := flag.String("cts", os.Getenv("BROWSER_WEBGL_CTS"), "WebGL sdk/tests directory")
	suiteFlag := flag.String("suite", "webgl1,webgl2", "suites to run")
	jobs := flag.Int("j", max(1, runtime.GOMAXPROCS(0)/4), "parallel pages")
	timeout := flag.Duration("timeout", 120*time.Second, "per-file timeout")
	out := flag.String("out", "", "output directory (results.jsonl, summary.txt)")
	from := flag.String("from", "", "summarize an earlier results.jsonl instead of running")
	base := flag.String("base", "", "earlier results.jsonl to diff against")
	limit := flag.Int("limit", 0, "run at most N files")
	shard := flag.String("shard", "", "i/n: run every n-th file starting at i")
	verbose := flag.Bool("v", false, "print every result")
	list := flag.Bool("list", false, "list the files and exit")
	fps := flag.String("fps", "", "measure the requestAnimationFrame rate of this URL instead (real-site runs)")
	size := flag.String("size", "1920x1080", "viewport for -fps (device px; CSS size is this divided by -dpr)")
	dpr := flag.Float64("dpr", 1, "device pixel ratio for -fps")
	secs := flag.Duration("measure", 10*time.Second, "measurement window for -fps (after -warmup)")
	warm := flag.Duration("warmup", 15*time.Second, "warm-up time for -fps")
	shot := flag.String("shot", "", "PNG file for a final screenshot in -fps mode")
	cpuprof := flag.String("cpuprofile", "", "write a CPU profile of the -fps measurement window to this file")
	flag.Parse()
	if *fps != "" {
		var w, h int
		if _, err := fmt.Sscanf(*size, "%dx%d", &w, &h); err != nil || w <= 0 || h <= 0 {
			fatal(fmt.Errorf("bad -size %q", *size))
		}
		measureFPS(*fps, w, h, *dpr, *warm, *secs, *shot, *cpuprof)
		if os.Getenv("BROWSER_GPU") == "1" {
			fmt.Print(gpuSummary())
		}
		return
	}

	var results []Result
	if *from != "" {
		var err error
		results, err = readResults(*from)
		if err != nil {
			fatal(err)
		}
	} else {
		if *cts == "" {
			fatal(fmt.Errorf("-cts DIR required"))
		}
		var files []testFile
		for _, s := range suites {
			if !hasWord(*suiteFlag, s.name) {
				continue
			}
			fs, err := collect(*cts, s, s.list, 0)
			if err != nil {
				fatal(err)
			}
			for _, f := range fs {
				if matchArgs(f.path, flag.Args()) {
					files = append(files, f)
				}
			}
		}
		if *shard != "" {
			var i, n int
			if _, err := fmt.Sscanf(*shard, "%d/%d", &i, &n); err != nil || n <= 0 || i < 0 || i >= n {
				fatal(fmt.Errorf("bad -shard %q", *shard))
			}
			var keep []testFile
			for k, f := range files {
				if k%n == i {
					keep = append(keep, f)
				}
			}
			files = keep
		}
		if *limit > 0 && len(files) > *limit {
			files = files[:*limit]
		}
		if *list {
			for _, f := range files {
				fmt.Println(f.suite.name, f.path)
			}
			return
		}
		results = run(*cts, files, *jobs, *timeout, *out, *verbose)
	}
	sum := summarize(results)
	if *from == "" && os.Getenv("BROWSER_GPU") == "1" {
		sum += gpuSummary()
	}
	if *base != "" {
		old, err := readResults(*base)
		if err != nil {
			fatal(err)
		}
		sum += diff(old, results)
	}
	fmt.Print(sum)
	if *out != "" {
		os.MkdirAll(*out, 0o755)
		os.WriteFile(filepath.Join(*out, "summary.txt"), []byte(sum), 0o644)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "webglcts:", err)
	os.Exit(2)
}

func hasWord(list, w string) bool {
	for _, s := range strings.Split(list, ",") {
		if strings.TrimSpace(s) == w {
			return true
		}
	}
	return false
}

func matchArgs(p string, args []string) bool {
	if len(args) == 0 {
		return true
	}
	for _, a := range args {
		if strings.HasPrefix(p, strings.TrimSuffix(a, "/")) {
			return true
		}
	}
	return false
}

type testFile struct {
	suite suite
	path  string // relative to sdk/tests, slash-separated
}

// collect expands a 00_test_list.txt recursively with the harness's
// --min-version/--max-version rules.
func collect(root string, s suite, list string, depth int) ([]testFile, error) {
	if depth > 16 {
		return nil, fmt.Errorf("%s: list nesting too deep", list)
	}
	f, err := os.Open(filepath.Join(root, filepath.FromSlash(list)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dir := path.Dir(list)
	var outFiles []testFile
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		ok := true
		var name string
		for i := 0; i < len(fields); i++ {
			switch fields[i] {
			case "--min-version":
				if i+1 < len(fields) {
					ok = ok && cmpVersion(s.version, fields[i+1]) >= 0
					i++
				}
			case "--max-version":
				if i+1 < len(fields) {
					ok = ok && cmpVersion(s.version, fields[i+1]) <= 0
					i++
				}
			case "--slow":
			default:
				name = fields[i]
			}
		}
		if !ok || name == "" {
			continue
		}
		p := path.Join(dir, name)
		if strings.HasSuffix(name, ".txt") {
			sub, err := collect(root, s, p, depth+1)
			if err != nil {
				return nil, err
			}
			outFiles = append(outFiles, sub...)
			continue
		}
		outFiles = append(outFiles, testFile{suite: s, path: p})
	}
	return outFiles, sc.Err()
}

func cmpVersion(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

const token = "\x01webglcts:"

// harness is injected at the start of every test page.
const harness = `<script>(function(){var T=%q;var p=0,f=0,s=0,fails=[];` +
	`window.webglTestHarness={reportResults:function(u,ok,msg,skipped){if(skipped){s++;return}if(ok){p++}else{f++;if(fails.length<40)fails.push(String(msg).slice(0,400))}},` +
	`notifyFinished:function(u){console.log(T+JSON.stringify({p:p,f:f,s:s,fails:fails}).split('%%').join('\\u0025'))}};})();</script>`

var headRe = regexp.MustCompile(`(?i)<head[^>]*>`)

func serve(root string) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	fs := http.FileServer(http.Dir(root))
	inject := fmt.Sprintf(harness, token)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		if strings.HasSuffix(p, ".html") && (strings.HasPrefix(p, "/conformance") || strings.HasPrefix(p, "/deqp")) {
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(p, "/"))))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			s := string(b)
			if loc := headRe.FindStringIndex(s); loc != nil {
				s = s[:loc[1]] + inject + s[loc[1]:]
			} else {
				s = inject + s
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(s))
			return
		}
		fs.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String(), func() { srv.Close() }, nil
}

func run(root string, files []testFile, jobs int, timeout time.Duration, outDir string, verbose bool) []Result {
	base, stop, err := serve(root)
	if err != nil {
		fatal(err)
	}
	defer stop()
	limit := int64(jobs) * (1 << 30)
	js.SetProcessMemoryLimit(max(limit, 2<<30))
	debug.SetMemoryLimit(max(limit, 2<<30) * 5 / 4)
	fonts := text.NewFontDB()

	var jl *os.File
	if outDir != "" {
		os.MkdirAll(outDir, 0o755)
		jl, err = os.Create(filepath.Join(outDir, "results.jsonl"))
		if err != nil {
			fatal(err)
		}
		defer jl.Close()
	}
	ch := make(chan testFile)
	var mu sync.Mutex
	var results []Result
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range ch {
				r := runOne(base, f, fonts, timeout)
				mu.Lock()
				results = append(results, r)
				if jl != nil {
					b, _ := json.Marshal(r)
					jl.Write(append(b, '\n'))
				}
				if verbose || r.Status != "PASS" {
					fmt.Fprintf(os.Stderr, "[%d/%d %s] %-7s %s %s (%d/%d) %.1fs %s\n", len(results), len(files),
						time.Since(start).Truncate(time.Second), r.Status, r.Suite, r.File, r.Pass, r.Pass+r.Fail, r.Dur, firstOf(r))
				}
				mu.Unlock()
			}
		}()
	}
	for _, f := range files {
		ch <- f
	}
	close(ch)
	wg.Wait()
	return results
}

func firstOf(r Result) string {
	if r.Message != "" {
		return clip(r.Message, 160)
	}
	if len(r.Fails) > 0 {
		return clip(r.Fails[0], 160)
	}
	if len(r.Errors) > 0 {
		return clip(r.Errors[0], 160)
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

func runOne(base string, f testFile, fonts *text.FontDB, timeout time.Duration) (res Result) {
	res = Result{File: f.path, Suite: f.suite.name}
	t0 := time.Now()
	done := make(chan struct{})
	var mu sync.Mutex
	var once sync.Once
	defer func() {
		if x := recover(); x != nil {
			res.Status, res.Message = "CRASH", fmt.Sprint("runner panic: ", x)
		}
		res.Dur = time.Since(t0).Seconds()
	}()
	l := netload.NewLoader()
	l.HSTS = nil
	l.AllowPrivateNetwork = true
	p := engine.NewPage(engine.Config{
		Width: 800, Height: 600, DPR: 1,
		Loader:           l,
		Fonts:            fonts,
		ScriptingEnabled: true,
		ScriptTimeLimit:  timeout,
		NoTileCache:      true,
		// Frames must be produced: tests wait for compositing and check
		// the WebGL presentation rules (preserveDrawingBuffer).
		OnFrame:   func(*image.RGBA, image.Rectangle) {},
		OnDialog:  func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab: func(string) {},
		OnConsole: func(level, msg string) {
			mu.Lock()
			defer mu.Unlock()
			if rest, ok := strings.CutPrefix(msg, token); ok {
				var d struct {
					P, F, S int
					Fails   []string
				}
				if json.Unmarshal([]byte(rest), &d) == nil {
					res.Pass, res.Fail, res.Skip, res.Fails = d.P, d.F, d.S, d.Fails
					once.Do(func() { close(done) })
				}
				return
			}
			if level == "error" && len(res.Errors) < 10 {
				res.Errors = append(res.Errors, clip(msg, 300))
			}
		},
	})
	defer func() {
		c := make(chan struct{})
		go func() { p.Close(); close(c) }()
		select {
		case <-c:
		case <-time.After(15 * time.Second):
		}
	}()
	u := base + "/" + f.path
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	p.Navigate(u + sep + "webglVersion=" + strconv.Itoa(f.suite.major))
	tm := time.NewTimer(timeout)
	defer tm.Stop()
	select {
	case <-done:
	case <-tm.C:
		mu.Lock()
		res.Status = "TIMEOUT"
		mu.Unlock()
	}
	var panics int
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	p.Do(ctx, func(d *engine.Doc) { panics = d.PanicCount() })
	cancel()
	mu.Lock()
	defer mu.Unlock()
	switch {
	case panics > 0:
		res.Status, res.Message = "CRASH", fmt.Sprintf("engine recovered %d panic(s)", panics)
	case res.Status == "TIMEOUT":
	case res.Fail == 0:
		res.Status = "PASS"
	default:
		res.Status = "FAIL"
	}
	return res
}

// measureFPS loads url and reports requestAnimationFrame callbacks and
// presented frames per second over the window.
func measureFPS(url string, w, h int, dpr float64, warm, window time.Duration, shot, cpuprof string) {
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	var mu sync.Mutex
	frames := 0
	wantShot := false
	var last *image.RGBA
	got := make(chan string, 4)
	p := engine.NewPage(engine.Config{
		Width: w, Height: h, DPR: dpr,
		Loader:           l,
		Fonts:            text.NewFontDB(),
		ScriptingEnabled: true,
		ScriptTimeLimit:  time.Minute,
		OnDialog:         func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab:        func(string) {},
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			frames++
			if wantShot && last == nil {
				last = image.NewRGBA(img.Rect)
				copy(last.Pix, img.Pix)
			}
			mu.Unlock()
		},
		OnConsole: func(level, msg string) {
			if rest, ok := strings.CutPrefix(msg, token); ok {
				got <- rest
				return
			}
			if level == "error" || level == "warn" {
				fmt.Fprintln(os.Stderr, "console."+level+":", clip(msg, 300))
			}
		},
	})
	defer p.Close()
	p.Navigate(url)
	time.Sleep(warm)
	// read installs (once) an rAF counter and draw-call hooks and returns
	// the number of rAF ticks and of ticks in which the page drew with
	// WebGL (frames whose pixels did not change are not presented, so
	// OnFrame undercounts a static scene that is still re-rendered)
	read := func() (n, g float64) {
		tok, _ := json.Marshal(token)
		p.Eval(`(function(){if(!window.__rafN){window.__rafN=0;window.__glN=0;window.__glD=0;
for(const C of [window.WebGLRenderingContext,window.WebGL2RenderingContext]){if(!C)continue;
for(const m of ["drawArrays","drawElements","drawArraysInstanced","drawElementsInstanced","drawRangeElements","drawArraysInstancedANGLE","drawElementsInstancedANGLE","clear"]){const f=C.prototype[m];if(f)C.prototype[m]=function(){window.__glD=1;return f.apply(this,arguments)}}}
(function t(){window.__rafN++;if(window.__glD){window.__glN++;window.__glD=0}requestAnimationFrame(t)})()}
console.log(` + string(tok) + `+window.__rafN+" "+window.__glN)})()`)
		select {
		case v := <-got:
			a, b, _ := strings.Cut(v, " ")
			n, _ = strconv.ParseFloat(a, 64)
			g, _ = strconv.ParseFloat(b, 64)
		case <-time.After(30 * time.Second):
			fmt.Fprintln(os.Stderr, "webglcts: page loop unresponsive")
		}
		return n, g
	}
	read() // install
	time.Sleep(time.Second)
	r0, g0 := read()
	mu.Lock()
	f0 := frames
	mu.Unlock()
	t0 := time.Now()
	if cpuprof != "" {
		if f, err := os.Create(cpuprof); err == nil {
			if pprof.StartCPUProfile(f) == nil {
				defer f.Close()
				time.AfterFunc(window, pprof.StopCPUProfile)
			}
		}
	}
	time.Sleep(window)
	r1, g1 := read()
	el := time.Since(t0).Seconds()
	mu.Lock()
	f1 := frames
	wantShot = shot != ""
	mu.Unlock()
	fmt.Printf("%s %dx%d@%gx: rAF %.1f/s, GL frames %.1f/s, presented %.1f/s over %.1fs\n", url, w, h, dpr, (r1-r0)/el, (g1-g0)/el, float64(f1-f0)/el, el)
	var img *image.RGBA
	for i := 0; shot != "" && i < 50 && img == nil; i++ {
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		img = last
		mu.Unlock()
	}
	if img != nil {
		if f, err := os.Create(shot); err == nil {
			png.Encode(f, img)
			f.Close()
		}
	}
}

func readResults(name string) ([]Result, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rs []Result
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var r Result
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.File != "" {
			rs = append(rs, r)
		}
	}
	return rs, sc.Err()
}

type tally struct{ files, pass, asserts, assertPass int }

func (t tally) String() string {
	pct := func(a, b int) float64 {
		if b == 0 {
			return 0
		}
		return 100 * float64(a) / float64(b)
	}
	return fmt.Sprintf("%5d/%-5d files %5.1f%%   %7d/%-7d asserts %5.1f%%", t.pass, t.files, pct(t.pass, t.files),
		t.assertPass, t.asserts, pct(t.assertPass, t.asserts))
}

func (t *tally) add(r Result) {
	t.files++
	if r.Status == "PASS" {
		t.pass++
	}
	t.asserts += r.Pass + r.Fail
	t.assertPass += r.Pass
}

// dirOf groups results two directory levels deep (textures/misc gets
// three, as the gate needs it).
func dirOf(p string) string {
	parts := strings.Split(p, "/")
	n := 2
	if len(parts) > 3 && parts[1] == "textures" {
		n = 3
	}
	if len(parts)-1 < n {
		n = len(parts) - 1
	}
	return strings.Join(parts[:n], "/")
}

func summarize(rs []Result) string {
	var b strings.Builder
	dirs := map[string]*tally{}
	var all, core tally
	status := map[string]int{}
	for _, r := range rs {
		d := dirOf(r.File)
		if dirs[d] == nil {
			dirs[d] = &tally{}
		}
		dirs[d].add(r)
		all.add(r)
		status[r.Status]++
		for _, c := range coreDirs {
			if r.File == c || strings.HasPrefix(r.File, c+"/") {
				core.add(r)
				break
			}
		}
	}
	keys := make([]string, 0, len(dirs))
	for k := range dirs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%-36s %s\n", k, dirs[k])
	}
	fmt.Fprintf(&b, "%-36s %s\n", "ALL", all)
	fmt.Fprintf(&b, "%-36s %s  (M1 gate: files >= 85%%)\n", "CORE", core)
	var st []string
	for k, v := range status {
		st = append(st, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(st)
	fmt.Fprintf(&b, "status: %s\n", strings.Join(st, " "))
	return b.String()
}

func diff(old, cur []Result) string {
	om := map[string]Result{}
	for _, r := range old {
		om[r.Suite+" "+r.File] = r
	}
	var fixed, broke []string
	for _, r := range cur {
		o, ok := om[r.Suite+" "+r.File]
		if !ok {
			continue
		}
		if o.Status != "PASS" && r.Status == "PASS" {
			fixed = append(fixed, r.Suite+" "+r.File)
		}
		if o.Status == "PASS" && r.Status != "PASS" {
			broke = append(broke, r.Suite+" "+r.File+" ("+r.Status+")")
		}
	}
	sort.Strings(fixed)
	sort.Strings(broke)
	var b strings.Builder
	fmt.Fprintf(&b, "\nnewly passing: %d\n", len(fixed))
	for _, s := range fixed {
		b.WriteString("  + " + s + "\n")
	}
	fmt.Fprintf(&b, "regressed: %d\n", len(broke))
	for _, s := range broke {
		b.WriteString("  - " + s + "\n")
	}
	return b.String()
}

// gpuSummary reports how many contexts ran on the GPU helper
// (BROWSER_GPU=1 runs): a blocked or failing helper silently falls back
// to software, which the pass rates alone would not show.
func gpuSummary() string {
	g := webgl.ReadGPUCounters()
	ok, why := gpuclient.Available()
	var b strings.Builder
	fmt.Fprintf(&b, "GPU: %d contexts offered the GPU, %d ran on it, %d lost (LossGPU; %d shader translation failures); helper available now: %v %s\n",
		g.Offered, g.OnGPU, g.Lost, g.Emit, ok, why)
	keys := make([]string, 0, len(g.Details))
	for k := range g.Details {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return g.Details[keys[i]] > g.Details[keys[j]] })
	for _, k := range keys {
		fmt.Fprintf(&b, "  %5d  %s\n", g.Details[k], k)
	}
	return b.String()
}

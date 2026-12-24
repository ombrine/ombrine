// Command test262 runs the tc39/test262 conformance suite against the JS
// engine.
//
//	go run ./cmd/test262 -root /path/to/test262 [-j 8] [-timeout 10s]
//	    [-failures out.txt] [-depth 2] [dir-or-file ...]
//
// Paths are relative to <root>/test (default: language and built-ins).
// Each test runs in a fresh Runtime with a time and memory limit, in
// parallel. Tests that need features the engine deliberately lacks (see
// skipFeatures) are skipped. The summary lists pass rates per directory.
//
// The test files are treated as untrusted input: they run inside the
// engine only, and module imports are confined to the test262 tree.
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/js"
)

// skipFeatures are features the engine does not implement by design or
// that need host support the runner does not provide.
var skipFeatures = map[string]string{
	"Temporal":                           "not implemented",
	"ShadowRealm":                        "not implemented",
	"decorators":                         "not implemented",
	"cross-realm":                        "runner has no $262.createRealm",
	"tail-call-optimization":             "no proper tail calls",
	"explicit-resource-management":       "not implemented",
	"json-modules":                       "not implemented",
	"import-defer":                       "not implemented",
	"source-phase-imports":               "not implemented",
	"source-phase-imports-module-source": "not implemented",
	"iterator-chunking":                  "proposal, not implemented",
	"iterator-includes":                  "proposal, not implemented",
	"Iterator.prototype.join":            "proposal, not implemented",
	"Math.sumPrecise":                    "not implemented",
	"uint8array-base64":                  "not implemented",
	"iterator-sequencing":                "not implemented",
	"Intl.Era-monthcode":                 "not implemented",
	"Intl.Locale-info":                   "partial",
	"immutable-arraybuffer":              "not implemented",
	"upsert":                             "not implemented",
	"canonical-tz":                       "needs full tz data",
	"joint-iteration":                    "not implemented",
	"await-dictionary":                   "not implemented",
	"nonextensible-applies-to-private":   "not implemented",
	"caller":                             "non-standard legacy Function.prototype.caller (implementation-defined)",
}

type meta struct {
	includes []string
	flags    map[string]bool
	features []string
	negPhase string
	negType  string
}

func parseMeta(src string) (meta, bool) {
	m := meta{flags: map[string]bool{}}
	i := strings.Index(src, "/*---")
	if i < 0 {
		return m, false
	}
	j := strings.Index(src[i:], "---*/")
	if j < 0 {
		return m, false
	}
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(src[i+5:i+j]), "\n")
	key := ""
	list := func(v string) []string {
		v = strings.TrimSpace(v)
		v = strings.TrimPrefix(v, "[")
		v = strings.TrimSuffix(v, "]")
		var out []string
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		indented := ln[0] == ' ' || ln[0] == '\t'
		if !indented {
			k, v, ok := strings.Cut(t, ":")
			if !ok {
				continue
			}
			key = k
			v = strings.TrimSpace(v)
			switch k {
			case "includes":
				m.includes = append(m.includes, list(v)...)
			case "flags":
				for _, f := range list(v) {
					m.flags[f] = true
				}
			case "features":
				m.features = append(m.features, list(v)...)
			}
			continue
		}
		switch key {
		case "includes", "features", "flags":
			if strings.HasPrefix(t, "- ") {
				v := strings.TrimSpace(t[2:])
				switch key {
				case "includes":
					m.includes = append(m.includes, v)
				case "features":
					m.features = append(m.features, v)
				case "flags":
					m.flags[v] = true
				}
			}
		case "negative":
			k, v, _ := strings.Cut(t, ":")
			v = strings.TrimSpace(v)
			switch strings.TrimSpace(k) {
			case "phase":
				m.negPhase = v
			case "type":
				m.negType = v
			}
		}
	}
	return m, true
}

type result struct {
	path    string
	status  string // pass, fail, skip
	message string
	dur     time.Duration
}

type runner struct {
	root     string
	timeout  time.Duration
	memLimit int64
	harness  sync.Map // name -> string
}

func (r *runner) harnessFile(name string) (string, error) {
	if v, ok := r.harness.Load(name); ok {
		return v.(string), nil
	}
	b, err := os.ReadFile(filepath.Join(r.root, "harness", filepath.Base(name)))
	if err != nil {
		return "", err
	}
	r.harness.Store(name, string(b))
	return string(b), nil
}

// moduleHost loads modules from the test directory tree.
type moduleHost struct{ root string }

func (h moduleHost) ResolveModule(spec, referrer string) (string, error) {
	base := h.root
	if referrer != "" {
		base = filepath.Dir(referrer)
	}
	p := filepath.Clean(filepath.Join(base, spec))
	if !strings.HasPrefix(p, h.root+string(filepath.Separator)) {
		return "", fmt.Errorf("module outside test262: %s", spec)
	}
	return p, nil
}

func (h moduleHost) LoadModule(url string) (string, error) {
	b, err := os.ReadFile(url)
	return string(b), err
}

func errorName(rt *js.Runtime, err error) string {
	switch e := err.(type) {
	case *js.SyntaxError:
		return "SyntaxError"
	case *js.Exception:
		if o := e.Value.Object(); o != nil {
			c, err := o.Get(rt, "constructor")
			if err == nil && c.Object() != nil {
				n, err := c.Object().Get(rt, "name")
				if err == nil && n.IsString() {
					return n.StringValue()
				}
			}
		}
		return "(non-error value)"
	case *js.InterruptedError:
		return "interrupted: " + fmt.Sprint(e.Reason)
	}
	return fmt.Sprintf("%T", err)
}

func errorMessage(rt *js.Runtime, err error) string {
	if e, ok := err.(*js.Exception); ok {
		if o := e.Value.Object(); o != nil {
			if m, gerr := o.Get(rt, "message"); gerr == nil && m.IsString() {
				return errorName(rt, err) + ": " + m.StringValue()
			}
		}
		return e.Error()
	}
	return err.Error()
}

// runOne runs a test in one mode (strict or not).
func (r *runner) runOne(path, src string, m meta, strict bool) (ok bool, msg string) {
	defer func() {
		if p := recover(); p != nil {
			ok, msg = false, fmt.Sprintf("Go panic: %v\n%s", p, debug.Stack())
		}
	}()
	rt := js.New()
	rt.SetTimeLimit(r.timeout)
	rt.SetMemoryLimit(r.memLimit)
	// the main agent may block unless the test says otherwise (browsers'
	// main threads cannot: CanBlockIsFalse tests check that)
	rt.SetCanBlock(!m.flags["CanBlockIsFalse"])
	loop := newEventLoop()
	defer loop.stop()
	agents := newAgentGroup(r)
	defer agents.stop()
	if slices.Contains(m.includes, "atomicsHelper.js") {
		loop.install(rt) // a real setTimeout and waitAsync settlement tasks
	} else {
		rt.SetTaskPoster(func(fn func()) bool { return loop.post(func() error { fn(); return nil }) })
	}
	var out strings.Builder
	g := rt.Global()
	printFn := rt.NewFunction("print", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		for i, a := range args {
			if i > 0 {
				out.WriteByte(' ')
			}
			s, err := rt.ToString(a)
			if err != nil {
				return js.Undefined, err
			}
			out.WriteString(s)
		}
		out.WriteByte('\n')
		return js.Undefined, nil
	})
	g.DefineDataProperty("print", printFn.Value(), true, false, true)
	d262 := rt.NewObject()
	d262.DefineDataProperty("global", g.Value(), true, false, true)
	d262.DefineDataProperty("gc", rt.NewFunction("gc", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		runtime.GC()
		return js.Undefined, nil
	}).Value(), true, false, true)
	d262.DefineDataProperty("detachArrayBuffer", rt.NewFunction("detachArrayBuffer", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 || args[0].Object() == nil {
			return js.Undefined, rt.NewError(js.TypeError, "not an ArrayBuffer")
		}
		if _, ok := args[0].Object().DetachArrayBuffer(); !ok {
			return js.Undefined, rt.NewError(js.TypeError, "cannot detach")
		}
		return js.Null, nil
	}).Value(), true, false, true)
	d262.DefineDataProperty("evalScript", rt.NewFunction("evalScript", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 {
			return js.Undefined, nil
		}
		s, err := rt.ToString(args[0])
		if err != nil {
			return js.Undefined, err
		}
		v, err := rt.RunScript("evalScript", s)
		if se, ok := err.(*js.SyntaxError); ok {
			return js.Undefined, rt.Throw(se.Value)
		}
		return v, err
	}).Value(), true, false, true)
	// IsHTMLDDA: an [[IsHTMLDDA]] object that returns null when called with
	// no arguments or ""
	dda := rt.NewObject()
	dda.MarkHTMLDDA(rt, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 || args[0].IsString() && args[0].StringValue() == "" {
			return js.Null, nil
		}
		return js.Undefined, nil
	})
	d262.DefineDataProperty("IsHTMLDDA", dda.Value(), true, false, true)
	agents.installMain(rt, d262)
	g.DefineDataProperty("$262", d262.Value(), true, false, true)

	var harness strings.Builder
	if strict {
		harness.WriteString("\"use strict\";\n")
	}
	if !m.flags["raw"] {
		incs := []string{"assert.js", "sta.js"}
		if m.flags["async"] {
			incs = append(incs, "doneprintHandle.js")
		}
		incs = append(incs, m.includes...)
		for _, inc := range incs {
			h, err := r.harnessFile(inc)
			if err != nil {
				return false, "missing include " + inc
			}
			harness.WriteString(h)
			harness.WriteString("\n")
		}
	}
	rt.SetModuleHost(moduleHost{root: filepath.Join(r.root, "test")})
	var err error
	if m.flags["module"] {
		if harness.Len() > 0 {
			if _, err := rt.RunScript("harness.js", harness.String()); err != nil {
				return false, "harness: " + err.Error()
			}
		}
		abs, _ := filepath.Abs(path)
		var p *js.Object
		p, err = rt.RunModule(abs, src)
		if err == nil {
			err = rt.RunJobsErr()
		}
		if err == nil && p != nil {
			if st, v := rt.PromiseState(p); st == "rejected" {
				err = rt.Throw(v)
			}
		}
	} else {
		_, err = rt.RunScript(path, harness.String()+src)
		if err == nil {
			err = rt.RunJobsErr()
		}
	}
	if err == nil && m.flags["async"] {
		// run tasks (timers, Atomics.waitAsync settlements) until the
		// test reports completion
		waits := strings.Contains(src, "waitAsync")
		err = loop.run(rt, func() bool {
			o := out.String()
			if strings.Contains(o, "Test262:AsyncTestComplete") || strings.Contains(o, "Test262:AsyncTestFailure") {
				return false
			}
			return loop.active > 0 || waits
		}, time.Now().Add(r.timeout), nil)
	}
	if m.negPhase != "" {
		if err == nil {
			return false, "expected " + m.negType + " (" + m.negPhase + "), got success"
		}
		if n := errorName(rt, err); n != m.negType {
			return false, "expected " + m.negType + " (" + m.negPhase + "), got " + errorMessage(rt, err)
		}
		if m.negPhase == "parse" {
			if _, isSyntax := err.(*js.SyntaxError); !isSyntax && !m.flags["module"] {
				return false, "expected a parse-time error, got runtime " + errorMessage(rt, err)
			}
		}
		return true, ""
	}
	if err != nil {
		return false, errorMessage(rt, err)
	}
	if m.flags["async"] {
		o := out.String()
		if strings.Contains(o, "Test262:AsyncTestFailure") {
			return false, strings.TrimSpace(o)
		}
		if !strings.Contains(o, "Test262:AsyncTestComplete") {
			return false, "async test did not complete: " + strings.TrimSpace(o)
		}
	}
	return true, ""
}

func (r *runner) run(path string) result {
	start := time.Now()
	res := result{path: path}
	b, err := os.ReadFile(path)
	if err != nil {
		res.status, res.message = "fail", err.Error()
		return res
	}
	src := string(b)
	m, ok := parseMeta(src)
	if !ok {
		res.status, res.message = "skip", "no metadata"
		return res
	}
	for _, f := range m.features {
		if why, skip := skipFeatures[f]; skip {
			res.status, res.message = "skip", f+": "+why
			return res
		}
	}
	var modes []bool
	switch {
	case m.flags["module"], m.flags["raw"], m.flags["noStrict"]:
		modes = []bool{false}
	case m.flags["onlyStrict"]:
		modes = []bool{true}
	default:
		modes = []bool{false, true}
	}
	res.status = "pass"
	for _, strict := range modes {
		if ok, msg := r.runOne(path, src, m, strict); !ok {
			res.status = "fail"
			if strict {
				msg = "[strict] " + msg
			}
			res.message = msg
			break
		}
	}
	res.dur = time.Since(start)
	return res
}

type tally struct{ pass, fail, skip int }

func main() {
	root := flag.String("root", "", "test262 checkout")
	jobs := flag.Int("j", runtime.NumCPU(), "parallel tests")
	timeout := flag.Duration("timeout", 10*time.Second, "time limit per test (each engine entry)")
	mem := flag.Int64("mem", 512, "memory limit per test in MiB")
	failures := flag.String("failures", "", "write failing tests and messages to this file")
	depth := flag.Int("depth", 2, "directory depth of the summary (below test/)")
	slow := flag.Duration("slow", 0, "report tests slower than this")
	lazy := flag.String("lazy", "on", "lazy function compilation: on, off or verify (compare with eager code)")
	flag.Parse()
	js.SetLazyCompilation(*lazy != "off", *lazy == "verify")
	if *root == "" {
		fmt.Fprintln(os.Stderr, "usage: test262 -root <test262 checkout> [paths...]")
		os.Exit(2)
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	r := &runner{root: abs, timeout: *timeout, memLimit: *mem << 20}
	js.SetProcessMemoryLimit(int64(max(4, *jobs/2)) << 30)
	targets := flag.Args()
	if len(targets) == 0 {
		targets = []string{"language", "built-ins"}
	}
	var files []string
	for _, t := range targets {
		p := filepath.Join(abs, "test", t)
		filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() || !strings.HasSuffix(path, ".js") || strings.Contains(path, "_FIXTURE") {
				return nil
			}
			files = append(files, path)
			return nil
		})
	}
	sort.Strings(files)
	results := make([]result, len(files))
	var next, done atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < *jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(files) {
					return
				}
				results[i] = r.run(files[i])
				if n := done.Add(1); n%2000 == 0 {
					fmt.Fprintf(os.Stderr, "%d/%d (%v)\n", n, len(files), time.Since(start).Round(time.Second))
				}
			}
		}()
	}
	wg.Wait()

	byDir := map[string]*tally{}
	var total tally
	var fails []result
	for _, res := range results {
		rel, _ := filepath.Rel(filepath.Join(abs, "test"), res.path)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		var keys []string
		for d := 1; d <= *depth && d < len(parts); d++ {
			keys = append(keys, strings.Join(parts[:d], "/"))
		}
		for _, k := range keys {
			t := byDir[k]
			if t == nil {
				t = &tally{}
				byDir[k] = t
			}
			add(t, res.status)
		}
		add(&total, res.status)
		if res.status == "fail" {
			res.path = filepath.ToSlash(rel)
			fails = append(fails, res)
		}
		if *slow > 0 && res.dur > *slow {
			fmt.Fprintf(os.Stderr, "slow: %s %v\n", rel, res.dur.Round(time.Millisecond))
		}
	}
	keys := make([]string, 0, len(byDir))
	for k := range byDir {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("%-50s %7s %7s %7s %7s\n", "directory", "pass", "fail", "skip", "rate")
	for _, k := range keys {
		t := byDir[k]
		fmt.Printf("%-50s %7d %7d %7d %6.2f%%\n", k, t.pass, t.fail, t.skip, rate(t))
	}
	fmt.Printf("%-50s %7d %7d %7d %6.2f%%\n", "TOTAL", total.pass, total.fail, total.skip, rate(&total))
	fmt.Printf("time: %v\n", time.Since(start).Round(time.Second))
	if *failures != "" {
		var b strings.Builder
		for _, f := range fails {
			msg := strings.ReplaceAll(f.message, "\n", " | ")
			if len(msg) > 300 {
				msg = msg[:300] + "..."
			}
			fmt.Fprintf(&b, "%s\t%s\n", f.path, msg)
		}
		if err := os.WriteFile(*failures, []byte(b.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}

func add(t *tally, status string) {
	switch status {
	case "pass":
		t.pass++
	case "fail":
		t.fail++
	default:
		t.skip++
	}
}

func rate(t *tally) float64 {
	if t.pass+t.fail == 0 {
		return 0
	}
	return 100 * float64(t.pass) / float64(t.pass+t.fail)
}

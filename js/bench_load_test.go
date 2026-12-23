package js

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/js/syntax"
)

// Script load cost on real bundles ($JSBENCH_BUNDLES, not checked in):
//
//	JSBENCH_BUNDLES=dir go test -run TestBundleLoad -v ./js
//	JSBENCH_BUNDLES=dir go test -run '^$' -bench BundleLoad ./js
//
// "compile" is parse + analysis + code generation of the whole script;
// "eval" is compile plus running the top level in a fresh Runtime with
// a minimal browser-like global (window/self/document stubs), so bundles
// that define modules and register them run their real startup path.
// Bundles that throw early still count (the error is reported).

const bundleEnvSrc = `var window = globalThis, self = globalThis, top = globalThis, parent = globalThis;
var navigator = {userAgent: "Mozilla/5.0", language: "en-US", languages: ["en-US"], platform: "Linux"};
var location = {href: "https://example.com/", protocol: "https:", host: "example.com", hostname: "example.com", pathname: "/", search: "", hash: "", origin: "https://example.com"};
function __noop() {}
var __el = {style: {}, setAttribute: __noop, getAttribute: function () { return null }, appendChild: function (c) { return c }, addEventListener: __noop, removeEventListener: __noop, classList: {add: __noop, remove: __noop, contains: function () { return false }}, dataset: {}};
var document = {createElement: function () { return __el }, createTextNode: function () { return __el }, getElementById: function () { return null }, querySelector: function () { return null }, querySelectorAll: function () { return [] }, getElementsByTagName: function () { return [] }, addEventListener: __noop, removeEventListener: __noop, documentElement: __el, head: __el, body: __el, cookie: "", readyState: "loading", currentScript: null, location: location};
var setTimeout = function () { return 0 }, clearTimeout = __noop, setInterval = function () { return 0 }, clearInterval = __noop, requestAnimationFrame = function () { return 0 }, addEventListener = __noop, removeEventListener = __noop;
var localStorage = {getItem: function () { return null }, setItem: __noop, removeItem: __noop}, sessionStorage = localStorage;
var console = {log: __noop, warn: __noop, error: __noop, info: __noop, debug: __noop};
var performance = {now: function () { return 0 }, mark: __noop, measure: __noop};
`

func bundleFiles(tb testing.TB) []string {
	dir := os.Getenv("JSBENCH_BUNDLES")
	if dir == "" {
		tb.Skip("JSBENCH_BUNDLES not set")
	}
	return corpusFiles(tb, dir)
}

// evalBundle runs src's top level in a fresh runtime; module bundles are
// run as modules.
func evalBundle(name, src string) error { return evalBundleIn(New(), name, src) }

func evalBundleIn(rt *Runtime, name, src string) error {
	if _, err := rt.RunScript("env", bundleEnvSrc); err != nil {
		return err
	}
	_, err := rt.RunScript(name, src)
	if err != nil && strings.Contains(err.Error(), "module") && strings.Contains(err.Error(), "SyntaxError") {
		_, err = rt.RunModule("https://example.com/"+name, src)
	}
	rt.RunJobs()
	return err
}

func compileBundle(rt *Runtime, name, src string) error {
	_, err := rt.compileScript(name, src)
	if err != nil && strings.Contains(err.Error(), "module") {
		var prog *syntax.Program
		if prog, err = syntax.ParseModule(rt.newSource(name, src)); err == nil {
			_, err = compileModule(prog)
		}
	}
	return err
}

func BenchmarkBundleLoad(b *testing.B) {
	for _, f := range bundleFiles(b) {
		src, err := os.ReadFile(f)
		if err != nil {
			b.Fatal(err)
		}
		name := filepath.Base(f)
		b.Run("compile/"+benchName(f), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			rt := New()
			for i := 0; i < b.N; i++ {
				if err := compileBundle(rt, name, string(src)); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("eval/"+benchName(f), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			for i := 0; i < b.N; i++ {
				evalBundle(name, string(src))
			}
		})
	}
}

// TestBundleLoad prints compile and top-level evaluation times (median of
// 5) and allocations for every bundle in $JSBENCH_BUNDLES.
func TestBundleLoad(t *testing.T) {
	files := bundleFiles(t)
	runs := 5
	var totC, totE time.Duration
	var totB int
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		var cs, es []time.Duration
		var allocC, allocE uint64
		var evalErr error
		for i := 0; i < runs; i++ {
			var m0, m1, m2 runtime.MemStats
			rt := New()
			runtime.ReadMemStats(&m0)
			t0 := time.Now()
			if err := compileBundle(rt, name, string(src)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			t1 := time.Now()
			runtime.ReadMemStats(&m1)
			evalErr = evalBundle(name, string(src))
			t2 := time.Now()
			runtime.ReadMemStats(&m2)
			cs = append(cs, t1.Sub(t0))
			es = append(es, t2.Sub(t1))
			allocC, allocE = m1.TotalAlloc-m0.TotalAlloc, m2.TotalAlloc-m1.TotalAlloc
		}
		// a code cache hit (another runtime of the same partition)
		var hs []time.Duration
		ClearCodeCache()
		seed := New()
		seed.SetCodeCachePartition("bench")
		compileBundle(seed, name, string(src))
		for i := 0; i < runs; i++ {
			rt := New()
			rt.SetCodeCachePartition("bench")
			t0 := time.Now()
			compileBundle(rt, name, string(src))
			hs = append(hs, time.Since(t0))
		}
		ClearCodeCache()
		c, e := median(cs), median(es)
		totC += c
		totE += e
		totB += len(src)
		status := "ok"
		if evalErr != nil {
			status = strings.SplitN(evalErr.Error(), "\n", 2)[0]
			if len(status) > 60 {
				status = status[:60]
			}
		}
		fmt.Printf("%-48s %6dKB compile %7.1fms %6.1fMB  eval %7.1fms %6.1fMB  cached %6.2fms  %s\n", trimName(name), len(src)/1024,
			ms(c), float64(allocC)/1e6, ms(e), float64(allocE)/1e6, ms(median(hs)), status)
	}
	fmt.Printf("%-48s %6dKB compile %7.1fms           eval %7.1fms\n", "TOTAL", totB/1024, ms(totC), ms(totE))
}

func trimName(s string) string {
	if len(s) > 48 {
		return s[:48]
	}
	return s
}

func ms(d time.Duration) float64 { return d.Seconds() * 1e3 }

func median(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s[len(s)/2]
}

// TestBundleLazyStats prints how much lazy compilation re-parses during
// the top-level evaluation of each bundle.
func TestBundleLazyStats(t *testing.T) {
	files := bundleFiles(t)
	lazyStats.on = true
	defer func() { lazyStats.on = false }()
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lazyStats.stubs, lazyStats.compiles, lazyStats.bytes = 0, 0, 0
		err = evalBundle(filepath.Base(f), string(src))
		status := "ok"
		if err != nil {
			status = strings.SplitN(err.Error(), "\n", 2)[0]
			if len(status) > 70 {
				status = status[:70]
			}
		}
		fmt.Printf("%-48s %6dKB stubs %6d compiled %6d reparsed %7dKB (%.2fx) %s\n", trimName(filepath.Base(f)), len(src)/1024,
			lazyStats.stubs, lazyStats.compiles, lazyStats.bytes/1024, float64(lazyStats.bytes)/float64(len(src)), status)
	}
}

// TestBundleLazyVerify evaluates each bundle with lazy compilation
// verified against eager code (any difference panics): a check on real
// code beyond the conformance tests.
func TestBundleLazyVerify(t *testing.T) {
	files := bundleFiles(t)
	save := lazyVerify
	lazyVerify = true
	defer func() { lazyVerify = save }()
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := evalBundle(filepath.Base(f), string(src)); err != nil && strings.Contains(err.Error(), "internal error") {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}

// TestBundleCodeCacheShared evaluates each bundle in several runtimes at
// once from one code cache entry (run with -race).
func TestBundleCodeCacheShared(t *testing.T) {
	files := bundleFiles(t)
	ClearCodeCache()
	defer ClearCodeCache()
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		rt := New()
		rt.SetCodeCachePartition("test")
		want := fmt.Sprint(evalBundleIn(rt, name, string(src)))
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rt := New()
				rt.SetCodeCachePartition("test")
				if got := fmt.Sprint(evalBundleIn(rt, name, string(src))); got != want {
					t.Errorf("%s: cached run: %s, first run: %s", name, got, want)
				}
			}()
		}
		wg.Wait()
	}
}

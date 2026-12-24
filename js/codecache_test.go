package js

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// codeCacheScript is long enough to be cached and exercises the parts of
// compiled code that clones must not share: lazy stubs, regexp sites,
// template objects, string constants, inline caches.
var codeCacheScript = `
var out = [];
function lazyOne(a, b) { var re = /x(\d+)y/g; var m = re.exec("..x42y.."); return a + b + (m ? m[1] : "-"); }
function tag(s) { return s; }
function sameSite() { return tag` + "`a${1}b`" + `; }
var objs = [];
for (var i = 0; i < 50; i++) objs.push({p: i, q: "s" + i});
function sum(list) { var t = 0; for (var k = 0; k < list.length; k++) t += list[k].p; return t; }
var arrow = (x) => { return x * 2 + sum(objs) + lazyOne("u", "v").length; };
out.push(lazyOne(1, 2), sum(objs), arrow(3), sameSite() === sameSite(), "const string ünïcode");
out.join("|");
` + strings.Repeat("\n// padding so that the script is cached\n", 60)

func TestCodeCacheClone(t *testing.T) {
	ClearCodeCache()
	defer ClearCodeCache()
	h0 := codeCache.hits
	var results []string
	for i := 0; i < 3; i++ {
		rt := New()
		rt.SetCodeCachePartition("https://example.com")
		v, err := rt.RunScript(fmt.Sprintf("s%d.js", i), codeCacheScript)
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, v.Export().(string))
	}
	if codeCache.hits-h0 != 2 {
		t.Errorf("hits = %d, want 2", codeCache.hits-h0)
	}
	for _, r := range results[1:] {
		if r != results[0] {
			t.Errorf("cached run %q != first run %q", r, results[0])
		}
	}
	if !strings.HasPrefix(results[0], "342|1225|") {
		t.Errorf("unexpected result %q", results[0])
	}
	// another partition does not hit
	rt := New()
	rt.SetCodeCachePartition("https://other.example")
	h1 := codeCache.hits
	if _, err := rt.RunScript("o.js", codeCacheScript); err != nil {
		t.Fatal(err)
	}
	if codeCache.hits != h1 {
		t.Errorf("hit across partitions")
	}
}

// TestCodeCacheConcurrent runs cached clones in parallel runtimes (run
// with -race): lazy compilation of the shared stubs must not write shared
// state.
func TestCodeCacheConcurrent(t *testing.T) {
	ClearCodeCache()
	defer ClearCodeCache()
	rt := New()
	rt.SetCodeCachePartition("p")
	want, err := rt.RunScript("seed.js", codeCacheScript)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt := New()
			rt.SetCodeCachePartition("p")
			v, err := rt.RunScript("c.js", codeCacheScript)
			if err != nil {
				errs <- err.Error()
				return
			}
			if v.Export().(string) != want.Export().(string) {
				errs <- v.Export().(string)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

func TestPrecompileScript(t *testing.T) {
	ps := make([]*PrecompiledScript, 4)
	var wg sync.WaitGroup
	for i := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps[i] = PrecompileScript("p.js", codeCacheScript, PrecompileOptions{})
		}()
	}
	wg.Wait()
	want, err := New().RunScript("p.js", codeCacheScript)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		rt := New()
		for run := 0; run < 2; run++ {
			v, err := rt.RunPrecompiled(p)
			if err != nil {
				t.Fatal(err)
			}
			if v.Export() != want.Export() {
				t.Errorf("got %v, want %v", v.Export(), want.Export())
			}
		}
	}
	// early errors are reported when the script runs, as by RunScript
	bad := "var a = 1;\nfunction f() { let x; let x; }"
	p := PrecompileScript("bad.js", bad, PrecompileOptions{})
	if p.Err() == nil {
		t.Fatal("no early error")
	}
	_, e1 := New().RunPrecompiled(p)
	_, e2 := New().RunScript("bad.js", bad)
	if e1 == nil || e2 == nil || e1.Error() != e2.Error() {
		t.Errorf("RunPrecompiled error %v, RunScript error %v", e1, e2)
	}
	// an interrupted compilation is redone by the runtime
	p = PrecompileScript("i.js", codeCacheScript, PrecompileOptions{Interrupt: func() bool { return true }})
	if p.Err() != nil {
		if v, err := New().RunPrecompiled(p); err != nil || v.Export() != want.Export() {
			t.Errorf("after interrupted precompile: %v %v", v, err)
		}
	}
}

// TestCodeCacheSharedLazy: a function compiled lazily in one runtime is
// cloned, not compiled again, by the other runtimes using the cached code.
func TestCodeCacheSharedLazy(t *testing.T) {
	ClearCodeCache()
	defer ClearCodeCache()
	run := func() string {
		rt := New()
		rt.SetCodeCachePartition("lazy")
		v, err := rt.RunScript("l.js", codeCacheScript)
		if err != nil {
			t.Fatal(err)
		}
		return v.Export().(string)
	}
	lazyStats.on = true
	defer func() { lazyStats.on = false }()
	c0 := lazyStats.compiles
	want := run()
	if lazyEnabled && lazyStats.compiles == c0 {
		t.Fatal("no lazy compilation in the first runtime")
	}
	c0 = lazyStats.compiles
	for i := 0; i < 3; i++ {
		if got := run(); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if n := lazyStats.compiles - c0; n != 0 && lazyEnabled {
		t.Errorf("%d lazy compilations in runtimes using cached code, want 0", n)
	}
}

// annexBSharedSrc declares, in each of many functions, an inner function
// that references an Annex B block function declared after it: the lazy
// compilation of the inner function writes the bindings of the retained
// scopes, which every clone of cached or precompiled code shares. (The
// IIFEs are compiled eagerly, so their scopes belong to the shared code
// itself; the scopes of F are those of the first runtime that compiles F
// when the code is cached.)
func annexBSharedSrc() string {
	var b strings.Builder
	b.WriteString("var s = 0;\n")
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "function F%[1]d(){ function G(){ return typeof y%[1]d + 'padpadpadpadpad'; } { function y%[1]d(){} } return G(); }\n", i)
		fmt.Fprintf(&b, "s += (function(){ function G(){ return typeof z%[1]d + 'pad'; } { function z%[1]d(){} } return G(); })().length;\n", i)
	}
	b.WriteString("for (var i = 0; i < 300; i++) s += this['F'+i]().length; s\n")
	return b.String()
}

// noLazyVerify turns lazy compilation on and its eager cross-check off
// (the cross-check rejects the Annex B case above) for one test.
func noLazyVerify(t *testing.T) {
	en, ver := lazyEnabled, lazyVerify
	SetLazyCompilation(true, false)
	t.Cleanup(func() { SetLazyCompilation(en, ver) })
}

// TestCodeCacheSharedScopeRace (run with -race): runtimes running clones
// of the same cached code compile its lazy functions concurrently.
func TestCodeCacheSharedScopeRace(t *testing.T) {
	noLazyVerify(t)
	ClearCodeCache()
	defer ClearCodeCache()
	src := annexBSharedSrc()
	want, err := New().RunScript("a.js", src)
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 4; round++ {
		ClearCodeCache()
		seed := New()
		seed.SetCodeCachePartition("p")
		if _, err := seed.Compile("a.js", src); err != nil { // fills the cache, runs nothing
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rt := New()
				rt.SetCodeCachePartition("p")
				<-start
				v, err := rt.RunScript("a.js", src)
				if err != nil {
					t.Error(err)
				} else if v.Export() != want.Export() {
					t.Errorf("got %v, want %v", v.Export(), want.Export())
				}
			}()
		}
		close(start)
		wg.Wait()
	}
}

// TestPrecompiledSharedScopeRace (run with -race): the runs of one
// PrecompiledScript (without the code cache) share its lazy stubs too.
func TestPrecompiledSharedScopeRace(t *testing.T) {
	noLazyVerify(t)
	src := annexBSharedSrc()
	want, err := New().RunScript("a.js", src)
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 4; round++ {
		p := PrecompileScript("a.js", src, PrecompileOptions{})
		start := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rt := New()
				<-start
				v, err := rt.RunPrecompiled(p)
				if err != nil {
					t.Error(err)
				} else if v.Export() != want.Export() {
					t.Errorf("got %v, want %v", v.Export(), want.Export())
				}
			}()
		}
		close(start)
		wg.Wait()
	}
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// TestCodeCacheAccounting: the cache charges what its entries really
// retain (it charged 3 bytes per source byte, while a script made of
// small functions retains ~16), including the functions compiled lazily
// afterwards and published for the other clones.
func TestCodeCacheAccounting(t *testing.T) {
	noLazyVerify(t) // the cross-check keeps eager code in every stub
	ClearCodeCache()
	defer ClearCodeCache()
	src := "var fs = [" + strings.Repeat("function(){return 1234567},", 32<<10) + "];"
	before := liveHeap()
	rt := New()
	rt.SetCodeCachePartition("acct")
	if _, err := rt.Compile("a.js", src); err != nil {
		t.Fatal(err)
	}
	rt = nil
	retained := liveHeap() - before
	codeCache.mu.Lock()
	acct, n := codeCache.bytes, len(codeCache.m)
	codeCache.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d cache entries, want 1", n)
	}
	t.Logf("source %d KiB, accounted %d KiB, retained %d KiB", len(src)>>10, acct>>10, retained>>10)
	if acct < retained/2 || acct > retained*2 {
		t.Errorf("cache accounts %d bytes for an entry that retains %d", acct, retained)
	}

	// lazily compiled functions published to the entry are charged to it
	ClearCodeCache()
	rt = New()
	rt.SetCodeCachePartition("acct")
	if _, err := rt.RunScript("b.js", codeCacheScript); err != nil {
		t.Fatal(err)
	}
	codeCache.mu.Lock()
	after := codeCache.bytes
	var base int64 // what the entry was charged when it was added
	for _, e := range codeCache.m {
		// (the bodies published since for its stubs are not counted)
		base = bodySize(e.master, nil) + int64(len(e.text)) + 512
	}
	codeCache.mu.Unlock()
	if after <= base {
		t.Errorf("cache accounts %d bytes after lazy compilations, %d before", after, base)
	}
}

// TestPrecompilePanic: an internal error while compiling off-thread fails
// the script instead of crashing the process.
func TestPrecompilePanic(t *testing.T) {
	src := strings.Repeat("x = 1;\n", 4000)
	p := PrecompileScript("p.js", src, PrecompileOptions{Interrupt: func() bool { panic("internal") }})
	if p.Err() == nil {
		t.Fatal("no error")
	}
	if _, err := New().RunPrecompiled(p); err == nil {
		t.Error("RunPrecompiled: no error")
	}
}

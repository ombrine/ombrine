package js

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

// Memory of compiled code. Most functions of a page are never called, and
// a script is run by every page of a site: a function that is not called
// must cost a runtime a small header only, and compiled code must not be
// copied per runtime (see FuncCode in bytecode.go).

// TestLazyStubSize guards the sizes of what every function costs: the
// per-runtime header (FuncCode), the lazyFunc of a function that is not
// compiled yet, and the body and state of compiled code.
func TestLazyStubSize(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"FuncCode", unsafe.Sizeof(FuncCode{}), 224},
		{"lazyFunc", unsafe.Sizeof(lazyFunc{}), 128},
		{"funcShape", unsafe.Sizeof(funcShape{}), 64},
		{"funcBody", unsafe.Sizeof(funcBody{}), 256},
		{"funcState", unsafe.Sizeof(funcState{}), 32},
		{"skipData", unsafe.Sizeof(skipData{}), 112},
		{"binding", unsafe.Sizeof(binding{}), 48},
		{"funcScope", unsafe.Sizeof(funcScope{}), 160},
		{"scope", unsafe.Sizeof(scope{}), 128},
	} {
		if c.got > c.want {
			t.Errorf("sizeof(%s) = %d, want at most %d", c.name, c.got, c.want)
		}
	}
}

// uncalledScript returns a script of n functions that nothing calls, each
// long enough to be compiled lazily.
func uncalledScript(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "function f%d(a, b) { var t = a.p + b.q; return t * %d + a.r.s(b, 'x%d'); }\n", i, i, i)
	}
	return sb.String()
}

// TestUncalledFunctionMemory: a function that is compiled lazily and
// never called costs a runtime well under what its compiled code would
// (it cost 700 bytes when a stub was a whole FuncCode).
func TestUncalledFunctionMemory(t *testing.T) {
	noLazyVerify(t) // the cross-check keeps eager code in every stub
	if !lazyEnabled {
		t.Skip("lazy compilation is off")
	}
	const n = 4000
	src := uncalledScript(n)
	before := liveHeap()
	rt := New()
	base := liveHeap()
	s, err := rt.Compile("u.js", src)
	if err != nil {
		t.Fatal(err)
	}
	per := (liveHeap() - base) / n
	runtime.KeepAlive(s)
	runtime.KeepAlive(rt)
	t.Logf("runtime %d KiB; %d bytes per function that is not called (source: %d)", (base-before)>>10, per, len(src)/n)
	// header 224 + lazyFunc 128 + the pointer in the script's function
	// table, plus the script's declarations (name, bytecode)
	if per > 510 {
		t.Errorf("%d bytes per function that is not called, want at most 510", per)
	}
}

// TestCachedCodeMemory: a runtime that runs a script from the code cache
// (another page of the site) gets headers and state for it, not a copy of
// the code.
func TestCachedCodeMemory(t *testing.T) {
	noLazyVerify(t)
	if !lazyEnabled {
		t.Skip("lazy compilation is off")
	}
	ClearCodeCache()
	defer ClearCodeCache()
	const n = 4000
	src := uncalledScript(n)
	compile := func() (*Runtime, *Script) {
		rt := New()
		rt.SetCodeCachePartition("mem")
		s, err := rt.Compile("u.js", src)
		if err != nil {
			t.Fatal(err)
		}
		return rt, s
	}
	rt1, s1 := compile()
	rt2 := New()
	rt2.SetCodeCachePartition("mem")
	base := liveHeap()
	h := codeCache.hits
	s2, err := rt2.Compile("u.js", src)
	if err != nil {
		t.Fatal(err)
	}
	per := (liveHeap() - base) / n
	if codeCache.hits != h+1 {
		t.Fatalf("no cache hit")
	}
	runtime.KeepAlive(rt1)
	runtime.KeepAlive(s1)
	runtime.KeepAlive(rt2)
	runtime.KeepAlive(s2)
	t.Logf("%d bytes per function of a cached script", per)
	// the header and the pointer to it
	if per > 260 {
		t.Errorf("%d bytes per function of a cached script, want at most 260", per)
	}
}

// TestSharedBodyNotCopied: the runtimes that run a cached script run the
// same bytecode, and a lazily compiled function is published without a
// copy.
func TestSharedBodyNotCopied(t *testing.T) {
	noLazyVerify(t)
	if !lazyEnabled {
		t.Skip("lazy compilation is off")
	}
	ClearCodeCache()
	defer ClearCodeCache()
	src := "function work(a) { var s = 'k' + a; return s.length + /x+/.exec('axxb')[0].length; }\nvar r = work(1);\n" +
		strings.Repeat("// padding so that the script is cached\n", 80)
	var codes []*FuncCode
	for i := 0; i < 2; i++ {
		rt := New()
		rt.SetCodeCachePartition("share")
		s, err := rt.Compile("s.js", src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Run(); err != nil {
			t.Fatal(err)
		}
		codes = append(codes, s.code)
	}
	a, b := codes[0], codes[1]
	if a == b || a.funcState == b.funcState {
		t.Fatal("runtimes share mutable code state")
	}
	if a.funcBody != b.funcBody {
		t.Error("the script's body was copied")
	}
	if len(a.funcs) != 1 || len(b.funcs) != 1 {
		t.Fatalf("nested functions: %d, %d", len(a.funcs), len(b.funcs))
	}
	fa, fb := a.funcs[0], b.funcs[0]
	if fa.lazy != nil || fb.lazy != nil {
		t.Fatal("work was not compiled")
	}
	if fa.funcBody != fb.funcBody {
		t.Error("the lazily compiled function's body was copied")
	}
	if fa.funcState == fb.funcState || &fa.consts[0] == &fb.consts[0] {
		t.Error("runtimes share the state of a lazily compiled function")
	}
	if fa.regexps[0] == fb.regexps[0] {
		t.Error("runtimes share a regexp site")
	}
}

// TestMain checks, after all the tests ran, that nothing wrote through
// the shared empty parts of code that is not compiled (see noBody).
func TestMain(m *testing.M) {
	code := m.Run()
	if msg := sharedEmptyCode(); msg != "" {
		fmt.Println("FAIL: shared empty code was written:", msg)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func sharedEmptyCode() string {
	b, st := noBody, noState
	switch {
	case !reflect.ValueOf(noRare).Elem().IsZero():
		return "noRare"
	case !reflect.ValueOf(noSites).Elem().IsZero():
		return "noSites"
	case !reflect.ValueOf(noTopDecls).Elem().IsZero():
		return "noTopDecls"
	case b.bodyRare != noRare || b.share.Load() != nil || b.nlocals != 0 || b.maxStack != 0 || b.nics != 0 || b.ngics != 0 ||
		b.code != nil || b.names != nil || b.descs != nil || b.switches != nil || b.lines != nil || b.callNames != nil ||
		b.paramsEnd != 0 || b.isTopLevel || b.isEval || b.needsArgs || b.isDefaultCtor || !reflect.ValueOf(&b.static).Elem().IsZero():
		return "noBody"
	case st.stateSites != noSites || st.funcs != nil:
		return "noState"
	}
	return ""
}

func TestSharedEmptyCode(t *testing.T) {
	if msg := sharedEmptyCode(); msg != "" {
		t.Fatalf("%s is not empty", msg)
	}
}

// TestCodeTablesClipped: the tables of compiled code carry no spare
// capacity.
func TestCodeTablesClipped(t *testing.T) {
	rt := New()
	s, err := rt.Compile("c.js", `var o = {a: 1, b: 2, c: 3, d: 4, e: 5}; var s = "x" + o.a + o.b + o.c + o.d + o.e + "y" + "z" + 1.5 + 2.5 + 3.5;
(function () { return [function () {}, function () {}, function () {}, o.a(o.b(), o.c(), o.d())]; })();`)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(c *FuncCode)
	walk = func(c *FuncCode) {
		if cap(c.names) != len(c.names) || cap(c.consts) != len(c.consts) || cap(c.funcs) != len(c.funcs) ||
			cap(c.descs) != len(c.descs) || cap(c.callNames) != len(c.callNames) || cap(c.code) != len(c.code) || cap(c.lines) != len(c.lines) {
			t.Errorf("%q: spare capacity: names %d/%d consts %d/%d funcs %d/%d descs %d/%d callNames %d/%d", c.name,
				len(c.names), cap(c.names), len(c.consts), cap(c.consts), len(c.funcs), cap(c.funcs), len(c.descs), cap(c.descs), len(c.callNames), cap(c.callNames))
		}
		for _, f := range c.funcs {
			walk(f)
		}
	}
	walk(s.code)
}

// TestScopeLookupSizes: scopes below and above scopeMapMin bindings
// resolve their names alike, in code compiled at once and in code
// compiled lazily, and report redeclarations.
func TestScopeLookupSizes(t *testing.T) {
	for n := 1; n <= 3*scopeMapMin; n++ {
		var sb strings.Builder
		sb.WriteString("function outer(p0) {\n")
		want := 0
		for i := 1; i < n; i++ {
			kw := [...]string{"var", "let", "const"}[i%3]
			fmt.Fprintf(&sb, "  %s v%d = %d;\n", kw, i, i)
			want += i
		}
		sb.WriteString("  function inner() { return p0")
		for i := 1; i < n; i++ {
			fmt.Fprintf(&sb, " + v%d", i)
		}
		sb.WriteString("; }\n  return [inner, function () { return arguments.length + inner(); }];\n}\n")
		sb.WriteString("var fs = outer(1000); fs[0]() * 10 + fs[1](1, 2) - 2;")
		rt := New()
		v, err := rt.RunScript("s.js", sb.String())
		if err != nil {
			t.Fatalf("%d bindings: %v", n, err)
		}
		if got, want := v.Float(), float64(11*(1000+want)); got != want {
			t.Fatalf("%d bindings: got %v, want %v", n, got, want)
		}
		// the last name again, as a lexical declaration
		dup := "p0"
		if n > 1 {
			dup = fmt.Sprintf("v%d", n-1)
		}
		src := strings.Replace(sb.String(), "  function inner()", "  let "+dup+";\n  function inner()", 1)
		if _, err := New().RunScript("d.js", src); err == nil || !strings.Contains(err.Error(), "already been declared") {
			t.Fatalf("%d bindings: redeclaration of %s: got %v", n, dup, err)
		}
	}
}

// TestRetainedScopeMemory: a compiled function keeps its scopes for the
// functions inside it that are not compiled yet; those are packed. The
// function of this test and its closure cost 2722 bytes with whole
// FuncCodes, a name map per scope and unpacked bindings, and 1601 now.
func TestRetainedScopeMemory(t *testing.T) {
	noLazyVerify(t)
	if !lazyEnabled {
		t.Skip("lazy compilation is off")
	}
	const n = 3000
	var sb strings.Builder
	sb.WriteString("var keep = [];\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "(function () { var a = %d, b = a + 1, c = b * 2; keep.push(function () { return a + b + c + this.p.q(a, 'k%d'); }); })();\n", i, i)
	}
	rt := New()
	base := liveHeap()
	if _, err := rt.RunScript("r.js", sb.String()); err != nil {
		t.Fatal(err)
	}
	per := (liveHeap() - base) / n
	runtime.KeepAlive(rt)
	t.Logf("%d bytes per compiled function with a closure that is not called", per)
	if per > 1850 {
		t.Errorf("%d bytes per compiled function with a closure that is not called, want at most 1850", per)
	}
}

// TestHeaderCopies: the fields that a FuncCode header copies from its
// body and shape (see FuncCode) agree with them, for code compiled at
// once, compiled at the first call, taken from the code cache and
// compiled by another runtime of the cache partition.
func TestHeaderCopies(t *testing.T) {
	noLazyVerify(t)
	ClearCodeCache()
	defer ClearCodeCache()
	src := `"use strict";
var out = [];
function plain(a, b, c) { var x = a + b; return function inner(d) { return x + c + d; }; }
var arrow = (a, b) => a * b + 1.5;
function rest(a, ...more) { return more.length + a; }
function dflt(a, b = 2) { return a + b; }
class A { constructor(v) { this.v = v; } get w() { return this.v + 1; } static make(v) { return new A(v); } }
class B extends A {}
class C extends A { constructor() { super(7); } m() { return () => this.v; } }
function* gen(n) { for (let i = 0; i < n; i++) yield i; }
async function later(v) { return v; }
function never(a, b, c, d) { return function alsoNever(e) { return a + e; }; }
out.push(plain(1, 2, 3)(4), arrow(2, 3), rest(1, 2, 3), dflt(1), A.make(1).w, new B(2).v, new C().m()(), [...gen(3)].length);
` + strings.Repeat("// padding so that the script is cached\n", 64) + "out.join();"
	var check func(c *FuncCode, path string)
	check = func(c *FuncCode, path string) {
		path += "/" + c.name
		if m := c.headerStale(); m != "" {
			t.Errorf("%s: header copy of %s is stale", path, m)
		}
		if c.lazy != nil && (c.code != nil || c.consts != nil || c.funcBody != noBody || c.funcState != noState) {
			t.Errorf("%s: a stub with code", path)
		}
		if c.lazy == nil && len(c.code) == 0 {
			t.Errorf("%s: compiled code without bytecode", path)
		}
		for _, f := range c.funcs {
			check(f, path)
		}
	}
	var want string
	for i := 0; i < 3; i++ {
		rt := New()
		rt.SetCodeCachePartition("hdr")
		s, err := rt.Compile("h.js", src)
		if err != nil {
			t.Fatal(err)
		}
		check(s.code, fmt.Sprint("before run ", i))
		v, err := s.Run()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = v.StringValue()
		} else if v.StringValue() != want {
			t.Fatalf("runtime %d: got %q, want %q", i, v.StringValue(), want)
		}
		check(s.code, fmt.Sprint("after run ", i))
	}
	if want != "10,7.5,3,3,2,2,7,3" {
		t.Fatalf("got %q", want)
	}
}

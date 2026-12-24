package js

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// Regression tests for limits that page script could escape (memory held
// by natives that was not charged, loops that did not poll the interrupt).

// JSON.parse holds the members of an object being parsed until its
// closing brace; a large object is filled in batches, so that duplicate
// keys do not pile up, and the batches agree with the reviver path (which
// builds objects member by member).
func TestJSONParseLargeObjectBatches(t *testing.T) {
	rt, err := runHostile(t, `
var parts = [];
for (var i = 0; i < 20000; i++) {
	parts.push('"k' + (i % 7000) + '":' + i);
	if (i % 3001 == 0) parts.push('"n' + i + '":{"x":[' + i + ',{"y":' + i + '}],"' + (i % 50) + '":1}');
	if (i % 4096 == 4095) parts.push('"' + i + '":"idx"');
}
var src = "{" + parts.join(",") + "}";
var a = JSON.stringify(JSON.parse(src));
var b = JSON.stringify(JSON.parse(src, function (k, v) { return v }));
var o = JSON.parse(src);
var ks = Object.keys(o);
(a === b) + " " + ks.length + " " + o.k6999 + " " + o.k0 + " " + ks[0] + " " + ks[ks.length - 1]`, 30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := rt.RunScript("r.js", `(a === b) + " " + ks.length + " " + o.k6999 + " " + o.k0 + " " + ks[0] + " " + ks[ks.length - 1]`)
	// 7000 k-keys, 7 n-objects, 4 index keys; integer keys enumerate first
	if got, want := rt.ToGoString(v), "true 7011 13999 14000 4095 n18006"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Two million duplicate members fit a small limit: the member stack is
	// flushed into the object instead of growing (it used to hold 48+
	// bytes per member, uncharged, until the closing brace).
	rt, err = runHostile(t, `var o = JSON.parse("{" + '"a":1,'.repeat(2e6) + '"a":2}'); Object.keys(o).length + ":" + o.a`,
		60*time.Second, func(rt *Runtime) { rt.SetMemoryLimit(64 << 20) })
	if err != nil {
		t.Fatal(err)
	}
}

// The lazy-compilation analysis records, for every function, the outer
// names it references; a reference is recorded in each function between
// it and its binding, so V names used D levels deep made D x V entries
// (158 KB of source allocated 1 GB). Past a budget proportional to the
// source the analysis compiles eagerly instead.
func TestLazyFreeNamesBudget(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(20 * time.Second)
	if _, err := rt.RunScript("gen.js", `var v = []; for (var i = 0; i < 4000; i++) v.push("a" + i);
var src = "(function(){var " + v.join(",") + "=7;" + "function f(){".repeat(300) + "return " + v.join("+") + "}" +
	"return f}".repeat(299) + "return f})"`); err != nil {
		t.Fatal(err)
	}
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	// the innermost function adds the 4000 outer names (a3999 = 7, the
	// rest undefined)
	v, err := rt.RunScript("attack.js", `var g = (0, eval)(src)(); for (var i = 1; i < 300; i++) g = g(); String(g())`)
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&ms)
	if got := rt.ToGoString(v); got != "NaN" {
		t.Fatalf("result %q", got)
	}
	// D x V = 1.2M entries used to allocate ~100 MB
	if d := ms.TotalAlloc - before; d > 60<<20 {
		t.Fatalf("compile allocated %d MB", d>>20)
	}
}

// Once the entry is being terminated, allocations must not walk the heap:
// an aborted walk used to leave the trigger armed, so every following
// allocation walked again (tens of ms each with a large heap) and code
// that allocates without polling outlived the time limit and Interrupt.
func TestMemCheckNoWalkWhileInterrupted(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(0)
	if _, err := rt.RunScript("s.js", `var a = []; for (var i = 0; i < 100000; i++) a.push({}); a.length`); err != nil {
		t.Fatal(err)
	}
	rt.SetMemoryLimit(8 << 20)
	rt.mem.alloc = rt.mem.trigger + 1
	rt.interruptFlag.Store(flagInterrupt)
	w0 := rt.mem.walks
	for i := 0; i < 200; i++ {
		rt.alloc(1 << 10)
	}
	if w := rt.mem.walks - w0; w != 0 {
		t.Fatalf("%d walks with an interrupt pending", w)
	}
	if rt.mem.alloc > rt.mem.trigger {
		t.Fatal("trigger not re-armed")
	}
	rt.interruptFlag.Store(0)
}

// Long literals allocate in straight-line code: the VM must stop at the
// next literal or closure once the memory limit interrupted the entry.
func TestStraightLineLiteralsStopAtLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a few MB of literals")
	}
	for _, body := range []string{
		`"if (n) return; return [" + "{},".repeat(1e6) + "]"`,
		`"if (n) return; return ({" + "get a(){return 1},".repeat(2e5) + "})"`,
		// 320 bytes each: a function's prototype object is not created
		// until it is needed
		`"if (n) return; " + "function f(){return 1+1}".repeat(2e5)`,
	} {
		// compiled (and lazily compiled, by a first call) without a limit,
		// so that the limit is hit while the literals run
		rt := New()
		if _, err := rt.RunScript("setup.js", "var f = new Function('n', "+body+"); f(1)"); err != nil {
			t.Fatal(err)
		}
		rt.SetMemoryLimit(48 << 20)
		rt.SetTimeLimit(5 * time.Second)
		start := time.Now()
		done := make(chan error, 1)
		go func() { _, err := rt.RunScript("attack.js", "f(0); 1"); done <- err }()
		select {
		case err := <-done:
			if !isInterrupted(err) {
				t.Errorf("%.50s: got %v", body, err)
			}
		case <-time.After(30 * time.Second):
			rt.Interrupt("watchdog")
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			t.Fatalf("%.50s: not stopped by the limits", body)
		}
		if d := time.Since(start); d > 12*time.Second {
			t.Fatalf("%.50s: took %v", body, d)
		}
	}
}

// The URI transcoding loops poll for interrupts and check the output
// size by iteration count: with surrogate pairs (encode) or escape
// sequences (decode, unescape) the input index skips ahead and used to
// step over every poll.
func TestURICodingPollsAndCharges(t *testing.T) {
	if testing.Short() {
		t.Skip("builds 100+ MB strings")
	}
	for _, c := range []struct{ setup, attack string }{
		{`var s = "\ud83d\ude00".repeat(2**22)`, `for (;;) encodeURIComponent(s)`},
		{`var s = "\ud83d\ude00".repeat(2**22)`, `for (;;) encodeURI(s)`},
		{`var s = "%u00e9".repeat(2**24)`, `for (;;) unescape(s)`},
		{`var s = "%F0%9F%98%80".repeat(2**22)`, `for (;;) decodeURIComponent(s)`},
	} {
		rt := New()
		rt.SetMemoryLimit(512 << 20)
		if _, err := rt.RunScript("setup.js", c.setup); err != nil {
			t.Fatal(err)
		}
		rt.SetTimeLimit(100 * time.Millisecond)
		start := time.Now()
		done := make(chan error, 1)
		go func() { _, err := rt.RunScript("attack.js", c.attack); done <- err }()
		var err error
		select {
		case err = <-done:
		case <-time.After(20 * time.Second):
			rt.Interrupt("watchdog")
			<-done
			t.Fatalf("%s: not stopped", c.attack)
		}
		// one call on these inputs takes ~0.5-1 s: the limit must cut it
		if d := time.Since(start); !isInterrupted(err) || d > 400*time.Millisecond {
			t.Errorf("%s: %v after %v", c.attack, err, d)
		}
	}
	// the output of encodeURIComponent is charged as it grows: 2^23 pairs
	// make a 96 MB string, over a 64 MB limit
	rt := New()
	rt.SetMemoryLimit(64 << 20)
	_, err := rt.RunScript("enc.js", `var s = "\ud83d\ude00".repeat(2**23); encodeURIComponent(s).length`)
	if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("got %v", err)
	}
}

// A nested function referring to an Annex B block function declared later
// in the enclosing function: the var binding appears when the block is
// analyzed, after the reference, and used to stay in a register that the
// nested function then read and wrote in its own frame (its locals, its
// iterator state, or past the end of its frame).
func TestAnnexBLateBlockFunctionCaptured(t *testing.T) {
	cases := []struct{ src, want string }{
		{`function outer() { function q() { var mine = "Q-LOCAL-0"; return late } { function late() { return 1 } } return String(q()) } outer()`,
			"function late() { return 1 }"},
		{`function outer() { function q() { var mine = "intact"; late = "W"; return mine } { function late() { return 1 } } return q() + ":" + late } outer()`,
			"intact:W"},
		{`function outer() { function q() { var out = []; for (var x of [1, 2]) { late = "E"; out.push(x) } return out.join() } { function late() {} } return q() + late } outer()`,
			"1,2E"},
		{`function outer() { function q() { var out = []; for (var x in {k: 1}) out.push(typeof late); return out.join() } { function late() {} } return q() } outer()`,
			"function"},
		{`var decl = []; for (var i = 0; i < 60000; i++) decl.push("v" + i + "=" + i);
		 (0, eval)("(function outer() { var " + decl.join(",") + "; function q() { late = 'W'; return late } { function late() { return 1 } } return q() + v0 })")()`,
			"W0"},
		{`function outer() { var r = typeof q(); { function late() {} } return r + typeof q(); function q() { return typeof late } } outer()`,
			"stringstring"},
	}
	for _, lazy := range []bool{false, true} {
		save := lazyEnabled
		lazyEnabled = lazy
		for i, c := range cases {
			rt := New()
			v, err := rt.RunScript("annexb.js", c.src)
			if err != nil {
				t.Errorf("lazy=%v #%d: %v", lazy, i, err)
				continue
			}
			if got := rt.ToGoString(v); got != c.want {
				t.Errorf("lazy=%v #%d: got %q, want %q", lazy, i, got, c.want)
			}
		}
		lazyEnabled = save
	}
}

// The syntax tree and analysis of a compilation are reachable from no
// root, so the walk cannot see them (4 MB of "x=1;" used to take ~400 MB
// with a 64 MB limit). The compiler's polls charge them as memory in
// flight: a compilation that does not fit is terminated.
func TestCompileMemoryCharged(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles several MB")
	}
	for _, src := range []string{
		`(0, eval)("x=1;".repeat(1e6))`,
		`new Function("x=1;".repeat(1e6))`,
		`var s = "a;".repeat(2e6); (0, eval)(s)`,
	} {
		_, err := runHostile(t, src, 30*time.Second, func(rt *Runtime) { rt.SetMemoryLimit(64 << 20) })
		if !isInterrupted(err) || !strings.Contains(err.Error(), "memory") {
			t.Errorf("%s: got %v", src, err)
		}
	}
	// a script of a realistic size still compiles under a small limit
	_, err := runHostile(t, `var src = ""; for (var i = 0; i < 20000; i++) src += "function f" + i + "(a, b) { var c = a + b * " + i + "; return c > 10 ? f" + i + "(c - 1, b) : c }\n";
		(0, eval)(src); typeof f19999`, 30*time.Second, func(rt *Runtime) { rt.SetMemoryLimit(64 << 20) })
	if err != nil {
		t.Fatal(err)
	}
}

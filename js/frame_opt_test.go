package js

import (
	"reflect"
	"strings"
	"testing"
)

func TestFrameCL1Layout(t *testing.T) {
	ft := reflect.TypeOf(frame{})
	if ft.Size() > 136 {
		t.Errorf("sizeof(frame) = %d, want <= 136", ft.Size())
	}
	for _, name := range []string{"code", "env", "fn", "pc", "lb", "base", "ret", "hbase", "argc", "entry", "construct"} {
		f, ok := ft.FieldByName(name)
		if !ok {
			t.Fatalf("frame missing field %s", name)
		}
		end := f.Offset + f.Type.Size()
		if f.Offset >= 64 || end > 64 {
			t.Errorf("frame.%s spans [%d, %d), want inside Cache Line 1 (< 64)", name, f.Offset, end)
		}
	}
}

// TestInlineFrameRecursionAndOverflow verifies deep recursion past the initial
// inline frame slice capacity, stack overflow recovery, clean VM unwinding,
// and aliasing safety when vm.frames reallocates inside getters, setters,
// operators, constructors, fast calls, and class heritage evaluation.
func TestInlineFrameRecursionAndOverflow(t *testing.T) {
	rt := New()
	src := `
var out = [];

// 1. Deep recursion well past initial []frame cap (32)
function sumTo(n) {
	if (n <= 0) return 0;
	return n + sumTo(n - 1);
}
out.push(sumTo(150));

// 2. Stack overflow recovery + clean unwind + subsequent calls
var depth = 0;
function blow() { depth++; return blow(); }
try {
	blow();
	out.push("no-error");
} catch (e) {
	out.push(e.constructor.name, depth > 100);
}
out.push(sumTo(40));

// 3. Reallocate vm.frames inside slowGetProp, slowPutProp, slowGetElem,
//    slowPutElem, slowAdd, slowNew, fastCall, fastBoundCall, createClass.
function growFrames(n) {
	return n <= 0 ? 1 : growFrames(n - 1) + 1;
}
var obj = {
	get p() { return growFrames(80); },
	set p(v) { this._v = v + growFrames(80); }
};
out.push(obj.p);
obj.p = 10;
out.push(obj._v);

var arr = {};
Object.defineProperty(arr, "0", {
	get() { return growFrames(80); },
	set(v) { this._e = v + growFrames(80); }
});
out.push(arr[0]);
arr[0] = 5;
out.push(arr._e);

var addable = { valueOf() { return growFrames(80); } };
out.push(addable + 1);

function Ctor(n) { this.v = n > 0 ? new Ctor(n - 1).v + 1 : 0; }
out.push(new Ctor(70).v);

function callRec(n) { return n <= 0 ? 0 : callRec.call(null, n - 1) + 1; }
out.push(callRec(70));

var boundRec = (function brec(n) { return n <= 0 ? 0 : boundRec(n - 1) + 1; }).bind(null);
out.push(boundRec(70));

function Base() {}
var protoGetterHost = new Proxy(Base, {
	get(t, k, r) {
		if (k === "prototype") { growFrames(80); }
		return Reflect.get(t, k, r);
	}
});
class Sub extends protoGetterHost {
	m() { return 42; }
}
out.push(new Sub().m());

out.join("|");
`
	v, err := rt.RunScript("frame_rec.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "11325|RangeError|true|820|81|91|81|86|82|70|70|70|42"
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if len(rt.vm.frames) != 0 || rt.vm.sp != 0 || rt.callDepth != 0 {
		t.Fatalf("VM not clean after execution: frames=%d sp=%d depth=%d", len(rt.vm.frames), rt.vm.sp, rt.callDepth)
	}
}

// TestInlineFrameGenerators checks value-embedded generator.frame across sync
// generators, async generators, nested yield*, throw/return into suspended
// generators, and interleaved suspend/resume.
func TestInlineFrameGenerators(t *testing.T) {
	rt := New()
	src := `
var out = [];

// Basic generator with locals, try/finally, and interleaved suspend/resume
function* counter(start, step) {
	var x = start;
	try {
		while (true) {
			var inc = yield x;
			x += inc !== undefined ? inc : step;
		}
	} finally {
		out.push("finally:" + start + ":" + x);
	}
}
var g1 = counter(10, 2);
var g2 = counter(100, 5);
out.push(g1.next().value, g2.next().value, g1.next(3).value, g2.next().value);
out.push(g1.return("done1").value);
try {
	g2.throw(new Error("boom2"));
} catch (e) {
	out.push("caught:" + e.message);
}

// Nested yield* with catch/return
function* inner(a) {
	var b = yield a + 1;
	try {
		yield b + 2;
	} catch (e) {
		yield "inner-caught:" + e;
	}
	return a * 10;
}
function* outer() {
	var r = yield* inner(3);
	yield "ret:" + r;
}
var og = outer();
out.push(og.next().value);
out.push(og.next(20).value);
out.push(og.throw("err").value);
out.push(og.next().value);
out.push(og.next().done);

// Generator pushing deep frames between yields
function deep(n) { return n <= 0 ? 0 : deep(n - 1) + 1; }
function* genDeep() {
	var a = deep(60);
	var b = yield a;
	return a + b + deep(60);
}
var gd = genDeep();
out.push(gd.next().value, gd.next(7).value);

// Async generator with await + yield*
var asyncRes = "";
async function* agInner() {
	yield await Promise.resolve("a");
	yield await Promise.resolve("b");
}
async function* agOuter() {
	yield* agInner();
	yield await Promise.resolve("c");
}
(async function() {
	var parts = [];
	for await (var v of agOuter()) {
		parts.push(v);
	}
	asyncRes = parts.join(",");
})();

out.join("|");
`
	v, err := rt.RunScript("frame_gen.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rt.RunJobs()
	want := "10|100|13|105|finally:10:13|done1|finally:100:105|caught:boom2|4|22|inner-caught:err|ret:30|true|60|127"
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("sync got  %s\nwant %s", got, want)
	}
	av, err := rt.Global().Get(rt, "asyncRes")
	if err != nil {
		t.Fatalf("get asyncRes: %v", err)
	}
	if got := rt.ToGoString(av); got != "a,b,c" {
		t.Fatalf("async generator got %q, want %q", got, "a,b,c")
	}
	if len(rt.vm.frames) != 0 || rt.vm.sp != 0 || rt.callDepth != 0 {
		t.Fatalf("VM not clean after generators: frames=%d sp=%d depth=%d", len(rt.vm.frames), rt.vm.sp, rt.callDepth)
	}
}

// TestInlineFrameThisBoxingAndFastPrologue checks sloppy this boxing vs strict
// this vs arrow this, on both the initial call (setupFrame) and subsequent
// calls (opCall fast prologue), plus missing args and local slot clearing.
func TestInlineFrameThisBoxingAndFastPrologue(t *testing.T) {
	rt := New()
	src := `
var out = [];

function sloppy(a, b) {
	var loc;
	return [typeof this, this === globalThis, this instanceof Number, this instanceof String, this instanceof Boolean, a, b, loc].join(",");
}
function strictFn(a, b) {
	"use strict";
	var loc;
	return [typeof this, this === null, this === undefined, a, b, loc].join(",");
}
var obj = { tag: 1, s: sloppy, t: strictFn };
Object.defineProperty(Number.prototype, "_testSloppy", { value: sloppy, configurable: true });
var arrowHost = {
	make() {
		return (a, b) => {
			var loc;
			return [this === arrowHost, a, b, loc].join(",");
		};
	}
};
var arrowFn = arrowHost.make();

// Call each function twice so both first-call setupFrame and subsequent
// opCall fast prologue are exercised across all receiver kinds.
for (var round = 0; round < 2; round++) {
	out.push(sloppy(1));
	out.push(obj.s(4));
	out.push((42)._testSloppy(5));
	out.push(sloppy.call(undefined, 1, 2));
	out.push(sloppy.call(null, 1, 2, 3));
	out.push(sloppy.call(obj, 4));
	out.push(sloppy.call(42, 5));
	out.push(sloppy.call("hi", 6));
	out.push(sloppy.call(true, 7));

	out.push(strictFn(1));
	out.push(obj.t(5));
	out.push(strictFn.call(undefined, 1, 2));
	out.push(strictFn.call(null, 1, 2));
	out.push(strictFn.call(42, 3));
	out.push(strictFn.call("hi", 4));
	out.push(strictFn.call(obj, 5));

	out.push(arrowFn(8));
	out.push(arrowFn.call(null, 8, 9));
	out.push(arrowFn.call(42, 10));
}
delete Number.prototype._testSloppy;

// Verify locals are cleared between repeated calls (no stale values left on stack)
function dirtyLocals(flag) {
	var x, y, z;
	if (flag) {
		x = 111; y = 222; z = 333;
		return x + y + z;
	}
	return [x, y, z].map(v => v === undefined ? "u" : String(v)).join(",");
}
out.push(dirtyLocals(true), dirtyLocals(false), dirtyLocals(true), dirtyLocals(false));

out.join("|");
`
	v, err := rt.RunScript("frame_this.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	half := strings.Join([]string{
		"object,true,false,false,false,1,,",
		"object,false,false,false,false,4,,",
		"object,false,true,false,false,5,,",
		"object,true,false,false,false,1,2,",
		"object,true,false,false,false,1,2,",
		"object,false,false,false,false,4,,",
		"object,false,true,false,false,5,,",
		"object,false,false,true,false,6,,",
		"object,false,false,false,true,7,,",
		"undefined,false,true,1,,",
		"object,false,false,5,,",
		"undefined,false,true,1,2,",
		"object,true,false,1,2,",
		"number,false,false,3,,",
		"string,false,false,4,,",
		"object,false,false,5,,",
		"true,8,,",
		"true,8,9,",
		"true,10,,",
	}, "|")
	want := half + "|" + half + "|666|u,u,u|666|u,u,u"
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// TestInlineFrameExceptionUnwindAndStackTrace verifies exception unwinding
// across many frames (forcing []frame growth) and Error.stack accuracy.
func TestInlineFrameExceptionUnwindAndStackTrace(t *testing.T) {
	rt := New()
	src := `
Error.stackTraceLimit = 80;
var log = [];
function leaf() {
	throw new Error("deep-boom");
}
function level(n) {
	try {
		if (n <= 0) return leaf();
		return level(n - 1);
	} finally {
		if (n === 0 || n === 25 || n === 50) {
			log.push("fin:" + n);
		}
	}
}
function top() {
	try {
		level(50);
	} catch (e) {
		return e.stack;
	}
}
var st = top();
st + "\nLOG:" + log.join(",");
`
	v, err := rt.RunScript("unwind.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := rt.ToGoString(v)
	if !strings.Contains(got, "Error: deep-boom") {
		t.Fatalf("missing error header in stack:\n%s", got)
	}
	if !strings.Contains(got, "at leaf (unwind.js:") {
		t.Fatalf("missing leaf frame in stack:\n%s", got)
	}
	if !strings.Contains(got, "at top (unwind.js:") {
		t.Fatalf("missing top frame in stack:\n%s", got)
	}
	if n := strings.Count(got, "at level (unwind.js:"); n != 51 {
		t.Fatalf("expected 51 level frames in stack, got %d:\n%s", n, got)
	}
	if !strings.HasSuffix(got, "LOG:fin:0,fin:25,fin:50") {
		t.Fatalf("finally blocks ran in wrong order:\n%s", got)
	}
	if len(rt.vm.frames) != 0 || rt.vm.sp != 0 || rt.callDepth != 0 {
		t.Fatalf("VM not clean after unwind: frames=%d sp=%d depth=%d", len(rt.vm.frames), rt.vm.sp, rt.callDepth)
	}
}

// TestInlineFrameZeroAllocCalls verifies that recursive JS-to-JS calls using
// the inline []frame stack and fast call prologue allocate zero heap objects
// per call once warmed up.
func TestInlineFrameZeroAllocCalls(t *testing.T) {
	if reviewRace {
		t.Skip("skipping alloc count check under -race")
	}
	rt := New()
	_, err := rt.RunScript("zero_alloc.js", `
function inc(x) { return x + 1; }
function rec(n, acc) {
	if (n <= 0) return acc;
	return rec(n - 1, inc(acc));
}
function run() {
	var s = 0;
	for (var i = 0; i < 100; i++) {
		s += rec(10, 0);
	}
	return s;
}
run();
`)
	if err != nil {
		t.Fatalf("setup error: %v", err)
	}
	fn, err := rt.Global().Get(rt, "run")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	var got Value
	allocs := testing.AllocsPerRun(5, func() {
		var err error
		got, err = rt.Call(fn, Undefined)
		if err != nil {
			t.Fatal(err)
		}
	})
	if got.Float() != 1000 {
		t.Fatalf("got %v, want 1000", got.Float())
	}
	if allocs > 2 {
		t.Fatalf("recursive JS calls allocated %.1f objects per 1000-call run (want <= 2)", allocs)
	}
}

// TestInlineFrameSecurityHardening verifies:
// 1. resetIfIdle shrinks vm.frames after deep recursion so peak capacity is not pinned.
// 2. directEval refreshes its frame pointer if compileStringsHook runs JS that grows vm.frames.
// 3. Bound-function chains still unwrap iteratively under callDepth bounds alongside the single-level fast path.
func TestInlineFrameSecurityHardening(t *testing.T) {
	// 1. Frame slice shrinks on idle reset after deep recursion (>256 frames).
	rt := New()
	v, err := rt.RunScript("shrink.js", `
		function rec(n) { return n <= 0 ? 0 : rec(n - 1) + 1; }
		rec(400);
	`)
	if err != nil {
		t.Fatalf("deep recursion error: %v", err)
	}
	if v.Float() != 400 {
		t.Fatalf("rec(400) = %v, want 400", v.Float())
	}
	// Run a trivial script so resetIfIdle runs on entry/exit.
	if _, err := rt.RunScript("idle.js", `1`); err != nil {
		t.Fatal(err)
	}
	if cap(rt.vm.frames) > 256 {
		t.Fatalf("vm.frames cap = %d after idle reset, want <= 256", cap(rt.vm.frames))
	}

	// 2. directEval with compileStringsHook growing vm.frames via JS re-entry.
	rtEval := New()
	if _, err := rtEval.RunScript("helper.js", `function grow(n) { return n <= 0 ? 0 : grow(n - 1) + 1; }`); err != nil {
		t.Fatal(err)
	}
	growFn, err := rtEval.Global().Get(rtEval, "grow")
	if err != nil {
		t.Fatal(err)
	}
	rtEval.SetCompileStringsHook(func(_ *CompileRequest) error {
		_, err := rtEval.Call(growFn, Undefined, Int(120))
		return err
	})
	v, err = rtEval.RunScript("eval_grow.js", `
		var obj = { x: 42 };
		function f() { return eval("this.x + 1"); }
		f.call(obj);
	`)
	if err != nil {
		t.Fatalf("directEval with frame-growing hook failed: %v", err)
	}
	if v.Float() != 43 {
		t.Fatalf("directEval result = %v, want 43", v.Float())
	}

	// 3. Single-level 0-arg bound fast path AND deep bound chains (call & construct).
	rtBound := New()
	rtBound.SetMaxCallDepth(300)
	v, err = rtBound.RunScript("bound.js", `
		function base(a, b) { return (this && this.v || 0) + a + b; }
		var b0 = base.bind({ v: 10 });
		var r0 = b0(3, 4);
		function C(x) { this.x = x; }
		var BC = C.bind(null);
		var r1 = new BC(7).x;
		// Chain 200 deep with bound args (< maxCallDepth=300)
		var fn = function() { return arguments.length; };
		for (var i = 0; i < 200; i++) fn = fn.bind(null, i);
		var r2 = fn(999);
		// Calling a 400-deep bound chain exceeds maxCallDepth=300 and throws RangeError
		var deep = function() {};
		for (var i = 0; i < 400; i++) deep = deep.bind(null);
		var threw = false;
		try { deep(); } catch (e) { threw = e instanceof RangeError; }
		[r0, r1, r2, threw].join(",");
	`)
	if err != nil {
		t.Fatalf("bound chain error: %v", err)
	}
	if got, want := rtBound.ToGoString(v), "17,7,201,true"; got != want {
		t.Fatalf("bound chain got %q, want %q", got, want)
	}
}

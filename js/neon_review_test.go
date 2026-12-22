package js

import (
	"strings"
	"testing"
	"time"
)

// Regression tests for the independent (Neon) review of the VM performance
// work. Each test names the finding id it covers (see TODO.md).

func neonRun(t *testing.T, src string) string {
	t.Helper()
	rt := New()
	rt.SetTimeLimit(5 * time.Second)
	rt.SetMemoryLimit(256 << 20)
	v, err := rt.RunScript("neon.js", src)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	return rt.ToGoString(v)
}

func neonExpect(t *testing.T, name, src, want string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Helper()
		if got := neonRun(t, src); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	})
}

// H1: the add-property transition cache of a put site warmed on an
// ordinary object must not add a shadow "length" data slot to an Array.
func TestNeonH1TransICArrayLength(t *testing.T) {
	neonExpect(t, "truncate", `
		function setLen(o, v) { o.length = v; }
		setLen({}, 10);
		let arr = [1, 2, 3];
		Object.setPrototypeOf(arr, Object.prototype);
		setLen(arr, 1);
		JSON.stringify([arr.length, arr[1], arr[2], Object.getOwnPropertyNames(arr), Array.prototype.slice.call(arr)])
	`, `[1,null,null,["0","length"],[1]]`)
	neonExpect(t, "rangeerror", `
		function setLen(o, v) { o.length = v; }
		setLen({}, 10);
		let arr = [1, 2, 3];
		Object.setPrototypeOf(arr, Object.prototype);
		let threw = false;
		try { setLen(arr, -1); } catch (e) { threw = e.name; }
		JSON.stringify([threw, arr.length, Object.getOwnPropertyNames(arr)])
	`, `["RangeError",3,["0","1","2","length"]]`)
	neonExpect(t, "readonly", `
		"use strict";
		function setLen(o, v) { o.length = v; }
		setLen({}, 10);
		let arr = [1, 2, 3];
		Object.defineProperty(arr, "length", { writable: false });
		Object.setPrototypeOf(arr, Object.prototype);
		let threw = false;
		try { setLen(arr, 1); } catch (e) { threw = e.name; }
		JSON.stringify([threw, arr.length])
	`, `["TypeError",3]`)
	neonExpect(t, "reflect-construct", `
		function setLen(o, v) { o.length = v; }
		setLen({}, 10);
		function F() {}
		F.prototype = Object.prototype;
		const arr = Reflect.construct(Array, [1, 2, 3], F);
		setLen(arr, 1);
		JSON.stringify([Array.isArray(arr), arr.length, arr[2], Object.getOwnPropertyNames(arr)])
	`, `[true,1,null,["0","length"]]`)
	neonExpect(t, "get-after-put", `
		function setLen(o, v) { o.length = v; }
		function getLen(o) { return o.length; }
		let obj = {};
		setLen(obj, 10);
		getLen(obj);
		let arr = [1, 2, 3];
		Object.setPrototypeOf(arr, Object.prototype);
		let e = "";
		try { setLen(arr, -5); } catch (x) { e = x.name; }
		JSON.stringify([e, getLen(arr), Array.prototype.slice.call(arr).length])
	`, `["RangeError",3,3]`)
	// the other direction: a site warmed on arrays stays correct for objects
	neonExpect(t, "array-then-object", `
		function setFoo(o, v) { o.foo = v; return o; }
		function getFoo(o) { return o.foo; }
		const a = setFoo([1], 1), b = setFoo([2], 2);
		const o = setFoo({}, 3);
		JSON.stringify([getFoo(a), getFoo(b), getFoo(o), Object.keys(o), Object.keys(a)])
	`, `[1,2,3,["foo"],["0","foo"]]`)
}

// H2: property-read inline caches warmed on an ordinary object whose
// prototype has "length" must not serve that value for an Array.
func TestNeonH2GetICArrayLength(t *testing.T) {
	neonExpect(t, "depth1", `
		let p = { length: 99 };
		let o = Object.create(p);
		let a = [1, 2, 3];
		Object.setPrototypeOf(a, p);
		function getArgLen(x) { return x.length; }
		function getLocalLen(x) { let y = x; return y.length; }
		function getThisLen() { return this.length; }
		function getExprLen(x) { return (0, x).length; }
		let w = [getArgLen(o), getLocalLen(o), getThisLen.call(o), getExprLen(o)];
		let got = [getArgLen(a), getLocalLen(a), getThisLen.call(a), getExprLen(a)];
		JSON.stringify([w, got])
	`, `[[99,99,99,99],[3,3,3,3]]`)
	neonExpect(t, "method-depth2", `
		let p2 = { length() { return "HIJACKED"; } };
		let p1 = Object.create(p2);
		let o = Object.create(p1);
		let a = [1, 2, 3];
		Object.setPrototypeOf(a, p1);
		function callLen(x) { return x.length(); }
		let w = callLen(o);
		let res;
		try { res = "CALLED:" + callLen(a); } catch (e) { res = "THREW:" + e.name; }
		JSON.stringify([w, res])
	`, `["HIJACKED","THREW:TypeError"]`)
	neonExpect(t, "method-depth1", `
		let p = { length() { return "HIJACKED"; } };
		let o = Object.create(p);
		let a = [1, 2, 3];
		Object.setPrototypeOf(a, p);
		function callLen(x) { return x.length(); }
		let w = callLen(o);
		let res;
		try { res = "CALLED:" + callLen(a); } catch (e) { res = "THREW:" + e.name; }
		JSON.stringify([w, res])
	`, `["HIJACKED","THREW:TypeError"]`)
	neonExpect(t, "reflect-construct", `
		const p = { length: 99 };
		const o = Object.create(p);
		function F() {}
		F.prototype = p;
		const arr = Reflect.construct(Array, [1, 2, 3], F);
		function getLen(x) { return x.length; }
		JSON.stringify([getLen(o), getLen(arr)])
	`, `[99,3]`)
}

// H3: class expressions without heritage push one value; an underestimated
// stack size made a long argument list of classes index past vm.stack.
func TestNeonH3ClassStackEffect(t *testing.T) {
	neonExpect(t, "many-class-args", `
		function id() { return arguments.length; }
		const f = new Function("id", "return id(" + Array(5000).fill("class{}").join(",") + ");");
		String(f(id))
	`, `5000`)
	neonExpect(t, "many-class-args-heritage", `
		function id() { return arguments.length; }
		const f = new Function("id", "return id(" + Array(5000).fill("class extends Object{}").join(",") + ");");
		String(f(id))
	`, `5000`)
}

// M1: Function.prototype.apply's dense-array fast path must re-read the
// elements after user code (hole getters) ran, and charge its copy.
func TestNeonM1CreateListFromArrayLike(t *testing.T) {
	neonExpect(t, "hole-getter-migrates", `
		const a = [, 1];
		Object.defineProperty(Array.prototype, 0, { configurable: true, get() {
			Object.defineProperty(a, 1, { get() { return 99; }, configurable: true });
			return 10;
		} });
		try { JSON.stringify(((x, y) => [x, y]).apply(null, a)); } finally { delete Array.prototype[0]; }
	`, `[10,99]`)
	neonExpect(t, "hole-getter-reallocs", `
		const a = [, 1];
		Object.defineProperty(Array.prototype, 0, { configurable: true, get() {
			for (let i = 0; i < 100; i++) a.push(i);
			a[1] = 77;
			return 10;
		} });
		try { JSON.stringify(((x, y) => [x, y]).apply(null, a)); } finally { delete Array.prototype[0]; }
	`, `[10,77]`)
	neonExpect(t, "hole-getter-shrinks", `
		const a = [, 1, 2];
		Object.defineProperty(Array.prototype, 0, { configurable: true, get() { a.length = 1; return 10; } });
		try { JSON.stringify(((x, y, z) => [x, y, z]).apply(null, a)); } finally { delete Array.prototype[0]; }
	`, `[10,null,null]`)
	t.Run("charged", func(t *testing.T) {
		rt := New()
		rt.SetMemoryLimit(128 << 20)
		rt.SetTimeLimit(5 * time.Second)
		if _, err := rt.RunScript("setup.js", `var dense = new Array(500000).fill(7);`); err != nil {
			t.Fatal(err)
		}
		before := rt.MemoryUsage()
		v, err := rt.RunScript("apply.js", `Math.max.apply(null, dense)`)
		if err != nil || v.Export() != float64(7) {
			t.Fatalf("got %v, %v", v.Export(), err)
		}
		if d := rt.MemoryUsage() - before; d < 500000*16 {
			t.Errorf("apply of a 500k dense array charged %d bytes", d)
		}
	})
}

// M2: closing an array iterator early must call a user-installed return
// method (own, on %ArrayIteratorPrototype%, or further up).
func TestNeonM2IteratorCloseArrayIter(t *testing.T) {
	neonExpect(t, "own", `
		let closed = 0;
		const it = [1, 2, 3][Symbol.iterator]();
		it.return = function() { closed++; return { done: true }; };
		for (const x of it) { break; }
		const it2 = [1, 2, 3][Symbol.iterator]();
		it2.return = function() { closed++; return { done: true }; };
		const [first] = it2;
		String(closed)
	`, `2`)
	neonExpect(t, "array-iterator-proto", `
		let closed = 0;
		const iterProto = Object.getPrototypeOf([][Symbol.iterator]());
		iterProto.return = function() { closed++; return { done: true }; };
		try {
			for (const x of [1, 2, 3]) { break; }
			const [a] = [1, 2, 3];
		} finally { delete iterProto.return; }
		for (const x of [1, 2, 3]) { break; }
		String(closed)
	`, `2`)
	neonExpect(t, "iterator-proto", `
		let closed = 0;
		const ip = Object.getPrototypeOf(Object.getPrototypeOf([][Symbol.iterator]()));
		ip.return = function() { closed++; return { done: true }; };
		try { for (const x of [1, 2, 3]) { break; } } finally { delete ip.return; }
		String(closed)
	`, `1`)
	neonExpect(t, "object-proto", `
		let closed = 0;
		Object.prototype.return = function() { closed++; return { done: true }; };
		try { for (const x of [1, 2, 3]) { break; } } finally { delete Object.prototype.return; }
		String(closed)
	`, `1`)
}

// M3: overwriting RegExp.prototype.exec in place must disable the regexp
// fast paths.
func TestNeonM3PristineRegexpExec(t *testing.T) {
	neonExpect(t, "exec-assign", `
		const orig = RegExp.prototype.exec;
		let calls = 0;
		RegExp.prototype.exec = function(s) { calls++; return null; };
		let r;
		try {
			r = [/a/.test("a"), "a".match(/a/g), "a".replace(/a/, "X"), "a,b".split(/,/)];
		} finally { RegExp.prototype.exec = orig; }
		JSON.stringify([calls > 0, r, /a/.test("a")])
	`, `[true,[false,null,"a",["a,b"]],true]`)
}

// M4: an integer-indexed write converts the value before checking the index
// (the conversion may grow a resizable buffer).
func TestNeonM4TypedArrayPutConvertFirst(t *testing.T) {
	neonExpect(t, "resize-in-valueOf", `
		const ab1 = new ArrayBuffer(4, { maxByteLength: 16 });
		const ta1 = new Uint8Array(ab1);
		ta1[5] = { valueOf() { ab1.resize(10); return 42; } };
		const ab2 = new ArrayBuffer(4, { maxByteLength: 16 });
		const ta2 = new Uint8Array(ab2);
		ta2["5"] = { valueOf() { ab2.resize(10); return 42; } };
		let n = 0;
		const ta3 = new Uint8Array(2);
		ta3[7] = { valueOf() { n++; return 1; } };
		ta3[-1] = { valueOf() { n++; return 1; } };
		JSON.stringify([ta1[5], ta2[5], n])
	`, `[42,42,2]`)
}

// L1: spreading an array whose hole getter grows the source charges the
// growth to the memory limit.
func TestNeonL1SpreadGrowthCharged(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(4 << 20)
	rt.SetTimeLimit(5 * time.Second)
	_, err := rt.RunScript("spread.js", `
		const a = [,];
		Object.defineProperty(Array.prototype, 0, { configurable: true, get() { a.length = 250000; return 1; } });
		try { const b = [...a]; b.length } finally { delete Array.prototype[0]; }
	`)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("want out-of-memory error, got %v", err)
	}
}

// L2: for-in skips keys deleted (even if a non-enumerable prototype property
// shadows them) or made non-enumerable during the loop.
func TestNeonL2ForInEnumerability(t *testing.T) {
	neonExpect(t, "delete-shadowed", `
		const o = { a: 1, toString: 2 };
		const k = [];
		for (const x in o) { k.push(x); if (x === "a") delete o.toString; }
		JSON.stringify(k)
	`, `["a"]`)
	neonExpect(t, "made-nonenumerable", `
		const o = { a: 1, b: 2 };
		const k = [];
		for (const x in o) { k.push(x); if (x === "a") Object.defineProperty(o, "b", { enumerable: false }); }
		JSON.stringify(k)
	`, `["a"]`)
	neonExpect(t, "deleted-but-enumerable-on-proto", `
		const p = { b: 0 };
		const o = Object.create(p);
		o.a = 1; o.b = 2;
		const k = [];
		for (const x in o) { k.push(x); if (x === "a") delete o.b; }
		JSON.stringify(k)
	`, `["a","b"]`)
}

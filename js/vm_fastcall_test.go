package js

import "testing"

// TestFastCallPaths checks the opCall fast natives (Function.prototype.call
// and apply of plain closures, charCodeAt, Math.imul/floor, Map get/has,
// Array push), array literals built by opArrayLit, the typed-array element
// fast paths, and the run1 cases for Mod, PutGlobal, nullish jumps and
// entry-frame returns against the generic paths (expected values from
// Node 20).
func TestFastCallPaths(t *testing.T) {
	cases := []struct{ src, want string }{
		{`var r = [];
function sl() { return typeof this + ":" + arguments.length + ":" + [].join.call(arguments, "/"); }
function st() { "use strict"; return String(this) + ":" + arguments.length; }
r.push(sl.call(), sl.call(null, 1), sl.call(5, 1, 2, 3), st.call(), st.call(7, 8), st.call(undefined, 1, 2));
r.push(sl.apply(), sl.apply(null), sl.apply(null, [1, 2]), sl.apply(null, null), st.apply(3, [4, 5, 6]));
function w() { return sl.apply(this, arguments); }
function wm(a, b) { a = 9; return sl.apply(this, arguments); }
r.push(w(1, 2), w.call("s", "x"), wm(1, 2), wm());
function wm2(a, b) { arguments[1] = "B"; b = b + "!"; var t = sl.apply(null, arguments); a = "A"; return t + "," + sl.apply(null, arguments); }
r.push(wm2(1, 2, 3), wm2(1));
function wm3(a) { delete arguments[0]; arguments[0] = "re"; a = "p"; return sl.apply(null, arguments); }
r.push(wm3(1, 2));
function wm4(a) { Object.defineProperty(arguments, 0, { value: "d", writable: false }); a = "q"; return sl.apply(null, arguments); }
r.push(wm4(1));
function inner(a) { return function () { return a } }
function wm5(a, b) { var g = inner(a); b = "c"; return sl.apply(null, arguments) + g(); }
r.push(wm5(1, 2));
var holes = [1, , 3]; Array.prototype[1] = "P"; r.push(sl.apply(null, holes)); delete Array.prototype[1];
r.push(sl.apply(null, { length: 2, 0: "a", 1: "b" }));
function lenArgs() { arguments.length = 1; return sl.apply(null, arguments); }
r.push(lenArgs(1, 2, 3));
function delArgs() { delete arguments[0]; return sl.apply(null, arguments); }
r.push(delArgs(1, 2));
try { sl.apply(null, 5) } catch (e) { r.push(e.constructor.name) }
try { Function.prototype.call.call(5) } catch (e) { r.push(e.constructor.name) }
class C { constructor() { this.x = 1 } }
try { C.call({}) } catch (e) { r.push(e.constructor.name) }
function* g() { yield 1 } r.push(g.call(null).next().value);
async function af() { return 1 } r.push(af.call(null) instanceof Promise);
var bound = sl.bind("b", 1); r.push(bound.call(null, 2));
r.push(Math.max.apply(null, [1, 5, 3]), Math.max.call(null, 4, 2));
function rec(n) { return n ? rec.call(null, n - 1) + 1 : 0 } r.push(rec(50));
var depth = 0; function deep() { depth++; deep.call(null) } try { deep() } catch (e) { r.push(e.constructor.name, depth > 100) }
function thrower() { throw new Error("t") } try { thrower.call(null) } catch (e) { r.push(e.message) }
var big = []; for (var i = 0; i < 1000; i++) big.push(i); r.push(sl.apply(null, big).length > 0);
r.push(Reflect.apply(sl, null, [1]));
var o = { m: function () { return this === o } }; r.push(o.m.call(o), o.m.apply(o, []));
r.join("|")`,
			"object:0:|object:1:1|object:3:1/2/3|undefined:0|7:1|undefined:2|object:0:|object:0:|object:2:1/2|object:0:|3:3|object:2:1/2|object:1:x|object:2:9/2|object:0:|object:3:1/B!/3,object:3:A/B!/3|object:1:1,object:1:A|object:2:re/2|object:1:d|object:2:1/c1|object:3:1/P/3|object:2:a/b|object:1:1|object:2:/2|TypeError|TypeError|TypeError|1|true|object:2:1/2|5|4|50|RangeError|true|t|true|object:1:1|true|true"},
		{`var r = [];
var s = "h\u00e9llo\ud83d\ude00";
r.push(s.charCodeAt(), s.charCodeAt(1), s.charCodeAt(-0.5), s.charCodeAt(1.9), s.charCodeAt(-1), s.charCodeAt(99), s.charCodeAt(NaN), s.charCodeAt(Infinity), s.charCodeAt("2"), s.charCodeAt(null), s.charCodeAt(6));
try { String.prototype.charCodeAt.call(null, 0) } catch (e) { r.push(e.constructor.name) }
r.push(String.prototype.charCodeAt.call(123, 1));
r.push(Math.imul(3, 4), Math.imul(0xffffffff, 5), Math.imul(2**31, 2), Math.imul(NaN, 1), Math.imul("3", 4), Math.imul(2));
r.push(Object.is(Math.floor(-0), -0), Math.floor(-1.5), Math.floor(NaN), Math.floor("2.5"), Math.floor(), Math.floor(Infinity));
var m = new Map([[1, "a"], ["1", "b"], [NaN, "n"], [0, "z"]]);
r.push(m.get(1), m.get("1"), m.get(NaN), m.get(-0), m.get(2), m.has(-0), m.has(3), m.get());
try { Map.prototype.get.call({}, 1) } catch (e) { r.push(e.constructor.name) }
class M2 extends Map {} var m2 = new M2([[1, 2]]); r.push(m2.get(1), m2.has(1));
var a = []; for (var i = 0; i < 10; i++) r.length, a.push(i); r.push(a.length, a.push(10), a.join(""));
var fz = Object.freeze([1]); try { fz.push(2) } catch (e) { r.push(e.constructor.name) }
var sealed = Object.seal([1]); try { sealed.push(2) } catch (e) { r.push(e.constructor.name) }
var log = []; Object.defineProperty(Array.prototype, 5, { set(v) { log.push("set" + v) }, configurable: true });
var pa = [0, 1, 2, 3, 4]; pa.push(5); r.push(log.join(), pa.length); delete Array.prototype[5];
var ro = [1, 2]; Object.defineProperty(ro, "length", { writable: false }); try { ro.push(3) } catch (e) { r.push(e.constructor.name) }
r.push(Array.prototype.push.call({ length: 2 }, "x"));
function lit(x, y) { return [x, y, x + y] } var l1 = lit(1, 2), l2 = lit(3, 4);
l1.push(9); l1.push(10);
r.push(l1.join(), l2.join(), [1].length, [, 1].length, [1, ...[2, 3]].join(), [[1, 2], [3]].join(";"), Array.isArray([0]), [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16].length);
function* gl() { var t = [1, yield 2, 3]; return t.join() } var it = gl(); it.next(); r.push(it.next("Y").value);
var big5 = [1, 2, 3, 4, 5]; big5[10] = 1; r.push(big5.length, Object.getPrototypeOf([1, 2]) === Array.prototype);
try { [1, (function () { throw "E" })(), 3] } catch (e) { r.push(e) }
var kinds = [Int8Array, Uint8Array, Uint8ClampedArray, Int16Array, Uint16Array, Int32Array, Uint32Array, Float32Array, Float64Array];
for (var K of kinds) { var ta = new K(4); ta[0] = 300.7; ta[1] = -1.5; ta[2] = NaN; ta[3] = 2**32 + 5; ta[4] = 1; r.push(K.name + ":" + [ta[0], ta[1], ta[2], ta[3], ta[4], ta[-1], ta[1.5]].join(",")); }
var buf = new ArrayBuffer(16), f64 = new Float64Array(buf, 8, 1); f64[0] = 2.5; r.push(f64[0], new Uint8Array(buf)[15]);
var rab = new ArrayBuffer(8, { maxByteLength: 16 }), tr = new Uint8Array(rab); tr[7] = 7; rab.resize(4); r.push(tr[7], tr.length); rab.resize(16); r.push(tr[7], tr.length);
var fixed = new Uint8Array(rab, 0, 8); rab.resize(4); r.push(fixed[0], fixed.length); fixed[1] = 5; rab.resize(8); r.push(fixed[1]);
var big64 = new BigInt64Array(2); big64[0] = 5n; r.push(big64[0] === 5n);
try { big64[1] = 1 } catch (e) { r.push(e.constructor.name) }
var u8c = new Uint8ClampedArray(2); u8c[0] = 2.5; u8c[1] = 3.5; r.push(u8c.join());
var f32 = new Float32Array(1); f32[0] = 0.1; r.push(f32[0]);
var tav = new Int32Array(2); tav[0] = { valueOf() { return 7 } }; r.push(tav[0]);
r.push(Object.is(-0 % 1, -0), Object.is(0 % 5, 0), 7 % 3, -7 % 3, 7 % -3, 5.5 % 2, 2**53 % 3, 9007199254740991 % 2, Object.is(-4 % 2, -0), 4 % 0, 1 % Infinity);
var gv = 1; gv = 2; let gl2 = 3; gl2 = 4; const gc = 5; try { eval("gc = 6") } catch (e) { r.push(e.constructor.name) }
function setg() { gv = gv + 1; gl2 = gl2 + 1 } for (var i = 0; i < 3; i++) setg(); r.push(gv, gl2);
Object.defineProperty(globalThis, "rog", { value: 1, writable: false }); function setro() { rog = 2 } setro(); r.push(rog);
function setros() { "use strict"; rog = 2 } try { setros() } catch (e) { r.push(e.constructor.name) }
var u, n = null, z = 0; r.push(u ?? "d", n ?? "d", z ?? "d", u?.x, n?.x.y, ({ a: 1 })?.a, ` + "`" + `${"s"}${1}${u}` + "`" + `);
r.push([1, 2, 3].map(function (x) { return x * 2 }).join(), [3, 1, 2].sort(function (a, b) { return a - b }).join(), [1, 2].reduce(function (a, b) { return a + b }));
function Ctor() { this.v = 1 } r.push(Reflect.construct(Ctor, []).v, [1].map(function () { return this }, "t")[0] + "");
r.join("|")`,
			"104|233|104|233|NaN|NaN|104|NaN|108|104|56832|TypeError|50|12|-5|0|0|12|0|true|-2|NaN|2|NaN|Infinity|a|b|n|z||true|false||TypeError|2|true|10|11|012345678910|TypeError|TypeError|set5|6|TypeError|3|1,2,3,9,10|3,4,7|1|2|1,2,3|1,2;3|true|17|1,Y,3|11|true|E|Int8Array:44,-1,0,5,,,|Uint8Array:44,255,0,5,,,|Uint8ClampedArray:255,0,0,255,,,|Int16Array:300,-1,0,5,,,|Uint16Array:300,65535,0,5,,,|Int32Array:300,-1,0,5,,,|Uint32Array:300,4294967295,0,5,,,|Float32Array:300.70001220703125,-1.5,NaN,4294967296,,,|Float64Array:300.7,-1.5,NaN,4294967301,,,|2.5|64||4|0|16||0|0|true|TypeError|2,4|0.10000000149011612|7|true|true|1|-1|1|1.5|2|1|true|NaN|1|TypeError|5|7|1|TypeError|d|d|0|||1|s1undefined|2,4,6|1,2,3|3|1|t"},
	}
	for _, c := range cases {
		rt := New()
		v, err := rt.RunScript("t.js", c.src)
		if err != nil {
			t.Errorf("%s\nerror: %v", c.src, err)
			continue
		}
		if got := rt.ToGoString(v); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
}

// TestFastBoundAndCallNatives checks semantic equivalence and zero-allocation
// dispatch for Array.prototype.pop, Object.prototype.hasOwnProperty,
// Function.prototype.call on fast natives, and bound calls (both plain
// closures and Function.prototype.call.bind(native)).
func TestFastBoundAndCallNatives(t *testing.T) {
	rt := New()
	src := `
var r = [];
var call = Function.prototype.call;
var _cca = call.bind(String.prototype.charCodeAt);
var _push = call.bind(Array.prototype.push);
var _pop = call.bind(Array.prototype.pop);
var _hasOwn = call.bind(Object.prototype.hasOwnProperty);
var _mget = call.bind(Map.prototype.get);
var _mhas = call.bind(Map.prototype.has);

var s = "abc\u00e9";
r.push(_cca(s, 0), _cca(s, 3), _cca(s, 99), String.prototype.charCodeAt.call(s, 1));
try { _cca(null, 0); } catch (e) { r.push(e.constructor.name); }

var a = [];
r.push(_push(a, 10), Array.prototype.push.call(a, 20), _pop(a), Array.prototype.pop.call(a), _pop(a), a.pop());
var sp = [1, , 3]; sp.pop(); r.push(sp.pop(), sp.length);
var fz = Object.freeze([1]); try { _pop(fz); } catch (e) { r.push(e.constructor.name); }

var o = Object.create({ inh: 1 }); o.own = 2; o[0] = 3;
r.push(_hasOwn(o, "own"), _hasOwn(o, "inh"), _hasOwn(o, "0"), _hasOwn([1], "length"), Object.prototype.hasOwnProperty.call(o, "own"));

r.push(Object.is(Math.abs(-0), 0), Math.abs(-3.5), Math.abs(NaN), Math.abs("-4"));

var m = new Map([["k", 7], [1, 9]]);
r.push(_mhas(m, "k"), _mget(m, "k"), _mhas(m, "z"), Map.prototype.get.call(m, 1));

function add3(a, b, c) { return this.base + a + b + c; }
var b1 = add3.bind({ base: 100 }, 10);
var b2 = call.bind(add3);
r.push(b1(2, 3), b2({ base: 50 }, 1, 2, 3));
var bd = 0; function brec() { bd++; brecBound(); } var brecBound = brec.bind(null);
try { brecBound(); } catch (e) { r.push(e.constructor.name, bd > 100); }
r.join("|");
`
	v, err := rt.RunScript("bound_test.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "97|233|NaN|98|TypeError|1|2|20|10||||1|TypeError|true|false|true|true|true|true|3.5|NaN|4|true|7|false|9|115|56|RangeError|true"
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}

	// Verify bound closure + call.bind(native) dispatch allocates zero heap objects per call.
	rt2 := New()
	_, err = rt2.RunScript("alloc_setup.js", `
var call = Function.prototype.call;
var _cca = call.bind(String.prototype.charCodeAt);
var _push = call.bind(Array.prototype.push);
var _pop = call.bind(Array.prototype.pop);
var _hasOwn = call.bind(Object.prototype.hasOwnProperty);
function f(a, b) { return (this.x + a + b) | 0; }
var bf = f.bind({ x: 3 }, 5);
var obj = { a: 1 };
var stk = [0, 0, 0, 0]; stk.length = 0;
function bench() {
	var sum = 0;
	for (var i = 0; i < 100; i++) {
		_push(stk, _cca("abcdef", i & 3));
		var v = _pop(stk);
		sum += bf(v) + (_hasOwn(obj, "a") ? 1 : 0);
	}
	return sum;
}
bench();
`)
	if err != nil {
		t.Fatalf("setup error: %v", err)
	}
	fn, err := rt2.Global().Get(rt2, "bench")
	if err != nil {
		t.Fatalf("get bench: %v", err)
	}
	allocs := testing.AllocsPerRun(5, func() {
		if _, err := rt2.Call(fn, Undefined); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 2 {
		t.Fatalf("bound/native fast call loop allocated %.1f objects per 100-iter run (want <= 2)", allocs)
	}
}

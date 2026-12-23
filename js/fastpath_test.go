package js

import (
	"strings"
	"testing"
	"time"
)

// Tests for the interpreter fast paths (superinstructions, inline caches,
// fused allocations): each checks that the fast path and the generic path
// agree, in particular when a fast path has to fall back.
func TestFastPaths(t *testing.T) {
	cases := []struct{ src, want string }{
		// fused this/getarg/getlocal + getprop: miss, getter, primitive,
		// array length, nullish
		{`function P(){ this.a = 1 } P.prototype = { get g(){ return "G" } };
		  var o = new P(), r = [];
		  for (var i = 0; i < 3; i++) r.push(o.a, o.g);
		  function f(x){ return x.length } r.push(f("abc"), f([1,2]), f({length: 7}));
		  function h(x){ let y = x; return y.foo } try { h(null) } catch (e) { r.push(e instanceof TypeError) }
		  r.join()`, "1,G,1,G,1,G,3,2,7,true"},
		// fused put-prop + pop: setter, frozen object, add property
		{`"use strict"; var log = [], o = { set s(v){ log.push(v) }, a: 0 };
		  for (var i = 0; i < 3; i++) { o.s = i; o.a = i }
		  var fz = Object.freeze({a: 1}), err = "";
		  try { fz.a = 2 } catch (e) { err = e.constructor.name }
		  log.join() + "|" + o.a + "|" + err`, "0,1,2|2|TypeError"},
		// fused compare + jump: non-numbers, NaN, strings, objects with valueOf
		{`var r = [], n = NaN, v = { valueOf(){ r.push("v"); return 1 } };
		  if (n < 1) r.push("bad"); else r.push("nan");
		  if ("a" < "b") r.push("str");
		  if (v < 2) r.push("obj");
		  if (1 >= 1) r.push("ge"); if (!(2 <= 1)) r.push("le");
		  var s = "x"; if (s === "x") r.push("seq"); if (s !== "y") r.push("sne");
		  if (0 === -0) r.push("zero"); if (n !== n) r.push("nanne");
		  r.join()`, "nan,str,v,obj,ge,le,seq,sne,zero,nanne"},
		// bitwise and shift fast paths at the int32 edges
		{`[2147483648 | 0, -2147483649 | 0, 4294967295 >>> 0, -1 >>> 0, -1.5 >>> 0, 1 << 31, 1 << 32,
		   1 << -1, -8 >> 1, -8 >>> 28, NaN | 0, Infinity ^ 1, 3.7 & 7, -0.5 | 0, 2**53 | 0,
		   0x80000000 >> 0, 5 >>> 33, "3" | 0].join()`,
			"-2147483648,2147483647,4294967295,4294967295,4294967295,-2147483648,1,-2147483648,-4,15,0,1,3,0,0,-2147483648,2,3"},
		// arithmetic fast paths and their slow paths
		{`var o = { valueOf(){ return 4 } };
		  [7 - 2, 7 * 2, 7 / 2, 7 % 2, 2 ** 10, o - 1, "6" / "2", 1n - 2n === -1n, 5 % -0].join()`,
			"5,14,3.5,1,1024,3,3,true,NaN"},
		// numeric element keys stay numbers; compound assignment on typed
		// arrays and arrays with constant indexes
		{`var X = new Int32Array(4), a = [1, 2], o = {}, log = [];
		  X[1] ^= 5; X[1] += 2; a[0] += 10; o[1.5] = "f"; o[-0] = "z";
		  var p = new Proxy({}, { get(t, k){ log.push(typeof k + ":" + k); return 1 } });
		  p[3] += 1; p[-0];
		  [X[1], a[0], o["1.5"], o["0"], log.join(";")].join()`,
			"7,11,f,z,string:3;string:0"},
		// global IC with lexical bindings and TDZ
		{`let g1 = 1; var g2 = 2; function f(){ return g1 + g2 } var s = f() + f();
		  globalThis.g2 = 10; s += f(); s`, "17"},
		// for-of stays correct when the array iteration protocol changes
		{`var a = [1, 2, 3], r = [];
		  for (const x of a) r.push(x);
		  var orig = Array.prototype[Symbol.iterator];
		  Array.prototype[Symbol.iterator] = function* () { yield "p" };
		  for (const x of a) r.push(x);
		  Array.prototype[Symbol.iterator] = orig;
		  for (const x of a) r.push(x);
		  var ip = Object.getPrototypeOf([][Symbol.iterator]()), next = ip.next;
		  ip.next = function () { return { done: true } };
		  for (const x of a) r.push("never");
		  ip.next = next;
		  for (const x of [9]) r.push(x);
		  r.join()`, "1,2,3,p,1,2,3,9"},
		// closures: inline slots outgrown by added properties
		{`function f(){} for (var i = 0; i < 10; i++) f["p" + i] = i;
		  var g = () => 1; g.x = 1; g.y = 2; g.z = 3;
		  [f.p9, f.length, f.name, f.prototype.constructor === f, g.z, g.name].join()`, "9,0,f,true,3,g"},
		// constructor slack tracking and inline object slots
		{`function P(a){ this.a = a; this.b = 2; this.c = 3 }
		  var ps = []; for (var i = 0; i < 5; i++) ps.push(new P(i));
		  ps[4].d = 4; ps[4].e = 5; ps[4].f = 6;
		  var o = {x: 1, y: 2}; o.z = 3; o.w = 4; o.v = 5;
		  [ps[4].a, ps[4].f, Object.keys(ps[4]).length, o.v, Object.keys(o).join("")].join()`, "4,6,6,5,xyzwv"},
		// constant pool deduplication keeps distinct values apart
		{`function f(){ return [0, -0, NaN, "0", 1, "1", 1.5, "NaN", 0, "0"] }
		  f().map(v => Object.is(v, -0) ? "-0" : typeof v + ":" + v).join()`,
			"number:0,-0,number:NaN,string:0,number:1,string:1,number:1.5,string:NaN,number:0,string:0"},
		{`function f(){ return [` + manyConsts(40) + `] } f().join("")`, manyConstsWant(40)},
		// callee names in error messages
		{`var o = {}; var m = []; try { o.nope() } catch (e) { m.push(e.message) }
		  try { new o.nope2() } catch (e) { m.push(e.message) }
		  try { undefinedFn() } catch (e) { m.push(e.constructor.name) }
		  m.join("|")`, "o.nope is not a function|o.nope2 is not a constructor|ReferenceError"},
		// polymorphic prototype-chain IC sites
		{`class A { m(){ return "A" } } class B extends A {} class C extends B {}
		  class D { m(){ return "D" } }
		  var xs = [new C, new D, new B, new A, new C], r = [];
		  for (var k = 0; k < 3; k++) for (var x of xs) r.push(x.m());
		  A.prototype.m = function(){ return "a" };
		  for (var x of xs) r.push(x.m());
		  r.slice(10).join("")`, "ADAAAaDaaa"},
		// virtual array iterators (for-of / array destructuring over plain
		// arrays): mutation during iteration, holes read through the
		// prototype, a return() added later (break, destructuring, throw),
		// rest elements, generators suspended mid-loop
		{`var r = [], a = [1, 2, 3];
		  for (const x of a) { r.push(x); if (x === 1) a.push(4); if (x === 3) a.length = 3 }
		  Array.prototype[1] = "P"; var h = [0, , 2]; for (const x of h) r.push(x); delete Array.prototype[1];
		  Object.defineProperty(Array.prototype, 5, { get(){ r.push("g"); return "G" }, configurable: true });
		  var [p, , q = "d", ...rest] = [7, 8, undefined, 9, 10, , 12]; delete Array.prototype[5];
		  r.push(p, q, rest.join(":"));
		  var IP = Object.getPrototypeOf([][Symbol.iterator]()), cl = [];
		  IP.return = function () { cl.push(this.next().value); return {} };
		  for (const x of [1, 2, 3]) if (x === 2) break;
		  var [u] = [5, 6];
		  try { for (const x of [1, 2]) throw 1 } catch (e) {}
		  var [...all] = [1, 2]; for (const x of [1]) {}
		  delete IP.return;
		  function* g(xs) { for (const x of xs) yield x * 2 } var it = g([1, 2, 3]); it.next();
		  r.push([...it].join(":"), cl.join(":"), u);
		  r.join()`, "1,2,3,0,P,2,g,7,d,9:10:G:12,4:6,3:6:2,5"},
		// polymorphic read ICs: own, prototype, getter and absent entries,
		// invalidated by prototype changes, shape changes and setPrototypeOf
		{`function rd(o){ return o.k } var r = [];
		  class A { get k(){ return "gA" } } class B extends A {}
		  var P = { k: "pk" }, objs = [{k: 1}, {a: 0, k: 2}, Object.create(P), new B, {z: 1}, Object.create(null), {get k(){ return "own" }}];
		  for (var i = 0; i < 3; i++) for (var o of objs) r.push(rd(o));
		  r.push("|");
		  Object.prototype.k = "OP"; P.k = "pk2"; A.prototype.x = 1;
		  for (var o of objs) r.push(rd(o));
		  delete Object.prototype.k; Object.setPrototypeOf(objs[4], P);
		  for (var o of objs) r.push(rd(o));
		  r.join()`, "1,2,pk,gA,,,own,1,2,pk,gA,,,own,1,2,pk,gA,,,own,|,1,2,pk2,gA,OP,,own,1,2,pk2,gA,pk2,,own"},
		// typed arrays read non-numeric keys through the ICs; length getter
		// inlined only while it is the original
		{`var a = new Float64Array(8), b = new Uint8Array(3), r = [];
		  function len(x){ return x.length } function sub(x){ return typeof x.subarray }
		  for (var i = 0; i < 3; i++) r.push(len(a), len(b), sub(a));
		  var ab = new ArrayBuffer(16), c = new Int32Array(ab); r.push(len(c)); ab.transfer(); r.push(len(c));
		  Object.defineProperty(b, "length", { value: 42 }); r.push(len(b), len(a));
		  var TA = Object.getPrototypeOf(Int8Array.prototype);
		  Object.defineProperty(TA, "length", { get(){ return "L" } }); r.push(len(a), len(new Int8Array(2)));
		  r.join()`, "8,3,function,8,3,function,8,3,function,4,0,42,8,L,L"},
		// Object.keys/values/entries and spread/rest fast paths: property
		// order with symbols and index keys, non-enumerable and deleted
		// properties, getters (which may delete later keys), exclusions
		{`var s = Symbol("s"), r = [];
		  var o = { b: 1, [s]: "S", a: 2 }; Object.defineProperty(o, "h", { value: 3, enumerable: false });
		  r.push(Object.keys(o).join(""), Object.values(o).join(""), Object.entries(o).join(";"));
		  var c = { ...o, z: 0 }; r.push(Reflect.ownKeys(c).map(String).join(""), c[s]);
		  var { b, ...rest } = c; r.push(Reflect.ownKeys(rest).map(String).join(""));
		  var g = { x: 1, get y(){ delete this.z; return "Y" }, z: 3 };
		  r.push(Object.values(g).join(""), Object.keys(g).join(""));
		  var g2 = { get y(){ return "Y" }, z: 3 }; r.push(JSON.stringify({ ...g2 }));
		  var d = { p: 1, q: 2, t: 3 }; delete d.q; r.push(Object.keys(d).join(""), JSON.stringify({ ...d }));
		  var n = { b: 1, 2: "two", a: 3, 1: "one" }; r.push(Object.keys(n).join(""), Object.keys({ ...n }).join(""));
		  var k1 = Object.keys(d); k1.push("m"); r.push(Object.keys(d).join(""));
		  r.push(Object.keys(function f(a){}).length, JSON.stringify({ ...[1, , 3] }), JSON.stringify({ ..."ab" }));
		  r.join("|")`, "ba|12|b,1;a,2|bazSymbol(s)|S|azSymbol(s)|1Y|xy|{\"y\":\"Y\",\"z\":3}|pt|{\"p\":1,\"t\":3}|12ba|12ba|pt|0|{\"0\":1,\"2\":3}|{\"0\":\"a\",\"1\":\"b\"}"},
		// polymorphic ICs over one shape with different prototypes (host
		// wrappers of different interfaces), then prototype changes
		{`var Node = { get nodeType() { return this.t }, get firstChild() { return this.k } };
		  var Elem = Object.create(Node), Div = Object.create(Elem), Span = Object.create(Elem), Text = Object.create(Node);
		  Elem.tag = function () { return "E" + this.t };
		  function mk(p, t, k) { var o = Object.create(p); o.t = t; o.k = k; return o }
		  var objs = [mk(Div, 1, "d"), mk(Span, 2, "s"), mk(Text, 3, "x"), mk(Div, 4, "d2"), mk(Elem, 5, "e")];
		  var r = [];
		  function rd(o) { return o.nodeType + o.firstChild }
		  function tg(o) { return o.tag ? o.tag() : "-" }
		  for (var i = 0; i < 3; i++) for (var j = 0; j < objs.length; j++) r.push(rd(objs[j]), tg(objs[j]));
		  Object.defineProperty(Node, "nodeType", { get() { return "N" + this.t } });
		  Span.tag = function () { return "S" };
		  for (var j = 0; j < objs.length; j++) r.push(rd(objs[j]), tg(objs[j]));
		  Object.setPrototypeOf(objs[2], Div);
		  r.push(rd(objs[2]), tg(objs[2]));
		  r.join()`, "1d,E1,2s,E2,3x,-,4d2,E4,5e,E5,1d,E1,2s,E2,3x,-,4d2,E4,5e,E5,1d,E1,2s,E2,3x,-,4d2,E4,5e,E5,N1d,E1,N2s,S,N3x,-,N4d2,E4,N5e,E5,N3x,E3"},
	}
	for _, c := range cases {
		rt := New()
		v, err := rt.RunScript("t.js", c.src)
		if err != nil {
			t.Errorf("%s\nerror: %v", c.src, err)
			continue
		}
		if got := rt.ToGoString(v); got != c.want {
			t.Errorf("%s\ngot  %s\nwant %s", c.src, got, c.want)
		}
	}
}

func manyConsts(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			b.WriteString(`"s` + string(rune('a'+i%26)) + `"`)
		} else {
			b.WriteString(strings.Repeat("1", 1+i%5))
		}
	}
	return b.String()
}

func manyConstsWant(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			b.WriteString("s" + string(rune('a'+i%26)))
		} else {
			b.WriteString(strings.Repeat("1", 1+i%5))
		}
	}
	return b.String()
}

// Fused compare-and-jump loops still honour Interrupt at the back edge.
func TestFastPathInterrupt(t *testing.T) {
	for _, src := range []string{
		`for (var i = 0; i < 1e18; i++) {}`,
		`var i = 0; while (i !== -1) i = (i + 1) | 0;`,
		`var i = 0; do { i++ } while (i > 0);`,
		`function f(a){ var o = {x: 1}; for (var i = 0; a.length > -1; i++) o.x = i } f([])`,
	} {
		_, err := runHostile(t, src, 10*time.Second, func(rt *Runtime) {
			go func() {
				time.Sleep(50 * time.Millisecond)
				rt.Interrupt("stop")
			}()
		})
		if !isInterrupted(err) {
			t.Errorf("%s: want InterruptedError, got %v", src, err)
		}
	}
}

// Generators stepped without result objects, promise reactions queued
// without closures (species intact or not) and dense array builtin
// results. Expected output checked against node.
func TestFastPathsGenPromise(t *testing.T) {
	rt := New()
	if _, err := rt.RunScript("t.js", "var out;\n"+`var r = [];
// generators stepped by for-of/spread/destructuring/Array.from
function* g(n) { for (var i = 0; i < n; i++) yield i; return "R" }
r.push([...g(3)].join(""));
var s = 0; for (var x of g(4)) s += x; r.push(s);
var [a, b] = g(5); r.push(a + b);
function* d() { yield* [7, 8]; yield* g(2); var z = yield* g(1); r.push(z) }
r.push(Array.from(d()).join(""));
var it = g(2); for (var y of it) { if (y === 0) break } r.push(JSON.stringify(it.next()));
var gn = g(2); gn.next = function () { return { done: true } }; r.push([...gn].length);
var gp = Object.getPrototypeOf(g(0)); var on = gp.next;
gp.next = function () { var x = on.call(this); return x.done ? x : { value: x.value * 10, done: false } };
r.push([...g(3)].join()); gp.next = on;
function* reent() { try { [...self] } catch (e) { r.push(e instanceof TypeError) } yield 1 } var self = reent(); [...self];
var res = g(1).next(); r.push(Object.keys(res).join(), res.value, res.done);
// promise reactions run in order with species intact and changed
var log = [];
Promise.resolve(1).then(v => log.push("a" + v));
Promise.reject(2).then(null, v => log.push("b" + v));
var p = Promise.resolve(3); p.then(v => log.push("c" + v)).then(v => log.push("d" + v));
class MyP extends Promise {} var mp = MyP.resolve(4).then(v => v); r.push(mp instanceof MyP);
var q = Promise.resolve(5); q.constructor = MyP; r.push(q.then(() => {}) instanceof MyP);
var desc = Object.getOwnPropertyDescriptor(Promise, Symbol.species);
Object.defineProperty(Promise, Symbol.species, { get() { log.push("sp"); return Promise }, configurable: true });
Promise.resolve(6).then(v => log.push("e" + v));
Object.defineProperty(Promise, Symbol.species, desc);
Promise.resolve(7).then(v => log.push("f" + v));
// array builtins store dense results
r.push([1, 2, 3].map(x => x * 2).join(), [1, , 3].map(x => x).length, 1 in [1, , 3].map(x => x));
r.push([5, 6, 7, 8].filter(x => x & 1).join(), Array.prototype.map.call({ length: 2, 0: "x", 1: "y" }, x => x + x).join());
var fr = Object.freeze([1, 2]); r.push([].concat(fr, [3]).join(), [3, 1, 2].slice(1).join());
Promise.resolve().then(() => {}).then(() => {}).then(() => { r.push(log.join()); out = r.join("|") });
`); err != nil {
		t.Fatal(err)
	}
	rt.RunJobs()
	v, err := rt.RunScript("u.js", "out")
	if err != nil {
		t.Fatal(err)
	}
	want := `012|6|1|R|78010|{"done":true}|0|0,10,20|true|value,done|0|false|true|true|2,4,6|3|false|5,7|xx,yy|1,2,3|1,2|sp,a1,b2,c3,e6,f7,d4`
	if got := rt.ToGoString(v); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

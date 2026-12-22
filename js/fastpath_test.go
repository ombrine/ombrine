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

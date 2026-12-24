package js

import "testing"

func benchKeyed(b *testing.B, setup string) {
	rt := New()
	if _, err := rt.RunScript("setup", setup+`
function run(n) { var s = 0; for (var i = 0; i < n; i++) { var k = keys[i % keys.length]; s += o[k]; o[k] = s & 7; if (("x" + (i & 63)) in o) s++; } return s; }`); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("run", `run(1000)`); err != nil {
			b.Fatal(err)
		}
	}
}

// Keyed reads, writes and `in` on a dictionary object of 200 properties,
// on a fast-shape object of 40, and on a small dictionary.
func BenchmarkKeyedDict200(b *testing.B) {
	benchKeyed(b, `var o = {}, keys = []; for (var i = 0; i < 200; i++) { o["key" + i] = i; keys.push("key" + i); } delete o.key0; o.key0 = 0;`)
}

func BenchmarkKeyedShape40(b *testing.B) {
	benchKeyed(b, `var o = {}, keys = []; for (var i = 0; i < 12; i++) { o["key" + i] = i; keys.push("key" + i); }`)
}

func BenchmarkKeyedDict6(b *testing.B) {
	benchKeyed(b, `var o = {}, keys = []; for (var i = 0; i < 7; i++) { o["key" + i] = i; keys.push("key" + i); } delete o.key3; keys.splice(3, 1);`)
}

// Building objects with many properties: the transition chain and its
// lookup index.
func BenchmarkBuildShape30(b *testing.B) {
	rt := New()
	if _, err := rt.RunScript("setup", `function run(n) { var r; for (var i = 0; i < n; i++) { var o = {}; for (var j = 0; j < 30; j++) o["p" + j] = j; r = o.p29 + o.p3; } return r; }`); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("run", `run(100)`); err != nil {
			b.Fatal(err)
		}
	}
}

func benchRun(b *testing.B, setup string) {
	rt := New()
	if _, err := rt.RunScript("setup", setup); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("run", `run(2000)`); err != nil {
			b.Fatal(err)
		}
	}
}

// Property reads and writes through the inline caches: own properties,
// a method on the prototype, three shapes at one site.
func BenchmarkPropAccess(b *testing.B) {
	benchRun(b, `function P(a, b) { this.a = a; this.b = b; this.c = 0 } P.prototype.sum = function() { return this.a + this.b };
var os = [new P(1, 2), new P(3, 4), {a: 1, b: 2, c: 0, sum: P.prototype.sum}, {b: 1, a: 2, c: 0, sum: P.prototype.sum}];
function run(n) { var s = 0, o = os[0]; for (var i = 0; i < n; i++) { s += o.a + o.b; o.c = s & 15; s += o.sum(); var q = os[i & 3]; s += q.a + q.sum(); q.c = i; } return s; }`)
}

// Object creation: literals, a constructor, properties assigned one by
// one after creation.
func BenchmarkObjectCreate(b *testing.B) {
	benchRun(b, `function P(a, b) { this.a = a; this.b = b; this.c = 0 }
function run(n) { var s = 0; for (var i = 0; i < n; i++) { var o = {x: i, y: 2, z: 3}; var p = new P(i, o); var q = {}; q.a = i; q.b = o; q.c = p; q.d = 1; q.e = 2; s += o.x + p.a + q.d; } return s; }`)
}

// Function objects: closures that are only called, a constructor made
// and used once, a prototype assigned to a fresh function.
func BenchmarkClosureCreate(b *testing.B) {
	benchRun(b, `function run(n) { var s = 0; for (var i = 0; i < n; i++) { var f = function(a) { return a + i }; var g = function(a) { return a - 1 }; s += f(1) + g(2); } return s; }`)
}

func BenchmarkCtorCreateAndNew(b *testing.B) {
	benchRun(b, `function run(n) { var s = 0; for (var i = 0; i < n; i++) { var F = function(a) { this.a = a }; var o = new F(i); s += o.a; } return s; }`)
}

func BenchmarkCtorCreateSetProto(b *testing.B) {
	benchRun(b, `var proto = {get() { return this.a }};
function run(n) { var s = 0; for (var i = 0; i < n; i++) { var F = function(a) { this.a = a }; F.prototype = proto; F.prototype.k = 1; var o = new F(i); s += o.get(); } return s; }`)
}

// Arrays: indexed loops, for-of, callbacks.
func BenchmarkArrayIterate(b *testing.B) {
	benchRun(b, `var a = []; for (var i = 0; i < 64; i++) a.push(i);
function run(n) { var s = 0; for (var r = 0; r < n / 40; r++) { for (var i = 0; i < a.length; i++) s += a[i]; for (var v of a) s += v; a.forEach(function(v) { s += v }); a[r & 63] = r; } return s; }`)
}

// Calls: plain functions, methods, closures.
func BenchmarkCalls(b *testing.B) {
	benchRun(b, `function add(a, b) { return a + b } var o = {k: 1, m(a) { return a + this.k }}; var inc = (function(d) { return function(a) { return a + d } })(2);
function run(n) { var s = 0; for (var i = 0; i < n * 2; i++) { s = add(s, i) & 1023; s = o.m(s); s = inc(s); } return s; }`)
}

// Objects with built-in state or exotic behaviour: typed arrays, Map,
// promises, mapped arguments.
func BenchmarkTypedArraySum(b *testing.B) {
	benchRun(b, `var t = new Float64Array(256); for (var i = 0; i < 256; i++) t[i] = i;
function run(n) { var s = 0; for (var r = 0; r < n / 100; r++) { for (var i = 0; i < t.length; i++) s += t[i]; t[r & 255] = s & 7; } return s; }`)
}

func BenchmarkMapGetSet(b *testing.B) {
	benchRun(b, `var m = new Map(), ks = []; for (var i = 0; i < 100; i++) { var k = {id: i}; ks.push(k); m.set(k, i); m.set("s" + i, i); }
function run(n) { var s = 0; for (var i = 0; i < n; i++) { var k = ks[i % 100]; s += m.get(k); m.set(k, s & 15); if (m.has("s" + (i & 63))) s++; } return s; }`)
}

func BenchmarkPromiseChain(b *testing.B) {
	benchRun(b, `var out = 0;
function run(n) { var p = Promise.resolve(0); for (var i = 0; i < n / 4; i++) p = p.then(function(v) { return v + 1 }); p.then(function(v) { out = v }); return n; }`)
}

func BenchmarkArgumentsObject(b *testing.B) {
	benchRun(b, `function f(a, b) { a = a + 1; return arguments[0] + arguments.length + b } function g() { return arguments.length }
function run(n) { var s = 0; for (var i = 0; i < n; i++) { s += f(i, 2) + g(1, 2, 3); } return s; }`)
}

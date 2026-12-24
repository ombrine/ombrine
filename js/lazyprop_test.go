package js

import (
	"testing"
)

// lazyTestProp is a LazyProperty that counts its resolutions.
type lazyTestProp struct {
	rt       *Runtime
	name     string
	accessor bool
	setter   bool
	n        *int
}

func (p *lazyTestProp) ResolveLazy() (fn, set *Object) {
	*p.n++
	if !p.accessor {
		name := p.name
		return p.rt.NewFunction(p.name, 2, func(rt *Runtime, this Value, args []Value) (Value, error) {
			return String("m:" + name), nil
		}), nil
	}
	name := p.name
	fn = p.rt.NewFunction("get "+p.name, 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		return String("g:" + name), nil
	})
	if p.setter {
		set = p.rt.NewFunction("set "+p.name, 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
			return Undefined, this.Object().Set(rt, "_"+name, args[0])
		})
	}
	return fn, set
}

// lazyPair builds two objects with the same members, `lazy` with lazy
// definitions and `eager` with the function objects created up front, on
// prototypes P (lazy) and Q (eager) of instances a and b.
func lazyPair(t *testing.T) (rt *Runtime, n *int) {
	t.Helper()
	rt = New()
	n = new(int)
	lazy, eager := rt.NewObject(), rt.NewObject()
	lazy.DefineDataProperty("first", Number(1), true, true, true)
	eager.DefineDataProperty("first", Number(1), true, true, true)
	def := func(name string, accessor, setter bool) {
		lp := &lazyTestProp{rt: rt, name: name, accessor: accessor, setter: setter, n: n}
		ep := &lazyTestProp{rt: rt, name: name, accessor: accessor, setter: setter, n: new(int)}
		if accessor {
			lazy.DefineLazyAccessor(name, lp, true, true)
			g, s := ep.ResolveLazy()
			eager.DefineAccessor(name, g, s, true, true)
		} else {
			lazy.DefineLazyMethod(name, lp, true, true, true)
			f, _ := ep.ResolveLazy()
			eager.DefineDataProperty(name, f.Value(), true, true, true)
		}
	}
	def("alpha", false, false)
	def("beta", true, false)
	def("gamma", true, true)
	def("delta", false, false)
	lazy.DefineDataProperty("last", Number(2), true, true, true)
	eager.DefineDataProperty("last", Number(2), true, true, true)
	rt.Global().DefineDataProperty("P", lazy.Value(), true, true, true)
	rt.Global().DefineDataProperty("Q", eager.Value(), true, true, true)
	return rt, n
}

func lazyEval(t *testing.T, rt *Runtime, src string) string {
	t.Helper()
	v, err := rt.RunScript("lazy", src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	s, err := rt.ToString(v)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return s
}

// describe renders everything a script can see of an object's own
// properties (order, attributes, kinds, function names and lengths).
const lazyDescribe = `function describe(o) {
  return Reflect.ownKeys(o).map(k => {
    const d = Object.getOwnPropertyDescriptor(o, k);
    const f = x => typeof x === "function" ? x.name + "/" + x.length + "/" + String(x) : String(x);
    return String(k) + ":" + ("value" in d ? "v=" + f(d.value) + ",w=" + d.writable : "g=" + f(d.get) + ",s=" + f(d.set)) +
      ",e=" + d.enumerable + ",c=" + d.configurable;
  }).join("|");
}`

func TestLazyPropertiesLookEager(t *testing.T) {
	rt, n := lazyPair(t)
	lazyEval(t, rt, lazyDescribe)
	// operations that do not need the functions create none
	for _, src := range []string{
		`Object.keys(P).join() === Object.keys(Q).join()`,
		`Reflect.ownKeys(P).join() === Reflect.ownKeys(Q).join()`,
		`"alpha" in P && P.hasOwnProperty("beta") && Object.hasOwn(P, "gamma")`,
		`(function(){ var a = []; for (var k in P) a.push(k); var b = []; for (var k in Q) b.push(k); return a.join() === b.join() && a.length === 6 })()`,
		`Object.getOwnPropertyNames(Object.create(P)).length === 0`,
	} {
		if got := lazyEval(t, rt, src); got != "true" {
			t.Errorf("%s = %s", src, got)
		}
	}
	if *n != 0 {
		t.Errorf("%d lazy properties resolved by key-only operations", *n)
	}
	if got, want := lazyEval(t, rt, `describe(P)`), lazyEval(t, rt, `describe(Q)`); got != want {
		t.Errorf("lazy object differs from eager one:\n got %s\nwant %s", got, want)
	}
	if *n != 4 {
		t.Errorf("resolved %d properties, want 4 (each once)", *n)
	}
	for _, src := range []string{
		// identity is stable
		`P.alpha === P.alpha && Object.getOwnPropertyDescriptor(P, "beta").get === Object.getOwnPropertyDescriptor(P, "beta").get`,
		`P.alpha() === "m:alpha" && P.beta === "g:beta" && P.gamma === "g:gamma"`,
		`(P.gamma = 5, P._gamma === 5)`,
	} {
		if got := lazyEval(t, rt, src); got != "true" {
			t.Errorf("%s = %s", src, got)
		}
	}
	if *n != 4 {
		t.Errorf("resolved %d times, want 4", *n)
	}
}

func TestLazyPropertiesFirstUse(t *testing.T) {
	// each case runs on a fresh pair: the first use of a lazy property is
	// the case under test
	cases := []string{
		// calls and reads through the prototype chain, repeated so that the
		// inline caches (monomorphic, deep, polymorphic) are exercised
		`(function(){ var a = Object.create(P), r = ""; for (var i = 0; i < 5; i++) r += a.alpha() + a.beta + a.gamma + a.delta.name; return r })()`,
		`(function(){ var a = Object.create(Object.create(Object.create(P))), r = ""; for (var i = 0; i < 5; i++) r += a.alpha() + a.beta + a.gamma; return r })()`,
		`(function(){ var os = [Object.create(P), Object.create(P), Object.create(P)]; os[0].x = 1; os[1].y = 1; os[2].z = 1; var r = ""; for (var i = 0; i < 9; i++) { var o = os[i % 3]; r += o.alpha() + o.beta; } return r })()`,
		`(function(){ var r = ""; for (var i = 0; i < 5; i++) r += P.alpha() + P.beta + P.delta(); return r })()`,
		// setters through the chain
		`(function(){ var a = Object.create(P); a.gamma = 7; a.beta = 8; return a._gamma + "," + a.beta + "," + Object.keys(a) })()`,
		// overwriting a lazy method, then reading it
		`(function(){ P.alpha = 3; var a = Object.create(P); a.delta = 4; return P.alpha + "," + a.delta + "," + typeof P.delta + describe(P) })()`,
		`(function(){ "use strict"; var a = Object.create(P); try { a.beta = 1; return "no throw" } catch (e) { return e.constructor.name } })()`,
		// delete, redefine
		`(function(){ return delete P.alpha && delete P.beta && !("alpha" in P) && P.beta === undefined ? describe(P) : "bad" })()`,
		`(function(){ Object.defineProperty(P, "alpha", {enumerable: false}); Object.defineProperty(P, "beta", {get: undefined}); return describe(P) })()`,
		`(function(){ Object.defineProperty(P, "alpha", {value: 1}); Object.defineProperty(P, "gamma", {value: 2}); return describe(P) })()`,
		`(function(){ Object.defineProperty(P, "delta", {get(){ return 9 }}); return P.delta + describe(P) })()`,
		// integrity levels
		`(function(){ Object.freeze(P); try { P.alpha = 1 } catch (e) {} return Object.isFrozen(P) + describe(P) })()`,
		`(function(){ Object.seal(P); P.alpha = 1; return Object.isSealed(P) + "," + Object.isFrozen(P) + describe(P) })()`,
		`(function(){ Object.preventExtensions(P); return Object.isFrozen(P) + "," + P.alpha() })()`,
		// value enumeration and copies
		`JSON.stringify(P)`,
		`JSON.stringify(Object.entries(P).map(e => e[0] + ":" + typeof e[1]))`,
		`JSON.stringify(Object.values(P).map(v => typeof v))`,
		`(function(){ var c = Object.assign({}, P); return describe(c) })()`,
		`(function(){ var c = {...P}; return describe(c) })()`,
		`(function(){ var {alpha, beta, ...rest} = P; return typeof alpha + beta + describe(rest) })()`,
		`(function(){ var d = Object.getOwnPropertyDescriptors(P); return Object.keys(d).map(k => k + ":" + Object.keys(d[k])).join("|") })()`,
		`(function(){ var c = Object.create(Object.prototype, Object.getOwnPropertyDescriptors(P)); return describe(c) })()`,
		// reflection
		`(function(){ return Reflect.get(P, "alpha").name + Reflect.get(P, "beta", {}) + Reflect.has(P, "delta") })()`,
		`(function(){ return P.__lookupGetter__("beta").name + typeof P.__lookupGetter__("alpha") + P.__lookupSetter__("gamma").name })()`,
		`(function(){ return P.propertyIsEnumerable("alpha") + "," + P.propertyIsEnumerable("beta") })()`,
		`(function(){ with (P) { return alpha() + beta + typeof delta } })()`,
		// a proxy and a class over the lazy object
		`(function(){ var p = new Proxy(P, {}); return p.alpha() + p.beta + describe(p) })()`,
		`(function(){ function F(){}; F.prototype = P; var o = new F; return o.alpha() + o.beta + (o instanceof F) })()`,
		`(function(){ Object.setPrototypeOf(P, {zeta: 1}); return P.alpha() + P.zeta })()`,
		// the method as a global-like lookup
		`(function(){ var f = P.delta; var g = P.delta; return (f === g) + f.call(null) })()`,
		`Function.prototype.toString.call(P.alpha) + Function.prototype.toString.call(Object.getOwnPropertyDescriptor(P, "gamma").set)`,
	}
	for _, src := range cases {
		rt, _ := lazyPair(t)
		lazyEval(t, rt, lazyDescribe)
		got := lazyEval(t, rt, src)
		rt2, _ := lazyPair(t)
		lazyEval(t, rt2, lazyDescribe)
		// the same script on the eager object of a fresh runtime
		want := lazyEval(t, rt2, `var P = Q;`+src)
		if got != want {
			t.Errorf("%s\n lazy: %s\neager: %s", src, got, want)
		}
		rt.MeasureMemory() // the walker must cope with placeholders
	}
}

// Lazy members of the global object are found by bare name.
func TestLazyGlobalMembers(t *testing.T) {
	rt := New()
	n := 0
	g := rt.Global()
	g.DefineLazyMethod("lazyFn", &lazyTestProp{rt: rt, name: "lazyFn", n: &n}, true, true, true)
	g.DefineLazyAccessor("lazyAttr", &lazyTestProp{rt: rt, name: "lazyAttr", accessor: true, setter: true, n: &n}, true, true)
	g.DefineLazyMethod("lazyGone", &lazyTestProp{rt: rt, name: "lazyGone", n: &n}, true, true, true)
	for _, c := range [][2]string{
		{`typeof lazyFn`, "function"},
		{`(function(){ var r = ""; for (var i = 0; i < 3; i++) r += lazyFn() + lazyAttr; return r })()`, "m:lazyFng:lazyAttrm:lazyFng:lazyAttrm:lazyFng:lazyAttr"},
		{`lazyAttr = 4; _lazyAttr`, "4"},
		{`lazyGone = 1; lazyGone + 1`, "2"},
		{`var lazyFn; typeof lazyFn`, "function"},
		{`function lazyFn() { return 1 }; lazyFn()`, "1"},
	} {
		if got := lazyEval(t, rt, c[0]); got != c[1] {
			t.Errorf("%s = %q, want %q", c[0], got, c[1])
		}
	}
	if n != 2 {
		t.Errorf("resolved %d properties, want 2", n)
	}
}

// A lazy definition that cannot be stored lazily is defined eagerly.
func TestLazyFallback(t *testing.T) {
	rt := New()
	n := 0
	o := rt.NewObject()
	o.DefineDataProperty("m", Number(1), true, true, true)
	o.DefineLazyMethod("m", &lazyTestProp{rt: rt, name: "m", n: &n}, true, true, true) // exists: redefined
	arr := rt.NewArray()
	arr.DefineLazyMethod("x", &lazyTestProp{rt: rt, name: "x", n: &n}, true, true, true)
	arr.DefineLazyAccessor("y", &lazyTestProp{rt: rt, name: "y", accessor: true, n: &n}, true, true)
	if n != 3 {
		t.Errorf("resolved %d, want 3", n)
	}
	rt.Global().DefineDataProperty("o", o.Value(), true, true, true)
	rt.Global().DefineDataProperty("arr", arr.Value(), true, true, true)
	if got := lazyEval(t, rt, `o.m() + arr.x() + arr.y + arr.length`); got != "m:mm:xg:y0" {
		t.Errorf("got %q", got)
	}
	var nilObj *Object
	nilObj.DefineLazyMethod("x", &lazyTestProp{rt: rt, name: "x", n: &n}, true, true, true) // no panic
	o.DefineLazyAccessor("z", nil, true, true)
}

// A function's prototype object is created on first need (lazyProto in
// function.go); every case runs on a fresh function so that the first
// use is the one under test.
func TestLazyFunctionPrototype(t *testing.T) {
	const pre = `
function desc(o) { var d = Object.getOwnPropertyDescriptor(o, "prototype"); return d ? [typeof d.value, d.writable, d.enumerable, d.configurable, "get" in d].join() : "none" }
function names(o) { return Object.getOwnPropertyNames(o).join() }
`
	cases := []struct{ src, want string }{
		{`function F(){}; F.hasOwnProperty("prototype") + "|" + names(F) + "|" + Object.keys(F).length + "|" + desc(F)`, "true|length,name,prototype|0|object,true,false,false,false"},
		{`function F(){}; var p = F.prototype; (p === F.prototype) + "," + (p.constructor === F) + "," + names(p) + "," + (Object.getPrototypeOf(p) === Object.prototype)`, "true,true,constructor,true"},
		{`function F(){}; var d = Object.getOwnPropertyDescriptor(F.prototype, "constructor"); [d.writable, d.enumerable, d.configurable].join()`, "true,false,true"},
		{`function F(){ this.a = 1 }; var o = new F; (o instanceof F) + "," + (Object.getPrototypeOf(o) === F.prototype) + "," + (o.constructor === F)`, "true,true,true"},
		{`function F(){}; var r = ""; for (var i = 0; i < 4; i++) { var o = new F; r += (Object.getPrototypeOf(o) === F.prototype) } r`, "truetruetruetrue"},
		{`function F(){}; ({}) instanceof F`, "false"},
		{`function F(){}; var X = {x: 1}; F.prototype = X; (F.prototype === X) + "," + (new F).x + "," + desc(F) + "," + names(F)`, "true,1,object,true,false,false,false,length,name,prototype"},
		{`function F(){}; F.prototype = 5; F.prototype + "," + (Object.getPrototypeOf(new F) === Object.prototype)`, "5,true"},
		{`function F(){}; F.a = 1; F.b = 2; var p = F.prototype; names(F) + "|" + F.a + F.b + "|" + (p.constructor === F) + "|" + desc(F)`, "length,name,prototype,a,b|12|true|object,true,false,false,false"},
		{`function F(){}; F.a = 1; F.prototype = null; F.b = 2; names(F) + "|" + F.a + F.b + "|" + F.prototype`, "length,name,prototype,a,b|12|null"},
		{`function F(){}; F.prototype.m = function() { return 7 }; (new F).m()`, "7"},
		{`function F(){}; Object.freeze(F); F.prototype = 1; Object.isFrozen(F) + "," + desc(F) + "," + (F.prototype.constructor === F)`, "true,object,false,false,false,false,true"},
		{`"use strict"; function F(){}; Object.freeze(F); var r; try { F.prototype = 1; r = "no throw" } catch (e) { r = e.constructor.name } r + "," + typeof F.prototype`, "TypeError,object"},
		{`function F(){}; Object.seal(F); F.prototype = 3; Object.isSealed(F) + "," + F.prototype + "," + desc(F)`, "true,3,number,true,false,false,false"},
		{`function F(){}; Object.preventExtensions(F); (F.prototype.constructor === F) + "," + desc(F)`, "true,object,true,false,false,false"},
		{`function F(){}; Object.defineProperty(F, "prototype", {writable: false}); F.prototype = 1; desc(F) + "," + (F.prototype.constructor === F)`, "object,false,false,false,false,true"},
		{`function F(){}; Object.defineProperty(F, "prototype", {value: 5}); F.prototype + "," + desc(F)`, "5,number,true,false,false,false"},
		{`function F(){}; var r; try { Object.defineProperty(F, "prototype", {get(){}}); r = "no throw" } catch (e) { r = e.constructor.name } r + "," + (delete F.prototype) + "," + desc(F)`, "TypeError,false,object,true,false,false,false"},
		{`function F(){}; var r = []; for (var k in F) r.push(k); r.length + "," + JSON.stringify(F) + "," + ("prototype" in F) + "," + Reflect.ownKeys(F).join()`, "0,undefined,true,length,name,prototype"},
		{`function F(){}; var d = Object.getOwnPropertyDescriptors(F); Object.keys(d).join() + "," + (d.prototype.value === F.prototype)`, "length,name,prototype,true"},
		{`function F(){}; class B extends F {}; (Object.getPrototypeOf(B.prototype) === F.prototype) + "," + (new B instanceof F)`, "true,true"},
		{`function F(){}; var o = Reflect.construct(Object, [], F); Object.getPrototypeOf(o) === F.prototype`, "true"},
		{`function F(){}; var o = Object.create(F.prototype); o instanceof F`, "true"},
		{`function F(){}; var G = F.bind(null); (new G instanceof F) + "," + G.hasOwnProperty("prototype")`, "true,false"},
		{`function F(){}; var c = Object.assign({}, F); var s = {...F}; names(c) + names(s) + typeof F.prototype`, "object"},
		{`function F(){}; Reflect.set(F, "prototype", 4) + "," + F.prototype + "," + Reflect.get(F, "prototype")`, "true,4,4"},
		{`function F(){}; var o = {}; Reflect.set(F, "prototype", 4, o) + "," + o.prototype + "," + typeof F.prototype`, "true,4,object"},
		{`var fs = []; for (var i = 0; i < 3; i++) fs.push(function(){}); fs[0].prototype !== fs[1].prototype && fs[2].prototype.constructor === fs[2]`, "true"},
		{`function* g(){}; var GP = Object.getPrototypeOf(function*(){}).prototype; (Object.getPrototypeOf(g.prototype) === GP) + "," + names(g.prototype) + "," + (Object.getPrototypeOf(g()) === g.prototype) + "," + desc(g)`, "true,,true,object,true,false,false,false"},
		{`function* g(){ yield 1 }; g.prototype = null; var it = g(); it.next().value + "," + (Object.getPrototypeOf(it) === Object.getPrototypeOf(function*(){}).prototype)`, "1,true"},
		{`async function* g(){}; var AGP = Object.getPrototypeOf(async function*(){}).prototype; (Object.getPrototypeOf(g.prototype) === AGP) + "," + (Object.getPrototypeOf(g()) === g.prototype)`, "true,true"},
		{`var a = () => 1; async function f(){}; var o = {m(){}}; class C {}; [a, f, o.m].map(x => x.hasOwnProperty("prototype")).join() + "," + desc(C) + "," + (C.prototype.constructor === C)`, "false,false,false,object,false,false,false,false,true"},
		{`function F(){}; F.prototype.x = 1; F.prototype.y = 2; var o = new F; o.x + o.y + "," + Object.keys(F.prototype).join()`, "3,x,y"},
		{`function F(){}; var k = "proto" + "type"; var p = F[k]; (p === F.prototype) + "," + (F[k].constructor === F)`, "true,true"},
		{`function F(){}; var k = "proto" + "type"; F[k] = 9; F.prototype + "," + desc(F)`, "9,number,true,false,false,false"},
		{`function mk() { return function(){} }; var r = ""; for (var i = 0; i < 6; i++) { var f = mk(); if (i & 1) f.tag = i; r += (f.prototype.constructor === f) ? "y" : "n"; } r`, "yyyyyy"},
		{`function rd(f) { return f.prototype } function mk() { return function(){} }; var ok = true; for (var i = 0; i < 8; i++) { var f = mk(); var p = rd(f); ok = ok && p === rd(f) && p.constructor === f; } ok`, "true"},
		{`function wr(f, v) { f.prototype = v } function mk() { return function(){} }; var ok = true; for (var i = 0; i < 8; i++) { var f = mk(); wr(f, i); ok = ok && f.prototype === i; } ok`, "true"},
	}
	for _, c := range cases {
		rt := New()
		if _, err := rt.RunScript("pre", pre); err != nil {
			t.Fatal(err)
		}
		v, err := rt.RunScript("t", c.src)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		s, err := rt.ToString(v)
		if err != nil || s != c.want {
			t.Errorf("%s:\n got %q (%v)\nwant %q", c.src, s, err, c.want)
		}
	}
}

// The prototype stays uncreated until needed, and functions end up on
// shared shapes (never dictionaries) once it is.
func TestLazyFunctionPrototypeShapes(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("t", `
function mk() { return function(a, b) {} }
var fs = []; for (var i = 0; i < 8; i++) fs.push(mk());
fs[1].call(); fs[1].length; fs[1].name; fs[1].hasOwnProperty("prototype"); Object.getOwnPropertyNames(fs[1]);
new fs[2]; fs[3].prototype; fs[4].prototype = {};
fs[5].x = 1; fs[5].y = 2; fs[6].x = 1; fs[6].y = 2; fs[5].prototype; new fs[6];
fs[7].x = 1; fs[7].y = 2;
fs`)
	if err != nil {
		t.Fatal(err)
	}
	arr := v.Object()
	f := func(i int) *Object {
		e, _ := arr.Index(rt, i)
		return e.Object()
	}
	sh := rt.closureShapes()
	lazy := func(o *Object) bool { _, ok := o.slots[2].ref.(*lazyProto); return ok }
	for _, i := range []int{0, 1, 7} {
		if !lazy(f(i)) {
			t.Errorf("function %d: prototype created without need", i)
		}
	}
	if f(0).shape != sh.protoLazy || f(1).shape != sh.protoLazy {
		t.Error("untouched functions left the lazy shape")
	}
	for _, i := range []int{2, 3, 4} {
		if o := f(i); lazy(o) || o.shape != sh.withProto {
			t.Errorf("function %d: lazy %v, shape shared %v", i, lazy(o), o.shape == sh.withProto)
		}
	}
	if a, b := f(5), f(6); lazy(a) || lazy(b) || a.shape != b.shape || a.shape.dict || len(a.shape.props) != 5 || a.shape.props[2].flags != pWritable {
		t.Errorf("functions with more properties: lazy %v %v, same shape %v, dict %v", lazy(a), lazy(b), a.shape == b.shape, a.shape.dict)
	}
	if o := f(7); o.shape.dict || o.shape == f(5).shape {
		t.Error("function 7 should still be on the lazy chain")
	}
	// the walker accepts the placeholder
	if n := rt.MeasureMemory(); n <= 0 {
		t.Errorf("MeasureMemory = %d", n)
	}
}

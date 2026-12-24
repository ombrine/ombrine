package webapi_test

import "testing"

// TestCrossRealmObjectModel: an object of a same-origin frame's realm
// keeps its property descriptors, keys, integrity level, prototype and
// receivers when seen from another realm, as in browsers, where it is the
// same object (expected values: Chromium 156).
func TestCrossRealmObjectModel(t *testing.T) {
	p, c := newFramePair(t)
	p.Run(`var C = frames[0], E = function (s) { return C.eval(s) }`)
	// integrity levels
	p.Expect(`var o = E('window.fo={a:1}'); Object.freeze(o); [Object.isFrozen(o), E('Object.isFrozen(fo)'), Object.isExtensible(o), Object.getOwnPropertyDescriptor(o, 'a').writable].join()`,
		"true,true,false,false")
	// a failed write throws in the writing realm
	p.Expect(`(function () { 'use strict'; try { o.a = 2; return 'no throw' } catch (e) { return [e instanceof TypeError, e instanceof C.TypeError].join() } })()`, "true,false")
	c.Expect(`(function () { 'use strict'; try { fo.a = 2; return 'no throw' } catch (e) { return e.constructor === TypeError } })()`, "true")
	p.Expect(`[Reflect.set(o, 'a', 2), o.a].join()`, "false,1")
	// accessors stay accessors, with functions of their own realm
	p.Expect(`var d3 = Object.getOwnPropertyDescriptor(E('window.go={get me(){ return this }, m(){ return this }}'), 'me'); [Object.keys(d3).join(), d3.get instanceof C.Function, d3.get instanceof Function, Object.getPrototypeOf(d3) === Object.prototype].join('|')`,
		"get,set,enumerable,configurable|true|false|true")
	p.Expect(`var d4 = C.Reflect.getOwnPropertyDescriptor({ get y() { return 1 } }, 'y'); [Object.keys(d4).join(), d4.get instanceof Function, Object.getPrototypeOf(d4) === C.Object.prototype].join('|')`,
		"get,set,enumerable,configurable|true|true")
	// getters run with the receiver they were read on
	p.Expect(`var g = C.go; [g.me === g, g.m() === g, Reflect.get(g, 'me', window) === window, C.Reflect.get(g, 'me', document) === document].join()`,
		"true,true,true,true")
	// symbol keys and non-enumerable keys
	p.Expect(`var s = Symbol('k'), so = E('window.so = {}'); so[s] = 1; C.sk = s; [Object.getOwnPropertySymbols(so).length, Object.getOwnPropertySymbols(so)[0] === s, E('so[sk]'), E('Object.getOwnPropertySymbols(so)[0] === sk')].join()`,
		"1,true,1,true")
	p.Expect(`var K = E('(class K { constructor(v){ this.v=v } static s(){ return 1 } m(){ return this.v } get g(){ return 2 } })'); [Object.getOwnPropertyNames(K).join(), Object.getOwnPropertyNames(E('(x)=>x')).join(), new K(3).g, K.s()].join('|')`,
		"length,name,prototype,s|length,name|2|1")
	p.Expect(`[Object.getOwnPropertyNames(C.Proxy).join(), 'prototype' in C.Proxy, Object.getOwnPropertyNames(E('window.cf = function foo(a,b){ return a+b }')).join(), C.cf.length, C.cf.name].join('|')`,
		"length,name,revocable|false|length,name,prototype|2|foo")
	// inherited accessors are not own data properties
	p.Expect(`[Object.prototype.hasOwnProperty.call(C.Math.max, 'caller'), 'caller' in C.Math.max, Object.prototype.hasOwnProperty.call(C.document, 'body'), 'body' in C.document].join()`,
		"false,true,false,true")
	// the prototype is the original's, and can be changed from either realm
	p.Expect(`var f = C.Math.abs, pr = Object.getPrototypeOf(f); Object.setPrototypeOf(f, Function.prototype); var r = [pr === C.Function.prototype, Object.getPrototypeOf(f) === Function.prototype, f instanceof Function, f.call === Function.prototype.call, E('Object.getPrototypeOf(Math.abs) === parent.Function.prototype')]; Object.setPrototypeOf(f, pr); r.push(Object.getPrototypeOf(f) === C.Function.prototype, f instanceof Function); r.join()`,
		"true,true,true,true,true,true,false")
	c.Run(`var po = {x: 1}, pp = {y: 2}`)
	p.Expect(`var before = C.po.y; C.eval('Object.setPrototypeOf(po, pp)'); [before, C.po.y, Object.getPrototypeOf(C.po) === C.pp].join()`, ",2,true")
	// defining through the membrane, both ways
	p.Expect(`Object.defineProperty(C.po, 'acc', { get: function () { return 42 }, enumerable: true, configurable: true }); [E('po.acc'), E('typeof Object.getOwnPropertyDescriptor(po, "acc").get'), E('Object.getOwnPropertyDescriptor(po, "acc").get instanceof parent.Function'), E('Object.keys(po).join()')].join()`,
		"42,function,true,x,acc")
	p.Expect(`var mine = {}; C.Object.defineProperty(mine, 'k', { value: 5 }); C.Reflect.defineProperty(mine, 'g', { get: function () { return 6 } }); [mine.k, mine.g, Object.keys(mine).length, Object.getOwnPropertyDescriptor(mine, 'k').writable].join()`,
		"5,6,0,false")
	// for-in and delete
	p.Expect(`var ks = []; for (var k in C.po) ks.push(k); delete C.po.x; [ks.join(), E('"x" in po')].join('|')`, "x,acc,y|false")
}

// TestCrossRealmProxyOfForeignFunction: a Proxy made in one window around
// another window's function can be passed back to that window: importing
// it must not run the Proxy's lookups through the membrane again (it used
// to recurse until the call stack limit).
func TestCrossRealmProxyOfForeignFunction(t *testing.T) {
	p, c := newFramePair(t)
	c.Run(`var got, pb = new Proxy(function fb() {}, {})`)
	p.Expect(`var W = frames[0]; var P = new Proxy(W.document.addEventListener, {}); W.got = P; [W.got === P, typeof W.got, P.name, P.length].join()`,
		"true,function,addEventListener,2")
	p.Expect(`var Q = new Proxy(W.EventTarget.prototype.dispatchEvent, { get: function (t, k, r) { return Reflect.get(t, k, r) } }); W.eval('(function (f) { return [typeof f, f.name] })')(Q).join()`,
		"function,dispatchEvent")
	// the original is itself a Proxy: its "name" needs a trap. Passing a
	// value to another window runs no script (no trap call), as in
	// browsers, where both windows share one heap.
	p.Expect(`var n = 0; var Pa = new Proxy(W.pb, { get: function (t, k, r) { n++; return Reflect.get(t, k, r) } }); W.got = Pa; var n0 = n; [n0, W.got === Pa, W.eval('typeof got + "," + got.name')].join()`, "0,true,function,fb")
}

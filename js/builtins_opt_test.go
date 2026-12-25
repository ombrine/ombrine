package js

import (
	"strings"
	"testing"
	"time"
)

// TestDateCivilCache verifies UTC and local Date broken-down field caching,
// edge timestamps (epoch, leap years, BCE, extreme ±8.64e15, NaN), setter
// invalidation, Runtime.SetTimeZone invalidation, and zero-alloc hot loops.
func TestDateCivilCache(t *testing.T) {
	rt := New()
	rt.SetTimeZone(time.UTC)

	src := `
function dumpUTC(d) {
	return [
		d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate(), d.getUTCDay(),
		d.getUTCHours(), d.getUTCMinutes(), d.getUTCSeconds(), d.getUTCMilliseconds()
	].join(",");
}
function dumpLocal(d) {
	return [
		d.getFullYear(), d.getMonth(), d.getDate(), d.getDay(),
		d.getHours(), d.getMinutes(), d.getSeconds(), d.getMilliseconds(),
		d.getTimezoneOffset(), Object.is(d.getTimezoneOffset(), 0)
	].join(",");
}
var r = [];
// Epoch and -1 ms
var d0 = new Date(0);
r.push(dumpUTC(d0), dumpLocal(d0));
var dm1 = new Date(-1);
r.push(dumpUTC(dm1), dumpLocal(dm1));

// Leap years: 1900 (non-leap), 2000 (leap), 2024 (leap), 2100 (non-leap)
r.push(dumpUTC(new Date(Date.UTC(1900, 1, 29)))); // rolls to Mar 1
r.push(dumpUTC(new Date(Date.UTC(2000, 1, 29, 23, 59, 59, 999))));
r.push(dumpUTC(new Date(Date.UTC(2024, 1, 29, 12, 34, 56, 789))));
r.push(dumpUTC(new Date(Date.UTC(2100, 1, 29)))); // rolls to Mar 1

// Year 0 and BCE (-62167219200000 is 0000-01-01T00:00:00.000Z)
r.push(dumpUTC(new Date(-62167219200000)));
r.push(dumpUTC(new Date(-62167219200001)));

// Extreme valid JS Date values: ±8.64e15
r.push(dumpUTC(new Date(8.64e15)));
r.push(dumpUTC(new Date(-8.64e15)));

// NaN / Invalid Date
var dn = new Date(NaN);
r.push(dumpUTC(dn), dumpLocal(dn), String(dn.getTime()), String(dn.getYear()));

// Cache invalidation via setTime / setFullYear / setUTCFullYear
var dm = new Date(Date.UTC(2020, 0, 1, 0, 0, 0, 0));
r.push(dumpLocal(dm));
dm.setTime(Date.UTC(2024, 6, 4, 15, 30, 45, 500));
r.push(dumpLocal(dm), dumpUTC(dm));
dm.setFullYear(1999, 11, 31);
r.push(dumpLocal(dm), dm.getYear());
dm.setUTCFullYear(2030, 5, 15);
r.push(dumpUTC(dm), dumpLocal(dm));
r.join("|");
`
	v, err := rt.RunScript("date_cache.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := strings.Join([]string{
		"1970,0,1,4,0,0,0,0",
		"1970,0,1,4,0,0,0,0,0,true",
		"1969,11,31,3,23,59,59,999",
		"1969,11,31,3,23,59,59,999,0,true",
		"1900,2,1,4,0,0,0,0",
		"2000,1,29,2,23,59,59,999",
		"2024,1,29,4,12,34,56,789",
		"2100,2,1,1,0,0,0,0",
		"0,0,1,6,0,0,0,0",
		"-1,11,31,5,23,59,59,999",
		"275760,8,13,6,0,0,0,0",
		"-271821,3,20,2,0,0,0,0",
		"NaN,NaN,NaN,NaN,NaN,NaN,NaN,NaN",
		"NaN,NaN,NaN,NaN,NaN,NaN,NaN,NaN,NaN,false",
		"NaN",
		"NaN",
		"2020,0,1,3,0,0,0,0,0,true",
		"2024,6,4,4,15,30,45,500,0,true",
		"2024,6,4,4,15,30,45,500",
		"1999,11,31,5,15,30,45,500,0,true",
		"99",
		"2030,5,15,6,15,30,45,500",
		"2030,5,15,6,15,30,45,500,0,true",
	}, "|")
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}

	// Verify Runtime.SetTimeZone invalidates cached local fields on an existing Date.
	rtTZ := New()
	rtTZ.SetTimeZone(time.UTC)
	if _, err := rtTZ.RunScript("tz_init.js", `
var shared = new Date(Date.UTC(2022, 0, 15, 12, 0, 0, 0));
function readLocal() {
	return shared.getFullYear() + "-" + shared.getMonth() + "-" + shared.getDate() + " " +
		shared.getHours() + ":" + shared.getMinutes() + " off=" + shared.getTimezoneOffset();
}
`); err != nil {
		t.Fatal(err)
	}
	readFn, _ := rtTZ.Global().Get(rtTZ, "readLocal")
	checkTZ := func(want string) {
		t.Helper()
		res, err := rtTZ.Call(readFn, Undefined)
		if err != nil {
			t.Fatal(err)
		}
		if got := rtTZ.ToGoString(res); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	checkTZ("2022-0-15 12:0 off=0")
	rtTZ.SetTimeZone(time.FixedZone("UTC+2", 2*3600))
	checkTZ("2022-0-15 14:0 off=-120")
	rtTZ.SetTimeZone(time.FixedZone("UTC-5:30", -5*3600-1800))
	checkTZ("2022-0-15 6:30 off=330")

	// DST transition boundary check (America/New_York if tzdata is present).
	if ny, err := time.LoadLocation("America/New_York"); err == nil {
		rtTZ.SetTimeZone(ny)
		checkTZ("2022-0-15 7:0 off=300") // winter EST
		v, err := rtTZ.RunScript("dst_step.js", `
var d = new Date(Date.UTC(2022, 2, 13, 6, 59, 59, 999)); // 1ms before spring-forward
var a = d.getHours() + ":" + d.getMinutes() + ":" + d.getTimezoneOffset();
d.setTime(Date.UTC(2022, 2, 13, 7, 0, 0, 0)); // exact DST transition
var b = d.getHours() + ":" + d.getMinutes() + ":" + d.getTimezoneOffset();
d.setTime(Date.UTC(2022, 10, 6, 5, 59, 59, 999)); // 1ms before fall-back
var c = d.getHours() + ":" + d.getMinutes() + ":" + d.getTimezoneOffset();
d.setTime(Date.UTC(2022, 10, 6, 6, 0, 0, 0)); // exact fall-back
var e = d.getHours() + ":" + d.getMinutes() + ":" + d.getTimezoneOffset();
[a, b, c, e].join("|");
`)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := rtTZ.ToGoString(v), "1:59:300|3:0:240|1:59:240|1:0:300"; got != want {
			t.Fatalf("DST transitions: got %q, want %q", got, want)
		}
	}

	// Zero-alloc check for repeated Date getters + setTime on a fixed Date object.
	rtAlloc := New()
	rtAlloc.SetTimeZone(time.FixedZone("CET", 3600))
	if _, err := rtAlloc.RunScript("date_alloc.js", `
var d = new Date(1167613871000);
function benchDate() {
	var sum = 0;
	for (var i = 0; i < 100; i++) {
		d.setTime(d.getTime() + 84266956);
		sum += d.getFullYear() + d.getMonth() + d.getDate() + d.getDay() +
			d.getHours() + d.getMinutes() + d.getSeconds() + d.getMilliseconds() +
			d.getTimezoneOffset() + d.getUTCFullYear() + d.getUTCHours();
	}
	return sum;
}
benchDate();
`); err != nil {
		t.Fatal(err)
	}
	if !reviewRace {
		bf, _ := rtAlloc.Global().Get(rtAlloc, "benchDate")
		allocs := testing.AllocsPerRun(5, func() {
			if _, err := rtAlloc.Call(bf, Undefined); err != nil {
				t.Fatal(err)
			}
		})
		if allocs > 2 {
			t.Fatalf("Date getter/setTime loop allocated %.1f objects per 100-iter run (want <= 2)", allocs)
		}
	}
}

// TestExpandedFastBuiltins verifies every newly added leaf fast native in
// vm_fastcall.go (direct, .call, and call.bind), edge cases, and zero-alloc
// execution on the fast path.
func TestExpandedFastBuiltins(t *testing.T) {
	rt := New()
	rt.SetTimeZone(time.UTC)
	src := `
var r = [];
var call = Function.prototype.call;

// Map.prototype.set / delete
var _mset = call.bind(Map.prototype.set);
var _mdel = call.bind(Map.prototype.delete);
var m = new Map();
r.push(m.set("a", 1) === m, m.set(-0, 2) === m, m.get(+0), m.set(NaN, 3) === m, m.get(NaN));
r.push(_mset(m, "b", 4) === m, Map.prototype.set.call(m, "c") === m, m.get("c") === undefined);
r.push(m.delete("a"), m.delete("a"), _mdel(m, "b"), Map.prototype.delete.call(m, -0), m.size);
try { _mset({}, "k", 1); } catch (e) { r.push(e.constructor.name); }
try { _mdel({}, "k"); } catch (e) { r.push(e.constructor.name); }
// Cross 4096-entry memory charge threshold
var bigM = new Map();
for (var i = 0; i < 4100; i++) bigM.set(i, i);
r.push(bigM.size, bigM.get(4099));

// Set.prototype.has / add / delete
var _shas = call.bind(Set.prototype.has);
var _sadd = call.bind(Set.prototype.add);
var _sdel = call.bind(Set.prototype.delete);
var st = new Set();
r.push(st.add(10) === st, st.add(-0) === st, st.has(+0), _shas(st, 10), st.add(NaN) === st, st.has(NaN));
r.push(_sadd(st, 20) === st, Set.prototype.add.call(st) === st, st.has(undefined));
r.push(st.delete(10), st.delete(10), _sdel(st, 20), Set.prototype.delete.call(st, +0), st.size);
try { _sadd({}, 1); } catch (e) { r.push(e.constructor.name); }
try { _shas({}, 1); } catch (e) { r.push(e.constructor.name); }
try { _sdel({}, 1); } catch (e) { r.push(e.constructor.name); }

// Math.min / Math.max
var _min = call.bind(Math.min);
var _max = call.bind(Math.max);
r.push(
	Math.min(3, 5), Math.min(5, 3), Math.min(-Infinity, 1),
	Object.is(Math.min(-0, +0), -0), Object.is(Math.min(+0, -0), -0),
	Object.is(Math.min(+0, +0), +0), Object.is(Math.min(-0, -0), -0),
	Number.isNaN(Math.min(NaN, 1)), Number.isNaN(Math.min(1, NaN)),
	Math.min(), Math.min(7), Math.min(3, 1, 2), _min(null, 9, 4)
);
r.push(
	Math.max(3, 5), Math.max(5, 3), Math.max(Infinity, 1),
	Object.is(Math.max(-0, +0), +0), Object.is(Math.max(+0, -0), +0),
	Object.is(Math.max(-0, -0), -0),
	Number.isNaN(Math.max(NaN, 1)), Number.isNaN(Math.max(1, NaN)),
	Math.max(), Math.max(7), Math.max(3, 9, 2), _max(null, 9, 4)
);
// Side effects on non-numeric 2nd arg with NaN 1st arg must still run
var side = 0;
Math.min(NaN, { valueOf() { side++; return 1; } });
Math.max(NaN, { valueOf() { side++; return 1; } });
r.push(side);

// Math.sqrt / ceil / round / sin / cos
r.push(
	Math.sqrt(9), Object.is(Math.sqrt(-0), -0), Number.isNaN(Math.sqrt(-1)), Math.sqrt(Infinity),
	Math.ceil(1.2), Object.is(Math.ceil(-0.5), -0), Object.is(Math.ceil(-0), -0), Number.isNaN(Math.ceil(NaN)),
	Math.round(0.49999999999999994), Math.round(0.5),
	Object.is(Math.round(-0.5), -0), Object.is(Math.round(-0), -0),
	Math.round(-0.5000000000000001), Math.round(-1.5), Math.round(1.5),
	Math.round(4503599627370496), Number.isNaN(Math.round(NaN)),
	Math.sin(0), Math.sin(Math.PI / 2), Number.isNaN(Math.sin(Infinity)),
	Math.cos(0), Math.cos(Math.PI), Number.isNaN(Math.cos(NaN)),
	Math.sqrt.call(null, 16), Math.round.call(null, "2.5")
);

// String.prototype.charAt / indexOf / slice & String.fromCharCode
var _charAt = call.bind(String.prototype.charAt);
var _indexOf = call.bind(String.prototype.indexOf);
var _slice = call.bind(String.prototype.slice);
var s = "hello world";
r.push(
	s.charAt(), s.charAt(1), s.charAt(-0.5), s.charAt(1.9), s.charAt(-1), s.charAt(99), s.charAt(NaN),
	_charAt(s, 6), String.prototype.charAt.call(s, 4), "a\u00e9b".charAt(1)
);
try { _charAt(null, 0); } catch (e) { r.push(e.constructor.name); }

r.push(
	s.indexOf("world"), s.indexOf("o"), s.indexOf("o", 5), s.indexOf("o", 8),
	s.indexOf("o", -5), s.indexOf("o", NaN), s.indexOf("o", Infinity),
	s.indexOf(""), s.indexOf("", 5), s.indexOf("", 99), "".indexOf(""),
	_indexOf(s, "llo", 1), String.prototype.indexOf.call(s, "lo", 2.9),
	"h\u00e9llo".indexOf("lo"), ("hel" + "lo").indexOf("lo")
);

r.push(
	s.slice(), s.slice(6), s.slice(0, 5), s.slice(-5), s.slice(-5, -1),
	s.slice(5, 2), s.slice(NaN, 2), s.slice(-Infinity, 1), s.slice(6, Infinity),
	s.slice(1, undefined), _slice(s, 1, 4), String.prototype.slice.call(s, 0, 1),
	"h\u00e9llo".slice(1, 3)
);

r.push(
	String.fromCharCode(65), String.fromCharCode(65 + 65536), String.fromCharCode(NaN).charCodeAt(0),
	String.fromCharCode(-1).charCodeAt(0), String.fromCharCode(0x00e9),
	String.fromCharCode(65, 66), String.fromCharCode(), String.fromCharCode.call(null, 97)
);

// Date.prototype.getTime / valueOf / setTime
var _getTime = call.bind(Date.prototype.getTime);
var d = new Date(123456);
r.push(d.getTime(), d.valueOf(), _getTime(d), Date.prototype.getTime.call(d));
r.push(d.setTime(-0), Object.is(d.getTime(), 0), d.setTime(8.64e15 + 1), Number.isNaN(d.getTime()));
try { _getTime({}); } catch (e) { r.push(e.constructor.name); }
try { Date.prototype.getTime.call(Date.prototype); } catch (e) { r.push(e.constructor.name); }

r.join("|");
`
	v, err := rt.RunScript("fast_builtins.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := strings.Join([]string{
		// Map
		"true", "true", "2", "true", "3",
		"true", "true", "true",
		"true", "false", "true", "true", "2",
		"TypeError", "TypeError",
		"4100", "4099",
		// Set
		"true", "true", "true", "true", "true", "true",
		"true", "true", "true",
		"true", "false", "true", "true", "2",
		"TypeError", "TypeError", "TypeError",
		// Math.min
		"3", "3", "-Infinity",
		"true", "true",
		"true", "true",
		"true", "true",
		"Infinity", "7", "1", "4",
		// Math.max
		"5", "5", "Infinity",
		"true", "true",
		"true",
		"true", "true",
		"-Infinity", "7", "9", "9",
		"2",
		// Math.sqrt/ceil/round/sin/cos
		"3", "true", "true", "Infinity",
		"2", "true", "true", "true",
		"0", "1",
		"true", "true",
		"-1", "-1", "2",
		"4503599627370496", "true",
		"0", "1", "true",
		"1", "-1", "true",
		"4", "3",
		// charAt
		"h", "e", "h", "e", "", "", "h",
		"w", "o", "\u00e9",
		"TypeError",
		// indexOf
		"6", "4", "7", "-1",
		"4", "4", "-1",
		"0", "5", "11", "0",
		"2", "3",
		"3", "3",
		// slice
		"hello world", "world", "hello", "world", "worl",
		"", "he", "h", "world",
		"ello world", "ell", "h",
		"\u00e9l",
		// fromCharCode
		"A", "A", "0",
		"65535", "\u00e9",
		"AB", "", "a",
		// Date
		"123456", "123456", "123456", "123456",
		"0", "true", "NaN", "true",
		"TypeError", "TypeError",
	}, "|")
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}

	// Zero-alloc check for hot loop over expanded leaf fast builtins.
	rt2 := New()
	if _, err := rt2.RunScript("fast_alloc.js", `
var call = Function.prototype.call;
var _mset = call.bind(Map.prototype.set);
var _sadd = call.bind(Set.prototype.add);
var _shas = call.bind(Set.prototype.has);
var _idx = call.bind(String.prototype.indexOf);
var m = new Map([[0, 0], [1, 1], [2, 2], [3, 3]]);
var st = new Set([0, 1, 2, 3]);
var str = "abcdefghij";
var dt = new Date(1000000);
function benchBuiltins() {
	var sum = 0;
	for (var i = 0; i < 100; i++) {
		var k = i & 3;
		_mset(m, k, i);
		_sadd(st, k);
		if (_shas(st, k)) sum += 1;
		sum += Math.min(i, 50) + Math.max(i, 50);
		sum += Math.floor(Math.sqrt(i + 1)) + Math.ceil(i * 0.5) + Math.round(i + 0.4);
		sum += Math.sin(0) + Math.cos(0);
		sum += _idx(str, "ef", 1);
		if (str.charAt(k) === str.slice(k, k + 1)) sum += 1;
		if (String.fromCharCode(97 + k) === str.charAt(k)) sum += 1;
		sum += dt.getTime();
	}
	return sum;
}
benchBuiltins();
`); err != nil {
		t.Fatal(err)
	}
	if !reviewRace {
		fn, _ := rt2.Global().Get(rt2, "benchBuiltins")
		allocs := testing.AllocsPerRun(5, func() {
			if _, err := rt2.Call(fn, Undefined); err != nil {
				t.Fatal(err)
			}
		})
		if allocs > 2 {
			t.Fatalf("expanded fast builtins loop allocated %.1f objects per 100-iter run (want <= 2)", allocs)
		}
	}
}

// TestInlineGetterCalls verifies inline plain-JS getter frame execution for
// own, inherited, polymorphic, fused, throwing, recursive, lazy, mutating,
// sloppy/strict, and zero-alloc getter reads.
func TestInlineGetterCalls(t *testing.T) {
	rt := New()
	src := `
var r = [];

// 1. Own getter & inherited getters (depth 1, 2, 3 + ES6 class)
var own = { _x: 10, get x() { return this._x + 1; } };
r.push(own.x, own.x);

class Base {
	constructor(v) { this._v = v; }
	get v() { return this._v * 2; }
	get selfV() { return this.v + 1; } // opFThisGetProp hitting getter
}
class Mid extends Base {}
class Leaf extends Mid {
	get obj() { return { wrapped: this._v }; }
}
var lf = new Leaf(21);
r.push(lf.v, lf.v, lf.selfV, lf.obj.wrapped);

// 2. Polymorphic getter site (own getter, proto getter, data property)
function readX(o) { return o.x; } // opFArgGetProp
var p1 = { _x: 1, get x() { return this._x + 10; } };
var p2 = Object.create({ get x() { return this._y + 20; } });
p2._y = 2;
var p3 = { x: 33 };
var p4 = { a: 1, get x() { return 44; } };
r.push(readX(p1), readX(p2), readX(p3), readX(p4), readX(p1), readX(p2), readX(p3));

// Also non-fused opGetProp (e.g. from call expression)
function id(x) { return x; }
r.push(id(own).x, id(lf).v);

// 3. Recursive getter stack overflow -> RangeError
var recDepth = 0;
var recObj = { get loop() { recDepth++; return this.loop; } };
try { recObj.loop; } catch (e) { r.push(e.constructor.name, recDepth > 100); }

// 4. Getter mutating receiver (adding properties / redefining itself as data)
var mut = {
	_n: 0,
	get val() {
		this._n++;
		if (this._n === 2) {
			Object.defineProperty(this, "val", { value: 999, writable: true, configurable: true });
		}
		return this._n;
	}
};
function readMut(o) { return o.val; }
r.push(readMut(mut), readMut(mut), readMut(mut));

// 5. Lazy getter (never called before first property access), sloppy/strict this,
//    arrow getter, formal-param getter, setter-only accessor
var lazyObj = {};
Object.defineProperty(lazyObj, "lazy", {
	get: function lazyFn(unusedParam) {
		return (this === lazyObj) + ":" + (unusedParam === undefined);
	}
});
r.push(lazyObj.lazy, lazyObj.lazy);

var strictObj = {};
Object.defineProperty(strictObj, "st", {
	get: function () { "use strict"; return this === strictObj; }
});
r.push(strictObj.st);

var arrowObj = {};
Object.defineProperty(arrowObj, "ar", { get: () => 77 });
r.push(arrowObj.ar);

var setOnly = { set z(v) {} };
r.push(setOnly.z === undefined);

// 6. opGetMethod on a getter returning a function preserves receiver
var methObj = {
	tag: "ok",
	get fn() { return function () { return this.tag; }; }
};
r.push(methObj.fn());

// 7. Getter throwing inside try/catch + Error.stack line check
function boomGetter() {
	throw new Error("getter-boom");
}
var boomObj = {};
Object.defineProperty(boomObj, "bad", { get: boomGetter });
function callBad(o) {
	try {
		return o.bad;
	} catch (e) {
		return e.message + "|" + (e.stack.indexOf("boomGetter") >= 0) + "|" + (e.stack.indexOf("callBad") >= 0);
	}
}
r.push(callBad(boomObj), callBad(boomObj));

r.join("|");
`
	v, err := rt.RunScript("inline_getter.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := strings.Join([]string{
		"11", "11",
		"42", "42", "43", "21",
		"11", "22", "33", "44", "11", "22", "33",
		"11", "42",
		"RangeError", "true",
		"1", "2", "999",
		"true:true", "true:true",
		"true",
		"77",
		"true",
		"ok",
		"getter-boom|true|true",
		"getter-boom|true|true",
	}, "|")
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}

	// Verify exact source line number in Error.stack for inline getter throw
	// across opGetProp, opFThisGetProp, opFArgGetProp, and opFLocalGetProp.
	stackSrc := "var b = { get x() { throw new Error('E'); } };\n" + // line 1
		"function fArg(o) {\n" + // line 2
		"  return o.x;\n" + // line 3
		"}\n" + // line 4
		"function fLocal() {\n" + // line 5
		"  var l = b;\n" + // line 6
		"  return l.x;\n" + // line 7
		"}\n" + // line 8
		"function fThis() {\n" + // line 9
		"  return this.x;\n" + // line 10
		"}\n" + // line 11
		"function id(v) { return v; }\n" + // line 12
		"function fExpr() {\n" + // line 13
		"  return id(b).x;\n" + // line 14
		"}\n" + // line 15
		"var out = [];\n" +
		"for (var fn of [() => fArg(b), fLocal, () => fThis.call(b), fExpr]) {\n" +
		"  try { fn(); } catch (e) { out.push(e.stack.split('\\n')[2]); }\n" +
		"}\n" +
		"out.join('|');\n"
	sv, err := rt.RunScript("gstack.js", stackSrc)
	if err != nil {
		t.Fatalf("stack test error: %v", err)
	}
	gotStack := rt.ToGoString(sv)
	for _, wantSub := range []string{"gstack.js:3:", "gstack.js:7:", "gstack.js:10:", "gstack.js:14:"} {
		if !strings.Contains(gotStack, wantSub) {
			t.Fatalf("stack %q missing expected caller line %q", gotStack, wantSub)
		}
	}

	// Zero-alloc check for hot inline getter loop (own, prototype, and fused this.x).
	rtAlloc := New()
	if _, err := rtAlloc.RunScript("getter_alloc.js", `
class Point {
	constructor(x, y) { this._x = x; this._y = y; }
	get x() { return this._x; }
	get sum() { return this.x + this._y; }
}
var p = new Point(3, 4);
var own = { _v: 5, get v() { return this._v; } };
function benchGetters() {
	var total = 0;
	for (var i = 0; i < 100; i++) {
		total += p.x + p.sum + own.v;
	}
	return total;
}
benchGetters();
`); err != nil {
		t.Fatal(err)
	}
	if !reviewRace {
		bf, _ := rtAlloc.Global().Get(rtAlloc, "benchGetters")
		allocs := testing.AllocsPerRun(5, func() {
			if _, err := rtAlloc.Call(bf, Undefined); err != nil {
				t.Fatal(err)
			}
		})
		if allocs > 2 {
			t.Fatalf("inline getter loop allocated %.1f objects per 100-iter run (want <= 2)", allocs)
		}
	}
}

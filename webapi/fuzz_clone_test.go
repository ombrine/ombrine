package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	jsrt "browser/js"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// cloneHarness builds an object graph from the op bytes (ops, one char per
// byte) and the string pool (strs), structured-clones it and, when no
// getter with side effects or transfer took part, checks that the clone
// describes the same as the original. Exceptions from the clone are fine;
// a recovered Go panic, a hang or an "INVARIANT" error is a finding.
const cloneHarness = `
(function () {
var P = [], T = [], bufs = [], side = false, xfer = false, i = 0;
function nb() { return i < ops.length ? ops.charCodeAt(i++) : 0; }
function str() { var a = nb(), l = nb() & 31; return strs.substr(a % (strs.length + 1), l); }
function pick() { return P.length ? P[nb() % P.length] : undefined; }
function lastBuf() { return bufs.length ? bufs[bufs.length - 1] : new ArrayBuffer(8); }
function effect(k) {
  try {
    switch (k % 6) {
    case 0: var b = lastBuf(); if (b.transfer) b.transfer(); break;
    case 1: var b = lastBuf(); if (b.resizable) b.resize(0); break;
    case 2: var o = pick(); if (Array.isArray(o)) o.length = 0; break;
    case 3: var o = pick(); if (o && typeof o === "object") for (var k2 in o) { delete o[k2]; break; } break;
    case 4: var o = pick(); if (o instanceof Map) o.clear(); else if (o instanceof Set) o.add({}); break;
    case 5: var o = pick(); if (o && typeof o === "object") o["n" + nb()] = [o]; break;
    }
  } catch (e) {}
}
var TA = [Int8Array, Uint8Array, Uint8ClampedArray, Int16Array, Uint16Array, Int32Array, Uint32Array, Float32Array, Float64Array, BigInt64Array, BigUint64Array, DataView];
if (typeof Float16Array === "function") TA.push(Float16Array);
var steps = 0;
while (i < ops.length && steps++ < 400) {
  var op = nb(), a, b, c;
  try {
  switch (op % 32) {
  case 0: P.push([0, -0, NaN, Infinity, -Infinity, 1.5, 2 ** 53, -1][nb() & 7] * (nb() || 1)); break;
  case 1: P.push(str()); break;
  case 2: P.push(BigInt(nb()) ** BigInt(nb() & 15) * (nb() & 1 ? -1n : 1n)); break;
  case 3: P.push([true, false, null, undefined][nb() & 3]); break;
  case 4: P.push({}); break;
  case 5: P.push([]); break;
  case 6: P.push(new Map()); break;
  case 7: P.push(new Set()); break;
  case 8: P.push(new Date(nb() & 1 ? NaN : nb() * 1e9)); break;
  case 9: P.push(new RegExp(str(), ["", "g", "gimsuy", "dv", "y"][nb() % 5])); break;
  case 10: var ab = new ArrayBuffer(nb() * (nb() & 3)); bufs.push(ab); P.push(ab); break;
  case 11: var m = nb() * 4; var ab = new ArrayBuffer(Math.min(nb(), m), {maxByteLength: m}); bufs.push(ab); P.push(ab); break;
  case 12: var C = TA[nb() % TA.length]; var ab = lastBuf(); var off = nb() & 15;
    P.push(nb() & 1 ? new C(ab, off * (C.BYTES_PER_ELEMENT || 1)) : new C(ab, off * (C.BYTES_PER_ELEMENT || 1), nb() & 7)); break;
  case 13: var E = [Error, EvalError, RangeError, ReferenceError, SyntaxError, TypeError, URIError][nb() % 7];
    var e = nb() & 1 ? new E(str(), {cause: pick()}) : new E(str()); if (nb() & 1) e.name = str(); P.push(e); break;
  case 14: P.push([Object(nb()), Object(str()), Object(BigInt(nb())), Object(true)][nb() & 3]); break;
  case 15: a = pick(); b = pick(); if (a && typeof a === "object") { if (nb() & 1) a[str()] = b; else a[nb() * (nb() & 7)] = b; } break;
  case 16: a = pick(); b = pick(); if (Array.isArray(a)) a.push(b); else if (a instanceof Map) a.set(pick(), b); else if (a instanceof Set) a.add(b); break;
  case 17: a = pick(); b = pick(); c = nb(); if (a && typeof a === "object") { side = true;
    Object.defineProperty(a, str() || "g", {get: function () { effect(c); return b; }, enumerable: true, configurable: true}); } break;
  case 18: P.push(new Proxy(pick() || {}, {})); break;
  case 19: P.push([Symbol(str()), function () {}, class {}, document.body, window, new WeakMap()][nb() % 6]); break;
  case 20: P.push(nb() & 1 ? new Blob([str()], {type: str()}) : new File([str()], str(), {type: str(), lastModified: nb()})); break;
  case 21: P.push(new ImageData((nb() & 7) + 1, (nb() & 7) + 1)); break;
  case 22: P.push(new DOMException(str(), str())); break;
  case 23: var mc = new MessageChannel(); P.push(mc.port1); if (nb() & 1) { T.push(mc.port1); xfer = true; } break;
  case 24: T.push(lastBuf()); xfer = true; break;
  case 25: a = pick(); if (a && typeof a === "object") a.self = a; break;
  case 26: var o = nb() & 1 ? Object.create(null) : new (class K { constructor() { this.k = 1; } })(); P.push(o); break;
  case 27: a = pick(); if (a && typeof a === "object") { Object.defineProperty(a, str(), {value: pick(), enumerable: false}); a[Symbol.iterator] = 1; } break;
  case 28: a = pick(); if (a && typeof a === "object") Object.freeze(a); break;
  case 29: a = pick(); if (Array.isArray(a)) a.length = [7, 1e6, 2 ** 32 - 1, 2 ** 31][nb() & 3]; break;
  case 30: var d = nb() * 16, o = {}; for (var j = 0; j < d; j++) o = nb() & 1 ? {o: o} : [o]; P.push(o); break;
  case 31: var ab = lastBuf(); if (ab.resizable) ab.resize(Math.min(nb(), ab.maxByteLength)); break;
  }
  } catch (e) {}
}
var root = P.length ? P[P.length - 1] : undefined;
if (P.length > 1 && (ops.length & 1)) root = P;
var opts = T.length ? {transfer: T} : undefined;
var before = side || xfer ? "" : describe(root);
var c;
try { c = structuredClone(root, opts); } catch (e) { return "throw " + (e && e.name); }
if (before !== "") {
  var after = describe(c);
  if (before !== after) throw new Error("INVARIANT clone differs:\n" + before.slice(0, 2000) + "\nvs\n" + after.slice(0, 2000));
}
return "ok";

function describe(v) {
  var seen = new Map(), out = [], budget = 20000;
  (function d(v, depth) {
    if (--budget < 0 || depth > 200) { out.push("…"); return; }
    var t = typeof v;
    if (t === "number") { out.push(Object.is(v, -0) ? "-0" : String(v)); return; }
    if (t === "string") { out.push(JSON.stringify(v)); return; }
    if (t === "bigint") { out.push(v + "n"); return; }
    if (t !== "object" || v === null) { out.push(String(v)); return; }
    if (seen.has(v)) { out.push("#" + seen.get(v)); return; }
    seen.set(v, seen.size);
    var tag = Object.prototype.toString.call(v);
    if (v instanceof Date) { out.push("Date(" + v.getTime() + ")"); return; }
    if (v instanceof RegExp) { out.push("RegExp(" + v.source + "/" + v.flags + ")"); return; }
    if (v instanceof ArrayBuffer) { out.push("AB(" + v.byteLength + "," + v.resizable + "," + v.maxByteLength + ":" + Array.from(new Uint8Array(v).slice(0, 64)).join(".") + ")"); return; }
    if (ArrayBuffer.isView(v)) { out.push(tag + "(" + v.byteOffset + "," + v.byteLength + ","); d(v.buffer, depth + 1); out.push(")"); return; }
    if (v instanceof Error) { out.push("Err(" + (/^(Eval|Range|Reference|Syntax|Type|URI)?Error$/.test(v.name) ? v.name : "Error") + "," + v.message + ("cause" in v ? "," : "")); if ("cause" in v) d(v.cause, depth + 1); out.push(")"); return; }
    if (v instanceof Map) { out.push("Map{"); v.forEach(function (x, k) { d(k, depth + 1); out.push("=>"); d(x, depth + 1); out.push(","); }); out.push("}"); return; }
    if (v instanceof Set) { out.push("Set{"); v.forEach(function (x) { d(x, depth + 1); out.push(","); }); out.push("}"); return; }
    if (v instanceof Number || v instanceof String || v instanceof Boolean || v instanceof BigInt) { out.push("Box(" + typeof v.valueOf() + ":" + String(v.valueOf()) + ")"); return; }
    if (typeof Blob === "function" && v instanceof Blob) { out.push("Blob(" + v.size + "," + v.type + (v instanceof File ? "," + v.name + "," + v.lastModified : "") + ")"); return; }
    if (typeof ImageData === "function" && v instanceof ImageData) { out.push("ID(" + v.width + "x" + v.height + ")"); return; }
    if (typeof DOMException === "function" && v instanceof DOMException) { out.push("DOMEx(" + v.name + "," + v.message + ")"); return; }
    if (Array.isArray(v)) out.push("A" + v.length);
    var keys = Object.keys(v);
    out.push("{");
    for (var k = 0; k < keys.length && budget > 0; k++) { out.push(JSON.stringify(keys[k]) + ":"); d(v[keys[k]], depth + 1); out.push(","); }
    out.push("}");
  })(v, 0);
  return out.join("");
}
})()
`

// FuzzStructuredClone builds arbitrary object graphs and structured-clones
// them (structuredClone is the serializer behind postMessage, workers,
// BroadcastChannel, history state and IndexedDB values).
func FuzzStructuredClone(f *testing.F) {
	f.Add([]byte{4, 5, 15, 0, 1, 2, 25, 0, 16, 1, 0}, "abc")
	f.Add([]byte{10, 64, 3, 12, 3, 0, 12, 10, 2, 5, 16, 0, 1, 16, 0, 2, 24}, "x")
	f.Add([]byte{11, 50, 9, 12, 1, 1, 4, 17, 2, 1, 0, 0, 1, 7, 5, 16, 3, 3}, "getter")
	f.Add([]byte{6, 7, 4, 16, 0, 1, 16, 1, 2, 13, 2, 1, 0, 3, 8, 0, 9, 14, 1, 2, 2, 3, 14, 1, 1, 5, 29, 3, 2}, "msg/flags")
	f.Add([]byte{30, 200, 30, 255, 5, 15, 1, 0, 0, 1, 2}, "")
	f.Add([]byte{20, 1, 0, 3, 0, 3, 0, 3, 21, 3, 3, 22, 0, 4, 0, 4, 23, 1, 26, 0, 27, 0, 0, 1, 28, 0}, "File.txt")
	f.Fuzz(func(t *testing.T, ops []byte, strs string) {
		if len(ops) > 4096 || len(strs) > 4096 {
			return
		}
		r := make([]rune, len(ops))
		for i, b := range ops {
			r[i] = rune(b)
		}
		fuzzcheck.Run(t, func() {
			e := webapitest.New(t, "<!doctype html><body><p id=d>x</p></body>",
				webapitest.Options{URL: "http://a.test/", Window: webapi.Options{TimeLimit: 500 * time.Millisecond}})
			defer e.W.Close()
			rt := e.W.Runtime()
			rt.SetMemoryLimit(512 << 20)
			rt.Global().Set(rt, "ops", jsrt.String(string(r)))
			rt.Global().Set(rt, "strs", jsrt.String(strs))
			v, err := e.W.Eval(cloneHarness)
			if testing.Verbose() && err == nil {
				t.Logf("result: %s", rt.ToGoString(v))
			}
			if err != nil {
				if msg := err.Error(); strings.Contains(msg, "internal error") || strings.Contains(msg, "INVARIANT") {
					t.Fatalf("%v\nops %q strs %q", err, ops, strs)
				}
			}
			e.RunTasks()
		}, ops, strs)
	})
}

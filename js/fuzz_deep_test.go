package js

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// FuzzGeneratedProgram drives the structure-aware JS program generator with fuzz bytes
// and verifies:
//   - no Go panics, recovered internal errors, or hangs past the time limit;
//   - lazy compilation matches eager compilation (checked automatically via lazyVerify);
//   - PrecompileScript + RunPrecompiled matches direct RunScript output;
//   - CodeCache reuse matches fresh RunScript output.
func FuzzGeneratedProgram(f *testing.F) {
	// Seed across all 26 generator modes (general + 23 adversarial fast-path & spec scenarios).
	for mode := 0; mode < 26; mode++ {
		for k := 0; k < 3; k++ {
			seed := makeSeedBytes(uint64(mode*100+k+1), 64)
			seed[0] = byte(mode)
			f.Add(seed)
		}
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 4096 {
			return
		}
		src := generateJSProgram(data)
		out1, isBug1, err1 := runJSProgram(src, 250*time.Millisecond)
		if isBug1 {
			t.Fatalf("RunScript internal bug: %v\nsource:\n%s", err1, src)
		}

		// Periodically (driven by first byte) also verify PrecompileScript + RunPrecompiled
		// and CodeCache equivalence so we catch serialization/cloning/lazyShare bugs.
		if data[0]&3 == 0 && (err1 == nil || !strings.Contains(out1, "ERR:InterruptedError")) {
			out2, isBug2, err2 := runJSProgramPrecompiled(src, 250*time.Millisecond)
			if isBug2 {
				t.Fatalf("RunPrecompiled internal bug: %v\nsource:\n%s", err2, src)
			}
			if out1 != out2 && !interruptedOut(out1, out2) {
				t.Fatalf("RunScript vs RunPrecompiled mismatch!\nRunScript:      %s\nRunPrecompiled: %s\nsource:\n%s", out1, out2, src)
			}
		}
	})
}

// interruptedOut: one of two runs hit the time or memory limit, which
// depends on machine load, so their outputs need not match.
func interruptedOut(outs ...string) bool {
	for _, o := range outs {
		if strings.Contains(o, "ERR:InterruptedError") {
			return true
		}
	}
	return false
}

func runJSProgramPrecompiled(src string, timeout time.Duration) (output string, isInternalBug bool, runErr error) {
	pre := PrecompileScript("gen.js", src, PrecompileOptions{CodeCachePartition: "fuzz"})
	if perr := pre.Err(); perr != nil {
		if strings.Contains(perr.Error(), "internal error") {
			return "", true, perr
		}
		return "ERR:SyntaxError", false, perr
	}
	rt := New()
	rt.SetTimeLimit(timeout)
	rt.SetMemoryLimit(256 << 20)
	rt.SetMaxCallDepth(2000)
	rt.SetRegExpStepLimit(2_000_000)

	var logs []string
	logFn := rt.NewFunction("__log", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		if len(logs) >= 500 {
			return Undefined, nil
		}
		if len(args) == 0 {
			logs = append(logs, "")
			return Undefined, nil
		}
		s, err := rt.ToString(args[0])
		if err != nil {
			return Undefined, err
		}
		logs = append(logs, s)
		return Undefined, nil
	})
	rt.Global().DefineDataProperty("__log", logFn.Value(), true, false, true)

	done := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				done <- fmt.Errorf("PANIC: %v", rec)
			}
		}()
		_, err := rt.RunPrecompiled(pre)
		if err == nil {
			err = rt.RunJobsErr()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			msg := err.Error()
			if strings.HasPrefix(msg, "PANIC:") || strings.Contains(msg, "internal error") {
				return strings.Join(logs, "|"), true, err
			}
			logs = append(logs, "ERR:"+extractJSErrorName(rt, err))
			return strings.Join(logs, "|"), false, err
		}
		return strings.Join(logs, "|"), false, nil
	case <-time.After(timeout + 8*time.Second):
		rt.Interrupt("watchdog")
		return strings.Join(logs, "|"), true, fmt.Errorf("HANG: precompiled script outlived %v timeout", timeout)
	}
}

// FuzzFastPathInvariants runs test262-style self-checking differential invariants
// comparing the VM's fast paths directly against spec/slow-path equivalents in pure JS.
// Any mismatch throws "INVARIANT: ..." and immediately fails the fuzz test.
func FuzzFastPathInvariants(f *testing.F) {
	for i := 0; i < 32; i++ {
		seed := makeSeedBytes(uint64(5000+i), 48)
		seed[0] = byte(i % 10)
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 2048 {
			return
		}
		src := buildInvariantProgram(data)
		out, isBug, err := runJSProgram(src, 250*time.Millisecond)
		if isBug {
			t.Fatalf("internal bug: %v\nsource:\n%s", err, src)
		}
		if err != nil && strings.Contains(err.Error(), "INVARIANT:") {
			t.Fatalf("invariant violation: %v\nlogs: %s\nsource:\n%s", err, out, src)
		}
	})
}

func buildInvariantProgram(data []byte) string {
	r := &byteReader{b: data}
	var b strings.Builder
	if r.bit() {
		b.WriteString("\"use strict\";\n")
	}
	b.WriteString(`
function assertEq(tag, a, b) {
  if (!Object.is(a, b)) {
    throw new Error("INVARIANT: " + tag + " got=" + String(a) + " want=" + String(b));
  }
}
function assertJSON(tag, a, b) {
  var sa = JSON.stringify(a), sb = JSON.stringify(b);
  if (sa !== sb) {
    throw new Error("INVARIANT: " + tag + " got=" + sa + " want=" + sb);
  }
}
`)
	switch r.pick(10) {
	case 0:
		// Invariant 0: Property get/put ICs (mono/poly/deep/trans/keyed/fused) vs Reflect.get/set
		p := genPropNames[r.pick(len(genPropNames))]
		val1 := genLit(r)
		val2 := genLit(r)
		mut := r.pick(6)
		fmt.Fprintf(&b, `
var p0 = { %s: 'p0', m: 1 };
var p1 = Object.create(p0);
var p2 = Object.create(p1);
var arr = [1, 2, 3];
var ta = new Uint8Array([4, 5, 6]);
var objs = [
  { %s: 1 },
  { x: 0, %s: 2 },
  Object.create(p1),
  Object.create(p2),
  Object.create(null),
  arr,
  ta,
  Object.freeze({ %s: 9 }),
  Object.preventExtensions({}),
];
function getIC(o) { return o.%s; }
function getLocalIC(o) { let t = o; return t.%s; }
function getThisIC() { return this.%s; }
var kStr = "%s";
function getKeyIC(o) { return o[kStr]; }
function setIC(o, v) { o.%s = v; }

for (var pass = 0; pass < 3; pass++) {
  for (var i = 0; i < objs.length; i++) {
    var o = objs[(i + %d) %% objs.length];
    var ref = Reflect.get(o, kStr);
    assertEq("getIC_" + pass + "_" + i, getIC(o), ref);
    assertEq("getLocal_" + pass + "_" + i, getLocalIC(o), ref);
    assertEq("getThis_" + pass + "_" + i, getThisIC.call(o), ref);
    assertEq("getKey_" + pass + "_" + i, getKeyIC(o), ref);
  }
  if (pass === 0) {
    switch (%d) {
    case 0: Object.setPrototypeOf(arr, p1); break;
    case 1: Object.defineProperty(p1, kStr, { get(){ return 'G'; }, configurable: true }); break;
    case 2: delete p0[kStr]; Object.prototype[kStr] = 'OP'; break;
    case 3: Object.defineProperty(objs[0], kStr, { writable: false }); break;
    case 4: Object.defineProperty(ta, kStr, { value: 'TA', configurable: true }); break;
    case 5: Object.setPrototypeOf(objs[2], p0); break;
    }
  }
  if (pass === 1) {
    // Compare setIC vs Reflect.set on fresh clones of each receiver shape
    var a1 = { a: 1 }, a2 = { a: 1 };
    var b1 = [1, 2], b2 = [1, 2];
    Object.setPrototypeOf(b1, Object.prototype);
    Object.setPrototypeOf(b2, Object.prototype);
    var c1 = Object.create(p1), c2 = Object.create(p1);
    var pairs = [[a1, a2], [b1, b2], [c1, c2]];
    var vset = %s;
    for (var j = 0; j < pairs.length; j++) {
      var e1 = "", e2 = "";
      try { setIC(pairs[j][0], vset); } catch (e) { e1 = e.name; }
      try {
        var ok = Reflect.set(pairs[j][1], kStr, vset);
        if (!ok) {
          // Strict mode set throws TypeError when Reflect.set returns false
          if ((function(){ return !this; })()) e2 = "TypeError";
        }
      } catch (e) { e2 = e.name; }
      assertEq("setErr_" + j, e1, e2);
      assertEq("setVal_" + j, Reflect.get(pairs[j][0], kStr), Reflect.get(pairs[j][1], kStr));
      assertJSON("setKeys_" + j, Object.getOwnPropertyNames(pairs[j][0]), Object.getOwnPropertyNames(pairs[j][1]));
    }
    try { setIC(objs[0], %s); } catch (e) {}
  }
}
if (Object.prototype.hasOwnProperty(kStr)) delete Object.prototype[kStr];
`, p, p, p, p, p, p, p, p, p, r.pick(9), mut, val1, val2)

	case 1:
		// Invariant 1: Function.prototype.call / .apply fast natives vs Reflect.apply
		argMode := r.pick(5)
		fmt.Fprintf(&b, `
function fSloppy(a, b, c) { return JSON.stringify([typeof this, arguments.length, a, b, c]); }
function fStrict(a, b, c) { "use strict"; return JSON.stringify([typeof this, this === null ? "null" : String(this), arguments.length, a, b, c]); }
var thisArgs = [undefined, null, 0, "hi", { x: 1 }];
var lists = [
  [], [1], [1, 2], [1, 2, 3, 4], [1, , 3],
  Object.freeze([7, 8]),
  (function(a, b) {
    if (%d === 0) { a = 99; }
    else if (%d === 1) { delete arguments[0]; a = 88; }
    else if (%d === 2) { arguments.length = 1; }
    else if (%d === 3) { Object.defineProperty(arguments, 0, { value: 77, writable: false }); a = 66; }
    else { Object.defineProperty(arguments, 0, { get(){ return 55; }, configurable: true }); }
    return arguments;
  })(10, 20, 30),
];
for (var t of thisArgs) {
  for (var lst of lists) {
    assertEq("apply_sloppy", fSloppy.apply(t, lst), Reflect.apply(fSloppy, t, lst));
    assertEq("apply_strict", fStrict.apply(t, lst), Reflect.apply(fStrict, t, lst));
  }
  assertEq("call_sloppy_0", fSloppy.call(t), Reflect.apply(fSloppy, t, []));
  assertEq("call_strict_2", fStrict.call(t, 1, 2), Reflect.apply(fStrict, t, [1, 2]));
}
`, argMode, argMode, argMode, argMode)

	case 2:
		// Invariant 2: Virtual array iterator (for-of / destructuring / spread) vs explicit iterator
		fmt.Fprintf(&b, `
function manualIter(a, mutFn, stopAt) {
  var out = [];
  var it = a[Symbol.iterator]();
  var r;
  while (!(r = it.next()).done) {
    out.push(r.value);
    if (mutFn) mutFn(a, r.value);
    if (stopAt > 0 && out.length >= stopAt) {
      if (typeof it.return === "function") it.return();
      break;
    }
  }
  return out;
}
var mode = %d;
if (mode === 0) {
  var a1 = [1, 2, 3, 4], a2 = [1, 2, 3, 4];
  var mut = function(a, x) { if (x === 1) a.push(5); if (x === 3) a.length = 2; };
  var fast = [];
  for (const x of a1) { fast.push(x); mut(a1, x); }
  var slow = manualIter(a2, mut, 0);
  assertJSON("virt_mut", fast, slow);
} else if (mode === 1) {
  Array.prototype[1] = "H";
  try {
    var a1 = [10, , 30], a2 = [10, , 30];
    var fast = [];
    for (const x of a1) fast.push(x);
    assertJSON("virt_hole", fast, manualIter(a2, null, 0));
    assertJSON("virt_spread", [...a1], manualIter(a2, null, 0));
  } finally { delete Array.prototype[1]; }
} else {
  var closed1 = 0, closed2 = 0;
  var IP = Object.getPrototypeOf([][Symbol.iterator]());
  IP.return = function() { closed1++; return { done: true }; };
  try {
    var fast = [];
    for (const x of [1, 2, 3, 4]) { fast.push(x); if (fast.length === 2) break; }
    var [d0, d1] = [1, 2, 3, 4];
    assertJSON("virt_dstr", [d0, d1], [1, 2]);
  } finally { delete IP.return; }
  IP.return = function() { closed2++; return { done: true }; };
  try {
    manualIter([1, 2, 3, 4], null, 2);
    manualIter([1, 2, 3, 4], null, 2);
  } finally { delete IP.return; }
  assertEq("virt_close_count", closed1, closed2);
}
`, r.pick(3))

	case 3:
		// Invariant 3: TypedArray fastGet/fastPut vs Reflect.get/set (string key) & DataView
		kinds := []string{"Int8Array", "Uint8Array", "Uint8ClampedArray", "Int16Array", "Uint16Array", "Int32Array", "Uint32Array", "Float32Array", "Float64Array"}
		k := kinds[r.pick(len(kinds))]
		val := genNumLiterals[r.pick(len(genNumLiterals))]
		idx := r.rangeInt(-2, 6)
		fmt.Fprintf(&b, `
var t1 = new %s(4), t2 = new %s(4);
var idx = %d;
var v = %s;
// Numeric index hits fastPut / fastGet; string key hits slow path via Reflect
t1[idx] = v;
Reflect.set(t2, String(idx), v);
for (var i = -1; i <= 5; i++) {
  assertEq("ta_get_" + i, t1[i], Reflect.get(t2, String(i)));
}
// Also verify canonical NaN bits match between fastPut and slow path
var b1 = Array.from(new Uint8Array(t1.buffer));
var b2 = Array.from(new Uint8Array(t2.buffer));
assertJSON("ta_bytes", b1, b2);
`, k, k, idx, val)

	case 4:
		// Invariant 4: Fast natives (Array.push, Map.get/has, charCodeAt, Math.imul, Math.floor) vs slow path
		n := genNumLiterals[r.pick(len(genNumLiterals))]
		n2 := genNumLiterals[r.pick(len(genNumLiterals))]
		s := genStrLiterals[r.pick(len(genStrLiterals))]
		fmt.Fprintf(&b, `
// Math.floor fast vs indirect Reflect.apply
var x = %s, y = %s, s = %s;
assertEq("floor", Math.floor(x), Reflect.apply(Math.floor, Math, [x]));
assertEq("imul", Math.imul(x, y), Reflect.apply(Math.imul, Math, [x, y]));
assertEq("charCodeAt", s.charCodeAt(x), Reflect.apply(String.prototype.charCodeAt, s, [x]));

// Map.get/has fast vs linear scan using SameValueZero
var m = new Map([[0, "zero"], [NaN, "nan"], [1, "one"], ["1", "s1"], [x, "vx"]]);
function slowHas(map, k) {
  for (var [mk] of map.entries()) {
    if (mk === k || (Number.isNaN(mk) && Number.isNaN(k))) return true;
  }
  return false;
}
function slowGet(map, k) {
  for (var [mk, mv] of map.entries()) {
    if (mk === k || (Number.isNaN(mk) && Number.isNaN(k))) return mv;
  }
  return undefined;
}
for (var probe of [0, -0, NaN, 1, "1", x, y, undefined, null]) {
  assertEq("map_has", m.has(probe), slowHas(m, probe));
  assertEq("map_get", m.get(probe), slowGet(m, probe));
}

// Array.push (inline2 / inline4 / normal) vs splice
var a1 = [1], a2 = [1];
for (var i = 0; i < 6; i++) {
  var l1 = a1.push(i);
  a2.splice(a2.length, 0, i);
  assertEq("push_len_" + i, l1, a2.length);
  assertJSON("push_arr_" + i, a1, a2);
}
`, n, n2, s)

	case 5:
		// Invariant 5: Fused superinstructions (compare+jump, opMod, bitwise/shifts) vs indirect eval
		x := genNumLiterals[r.pick(len(genNumLiterals))]
		y := genNumLiterals[r.pick(len(genNumLiterals))]
		fmt.Fprintf(&b, `
var a = %s, b = %s;
function id(v) { return v; }
// Fused compare+jump vs unfused boolean
assertEq("lt", (a < b ? 1 : 0), (id(a < b) ? 1 : 0));
assertEq("le", (a <= b ? 1 : 0), (id(a <= b) ? 1 : 0));
assertEq("gt", (a > b ? 1 : 0), (id(a > b) ? 1 : 0));
assertEq("ge", (a >= b ? 1 : 0), (id(a >= b) ? 1 : 0));
assertEq("seq", (a === b ? 1 : 0), (id(a === b) ? 1 : 0));
assertEq("sne", (a !== b ? 1 : 0), (id(a !== b) ? 1 : 0));
// opMod fast path vs indirect via wrapper object valueOf (bypasses KindNumber check)
var oa = { valueOf() { return a; } }, ob = { valueOf() { return b; } };
assertEq("mod", a %% b, oa %% ob);
assertEq("and", a & b, oa & ob);
assertEq("or", a | b, oa | ob);
assertEq("xor", a ^ b, oa ^ ob);
assertEq("shl", a << b, oa << ob);
assertEq("sar", a >> b, oa >> ob);
assertEq("shr", a >>> b, oa >>> ob);
assertEq("not", ~a, ~oa);
`, x, y)

	case 6:
		// Invariant 6: Object.keys/values/entries and {...o} fast paths vs Reflect.ownKeys spec walk
		fmt.Fprintf(&b, `
var sym = Symbol("s");
var o = { b: 1, 2: "two", a: 2, 0: "zero", [sym]: "S" };
Object.defineProperty(o, "hidden", { value: 9, enumerable: false, configurable: true });
if (%d) delete o.a;
if (%d) Object.defineProperty(o, "g", { get(){ return 42; }, enumerable: true, configurable: true });
if (%d) o.extra = 3;

function specKeys(obj) {
  var out = [];
  for (var k of Reflect.ownKeys(obj)) {
    if (typeof k === "string") {
      var d = Object.getOwnPropertyDescriptor(obj, k);
      if (d && d.enumerable) out.push(k);
    }
  }
  return out;
}
function specEntries(obj) {
  var out = [];
  for (var k of specKeys(obj)) out.push([k, obj[k]]);
  return out;
}
assertJSON("keys", Object.keys(o), specKeys(o));
assertJSON("entries", Object.entries(o), specEntries(o));
var sp = { ...o };
assertJSON("spread_keys", Object.keys(sp), specKeys(o));
assertEq("spread_sym", sp[sym], "S");
`, r.pick(2), r.pick(2), r.pick(2))

	case 7:
		// Invariant 7: JSON.stringify / JSON.parse fast path vs slow path (identity replacer/reviver)
		fmt.Fprintf(&b, `
var obj = {
  a: %s,
  b: %s,
  c: [1, -0, true, false, null, %s],
  d: { x: %s, y: [2, 3] },
  0: "zero",
  2: "two"
};
var fastS = JSON.stringify(obj);
var slowS = JSON.stringify(obj, function(k, v) { return v; });
assertEq("json_stringify_fast_vs_slow", fastS, slowS);
var fastP = JSON.parse(fastS);
var slowP = JSON.parse(fastS, function(k, v) { return v; });
assertEq("json_parse_fast_vs_slow", JSON.stringify(fastP), JSON.stringify(slowP));
`, genNumLiterals[r.pick(len(genNumLiterals))], genStrLiterals[r.pick(len(genStrLiterals))],
			genStrLiterals[r.pick(len(genStrLiterals))], genNumLiterals[r.pick(len(genNumLiterals))])

	case 8:
		// Invariant 8: generatorStep (for-of / spread / Array.from / destructuring) vs manual .next()
		n := r.rangeInt(0, 8)
		fmt.Fprintf(&b, `
function* gen(n) {
  try {
    for (var i = 0; i < n; i++) yield i * 3 + 1;
    return "END";
  } finally {
    // ensure finally runs identically
  }
}
function manualGen(n) {
  var it = gen(n), out = [], r;
  while (!(r = it.next()).done) out.push(r.value);
  return out;
}
var want = manualGen(%d);
var fo = [];
for (var x of gen(%d)) fo.push(x);
assertJSON("gen_forof", fo, want);
assertJSON("gen_spread", [...gen(%d)], want);
assertJSON("gen_from", Array.from(gen(%d)), want);
`, n, n, n, n)

	case 9:
		// Invariant 9: opArrayLit (sizes 1..16) vs Array.of / new Array push
		n := r.rangeInt(1, 16)
		var decls, names []string
		for i := 0; i < n; i++ {
			nm := fmt.Sprintf("e%d", i)
			decls = append(decls, fmt.Sprintf("var %s = %s;", nm, genLit(r)))
			names = append(names, nm)
		}
		joined := strings.Join(names, ",")
		fmt.Fprintf(&b, `
%s
var lit = [%s];
var ref = Array.of(%s);
assertEq("alit_len", lit.length, ref.length);
assertEq("alit_isarr", Array.isArray(lit), true);
assertEq("alit_proto", Object.getPrototypeOf(lit), Array.prototype);
for (var i = 0; i < lit.length; i++) {
  assertEq("alit_elem_" + i, lit[i], ref[i]);
}
lit.push("extra");
ref.push("extra");
assertEq("alit_push_len", lit.length, ref.length);
assertEq("alit_push_last", lit[lit.length - 1], ref[ref.length - 1]);
`, strings.Join(decls, "\n"), joined, joined)
	}
	return b.String()
}

// FuzzResourceBounds stresses engine limits (recursion, memory, regexp steps, time,
// goroutines) using structure-aware hostile patterns to ensure none can panic, hang,
// escape memory bounds, or leak goroutines.
func FuzzResourceBounds(f *testing.F) {
	for i := 0; i < 16; i++ {
		seed := makeSeedBytes(uint64(9000+i), 32)
		seed[0] = byte(i % 8)
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 512 {
			return
		}
		r := &byteReader{b: data}
		kind := r.pick(10)
		depth := r.rangeInt(50, 1500)
		var src string
		switch kind {
		case 0:
			// Deeply nested member / call / array / parens / binary chains
			var sb strings.Builder
			sb.WriteString("var x = {}; ")
			switch r.pick(4) {
			case 0:
				sb.WriteString("x" + strings.Repeat(".a", depth))
			case 1:
				sb.WriteString(strings.Repeat("(", depth) + "1" + strings.Repeat(")", depth))
			case 2:
				sb.WriteString(strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth))
			case 3:
				sb.WriteString("1" + strings.Repeat(" + 1", depth*2))
			}
			src = sb.String()
		case 1:
			// Nested Proxy chain (must hit call depth -> RangeError, never Go stack overflow)
			src = fmt.Sprintf(`var o = {a:1}; for (var i = 0; i < %d; i++) o = new Proxy(o, {}); o.a;`, r.rangeInt(20, 400))
		case 2:
			// Deep JSON nesting & reviver expansion
			d := r.rangeInt(20, 400)
			src = fmt.Sprintf(`var s = "%s1%s"; var v = JSON.parse(s); JSON.stringify(v);`, strings.Repeat("[", d), strings.Repeat("]", d))
		case 3:
			// Memory blowup attempts via string repeat / array growth / TypedArray / Map
			switch r.pick(4) {
			case 0:
				src = `var s = "a"; for (var i = 0; i < 40; i++) s = s + s;`
			case 1:
				src = `var a = [1]; for (var i = 0; i < 30; i++) a = a.concat(a);`
			case 2:
				src = `var arr = []; for (var i = 0; i < 1000000; i++) arr.push({ a: i, b: i + 1 });`
			case 3:
				src = `var m = new Map(); for (var i = 0; i < 1000000; i++) m.set(i, new Uint8Array(1024));`
			}
		case 4:
			// Catastrophic RegExp backtracking (must hit regexp step limit / time limit)
			n := r.rangeInt(15, 45)
			src = fmt.Sprintf(`/(a+)+$/.test("%s!");`, strings.Repeat("a", n))
		case 5:
			// Self-referential / deep Array.flat & join
			src = fmt.Sprintf(`var a = [1]; for (var i = 0; i < %d; i++) a = [a]; a.flat(Infinity); a.join();`, r.rangeInt(10, 400))
		case 6:
			// Infinite microtask / generator / recursion loops (must be stopped cleanly by time/depth limits)
			switch r.pick(3) {
			case 0:
				src = `Promise.resolve().then(function loop(){ return Promise.resolve().then(loop); });`
			case 1:
				src = `function f(n){ return f.call(null, n + 1); } f(0);`
			case 2:
				src = `function* g(){ yield* g(); } [...g()];`
			}
		case 7:
			// Many labels / switch cases / object properties / function arguments
			n := r.rangeInt(50, 600)
			var sb strings.Builder
			for i := 0; i < n; i++ {
				fmt.Fprintf(&sb, "L%d: ", i)
			}
			sb.WriteString("for (var i = 0; i < 1; i++) break L0;")
			src = sb.String()
		case 8:
			// JSON replacer/reviver with huge sparse array length (must respect time & memory limits)
			n := r.rangeInt(1000, 100000000)
			if r.bit() {
				src = fmt.Sprintf(`var a = []; a.length = %d; JSON.stringify({}, a);`, n)
			} else {
				src = fmt.Sprintf(`JSON.parse('[[],[]]', function(k, v) { if (k === '0') this[1].length = %d; return v; });`, n)
			}
		case 9:
			// Map.groupBy / Object.groupBy / Array.from with huge or infinite generator
			if r.bit() {
				src = `function* g() { for (var i = 0; ; i++) yield i; } Map.groupBy(g(), x => x % 10);`
			} else {
				src = `var p = new Proxy({}, { ownKeys() { return new Proxy({ length: 10000000 }, { get(t, k) { return k === 'length' ? 10000000 : 'k' + String(k); } }); } }); Object.keys(p);`
			}
		}

		goroutinesBefore := runtime.NumGoroutine()
		rt := New()
		rt.SetTimeLimit(150 * time.Millisecond)
		rt.SetMemoryLimit(32 << 20) // strict 32 MiB cap
		rt.SetMaxCallDepth(500)
		rt.SetRegExpStepLimit(500_000)

		start := time.Now()
		done := make(chan error, 1)
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					done <- fmt.Errorf("PANIC: %v", rec)
				}
			}()
			_, err := rt.RunScript("hostile.js", src)
			if err == nil {
				err = rt.RunJobsErr()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				msg := err.Error()
				if strings.HasPrefix(msg, "PANIC:") || strings.Contains(msg, "internal error") {
					t.Fatalf("internal error on hostile script: %v\nsource: %.300q", err, src)
				}
			}
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Fatalf("hostile script took %v (limit 150ms)\nsource: %.300q", elapsed, src)
			}
		case <-time.After(20 * time.Second):
			rt.Interrupt("watchdog")
			t.Fatalf("hostile script hung past 20s (limit 150ms)\nsource: %.300q", src)
		}
		// Ensure no runaway goroutine leak (allow small slack for runtime/timer goroutines).
		if after := runtime.NumGoroutine(); after > goroutinesBefore+32 {
			t.Fatalf("goroutine leak: before=%d after=%d", goroutinesBefore, after)
		}
	})
}

// FuzzLazyAndScopes targets the lazy compiler (lazy.go, syntax.ReparseFunction,
// SkipFunc frontier), scope analyzer (scope.go), and PrecompileScript/CodeCache
// with nested functions, arrows, classes, private fields, super, new.target,
// arguments, direct eval, with, default parameter scopes, and Annex B block
// functions. Because lazyVerify is enabled in tests, any mismatch between lazy
// and eager bytecode/constants/flags/scopes fails immediately.
func FuzzLazyAndScopes(f *testing.F) {
	for i := 0; i < 32; i++ {
		f.Add(makeSeedBytes(uint64(30000+i), 48))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 1024 {
			return
		}
		src := buildLazyScopeProgram(data)
		out1, isBug1, err1 := runJSProgram(src, 250*time.Millisecond)
		if isBug1 {
			t.Fatalf("RunScript lazy/scope internal bug: %v\nsource:\n%s", err1, src)
		}
		out2, isBug2, err2 := runJSProgramPrecompiled(src, 250*time.Millisecond)
		if isBug2 {
			t.Fatalf("RunPrecompiled lazy/scope internal bug: %v\nsource:\n%s", err2, src)
		}
		if out1 != out2 && !interruptedOut(out1, out2) {
			t.Fatalf("RunScript vs RunPrecompiled mismatch in lazy/scope:\nRunScript: %s\nPrecomp:   %s\nsource:\n%s", out1, out2, src)
		}
	})
}

func buildLazyScopeProgram(data []byte) string {
	r := &byteReader{b: data}
	var b strings.Builder
	strict := r.bit()
	if strict {
		b.WriteString("\"use strict\";\n")
	}
	b.WriteString("var __out = [];\n")
	b.WriteString("function __emit(x) { __out.push(String(x)); }\n")

	// Generate 2-3 nested layers of functions/arrows/classes/generators/async,
	// each padded past lazyMinSize (24 bytes) so lazy compilation + SkipFunc frontier engage.
	outerKind := r.pick(5)
	midKind := r.pick(5)
	innerKind := r.pick(5)
	useEval := r.bit()
	useWith := !strict && r.bit()
	useAnnexB := !strict && r.bit()
	useDefault := r.bit()
	useClass := r.bit()

	var paramSpec string
	if useDefault {
		paramSpec = "a = 1, b = () => a + 2, { c = 3 } = {}"
	} else {
		paramSpec = "a, b, c"
	}

	switch outerKind {
	case 0:
		fmt.Fprintf(&b, "function outer(%s) {\n", paramSpec)
	case 1:
		fmt.Fprintf(&b, "function* outer(%s) {\n", paramSpec)
	case 2:
		fmt.Fprintf(&b, "async function outer(%s) {\n", paramSpec)
	case 3:
		fmt.Fprintf(&b, "const outer = (%s) => {\n", paramSpec)
	case 4:
		fmt.Fprintf(&b, "var outerObj = { m(%s) {\n", paramSpec)
	}
	b.WriteString("  let lx = (typeof a === 'number' ? a : 1) + 10;\n")
	b.WriteString("  const lc = (typeof c === 'number' ? c : 3) + 20;\n")
	b.WriteString("  var vx = 5;\n")
	if useAnnexB {
		b.WriteString("  if (lx > 0) { function abf(q) { return lx + vx + q + 1000; } __emit(abf(1)); }\n")
		b.WriteString("  __emit(typeof abf);\n")
	}
	if useWith {
		b.WriteString("  var wo = { vx: 77, extra: 88 };\n  with (wo) {\n")
	}
	// Mid layer
	switch midKind {
	case 0:
		b.WriteString("  function mid(m1 = lx) {\n    let ml = m1 + lc;\n")
	case 1:
		b.WriteString("  const mid = (m1 = lx) => {\n    let ml = m1 + lc;\n")
	case 2:
		b.WriteString("  function* mid(m1 = lx) {\n    let ml = m1 + lc; yield ml;\n")
	case 3:
		b.WriteString("  async function mid(m1 = lx) {\n    let ml = m1 + lc; await null;\n")
	case 4:
		b.WriteString("  class MidCls {\n    #mp = lx;\n    run(m1 = lc) {\n    let ml = this.#mp + m1;\n")
	}
	if useEval && r.bit() {
		b.WriteString("    try { __emit(eval('ml + vx')); } catch (e) { __emit(e.name); }\n")
	}
	// Inner layer (nested inside mid -> exercises SkipFunc frontier!)
	switch innerKind {
	case 0:
		b.WriteString("    function inner(k = ml) { return k + lx + lc + vx + (typeof arguments !== 'undefined' ? arguments.length : 0); }\n")
		b.WriteString("    __emit(inner(2));\n")
	case 1:
		b.WriteString("    const inner = (k = ml) => { const t = typeof new.target; return k + lx + lc + vx + t.length; };\n")
		b.WriteString("    __emit(inner(3));\n")
	case 2:
		b.WriteString("    function* inner(k = ml) { for (let i = 0; i < 2; i++) { yield (() => k + i + lx)(); } }\n")
		b.WriteString("    __emit([...inner(4)].join(','));\n")
	case 3:
		b.WriteString("    const innerObj = { __proto__: { sp() { return 99; } }, m(k = ml) { return super.sp() + k + lx + lc; } };\n")
		b.WriteString("    __emit(innerObj.m(5));\n")
	case 4:
		b.WriteString("    const inner = function namedInner(n) { if (n <= 0) return ml + lx + lc; return namedInner(n - 1) + 1; };\n")
		b.WriteString("    __emit(inner(3));\n")
	}
	if useClass {
		b.WriteString("    class B { #bp = 7; get g() { return this.#bp + lx; } }\n")
		b.WriteString("    class D extends B { #dp = ml; f = () => super.g + this.#dp; m() { return this.f() + lc; } }\n")
		b.WriteString("    __emit(new D().m());\n")
	}
	if midKind == 4 {
		b.WriteString("    return ml;\n    }\n  }\n  __emit(new MidCls().run());\n")
	} else if midKind == 2 {
		b.WriteString("    return ml;\n  }\n  __emit([...mid()].join(','));\n")
	} else if midKind == 3 {
		b.WriteString("    return ml;\n  }\n  mid().then(v => __emit('ma:' + v));\n")
	} else {
		b.WriteString("    return ml;\n  }\n  __emit(mid());\n")
	}
	if useWith {
		b.WriteString("  }\n")
	}
	if useEval && r.bit() {
		b.WriteString("  try { __emit(eval('lx + lc + vx')); } catch (e) { __emit(e.name); }\n")
	}
	if outerKind == 1 {
		b.WriteString("  yield lx;\n  return lc;\n}\n__emit([...outer(2, undefined, 4)].join(','));\n")
	} else if outerKind == 2 {
		b.WriteString("  await null;\n  return lx + lc;\n}\nouter(2, undefined, 4).then(v => __log(__out.join('|') + '|oa:' + v));\n")
	} else if outerKind == 4 {
		b.WriteString("  return lx + lc;\n} };\n__emit(outerObj.m(2, undefined, 4));\n__log(__out.join('|'));\n")
	} else if outerKind == 3 {
		b.WriteString("  return lx + lc;\n};\n__emit(outer(2, undefined, 4));\n__log(__out.join('|'));\n")
	} else {
		b.WriteString("  return lx + lc;\n}\n__emit(outer(2, undefined, 4));\n__log(__out.join('|'));\n")
	}
	return b.String()
}

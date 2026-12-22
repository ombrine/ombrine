package js

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

// reviewNoPanic runs f and reports a test error if it panics.
func reviewNoPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: panic: %v", name, r)
		}
	}()
	f()
}

func TestReviewAPIMisuse(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	var zero Value
	var nilObj *Object
	plain := rt.NewObject()
	arrow, _ := rt.RunScript("a.js", `(() => 1)`)
	hostile, _ := rt.RunScript("h.js", `({ toString() { throw new Error("ts") }, valueOf() { throw 1 }, get x() { throw 2 }, toJSON() { throw 3 } })`)

	wantErr := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	reviewNoPanic(t, "Call zero", func() { _, err := rt.Call(zero, zero); wantErr("Call zero", err) })
	reviewNoPanic(t, "Call number", func() { _, err := rt.Call(Number(1), Undefined); wantErr("Call number", err) })
	reviewNoPanic(t, "Call plain object", func() { _, err := rt.Call(plain.Value(), Undefined, zero); wantErr("Call plain", err) })
	reviewNoPanic(t, "Call nil object value", func() { _, err := rt.Call(nilObj.Value(), Undefined); wantErr("Call nil obj", err) })
	reviewNoPanic(t, "Call string", func() { _, err := rt.Call(String("f"), Undefined); wantErr("Call string", err) })
	reviewNoPanic(t, "Construct zero", func() { _, err := rt.Construct(zero); wantErr("Construct zero", err) })
	reviewNoPanic(t, "Construct arrow", func() { _, err := rt.Construct(arrow); wantErr("Construct arrow", err) })
	reviewNoPanic(t, "Construct plain", func() { _, err := rt.Construct(plain.Value()); wantErr("Construct plain", err) })
	reviewNoPanic(t, "Construct nil obj", func() { _, err := rt.Construct(nilObj.Value()); wantErr("Construct nil", err) })
	reviewNoPanic(t, "Call with nil-object arg", func() { rt.Call(arrow, nilObj.Value(), nilObj.Value()) })

	// nil *Object receivers
	reviewNoPanic(t, "nil.Get", func() { _, err := nilObj.Get(rt, "x"); wantErr("nil.Get", err) })
	reviewNoPanic(t, "nil.GetKey", func() { _, err := nilObj.GetKey(rt, StrKey("x")); wantErr("nil.GetKey", err) })
	reviewNoPanic(t, "nil.Set", func() { wantErr("nil.Set", nilObj.Set(rt, "x", zero)) })
	reviewNoPanic(t, "nil.SetKey", func() { wantErr("nil.SetKey", nilObj.SetKey(rt, PropertyKey{}, zero)) })
	reviewNoPanic(t, "nil.Delete", func() { _, err := nilObj.Delete(rt, "x"); wantErr("nil.Delete", err) })
	reviewNoPanic(t, "nil.Has", func() { _, err := nilObj.Has(rt, "x"); wantErr("nil.Has", err) })
	reviewNoPanic(t, "nil.Keys", func() { _, err := nilObj.Keys(rt); wantErr("nil.Keys", err) })
	reviewNoPanic(t, "nil.Index", func() { _, err := nilObj.Index(rt, 0); wantErr("nil.Index", err) })
	reviewNoPanic(t, "nil.DefineDataProperty", func() { nilObj.DefineDataProperty("x", zero, true, true, true) })
	reviewNoPanic(t, "nil.DefineAccessor", func() { nilObj.DefineAccessor("x", nil, nil, true, true) })
	reviewNoPanic(t, "nil.SetPrototype", func() { nilObj.SetPrototype(plain) })
	reviewNoPanic(t, "nil.IsArray", func() { nilObj.IsArray(); nilObj.IsFunction(); nilObj.Len() })
	reviewNoPanic(t, "nil.Host", func() { nilObj.Host(); nilObj.SetHost(1); nilObj.Prototype() })
	reviewNoPanic(t, "nil.Value", func() {
		v := nilObj.Value()
		v.Kind()
		v.IsCallable()
		v.Object()
		v.Export()
		v.StringValue()
		v.Float()
	})

	// zero / odd values through conversions
	for i, v := range []Value{zero, nilObj.Value(), SymbolValue(nil), hostile, plain.Value(), Number(1), String(""), StringFromUTF16(nil), StringFromUTF16([]uint16{0xD800})} {
		name := fmt.Sprintf("value#%d", i)
		reviewNoPanic(t, name+" ToString", func() { rt.ToString(v) })
		reviewNoPanic(t, name+" ToGoString", func() { rt.ToGoString(v) })
		reviewNoPanic(t, name+" ToNumber", func() { rt.ToNumber(v) })
		reviewNoPanic(t, name+" ToObject", func() { rt.ToObject(v) })
		reviewNoPanic(t, name+" ToBoolean", func() { rt.ToBoolean(v) })
		reviewNoPanic(t, name+" Inspect", func() { Inspect(rt, v) })
		reviewNoPanic(t, name+" JSONStringify", func() { rt.JSONStringify(v) })
		reviewNoPanic(t, name+" Export", func() {
			v.Export()
			v.StringValue()
			v.Float()
			v.BoolValue()
			v.UTF16()
			v.Symbol()
			v.Object()
		})
		reviewNoPanic(t, name+" Throw", func() { _ = rt.Throw(v).Error() })
		reviewNoPanic(t, name+" Set", func() { plain.Set(rt, "k", v); plain.Get(rt, "k") })
		reviewNoPanic(t, name+" as this/arg", func() { rt.Call(arrow, v, v, v) })
		reviewNoPanic(t, name+" NewArray", func() { a := rt.NewArray(v, v); rt.JSONStringify(a.Value()); Inspect(rt, a.Value()) })
		reviewNoPanic(t, name+" global", func() {
			rt.Global().Set(rt, "gv", v)
			rt.RunScript("g.js", `try { String(gv); gv + 1; typeof gv; gv == gv; gv === 1; JSON.stringify([gv]); [gv].join(); new Map([[gv, gv]]); Object.keys(Object(gv)); gv instanceof Object; gv.x; gv?.x; Symbol.keyFor(gv) } catch (e) {}`)
		})
	}
	reviewNoPanic(t, "hostile ToString top-level", func() { _, err := rt.ToString(hostile); wantErr("hostile ToString", err) })

	// errors
	reviewNoPanic(t, "NewError bad kind", func() { _ = rt.NewError(ErrorKind(99), "x").Error(); _ = rt.NewError(ErrorKind(-1), "y").Error() })

	// functions / classes
	reviewNoPanic(t, "NewFunction nil", func() {
		f := rt.NewFunction("f", -5, nil)
		_, err := rt.Call(f.Value(), Undefined)
		wantErr("nil native", err)
		rt.Global().Set(rt, "nf", f.Value())
		rt.RunScript("n.js", `try { nf() } catch (e) {}; try { new nf } catch (e) {}; nf.length; nf.name; String(nf)`)
	})
	reviewNoPanic(t, "DefineClass", func() {
		c := rt.DefineClass(ClassDef{})
		c.Method("m", 0, nil)
		c.Accessor("a", nil, nil)
		c.StaticMethod("s", 0, nil)
		c.Constant("C", zero)
		c.InstanceOf(nil)
		rt.Global().Set(rt, "K", c.Ctor().Value())
		o := rt.NewHostObject(nil, nil)
		rt.Global().Set(rt, "ho", o.Value())
		e := rt.NewExoticObject(c, nil, nil)
		rt.Global().Set(rt, "eo", e.Value())
		rt.RunScript("k.js", `try { new K } catch (e) {}; try { K() } catch (e) {}; try { K.prototype.m() } catch (e) {}; try { K.prototype.a } catch (e) {}; try { K.prototype.a = 1 } catch (e) {}; try { K.s() } catch (e) {}; ho.x; eo.x; eo.x = 1; Object.keys(eo); class D extends K {}; try { new D } catch (e) {}`)
		var nc *Class
		_ = nc
	})
	reviewNoPanic(t, "nil Script", func() {
		var s *Script
		_, err := s.Run()
		wantErr("nil script", err)
	})
	reviewNoPanic(t, "Compile bad", func() {
		s, err := rt.Compile("c.js", "(")
		wantErr("compile", err)
		_, err = s.Run()
		wantErr("run nil script", err)
	})

	// promises / jobs / modules
	reviewNoPanic(t, "PromiseState", func() { rt.PromiseState(nil); rt.PromiseState(plain) })
	reviewNoPanic(t, "NewPromise", func() {
		p, res, rej := rt.NewPromise()
		res(p.Value())
		res(zero)
		rej(nilObj.Value())
		rt.RunJobs()
	})
	reviewNoPanic(t, "EnqueueJob nil", func() { rt.EnqueueJob(nil); rt.RunJobs(); _ = rt.RunJobsErr() })
	reviewNoPanic(t, "EnqueueJob panic", func() { rt.EnqueueJob(func() { panic("job") }); _ = rt.RunJobsErr() })
	reviewNoPanic(t, "modules", func() {
		rt.SetModuleHost(nil)
		_, err := rt.ImportModule("x", "")
		wantErr("ImportModule", err)
		rt.ModuleNamespace("nope")
		_, err = rt.RunModule("m.js", `import "y"; export default 1`)
		wantErr("RunModule", err)
		rt.RunScript("i.js", `import("z").catch(() => {})`)
		rt.RunJobs()
	})
	reviewNoPanic(t, "setters", func() {
		rt.SetNow(nil)
		rt.SetTimeZone(nil)
		rt.SetUnhandledRejectionHandler(nil)
		rt.SetMaxCallDepth(-1)
		rt.SetMemoryLimit(-1)
		rt.SetTimeLimit(-1)
		rt.SetRegExpStepLimit(-1)
		rt.RunScript("d.js", `Date.now(); new Date().toString(); Promise.reject(1); /a+/.test("aaa"); (function f() { f() })`)
		rt.RunJobs()
		rt.SetMemoryLimit(DefaultMemoryLimit)
		rt.SetTimeLimit(2 * time.Second)
	})
	reviewNoPanic(t, "keys", func() {
		plain.SetKey(rt, SymKey(nil), Number(1))
		plain.GetKey(rt, PropertyKey{})
		plain.SetKey(rt, StrKeyUTF16(nil), Number(1))
		_ = SymKey(nil).String()
		_ = PropertyKey{}.GoString()
		PropertyKey{}.Index()
		var ns *Symbol
		_ = ns.Description()
		_ = ns.String()
		_ = NewSymbol("").String()
	})
	reviewNoPanic(t, "nil error receivers", func() {
		var e *Exception
		var s *SyntaxError
		var ie *InterruptedError
		_ = IsInterrupted(nil)
		_, _, _ = e, s, ie
	})
	// the runtime still works
	v, err := rt.RunScript("ok.js", `1 + 1`)
	if err != nil || v.Float() != 2 {
		t.Fatalf("runtime unusable after misuse: %v %v", v, err)
	}
}

// reviewWorkload exercises most shared-looking machinery: interned strings,
// well-known symbols, the symbol registry, regexps (literal and dynamic),
// collation, case mapping, shapes, JSON, Date, BigInt, typed arrays,
// proxies, generators and promise jobs.
const reviewWorkload = `
var out = [];
for (var round = 0; round < 40; round++) {
  var o = {a: 1, b: "x", c: [1, 2, 3], ["k" + round]: round};
  out.push(JSON.stringify(o), Object.keys(o).join(), String(round), (round + 0.5).toFixed(2));
  out.push("a,b;c".split(/[,;]/).join("|"), "Hello".replace(/l+/g, m => m.toUpperCase()), /(\d+)-(?<n>\w)/u.exec("12-a").groups.n);
  out.push(new RegExp("x{" + (round % 3) + "}y", "i").test("XXY"), "ß".toUpperCase(), "ÀB".toLowerCase(), "e\u0301".normalize("NFC").length);
  out.push(["b", "a", "ä", "z"].sort((x, y) => x.localeCompare(y)).join(""), [3, 1, 2].sort().join(""), "a".localeCompare("b"));
  out.push(Symbol.for("shared") === Symbol.for("shared"), Symbol.iterator.toString(), Symbol("d").description, typeof Symbol.keyFor(Symbol.for("k" + round)));
  out.push((2n ** 64n + BigInt(round)).toString(16), new Uint8Array([1, 2, 3]).map(x => x * 2).join(), new Float64Array(4).fill(1.5).reduce((a, b) => a + b));
  out.push(new Date(86400000 * round).toISOString(), new Date(2020, 1, round % 28 + 1).getDay(), Date.UTC(2000, 0, 1));
  var p = new Proxy({}, {get: (t, k) => typeof k === "string" ? k.length : 0});
  out.push(p.hello, [...(function* () { yield 1; yield* [2, 3]; })()].join(""), new Map([[1, 2]]).get(1), [...new Set("aab")].join(""));
  out.push(encodeURIComponent("é/ü"), escape("ü"), parseInt("ff", 16), (255).toString(2), Math.max(...[1, 2, 3]), [1, [2, [3]]].flat(Infinity).length);
  out.push("" + [1, 2] + {} + null + undefined + true + NaN, typeof null, typeof undefined, typeof function () {}, 1 + "1", [,1].length, "abc"[1], "abc".at(-1));
  class A { #x = round; get x() { return this.#x } static s = "st" } out.push(new A().x, A.s, new A() instanceof A);
  Promise.resolve(round).then(v => out.push("job" + v));
  (async () => { await null; out.push("async" + round) })();
  out.push(String(undefined).charCodeAt(1), (typeof round)[0], String(round % 10).charCodeAt(0), "abc"[round % 3].charCodeAt(0), [...String(null)].length, /n/.test(typeof 1), String(true).at(-1), String(NaN).codePointAt(0), ("" + {}).charAt(8));
  out.push(Symbol.iterator.description.charCodeAt(7), Symbol.asyncIterator.description.at(0), (typeof "")[1], (typeof Symbol())[2], (typeof 1n)[3], (typeof (() => 1))[4], (typeof {})[5], (typeof true)[6], "".padEnd(2, String(false)));
  out.push(new RegExp(String(undefined)).test("x"), new RegExp(String(round % 10)).test("1"), new RegExp(typeof round).source, new RegExp(String(null), String(NaN)[9] || "g").flags, RegExp(String(true)).exec("true")[0]);
  out.push("x".split(String(false)).length, String(true).normalize("NFD"), String(null).localeCompare("a"), escape(String(undefined)), encodeURIComponent(typeof {}), JSON.stringify(typeof ""), String(round % 7).padStart(3, String(round % 5)));
  try { null.x } catch (e) { out.push(e instanceof TypeError, e.message.length > 0, String(e.stack).length > 0) }
  out.push(eval("1 + " + round), new Function("a", "return a * 2")(round), (() => { try { return JSON.parse("{bad") } catch (e) { return e.name } })());
}
out.length`

// Several runtimes run in parallel goroutines while other goroutines
// interrupt them. Run with the race detector:
//
//	CGO_ENABLED=1 go test -race ./js/ -run Review
func TestReviewParallelRuntimesAndInterrupt(t *testing.T) {
	const workers = 8
	// The reference result is computed after the workers have finished: a
	// run before them would fill every lazily computed cache of the shared
	// strings on one goroutine and hide races between the workers.
	results := make(chan string, workers*6)
	done := make(chan error, workers)
	for w := 0; w < workers; w++ {
		go func(w int) {
			for iter := 0; iter < 6; iter++ {
				rt := New()
				rt.SetTimeLimit(20 * time.Second)
				rt.SetMemoryLimit(1 << 30)
				if _, err := rt.RunScript("w.js", reviewWorkload); err != nil {
					done <- fmt.Errorf("worker %d: %v", w, err)
					return
				}
				rt.RunJobs()
				r, err := rt.RunScript("r.js", `out.join("\n")`)
				if err != nil {
					done <- fmt.Errorf("worker %d: %v", w, err)
					return
				}
				results <- r.StringValue()
				// now interrupt an endless script from another goroutine,
				// repeatedly, while it runs
				stop := make(chan struct{})
				exited := make(chan struct{})
				go func() {
					defer close(exited)
					time.Sleep(time.Duration(5+w) * time.Millisecond)
					for i := 0; ; i++ {
						rt.Interrupt(fmt.Sprintf("stop %d", i))
						select {
						case <-stop:
							return
						case <-time.After(time.Millisecond):
						}
					}
				}()
				_, err = rt.RunScript("loop.js", `var n = 0; for (;;) { n++; "x".repeat(10).split("").map(c => c.charCodeAt(0)); /a+/.test("aaa") }`)
				close(stop)
				// (an Interrupt racing with close(stop) must not land
				// after ClearInterrupt below)
				<-exited
				if !isInterrupted(err) {
					done <- fmt.Errorf("worker %d: want InterruptedError, got %v", w, err)
					return
				}
				// the interrupt is cleared once the entry returns
				rt.ClearInterrupt()
				// (under load the first Interrupt can land before loop.js
				// assigned n: only a usable runtime is required then)
				if v, err := rt.RunScript("after.js", `typeof n !== "number" || n >= 0`); err != nil || !v.BoolValue() {
					done <- fmt.Errorf("worker %d: runtime unusable after interrupt: %v", w, err)
					return
				}
			}
			done <- nil
		}(w)
	}
	for w := 0; w < workers; w++ {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(120 * time.Second):
			t.Fatal("parallel runtimes did not finish (deadlock?)")
		}
	}
	rt := New()
	v, err := rt.RunScript("w.js", reviewWorkload)
	if err != nil || v.Float() < 100 {
		t.Fatalf("workload failed: %v %v", v, err)
	}
	rt.RunJobs()
	r, _ := rt.RunScript("r.js", `out.join("\n")`)
	want := r.StringValue()
	close(results)
	for got := range results {
		if got != want {
			t.Fatal("a runtime running in parallel with others computed a different result than one running alone")
		}
	}
}

// ---------------------------------------------------------------------------
// Attack tables. Every case runs in a fresh runtime with a time limit and a
// memory limit; the process must survive, the script must stop promptly and
// no Go panic may surface (not even one recovered into "internal error").

// reviewCase is one hostile script. setup runs first, without limits; src is
// the attack. want is "interrupt" (the script must be terminated by a
// limit), "ok" (it must complete; res, if set, is the expected result),
// "any" (it only has to stop in time), or a substring of the expected error.
type reviewCase struct {
	name, setup, src, want, res string
}

// reviewStackBudget is the Go stack size the recursion attacks must fit in.
const reviewStackBudget = 64 << 20

func reviewSlack() time.Duration {
	if reviewRace {
		return 30 * time.Second
	}
	return 1500 * time.Millisecond
}

// reviewAttack runs c under the limits and checks the outcome.
func reviewAttack(t *testing.T, c reviewCase, timeLimit time.Duration, memLimit int64) {
	t.Helper()
	reviewAttackResult(t, c, timeLimit, memLimit)
}

// reviewAttackResult is reviewAttack returning the runtime and the outcome:
// the result converted to a string, or the error.
func reviewAttackResult(t *testing.T, c reviewCase, timeLimit time.Duration, memLimit int64) (*Runtime, string, error) {
	t.Helper()
	rt := New()
	rt.SetMemoryLimit(0) // the setup runs without limits
	if c.setup != "" {
		if _, err := rt.RunScript("setup.js", c.setup); err != nil {
			t.Fatalf("setup failed: %v", err)
		}
	}
	rt.SetTimeLimit(timeLimit)
	rt.SetMemoryLimit(memLimit) // 0: none
	type result struct {
		s   string
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		v, err := rt.RunScript("attack.js", c.src)
		if err == nil {
			err = rt.RunJobsErr()
		}
		s := ""
		if err == nil {
			s, err = rt.ToString(v)
		}
		done <- result{s, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(timeLimit + reviewSlack()):
		rt.Interrupt("test watchdog")
		select {
		case <-done:
			t.Fatalf("hang: still running %v after a %v time limit (only stopped by a later Interrupt)", time.Since(start), timeLimit)
		case <-time.After(60 * time.Second):
			t.Fatalf("hang: ignores the %v time limit and Interrupt", timeLimit)
		}
	}
	if r.err != nil && strings.Contains(r.err.Error(), "internal error") {
		t.Fatalf("recovered Go panic: %v", r.err)
	}
	switch c.want {
	case "any":
	case "interrupt":
		if !isInterrupted(r.err) {
			t.Errorf("want termination by a limit, got result %q, error %v", r.s, r.err)
		}
	case "ok":
		if r.err != nil {
			t.Errorf("unexpected error: %v", r.err)
		} else if c.res != "" && r.s != c.res {
			t.Errorf("result = %q, want %q", r.s, c.res)
		}
	default:
		if r.err == nil || !strings.Contains(r.err.Error(), c.want) {
			t.Errorf("want error containing %q, got result %q, error %v", c.want, r.s, r.err)
		}
	}
	// the runtime must stay usable
	rt.SetTimeLimit(0)
	rt.SetMemoryLimit(0)
	rt.ClearInterrupt()
	if v, err := rt.RunScript("after.js", `[1, 2, 3].map(x => x * 2).join("") + "abc".toUpperCase()`); err != nil || v.StringValue() != "246ABC" {
		t.Errorf("runtime unusable after the attack: %v %v", v, err)
	}
	return rt, r.s, r.err
}

const reviewSparse = `var a = []; a.length = 2**32 - 1; a[5] = 1;`

// Loops inside natives that used to run without an interrupt check, or with
// one that was never reached.
func TestReviewInterruptLatency(t *testing.T) {
	cases := []reviewCase{
		// sparse arrays of length 2^32-1: 4 billion iterations of hole lookups
		{"sparse forEach", reviewSparse, `a.forEach(function () {})`, "interrupt", ""},
		{"sparse map", reviewSparse, `a.map(x => x)`, "interrupt", ""},
		{"sparse filter", reviewSparse, `a.filter(x => 1)`, "interrupt", ""},
		{"sparse some", reviewSparse, `a.some(x => 0)`, "interrupt", ""},
		{"sparse every", reviewSparse, `a.every(x => 1)`, "interrupt", ""},
		{"sparse reduce", reviewSparse, `a.reduce((x, y) => x, 0)`, "interrupt", ""},
		{"sparse reduceRight", reviewSparse, `a.reduceRight((x, y) => x, 0)`, "interrupt", ""},
		{"sparse flat", reviewSparse, `a.flat()`, "interrupt", ""},
		{"sparse flatMap", reviewSparse, `a.flatMap(x => x)`, "interrupt", ""},
		{"sparse sort", reviewSparse, `a.sort()`, "any", ""},
		{"sparse toSorted", reviewSparse, `a.toSorted()`, "any", ""},
		{"sparse splice", reviewSparse, `a.splice(0, 2**32 - 1)`, "any", ""},
		{"sparse toSpliced", reviewSparse, `a.toSpliced(0, 1)`, "any", ""},
		{"sparse with", reviewSparse, `a.with(0, 1)`, "any", ""},
		{"sparse spread", reviewSparse, `[...a]`, "Invalid array length", ""},
		{"sparse spread call", reviewSparse, `Math.max(...a)`, "Invalid array length", ""},
		{"sparse apply", reviewSparse, `Math.max.apply(null, a)`, "Too many arguments", ""},
		{"sparse concat", reviewSparse, `[].concat(a, a)`, "any", ""},
		{"sparse JSON", reviewSparse, `JSON.stringify(a)`, "any", ""},
		{"sparse keys", reviewSparse, `for (;;) { Object.keys(a); Reflect.ownKeys(a) }`, "interrupt", ""},
		{"sparse reverse", reviewSparse, `a.reverse()`, "interrupt", ""},
		{"holes then flat", `var b = new Array(2**27 - 1); b[2**27 - 2] = 1;`, `b.flat().length`, "any", ""},
		{"concat spreadable array-like", ``, `[].concat({length: 2**53 - 1, [Symbol.isConcatSpreadable]: true})`, "interrupt", ""},
		{"arraylike from", ``, `Array.from({length: 2**32 - 1})`, "any", ""},
		{"arraylike sort", ``, `[].sort.call({length: 2**32 - 1})`, "any", ""},

		// own-key enumeration of huge exotic objects
		{"keys of String", `var s = new String("x".repeat(2**27));`, `Object.keys(s).length`, "Too many properties", ""},
		{"for-in String", `var s = new String("x".repeat(2**27));`, `for (var k in s) {}`, "Too many properties", ""},
		{"entries of String", `var s = "x".repeat(2**27);`, `Object.entries(s)`, "Too many properties", ""},
		{"assign String", `var s = "x".repeat(2**27);`, `Object.assign({}, s)`, "Too many properties", ""},
		{"spread String props", `var s = "x".repeat(2**27);`, `({...s})`, "Too many properties", ""},
		{"keys of TypedArray", `var ta = new Uint8Array(2**28);`, `Object.keys(ta)`, "Too many properties", ""},
		{"for-in TypedArray", `var ta = new Uint8Array(2**28);`, `for (var k in ta) {}`, "Too many properties", ""},
		{"freeze TypedArray", `var ta = new Uint8Array(2**28);`, `Object.freeze(ta)`, "any", ""},
		{"descriptors TypedArray", `var ta = new Uint8Array(2**26);`, `Object.getOwnPropertyDescriptors(ta)`, "any", ""},

		// string natives over 2^27..2^28 code units
		{"split", `var s = "x".repeat(2**27);`, `s.split("x")`, "any", ""},
		{"split empty", `var s = "x".repeat(2**27);`, `s.split("")`, "any", ""},
		{"split regexp", `var s = "x,".repeat(2**26);`, `s.split(/,/)`, "any", ""},
		{"normalize", `var s = "é".repeat(2**26);`, `s.normalize("NFD")`, "any", ""},
		{"normalize NFKC", `var s = "ﬁ".repeat(2**26);`, `s.normalize("NFKC")`, "any", ""},
		{"toUpperCase", `var s = "aß".repeat(2**26);`, `s.toUpperCase()`, "any", ""},
		{"toLowerCase", `var s = "AΣ".repeat(2**26);`, `s.toLowerCase()`, "any", ""},
		{"toLocaleUpperCase", `var s = "i".repeat(2**27);`, `s.toLocaleUpperCase("tr")`, "any", ""},
		{"localeCompare", `var s = "a".repeat(2**27), u = "a".repeat(2**27 - 1) + "b";`, `s.localeCompare(u)`, "any", ""},
		{"localeCompare loop", `var s = "é".repeat(2**22), u = "é".repeat(2**22) + "x";`, `for (;;) s.localeCompare(u)`, "interrupt", ""},
		{"String.raw", ``, `String.raw({raw: {length: 2**32}})`, "interrupt", ""},
		{"escape", `var s = "é".repeat(2**26);`, `escape(s)`, "any", ""},
		{"unescape", `var s = "%u00e9".repeat(2**24);`, `unescape(s)`, "any", ""},
		{"encodeURIComponent", `var s = "é".repeat(2**26);`, `encodeURIComponent(s)`, "any", ""},
		{"decodeURIComponent", `var s = "%C3%A9".repeat(2**24);`, `decodeURIComponent(s)`, "any", ""},
		{"JSON quote", `var s = "\u0001".repeat(2**26);`, `JSON.stringify(s)`, "any", ""},
		{"JSON quote key", `var o = {["\u0001".repeat(2**26)]: 1};`, `JSON.stringify(o)`, "any", ""},
		{"parseInt radix 36", `var s = "z".repeat(2**22);`, `parseInt(s, 36)`, "ok", "Infinity"},
		{"Number hex", `var s = "0x" + "f".repeat(2**22);`, `Number(s)`, "ok", "Infinity"},

		// regular expressions
		{"regexp star long input", `var s = "a".repeat(2**27);`, `/a*b/.test(s)`, "any", ""},
		{"regexp lazy long input", `var s = "a".repeat(2**27);`, `/^a*?b/.test(s)`, "any", ""},
		{"regexp class long input", `var s = "ab".repeat(2**26);`, `/[^c]*c/.exec(s)`, "any", ""},
		{"regexp huge pattern", `var s = "(a|b)".repeat(1e7);`, `new RegExp(s)`, "Regular expression too large", ""},
		{"regexp huge literal", `var s = "/" + "a".repeat(5e7) + "/";`, `eval(s)`, "Regular expression too large", ""},

		{"regexp many named groups", `var p = []; for (var i = 0; i < 100000; i++) p.push("(?<n" + i + ">a)"); var s = p.join("");`, `new RegExp(s)`, "Regular expression too large", ""},
		{"regexp named groups", `var p = []; for (var i = 0; i < 20000; i++) p.push("(?<n" + i + ">a)"); var s = p.join("");`, `Object.keys(new RegExp(s).exec("a".repeat(20000)).groups).length`, "ok", "20000"},
		{"regexp duplicate names", `var s = new Array(30000).fill("(?<a>x)").join("|");`, `new RegExp(s)`, "Duplicate capture group name", ""},
		{"regexp duplicate names allowed", `var s = new Array(1000).fill("(?<a>x)").join("|") + "|" + "\\k<a>".repeat(20000);`, `new RegExp(s).exec("x").groups.a`, "ok", "x"},
		{"regexp named references", `var s = "(?<a>x)" + "\\k<a>".repeat(50000);`, `new RegExp(s).test("x")`, "ok", "false"},
		{"regexp too many groups", `var s = "()".repeat(70000);`, `new RegExp(s)`, "Too many capturing groups", ""},

		// parser, analyzer and compiler on huge sources
		{"eval huge source", `var s = "x = 1;".repeat(8e6);`, `(0, eval)(s)`, "interrupt", ""},
		{"Function huge source", `var s = "x = 1;".repeat(8e6);`, `new Function(s)`, "interrupt", ""},
		{"eval huge expression", `var s = "[" + "1,".repeat(2e7) + "]";`, `eval(s)`, "interrupt", ""},
		{"eval many global vars", `var p = []; for (var i = 0; i < 400000; i++) p.push("var v" + i + " = 1;"); var s = p.join("");`, `(0, eval)(s)`, "any", ""},
		{"eval many global functions", `var p = []; for (var i = 0; i < 400000; i++) p.push("function f" + i + "() {}"); var s = p.join("");`, `(0, eval)(s)`, "any", ""},
		{"eval many global lets", `var p = []; for (var i = 0; i < 400000; i++) p.push("let l" + i + " = 1;"); var s = p.join("");`, `(0, eval)(s)`, "any", ""},
		{"eval many locals", `var p = []; for (var i = 0; i < 400000; i++) p.push("var v" + i + " = 1;"); var s = "(function () {" + p.join("") + "})";`, `(0, eval)(s)`, "any", ""},

		// BigInt: values, parsing and literals are bounded at 2^20 bits
		{"BigInt shift growth", ``, `var x = 1n; for (var i = 0; i < 4096; i++) { try { x = x << 524288n } catch (e) {} } x.toString().length < 400000`, "ok", "true"},
		{"BigInt shift direct", ``, `1n << 1048577n`, "Maximum BigInt size exceeded", ""},
		{"BigInt parse", `var s = "9".repeat(4e6);`, `BigInt(s)`, "Maximum BigInt size exceeded", ""},
		{"BigInt parse hex", `var s = "0x" + "f".repeat(4e6);`, `BigInt(s)`, "Maximum BigInt size exceeded", ""},
		{"BigInt literal", `var s = "9".repeat(4e6) + "n";`, `eval(s)`, "BigInt literal too large", ""},
		{"BigInt pow", ``, `2n ** (2n ** 40n)`, "Maximum BigInt size exceeded", ""},
		{"BigInt mul loop", ``, `var x = 3n; for (;;) { try { x = x * x } catch (e) { x = 3n } }`, "interrupt", ""},

		// typed arrays
		{"typed with", `var ta = new Uint8Array(2**28);`, `for (;;) ta.with(0, 1)`, "any", ""},
		{"typed toReversed", `var ta = new Uint8Array(2**28);`, `for (;;) ta.toReversed()`, "any", ""},
		{"typed join", `var ta = new Uint8Array(2**27);`, `ta.join()`, "any", ""},
		{"typed sort", `var ta = new Float64Array(2**25); for (var i = 0; i < ta.length; i += 4096) ta[i] = -i;`, `ta.sort()`, "any", ""},
		{"typed set", `var ta = new Float64Array(2**26), tb = new Uint8Array(2**26);`, `for (;;) { ta.set(tb); tb.set(ta) }`, "interrupt", ""},
		{"typed fill", `var ta = new Uint8Array(2**28);`, `for (;;) ta.fill(1)`, "interrupt", ""},

		// script running inside natives and promise jobs
		{"getter loop in join", ``, `var a = [1]; Object.defineProperty(a, 0, {get() { for (;;) {} }}); a.join()`, "interrupt", ""},
		{"ownKeys trap loop", ``, `Object.keys(new Proxy({}, {ownKeys() { for (;;) {} }}))`, "interrupt", ""},
		{"finally loop", ``, `function f() { try { return 1 } finally { for (;;) {} } } f()`, "interrupt", ""},
		{"finally recursion", ``, `function f() { try { f() } finally { f() } } f()`, "interrupt", ""},
		{"job loop", ``, `function p() { Promise.resolve().then(p) } p(); 1`, "interrupt", ""},
		{"job never settles", ``, `(async () => { for (;;) await null })(); 1`, "interrupt", ""},
		{"thenable ping-pong", ``, `var t = {then(a) { a(u) }}, u = {then(a) { a(t) }}; Promise.resolve(t); 1`, "interrupt", ""},
		{"async generator queue", ``, `async function* g() { await new Promise(() => {}) } var it = g(); for (;;) it.next()`, "interrupt", ""},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			limit := 100 * time.Millisecond
			if c.want == "ok" {
				// must finish by itself, and quickly: these used to hang
				limit = 3*time.Second + reviewSlack()
			}
			reviewAttack(t, c, limit, 512<<20)
		})
	}
}

// Re-entrancy and invariant attacks: script that runs in the middle of a
// native (valueOf, getters, comparators, species constructors, proxy traps)
// and pulls the rug out by shrinking arrays, detaching or resizing buffers,
// revoking proxies or lying about descriptors. None may panic (a recovered
// panic surfaces as "internal error"). The expected values were checked
// against another engine; kind "any" marks cases where only survival is
// asserted (no reference result, or a known conformance difference).
func TestReviewReentrancy(t *testing.T) {
	cases := []struct{ name, src, kind, want string }{
		{"splice shrink in valueOf", "var a = new Array(1000).fill(7); var r = a.splice(0, {valueOf() { a.length = 0; return 1000 }}); r.length + \":\" + a.length", "res", "1000:0"},
		{"splice shrink in start", "var a = new Array(1000).fill(7); var r = a.splice({valueOf() { a.length = 3; return 0 }}, 10, 1, 2); r.length + \":\" + a.join()", "res", "10:1,2,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,"},
		{"splice grow in valueOf", "var a = [1, 2, 3]; var r = a.splice(1, {valueOf() { for (var i = 0; i < 5000; i++) a.push(i); return 1 }}, 9); r.join() + \":\" + a.length", "res", "2:3"},
		{"splice self in valueOf", "var a = new Array(2000).fill(1); var r = a.splice(0, {valueOf() { a.splice(0, 1990); return 2000 }}); r.length + \":\" + a.length", "res", "2000:0"},
		{"slice shrink in end", "var a = new Array(1000).fill(7); var r = a.slice(0, {valueOf() { a.length = 2; return 1000 }}); r.length + \":\" + (0 in r) + (2 in r) + (999 in r)", "res", "1000:truefalsefalse"},
		{"slice shrink in start", "var a = new Array(1000).fill(7); var r = a.slice({valueOf() { a.length = 0; return 5 }}); r.length + \":\" + a.length", "res", "995:0"},
		{"fill shrink in value", "var a = new Array(100).fill(0); a.fill(1, 0, {valueOf() { a.length = 5; return 50 }}); a.length + \":\" + a[49] + \":\" + a[5]", "any", ""},
		{"copyWithin shrink", "var a = new Array(100).fill(0).map((x, i) => i); a.copyWithin(0, 50, {valueOf() { a.length = 10; return 100 }}); a.length + \":\" + a[0] + \":\" + (60 in a)", "res", "10:undefined:false"},
		{"lastIndexOf shrink", "var a = new Array(100).fill(1); a.lastIndexOf(2, {valueOf() { a.length = 0; return 99 }})", "res", "-1"},
		{"indexOf shrink", "var a = new Array(100).fill(1); a.indexOf(1, {valueOf() { a.length = 0; return 50 }})", "res", "-1"},
		{"includes shrink", "var a = new Array(100).fill(1); a.includes(undefined, {valueOf() { a.length = 0; return 50 }})", "res", "true"},
		{"at shrink", "var a = new Array(100).fill(1); String(a.at({valueOf() { a.length = 0; return 50 }}))", "res", "undefined"},
		{"with shrink", "var a = new Array(100).fill(1); try { a.with({valueOf() { a.length = 0; return 50 }}, 2).length } catch (e) { e.name }", "res", "100"},
		{"toSpliced shrink", "var a = new Array(100).fill(1); var r = a.toSpliced(0, {valueOf() { a.length = 0; return 50 }}); r.length + \":\" + String(r[0])", "res", "50:undefined"},
		{"join shrink in toString", "var a = [1, {toString() { a.length = 1; return \"x\" }}, 3, 4]; a.join()", "res", "1,x,,"},
		{"join grow in toString", "var a = [{toString() { for (var i = 0; i < 1e4; i++) a.push(i); return \"x\" }}, 2]; a.join()", "res", "x,2"},
		{"sort comparator shrink", "var a = new Array(200).fill(0).map((x, i) => 200 - i); a.sort((x, y) => { a.length = 0; return x - y }); a.length + \":\" + a[0] + \":\" + a[199]", "res", "200:1:200"},
		{"sort comparator grow", "var a = [3, 2, 1]; a.sort((x, y) => { a.push(9); return x - y }); a.slice(0, 3).join() + \":\" + (a.length > 3)", "res", "1,2,3:true"},
		{"sort toString shrink", "var n = 0; var a = [{toString() { a.length = 0; return \"b\" }}, \"a\", \"c\"]; a.sort(); a.length + \":\" + String(a[0])", "res", "3:a"},
		{"sort getter array-like", "var o = {length: 3, get 0() { delete this[1]; return 3 }, 1: 2, 2: 1}; [].sort.call(o); typeof o[0]", "throw", "TypeError"},
		{"forEach shrink", "var a = new Array(100).fill(1); var n = 0; a.forEach(() => { n++; a.length = 0 }); n", "res", "1"},
		{"map shrink", "var a = new Array(100).fill(1); var r = a.map((x, i) => { a.length = 1; return i }); r.length + \":\" + (1 in r)", "res", "100:false"},
		{"map pop", "var a = new Array(100).fill(1); var r = a.map((x, i) => { a.pop(); return i }); r.length + \":\" + (50 in r) + (49 in r)", "res", "100:falsetrue"},
		{"filter grow", "var a = [1, 2, 3]; a.filter(x => { a.push(x); return true }).join()", "res", "1,2,3"},
		{"reduce shrink", "var a = new Array(100).fill(1); a.reduce((s, x) => { a.length = 2; return s + x }, 0)", "res", "2"},
		{"reduceRight shrink", "var a = new Array(100).fill(1); a.reduceRight((s, x) => { a.length = 2; return s + x }, 0)", "res", "3"},
		{"find shrink", "var a = new Array(100).fill(1); var n = 0; a.find(x => { a.length = 0; n++; return false }); n", "res", "100"},
		{"findLast shrink", "var a = new Array(100).fill(1); var n = 0; a.findLast(x => { a.length = 0; n++; return false }); n", "res", "100"},
		{"every length define", "var a = new Array(100).fill(1); var n = 0; a.every(() => { Object.defineProperty(a, \"length\", {value: 3}); n++; return true }); n", "res", "3"},
		{"for-of shrink", "var a = new Array(100).fill(1); var n = 0; for (var x of a) { a.length = 3; n++ } n", "res", "3"},
		{"for-of grow", "var a = [1]; var n = 0; for (var x of a) { if (n++ < 1000) a.push(1) } n", "res", "1001"},
		{"spread during iteration", "var a = [1, 2, 3]; a[Symbol.iterator] = function* () { a.length = 0; yield 1; a.push(5); yield 2 }; [...a].join() + \":\" + a.join()", "res", "1,2:5"},
		{"destructure shrink", "var a = [1, 2, 3, 4]; var [x, , ...r] = {[Symbol.iterator]() { var i = 0; return {next() { a.length = 0; return {done: i > 3, value: i++} }} }}; x + \":\" + r.join()", "res", "0:2,3"},
		{"flat getter shrink", "var a = [1, [2, 3], 4, 5]; Object.defineProperty(a, 1, {get() { a.length = 2; return [8, 9] }}); a.flat().join()", "res", "1,8,9"},
		{"concat spreadable shrink", "var a = [1, 2, 3, 4]; var b = [5, 6, 7]; Object.defineProperty(b, 0, {get() { b.length = 1; return 5 }}); a.concat(b).length", "res", "7"},
		{"concat species proxy", "class A extends Array { static get [Symbol.species]() { return function (n) { return leak = new Proxy([], {defineProperty(t, k, d) { if (k === \"1\") t.length = 0; return Reflect.defineProperty(t, k, d) }}) } } } var leak; var a = new A(1, 2, 3); a.concat([4, 5]).length", "res", "5"},
		{"concat proto getter", "var r = []; var a = [1, , 3]; Object.defineProperty(Array.prototype, 1, {get() { a.length = 0; return \"g\" }, configurable: true}); var c = a.concat([4]); delete Array.prototype[1]; c.length + \":\" + c[1] + \":\" + (2 in c)", "res", "4:g:false"},
		{"concat species shrink result", "var res; class A extends Array { static get [Symbol.species]() { return function () { return res = [] } } } var a = new A(1, 2, 3); var b = [7, , 9]; Object.defineProperty(Array.prototype, 1, {get() { res.length = 0; return \"g\" }, configurable: true}); var c = a.concat(b); delete Array.prototype[1]; c.length + \":\" + JSON.stringify(c)", "res", "6:[null,null,null,null,\"g\",9]"},
		{"map species shrink", "class A extends Array { static get [Symbol.species]() { return function (n) { return [] } } } var a = new A(1, 2, 3); var r = a.map(x => x * 2); r.length + \":\" + r.join()", "res", "3:2,4,6"},
		{"filter species frozen", "class A extends Array { static get [Symbol.species]() { return function () { return Object.freeze([]) } } } var a = new A(1, 2, 3); try { a.filter(x => 1) } catch (e) { e.name }", "res", "TypeError"},
		{"slice species typed", "class A extends Array { static get [Symbol.species]() { return function (n) { return new Uint8Array(1) } } } var a = new A(1, 2, 3); try { String(a.slice(0, 3)[0]) } catch (e) { e.name }", "res", "TypeError"},
		{"splice species nonarray", "class A extends Array { static get [Symbol.species]() { return function (n) { return {length: 0} } } } var a = new A(1, 2, 3); var r = a.splice(0, 2); JSON.stringify(r) + a.join()", "res", "{\"0\":1,\"1\":2,\"length\":2}3"},
		{"push frozen", "var a = Object.freeze([1]); try { a.push(2) } catch (e) { e.name + a.length }", "res", "TypeError1"},
		{"push length max", "var o = {length: 2 ** 53 - 1}; try { [].push.call(o, 1) } catch (e) { e.name + o.length }", "res", "TypeError9007199254740991"},
		{"unshift nonwritable length", "var a = [1, 2]; Object.defineProperty(a, \"length\", {writable: false}); try { a.unshift(0) } catch (e) { e.name + a.join() }", "res", "TypeError1,2"},
		{"pop in getter", "var a = [1, 2, 3]; Object.defineProperty(a, 2, {get() { a.length = 0; return 9 }, configurable: true}); String(a.pop()) + \":\" + a.length", "res", "9:2"},
		{"shift in getter", "var a = [1, 2, 3, 4]; Object.defineProperty(a, 1, {get() { a.length = 2; return 9 }, configurable: true}); a.shift() + \":\" + a.join()", "res", "1:9,,"},
		{"reverse in getter", "var a = [1, 2, 3, 4]; Object.defineProperty(a, 0, {get() { a.length = 2; return 9 }, set(v) {}, configurable: true}); a.reverse(); a.length", "res", "4"},
		{"length set in setter", "var a = [1, 2, 3]; Object.defineProperty(a, 5, {set(v) { a.length = 0 }, configurable: true}); a.fill(7); a.length", "res", "0"},
		{"defineProperty length during entries", "var a = [1, 2, 3, 4, 5]; var out = []; for (var [i, v] of a.entries()) { out.push(i); Object.defineProperty(a, \"length\", {value: 2}) } out.join()", "res", "0,1"},
		{"array length nonconfigurable elem", "var a = [1, 2, 3]; Object.defineProperty(a, 1, {value: 2, configurable: false}); a.length = 0; a.length", "res", "2"},
		{"array length valueOf twice", "var n = 0; var a = [1, 2, 3]; a.length = {valueOf() { n++; a.push(4); return 1 }}; n + \":\" + a.length", "res", "2:1"},
		{"array from iterator mutating", "var a = [1, 2, 3]; Array.from(a, (x, i) => { a.length = 1; return x }).join()", "res", "1"},
		{"JSON array shrink", "var a = [1, {toJSON() { a.length = 1; return 2 }}, 3]; JSON.stringify(a)", "res", "[1,2,null]"},
		{"JSON object delete", "var o = {a: 1, b: {toJSON() { delete o.c; return 2 }}, c: 3}; JSON.stringify(o)", "res", "{\"a\":1,\"b\":2}"},
		{"JSON reviver delete", "JSON.stringify(JSON.parse('[1,2,3,{\"a\":[4,5]}]', function (k, v) { if (k === \"0\") { this.length = 1 } return v }))", "res", "[1]"},
		{"JSON reviver replace holder", "JSON.stringify(JSON.parse('{\"a\":{\"b\":1,\"c\":2},\"d\":3}', function (k, v) { if (k === \"b\") { delete this.c; this.z = 9 } return v }))", "res", "{\"a\":{\"b\":1,\"z\":9},\"d\":3}"},
		{"typed fill detach", "var b = new ArrayBuffer(16); var t = new Uint8Array(b); try { t.fill({valueOf() { b.transfer(); return 1 }}) } catch (e) { e.name + t.length }", "any", ""},
		{"typed fill shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); t.fill(1, 0, {valueOf() { b.resize(4); return 16 }}); t.length + \":\" + t[3]", "res", "4:1"},
		{"typed set detach", "var b = new ArrayBuffer(16); var t = new Uint8Array(b); try { t.set([1, {valueOf() { b.transfer(); return 2 }}, 3]) } catch (e) { e.name } t.length", "any", ""},
		{"typed set shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); t.set([1, {valueOf() { b.resize(1); return 2 }}, 3]); t.length + \":\" + t[0]", "res", "1:1"},
		{"typed set offset detach", "var b = new ArrayBuffer(16); var t = new Uint8Array(b); try { t.set([1], {valueOf() { b.transfer(); return 1 }}) } catch (e) { e.name }", "res", "TypeError"},
		{"typed copyWithin shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); try { t.copyWithin(0, 8, {valueOf() { b.resize(4); return 16 }}); t.length } catch (e) { e.name }", "res", "4"},
		{"typed copyWithin detach", "var b = new ArrayBuffer(16); var t = new Uint8Array(b); try { t.copyWithin(0, {valueOf() { b.transfer(); return 1 }}) } catch (e) { e.name }", "res", "TypeError"},
		{"typed slice shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); var r = t.slice(0, {valueOf() { b.resize(4); return 16 }}); r.length + \":\" + r[15]", "res", "16:0"},
		{"typed slice detach", "var b = new ArrayBuffer(16); var t = new Uint8Array(b); try { t.slice(0, {valueOf() { b.transfer(); return 16 }}).length } catch (e) { e.name }", "res", "TypeError"},
		{"typed subarray shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); try { t.subarray(8, {valueOf() { b.resize(4); return 16 }}).length } catch (e) { e.name }", "res", "RangeError"},
		{"typed sort detach", "var b = new ArrayBuffer(64); var t = new Float64Array(b); t.set([3, 2, 1]); t.sort((x, y) => { b.transfer(); return x - y }); t.length", "throw", "TypeError"},
		{"typed sort shrink", "var b = new ArrayBuffer(64, {maxByteLength: 128}); var t = new Float64Array(b); t.set([5, 4, 3, 2, 1]); t.sort((x, y) => { b.resize(16); return x - y }); t.length + \":\" + t.join()", "res", "2:0,0"},
		{"typed map detach", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); try { t.map(x => { b.transfer(); return 1 }).join() } catch (e) { e.name }", "res", "TypeError"},
		{"typed map species short", "var t = new Uint8Array(8); t.constructor = {[Symbol.species]: function () { return new Uint8Array(2) }}; try { t.map(x => 1).length } catch (e) { e.name }", "res", "TypeError"},
		{"typed slice species short", "var t = new Uint8Array(8); t.constructor = {[Symbol.species]: function () { return new Uint8Array(2) }}; try { t.slice().length } catch (e) { e.name }", "res", "TypeError"},
		{"typed slice species same buffer", "var t = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8]); t.constructor = {[Symbol.species]: function (n) { return new Uint8Array(t.buffer, 2, n) }}; t.slice(0, 4).join() + \":\" + t.join()", "any", ""},
		{"typed slice species detaching", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); t.constructor = {[Symbol.species]: function (n) { b.transfer(); return new Uint8Array(n) }}; try { t.slice().length } catch (e) { e.name }", "res", "TypeError"},
		{"typed filter species detach", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); t.constructor = {[Symbol.species]: function (n) { return new Uint8Array(new ArrayBuffer(0)) }}; try { t.filter(x => 1).length } catch (e) { e.name }", "res", "TypeError"},
		{"typed indexOf shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); t.indexOf(0, {valueOf() { b.resize(0); return 4 }})", "res", "-1"},
		{"typed includes shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); t.includes(undefined, {valueOf() { b.resize(0); return 4 }})", "res", "true"},
		{"typed lastIndexOf shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); t.lastIndexOf(0, {valueOf() { b.resize(2); return 15 }})", "res", "1"},
		{"typed at shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); String(t.at({valueOf() { b.resize(2); return 15 }}))", "res", "undefined"},
		{"typed with shrink", "var b = new ArrayBuffer(16, {maxByteLength: 32}); var t = new Uint8Array(b); try { t.with(15, {valueOf() { b.resize(2); return 1 }}).length } catch (e) { e.name }", "res", "RangeError"},
		{"typed join shrink", "var b = new ArrayBuffer(4, {maxByteLength: 32}); var t = new Uint8Array(b); t.join({toString() { b.resize(1); return \"-\" }})", "res", "0---"},
		{"typed element set detach", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); t[1] = {valueOf() { b.transfer(); return 5 }}; t.length + \":\" + String(t[1])", "any", ""},
		{"typed ctor length detach", "var b = new ArrayBuffer(16); try { new Uint8Array(b, {valueOf() { b.transfer(); return 0 }}, 4).length } catch (e) { e.name }", "res", "TypeError"},
		{"typed from mapping detach", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); Uint8Array.from(t, x => { b.transfer(); return 1 }).length", "throw", "TypeError"},
		{"typed forEach growable", "var b = new ArrayBuffer(4, {maxByteLength: 4096}); var t = new Uint8Array(b); var n = 0; t.forEach(() => { n++; b.resize(4096) }); n", "res", "4"},
		{"typed iterator shrink", "var b = new ArrayBuffer(8, {maxByteLength: 16}); var t = new Uint8Array(b); var n = 0; for (var x of t) { n++; b.resize(2) } n", "res", "2"},
		{"typed iterator fixed oob", "var b = new ArrayBuffer(8, {maxByteLength: 16}); var t = new Uint8Array(b, 0, 8); var n = 0; try { for (var x of t) { n++; b.resize(2) } } catch (e) { n += e.name } n", "res", "1TypeError"},
		{"typed defineProperty detach", "var b = new ArrayBuffer(8); var t = new Uint8Array(b); try { Object.defineProperty(t, 0, {value: {valueOf() { b.transfer(); return 1 }}}) } catch (e) { e.name }", "any", ""},
		{"dataview detach", "var b = new ArrayBuffer(8); var d = new DataView(b); try { d.setInt32(0, {valueOf() { b.transfer(); return 1 }}) } catch (e) { e.name }", "res", "TypeError"},
		{"dataview shrink", "var b = new ArrayBuffer(8, {maxByteLength: 16}); var d = new DataView(b); try { d.setFloat64({valueOf() { b.resize(4); return 0 }}, 1) } catch (e) { e.name }", "res", "RangeError"},
		{"dataview get shrink", "var b = new ArrayBuffer(8, {maxByteLength: 16}); var d = new DataView(b); try { d.getFloat64({valueOf() { b.resize(4); return 0 }}) } catch (e) { e.name }", "res", "RangeError"},
		{"arraybuffer slice detach", "var b = new ArrayBuffer(8); try { b.slice(0, {valueOf() { b.transfer(); return 8 }}).byteLength } catch (e) { e.name }", "res", "TypeError"},
		{"arraybuffer slice shrink", "var b = new ArrayBuffer(8, {maxByteLength: 16}); try { b.slice(0, {valueOf() { b.resize(2); return 8 }}).byteLength } catch (e) { e.name }", "res", "8"},
		{"arraybuffer slice species", "var b = new ArrayBuffer(8); b.constructor = {[Symbol.species]: function (n) { return b }}; try { b.slice(0) } catch (e) { e.name }", "res", "TypeError"},
		{"arraybuffer slice species small", "var b = new ArrayBuffer(8); b.constructor = {[Symbol.species]: function (n) { return new ArrayBuffer(1) }}; try { b.slice(0) } catch (e) { e.name }", "res", "TypeError"},
		{"arraybuffer resize valueOf", "var b = new ArrayBuffer(8, {maxByteLength: 16}); try { b.resize({valueOf() { b.transfer(); return 4 }}) } catch (e) { e.name }", "res", "TypeError"},
		{"arraybuffer transfer valueOf", "var b = new ArrayBuffer(8); try { b.transfer({valueOf() { b.transfer(); return 4 }}) } catch (e) { e.name }", "res", "TypeError"},
		{"atomics detach", "var b = new ArrayBuffer(16); var t = new Int32Array(b); try { Atomics.store(t, 0, {valueOf() { b.transfer(); return 1 }}) } catch (e) { e.name }", "any", ""},
		{"string replace mutate regex", "var re = /a/g; var n = 0; \"aaaa\".replace(re, () => { re.lastIndex = 10; n++; return \"b\" }) + n", "res", "bbbb4"},
		{"string split species", "var re = /,/; re.constructor = {[Symbol.species]: function () { return {exec() { return null }, set lastIndex(v) {}, get lastIndex() { return 0 }} }}; \"a,b\".split(re).join(\"|\")", "res", "a,b"},
		{"regexp exec lastIndex valueOf", "var re = /a/g; re.lastIndex = {valueOf() { re.compile(\"b\", \"g\"); return 0 }}; String(re.exec(\"ab\"))", "res", "b"},
		{"regexp exec result odd", "var re = /a/g; var n = 0; re.exec = function () { return n++ < 2 ? {index: 2 ** 40, length: 2 ** 32, 0: \"x\".repeat(10)} : null }; try { \"aaa\".replace(re, \"$1$2$&\").length } catch (e) { e.name }", "any", ""},
		{"regexp match infinite empty", "var re = /a/g; var n = 0; re.exec = function () { return n++ < 1000 ? {0: \"\", index: 0} : null }; \"aaa\".match(re).length", "res", "1000"},
		{"regexp replace groups getter", "var re = /(?<x>a)/g; var o = RegExp.prototype.exec; re.exec = function (s) { var r = o.call(this, s); if (r) { r.groups = {get x() { re.lastIndex = 100; return \"G\" }}; r.index = -5; r.length = 2 ** 31 } return r }; try { \"aXa\".replace(re, \"[$<x>]\") } catch (e) { e.name }", "any", ""},
		{"proxy ownKeys duplicates", "try { Object.keys(new Proxy({}, {ownKeys() { return [\"a\", \"a\"] }})) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy ownKeys non-strings", "try { Object.keys(new Proxy({}, {ownKeys() { return [1, {}] }})) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy ownKeys huge", "try { Reflect.ownKeys(new Proxy({}, {ownKeys() { return {length: 2 ** 32} }})) } catch (e) { e.name }", "res", "RangeError"},
		{"proxy ownKeys missing nonconfigurable", "var t = {}; Object.defineProperty(t, \"a\", {value: 1}); try { Object.keys(new Proxy(t, {ownKeys() { return [] }})) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy gOPD lies", "var t = {}; try { Object.getOwnPropertyDescriptor(new Proxy(t, {getOwnPropertyDescriptor() { return {value: 1, configurable: false} }}), \"a\") } catch (e) { e.name }", "res", "TypeError"},
		{"proxy gOPD non-object", "try { Object.getOwnPropertyDescriptor(new Proxy({}, {getOwnPropertyDescriptor() { return 1 }}), \"a\") } catch (e) { e.name }", "res", "TypeError"},
		{"proxy get lies", "var t = {}; Object.defineProperty(t, \"a\", {value: 1}); try { new Proxy(t, {get() { return 2 }}).a } catch (e) { e.name }", "res", "TypeError"},
		{"proxy has lies", "var t = Object.preventExtensions({a: 1}); try { \"a\" in new Proxy(t, {has() { return false }}) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy getPrototypeOf lies", "var t = Object.preventExtensions({}); try { Object.getPrototypeOf(new Proxy(t, {getPrototypeOf() { return Array.prototype }})) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy isExtensible lies", "try { Object.isExtensible(new Proxy({}, {isExtensible() { return false }})) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy defineProperty lies", "try { Object.defineProperty(new Proxy({}, {defineProperty() { return true }}), \"a\", {value: 1, configurable: false}) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy deleteProperty lies", "var t = {}; Object.defineProperty(t, \"a\", {value: 1}); try { delete new Proxy(t, {deleteProperty() { return true }}).a } catch (e) { e.name }", "res", "TypeError"},
		{"proxy revoke in trap", "var r = Proxy.revocable({}, {get(t, k) { r.revoke(); return 1 }}); var x = r.proxy.a; try { r.proxy.a } catch (e) { x + e.name }", "res", "1TypeError"},
		{"proxy revoke in ownKeys", "var r = Proxy.revocable({a: 1}, {ownKeys(t) { r.revoke(); return [\"a\"] }}); try { Object.keys(r.proxy) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy revoke in apply args", "var r = Proxy.revocable(function () { return 7 }, {}); try { r.proxy({valueOf() { r.revoke() }}) } catch (e) { e.name }", "res", "7"},
		{"proxy array as proto", "var a = Object.create(new Proxy([], {})); a.push(1); a.length + \":\" + Array.isArray(a)", "res", "1:false"},
		{"proxy array isArray revoked", "var r = Proxy.revocable([], {}); r.revoke(); try { Array.isArray(r.proxy) } catch (e) { e.name }", "res", "TypeError"},
		{"proxy array length", "var p = new Proxy([1, 2, 3], {get(t, k) { return k === \"length\" ? 2 ** 32 + 5 : t[k] }}); [].slice.call(p, 0, 2).length + \":\" + [].indexOf.call(p, 3)", "res", "2:2"},
		{"proxy array concat lies", "var p = new Proxy([1, 2, 3], {get(t, k) { return k === \"length\" ? 5 : t[k] }, has(t, k) { return true }}); [].concat(p).length", "res", "5"},
		{"proxy proto cycle", "var a = {}, p = new Proxy(a, {}); try { Object.setPrototypeOf(a, p); \"x\" in a } catch (e) { e.name }", "res", "RangeError"},
		{"proxy proto cycle via trap", "var a = {}; var p = new Proxy({}, {getPrototypeOf() { return a }}); Object.setPrototypeOf(a, p); try { a instanceof Object } catch (e) { e.name }", "res", "RangeError"},
		{"proto cycle direct", "var a = {}, b = Object.create(a); try { Object.setPrototypeOf(a, b) } catch (e) { e.name }", "res", "TypeError"},
		{"proto cycle __proto__", "var a = {}, b = {__proto__: a}; try { a.__proto__ = b } catch (e) { e.name }", "res", "TypeError"},
		{"class ctor returns primitive", "class A { constructor() { return 1 } } class B extends A { constructor() { return 1 } } typeof new A + \":\" + (() => { try { new B } catch (e) { return e.name } })()", "res", "object:TypeError"},
		{"class ctor returns proxy", "class A { constructor() { return new Proxy({}, {}) } } class B extends A { #x = 1; static has(o) { return #x in o } } B.has(new B)", "res", "true"},
		{"class double super", "class A {} class B extends A { constructor() { super(); try { super() } catch (e) { this.e = e.name } } } new B().e", "res", "ReferenceError"},
		{"class this before super", "class A {} class B extends A { constructor() { try { this.x } catch (e) { super(); this.e = e.name } } } new B().e", "res", "ReferenceError"},
		{"class super after proto change", "class A { m() { return \"A\" } } class C { m() { return \"C\" } } class B extends A { m() { Object.setPrototypeOf(B.prototype, C.prototype); return super.m() } } new B().m()", "res", "C"},
		{"class extends changed", "function F() {} F.prototype = null; try { class B extends F {} } catch (e) { e.name }", "any", ""},
		{"class extends null", "class N extends null {} try { new N } catch (e) { e.name }", "res", "TypeError"},
		{"class field stamp twice", "class Base { constructor(o) { return o } } class S extends Base { #p = 1 } var o = {}; new S(o); try { new S(o) } catch (e) { e.name }", "res", "TypeError"},
		{"class private on proxy", "class A { #x = 1; static get(o) { return o.#x } } try { A.get(new Proxy(new A, {})) } catch (e) { e.name }", "res", "TypeError"},
		{"class ctor called", "class A {} try { A() } catch (e) { e.name }", "res", "TypeError"},
		{"class new.target reflect", "class A { constructor() { this.t = new.target === A } } String(Reflect.construct(A, [], Object).t) + \":\" + (() => { try { Reflect.construct(A, [], 1) } catch (e) { return e.name } })()", "res", "false:TypeError"},
		{"derived ctor arrow super", "class A { constructor() { this.a = 1 } } class B extends A { constructor() { var f = () => super(); f(); try { f() } catch (e) { this.e = e.name } } } new B().e", "res", "ReferenceError"},
		{"function length override", "function f(a, b) {} Object.defineProperty(f, \"length\", {value: 2 ** 40}); var g = f.bind(null); g.length + \":\" + typeof g", "res", "1099511627776:function"},
		{"bind chain", "var f = function () { return arguments.length }; for (var i = 0; i < 1000; i++) f = f.bind(null, i); f()", "res", "1000"},
		{"arguments mapped delete", "function f(a) { delete arguments[0]; arguments[0] = 5; a = 7; return arguments[0] + \":\" + a } f(1)", "res", "5:7"},
		{"arguments length change", "function f(a, b) { arguments.length = 2 ** 32; return [].slice.call(arguments, 0, 2).length } f(1)", "res", "2"},
		{"arguments callee strict", "(function () { \"use strict\"; try { return arguments.callee } catch (e) { return e.name } })()", "res", "TypeError"},
		{"generator running reentry", "var it; function* g() { try { it.next() } catch (e) { yield e.name } } it = g(); it.next().value", "res", "TypeError"},
		{"generator return in finally", "function* g() { try { yield 1 } finally { yield 2 } } var it = g(); it.next(); JSON.stringify([it.return(5), it.next(), it.next()])", "res", "[{\"value\":2,\"done\":false},{\"value\":5,\"done\":true},{\"done\":true}]"},
		{"generator throw closed", "function* g() { yield 1 } var it = g(); it.return(); try { it.throw(new TypeError(\"x\")) } catch (e) { e.name }", "res", "TypeError"},
		{"yield star broken iterator", "function* g() { yield* {[Symbol.iterator]() { return {next() { return 1 }} }} } try { g().next() } catch (e) { e.name }", "res", "TypeError"},
		{"yield star no throw method", "function* g() { yield* {[Symbol.iterator]() { return {next() { return {value: 1, done: false} }, return() { return {} }} }} } var it = g(); it.next(); try { it.throw(1) } catch (e) { e.name }", "res", "TypeError"},
		{"iterator close throws", "try { for (var x of {[Symbol.iterator]() { return {next() { return {value: 1} }, return() { throw new RangeError(\"r\") }} }}) { break } } catch (e) { e.name }", "res", "RangeError"},
		{"iterator close non-object", "try { for (var x of {[Symbol.iterator]() { return {next() { return {value: 1} }, return() { return 1 }} }}) { break } } catch (e) { e.name }", "res", "TypeError"},
		{"destructure iterator throws in close", "try { var [a] = {[Symbol.iterator]() { return {next() { return {value: 1} }, get return() { throw new SyntaxError(\"g\") }} }} } catch (e) { e.name }", "res", "SyntaxError"},
		{"map mutate during forEach", "var m = new Map([[1, 1], [2, 2], [3, 3]]); var n = 0; m.forEach((v, k) => { m.delete(k); if (n++ < 100) m.set(k + 10, 1) }); n + \":\" + m.size", "res", "103:0"},
		{"map clear during iteration", "var m = new Map([[1, 1], [2, 2]]); var out = []; for (var [k] of m) { out.push(k); if (k === 1) { m.clear(); m.set(5, 5); m.set(6, 6) } } out.join()", "res", "1,5,6"},
		{"set delete readd", "var s = new Set([1, 2, 3]); var out = []; for (var x of s) { out.push(x); if (out.length < 20) { s.delete(x); s.add(x) } } out.length", "res", "22"},
		{"set clear in iterator stored", "var s = new Set([1, 2, 3]); var it = s.values(); it.next(); s.clear(); s.add(9); JSON.stringify([it.next(), it.next()])", "res", "[{\"value\":9,\"done\":false},{\"done\":true}]"},
		{"map groupBy mutating", "var a = [1, 2, 3]; Map.groupBy(a, x => { if (a.length < 5000) a.push(x); return a.length > 50 ? \"b\" : \"a\" }).get(\"a\").length > 0", "any", ""},
		{"weakmap odd keys", "var w = new WeakMap; try { w.set(Symbol.for(\"x\"), 1) } catch (e) { e.name }", "res", "TypeError"},
		{"symbol conversions", "try { \"\" + Symbol() } catch (e) { e.name }", "res", "TypeError"},
		{"date valueOf reentry", "var d = new Date(0); d.setHours({valueOf() { d.setTime(NaN); return 1 }}); String(d.getTime())", "any", ""},
		{"date toJSON odd", "Date.prototype.toJSON.call({toISOString() { return 7 }, valueOf() { return 1 }})", "res", "7"},
		{"error stack odd", "var e = new Error(\"x\"); Object.defineProperty(e, \"message\", {get() { throw new TypeError(\"m\") }}); try { String(e) } catch (x) { x.name }", "res", "TypeError"},
		{"error cause cycle", "var e = new Error(\"a\"); e.cause = e; e.errors = [e]; typeof String(e)", "res", "string"},
		{"aggregate error iter", "try { new AggregateError({[Symbol.iterator]() { throw new RangeError(\"i\") }}) } catch (e) { e.name }", "res", "RangeError"},
		{"label continue finally", "var n = 0; a: for (var i = 0; i < 3; i++) { try { continue a } finally { n++ } } n", "res", "3"},
		{"switch fallthrough mutate", "var x = 0, n = 0; switch (x) { case x++: n++; case x++: n++; default: n++ } n + \":\" + x", "res", "3:1"},
		{"with proxy unscopables", "var log = []; var p = new Proxy({x: 1}, {has(t, k) { log.push(String(k)); return k in t }, get(t, k) { log.push(\"g\" + String(k)); return t[k] }}); with (p) { x } log.join()", "res", "x,gSymbol(Symbol.unscopables),gx"},
		{"with delete during", "var o = {x: 1}; var r; with (o) { r = (delete o.x, typeof x) } r", "res", "undefined"},
		{"eval var conflict", "try { (function () { let x; { eval(\"var x\") } })() } catch (e) { e.name }", "any", ""},
		{"global defineProperty conflict", "Object.defineProperty(globalThis, \"gg1\", {value: 1}); try { (0, eval)(\"let gg1 = 2\") } catch (e) { e.name }", "res", "undefined"},
		{"tdz closure", "try { (function () { f(); let x = 1; function f() { return x } })() } catch (e) { e.name }", "res", "ReferenceError"},
		{"getter on global", "Object.defineProperty(globalThis, \"gg2\", {get() { delete globalThis.gg2; return 1 }, configurable: true}); gg2 + \":\" + typeof gg2", "res", "1:undefined"},
		{"tostring symbol tag", "Object.prototype.toString.call(new Proxy([], {get(t, k) { if (k === Symbol.toStringTag) throw new EvalError(\"t\"); return t[k] }})) ", "throw", "EvalError"},
		{"toPrimitive returns object", "try { +{[Symbol.toPrimitive]() { return {} }} } catch (e) { e.name }", "res", "TypeError"},
		{"valueOf chain", "try { `${{toString() { return {} }, valueOf() { return {} }}}` } catch (e) { e.name }", "res", "TypeError"},
		{"string index huge", "\"abc\"[2 ** 32] + \":\" + \"abc\"[-0] + \":\" + \"abc\".at(-4) + \":\" + \"abc\".charAt(2 ** 53) + \"|\"", "res", "undefined:a:undefined:|"},
		{"string repeat count", "try { \"ab\".repeat(2 ** 31) } catch (e) { e.name }", "res", "RangeError"},
		{"string pad", "\"x\".padStart(5, {toString() { return \"\" }}) + \"|\" + \"x\".padEnd({valueOf() { return 4 }}, \"ab\")", "res", "x|xaba"},
		{"substring nan", "\"abcdef\".substring(NaN, {valueOf() { return 3 }}) + \"abcdef\".substr(-2 ** 40, 2 ** 40) + \"abcdef\".slice(2 ** 40, -(2 ** 40)) + \"|\"", "throw", "SyntaxError"},
		{"fromCodePoint invalid", "try { String.fromCodePoint(0x110000) } catch (e) { e.name }", "res", "RangeError"},
		{"number toString radix", "try { (1).toString({valueOf() { return 37 }}) } catch (e) { e.name }", "res", "RangeError"},
		{"toFixed range", "try { (1).toFixed(101) } catch (e) { e.name }", "res", "RangeError"},
		{"array length invalid", "try { new Array(-1) } catch (e) { e.name }", "res", "RangeError"},
		{"array index max", "var a = []; a[4294967294] = 1; a[4294967295] = 2; a.length + \":\" + Object.keys(a).join()", "res", "4294967295:4294967294,4294967295"},
		{"array length shrink sparse", "var a = []; a[4294967294] = 1; a[10] = 2; a.length = 11; a.length + \":\" + Object.keys(a).join()", "res", "11:10"},
		{"array holes sort", "var a = [3, , 1, undefined, 2]; a.sort(); a.length + \":\" + (4 in a) + \":\" + a.join()", "res", "5:false:1,2,3,,"},
		{"object keys order", "var o = {b: 1, 2: 1, a: 1, 1: 1, [Symbol.iterator]: 1, \"-1\": 1, \"01\": 1, 4294967295: 1, 4294967294: 1}; Object.keys(o).join()", "res", "1,2,4294967294,b,a,-1,01,4294967295"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			rc := reviewCase{name: c.name, src: c.src, want: "any"}
			rt, s, err := reviewAttackResult(t, rc, 5*time.Second, 512<<20)
			_ = rt
			switch c.kind {
			case "res":
				if err != nil {
					t.Errorf("unexpected error %v, want result %q", err, c.want)
				} else if s != c.want {
					t.Errorf("result = %q, want %q", s, c.want)
				}
			case "throw":
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("want a %s, got result %q, error %v", c.want, s, err)
				}
			}
		})
	}
}

// Recursion that tries to get around the JS call-depth limit by recursing
// through Go: native -> script -> native chains, deep data structures walked
// by natives, and deep syntax. A Go stack overflow is fatal and cannot be
// recovered, so each of these must end in a catchable error (or finish).
func TestReviewRecursion(t *testing.T) {
	const rangeErr = "Maximum call stack size exceeded"
	// Go lets a goroutine stack grow to 1 GB before the process dies. Run
	// these with a much smaller budget: whatever a script does, the engine's
	// Go recursion must stay far away from the real limit.
	defer debug.SetMaxStack(debug.SetMaxStack(reviewStackBudget))
	cases := []reviewCase{
		// native -> JS -> native
		{"map callback", ``, `function f() { return [1].map(f) } f()`, rangeErr, ""},
		{"forEach callback", ``, `function f() { [1].forEach(f) } f()`, rangeErr, ""},
		{"sort comparator", ``, `function f() { [2, 1].sort(f); return 0 } f()`, rangeErr, ""},
		{"reduce callback", ``, `function f() { return [1, 2].reduce(f) } f()`, rangeErr, ""},
		{"toJSON", ``, `var o = {toJSON() { return JSON.stringify(o) }}; JSON.stringify(o)`, rangeErr, ""},
		{"JSON replacer", ``, `function r(k, v) { return JSON.stringify({a: 1}, r) } JSON.stringify({a: 1}, r)`, rangeErr, ""},
		{"JSON reviver", ``, `function r(k, v) { return JSON.parse("[1]", r) } JSON.parse("[1]", r)`, rangeErr, ""},
		{"replace function", ``, `function f() { return "a".replace("a", f) } f()`, rangeErr, ""},
		{"replace regexp function", ``, `function f() { return "a".replace(/a/g, f) } f()`, rangeErr, ""},
		{"getter via native", ``, `var o = {get x() { return Object.entries(o) }}; o.x`, rangeErr, ""},
		{"getter via Reflect", ``, `var o = {get x() { return Reflect.get(o, "x") }}; o.x`, rangeErr, ""},
		{"toString", ``, `var o = {toString() { return "" + o }}; "" + o`, rangeErr, ""},
		{"valueOf", ``, `var o = {valueOf() { return +o }}; +o`, rangeErr, ""},
		{"toPrimitive", ``, `var o = {[Symbol.toPrimitive]() { return o + 1 }}; o + 1`, rangeErr, ""},
		{"toPrimitive via Date", ``, `var o = {[Symbol.toPrimitive]() { return new Date(o) }}; new Date(o)`, rangeErr, ""},
		{"hasInstance", ``, `var o = {[Symbol.hasInstance](v) { return v instanceof o }}; 1 instanceof o`, rangeErr, ""},
		{"iterator", ``, `var o = {[Symbol.iterator]() { return [...o] }}; [...o]`, rangeErr, ""},
		{"Array.from iterator", ``, `var o = {[Symbol.iterator]() { return Array.from(o) }}; Array.from(o)`, rangeErr, ""},
		{"species", ``, `class A extends Array { static get [Symbol.species]() { return new A(1).map(x => x).constructor } } new A(1).map(x => x)`, rangeErr, ""},
		{"apply", ``, `function f() { return f.apply(null, arguments) } f()`, rangeErr, ""},
		{"call", ``, `function f() { return f.call(null) } f()`, rangeErr, ""},
		{"Reflect.apply", ``, `function f() { return Reflect.apply(f, null, []) } f()`, rangeErr, ""},
		{"Reflect.construct", ``, `function F() { return Reflect.construct(F, []) } new F`, rangeErr, ""},
		{"bound", ``, `var b; function f() { return b() } b = f.bind(null); b()`, rangeErr, ""},
		{"eval", ``, `function f() { return eval("f()") } f()`, rangeErr, ""},
		{"indirect eval", ``, `var f = function () { return (0, eval)("f()") }; f()`, rangeErr, ""},
		{"new Function", ``, `var f = function () { return new Function("return f()")() }; f()`, rangeErr, ""},
		{"Function.prototype.toString", ``, `function f() { return Function.prototype.toString.call(f) + f() } f()`, rangeErr, ""},
		{"Map forEach", ``, `var m = new Map([[1, 1]]); function f() { m.forEach(f) } f()`, rangeErr, ""},
		{"typed array map", ``, `var ta = new Uint8Array(1); function f() { ta.map(f); return 0 } f()`, rangeErr, ""},
		{"promise executor", ``, `function f() { new Promise(f) } f(); "survived"`, "ok", "survived"},
		{"thenable then", ``, `var t = {then(r) { Promise.resolve(t).then(r); r(t) }}; function f() { return t.then(f) } f()`, "any", ""},
		{"generator resumes itself", ``, `function* g() { yield* g() } var it = g(); it.next()`, rangeErr, ""},
		{"generator next recursion", ``, `function* g() { yield g().next().value } g().next()`, rangeErr, ""},
		{"async recursion", ``, `async function f() { return f() } f(); 1`, "ok", "1"},
		{"async await recursion", ``, `async function f(n) { await null; return f(n + 1) } f(0); 1`, "interrupt", ""},
		{"class constructor", ``, `class A { constructor() { new A } } new A`, rangeErr, ""},
		{"class field initializer", ``, `class A { x = new A } new A`, rangeErr, ""},
		{"static block", ``, `function f() { class A { static { f() } } } f()`, rangeErr, ""},
		{"default parameter", ``, `function f(a = f()) {} f()`, rangeErr, ""},
		{"destructuring getter", ``, `var o = {get x() { var {x} = o; return x }}; o.x`, rangeErr, ""},
		{"tagged template", ``, "function f() { return f`x` } f()", rangeErr, ""},
		{"with unscopables", ``, `var o = {get [Symbol.unscopables]() { with (o) { return x } }, x: 1}; with (o) { x }`, rangeErr, ""},
		{"error in catch", ``, `function f() { try { f() } catch (e) { f() } } f()`, "interrupt", ""},

		// Depth limits must not multiply: a walker nested N deep calls
		// script, which starts another walk N deep, and so on for every
		// level of re-entry the VM allows.
		{"JSON.stringify x toJSON", `function mk(d, leaf) { var a = leaf; for (var i = 0; i < d; i++) a = [a]; return a }`, `var n = 0, D = 900; var leaf = {toJSON() { n++; return JSON.stringify(mk(D, leaf)) }}; try { JSON.stringify(mk(D, leaf)) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"JSON.stringify objects x toJSON", `function mk(d, leaf) { var a = leaf; for (var i = 0; i < d; i++) a = {a}; return a }`, `var n = 0, D = 900; var leaf = {toJSON() { n++; return JSON.stringify(mk(D, leaf)) }}; try { JSON.stringify(mk(D, leaf)) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"JSON.stringify x getter", `function mk(d, leaf) { var a = leaf; for (var i = 0; i < d; i++) a = [a]; return a }`, `var n = 0, D = 900; var leaf = {get x() { n++; return JSON.stringify(mk(D, leaf)) }}; try { JSON.stringify(mk(D, leaf)) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"JSON.stringify x replacer", `function mk(d) { var a = 1; for (var i = 0; i < d; i++) a = [a]; return a }`, `var n = 0, D = 900; function r(k, v) { if (v === 1) { n++; return JSON.stringify(mk(D), r) } return v } try { JSON.stringify(mk(D), r) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"JSON.parse x reviver", ``, `var n = 0, D = 900; var src = "[".repeat(D) + "1" + "]".repeat(D); function r(k, v) { if (v === 1) { n++; return JSON.parse(src, r) } return v } try { JSON.parse(src, r) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"flat x getter", `function mk(d, leaf) { var a = [leaf]; for (var i = 0; i < d; i++) a = [a]; return a }`, `var n = 0, D = 900; function leaf() { var o = []; Object.defineProperty(o, 0, {get() { n++; return mk(D, leaf()).flat(Infinity) }}); return o } try { mk(D, leaf()).flat(Infinity) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"flatMap x callback", ``, `var n = 0; function f() { n++; return [[1]].flatMap(f) } try { f() } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1`, "ok", "true"},
		{"join x toString", `function mk(d, leaf) { var a = leaf; for (var i = 0; i < d; i++) a = [a]; return a }`, `var n = 0, D = 900; var leaf = {toString() { n++; return String(mk(D, leaf)) }}; try { String(mk(D, leaf)) } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"proxy chain x trap", `function mk(d, t) { var p = t; for (var i = 0; i < d; i++) p = new Proxy(p, {}); return p }`, `var n = 0, D = 2000; function base() { return new Proxy({}, {get() { n++; return mk(D, base()).x }}) } try { mk(D, base()).x } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"bound chain x call", `function mk(d, f) { for (var i = 0; i < d; i++) f = f.bind(null); return f }`, `var n = 0, D = 900; function base() { n++; return mk(D, base)() } try { mk(D, base)() } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},
		{"yield* chain x resume", `function mk(d, g) { for (var i = 0; i < d; i++) g = (function* (x) { yield* x })(g); return g }`, `var n = 0, D = 900; function* base() { n++; yield mk(D, base()).next().value } try { mk(D, base()).next() } catch (e) { if (!(e instanceof RangeError)) throw e } n > 1 && n < 100`, "ok", "true"},

		// proxies
		{"proxy get trap", ``, `var p = new Proxy({}, {get(t, k, r) { return r[k] }}); p.x`, rangeErr, ""},
		{"proxy has trap", ``, `var p = new Proxy({}, {has(t, k) { return k in p }}); "x" in p`, rangeErr, ""},
		{"proxy set trap", ``, `var p = new Proxy({}, {set(t, k, v, r) { r[k] = v; return true }}); p.x = 1`, rangeErr, ""},
		{"proxy ownKeys trap", ``, `var p = new Proxy({}, {ownKeys() { return Object.keys(p) }}); Object.keys(p)`, rangeErr, ""},
		{"proxy apply trap", ``, `var p = new Proxy(function () {}, {apply() { return p() }}); p()`, rangeErr, ""},
		{"proxy construct trap", ``, `var p = new Proxy(function () {}, {construct() { return new p }}); new p`, rangeErr, ""},
		{"proxy getPrototypeOf trap", ``, `var p = new Proxy({}, {getPrototypeOf() { return Object.getPrototypeOf(p) }}); p instanceof Object`, rangeErr, ""},
		{"proxy as own handler", ``, `var h = {}; var p = new Proxy({}, h); h.__proto__ = p; try { p.x } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"proxy handler is proxy chain", ``, `var h = {}; for (var i = 0; i < 200000; i++) h = new Proxy(h, {}); var p = new Proxy({}, h); try { p.x } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"proxy chain get", `var p = {}; for (var i = 0; i < 300000; i++) p = new Proxy(p, {});`, `try { p.x; p.x = 1; "x" in p; delete p.x; Object.keys(p); Object.getPrototypeOf(p); Object.isExtensible(p); Object.getOwnPropertyDescriptor(p, "x"); Object.defineProperty(p, "y", {value: 1}); Object.preventExtensions(p); Object.setPrototypeOf(p, null) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"proxy chain typeof/isArray", `var p = []; for (var i = 0; i < 300000; i++) p = new Proxy(p, {});`, `try { Array.isArray(p); JSON.stringify(p); Object.prototype.toString.call(p); [].concat(p); String(p) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"proxy chain call", `var p = function () { return 1 }; for (var i = 0; i < 300000; i++) p = new Proxy(p, {});`, `try { p(); new p; typeof p; Function.prototype.toString.call(p); p.bind(null)() } catch (e) { if (!(e instanceof RangeError) && !(e instanceof TypeError)) throw e } "survived"`, "ok", "survived"},
		{"revoked proxy chain", `var r = Proxy.revocable({}, {}); var p = r.proxy; for (var i = 0; i < 300000; i++) p = new Proxy(p, {}); r.revoke();`, `try { Array.isArray(p); typeof p; p.x } catch (e) { if (!(e instanceof RangeError) && !(e instanceof TypeError)) throw e } "survived"`, "ok", "survived"},

		// bound function chains and prototype chains
		{"bound chain", ``, `var f = function () { return 1 }; try { for (var i = 0; i < 1000000; i++) f = f.bind(null) } catch (e) { if (!(e instanceof RangeError)) throw e } try { f(); new f; f.name; f instanceof f; Function.prototype.toString.call(f) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"prototype chain", `var o = {}; for (var i = 0; i < 1000000; i++) o = Object.create(o);`, `try { o.x; "x" in o; o.x = 1; o instanceof Object; Object.prototype.isPrototypeOf.call(Object.prototype, o); for (var k in o) {} } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"prototype chain setter", `var o = {set x(v) {}}; for (var i = 0; i < 1000000; i++) o = Object.create(o);`, `try { o.x = 1; o.y = 2; Object.setPrototypeOf(Object.getPrototypeOf(o), null) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"instanceof bound chain", ``, `var f = function () {}; for (var i = 0; i < 100000; i++) { try { f = f.bind() } catch (e) { break } } try { ({}) instanceof f } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},

		// deep data walked by natives
		{"nested array join", `var a = []; for (var i = 0; i < 1000000; i++) a = [a];`, `try { a.join(); String(a); a.toString(); a.toLocaleString() } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"nested array flat", `var a = []; for (var i = 0; i < 1000000; i++) a = [a];`, `try { a.flat(Infinity) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"nested array JSON", `var a = []; for (var i = 0; i < 1000000; i++) a = [a];`, `try { JSON.stringify(a) } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"nested object JSON", `var o = {}; for (var i = 0; i < 1000000; i++) o = {o};`, `try { JSON.stringify(o) } catch (e) { if (!(e instanceof RangeError)) throw e } try { structuredClone(o) } catch (e) {} "survived"`, "ok", "survived"},
		{"JSON.parse deep", `var s = "[".repeat(1000000) + "]".repeat(1000000);`, `try { JSON.parse(s) } catch (e) { if (!(e instanceof RangeError) && !(e instanceof SyntaxError)) throw e } "survived"`, "ok", "survived"},
		{"JSON.parse deep objects", `var s = '{"a":'.repeat(1000000) + "1" + "}".repeat(1000000);`, `try { JSON.parse(s, (k, v) => v) } catch (e) { if (!(e instanceof RangeError) && !(e instanceof SyntaxError)) throw e } "survived"`, "ok", "survived"},
		{"cyclic array join", ``, `var a = [1]; a.push(a, [a, [a]]); a.join() + "|" + String([a, a])`, "ok", "1,,,|1,,,,1,,,"},
		{"error cause chain", `var e = new Error("x"); for (var i = 0; i < 300000; i++) e = new Error("x", {cause: e});`, `String(e); e.stack; String(new AggregateError([e], "m", {cause: e})); "survived"`, "ok", "survived"},
		{"rope depth", `var s = "a"; for (var i = 0; i < 2000000; i++) s += "b"; var u = "a"; for (var i = 0; i < 100000; i++) u = (i & 1) ? u + "b" : "c" + u;`, `s.length + ":" + s.charCodeAt(1000000) + ":" + (s == s + "") + ":" + s.indexOf("a") + ":" + u.length + ":" + u.charCodeAt(50000) + ":" + u.lastIndexOf("c")`, "ok", "2000001:98:true:0:100001:97:49999"},
		{"closure scope chain", ``, `var f = () => 0; for (var i = 0; i < 300000; i++) { f = (g => () => g())(f) } try { f() } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"yield* chain", ``, `function* leaf() { yield 1 } var g = leaf(); for (var i = 0; i < 100000; i++) g = (function* (x) { yield* x })(g); try { g.next() } catch (e) { if (!(e instanceof RangeError)) throw e } "survived"`, "ok", "survived"},
		{"promise resolution chain", ``, `var p = Promise.resolve(1); for (var i = 0; i < 300000; i++) p = Promise.resolve(p).then(x => x); var q = new Promise(r => r(p)); "survived"`, "ok", "survived"},
		{"thenable chain", ``, `var t = 1; for (var i = 0; i < 100000; i++) { t = (inner => ({then(r) { r(inner) }}))(t) } Promise.resolve(t); "survived"`, "ok", "survived"},
		{"Map of Maps inspect", `var m = new Map; for (var i = 0; i < 300000; i++) m = new Map([[m, m]]);`, `String(m); JSON.stringify(m); "survived"`, "ok", "survived"},

		// deep syntax: the parser and compiler must refuse, not overflow
		{"deep parens", `var s = "(".repeat(1000000) + "1" + ")".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep arrays", `var s = "[".repeat(1000000) + "]".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep objects", `var s = "({a:".repeat(300000) + "1" + "})".repeat(300000);`, `eval(s)`, "SyntaxError", ""},
		{"deep blocks", `var s = "{".repeat(1000000) + "}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep function declarations", `var s = "function f(){".repeat(1000000) + "}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep async function declarations", `var s = "async function f(){".repeat(1000000) + "}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep generator declarations", `var s = "function* f(){".repeat(1000000) + "}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep function expressions", `var s = "(function(){".repeat(300000) + "})".repeat(300000);`, `eval(s)`, "SyntaxError", ""},
		{"deep class methods", `var s = "class A { m() {".repeat(1000000) + "}}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep class static blocks", `var s = "class A { static {".repeat(1000000) + "}}".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep class heritage", `var s = "(class extends ".repeat(1000000) + "Object" + "{})".repeat(1000000);`, `eval(s)`, "SyntaxError", ""},
		{"deep declarations in Function", `var s = "function f(){".repeat(1000000) + "}".repeat(1000000);`, `new Function(s)`, "SyntaxError", ""},
		{"deep declarations in Function params", `var s = "a = function(){".repeat(300000) + "}".repeat(300000);`, `new Function(s, "")`, "SyntaxError", ""},
		{"deep arrows", `var s = "x=>".repeat(1000000) + "1";`, `eval(s)`, "SyntaxError", ""},
		{"deep unary", `var s = "!".repeat(1000000) + "1";`, `eval(s)`, "SyntaxError", ""},
		{"deep new", `var s = "new ".repeat(1000000) + "X";`, `eval(s)`, "SyntaxError", ""},
		{"deep await/typeof", `var s = "typeof ".repeat(1000000) + "1";`, `eval(s)`, "SyntaxError", ""},
		{"deep assignment", `var s = "a=".repeat(1000000) + "1";`, `var a; eval(s)`, "any", ""},
		{"deep conditional", `var s = "1?".repeat(300000) + "1" + ":1".repeat(300000);`, `eval(s)`, "any", ""},
		{"deep exponent", `var s = "1**".repeat(1000000) + "1";`, `eval(s)`, "any", ""},
		{"deep nullish", `var s = "a??".repeat(1000000) + "1";`, `var a; eval(s)`, "any", ""},
		{"long member chain", `var s = "o" + ".x".repeat(1000000);`, `var o = {}; o.x = o; eval(s) === o`, "code too deeply nested", ""},
		{"long optional chain", `var s = "o" + "?.x".repeat(1000000);`, `var o = {}; o.x = o; eval(s) === o`, "code too deeply nested", ""},
		{"long call chain", `var s = "f" + "()".repeat(1000000);`, `var f = () => f; eval(s) === f`, "code too deeply nested", ""},
		{"long index chain", `var s = "o" + "[0]".repeat(1000000);`, `var o = []; o[0] = o; eval(s) === o`, "code too deeply nested", ""},
		{"long addition", `var s = "1" + "+1".repeat(1000000);`, `eval(s)`, "ok", "1000001"},
		{"long tagged template chain", "var s = 'f' + '``'.repeat(1000000);", `var f = () => f; eval(s)`, "code too deeply nested", ""},
		{"long relational chain", `var s = "1" + " in o".repeat(1000000);`, `var o = {}; eval(s)`, "ok", "false"},
		{"long chain as assignment target", `var s = "o" + ".x".repeat(1000000) + " = 1";`, `var o = {}; eval(s)`, "code too deeply nested", ""},
		{"long chain in destructuring", `var s = "[o" + ".x".repeat(1000000) + "] = []";`, `var o = {}; eval(s)`, "code too deeply nested", ""},
		{"long chain in condition", `var s = "if (1" + "&&1".repeat(1000000) + ") ;";`, `eval(s)`, "ok", "undefined"},
		{"long chain in Function", `var s = "return 1" + "+1".repeat(1000000);`, `new Function(s)()`, "ok", "1000001"},
		{"long super chain", `var s = "({m() { return super" + ".x".repeat(1000000) + " }})";`, `eval(s)`, "code too deeply nested", ""},
		{"long comma", `var s = "1" + ",1".repeat(1000000);`, `eval(s)`, "ok", "1"},
		{"long logical", `var s = "1" + "&&1".repeat(500000) + "||1".repeat(500000);`, `eval(s)`, "ok", "1"},
		{"long template", "var s = '`' + '${1}'.repeat(500000) + '`';", `eval(s).length`, "any", ""},
		{"nested template", "var s = '`${'.repeat(300000) + '1' + '}`'.repeat(300000);", `eval(s)`, "SyntaxError", ""},
		{"huge switch", `var p = ["switch (x) {"]; for (var i = 0; i < 300000; i++) p.push("case " + i + ": y = " + i + "; break;"); p.push("}"); var s = p.join("");`, `var x = 299999, y; eval(s); y`, "any", ""},
		{"if-else chain", `var s = "if (x == 0) y = 0; " + "else if (x == 1) y = 1; ".repeat(300000);`, `var x = 1, y; eval(s)`, "ok", "1"},
		{"deep labels", `var s = ""; for (var i = 0; i < 3000; i++) s += "l" + i + ":"; s += ";";`, `eval(s)`, "any", ""},
		{"deep try", `var s = "try{".repeat(100000) + "}finally{}".repeat(100000);`, `eval(s)`, "SyntaxError", ""},
		{"deep destructuring", `var s = "var " + "[".repeat(300000) + "a" + "]".repeat(300000) + " = [];";`, `eval(s)`, "SyntaxError", ""},
		{"deep class", `var s = "class A { m() {".repeat(100000) + "}}".repeat(100000);`, `eval(s)`, "SyntaxError", ""},
		{"eval nesting", ``, `var s = "1"; for (var i = 0; i < 22; i++) s = "eval(" + JSON.stringify(s) + ")"; s.length > 1e6 && eval(s)`, "any", ""},
		{"Function nesting", ``, `var s = "return 1"; for (var i = 0; i < 18; i++) s = "return new Function(" + JSON.stringify(s) + ")()"; new Function(s)()`, "any", ""},
		{"regexp deep groups", `var s = "(".repeat(1000000) + "a" + ")".repeat(1000000);`, `new RegExp(s)`, "SyntaxError", ""},
		{"regexp deep lookahead", `var s = "(?=".repeat(300000) + "a" + ")".repeat(300000);`, `new RegExp(s)`, "SyntaxError", ""},
		{"regexp deep class", `var s = "[".repeat(300000) + "a" + "]".repeat(300000);`, `new RegExp(s, "v")`, "SyntaxError", ""},
		{"regexp nested quantifiers", ``, `/((((((((((a*)*)*)*)*)*)*)*)*)*)*b/.test("a".repeat(100000))`, "any", ""},
		{"regexp many alternatives", `var s = new Array(200000).fill("a").join("|");`, `new RegExp(s).test("b")`, "any", ""},
		{"regexp backreference loop", ``, `/(a*)\1\1\1\1\1\1\1\1\1b/.test("a".repeat(300))`, "any", ""},
	}
	// None of the cases depends on the memory limit (which measures the
	// heap of the whole process, so it cannot be used in parallel) or on
	// precise timing: run them in parallel. The group returns when all are
	// done.
	t.Run("group", func(t *testing.T) {
		for _, c := range cases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				limit := 10 * time.Second
				if reviewRace {
					// a hang guard only: ~40 compile-heavy cases run in
					// parallel, 5-20x slower under the race detector
					limit *= 10
				}
				if c.want == "interrupt" {
					limit = 300 * time.Millisecond
				}
				reviewAttack(t, c, limit, 0)
			})
		}
	})
}

// A host asking for an absurd call depth must not disable the protection
// against Go stack overflow.
func TestReviewHostCallDepth(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(4 * reviewStackBudget))
	for _, src := range []string{
		`function f() { return f() } f()`,
		`function f() { return [1].map(f) } f()`,
		`var a = []; for (var i = 0; i < 2000000; i++) a = [a]; String(a)`,
		`var p = {}; for (var i = 0; i < 2000000; i++) p = new Proxy(p, {}); p.x`,
		`var o = {toJSON() { return [o] }}; JSON.stringify(o)`,
		`var o = {toString() { return "" + o }}; "" + o`,
	} {
		done := make(chan error, 1)
		go func() {
			rt := New()
			rt.SetMaxCallDepth(1 << 40 >> 10) // far too deep; clamped
			if reviewRace {
				rt.SetTimeLimit(60 * time.Second)
			} else {
				rt.SetTimeLimit(20 * time.Second)
			}
			rt.SetMemoryLimit(2 << 30)
			_, err := rt.RunScript("depth.js", src)
			done <- err
		}()
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "Maximum call stack size exceeded") {
			t.Errorf("%s: want RangeError, got %v", src, err)
		}
	}
}

// reviewPeakHeap runs f while sampling the Go heap and returns how far the
// heap rose above its level at the start.
func reviewPeakHeap(f func()) int64 {
	runtime.GC()
	heap := func() int64 {
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(s)
		return int64(s[0].Value.Uint64())
	}
	base := heap()
	peak := base
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if h := heap(); h > peak {
				peak = h
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-sampled
	return peak - base
}

// Allocations must be refused or the script terminated before the heap
// goes far beyond SetMemoryLimit. The limit bounds the live heap, sampled
// periodically, so some overshoot is inherent; what must not happen is a
// single native call allocating gigabytes because nothing checked.
func TestReviewMemoryBounds(t *testing.T) {
	cases := []reviewCase{
		// one huge allocation
		{"ArrayBuffer 2GB", ``, `new ArrayBuffer(2**31 - 1)`, "any", ""},
		{"Uint8Array 2GB", ``, `new Uint8Array(2**31 - 1)`, "any", ""},
		{"Float64Array 2GB", ``, `new Float64Array(2**28)`, "any", ""},
		{"ArrayBuffer resize", ``, `var b = new ArrayBuffer(8, {maxByteLength: 2**31 - 1}); b.resize(2**31 - 1)`, "any", ""},
		{"SharedArrayBuffer grow", ``, `var b = new SharedArrayBuffer(8, {maxByteLength: 2**31 - 1}); b.grow(2**31 - 1)`, "any", ""},
		{"Array fill", ``, `new Array(2**27 - 1).fill(0)`, "any", ""},
		{"Array.from length", ``, `Array.from({length: 2**27})`, "any", ""},
		{"spread sparse", reviewSparse, `[...a]`, "Invalid array length", ""},
		{"spread sparse into call", reviewSparse, `(function () { return arguments.length })(...a)`, "Invalid array length", ""},
		{"apply array-like", ``, `(function () {}).apply(null, {length: 1e9})`, "Too many arguments", ""},
		{"Reflect.apply array-like", ``, `Reflect.apply(function () {}, null, {length: 2**32 - 1})`, "Too many arguments", ""},
		{"Reflect.construct array-like", ``, `Reflect.construct(function () {}, {length: 1e9})`, "Too many arguments", ""},
		{"fromCharCode apply", `var a = new Array(2**21).fill(65);`, `String.fromCharCode.apply(null, a).length`, "ok", "2097152"},
		{"sort sparse", reviewSparse, `a.sort()`, "any", ""},
		{"sparse index keys", `var a = []; a[4294967294] = 1;`, `Object.keys(a).length`, "ok", "1"},
		{"split empty", `var s = "x".repeat(2**27);`, `s.split("")`, "any", ""},
		{"split char", `var s = "x".repeat(2**27);`, `s.split("x")`, "any", ""},
		{"Array.from string", `var s = "x".repeat(2**27);`, `Array.from(s)`, "any", ""},
		{"spread string", `var s = "x".repeat(2**27);`, `[...s]`, "any", ""},
		{"keys of string", `var s = new String("x".repeat(2**27));`, `Object.keys(s)`, "Too many properties", ""},
		{"JSON quote expansion", `var s = "\u0001".repeat(2**26);`, `JSON.stringify(s)`, "any", ""},
		{"JSON indent", `var a = [1]; for (var i = 0; i < 4000; i++) a = [a];`, `JSON.stringify(a, null, 10).length`, "any", ""},
		{"repeat", ``, `"x".repeat(2**30)`, "Invalid string length", ""},
		{"padEnd", ``, `"x".padEnd(2**30, "ab")`, "Invalid string length", ""},
		{"join huge", `var a = new Array(2**20).fill("x".repeat(1024));`, `a.join("")`, "any", ""},
		{"doubling", ``, `var s = "x"; for (;;) s = s + s`, "Invalid string length", ""},
		{"doubling flat", ``, `var s = "xy"; for (;;) { s = s + s; s.charCodeAt(s.length - 1) }`, "any", ""},
		{"replaceAll growth", `var s = "x".repeat(2**24);`, `s.replaceAll("x", "y".repeat(64))`, "any", ""},
		{"regexp replace growth", `var s = "x".repeat(2**24);`, `s.replace(/x/g, "$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&$&")`, "any", ""},
		{"BigInt growth", ``, `var x = 2n; for (;;) x = x * x`, "Maximum BigInt size exceeded", ""},
		{"BigInt toString", ``, `(2n ** 500000n).toString(2).length`, "ok", "500001"},
		{"regexp group paths", ``, `new RegExp("(?:".repeat(240) + "(a)".repeat(6e5) + ")".repeat(240))`, "Regular expression too large", ""},
		{"regexp group paths in cap", ``, `new RegExp("(?:".repeat(240) + "(a)".repeat(6e4) + ")".repeat(240)).source.length`, "ok", "180960"},
		{"regexp long sequence", ``, `new RegExp("a?".repeat(1e6))`, "Regular expression too large", ""},
		{"regexp many compiled", ``, `var a = []; for (var i = 0;; i++) a.push(new RegExp("a?".repeat(50000) + i))`, "interrupt", ""},
		{"regexp huge repeat", ``, `new RegExp("(?:a{1000}){1000}".repeat(100)).test("a")`, "any", ""},
		{"Function huge params", ``, `new Function(new Array(2**22).fill("a").map((x, i) => x + i).join(","), "")`, "any", ""},
	}
	// growth by many small allocations: only the heap watcher sees it
	growth := []reviewCase{
		{"array push", ``, `var a = []; for (;;) a.push({})`, "interrupt", ""},
		{"array push numbers", ``, `var a = []; for (;;) a.push(1.5)`, "any", ""},
		{"object properties", ``, `var o = {}; for (var i = 0;; i++) o["k" + i] = i`, "interrupt", ""},
		{"object shapes", ``, `var a = []; for (var i = 0;; i++) { var o = {}; o["k" + i] = 1; a.push(o) }`, "interrupt", ""},
		{"Map", ``, `var m = new Map; for (var i = 0;; i++) m.set(i, {})`, "interrupt", ""},
		{"Set", ``, `var s = new Set; for (var i = 0;; i++) s.add("k" + i)`, "interrupt", ""},
		{"WeakMap", ``, `var w = new WeakMap, a = []; for (;;) { var k = {}; a.push(k); w.set(k, k) }`, "interrupt", ""},
		{"closures", ``, `var a = []; for (;;) { let big = new Array(100).fill(a.length); a.push(() => big) }`, "interrupt", ""},
		{"strings", ``, `var a = []; for (var i = 0;; i++) a.push("s" + i + "x".repeat(100))`, "interrupt", ""},
		{"ropes kept alive", ``, `var a = [], s = "x".repeat(1000); for (;;) { s = s + "y"; a.push(s) }`, "interrupt", ""},
		{"symbols", ``, `var a = []; for (var i = 0;; i++) a.push(Symbol.for("s" + i))`, "interrupt", ""},
		{"proxies", ``, `var p = {}; for (;;) p = new Proxy(p, {})`, "interrupt", ""},
		{"bound functions", ``, `var a = [], f = function () {}; for (;;) a.push(f.bind(null, a.length))`, "interrupt", ""},
		{"generators", ``, `var a = []; function* g() { yield 1; yield 2 } for (;;) { var it = g(); it.next(); a.push(it) }`, "interrupt", ""},
		{"promises", ``, `var a = []; for (;;) a.push(new Promise(() => {}))`, "interrupt", ""},
		{"promise reactions", ``, `var p = new Promise(() => {}); for (;;) p.then(() => {})`, "interrupt", ""},
		{"microtask queue", ``, `for (;;) Promise.resolve().then(() => {})`, "interrupt", ""},
		{"errors with stacks", ``, `var a = []; function f(n) { return n ? f(n - 1) : new Error("x") } for (;;) a.push(f(50))`, "interrupt", ""},
		{"regexps", ``, `var a = []; for (var i = 0;; i++) a.push(new RegExp("a{" + (i % 1000) + "}b" + i))`, "interrupt", ""},
		{"functions", ``, `var a = []; for (var i = 0;; i++) a.push(new Function("return " + i))`, "interrupt", ""},
		{"eval code", ``, `var a = []; for (var i = 0;; i++) a.push(eval("(function f" + i + "() { return " + i + " })"))`, "interrupt", ""},
		{"ArrayBuffers", ``, `var a = []; for (;;) a.push(new ArrayBuffer(1 << 20))`, "interrupt", ""},
		{"typed array views", ``, `var a = [], b = new ArrayBuffer(8); for (;;) a.push(new Uint8Array(b))`, "interrupt", ""},
		{"dates", ``, `var a = []; for (;;) a.push(new Date)`, "interrupt", ""},
		{"BigInts", ``, `var a = [], x = 2n ** 100000n; for (;;) a.push(x + BigInt(a.length))`, "interrupt", ""},
		{"arguments objects", ``, `var a = []; function f() { a.push(arguments) } for (;;) f(1, 2, 3, 4, 5, 6, 7, 8)`, "interrupt", ""},
		{"JSON.parse growth", ``, `var a = [], s = JSON.stringify(new Array(1000).fill({a: 1, b: "x"})); for (;;) a.push(JSON.parse(s))`, "interrupt", ""},
		{"prototype chain", ``, `var o = {}; for (;;) o = Object.create(o)`, "interrupt", ""},
		{"class instances with private fields", ``, `class A { #a = 1; #b = [1, 2, 3]; c = {} } var a = []; for (;;) a.push(new A)`, "interrupt", ""},
	}
	run := func(cases []reviewCase, limit int64) {
		maxPeak := 4*limit + 128<<20
		for _, c := range cases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				peak := reviewPeakHeap(func() { reviewAttack(t, c, 3*time.Second, limit) })
				if peak > maxPeak {
					t.Errorf("heap rose by %d MB with a %d MB limit", peak>>20, limit>>20)
				}
				t.Logf("peak heap +%d MB", peak>>20)
			})
		}
	}
	run(cases, 256<<20)
	run(growth, 64<<20)
	runtime.GC()
	debug.FreeOSMemory()
}

// Promise jobs run by the host must be interruptible, and the host-facing
// conversions must enforce the limits when they run script.
func TestReviewJobsAndHostEntry(t *testing.T) {
	t.Run("RunJobs time limit", func(t *testing.T) {
		rt := New()
		rt.SetTimeLimit(150 * time.Millisecond)
		if _, err := rt.RunScript("j.js", `function p() { Promise.resolve().then(p) } p(); (async () => { for (;;) await null })(); 1`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- rt.RunJobsErr() }()
		select {
		case err := <-done:
			if !isInterrupted(err) {
				t.Errorf("want InterruptedError, got %v", err)
			}
		case <-time.After(150*time.Millisecond + reviewSlack()):
			rt.Interrupt("watchdog")
			t.Fatal("RunJobs ignores the time limit")
		}
	})
	t.Run("RunJobs Interrupt from another goroutine", func(t *testing.T) {
		rt := New()
		if _, err := rt.RunScript("j.js", `function p() { Promise.resolve().then(p) } p(); 1`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- rt.RunJobsErr() }()
		time.Sleep(20 * time.Millisecond)
		rt.Interrupt("stop")
		select {
		case err := <-done:
			if !isInterrupted(err) {
				t.Errorf("want InterruptedError, got %v", err)
			}
		case <-time.After(reviewSlack()):
			t.Fatal("RunJobs ignores Interrupt")
		}
	})
	t.Run("job loop inside a single job", func(t *testing.T) {
		rt := New()
		rt.SetTimeLimit(150 * time.Millisecond)
		rt.RunScript("j.js", `Promise.resolve().then(() => { for (;;) {} })`)
		start := time.Now()
		err := rt.RunJobsErr()
		if !isInterrupted(err) || time.Since(start) > 150*time.Millisecond+reviewSlack() {
			t.Errorf("want prompt InterruptedError, got %v after %v", err, time.Since(start))
		}
	})
	t.Run("host conversions honor the time limit", func(t *testing.T) {
		rt := New()
		v, err := rt.RunScript("o.js", `({toString() { for (;;) {} }, valueOf() { for (;;) {} }})`)
		if err != nil {
			t.Fatal(err)
		}
		rt.SetTimeLimit(150 * time.Millisecond)
		for name, f := range map[string]func() error{
			"ToString": func() error { _, err := rt.ToString(v); return err },
			"ToNumber": func() error { _, err := rt.ToNumber(v); return err },
		} {
			done := make(chan error, 1)
			go func() { done <- f() }()
			select {
			case err := <-done:
				if !isInterrupted(err) {
					t.Errorf("%s: want InterruptedError, got %v", name, err)
				}
			case <-time.After(150*time.Millisecond + reviewSlack()):
				rt.Interrupt("watchdog")
				<-done
				t.Errorf("%s of an object with a looping toString ignores the time limit", name)
			}
		}
	})
	t.Run("host conversions recover panics", func(t *testing.T) {
		rt := New()
		rt.Global().Set(rt, "boom", rt.NewFunction("boom", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
			var m map[string]int
			m["x"] = 1 // host bug
			return Undefined, nil
		}).Value())
		v, err := rt.RunScript("o.js", `({toString() { return boom() }, valueOf() { return boom() }})`)
		if err != nil {
			t.Fatal(err)
		}
		reviewNoPanic(t, "ToString", func() {
			if _, err := rt.ToString(v); err == nil {
				t.Error("ToString: expected an error")
			}
		})
		reviewNoPanic(t, "ToNumber", func() {
			if _, err := rt.ToNumber(v); err == nil {
				t.Error("ToNumber: expected an error")
			}
		})
	})
	t.Run("a limit that fires late does not hit the next entry", func(t *testing.T) {
		rt := New()
		for i := 0; i < 300; i++ {
			rt.SetTimeLimit(time.Millisecond)
			rt.RunScript("a.js", `var t = Date.now(); while (Date.now() - t < 1) {}`)
			rt.SetTimeLimit(0)
			if _, err := rt.RunScript("b.js", `var n = 0; for (var i = 0; i < 20000; i++) n += i; n`); err != nil {
				t.Fatalf("iteration %d: entry without a time limit was terminated: %v", i, err)
			}
		}
	})
	t.Run("huge source handed to RunScript", func(t *testing.T) {
		src := strings.Repeat("x = 1;", 8_000_000)
		rt := New()
		rt.SetTimeLimit(150 * time.Millisecond)
		done := make(chan error, 1)
		go func() { _, err := rt.RunScript("big.js", src); done <- err }()
		select {
		case err := <-done:
			if !isInterrupted(err) {
				t.Errorf("want InterruptedError, got %v", err)
			}
		case <-time.After(150*time.Millisecond + reviewSlack()):
			<-done
			t.Error("compiling a huge script ignores the time limit")
		}
	})
}

// Value.Export copies object graphs for the host. A small graph with shared
// children must not unfold into an exponentially large tree.
func TestReviewExportBounded(t *testing.T) {
	for _, src := range []string{
		`var a = [1]; for (var i = 0; i < 60; i++) a = [a, a]; a`,
		`var o = {v: 1}; for (var i = 0; i < 60; i++) o = {a: o, b: o}; o`,
		`var a = []; a.length = 4294967295; [a, a, a, a]`,
		`var a = []; a[4294967294] = 1; a[70000] = 2; a.x = 3; a`,
		`var a = new Array(1 << 22).fill(0); [a, new Uint8Array(1 << 24), new String("x".repeat(1 << 16))]`,
		`var m = new Map, s = new Set; for (var i = 0; i < 200000; i++) { m.set(i, i); s.add(i) } [m, s]`,
		`var a = [1]; a.push(a); var o = {a}; o.o = o; [a, o]`,
	} {
		rt := New()
		v, err := rt.RunScript("e.js", src)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var out string
		go func() { v.Export(); out = Inspect(rt, v); close(done) }()
		select {
		case <-done:
			if len(out) > 1<<20 {
				t.Errorf("Inspect of %s wrote %d bytes", src, len(out))
			}
		case <-time.After(5*time.Second + reviewSlack()):
			t.Fatalf("Export/Inspect of %s does not finish", src)
		}
	}
}

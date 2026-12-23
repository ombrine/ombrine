package js

import (
	"errors"
	"testing"
	"time"
)

// Regression tests for divergences from V8 found by the differential JS
// fuzzer (generated programs compared with Chromium), and for the resource
// bounds it checked. Expected outputs are V8's (and the spec's).

func jsdiffExpect(t *testing.T, name, src, want string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Helper()
		if got := runTestScript(t, name+".js", src); got != want {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
	})
}

// A huge sparse array as JSON.stringify's replacer list, or made huge by
// a JSON.parse reviver, must honour the time limit (it used to spin
// without polling for interrupts, or build a key slice of the full
// length first).
func TestJSDiffJSONHugeArraysInterruptible(t *testing.T) {
	for name, src := range map[string]string{
		"replacer": `var a = []; a.length = 4294967295; JSON.stringify({}, a);`,
		"reviver": `var once = true;
JSON.parse('[[],[]]', function(k, v) { if (once && k === '0') { once = false; this[1].length = 4294967295; } return v; });`,
	} {
		t.Run(name, func(t *testing.T) {
			rt := New()
			rt.SetTimeLimit(100 * time.Millisecond)
			rt.SetMemoryLimit(64 << 20)
			done := make(chan error, 1)
			go func() {
				_, err := rt.RunScript(name+".js", src)
				done <- err
			}()
			select {
			case err := <-done:
				var ie *InterruptedError
				if !errors.As(err, &ie) {
					t.Fatalf("want an interrupt, got %v", err)
				}
			case <-time.After(10 * time.Second):
				rt.Interrupt("test")
				t.Fatal("still running 10s after a 100ms time limit")
			}
		})
	}
}

// The lazy re-parse of a function replays a skipped arrow's summary, not
// its uses: new.target used after a direct eval used to get a different
// environment slot than in eager code (lazyVerify, on in tests, fails).
func TestJSDiffLazyPseudoBindingOrder(t *testing.T) {
	jsdiffExpect(t, "eval-then-newtarget", `
function outer() {
  const mid = () => {
    eval("1");
    const inner = () => typeof new.target;
    return inner();
  };
  return mid();
}
print(outer(), typeof new outer());`, "undefined object\n")
	jsdiffExpect(t, "newtarget-then-arguments", `
function outer(a, b) {
  const mid = () => {
    const nt = new.target === undefined;
    return [nt, arguments.length, this === globalThis].join();
  };
  return mid();
}
print(outer(1, 2, 3));`, "true,3,true\n")
}

// for await: leaving the loop early awaits iterator.return() (the async
// generator's finally runs first), a rejection from it is thrown, a
// non-object result is a TypeError; on a throw completion return() is
// awaited but its errors are dropped.
func TestJSDiffForAwaitClose(t *testing.T) {
	jsdiffExpect(t, "break", `
async function* ag() { try { yield 1; yield 2; } finally { print("fin"); } }
(async () => {
  for await (const x of ag()) { print("v:" + x); break; }
  print("after");
})();`, "v:1\nfin\nafter\n")
	jsdiffExpect(t, "return", `
async function* ag() { try { yield 1; } finally { print("fin"); } }
(async () => {
  for await (const x of ag()) { return x; }
})().then(v => print("ret " + v));`, "fin\nret 1\n")
	jsdiffExpect(t, "labeled-continue", `
async function* ag() { try { yield 1; yield 2; } finally { print("fin"); } }
(async () => {
  outer: for (const i of [1, 2]) {
    for await (const x of ag()) { print(i + ":" + x); continue outer; }
  }
  print("after");
})();`, "1:1\nfin\n2:1\nfin\nafter\n")
	mk := func(ret string) string {
		return `var it = { [Symbol.asyncIterator]() { return {
  next() { return Promise.resolve({ value: 1, done: false }); },
  return() { print("ret"); return ` + ret + `; } }; } };
`
	}
	jsdiffExpect(t, "reject", mk(`Promise.reject(new RangeError("r"))`)+`
(async () => {
  try { for await (const x of it) { break; } print("no_throw"); }
  catch (e) { print("caught:" + e.name); }
})();`, "ret\ncaught:RangeError\n")
	jsdiffExpect(t, "primitive", mk(`Promise.resolve(42)`)+`
(async () => {
  try { for await (const x of it) { break; } print("no_throw"); }
  catch (e) { print("caught:" + e.name); }
})();`, "ret\ncaught:TypeError\n")
	jsdiffExpect(t, "throw-completion", mk(`Promise.reject(new RangeError("r"))`)+`
(async () => {
  try { for await (const x of it) { throw new Error("body"); } }
  catch (e) { print("caught:" + e.message); }
})();`, "ret\ncaught:body\n")
	jsdiffExpect(t, "throw-awaits", `
async function* ag() { try { yield 1; } finally { print("fin"); } }
(async () => {
  try { for await (const x of ag()) { throw new Error("body"); } }
  catch (e) { print("caught:" + e.message); }
})();`, "fin\ncaught:body\n")
}

// Map/Set iteration continues to entries added after the current (last)
// entry was deleted.
func TestJSDiffCollectionIterDeleteThenAdd(t *testing.T) {
	jsdiffExpect(t, "map-for-of", `
var m = new Map([["a", 1]]), out = [];
for (var [k, v] of m) { out.push(k + ":" + v); if (k === "a") { m.delete("a"); m.set("b", 2); } }
print(out.join());`, "a:1,b:2\n")
	jsdiffExpect(t, "set-forEach", `
var s = new Set([1, 2]), out = [];
s.forEach(v => { out.push(v); if (v === 2) { s.delete(2); s.delete(1); s.add(3); } });
print(out.join());`, "1,2,3\n")
	jsdiffExpect(t, "delete-tail-then-prev", `
var s = new Set([1, 2, 3]), out = [];
for (const v of s) { out.push(v); if (v === 2) { s.delete(3); s.delete(2); s.delete(1); s.add(4); s.add(5); } }
print(out.join());`, "1,2,4,5\n")
	jsdiffExpect(t, "clear-then-add", `
var m = new Map([[1, 1], [2, 2]]), out = [];
for (const [k] of m) { out.push(k); if (k === 1) { m.delete(2); m.clear(); m.set(7, 7); } }
print(out.join());`, "1,7\n")
}

func TestJSDiffSubnormalPrecision(t *testing.T) {
	jsdiffExpect(t, "subnormal", `
print([(5e-324).toPrecision(1), (5e-324).toExponential(0), (1e-310).toPrecision(1),
  (1e-320).toPrecision(1), (5e-324).toPrecision(3), (2.5e-320).toExponential(1),
  (1.5e-310).toPrecision(2), (2.2250738585072014e-308).toPrecision(5)].join());`,
		"5e-324,5e-324,1e-310,1e-320,4.94e-324,2.5e-320,1.5e-310,2.2251e-308\n")
}

// A Number/String wrapper's valueOf/toString may add Object.prototype.toJSON
// in the middle of JSON.stringify.
func TestJSDiffJSONWrapperAddsToJSON(t *testing.T) {
	jsdiffExpect(t, "number-wrapper", `
var nw = new Number(1);
Object.setPrototypeOf(nw, Object.prototype);
nw.valueOf = function() { Object.prototype.toJSON = function() { return "HI"; }; return 7; };
try { print(JSON.stringify([nw, {}])); } finally { delete Object.prototype.toJSON; }`, "[7,\"HI\"]\n")
}

// Set.prototype.difference iterates the result copy: deleting from this set
// in other.has does not skip elements.
func TestJSDiffSetDifferenceMutatedThis(t *testing.T) {
	jsdiffExpect(t, "difference", `
var s = new Set([1, 2]), calls = [];
var like = { size: 2, has(v) { calls.push(v); if (v === 1) s.delete(2); return true; },
  keys() { return [][Symbol.iterator](); } };
var r = s.difference(like);
print(JSON.stringify({ calls, res: [...r] }));`, "{\"calls\":[1,2],\"res\":[]}\n")
}

// Array.from, %TypedArray%.from and new TypedArray(iterable) read
// @@iterator once.
func TestJSDiffFromReadsIteratorOnce(t *testing.T) {
	jsdiffExpect(t, "from", `
var n1 = 0, n2 = 0, n3 = 0;
var mk = fn => ({ get [Symbol.iterator]() { fn(); return function*() { yield 1; yield 2; }; } });
var a = Array.from(mk(() => n1++)), b = Uint8Array.from(mk(() => n2++)), c = new Uint8Array(mk(() => n3++));
print([n1, n2, n3].join(), a.join(), b.join(), c.join(), Array.from([3, 4]).join());`, "1,1,1 1,2 1,2 1,2 3,4\n")
}

// BigInt shifts by huge counts: right shifts give 0n/-1n, 0n stays 0n; only
// growing a non-zero value is a RangeError.
func TestJSDiffBigIntHugeShift(t *testing.T) {
	jsdiffExpect(t, "shift", `
print([9007199254740993n >> 9007199254740993n, (-1n) >> 9007199254740993n, 1n << -9007199254740993n,
  (-5n) << -(2n ** 70n), 0n << 9007199254740993n, 0n >> -(2n ** 80n)].join());
try { 1n << 9007199254740993n; } catch (e) { print(e.name); }
try { 1n >> -(2n ** 64n); } catch (e) { print(e.name); }`, "0,-1,0,-1,0,0\nRangeError\nRangeError\n")
}

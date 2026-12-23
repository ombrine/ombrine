package js

import (
	"os"
	"strings"
	"testing"
)

// Tests run with lazyVerify on (every lazily compiled function is also
// compiled eagerly and the two must agree), except benchmarks and when
// JS_LAZY_VERIFY=0.
func init() {
	bench := false
	for _, a := range os.Args {
		if strings.HasPrefix(a, "-test.bench") {
			bench = true
		}
	}
	lazyVerify = !bench && os.Getenv("JS_LAZY_VERIFY") != "0"
	if os.Getenv("JS_LAZY") == "0" {
		lazyEnabled = false
	}
}

func lazyRun(t *testing.T, src string) string {
	t.Helper()
	return runTestScript(t, "lazy.js", src)
}

func TestLazyBasics(t *testing.T) {
	src := `
var log = [];
function outer(a, b) {
  let x = a + 1;
  const y = function named(n) { return n <= 0 ? x : named(n - 1) + b; };
  var z = (p, q = x) => { return p + q + y(2) + arguments.length; };
  class C { #p = 1; m(v) { return this.#p + v + x; } static s() { return 'static' + b; } get g() { return x * 2; } }
  return [y(3), z(1), new C().m(5), C.s(), new C().g, z.length, y.name, z.toString()];
}
print(outer(1, 10).join('|'));
function* gen(n) { for (let i = 0; i < n; i++) yield i * 2; }
print([...gen(4)].join(','));
async function af(v) { await null; return v + 1; }
af(41).then(v => print('async', v));
var o = { m(a) { return a + this.k; }, k: 5, get q() { return this.k + 100; }, set q(v) { this.k = v; } };
print(o.m(1), o.q); o.q = 7; print(o.m(1));
function withEval(s) { var hidden = 'h'; return eval(s); }
print(withEval('hidden + typeof withEval'));
function tdz() { try { return later(); } catch (e) { return e.name; } let v = 1; function later() { return v; } }
print(tdz());
print(function longishFunctionName(a, b, c) { return a + b + c; }.toString());
print((function () { return function inner(q) { return q * q + 1 + 2 + 3; }; })()(4));
`
	got := lazyRun(t, src)
	want := "32|27|8|static10|4|1|named|(p, q = x) => { return p + q + y(2) + arguments.length; }\n" +
		"0,2,4,6\n6 105\n8\nhfunction\nReferenceError\n" +
		"function longishFunctionName(a, b, c) { return a + b + c; }\n22\nasync 42\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestLazyEarlyErrors: errors in functions that are never called are
// still reported when the script is loaded.
func TestLazyEarlyErrors(t *testing.T) {
	for _, src := range []string{
		"function f() { var re = /(/; return re; }",
		"function f() { let a; let a; return 1 + 2 + 3; }",
		"function f() { return x => { const q = 1; var q; }; }",
		"function f() { class A { m() { return this.#nope + 12345; } } }",
		"function f() { 'use strict'; with (a) {} return 1234567890; }",
		"var o = { m() { break; return 1234567890; } }",
	} {
		rt := New()
		if _, err := rt.RunScript("e.js", src); err == nil || !strings.Contains(err.Error(), "SyntaxError") {
			t.Errorf("%s: got %v, want SyntaxError", src, err)
		}
	}
}

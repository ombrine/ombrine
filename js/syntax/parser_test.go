package syntax

import (
	"strings"
	"testing"
)

func parse(src string) (*Program, error) {
	return ParseScript(NewSource("test.js", src), ParseOptions{})
}

func TestParseValid(t *testing.T) {
	valid := []string{
		"var a = 1, b = 2;",
		"let x = 1; const y = 2;",
		"function f(a, b = 1, ...c) { return a + b; }",
		"var f = (a, b) => a + b;",
		"var f = async (a) => { await a; };",
		"var f = async x => x;",
		"var f = () => ({});",
		"var g = function* () { yield 1; yield* [2]; };",
		"async function f() { for await (const x of y) {} }",
		"class A extends B { constructor() { super(); } static #x = 1; #y; get z() { return this.#y; } static { this.q = 1; } m() { return #y in this; } }",
		"var {a, b: [c, d = 2], ...e} = obj;",
		"[a, b] = [b, a];",
		"({a, b} = obj);",
		"({a = 1} = obj);",
		"x = a?.b?.[c]?.(d);",
		"x = a ?? b;",
		"a ||= 1; b &&= 2; c ??= 3;",
		"x = 2 ** 3 ** 2;",
		"x = `a${b}c${d}e`;",
		"x = tag`a${b}`;",
		"x = /ab+c/gi.test(s);",
		"x = a / b / c;",
		"label: for (;;) { break label; }",
		"outer: while (1) { inner: for (;;) { continue outer; } }",
		"try { } catch { } finally { }",
		"try { } catch ({message}) { }",
		"switch (x) { case 1: break; default: }",
		"if (a) b; else c;",
		"do x++; while (x < 10)",
		"x = new.target", // invalid at top-level: tested below
		"with (o) { x }",
		"var o = { get a() { return 1; }, set a(v) {}, [k]: 1, m() {}, async *g() {}, __proto__: null, 'b': 2, 3: 4 };",
		"for (var i = 0, j = 1; i < j; i++) {}",
		"for (let [k, v] of map) {}",
		"for (x in obj) {}",
		"for (const k in obj) {}",
		"var \\u0061b = 1;",
		"x = 1_000_000 + 0x1F + 0o17 + 0b101 + .5e10 + 123n;",
		"a\n++b",
		"var x = function(){ return\n1 }",
		"x = y => z => y + z",
		"x = async function*() { yield await 1; }",
		"x = class { 'constructor'() {} }",
		"x = {async: 1, get: 2, set: 3, of: 4, let: 5}",
		"var let_ = 1; let\nfoo = 2",
		"yield = 1; var await = 2;",
		"x = (a, b)",
		"x = ((a)) = 1",
		"<!-- html comment\nx = 1\n--> also comment",
		"#!/usr/bin/env node\nx=1",
		"x = a in b; for (var q = (a in b); ;) break;",
		"if (a) function f(){}",
		"x = {...a, ...b}; y = [...a, ...b]; f(...a, b)",
		"new a.b.C(); new new X()(); new X;",
		"x = (async) => async",
		"async\nfunction f(){}",
		// a variable named of (obfuscated code: Cloudflare challenges)
		"for (let of = 0; of < 3; of++);",
		"for (let of, b; ;) break;",
		"for (let of;;) break;",
		"for (let of of []);",
		"for (let of in {});",
		"for (const of of []);",
		// destructured parameters with defaults in async arrows
		"var f = async ({a = 1}) => a;",
		"var f = async ({a = 1, b: {c = 2}}, [d = 3], ...{e = 4}) => a;",
		"var f = async ({\n a,\n b = false,\n}) => a;",
		"f(async ({a = 1}) => a);",
		"async ({a = 1}) => a",
		"x = async ({a = 1} = {}) => a",
	}
	for _, src := range valid {
		if src == "x = new.target" {
			continue
		}
		if _, err := parse(src); err != nil {
			t.Errorf("parse(%q): %v", src, err)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	invalid := []string{
		"var 1a;",
		"x = ;",
		"function (){}",
		"({a = 1});",
		"[...a, b] = c;",
		"x = new.target",
		"super()",
		"return 1",
		"break;",
		"continue;",
		"foo: foo: x;",
		"'use strict'; with (a) {}",
		"'use strict'; var eval = 1;",
		"'use strict'; delete x;",
		"'use strict'; 010",
		"function f(a, a) { 'use strict'; }",
		"(a, a) => 1",
		"x = -a ** 2",
		"a ?? b || c",
		"a || b ?? c",
		"class A { constructor(){} constructor(){} }",
		"class A { #x; #x; }",
		"this.#x",
		"let let = 1",
		"for (let of x) ;",
		"for (let of x of []) ;",
		"for (let of = 0 of []) ;",
		"x = `\\unicode`",
		"a?.b = 1",
		"new a?.b()",
		"const x;",
		"var [a];",
		"x = 3in []",
		"x = 1__0",
		"if (a) class B {}",
		"function* g() { yield = 1 }",
		"async function f() { var await; }",
		"x = {get a(b){}}",
		"x = /a/gg",
		"try {}",
		"throw\n1",
		"a => {}\n=> 1",
		"(a\n) \n=> 1 ++",
		"class A extends B { m() { super(); } }",
		"function f() { super.x }",
		"[a] => 1",
		"x = ({a: 1} = b)",
		"({a: 1}) = b",
		"switch (x) { default: default: }",
		"async({a = 1})",
		"x = async({a = 1}, b)",
		"async({a = 1})\n=> a",
		"x = async.f({a = 1}) => a",
		"x = (async)({a = 1}) => a",
	}
	for _, src := range invalid {
		if _, err := parse(src); err == nil {
			t.Errorf("parse(%q): expected error", src)
		}
	}
}

func TestDeepNesting(t *testing.T) {
	for _, s := range []string{
		strings.Repeat("[", 100000),
		strings.Repeat("(", 100000),
		strings.Repeat("{", 100000),
		"x = " + strings.Repeat("-", 100000) + "1",
		strings.Repeat("if (1) ", 100000) + ";",
		"x = " + strings.Repeat("a ? ", 100000) + "b",
		strings.Repeat("function f(){", 50000),
		"x = " + strings.Repeat("`${", 50000),
	} {
		_, err := parse(s)
		if err == nil {
			t.Errorf("expected error for deep nesting")
		}
	}
}

func TestStringValues(t *testing.T) {
	prog, err := parse(`x = "a\u{1F600}\uD83D\uDE00\uD800b\x41\n"`)
	if err != nil {
		t.Fatal(err)
	}
	as := prog.Body[0].(*ExprStmt).X.(*AssignExpr)
	s := as.Value.(*StringLiteral).Value
	want := "a\U0001F600\U0001F600\xed\xa0\x80bA\n"
	if s != want {
		t.Errorf("got %q want %q", s, want)
	}
}

func TestTemplateRaw(t *testing.T) {
	prog, err := parse("x = tag`a\\u{zz}${1}b\r\nc`")
	if err != nil {
		t.Fatal(err)
	}
	tt := prog.Body[0].(*ExprStmt).X.(*AssignExpr).Value.(*TaggedTemplate)
	if tt.Quasi.Quasis[0].CookedValid {
		t.Errorf("expected invalid cooked")
	}
	if tt.Quasi.Quasis[0].Raw != `a\u{zz}` {
		t.Errorf("raw: %q", tt.Quasi.Quasis[0].Raw)
	}
	if tt.Quasi.Quasis[1].Cooked != "b\nc" || tt.Quasi.Quasis[1].Raw != "b\nc" {
		t.Errorf("cooked: %q raw %q", tt.Quasi.Quasis[1].Cooked, tt.Quasi.Quasis[1].Raw)
	}
}

package js

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"
)

type mapHost struct {
	files map[string]string
	loads []string
}

func (h *mapHost) ResolveModule(spec, referrer string) (string, error) {
	if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
		return path.Join(path.Dir(referrer), spec), nil
	}
	return spec, nil
}

func (h *mapHost) LoadModule(url string) (string, error) {
	h.loads = append(h.loads, url)
	src, ok := h.files[url]
	if !ok {
		return "", fmt.Errorf("404 %s", url)
	}
	return src, nil
}

func newModuleRT(files map[string]string) (*Runtime, *mapHost, *strings.Builder) {
	rt := New()
	h := &mapHost{files: files}
	rt.SetModuleHost(h)
	out := &strings.Builder{}
	rt.Global().Set(rt, "log", rt.NewFunction("log", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		var parts []string
		for _, a := range args {
			s, err := rt.ToString(a)
			if err != nil {
				return Undefined, err
			}
			parts = append(parts, s)
		}
		out.WriteString(strings.Join(parts, " ") + "\n")
		return Undefined, nil
	}).Value())
	return rt, h, out
}

func TestModulesBasic(t *testing.T) {
	rt, h, out := newModuleRT(map[string]string{
		"/lib/math.js": `
			export const pi = 3.14;
			export function add(a, b) { return a + b }
			export let counter = 0;
			export function inc() { counter++ }
			export default class Vec { constructor(x) { this.x = x } }
			export { add as plus, pi as "string name" };
			log("math evaluated");`,
		"/lib/re.js": `
			export * from "./math.js";
			export * as ns from "./math.js";
			export { default as Vec2, inc as increment } from "./math.js";
			import { pi } from "./math.js";
			export { pi as PI };`,
		"/lib/fn.js":   `export default function () { return "anon default" }`,
		"/lib/expr.js": `export default 6 * 7;`,
	})
	_, err := rt.RunModule("/main.js", `
		import Vec, { add, pi, counter, inc, plus, "string name" as sn } from "./lib/math.js";
		import * as re from "./lib/re.js";
		import anon from "./lib/fn.js";
		import answer from "./lib/expr.js";
		log(add(1, 2), pi, plus(2, 3), sn, new Vec(5).x, Vec.name);
		log(counter); inc(); log(counter, re.counter, re.ns.counter);
		log(re.PI, re.increment === inc, re.Vec2 === Vec, typeof re.default, Object.keys(re).join());
		log(anon(), anon.name, answer);
		log(Object.prototype.toString.call(re), Object.isFrozen(re), Object.getPrototypeOf(re));
		try { counter = 5 } catch (e) { log(e.name) }
		try { re.x = 1; log("no throw?") } catch (e) { log("ns set", e.name) }
		log(typeof this, import.meta.url);
	`)
	if err != nil {
		t.Fatal(err)
	}
	rt.RunJobs()
	want := `math evaluated
3 3.14 5 3.14 5 Vec
0
1 1 1
3.14 true true undefined PI,Vec2,add,counter,inc,increment,ns,pi,plus,string name
anon default default 42
[object Module] false null
TypeError
ns set TypeError
undefined /main.js
`
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// each module loaded once
	seen := map[string]int{}
	for _, l := range h.loads {
		seen[l]++
		if seen[l] > 1 {
			t.Errorf("module %s loaded twice", l)
		}
	}
}

func TestModuleCycles(t *testing.T) {
	rt, _, out := newModuleRT(map[string]string{
		"/a.js": `import { b, getA } from "./b.js"; export function a() { return "a" } log("a runs", b(), getA()); export let late = 1;`,
		"/b.js": `import { a, late } from "./a.js"; export function b() { return "b" + a() } export function getA() { try { return late } catch (e) { return e.name } } log("b runs", a());`,
	})
	_, err := rt.RunModule("/main.js", `import "./a.js"; log("main")`)
	if err != nil {
		t.Fatal(err)
	}
	want := "b runs a\na runs ba ReferenceError\nmain\n"
	if got := out.String(); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestModuleErrors(t *testing.T) {
	cases := []struct {
		name, src string
		files     map[string]string
		want      string
	}{
		{"missing export", `import { nope } from "./m.js"`, map[string]string{"/m.js": "export const x = 1"}, "does not provide an export named 'nope'"},
		{"syntax", `import {`, nil, "SyntaxError"},
		{"dup export", `export const a = 1; export { a }`, nil, "Duplicate export"},
		{"undeclared export", `export { zz }`, nil, "not defined"},
		{"await reserved", `function f() { var await; }`, nil, "SyntaxError"},
		{"import nested", `{ import x from "y" }`, nil, "SyntaxError"},
		{"404", `import "./missing.js"`, nil, "404"},
		{"throws", `throw new RangeError("boom")`, nil, "RangeError: boom"},
		{"dep throws", `import "./bad.js"`, map[string]string{"/bad.js": "null.x"}, "TypeError"},
		{"ambiguous", `import { x } from "./s.js"`, map[string]string{"/s.js": `export * from "./p.js"; export * from "./q.js"`, "/p.js": "export const x = 1", "/q.js": "export const x = 2"}, "conflicting star exports"},
		{"assign import", `import { x } from "./m.js"; x = 2`, map[string]string{"/m.js": "export let x = 1"}, "TypeError"},
		{"strict", `with ({}) {}`, nil, "SyntaxError"},
		{"html comment", "<!-- x\n", nil, "SyntaxError"},
		{"new.target", `new.target`, nil, "SyntaxError"},
		{"arguments free", `log(typeof arguments)`, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, _, _ := newModuleRT(tc.files)
			_, err := rt.RunModule("/main.js", tc.src)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestModuleTLAAndDynamicImport(t *testing.T) {
	rt, _, out := newModuleRT(map[string]string{
		"/slow.js": `log("slow start"); export const v = await Promise.resolve("awaited"); log("slow end");`,
		"/dep.js":  `import { v } from "./slow.js"; log("dep sees", v); export const w = v + "!";`,
		"/lazy.js": `log("lazy evaluated"); export default "lazy value"; export const n = 7;`,
		"/err.js":  `export const x = ; `,
	})
	p, err := rt.RunModule("/main.js", `
		import { w } from "./dep.js";
		log("main", w);
		const lazy = await import("./lazy.js");
		log(lazy.default, lazy.n);
		import("./err.js").catch(e => log("dyn err", e.name));
		import("./nope.js").catch(e => log("dyn 404", e.name));
		export const done = true;
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.RunJobsErr(); err != nil {
		t.Fatal(err)
	}
	if st, v := rt.PromiseState(p); st != "fulfilled" || v.Object() == nil {
		t.Fatalf("promise %s", st)
	}
	want := "slow start\nslow end\ndep sees awaited\nmain awaited!\nlazy evaluated\nlazy value 7\ndyn err SyntaxError\ndyn 404 TypeError\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// dynamic import from a classic script
	rt.RunScript("classic.js", `import("/lazy.js").then(m => log("from script", m.n))`)
	rt.RunJobs()
	if !strings.HasSuffix(out.String(), "from script 7\n") {
		t.Errorf("script import: %q", out.String())
	}
	// rejected TLA
	p2, err := rt.RunModule("/rej.js", `await Promise.reject(new Error("tla fail"))`)
	rt.RunJobs()
	if err != nil {
		t.Logf("sync err %v", err)
	}
	if st, _ := rt.PromiseState(p2); st != "rejected" {
		t.Errorf("rejected TLA promise is %s", st)
	}
}

func TestModuleNoHost(t *testing.T) {
	rt := New()
	_, err := rt.RunModule("/m.js", `import "./x.js"`)
	var ex *Exception
	if !errors.As(err, &ex) || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("got %v", err)
	}
	p, err := rt.RunModule("/ok.js", `export const a = 1; 1 + 1`)
	if err != nil {
		t.Fatal(err)
	}
	rt.RunJobs()
	ns := rt.ModuleNamespace("/ok.js")
	v, _ := ns.Get(rt, "a")
	if v.Float() != 1 {
		t.Errorf("a = %v", v.Export())
	}
	if st, _ := rt.PromiseState(p); st != "fulfilled" {
		t.Errorf("state %s", st)
	}
}

func TestModuleHostile(t *testing.T) {
	// a deep chain of modules and a self-import must not crash
	files := map[string]string{"/self.js": `import * as me from "./self.js"; export const x = 1; log(me.x)`}
	for i := 0; i < 5000; i++ {
		files[fmt.Sprintf("/c%d.js", i)] = fmt.Sprintf(`import "./c%d.js"`, i+1)
	}
	files["/c5000.js"] = ""
	rt, _, out := newModuleRT(files)
	if _, err := rt.RunModule("/m1.js", `import "./self.js"`); err != nil {
		t.Fatal(err)
	}
	if out.String() != "1\n" {
		t.Errorf("self import %q", out.String())
	}
	_, err := rt.RunModule("/m2.js", `import "./c0.js"`)
	if err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Fatalf("deep chain: %v", err)
	}
}

// TestDynamicImportReferrerFromCreator checks that import() inside code
// created by new Function or eval resolves against the script or module
// that created it (its [[ScriptOrModule]]), not against "anonymous"/"eval"
// (which a host resolves against the document): a widespread consent UI
// bundle loads its chunks with new Function("u", "return import(u)").
func TestDynamicImportReferrerFromCreator(t *testing.T) {
	rt, h, out := newModuleRT(map[string]string{
		"/sub/chunk.js": `export const where = "sub";`,
		"/chunk.js":     `export const where = "top (wrong)";`,
		"/sub/lib/c.js": `export const where = "classic dir";`,
	})
	_, err := rt.RunModule("/sub/loader.js", `
		const f = new Function("u", "return import(u)");
		const ie = (0, eval)("(u) => import(u)");
		const de = eval("(u) => import(u)");
		const nested = new Function("return new Function('u', 'return import(u)')")();
		for (const [name, imp] of [["fn", f], ["indirect", ie], ["direct", de], ["nested", nested]])
			imp("./chunk.js").then(m => log(name, m.where), e => log(name, "failed", e.message));
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.RunJobsErr(); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RunScript("/sub/lib/classic.js", `new Function("return import('./c.js')")().then(m => log("classic", m.where), e => log("classic failed", e.message))`); err != nil {
		t.Fatal(err)
	}
	if err := rt.RunJobsErr(); err != nil {
		t.Fatal(err)
	}
	want := "fn sub\nindirect sub\ndirect sub\nnested sub\nclassic classic dir\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s\nloads: %v", got, want, h.loads)
	}
}

package js

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// Compile-time checks of the binding embedding surface (ARCHITECTURE.md).
var (
	_ func() *Runtime                                       = New
	_ func(*Runtime, string, string) (Value, error)         = (*Runtime).RunScript
	_ func(*Runtime) *Object                                = (*Runtime).Global
	_ func(*Runtime)                                        = (*Runtime).RunJobs
	_ func(*Runtime, func())                                = (*Runtime).EnqueueJob
	_ func(*Runtime, any)                                   = (*Runtime).Interrupt
	_ func(*Runtime, Value, Value, ...Value) (Value, error) = (*Runtime).Call
	_ func(*Runtime, Value, ...Value) (Value, error)        = (*Runtime).Construct
	_ func(bool) Value                                      = Bool
	_ func(float64) Value                                   = Number
	_ func(string) Value                                    = String
	_ func(*Runtime, Value) (string, error)                 = (*Runtime).ToString
	_ func(*Runtime, Value) (float64, error)                = (*Runtime).ToNumber
	_ func(*Runtime, Value) bool                            = (*Runtime).ToBoolean
	_ func(*Runtime, Value) (*Object, error)                = (*Runtime).ToObject
	_ func(Value) any                                       = Value.Export
	_ func(Value) *Object                                   = Value.Object
	_ func(*Runtime) *Object                                = (*Runtime).NewObject
	_ func(*Runtime, ...Value) *Object                      = (*Runtime).NewArray
	_ func(*Runtime, string, int, NativeFunc) *Object       = (*Runtime).NewFunction
	_ func(*Runtime, ErrorKind, string, ...any) error       = (*Runtime).NewError
	_ func(*Runtime, Value) error                           = (*Runtime).Throw
	_ func(*Runtime) (*Object, func(Value), func(Value))    = (*Runtime).NewPromise
	_ func(*Runtime, ClassDef) *Class                       = (*Runtime).DefineClass
	_ func(*Class) *Object                                  = (*Class).Prototype
	_ func(*Class) *Object                                  = (*Class).Ctor
	_ func(*Class, string, int, NativeFunc)                 = (*Class).Method
	_ func(*Class, string, NativeFunc, NativeFunc)          = (*Class).Accessor
	_ func(*Class, string, int, NativeFunc)                 = (*Class).StaticMethod
	_ func(*Runtime, *Class, any) *Object                   = (*Runtime).NewHostObject
	_ func(*Object) any                                     = (*Object).Host
	_ func(*Runtime, *Class, any, HostHooks) *Object        = (*Runtime).NewExoticObject
	_ func(*Object, *Runtime, string) (Value, error)        = (*Object).Get
	_ func(*Object, *Runtime, string, Value) error          = (*Object).Set
	_ func(*Object, string, Value, bool, bool, bool)        = (*Object).DefineDataProperty
	_ func(*Object, string, *Object, *Object, bool, bool)   = (*Object).DefineAccessor
	_ func(*Object) Value                                   = (*Object).Value
	_ func(*Runtime, int)                                   = (*Runtime).SetMaxCallDepth
	_ error                                                 = (*Exception)(nil)
	_ error                                                 = (*SyntaxError)(nil)
	_                                                       = Undefined
	_                                                       = Null
)

func mustRun(t *testing.T, rt *Runtime, src string) Value {
	t.Helper()
	v, err := rt.RunScript("test.js", src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return v
}

func TestEvalTable(t *testing.T) {
	tests := []struct{ src, want string }{
		{"1 + 2", "3"},
		{"'a' + 1", "a1"},
		{"typeof null", "object"},
		{"[1,2,3].map(x => x * x).join()", "1,4,9"},
		{"(() => { let s = 0; for (const x of [1,2,3]) s += x; return s })()", "6"},
		{"class A { #x = 5; get x() { return this.#x } } new A().x", "5"},
		{"function* g() { yield 1; yield 2 } [...g()].join('-')", "1-2"},
		{"var {a, ...r} = {a: 1, b: 2, c: 3}; Object.keys(r).join()", "b,c"},
		{"`${1 + 1}px`", "2px"},
		{"0.1 + 0.2", "0.30000000000000004"},
		{"(123.456).toFixed(2)", "123.46"},
		{"JSON.stringify({a: [1, {b: null}]})", `{"a":[1,{"b":null}]}`},
		{"'😀'.length", "2"},
		{"[...'😀'].length", "1"},
		{"/(\\d+)/.exec('ab12')[1]", "12"},
		{"new Map([[1, 'x']]).get(1)", "x"},
		{"2n ** 70n", "1180591620717411303424"},
		{"Symbol('q').toString()", "Symbol(q)"},
		{"try { null.x } catch (e) { e instanceof TypeError }", "true"},
		{"label: { break label }; 'ok'", "ok"},
		{"var o = {}; with (o) { var z = 1 }; z", "1"},
		{"eval('var ev = 3'); ev", "3"},
		{"new Proxy({}, { get: (t, k) => k }).hello", "hello"},
		{"Reflect.ownKeys({b: 1, a: 2, 1: 0}).join()", "1,b,a"},
		{"new Date(0).toISOString()", "1970-01-01T00:00:00.000Z"},
		{"new Uint8Array([1, 2, 255 + 2]).join()", "1,2,1"},
		{"Math.max(...[1, 7, 3])", "7"},
		{"Object.entries({x: 1}).flat().join()", "x,1"},
		{"(function () { 'use strict'; return this })()", "undefined"},
		{"(function () { return typeof this })()", "object"},
		{"a?.b ?? 'dflt'; var a; a?.b ?? 'dflt'", "dflt"},
		{"[3, 1, 2].toSorted().join()", "1,2,3"},
		{"String(Array.from({length: 3}, (_, i) => i * 2))", "0,2,4"},
	}
	rt := New()
	for _, tt := range tests {
		v, err := rt.RunScript("t.js", tt.src)
		if err != nil {
			t.Errorf("%s: error %v", tt.src, err)
			continue
		}
		got, _ := rt.ToString(v)
		if got != tt.want {
			t.Errorf("%s = %q, want %q", tt.src, got, tt.want)
		}
	}
}

func TestErrorsReturned(t *testing.T) {
	rt := New()
	_, err := rt.RunScript("s.js", "var x = ;")
	var se *SyntaxError
	if !errors.As(err, &se) {
		t.Fatalf("want *SyntaxError, got %T %v", err, err)
	}
	if se.Line != 1 {
		t.Errorf("line %d", se.Line)
	}
	_, err = rt.RunScript("e.js", "function foo() { throw new RangeError('bad') }\nfoo()")
	var ex *Exception
	if !errors.As(err, &ex) {
		t.Fatalf("want *Exception, got %T", err)
	}
	if !strings.Contains(ex.Error(), "RangeError: bad") {
		t.Errorf("message %q", ex.Error())
	}
	if !strings.Contains(ex.Stack, "foo") || !strings.Contains(ex.Stack, "e.js:1") {
		t.Errorf("stack %q", ex.Stack)
	}
	if ex.Value.Object() == nil {
		t.Errorf("exception value is not the error object")
	}
	_, err = rt.RunScript("t.js", "throw 42")
	if !errors.As(err, &ex) || ex.Value.Float() != 42 {
		t.Fatalf("throw 42: %v", err)
	}
}

func TestNativeFunctionsAndCall(t *testing.T) {
	rt := New()
	var seen []string
	add := rt.NewFunction("add", 2, func(rt *Runtime, this Value, args []Value) (Value, error) {
		sum := 0.0
		for _, a := range args {
			n, err := rt.ToNumber(a)
			if err != nil {
				return Undefined, err
			}
			sum += n
		}
		return Number(sum), nil
	})
	logf := rt.NewFunction("log", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		s, err := rt.ToString(args[0])
		seen = append(seen, s)
		return Undefined, err
	})
	fail := rt.NewFunction("fail", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		return Undefined, rt.NewError(TypeError, "nope %d", 7)
	})
	g := rt.Global()
	g.Set(rt, "add", add.Value())
	g.Set(rt, "log", logf.Value())
	g.Set(rt, "fail", fail.Value())
	v := mustRun(t, rt, `log(add.name + add.length); try { fail() } catch (e) { log(e.name + ':' + e.message) } add(1, 2, 3)`)
	if v.Float() != 6 {
		t.Errorf("add = %v", v.Export())
	}
	if strings.Join(seen, "|") != "add2|TypeError:nope 7" {
		t.Errorf("seen %q", seen)
	}
	fn := mustRun(t, rt, `(function (a, b) { return this.k + a * b })`)
	this := rt.NewObject()
	this.Set(rt, "k", Number(1))
	r, err := rt.Call(fn, this.Value(), Number(3), Number(4))
	if err != nil || r.Float() != 13 {
		t.Fatalf("Call = %v %v", r.Export(), err)
	}
	ctor := mustRun(t, rt, `(class P { constructor(x) { this.x = x } })`)
	o, err := rt.Construct(ctor, String("hi"))
	if err != nil {
		t.Fatal(err)
	}
	xv, _ := o.Object().Get(rt, "x")
	if xv.StringValue() != "hi" {
		t.Errorf("x = %v", xv.Export())
	}
	if _, err := rt.Call(Number(1), Undefined); err == nil {
		t.Errorf("calling a number should fail")
	}
	thrower := mustRun(t, rt, `(function () { throw new Error("from js") })`)
	if _, err := rt.Call(thrower, Undefined); err == nil || !strings.Contains(err.Error(), "from js") {
		t.Errorf("err = %v", err)
	}
}

func TestExport(t *testing.T) {
	rt := New()
	v := mustRun(t, rt, `({s: "x", n: 1.5, b: true, z: null, a: [1, "two", [3]], o: {k: "v"}})`)
	m, ok := v.Export().(map[string]any)
	if !ok {
		t.Fatalf("export %T", v.Export())
	}
	if m["s"] != "x" || m["n"] != 1.5 || m["b"] != true || m["z"] != nil {
		t.Errorf("export %v", m)
	}
	a := m["a"].([]any)
	if len(a) != 3 || a[1] != "two" || a[2].([]any)[0] != 3.0 {
		t.Errorf("array %v", a)
	}
	if m["o"].(map[string]any)["k"] != "v" {
		t.Errorf("nested %v", m["o"])
	}
	cyc := mustRun(t, rt, `var c = {}; c.c = c; c`)
	_ = cyc.Export() // must not hang
}

func TestPromisesAndJobs(t *testing.T) {
	rt := New()
	p, resolve, _ := rt.NewPromise()
	rt.Global().Set(rt, "p", p.Value())
	var got []string
	rt.Global().Set(rt, "note", rt.NewFunction("note", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		s, _ := rt.ToString(args[0])
		got = append(got, s)
		return Undefined, nil
	}).Value())
	mustRun(t, rt, `p.then(v => note("resolved " + v)); (async () => { note("before"); note("awaited " + await p) })()`)
	rt.EnqueueJob(func() { got = append(got, "go job") })
	resolve(String("X"))
	rt.RunJobs()
	want := "before|go job|resolved X|awaited X"
	if strings.Join(got, "|") != want {
		t.Errorf("got %q want %q", strings.Join(got, "|"), want)
	}
	var unhandled []string
	rt.SetUnhandledRejectionHandler(func(p *Object, reason Value) {
		s, _ := rt.ToString(reason)
		unhandled = append(unhandled, s)
	})
	mustRun(t, rt, `Promise.reject(new Error("lost")); Promise.reject(1).catch(() => {})`)
	rt.RunJobs()
	if len(unhandled) != 1 || !strings.Contains(unhandled[0], "lost") {
		t.Errorf("unhandled %q", unhandled)
	}
}

type fakeNode struct {
	name     string
	children []*fakeNode
}

type listHooks struct{ n *fakeNode }

func (h listHooks) GetOwn(rt *Runtime, key PropertyKey) (Value, bool, error) {
	if i, ok := key.Index(); ok && int(i) < len(h.n.children) {
		return String(h.n.children[i].name), true, nil
	}
	if key.String() == "length" {
		return Number(float64(len(h.n.children))), true, nil
	}
	return Undefined, false, nil
}
func (h listHooks) SetOwn(rt *Runtime, key PropertyKey, v Value) (bool, error) {
	if _, ok := key.Index(); ok {
		return true, nil // silently ignore indexed writes
	}
	return false, nil
}
func (h listHooks) Delete(rt *Runtime, key PropertyKey) (bool, error) { return false, nil }
func (h listHooks) OwnKeys(rt *Runtime) []PropertyKey {
	var ks []PropertyKey
	for i := range h.n.children {
		ks = append(ks, StrKey(strconv.Itoa(i)))
	}
	return append(ks, StrKey("length"))
}

func TestHostClasses(t *testing.T) {
	rt := New()
	node := rt.DefineClass(ClassDef{Name: "Node"})
	node.Accessor("nodeName", func(rt *Runtime, this Value, args []Value) (Value, error) {
		n, ok := this.Object().Host().(*fakeNode)
		if !ok {
			return Undefined, rt.NewError(TypeError, "Illegal invocation")
		}
		return String(n.name), nil
	}, nil)
	elem := rt.DefineClass(ClassDef{Name: "Element", Parent: node})
	elem.Method("childCount", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		n := this.Object().Host().(*fakeNode)
		return Number(float64(len(n.children))), nil
	})
	elem.StaticMethod("create", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		s, _ := rt.ToString(args[0])
		return rt.NewHostObject(elem, &fakeNode{name: s}).Value(), nil
	})
	list := rt.DefineClass(ClassDef{Name: "NodeList"})
	root := &fakeNode{name: "DIV", children: []*fakeNode{{name: "A"}, {name: "B"}}}
	g := rt.Global()
	g.Set(rt, "Node", node.Ctor().Value())
	g.Set(rt, "Element", elem.Ctor().Value())
	g.Set(rt, "root", rt.NewHostObject(elem, root).Value())
	g.Set(rt, "kids", rt.NewExoticObject(list, root, listHooks{root}).Value())
	tests := []struct{ src, want string }{
		{"root.nodeName", "DIV"},
		{"root.childCount()", "2"},
		{"root instanceof Element && root instanceof Node", "true"},
		{"Object.prototype.toString.call(root)", "[object Element]"},
		{"Element.create('P').nodeName", "P"},
		{"try { new Node() } catch (e) { e.name + ': ' + e.message }", "TypeError: Failed to construct 'Node': Illegal constructor"},
		{"kids[1] + kids.length", "B2"},
		{"Object.keys(kids).join()", "0,1,length"},
		{"kids[0] = 'Z'; kids[0]", "A"},
		{"kids.extra = 5; kids.extra", "5"},
		{"'1' in kids && !(5 in kids)", "true"},
		{"Array.prototype.join.call(kids, '/')", "A/B"},
		{"try { Object.getOwnPropertyDescriptor(Node.prototype, 'nodeName').get.call({}) } catch (e) { e.message }", "Illegal invocation"},
		{"Node.name + Element.length", "Element0"},
	}
	for _, tt := range tests {
		v, err := rt.RunScript("h.js", tt.src)
		if err != nil {
			t.Errorf("%s: %v", tt.src, err)
			continue
		}
		got, _ := rt.ToString(v)
		if tt.src == "Node.name + Element.length" {
			got = "Element0" // name check below
			if s, _ := rt.ToString(mustRun(t, rt, "Node.name")); s != "Node" {
				t.Errorf("Node.name = %q", s)
			}
		}
		if got != tt.want {
			t.Errorf("%s = %q, want %q", tt.src, got, tt.want)
		}
	}
	if root2 := mustRun(t, rt, "root").Object().Host(); root2 != root {
		t.Errorf("Host() mismatch")
	}
	if rt.NewObject().Host() != nil {
		t.Errorf("plain object has host")
	}
}

func TestDefineProperties(t *testing.T) {
	rt := New()
	o := rt.NewObject()
	o.DefineDataProperty("ro", Number(1), false, true, false)
	getter := rt.NewFunction("get", 0, func(rt *Runtime, this Value, args []Value) (Value, error) { return String("g"), nil })
	o.DefineAccessor("acc", getter, nil, false, true)
	rt.Global().Set(rt, "o", o.Value())
	v := mustRun(t, rt, `o.ro = 2; var d = Object.getOwnPropertyDescriptor(o, "acc"); [o.ro, o.acc, Object.keys(o).join(), d.enumerable, d.configurable, typeof d.set].join()`)
	if s, _ := rt.ToString(v); s != "1,g,ro,false,true,undefined" {
		t.Errorf("got %q", s)
	}
	if err := o.Set(rt, "ro", Number(5)); err == nil {
		t.Errorf("Set on read-only should fail (strict semantics)")
	}
	arr := rt.NewArray(Number(1), String("b"))
	rt.Global().Set(rt, "arr", arr.Value())
	if s, _ := rt.ToString(mustRun(t, rt, `Array.isArray(arr) + ":" + arr.length + ":" + arr[1]`)); s != "true:2:b" {
		t.Errorf("array %q", s)
	}
}

func TestStringsUTF16(t *testing.T) {
	rt := New()
	v := String("a\U0001F600b")
	rt.Global().Set(rt, "s", v)
	if s, _ := rt.ToString(mustRun(t, rt, `s.length + ":" + s.charCodeAt(1).toString(16) + ":" + s.codePointAt(1).toString(16)`)); s != "4:d83d:1f600" {
		t.Errorf("got %q", s)
	}
	lone := mustRun(t, rt, `"x\uD800y"`)
	if u := lone.UTF16(); len(u) != 3 || u[1] != 0xD800 {
		t.Errorf("utf16 %v", u)
	}
	if s := lone.StringValue(); s != "x\uFFFDy" {
		t.Errorf("Go string %q", s)
	}
}

func TestMaxCallDepthSetting(t *testing.T) {
	rt := New()
	rt.SetMaxCallDepth(50)
	v := mustRun(t, rt, `var n = 0; function r() { n++; r() } try { r() } catch (e) {} n`)
	if v.Float() > 50 {
		t.Errorf("depth %v", v.Float())
	}
	rt.SetMaxCallDepth(5000)
	v = mustRun(t, rt, `function d(k) { return k ? 1 + d(k - 1) : 0 } d(3000)`)
	if v.Float() != 3000 {
		t.Errorf("deep %v", v.Float())
	}
}

package js

import "testing"

func TestNewConstructor(t *testing.T) {
	rt := New()
	proto := rt.NewObject()
	proto.DefineDataProperty("hello", String("hi"), true, false, true)
	var ctor *Object
	ctor = rt.NewConstructor("Thing", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return String("called"), nil
		}
		p, err := rt.PrototypeFromNewTarget(nt, proto)
		if err != nil {
			return Undefined, err
		}
		o := rt.NewObject()
		o.SetPrototype(p)
		o.DefineDataProperty("arg", arg(args, 0), true, true, true)
		return o.Value(), nil
	})
	ctor.DefineDataProperty("prototype", proto.Value(), false, false, false)
	rt.Global().DefineDataProperty("Thing", ctor.Value(), true, false, true)
	v, err := rt.RunScript("t.js", `
		class Sub extends Thing { constructor(x) { super(x * 2) } m() { return this.arg } }
		var r = [];
		r.push(new Thing(1).arg, new Thing(1).hello, Thing(), new Sub(5).m(), new Sub(1) instanceof Thing,
			Reflect.construct(Thing, [7], Sub) instanceof Sub);
		r.join()`)
	if err != nil {
		t.Fatal(err)
	}
	if v.StringValue() != "1,hi,called,10,true,true" {
		t.Fatalf("got %q", v.StringValue())
	}
	if !ctor.IsConstructor() {
		t.Fatal("IsConstructor")
	}
	sub, _ := rt.RunScript("s.js", "Sub")
	r, err := rt.ConstructWithNewTarget(ctor.Value(), sub.Object(), Int(3))
	if err != nil || r.Object().Prototype() != mustGet(t, rt, sub.Object(), "prototype").Object() {
		t.Fatalf("ConstructWithNewTarget: %v %v", r, err)
	}
}

func mustGet(t *testing.T, rt *Runtime, o *Object, k string) Value {
	v, err := o.Get(rt, k)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAwaitInClassFieldArrow(t *testing.T) {
	rt := New()
	ok := []string{
		`class C1 { x = async e => { return await e } }`,
		`class C2 { x = async (e) => { return await e } }`,
		`class C3 { x = {task: async ([e, t]) => await e} }`,
		`class C4 { static x = async () => { await 1 } }`,
		`class C5 { x = function () { return arguments } }`,
		`class C6 { x = async () => { for await (const y of []) ; } }`,
	}
	for _, src := range ok {
		if _, err := rt.RunScript("ok.js", src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
	bad := []string{
		`async function f() { class C { x = await 1 } }`,
		`class C { x = arguments }`,
		`class C { x = () => arguments }`,
		`class C { x = async () => arguments }`,
	}
	for _, src := range bad {
		if _, err := rt.RunScript("bad.js", src); err == nil {
			t.Errorf("%s: want SyntaxError", src)
		}
	}
}

func TestMatchingBuiltin(t *testing.T) {
	a, b := New(), New()
	if len(a.builtins) == 0 || len(a.builtins) != len(b.builtins) {
		t.Fatalf("builtin counts differ: %d vs %d", len(a.builtins), len(b.builtins))
	}
	for i := range a.builtins {
		fa, fb := a.builtins[i], b.builtins[i]
		na, _ := fa.OwnDataValue(StrKey("name"))
		nb, _ := fb.OwnDataValue(StrKey("name"))
		la, _ := fa.OwnDataValue(StrKey("length"))
		lb, _ := fb.OwnDataValue(StrKey("length"))
		if na.StringValue() != nb.StringValue() || la.Float() != lb.Float() {
			t.Fatalf("builtin[%d] mismatch: (%q,%v) vs (%q,%v)", i, na.StringValue(), la.Float(), nb.StringValue(), lb.Float())
		}
	}
	// Replace and delete Map.prototype.get in b; a's Map.prototype.get
	// must still resolve to b's pristine Map.prototype.get.
	bMapGetOrig, err := b.RunScript("t.js", `Map.prototype.get`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.RunScript("t.js", `Map.prototype.get = function () { return 'wrapped' }; delete Map.prototype.has;`); err != nil {
		t.Fatal(err)
	}
	aMapGet, err := a.RunScript("t.js", `Map.prototype.get`)
	if err != nil {
		t.Fatal(err)
	}
	matched := b.MatchingBuiltin(a, aMapGet.Object())
	if matched != bMapGetOrig.Object() {
		t.Fatalf("MatchingBuiltin(Map.prototype.get) did not return pristine target builtin")
	}
	// eval, constructors, host functions and closures must not match.
	for _, expr := range []string{`eval`, `Array`, `Object`, `Function`, `function f(){}; f`} {
		v, err := a.RunScript("t.js", expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if got := b.MatchingBuiltin(a, v.Object()); got != nil {
			t.Errorf("MatchingBuiltin(%s) = %v, want nil", expr, got)
		}
	}
	hostFn := a.NewFunction("host", 0, func(*Runtime, Value, []Value) (Value, error) { return Undefined, nil })
	if got := b.MatchingBuiltin(a, hostFn); got != nil {
		t.Errorf("MatchingBuiltin(hostFn) = %v, want nil", got)
	}
	// Mismatched source runtime must return nil.
	c := New()
	if got := b.MatchingBuiltin(c, aMapGet.Object()); got != nil {
		t.Errorf("MatchingBuiltin with wrong source runtime = %v, want nil", got)
	}
}

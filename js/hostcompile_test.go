package js

import "testing"

func TestCompileStringsCheck(t *testing.T) {
	rt := New()
	calls := 0
	rt.SetCompileStringsCheck(func() error {
		calls++
		return rt.NewError(EvalError, "code generation from strings disallowed")
	})
	v, err := rt.RunScript("t", `
var out = [];
function t(f){ try { f(); out.push('ran') } catch (e) { out.push(e.name) } }
t(function(){ eval('1') });
t(function(){ (0, eval)('1') });
t(function(){ Function('return 1') });
t(function(){ new (Object.getPrototypeOf(async function(){}).constructor)('') });
t(function(){ new (Object.getPrototypeOf(function*(){}).constructor)('') });
out.push(eval(5), (0, eval)(6));
out.join()`)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Export(); got != "EvalError,EvalError,EvalError,EvalError,EvalError,5,6" {
		t.Errorf("got %v", got)
	}
	if calls != 5 {
		t.Errorf("check called %d times, want 5 (not for non-string eval arguments)", calls)
	}
	rt.SetCompileStringsCheck(nil)
	if v, err := rt.RunScript("t2", `eval('2') + Function('return 3')()`); err != nil || v.Export() != float64(5) {
		t.Errorf("after removing the check: %v %v", v.Export(), err)
	}
}

// TestCodeLikeEval: HostGetCodeForEval (SetCodeLike) makes eval compile
// a code-like object's text (a TrustedScript in browsers), and
// SetCompileStringsHook gets the source and the original arguments.
func TestCodeLikeEval(t *testing.T) {
	rt := New()
	codeKey := rt.NewObject()
	rt.SetCodeLike(func(o *Object) (string, bool) {
		v, err := o.Get(rt, "code")
		if err != nil || v.Kind() != KindString {
			return "", false
		}
		if b, _ := o.Get(rt, "brand"); b.Kind() != KindObject || b.Object() != codeKey {
			return "", false
		}
		return v.str().flat(), true
	})
	if err := rt.Global().Set(rt, "brand", codeKey.Value()); err != nil {
		t.Fatal(err)
	}
	var reqs []CompileRequest
	rt.SetCompileStringsHook(func(r *CompileRequest) error {
		reqs = append(reqs, *r)
		if r.Body == "deny" {
			return rt.NewError(EvalError, "denied")
		}
		return nil
	})
	v, err := rt.RunScript("t", `
function code(s) { return { brand, code: s, toString() { return s } } }
var out = [];
let x = 3;
out.push(eval(code("x * 2")), (0, eval)(code("1 + 1")));
var plain = { code: "1" };
out.push(eval(plain) === plain);
try { eval(code("deny")) } catch (e) { out.push(e.name) }
out.push(new Function(code("a"), code("return a + 1"))(1));
out.join()`)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Export(); got != "6,2,true,EvalError,2" {
		t.Errorf("got %v", got)
	}
	if len(reqs) != 4 {
		t.Fatalf("hook called %d times, want 4: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; r.Kind != CompileDirectEval || r.Code != "x * 2" || r.Body != "x * 2" || r.BodyArg.Kind() != KindObject {
		t.Errorf("direct eval request %+v", r)
	}
	if r := reqs[1]; r.Kind != CompileIndirectEval || r.Code != "1 + 1" {
		t.Errorf("indirect eval request %+v", r)
	}
	r := reqs[3]
	if r.Kind != CompileFunction || r.Body != "return a + 1" || len(r.Params) != 1 || r.Params[0] != "a" ||
		len(r.ParamArgs) != 1 || r.ParamArgs[0].Kind() != KindObject || r.BodyArg.Kind() != KindObject ||
		r.Code != "(function anonymous(a\n) {\nreturn a + 1\n})" {
		t.Errorf("Function request %+v", r)
	}
	// without the hook, objects are returned unchanged (ECMA-262)
	rt.SetCodeLike(nil)
	if v, err := rt.RunScript("t2", `var o = code("1"); eval(o) === o`); err != nil || v.Export() != true {
		t.Errorf("without SetCodeLike: %v %v", v.Export(), err)
	}
}

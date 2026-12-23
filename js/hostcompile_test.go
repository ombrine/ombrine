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

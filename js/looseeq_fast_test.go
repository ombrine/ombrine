package js

import "testing"

// TestFastLooseEquals checks the interpreter's == / != fast path against
// the generic IsLooselyEqual on every pair of a value matrix: when the fast
// path answers, it must give the generic answer.
func TestFastLooseEquals(t *testing.T) {
	rt := New()
	obj := rt.NewObject().Value()
	dda := rt.NewObject()
	dda.MarkHTMLDDA(rt, func(rt *Runtime, this Value, args []Value) (Value, error) { return Null, nil })
	rope := mustRun(t, rt, `var s = "ab"; for (var i = 0; i < 40; i++) s += "c"; s`)
	vals := []Value{
		Undefined, Null, Bool(true), Bool(false), Int(0), Int(1), Number(-0.0), Number(nan()), Int(2048),
		String(""), String("0"), String("1"), String("ab"), String("ac"), rope,
		obj, dda.Value(), mustRun(t, rt, `Symbol("x")`), mustRun(t, rt, `10n`),
	}
	answered := 0
	for i, a := range vals {
		for j, b := range vals {
			eq, ok := fastLooseEquals(a, b)
			want, err := rt.looseEquals(a, b)
			if err != nil {
				t.Fatalf("%d,%d: %v", i, j, err)
			}
			if ok {
				answered++
				if eq != want {
					t.Errorf("fastLooseEquals(%d:%v, %d:%v) = %v, generic %v", i, a.Export(), j, b.Export(), eq, want)
				}
			}
		}
	}
	if answered < len(vals)*len(vals)/3 {
		t.Errorf("fast path answered only %d of %d pairs", answered, len(vals)*len(vals))
	}
	// through the VM, including the operand kinds that must fall back
	src := `var d = 0, r = [], o = {}, v = { valueOf(){ d++; return 1 } };
	  for (var i = 0; i < 3; i++) {
	    r.push(0 == (2048 & 4096), null != o, null == undefined, undefined == 0, null == "",
	      "1" == 1, true == 1, v == 1, o == o, o != {}, "ab" == "a" + "b", NaN == NaN, 1n == 1, dda == null, dda != undefined)
	  }
	  r.slice(0, 15).join() + "|" + d + "|" + (r.join() === r.slice(0, 15).join() + "," + r.slice(0, 15).join() + "," + r.slice(0, 15).join())`
	rt.Global().Set(rt, "dda", dda.Value())
	got, _ := rt.ToString(mustRun(t, rt, src))
	want := "true,true,true,false,false,true,true,true,true,true,true,false,true,true,false|3|true"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func nan() float64 { var z float64; return z / z }

// BenchmarkLooseEquals: the React fiber-walk shapes (0==(flags&x),
// null!=e) that used to run every == in the slow layer.
func BenchmarkLooseEquals(b *testing.B) {
	rt := New()
	mustRunB(b, rt, `function walk(a){ var n = 0; for (var i = 0; i < a.length; i++) { var e = a[i];
	    if (0 == (2048 & e.flags) && null != e.child) n++; if (e.tag != 5) n++ } return n }
	  var arr = []; for (var i = 0; i < 1000; i++) arr.push({flags: i * 7, child: i & 1 ? null : {}, tag: i % 7});`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("b.js", `walk(arr)`); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLooseEqualsTight: mostly == / != (number, null, string).
func BenchmarkLooseEqualsTight(b *testing.B) {
	rt := New()
	mustRunB(b, rt, `function tight(n){ var c = 0, s = "ab", o = null; for (var i = 0; i < n; i++) {
	    if (0 == (i & 3)) c++; if (o != null) c--; if (s == "ab") c++; if (i != 7) c++ } return c }`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("b.js", `tight(10000)`); err != nil {
			b.Fatal(err)
		}
	}
}

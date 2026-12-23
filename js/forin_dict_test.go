package js

import "testing"

// TestForInDict: for-in over dictionary-mode objects enumerates from a
// cache on the shape and still sees deletions, additions, attribute
// changes and shadowing during and between loops.
func TestForInDict(t *testing.T) {
	rt := New()
	src := `
	function mk(n) { var o = {}; for (var i = 0; i < n; i++) o['k' + i] = i; return o }
	var r = [];
	var o = mk(30);
	var s = ''; for (var k in o) s += k + ','; r.push(s.length, s.slice(0, 9));
	// unchanged: same keys again (cached)
	var c = 0; for (var k in o) c++; r.push(c);
	// delete during the loop: the deleted key is skipped
	var seen = []; for (var k in o) { if (k === 'k1') delete o.k2; seen.push(k) }
	r.push(seen.length, seen.indexOf('k2'));
	// added during the loop: not visited; visible next time
	seen = []; for (var k in o) { if (k === 'k0') o.added = 1; seen.push(k) }
	r.push(seen.indexOf('added'));
	seen = []; for (var k in o) seen.push(k); r.push(seen[seen.length - 1]);
	// made non-enumerable between loops: skipped
	Object.defineProperty(o, 'k3', {enumerable: false});
	seen = []; for (var k in o) seen.push(k); r.push(seen.indexOf('k3'), seen.length);
	// Object.keys on the same dictionary agrees, before and after for-in
	var p = mk(25); delete p.k0;
	r.push(Object.keys(p).join() === (function () { var a = []; for (var k in p) a.push(k); return a.join() })());
	var ks = Object.keys(p); ks.push('junk'); r.push(Object.keys(p).length);
	for (var k in p) {}
	r.push(Object.keys(p).length, Object.keys(p)[0]);
	// enumerable inherited keys are listed after own ones
	var q = Object.create({inh: 1}); for (var i = 0; i < 20; i++) q['q' + i] = i; delete q.q0;
	seen = []; for (var k in q) seen.push(k); r.push(seen.length, seen[seen.length - 1]);
	// deleting the last own key during the loop, shadowed by nothing
	var d = mk(20); delete d.k0; seen = []; for (var k in d) { delete d.k19; seen.push(k) } r.push(seen.length);
	// index keys (elements and sparse ones kept in the shape) come first,
	// ascending, then the others in insertion order
	var x = {b: 1, 900: 'a', a: 2, 3: 'b', 70000: 'c', 1: 'd'}; x[5000] = 1; x[2] = 1;
	seen = []; for (var k in x) seen.push(k); r.push(seen.join());
	var xd = mk(20); xd[345] = 1; xd[7] = 1; xd[0] = 1; xd.z = 1; delete xd.k0; xd[4] = 1;
	seen = []; for (var k in xd) seen.push(k); r.push(seen.slice(0, 5).join() + ';' + seen[seen.length - 1]);
	var arr = [10, , 30]; arr.extra = 1; arr[1000000] = 'far';
	seen = []; for (var k in arr) seen.push(k); r.push(seen.join());
	r.push(Object.keys(x).join() === (function () { var a = []; for (var k in x) a.push(k); return a.join() })());
	r.join('|')`
	got, err := rt.ToString(mustRun(t, rt, src))
	if err != nil {
		t.Fatal(err)
	}
	want := "110|k0,k1,k2,|30|29|-1|-1|added|-1|29|true|24|24|k1|20|inh|18|1,2,3,900,5000,70000,b,a|0,4,7,345,k1;z|0,2,1000000,extra|true"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if o := mustRun(t, rt, "o").obj(); !o.shape.dict {
		t.Error("o should be a dictionary")
	}
}

func benchForIn(b *testing.B, src string) {
	rt := New()
	mustRunB(b, rt, `function build(n, del) { var o = {}; for (var i = 0; i < n; i++) o['k' + i] = {df: i}; if (del) delete o.k0; return o }
		function walk(o, reps) { var s = 0; for (var r = 0; r < reps; r++) for (var k in o) s += o[k].df; return s }`)
	mustRunB(b, rt, "var obj = "+src)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mustRunB(b, rt, "walk(obj, 1000)")
	}
}

func mustRunB(b *testing.B, rt *Runtime, src string) Value {
	b.Helper()
	v, err := rt.RunScript("bench.js", src)
	if err != nil {
		b.Fatal(err)
	}
	return v
}

func BenchmarkForInFastShape20(b *testing.B) { benchForIn(b, "build(20, false)") }
func BenchmarkForInDict20(b *testing.B)      { benchForIn(b, "build(20, true)") }
func BenchmarkForInDict2000(b *testing.B)    { benchForIn(b, "build(2000, false)") }

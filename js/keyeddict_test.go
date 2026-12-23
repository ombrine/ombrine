package js

import "testing"

// TestKeyedDict: objects grown by keyed stores past keyedDictProps become
// dictionaries without observable change (order, enumerability, deletion,
// Object.keys/values/entries and their cache).
func TestKeyedDict(t *testing.T) {
	rt := New()
	src := `
	var o = {};
	for (var i = 0; i < 40; i++) o['k' + i] = i;
	var r = [];
	r.push(Object.keys(o).length, Object.keys(o)[0], Object.keys(o)[39]);
	delete o.k5;
	r.push(Object.keys(o).length, Object.keys(o).indexOf('k5'), Object.keys(o)[5]);
	Object.defineProperty(o, 'k6', {enumerable: false});
	r.push(Object.keys(o).join().indexOf('k6,') < 0, Object.values(o).length);
	o.k5 = 'again';
	var ks = Object.keys(o); var ks2 = Object.keys(o);
	r.push(ks[ks.length-1], ks2[ks2.length-1], ks !== ks2);
	ks.push('x');
	r.push(Object.keys(o).length);
	o[7] = 'idx';
	r.push(Object.keys(o)[0]);
	var e = Object.entries(o);
	r.push(e[1][0] + '=' + e[1][1]);
	var p = {};
	for (var j = 0; j < 30; j++) p['k' + j] = j;
	Object.defineProperty(p, 'g', {get() { return 'G' }, enumerable: true});
	r.push(Object.values(p)[30], Object.entries(p)[30][1]);
	var s = 0; for (var k in o) s++;
	r.push(s, JSON.stringify(o).length > 0);
	r.join('|')`
	got, err := rt.ToString(mustRun(t, rt, src))
	if err != nil {
		t.Fatal(err)
	}
	want := "40|k0|k39|39|-1|k6|true|38|k5|k5|true|39|7|k0=0|G|G|40|true"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	o := mustRun(t, rt, "o").obj()
	if !o.shape.dict {
		t.Error("o should be a dictionary")
	}
	// shapes along a transition other objects took stay shared
	mustRun(t, rt, `function mk() { var q = {}; for (var i = 0; i < 20; i++) q['f' + i] = i; return q }
		var q1 = mk(), q2 = {}; for (var i = 0; i < 20; i++) q2['f' + i] = i;`)
	q1, q2 := mustRun(t, rt, "q1").obj(), mustRun(t, rt, "q2").obj()
	if !q1.shape.dict || !q2.shape.dict {
		t.Errorf("q1 dict %v, q2 dict %v: want both dictionaries past %d keyed adds", q1.shape.dict, q2.shape.dict, keyedDictProps)
	}
	small := mustRun(t, rt, `var sm = {}; for (var i = 0; i < 10; i++) sm['s' + i] = i; sm`).obj()
	if small.shape.dict {
		t.Error("small keyed object should keep a shape")
	}
}

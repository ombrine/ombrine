package js

import (
	"fmt"
	"runtime"
	"testing"
	"unsafe"
)

// Sizes of the JS heap's building blocks. A page keeps hundreds of
// thousands of them alive: a few bytes more here are megabytes per tab.
// Raise a limit only with a measurement (cmd/membench).
func TestObjectModelSizes(t *testing.T) {
	for _, c := range []struct {
		name string
		got  uintptr
		max  uintptr
	}{
		{"Shape", unsafe.Sizeof(Shape{}), 80},
		{"shapeProp", unsafe.Sizeof(shapeProp{}), 32},
		{"shapeLineage", unsafe.Sizeof(shapeLineage{}), 40},
		{"Object", unsafe.Sizeof(Object{}), 120},
		{"funcData", unsafe.Sizeof(funcData{}), 72},
		{"closure2", unsafe.Sizeof(closure2{}), 256},
		{"closure4", unsafe.Sizeof(closure4{}), 320},
		{"Symbol", unsafe.Sizeof(Symbol{}), 16},
		{"accessor", unsafe.Sizeof(accessor{}), 16},
	} {
		if c.got > c.max {
			t.Errorf("sizeof(%s) = %d bytes, want at most %d", c.name, c.got, c.max)
		}
	}
}

// shapeModel checks a shape's lookups against a plain scan of its props.
func checkShapeLookups(t *testing.T, s *Shape, extra []PropertyKey) {
	t.Helper()
	want := func(k PropertyKey) int {
		for i := len(s.props) - 1; i >= 0; i-- {
			if p := s.props[i]; p.key == k && p.flags&pDeleted == 0 {
				return i
			}
		}
		return -1
	}
	for i := range s.props {
		if p := s.props[i]; p.flags&pDeleted == 0 {
			if got := s.lookup(p.key); got != want(p.key) {
				t.Fatalf("lookup(%q) = %d, want %d (shape of %d props)", p.key.String(), got, want(p.key), len(s.props))
			}
		}
	}
	for _, k := range extra {
		if got := s.lookup(k); got != want(k) {
			t.Fatalf("lookup(%q) = %d, want %d (shape of %d props)", k.String(), got, want(k), len(s.props))
		}
	}
}

func TestShapeIndexChains(t *testing.T) {
	root := newRootShape()
	syms := []*Symbol{NewSymbol("a"), NewSymbol("a"), NewSymbol(""), SymIterator, {}, {}}
	key := func(i int) PropertyKey {
		switch {
		case i%7 == 3:
			return SymKey(syms[(i/7)%len(syms)])
		case i == 5:
			return wkey("")
		}
		return wkey(fmt.Sprintf("k%d", i))
	}
	absent := []PropertyKey{wkey("nope"), wkey(""), SymKey(NewSymbol("a")), SymKey(SymSpecies), wkey("k"), wkey("k1000")}
	// a chain, checked at every length (short shapes share the array, and
	// its index, with the longer ones)
	var chain []*Shape
	s := root
	seen := map[PropertyKey]bool{}
	for i := 0; i < 64; i++ {
		k := key(i)
		if seen[k] {
			continue
		}
		seen[k] = true
		s = s.withProp(k, pDefault)
		chain = append(chain, s)
		if again := chain[len(chain)-1]; len(chain) > 1 && chain[len(chain)-2].withProp(k, pDefault) != again {
			t.Fatalf("transition %d not reused", i)
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		checkShapeLookups(t, chain[i], absent)
	}
	for _, c := range chain {
		checkShapeLookups(t, c, absent)
	}
	// siblings: forks copy the array and get their own index
	for at := 0; at < len(chain); at += 5 {
		f := chain[at]
		for j := 0; j < 20; j++ {
			f = f.withProp(wkey(fmt.Sprintf("fork%d_%d", at, j)), propFlags(j%4)|pEnumerable)
			checkShapeLookups(t, f, absent)
			checkShapeLookups(t, chain[at], append(absent, wkey(fmt.Sprintf("fork%d_%d", at, j))))
		}
		if !chain[at].hasTransition(wkey(fmt.Sprintf("fork%d_0", at)), pEnumerable) {
			t.Errorf("fork transition at %d not found", at)
		}
		if chain[at].hasTransition(wkey(fmt.Sprintf("fork%d_0", at)), pDefault) || chain[at].hasTransition(wkey("zzz"), pDefault) {
			t.Errorf("unexpected transition at %d", at)
		}
	}
	checkShapeLookups(t, chain[len(chain)-1], absent)
}

func TestShapeIndexDictionary(t *testing.T) {
	rt := New()
	o := rt.NewObject()
	o.ensureDict()
	model := map[string]int{}
	get := func(k string) (int, bool) {
		v, ok := o.getOwnDataNoSide(wkey(k))
		if !ok {
			return 0, false
		}
		return int(v.num), true
	}
	check := func(step int) {
		t.Helper()
		n := 0
		for _, p := range o.shape.props {
			if p.flags&pDeleted == 0 {
				n++
			}
		}
		if n != len(model) {
			t.Fatalf("step %d: %d live props, want %d", step, n, len(model))
		}
		for k, v := range model {
			if got, ok := get(k); !ok || got != v {
				t.Fatalf("step %d: %q = %d,%v, want %d", step, k, got, ok, v)
			}
		}
	}
	// adds, deletes and re-adds, including the empty key (a deleted entry
	// has an empty key too) and enough churn to compact and rebuild
	x := uint32(1)
	for step := 0; step < 6000; step++ {
		x = x*1664525 + 1013904223
		k := fmt.Sprintf("p%d", (x>>8)%300)
		if (x>>8)%300 == 7 {
			k = ""
		}
		if _, ok := model[k]; ok && x>>30 != 0 {
			if !o.ordinaryDelete(wkey(k)) {
				t.Fatalf("delete %q failed", k)
			}
			delete(model, k)
		} else {
			o.setOwn(wkey(k), Int(step), pDefault)
			model[k] = step
		}
		if _, ok := get("absent"); ok {
			t.Fatalf("step %d: absent key found", step)
		}
		if _, ok := model[""]; !ok {
			if _, found := get(""); found {
				t.Fatalf("step %d: empty key found after delete", step)
			}
		}
		if step%97 == 0 {
			check(step)
		}
	}
	check(-1)
}

// Many symbol keys must not collide into one probe run (symbols have ids).
func TestShapeIndexManySymbols(t *testing.T) {
	rt := New()
	o := rt.NewObject()
	const n = 20000
	syms := make([]*Symbol, n)
	for i := range syms {
		syms[i] = NewSymbol("")
		o.setOwn(SymKey(syms[i]), Int(i), pDefault)
	}
	for i, s := range syms {
		if v, ok := o.getOwnDataNoSide(SymKey(s)); !ok || int(v.num) != i {
			t.Fatalf("symbol %d: %v %v", i, v.num, ok)
		}
	}
	l := o.shape.lin
	if l == nil || len(l.tab) > 4*n {
		t.Fatalf("index table has %d entries for %d props", len(l.tab), n)
	}
}

// The lookup index of a big shape must stay small.
func TestShapeIndexBytes(t *testing.T) {
	rt := New()
	const objs, props = 200, 300
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	keep := make([]*Object, objs)
	for i := range keep {
		keep[i] = rt.NewObject()
		keep[i].ensureDict()
		for j := 0; j < props; j++ {
			keep[i].setOwn(wkey(fmt.Sprintf("property%d", j)), Int(j), pDefault)
		}
	}
	before := heap()
	for _, o := range keep {
		if o.shape.lookup(wkey("property7")) != 7 {
			t.Fatal("lookup failed")
		}
	}
	per := (int64(heap()) - int64(before)) / (objs * props)
	runtime.KeepAlive(keep)
	if per > 16 {
		t.Errorf("the lookup index costs %d bytes per property, want at most 16", per)
	}
}

// heapPerItem is the live Go heap a script's n items cost each.
func heapPerItem(t *testing.T, n int, src string) float64 {
	t.Helper()
	rt := New()
	if _, err := rt.RunScript("warm", "var keep = new Array("+fmt.Sprint(n)+"); function fill(n) { for (var i = 0; i < n; i++) keep[i] = 0; } fill("+fmt.Sprint(n)+")"); err != nil {
		t.Fatal(err)
	}
	// two collections each time: what weak pointers and cleanups hold
	// goes with the second
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m0)
	if _, err := rt.RunScript("t", src+"; fill("+fmt.Sprint(n)+")"); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m1)
	runtime.KeepAlive(rt)
	return (float64(m1.HeapAlloc) - float64(m0.HeapAlloc)) / float64(n)
}

// Go heap bytes per empty object, small object and closure: the limits
// are the current costs (allocation size classes included) plus a few
// percent, so that a field added to Object, funcData or the closure
// blocks, or a larger first slots allocation, shows up here.
func TestHeapBytesPerObject(t *testing.T) {
	const n = 20000
	for _, c := range []struct {
		name, src string
		max       float64
	}{
		{"empty object", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = {}; }", 132},
		{"object with 2 properties", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = {a: i, b: i}; }", 196},
		{"object with 4 properties", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = {a: i, b: i, c: i, d: i}; }", 260},
		{"object with 9 assigned properties", "fill = function(n) { for (var i = 0; i < n; i++) { var o = {}; o.a = o.b = o.c = o.d = o.e = o.f = o.g = o.h = o.i = i; keep[i] = o; } }", 660},
		{"arrow closure", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = () => 1; }", 260},
		{"function closure", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = function() {}; }", 328},
		{"method closure and its home object", "fill = function(n) { for (var i = 0; i < n; i++) keep[i] = {m() {}}.m; }", 456},
	} {
		got := heapPerItem(t, n, c.src)
		t.Logf("%s: %.0f bytes", c.name, got)
		if got > c.max {
			t.Errorf("%s: %.0f bytes of Go heap each, limit %.0f", c.name, got, c.max)
		}
	}
}

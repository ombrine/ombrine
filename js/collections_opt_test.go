package js

import (
	"math"
	"math/big"
	"reflect"
	"runtime"
	"sync"
	"testing"
)

func TestJSStringCL1Layout(t *testing.T) {
	rt := reflect.TypeOf(jsString{})
	if rt.Size() > 80 {
		t.Errorf("sizeof(jsString) = %d, want <= 80", rt.Size())
	}
	for _, name := range []string{"s", "left", "n", "nb", "u", "hash", "ascii"} {
		f, ok := rt.FieldByName(name)
		if !ok {
			t.Fatalf("jsString missing field %s", name)
		}
		end := f.Offset + f.Type.Size()
		if f.Offset >= 64 || end > 64 {
			t.Errorf("jsString.%s spans [%d, %d), want inside Cache Line 1 (< 64)", name, f.Offset, end)
		}
	}
	s := newFlatString("hello")
	if s.At(0) != 'h' || s.At(4) != 'o' {
		t.Fatalf("At mismatch on flat ASCII string")
	}
}

func TestJSStringHashCode(t *testing.T) {
	flat := newFlatString("hello world, this is a longer string to test ropes!")
	left := newFlatString("hello world, this is a ")
	right := newFlatString("longer string to test ropes!")
	rope := concatStrings(left, right)
	if !rope.isRope() {
		// Force a genuine rope node if short-concat flattened it.
		rope = &jsString{left: left, right: right, n: left.n + right.n, nb: left.nb + right.nb, ascii: true}
	}

	hFlat := flat.hashCode()
	hRope := rope.hashCode()
	if hFlat == 0 {
		t.Fatalf("expected non-zero hash for flat string")
	}
	if hFlat != hRope {
		t.Fatalf("rope hash %#x != flat hash %#x", hRope, hFlat)
	}
	if got := flat.hash.Load(); got != hFlat {
		t.Fatalf("hash not cached on flat string: got %#x want %#x", got, hFlat)
	}
	if got := rope.hash.Load(); got != hRope {
		t.Fatalf("hash not cached on rope string: got %#x want %#x", got, hRope)
	}

	// Non-ASCII units-only string vs flat string.
	nonASCIIFlat := newStringFromGo("café 日本語 😀")
	nonASCIIUnits := newStringFromUnits(append([]uint16(nil), nonASCIIFlat.units()...))
	if !nonASCIIUnits.unitsOnly() {
		t.Fatalf("expected units-only string")
	}
	if h1, h2 := nonASCIIFlat.hashCode(), nonASCIIUnits.hashCode(); h1 != h2 {
		t.Fatalf("units-only hash %#x != flat hash %#x", h2, h1)
	}

	// Surrogate pair joined across a rope seam vs direct code point.
	hi := newStringFromUnits([]uint16{0xD800})
	lo := newStringFromUnits([]uint16{0xDC00})
	joinedRope := &jsString{left: hi, right: lo, n: 2, nb: 6, ascii: false}
	direct := newStringFromGo("\U00010000")
	if h1, h2 := joinedRope.hashCode(), direct.hashCode(); h1 != h2 {
		t.Fatalf("joined surrogate rope hash %#x != direct hash %#x", h1, h2)
	}

	// Concurrent hashCode calls on shared strings must be race-free and consistent.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if emptyString.hashCode() == 0 {
				t.Errorf("emptyString hashCode == 0")
			}
			for i := range strCache {
				if strCache[i].hashCode() == 0 {
					t.Errorf("strCache[%d] hashCode == 0", i)
				}
			}
		}()
	}
	wg.Wait()
}

func TestOrderedMapKeySemantics(t *testing.T) {
	rt := New()
	m := newOrderedMap()

	// -0 and +0 normalize to +0 and map to the same entry.
	negZero := math.Copysign(0, -1)
	if !m.set(Number(negZero), Int(1)) {
		t.Fatal("expected insert for -0")
	}
	if v, ok := m.get(Number(0)); !ok || v.Float() != 1 {
		t.Fatalf("get(+0) = (%v, %v), want (1, true)", v, ok)
	}
	if m.set(Number(0), Int(2)) {
		t.Fatal("expected update, not insert, for +0")
	}
	if v, ok := m.get(Number(negZero)); !ok || v.Float() != 2 {
		t.Fatalf("get(-0) = (%v, %v), want (2, true)", v, ok)
	}
	// Stored key must be +0 (not -0).
	it := m.newIter()
	k0, _, ok := it.step()
	it.close()
	if !ok || k0.kind != KindNumber || k0.num != 0 || math.Signbit(k0.num) {
		t.Fatalf("stored zero key = %v (signbit=%v), want +0", k0, math.Signbit(k0.num))
	}

	// Canonical and non-canonical NaNs map to the same entry.
	nan1 := Number(math.NaN())
	nan2 := Number(math.Float64frombits(0xfff8000000000001))
	nan3 := Number(math.Float64frombits(0x7ff8000000001234))
	if !m.set(nan1, Int(10)) {
		t.Fatal("expected insert for NaN")
	}
	if v, ok := m.get(nan2); !ok || v.Float() != 10 {
		t.Fatalf("get(nan2) = (%v, %v), want (10, true)", v, ok)
	}
	if m.set(nan3, Int(11)) {
		t.Fatal("expected update for nan3")
	}
	if v, ok := m.get(nan1); !ok || v.Float() != 11 {
		t.Fatalf("get(nan1) = (%v, %v), want (11, true)", v, ok)
	}

	// Strings: flat, rope, units-only, and cross-type distinctness.
	sFlat := strVal(newFlatString("alpha-beta-gamma-delta-epsilon-zeta-eta-theta"))
	sLeft := newFlatString("alpha-beta-gamma-delta-")
	sRight := newFlatString("epsilon-zeta-eta-theta")
	sRope := strVal(&jsString{left: sLeft, right: sRight, n: sLeft.n + sRight.n, nb: sLeft.nb + sRight.nb, ascii: true})
	m.set(sFlat, Int(20))
	if v, ok := m.get(sRope); !ok || v.Float() != 20 {
		t.Fatalf("get(rope) = (%v, %v), want (20, true)", v, ok)
	}

	// Objects and symbols compare by identity.
	o1 := rt.NewObject().Value()
	o2 := rt.NewObject().Value()
	m.set(o1, Int(30))
	if !m.has(o1) || m.has(o2) {
		t.Fatal("object key identity mismatch")
	}
	sym1 := symVal(NewSymbol("x"))
	sym2 := symVal(NewSymbol("x"))
	m.set(sym1, Int(40))
	if !m.has(sym1) || m.has(sym2) {
		t.Fatal("symbol key identity mismatch")
	}

	// BigInt: value equality across distinct *big.Int instances, multi-word, and sign.
	b1 := new(big.Int)
	b1.SetString("12345678901234567890123456789012345678901234567890", 10)
	b2 := new(big.Int).Set(b1)
	bNeg := new(big.Int).Neg(b1)
	m.set(bigVal(b1), Int(50))
	if v, ok := m.get(bigVal(b2)); !ok || v.Float() != 50 {
		t.Fatalf("get(b2) = (%v, %v), want (50, true)", v, ok)
	}
	if m.has(bigVal(bNeg)) {
		t.Fatal("negative BigInt collided with positive BigInt")
	}
	m.set(bigVal(big.NewInt(0)), Int(51))
	if v, ok := m.get(bigVal(new(big.Int).Neg(big.NewInt(0)))); !ok || v.Float() != 51 {
		t.Fatalf("get(-0n) = (%v, %v), want (51, true)", v, ok)
	}

	// Cross-type distinctness: 0 vs 0n vs false vs "" vs null vs undefined.
	m.set(Bool(false), Int(60))
	m.set(Bool(true), Int(61))
	m.set(Undefined, Int(62))
	m.set(Null, Int(63))
	m.set(strVal(emptyString), Int(64))
	m.set(strVal(newFlatString("0")), Int(65))
	checks := []struct {
		k    Value
		want float64
	}{
		{Number(0), 2},
		{bigVal(big.NewInt(0)), 51},
		{Bool(false), 60},
		{Bool(true), 61},
		{Undefined, 62},
		{Null, 63},
		{strVal(emptyString), 64},
		{strVal(newFlatString("0")), 65},
	}
	for _, tc := range checks {
		v, ok := m.get(tc.k)
		if !ok || v.Float() != tc.want {
			t.Fatalf("get(%v) = (%v, %v), want (%v, true)", tc.k, v, ok, tc.want)
		}
	}
}

func TestMapMutationDuringIteration(t *testing.T) {
	rt := New()
	src := `
	function eq(a, b) {
		if (a.length !== b.length) return false;
		for (let i = 0; i < a.length; i++) {
			if (a[i] !== b[i]) return false;
		}
		return true;
	}

	// 1. Delete current and next during iteration.
	{
		const m = new Map([["a", 1], ["b", 2], ["c", 3], ["d", 4]]);
		const seen = [];
		for (const [k, v] of m) {
			seen.push(k + ":" + v);
			if (k === "a") {
				m.delete("a");
				m.delete("b");
			}
		}
		if (!eq(seen, ["a:1", "c:3", "d:4"])) {
			throw new Error("case 1 failed: " + JSON.stringify(seen));
		}
	}

	// 2. Delete and re-insert current key: must visit again at the end.
	{
		const m = new Map([["a", 1], ["b", 2], ["c", 3]]);
		const seen = [];
		let reinserted = false;
		for (const [k, v] of m) {
			seen.push(k + ":" + v);
			if (k === "a" && !reinserted) {
				reinserted = true;
				m.delete("a");
				m.set("a", 10);
			}
		}
		if (!eq(seen, ["a:1", "b:2", "c:3", "a:10"])) {
			throw new Error("case 2 failed: " + JSON.stringify(seen));
		}
	}

	// 3. clear() during iteration + re-insert: must visit newly added entries.
	{
		const m = new Map([["a", 1], ["b", 2], ["c", 3]]);
		const seen = [];
		let cleared = false;
		for (const [k, v] of m) {
			seen.push(k + ":" + v);
			if (!cleared) {
				cleared = true;
				m.clear();
				m.set("x", 9);
				m.set("y", 8);
			}
		}
		if (!eq(seen, ["a:1", "x:9", "y:8"])) {
			throw new Error("case 3 failed: " + JSON.stringify(seen));
		}
	}

	// 4. clear() without re-insert terminates iterator; later set does NOT revive it.
	{
		const m = new Map([["a", 1], ["b", 2]]);
		const it = m.keys();
		if (it.next().value !== "a") throw new Error("case 4a");
		m.clear();
		if (!it.next().done) throw new Error("case 4b");
		m.set("c", 3);
		if (!it.next().done) throw new Error("case 4c");
	}

	// 5. Force multiple compactions while TWO iterators are active at different positions.
	{
		const m = new Map();
		for (let i = 0; i < 40; i++) m.set("k" + i, i);
		const it1 = m.keys();
		const it2 = m.keys();
		// Advance it1 by 5, it2 by 20.
		const s1 = [];
		const s2 = [];
		for (let i = 0; i < 5; i++) s1.push(it1.next().value);
		for (let i = 0; i < 20; i++) s2.push(it2.next().value);

		// Delete even keys 0..38 (20 deletes -> triggers compaction at 50%).
		for (let i = 0; i < 40; i += 2) m.delete("k" + i);
		// Add and delete churn to trigger additional compactions.
		for (let round = 0; round < 5; round++) {
			for (let j = 0; j < 20; j++) m.set("tmp" + round + "_" + j, j);
			for (let j = 0; j < 20; j++) m.delete("tmp" + round + "_" + j);
		}
		m.set("tail", 999);

		for (let r = it1.next(); !r.done; r = it1.next()) s1.push(r.value);
		for (let r = it2.next(); !r.done; r = it2.next()) s2.push(r.value);

		const want1 = ["k0", "k1", "k2", "k3", "k4"];
		for (let i = 5; i < 40; i += 2) want1.push("k" + i);
		want1.push("tail");
		if (!eq(s1, want1)) {
			throw new Error("case 5 it1 failed: got " + JSON.stringify(s1) + " want " + JSON.stringify(want1));
		}

		const want2 = [];
		for (let i = 0; i < 20; i++) want2.push("k" + i);
		for (let i = 21; i < 40; i += 2) want2.push("k" + i);
		want2.push("tail");
		if (!eq(s2, want2)) {
			throw new Error("case 5 it2 failed: got " + JSON.stringify(s2) + " want " + JSON.stringify(want2));
		}
	}

	// 6. Set.prototype.intersection when other.has mutates this Set and forces compaction.
	{
		const s = new Set();
		for (let i = 0; i < 30; i++) s.add(i);
		const other = {
			size: 100,
			has(v) {
				if (v === 0) {
					for (let j = 0; j < 20; j++) s.delete(j);
				}
				return v % 2 === 0;
			},
			keys() { return [][Symbol.iterator](); },
		};
		const inter = [...s.intersection(other)];
		const want = [0, 20, 22, 24, 26, 28];
		if (!eq(inter, want)) {
			throw new Error("case 6 failed: " + JSON.stringify(inter));
		}
	}

	// 7. forEach exception cleans up active iterator cleanly.
	{
		const m = new Map([["a", 1], ["b", 2]]);
		try {
			m.forEach((v, k) => {
				if (k === "a") throw new Error("stop");
			});
		} catch (e) {
			if (e.message !== "stop") throw e;
		}
	}

	// 8. Map.prototype.get / has fastcall path with string and number keys.
	{
		const m = new Map();
		for (let i = 0; i < 100; i++) {
			m.set("key_" + i, i * 3);
			m.set(i, i * 5);
		}
		m.set(-0, 777);
		m.set(NaN, 888);
		for (let i = 0; i < 100; i++) {
			if (!m.has("key_" + i) || m.get("key_" + i) !== i * 3) {
				throw new Error("case 8 str mismatch at " + i);
			}
			if (!m.has(i) || m.get(i) !== (i === 0 ? 777 : i * 5)) {
				throw new Error("case 8 num mismatch at " + i);
			}
		}
		if (m.get(-0) !== 777 || m.get(+0) !== 777 || m.get(NaN) !== 888) {
			throw new Error("case 8 special num mismatch");
		}
		if (m.has("missing") || m.get("missing") !== undefined) {
			throw new Error("case 8 missing mismatch");
		}
	}

	// 9. Held iterator across many clear/compact cycles stays valid and bounded.
	{
		const m = new Map([["init", 1]]);
		const it = m.keys();
		if (it.next().value !== "init") throw new Error("case 9a");
		for (let r = 0; r < 500; r++) {
			for (let j = 0; j < 20; j++) m.set(j, j);
			for (let j = 0; j < 20; j++) m.delete(j);
			m.set("x", 1);
			m.clear();
		}
		m.set("final", 42);
		if (it.next().value !== "final") throw new Error("case 9b");
		if (!it.next().done) throw new Error("case 9c");
	}
	"ok";
	`
	v, err := rt.RunScript("map_iter_test.js", src)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	if v.StringValue() != "ok" {
		t.Fatalf("got %q, want ok", v.StringValue())
	}
}

func TestOrderedMapCompactionMemoryBound(t *testing.T) {
	m := newOrderedMap()
	// Repeated insert + delete keeping 0 live items.
	for i := 0; i < 10000; i++ {
		k := Int(i)
		m.set(k, k)
		if !m.delete(k) {
			t.Fatalf("delete failed at %d", i)
		}
	}
	if m.size != 0 {
		t.Fatalf("size = %d, want 0", m.size)
	}
	if len(m.entries) > 16 || cap(m.entries) > 64 {
		t.Fatalf("entries not bounded: len=%d cap=%d", len(m.entries), cap(m.entries))
	}
	if len(m.buckets) > 32 {
		t.Fatalf("buckets not bounded: len=%d", len(m.buckets))
	}

	// Grow to 2000 entries, then delete 1995: entries and buckets must shrink.
	for i := 0; i < 2000; i++ {
		m.set(Int(i), Int(i*2))
	}
	for i := 0; i < 1995; i++ {
		if !m.delete(Int(i)) {
			t.Fatalf("delete(%d) failed", i)
		}
	}
	if m.size != 5 {
		t.Fatalf("size = %d, want 5", m.size)
	}
	if len(m.entries) > 16 || cap(m.entries) > 64 {
		t.Fatalf("entries did not shrink: len=%d cap=%d", len(m.entries), cap(m.entries))
	}
	if len(m.buckets) > 32 {
		t.Fatalf("buckets did not shrink: len=%d", len(m.buckets))
	}
	for i := 1995; i < 2000; i++ {
		v, ok := m.get(Int(i))
		if !ok || v.Float() != float64(i*2) {
			t.Fatalf("get(%d) = (%v, %v), want (%d, true)", i, v, ok, i*2)
		}
	}

	// Repeated churn keeping 5 live items after an iterator completed.
	it := m.newIter()
	for _, _, ok := it.step(); ok; _, _, ok = it.step() {
	}
	if len(m.iters) != 0 {
		t.Fatalf("len(m.iters)=%d after completed iter", len(m.iters))
	}
	for i := 0; i < 5000; i++ {
		k := Int(10000 + i)
		m.set(k, k)
		m.delete(k)
	}
	if m.size != 5 || len(m.entries) > 16 || cap(m.entries) > 64 {
		t.Fatalf("after churn: size=%d len=%d cap=%d", m.size, len(m.entries), cap(m.entries))
	}

	// Abandoned iterators (e.g. break from for..of) must be reclaimed via weak
	// pointers so m.iters stays bounded and does not leak.
	for i := 0; i < 500; i++ {
		abandoned := m.newIter()
		_, _, _ = abandoned.step()
	}
	runtime.GC()
	runtime.GC()
	m.pruneIters()
	if len(m.iters) != 0 {
		t.Fatalf("abandoned iterators leaked: len(m.iters)=%d, want 0", len(m.iters))
	}
}

func TestOrderedMapZeroAllocLookup(t *testing.T) {
	if reviewRace {
		t.Skip("skipping alloc count check under -race")
	}
	rt := New()
	m := newOrderedMap()
	strKeys := make([]Value, 64)
	numKeys := make([]Value, 64)
	for i := 0; i < 64; i++ {
		s := newFlatString("benchmark-key-" + string(rune('a'+i%26)) + string(rune('0'+i/26)))
		strKeys[i] = strVal(s)
		numKeys[i] = Int(i)
		m.set(strKeys[i], Int(i))
		m.set(numKeys[i], Int(i+100))
	}
	objKey := rt.NewObject().Value()
	symKey := symVal(NewSymbol("bench"))
	bigKey := bigVal(big.NewInt(123456789))
	m.set(objKey, Int(1))
	m.set(symKey, Int(2))
	m.set(bigKey, Int(3))

	missStr := strVal(newFlatString("benchmark-key-missing"))
	missStr.str().hashCode()
	missNum := Int(99999)

	allocs := testing.AllocsPerRun(100, func() {
		for i := range strKeys {
			if v, ok := m.get(strKeys[i]); !ok || v.num != float64(i) {
				t.Fatal("str get mismatch")
			}
			if !m.has(strKeys[i]) {
				t.Fatal("str has mismatch")
			}
		}
		for i := range numKeys {
			if v, ok := m.get(numKeys[i]); !ok || v.num != float64(i+100) {
				t.Fatal("num get mismatch")
			}
			if !m.has(numKeys[i]) {
				t.Fatal("num has mismatch")
			}
		}
		if _, ok := m.get(objKey); !ok {
			t.Fatal("obj get mismatch")
		}
		if _, ok := m.get(symKey); !ok {
			t.Fatal("sym get mismatch")
		}
		if _, ok := m.get(bigKey); !ok {
			t.Fatal("big get mismatch")
		}
		if m.has(missStr) || m.has(missNum) {
			t.Fatal("unexpected hit")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/run for Map get/has, got %.2f", allocs)
	}
}

package js

import (
	"runtime"
	"testing"
)

// TestMemCalibration compares measured sizes with the real Go heap growth.
func TestMemCalibration(t *testing.T) {
	cases := []string{
		`var a = []; function* g() { yield 1; yield 2 } for (var i = 0; i < 100000; i++) { var it = g(); it.next(); a.push(it) }`,
		`var a = []; for (var i = 0; i < 100000; i++) a.push({x: i, y: "s" + i})`,
		`var a = []; for (var i = 0; i < 100000; i++) { let b = i; a.push(() => b) }`,
		`var a = []; for (var i = 0; i < 100000; i++) a.push(new Map([[i, i]]))`,
		`var a = []; for (var i = 0; i < 100000; i++) a.push(new Promise(() => {}))`,
		`var a = []; for (var i = 0; i < 100000; i++) a.push([1, 2, 3])`,
		`var p = new Promise(() => {}); for (var i = 0; i < 100000; i++) p.then(() => {})`,
		`var a = []; function f(n) { return n ? f(n - 1) : new Error("x") } for (var i = 0; i < 10000; i++) a.push(f(50))`,
	}
	for _, src := range cases {
		rt := New()
		rt.SetMemoryLimit(0)
		base := rt.MeasureMemory()
		runtime.GC()
		h0 := liveHeapBytes()
		if _, err := rt.RunScript("c.js", src); err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		h1 := liveHeapBytes()
		m := rt.MeasureMemory() - base
		t.Logf("heap +%7d KB measured +%7d KB  (%.2f)  %s", (h1-h0)>>10, m>>10, float64(m)/float64(h1-h0), src[:40])
		runtime.KeepAlive(rt)
	}
}

// TestAuditSubstringAccounting (external security review, P2): a short
// substring must not pin its parent's large arrays unaccounted.
func TestAuditSubstringAccounting(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(0)
	baseline := rt.MeasureMemory()
	runtime.GC()
	before := liveHeapBytes()
	_, err := rt.RunScript("audit", `var kept = []; for (var i = 0; i < 16; i++) kept.push(('é'.repeat(1048576)).slice(1, 2));`)
	if err != nil {
		t.Fatal(err)
	}
	measured := rt.MeasureMemory() - baseline
	runtime.GC()
	actual := liveHeapBytes() - before
	runtime.KeepAlive(rt)
	t.Logf("retained heap growth=%d, accounted growth=%d", actual, measured)
	if actual > 16<<20 && measured < 1<<20 {
		t.Fatalf("retained substring backing arrays escape accounting")
	}
}

// TestSharedStringBackingAccounting: strings that share arrays (large
// substrings, which keep sharing their parent's data, and append-buffer
// prefixes) are charged for the whole arrays they keep alive.
func TestSharedStringBackingAccounting(t *testing.T) {
	cases := []string{
		// non-ASCII: substrings share the parent's UTF-16 array
		`var kept = []; for (var i = 0; i < 16; i++) kept.push(('é'.repeat(1048576)).slice(1, 200000));`,
		// ASCII with a UTF-16 view (made by a regexp exec): bytes and units shared
		`var kept = []; for (var i = 0; i < 16; i++) { var s = 'ab'.repeat(524288) + i; /x/.test(s); kept.push(s.slice(3, 200000)); }`,
		// append-buffer prefixes
		`var kept = []; for (var i = 0; i < 64; i++) { var s = "p" + i; for (var j = 0; j < 16000; j++) s += "xyzw"; kept.push(s); }`,
	}
	for _, src := range cases {
		rt := New()
		rt.SetMemoryLimit(0)
		base := rt.MeasureMemory()
		runtime.GC()
		h0 := liveHeapBytes()
		if _, err := rt.RunScript("c.js", src); err != nil {
			t.Fatal(err)
		}
		m := rt.MeasureMemory() - base
		runtime.GC()
		h := liveHeapBytes() - h0
		runtime.KeepAlive(rt)
		t.Logf("heap +%d KB measured +%d KB  %s", h>>10, m>>10, src[:50])
		if h > 4<<20 && m < h/2 {
			t.Errorf("retained %d KB but measured %d KB: %s", h>>10, m>>10, src)
		}
	}
}

package js

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/sharedmem"
)

func atomicsRun(t *testing.T, rt *Runtime, src string) Value {
	t.Helper()
	v, err := rt.RunScript("t.js", src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return v
}

func atomicsStr(t *testing.T, rt *Runtime, src string) string {
	t.Helper()
	s, err := rt.ToString(atomicsRun(t, rt, src))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAtomicsSemantics(t *testing.T) {
	rt := New()
	cases := []struct{ src, want string }{
		{`Object.prototype.toString.call(Atomics)`, "[object Atomics]"},
		{`var s = new Int32Array(new SharedArrayBuffer(16)); [Atomics.add(s,0,5), Atomics.sub(s,0,2), Atomics.load(s,0)].join()`, "0,5,3"},
		{`[Atomics.or(s,1,6), Atomics.and(s,1,3), Atomics.xor(s,1,1), Atomics.load(s,1)].join()`, "0,6,2,3"},
		{`[Atomics.exchange(s,2,7), Atomics.compareExchange(s,2,7,9), Atomics.compareExchange(s,2,1,4), s[2]].join()`, "0,7,9,9"},
		{`Object.is(Atomics.store(s,3,-0), 0) && Atomics.store(s,3,3.7) === 3 && s[3] === 3`, "true"},
		{`var u8 = new Uint8Array(new SharedArrayBuffer(8)); [Atomics.add(u8,0,300), Atomics.sub(u8,1,1), u8[1]].join()`, "0,0,255"},
		{`var i8 = new Int8Array(new SharedArrayBuffer(8)); Atomics.compareExchange(i8,0,0,-1); Atomics.compareExchange(i8,0,-1,5) + "," + i8[0]`, "-1,5"},
		{`var b = new BigInt64Array(new SharedArrayBuffer(16)); [Atomics.add(b,0,-1n), Atomics.load(b,0), Atomics.exchange(b,1,2n**63n)].join()`, "0,-1,0"},
		{`Atomics.load(b,1)`, "-9223372036854775808"},
		{`var bu = new BigUint64Array(new SharedArrayBuffer(8)); Atomics.sub(bu,0,1n); Atomics.load(bu,0)`, "18446744073709551615"},
		// non-shared buffers: plain operations
		{`var p = new Int16Array(4); [Atomics.add(p,0,40000), p[0], Atomics.notify(new Int32Array(4),0)].join()`, "0,-25536,0"},
		{`[1,2,3,4,5,8].map(Atomics.isLockFree).join()`, "true,true,false,true,false,true"},
		{`Atomics.wait(s,0,1,0)+","+Atomics.wait(s,0,3,0)+","+Atomics.notify(s,0)`, "not-equal,timed-out,0"},
		{`var r = Atomics.waitAsync(s,0,1); r.async+","+r.value`, "false,not-equal"},
		{`var r = Atomics.waitAsync(s,0,3,0); r.async+","+r.value`, "false,timed-out"},
		{`Atomics.pause() === undefined && Atomics.pause(-0) === undefined`, "true"},
		// growable SharedArrayBuffer
		{`var g = new SharedArrayBuffer(4, {maxByteLength: 16}); var gt = new Int32Array(g); g.grow(12); [g.byteLength, gt.length, Atomics.add(gt,2,1), g.growable, g.maxByteLength].join()`, "12,3,0,true,16"},
		{`var sl = g.slice(4); Object.prototype.toString.call(sl) + sl.byteLength`, "[object SharedArrayBuffer]8"},
	}
	for _, c := range cases {
		if got := atomicsStr(t, rt, c.src); got != c.want {
			t.Errorf("%s = %q, want %q", c.src, got, c.want)
		}
	}
	errs := []struct{ src, want string }{
		{`Atomics.add(new Float32Array(new SharedArrayBuffer(8)),0,1)`, "TypeError: [object Float32Array] is not an integer typed array."},
		{`Atomics.add(new Uint8ClampedArray(4),0,1)`, "TypeError: [object Uint8ClampedArray] is not an integer typed array."},
		{`Atomics.load(s,4)`, "RangeError: Invalid atomic access index"},
		{`Atomics.wait(new Int32Array(4),0,0,0)`, "TypeError: [object Int32Array] is not a shared typed array."},
		{`Atomics.notify(new Int8Array(new SharedArrayBuffer(4)),0)`, "TypeError: [object Int8Array] is not an int32 or BigInt64 typed array."},
		{`Atomics.pause(1.5)`, "TypeError: Atomics.pause argument must be undefined or an integer"},
		{`var d = new ArrayBuffer(8); var di = new Int32Array(d); d.transfer(); Atomics.add(di,0,1)`, "TypeError: Cannot perform Atomics.add on a detached or out-of-bounds ArrayBuffer"},
		{`g.grow(8)`, "RangeError: SharedArrayBuffer.prototype.grow: Invalid length parameter"},
	}
	for _, c := range errs {
		_, err := rt.RunScript("e.js", c.src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", c.src, err, c.want)
		}
	}
	rt.SetCanBlock(false)
	if _, err := rt.RunScript("e.js", `Atomics.wait(s,0,3,0)`); err == nil || !strings.Contains(err.Error(), "Atomics.wait cannot be called in this context") {
		t.Errorf("CanBlock false: %v", err)
	}
	if rt.Agent().CanBlock() {
		t.Error("agent still can block")
	}
}

func TestSharedArrayBufferAPI(t *testing.T) {
	rt := New()
	o := atomicsRun(t, rt, `new SharedArrayBuffer(8)`).Object()
	b := o.SharedBuffer()
	if b == nil || b.Len() != 8 {
		t.Fatalf("SharedBuffer() = %v", b)
	}
	if atomicsRun(t, rt, `new ArrayBuffer(8)`).Object().SharedBuffer() != nil {
		t.Error("ArrayBuffer has a shared buffer")
	}
	if rt.NewSharedArrayBuffer(nil) != nil {
		t.Error("NewSharedArrayBuffer(nil) != nil")
	}
	rt2 := New()
	w := rt2.NewSharedArrayBuffer(b)
	rt2.Global().Set(rt2, "w", w.Value())
	atomicsRun(t, rt2, `Atomics.store(new Int32Array(w), 1, 42)`)
	rt.Global().Set(rt, "sab", o.Value())
	if got := atomicsStr(t, rt, `Atomics.load(new Int32Array(sab), 1)`); got != "42" {
		t.Errorf("cross-runtime store: %s", got)
	}
}

// Growth made through one Runtime is seen by another one's views.
func TestSharedGrowthAcrossRuntimes(t *testing.T) {
	b, err := sharedmem.New(8, 64, true)
	if err != nil {
		t.Fatal(err)
	}
	rt1, rt2 := New(), New()
	rt1.Global().Set(rt1, "sab", rt1.NewSharedArrayBuffer(b).Value())
	rt2.Global().Set(rt2, "sab", rt2.NewSharedArrayBuffer(b).Value())
	atomicsRun(t, rt2, `var t = new Int32Array(sab); var f = new Int32Array(sab, 0, 2); var dv = new DataView(sab)`)
	atomicsRun(t, rt1, `sab.grow(32); Atomics.store(new Int32Array(sab), 7, 9)`)
	if got := atomicsStr(t, rt2, `[sab.byteLength, t.length, f.length, dv.byteLength, Atomics.load(t, 7), t[7], new Int32Array(sab, 24, 2)[1]].join()`); got != "32,8,2,32,9,9,9" {
		t.Errorf("after growth: %s", got)
	}
	b.GrowTo(40)
	if got := atomicsStr(t, rt2, `Atomics.add(t, 9, 1) + "," + t.length + "," + sab.slice(36).byteLength`); got != "0,10,4" {
		t.Errorf("after host growth: %s", got)
	}
}

// Atomics.wait on one goroutine is woken by Atomics.notify on another.
func TestAtomicsWaitNotifyAcrossRuntimes(t *testing.T) {
	b, _ := sharedmem.New(16, 16, false)
	main, worker := New(), New()
	main.Global().Set(main, "sab", main.NewSharedArrayBuffer(b).Value())
	worker.Global().Set(worker, "sab", worker.NewSharedArrayBuffer(b).Value())
	res := make(chan string, 1)
	go func() {
		v, err := worker.RunScript("w.js", `var i = new Int32Array(sab); Atomics.add(i, 1, 1); Atomics.wait(i, 0, 0)`)
		if err != nil {
			res <- err.Error()
			return
		}
		s, _ := worker.ToString(v)
		res <- s
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		n := atomicsStr(t, main, `var i = new Int32Array(sab); Atomics.load(i, 1) === 1 ? Atomics.notify(i, 0, 1) : 0`)
		if n == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker never waited")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case r := <-res:
		if r != "ok" {
			t.Errorf("wait = %s", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wait not woken")
	}
}

// Interrupt wakes a blocked wait at once; the Runtime stays usable.
func TestAtomicsWaitInterrupt(t *testing.T) {
	rt := New()
	atomicsRun(t, rt, `var i = new Int32Array(new SharedArrayBuffer(8))`)
	b := atomicsSharedOf(t, rt, "i")
	errc := make(chan error, 1)
	go func() {
		_, err := rt.RunScript("w.js", `Atomics.wait(i, 0, 0)`)
		errc <- err
	}()
	for b.Waiters(0) == 0 {
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	rt.Interrupt("stop")
	select {
	case err := <-errc:
		if !IsInterrupted(err) {
			t.Fatalf("err = %v", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("interrupt took %v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("interrupt did not wake the wait")
	}
	if rt.Agent().Interrupted() {
		t.Error("agent still interrupted after the entry returned")
	}
	if got := atomicsStr(t, rt, `Atomics.wait(i, 0, 0, 10)`); got != "timed-out" {
		t.Errorf("after interrupt: %s", got)
	}
	// Interrupt before the wait: it returns at once
	rt.Interrupt("again")
	if _, err := rt.RunScript("w.js", `Atomics.wait(i, 0, 0)`); !IsInterrupted(err) {
		t.Errorf("pre-interrupted wait: %v", err)
	}
}

func atomicsSharedOf(t *testing.T, rt *Runtime, name string) *sharedmem.Buffer {
	t.Helper()
	v, err := rt.Global().Get(rt, name)
	if err != nil {
		t.Fatal(err)
	}
	return v.Object().ViewedBuffer().SharedBuffer()
}

// Time blocked in Atomics.wait does not count toward the time limit.
func TestAtomicsWaitTimeLimit(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(150 * time.Millisecond)
	atomicsRun(t, rt, `var i = new Int32Array(new SharedArrayBuffer(8))`)
	if got := atomicsStr(t, rt, `Atomics.wait(i, 0, 0, 400) + Atomics.wait(i, 0, 0, 100)`); got != "timed-outtimed-out" {
		t.Errorf("wait under time limit: %s", got)
	}
	start := time.Now()
	_, err := rt.RunScript("loop.js", `Atomics.wait(i, 0, 0, 100); for (;;) {}`)
	if !IsInterrupted(err) {
		t.Fatalf("busy loop: %v", err)
	}
	if d := time.Since(start); d < 200*time.Millisecond || d > 5*time.Second {
		t.Errorf("time limit fired after %v (want ~250ms)", d)
	}
}

func TestAtomicsWaitAsync(t *testing.T) {
	// with a task poster
	rt := New()
	tasks := make(chan func(), 16)
	rt.SetTaskPoster(func(fn func()) bool { tasks <- fn; return true })
	atomicsRun(t, rt, `var i = new Int32Array(new SharedArrayBuffer(8)); var out = [];
		var r = Atomics.waitAsync(i, 0, 0); r.value.then(v => out.push(v));
		Atomics.waitAsync(i, 1, 0, 20).value.then(v => out.push(v)); r.async`)
	b := atomicsSharedOf(t, rt, "i")
	go b.Notify(0, -1)
	for k := 0; k < 2; k++ {
		select {
		case fn := <-tasks:
			fn()
			rt.RunJobs()
		case <-time.After(10 * time.Second):
			t.Fatal("no settlement task")
		}
	}
	if got := atomicsStr(t, rt, `out.slice().sort().join()`); got != "ok,timed-out" {
		t.Errorf("waitAsync results: %s", got)
	}

	// without a poster: settled by RunJobs
	rt2 := New()
	atomicsRun(t, rt2, `var i = new Int32Array(new SharedArrayBuffer(8)); var res; Atomics.waitAsync(i, 0, 0).value.then(v => res = v)`)
	if n := atomicsSharedOf(t, rt2, "i").Notify(0, 1); n != 1 {
		t.Fatalf("notify woke %d", n)
	}
	rt2.RunJobs()
	if got := atomicsStr(t, rt2, `res`); got != "ok" {
		t.Errorf("waitAsync without poster: %s", got)
	}
}

// A dropped Runtime's pending waitAsync is cancelled when it is collected.
func TestAtomicsWaitAsyncDiscarded(t *testing.T) {
	b, _ := sharedmem.New(8, 8, false)
	func() {
		rt := New()
		rt.Global().Set(rt, "sab", rt.NewSharedArrayBuffer(b).Value())
		atomicsRun(t, rt, `Atomics.waitAsync(new Int32Array(sab), 0, 0)`)
	}()
	if b.Waiters(0) != 1 {
		t.Fatalf("waiters = %d", b.Waiters(0))
	}
	for k := 0; k < 50 && b.Waiters(0) != 0; k++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := b.Waiters(0); n != 0 {
		t.Errorf("waiter of a collected Runtime still queued (%d)", n)
	}
	rt := New()
	rt.Global().Set(rt, "sab", rt.NewSharedArrayBuffer(b).Value())
	atomicsRun(t, rt, `Atomics.waitAsync(new Int32Array(sab), 0, 0)`)
	rt.CancelAsyncWaits()
	if n := b.Waiters(0); n != 0 {
		t.Errorf("CancelAsyncWaits left %d waiters", n)
	}
}

// A SharedArrayBuffer's bytes count for its creator only.
func TestSharedArrayBufferAccounting(t *testing.T) {
	rt1, rt2 := New(), New()
	base1, base2 := rt1.MeasureMemory(), rt2.MeasureMemory()
	o := atomicsRun(t, rt1, `globalThis.sab = new SharedArrayBuffer(1 << 20, {maxByteLength: 8 << 20}); sab`).Object()
	rt2.Global().Set(rt2, "sab", rt2.NewSharedArrayBuffer(o.SharedBuffer()).Value())
	atomicsRun(t, rt2, `var dv = new DataView(sab); var p = Atomics.waitAsync(new Int32Array(sab), 0, 0)`)
	if d := rt1.MeasureMemory() - base1; d < 8<<20 {
		t.Errorf("creator accounts %d bytes, want the 8 MiB reservation", d)
	}
	if d := rt2.MeasureMemory() - base2; d > 1<<16 {
		t.Errorf("wrapper accounts %d bytes", d)
	}
	rt3 := New()
	rt3.SetMemoryLimit(4 << 20)
	if _, err := rt3.RunScript("big.js", `new SharedArrayBuffer(0, {maxByteLength: 64 << 20})`); err == nil {
		t.Error("reservation over the memory limit accepted")
	}
	if _, err := rt3.RunScript("big.js", `new SharedArrayBuffer(0, {maxByteLength: 2 ** 32})`); err == nil || !strings.Contains(err.Error(), "RangeError") {
		t.Errorf("4 GiB reservation: %v", err)
	}
}

// A fixed-length wrapper over a growable store keeps its length.
func TestFixedSharedArrayBuffer(t *testing.T) {
	b, _ := sharedmem.New(8, 64, true)
	rt := New()
	f := rt.NewFixedSharedArrayBuffer(b, 8)
	if f.SharedBuffer() != b {
		t.Fatal("SharedBuffer mismatch")
	}
	rt.Global().Set(rt, "f", f.Value())
	rt.Global().Set(rt, "big", rt.NewFixedSharedArrayBuffer(b, 1000).Value())
	atomicsRun(t, rt, `var ft = new Int32Array(f)`)
	b.GrowTo(32)
	if got := atomicsStr(t, rt, `[f.byteLength, f.growable, f.maxByteLength, ft.length, big.byteLength, Atomics.add(ft, 1, 2), typeof f.grow].join()`); got != "8,false,8,2,8,0,function" {
		t.Errorf("fixed wrapper: %s", got)
	}
	if _, err := rt.RunScript("g.js", `f.grow(16)`); err == nil || !strings.Contains(err.Error(), "TypeError") {
		t.Errorf("grow on fixed wrapper: %v", err)
	}
	if v := b.Load(4, 4); v != 2 {
		t.Errorf("store through wrapper not shared: %d", v)
	}
	if rt.NewFixedSharedArrayBuffer(nil, 4) != nil {
		t.Error("nil buffer")
	}
}

// A host-growable SharedArrayBuffer delegates grow to the host.
func TestHostGrowableSharedArrayBuffer(t *testing.T) {
	b, _ := sharedmem.New(8, 64, true)
	rt := New()
	var calls []int
	o := rt.NewHostGrowableSharedArrayBuffer(b, 32, func(n int) error {
		calls = append(calls, n)
		if n%8 != 0 {
			return rt.NewError(RangeError, "not a multiple of 8")
		}
		b.GrowTo(n)
		return nil
	})
	if o.SharedBuffer() != b {
		t.Fatal("SharedBuffer mismatch")
	}
	rt.Global().Set(rt, "h", o.Value())
	if got := atomicsStr(t, rt, `var ht = new Int32Array(h); h.grow(16); [h.growable, h.maxByteLength, h.byteLength, ht.length].join()`); got != "true,32,16,4" {
		t.Errorf("after grow: %s", got)
	}
	for src, want := range map[string]string{
		`h.grow(20)`: "RangeError: not a multiple of 8",
		`h.grow(40)`: "RangeError: SharedArrayBuffer.prototype.grow: Invalid length parameter",
		`h.grow(8)`:  "RangeError: SharedArrayBuffer.prototype.grow: Invalid length parameter",
	} {
		if _, err := rt.RunScript("g.js", src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", src, err, want)
		}
	}
	if len(calls) != 2 || calls[0] != 16 || calls[1] != 20 {
		t.Errorf("host grow calls = %v", calls)
	}
	b.GrowTo(24)
	if got := atomicsStr(t, rt, `h.byteLength + "," + ht.length`); got != "24,6" {
		t.Errorf("host growth not tracked: %s", got)
	}
	if rt.NewHostGrowableSharedArrayBuffer(nil, 8, func(int) error { return nil }) != nil {
		t.Error("nil buffer")
	}
}

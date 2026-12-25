package js

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/internal/sharedmem"
	"browser/js/internal/wtf8"
)

// TestSecAsyncGenQueueInterrupt checks that draining a large queued
// async generator request queue after completion polls interrupts.
func TestSecAsyncGenQueueInterrupt(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("ag.js", `
let release;
const gate = new Promise(r => { release = r; });
async function* gen() { await gate; }
const g = gen();
g.next();
for (let i = 0; i < 1000; i++) g.next();
g;
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	gen := v.obj().internal.(*generator)
	gen.state = genCompleted
	gen.inAwait = false
	rt.Interrupt("stop-ag-drain")
	err = rt.agResumeNext(gen)
	if !IsInterrupted(err) {
		t.Fatalf("expected InterruptedError while draining async generator queue, got err=%v (remaining=%d)", err, len(gen.queue))
	}
	if len(gen.queue) < 500 {
		t.Fatalf("agResumeNext drained too many requests before honoring interrupt (remaining=%d, want >= 500)", len(gen.queue))
	}
}

// TestSecConcatStringsSurrogateSeam checks that concatenating a rope whose
// right child is a buffered ASCII string with a small non-ASCII rope having
// a surrogate seam does not corrupt string bytes with trailing NULs.
func TestSecConcatStringsSurrogateSeam(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("concat.js", `
const left = "\u00e9".repeat(5000);
let right = "a".repeat(30);
right += "b".repeat(30); // buffered ASCII flat string (len 60 > 48)
const a = left + right;  // rope: a.ascii==false, a.right.buf!=nil && a.right.ascii==true
const b1 = "\u00e9".repeat(25) + "\uD800";
const b2 = "\uDC00" + "\u00e9".repeat(25);
const b = b1 + b2;       // unflattened non-ASCII rope with surrogate seam (nb > 48, <= 4096)
const c = a + b;
const expected = left + "a".repeat(30) + "b".repeat(30) + "\u00e9".repeat(25) + "\u{10000}" + "\u00e9".repeat(25);
const hasNul = c.indexOf("\x00") !== -1;
const tail = c.slice(-30);
const expTail = expected.slice(-30);
[c.length === expected.length, hasNul, tail === expTail, c === expected].join(",");
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	if got := rt.ToGoString(v); got != "true,false,true,true" {
		t.Fatalf("string corruption in concatStrings/extend: got %q, want true,false,true,true", got)
	}
}

// TestSecEvalOriginStackExplosion checks that iterative eval chains cannot
// trigger unbounded recursion or quadratic memory growth when formatting stack.
func TestSecEvalOriginStackExplosion(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(16 << 20)
	start := time.Now()
	v, err := rt.RunScript("evalorigin.js", `
const nm = "f" + "a".repeat(500);
const src = "(function " + nm + "(c){ return eval(c); })";
let make = eval(src);
for (let i = 0; i < 400; i++) {
	make = make(src);
}
const e = make("new Error('boom')");
const s = e.stack;
s.length;
`)
	elapsed := time.Since(start)
	if err != nil {
		return
	}
	if got := int(v.Float()); got > 16384 {
		t.Fatalf("evalOrigin stack trace blew up to %d chars in %v (want bounded <= 16384)", got, elapsed)
	}
}

// TestSecStackTraceAmplification checks that huge function names cannot
// amplify Error.prototype.stack past memory limits without accounting.
func TestSecStackTraceAmplification(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(16 << 20)
	v, err := rt.RunScript("stackamp.js", `
Error.stackTraceLimit = 500;
function f(n) {
	if (n <= 0) return new Error("x").stack;
	return f(n - 1);
}
Object.defineProperty(f, "name", { value: "A".repeat(200000) });
const s = f(300);
s.length;
`)
	if err == nil && int(v.Float()) > 1<<20 {
		t.Fatalf("stack trace amplified to %d chars under 16 MiB limit (want bounded or interrupted)", int(v.Float()))
	}
}

type secMapModHost map[string]string

func (m secMapModHost) ResolveModule(spec, ref string) (string, error) {
	return strings.TrimPrefix(spec, "./"), nil
}
func (m secMapModHost) LoadModule(url string) (string, error) {
	if src, ok := m[url]; ok {
		return src, nil
	}
	return "", fmt.Errorf("module not found: %s", url)
}

// TestSecCyclicModulePartialLoadPanic checks that a failed load in a cyclic
// module graph does not leave a dangling nil dependency that panics later.
func TestSecCyclicModulePartialLoadPanic(t *testing.T) {
	rt := New()
	mods := secMapModHost{
		"a.js": `import "./b.js"; import "./missing.js"; export * from "./b.js"; export const a = 1;`,
		"b.js": `import "./a.js"; export * from "./a.js"; export const b = 2;`,
	}
	rt.SetModuleHost(mods)
	if _, err := rt.RunModule("a.js", mods["a.js"]); err == nil {
		t.Fatal("expected a.js load to fail")
	}
	// Previously, b.js stayed cached in rt.modules pointing to aborted a.js with nil dep.
	// Importing b.js or querying ModuleNamespace("b.js") panicked on nil *moduleRecord.
	ns := rt.ModuleNamespace("b.js")
	_ = ns
	_, err := rt.ImportModule("./b.js", "")
	if err == nil {
		t.Fatal("expected b.js import to fail cleanly")
	}
	if strings.Contains(err.Error(), "internal error") || strings.Contains(err.Error(), "nil pointer") {
		t.Fatalf("module panic leaked: %v", err)
	}
}

// TestSecBigIntExpOverflow checks that 2n ** (1n << 62n) does not overflow
// signed int64 and bypass maxBigIntBits.
func TestSecBigIntExpOverflow(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	_, err := rt.RunScript("bigexp.js", `2n ** (1n << 62n)`)
	if err == nil {
		t.Fatal("expected RangeError for huge BigInt exponent")
	}
	if _, ok := err.(*Exception); !ok {
		t.Fatalf("expected catchable RangeError, got %T: %v", err, err)
	}
}

// TestSecBigIntAddSubBitLimit checks that BigInt Add/Sub/Inc/Dec enforce
// maxBigIntBits so repeated doubling cannot bypass the bit cap.
func TestSecBigIntAddSubBitLimit(t *testing.T) {
	rt := New()
	_, err := rt.RunScript("bigadd.js", `
let x = 1n << 1048575n;
x = x + x; // 1048577 bits > maxBigIntBits (1048576)
`)
	if err == nil {
		t.Fatal("expected RangeError when BigInt Add exceeds maxBigIntBits")
	}
	_, err = rt.RunScript("bigsub.js", `
let x = 1n << 1048575n;
x = x - (-x);
`)
	if err == nil {
		t.Fatal("expected RangeError when BigInt Sub exceeds maxBigIntBits")
	}
	_, err = rt.RunScript("biginc.js", `
let x = (1n << 1048576n) - 1n;
x++;
`)
	if err == nil {
		t.Fatal("expected RangeError when BigInt Inc exceeds maxBigIntBits")
	}
}

// TestSecTryFinallyBytecodeAmplification checks that many breaks inside nested
// try..finally blocks do not cause O(M*D) bytecode explosion.
func TestSecTryFinallyBytecodeAmplification(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	var sb strings.Builder
	sb.WriteString("L: { ")
	const depth = 200
	const breaks = 500
	for i := 0; i < depth; i++ {
		sb.WriteString("try { ")
	}
	for i := 0; i < breaks; i++ {
		sb.WriteString("if (false) break L; ")
	}
	for i := 0; i < depth; i++ {
		sb.WriteString("} finally {} ")
	}
	sb.WriteString("}")
	sc, err := rt.Compile("tf.js", sb.String())
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	// With deduplication, bytecode size is O(depth + breaks), not O(depth * breaks).
	if n := len(sc.code.code); n > 50000 {
		t.Fatalf("try..finally bytecode blew up to %d words (want <= 50000)", n)
	}
}

// TestSecCompilerParamsQuadratic checks that a function with many parameters
// and a trailing default/rest compiles in linear time (not O(N^2)).
func TestSecCompilerParamsQuadratic(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	var sb strings.Builder
	sb.WriteString("function f(")
	for i := 0; i < 8000; i++ {
		fmt.Fprintf(&sb, "p%d,", i)
	}
	sb.WriteString("...rest) { return rest.length; } f(1);")
	start := time.Now()
	_, err := rt.RunScript("params.js", sb.String())
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("compiling 8000 non-simple params took %v (quadratic)", d)
	}
}

// TestSecModuleResolveExportCubic checks that self-re-exporting chains link
// in linear time rather than O(N^3) uninterruptible hang.
func TestSecModuleResolveExportCubic(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	var sb strings.Builder
	const n = 1500
	sb.WriteString("export const a0 = 1;\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&sb, "export { a%d as a%d } from './self.js';\n", i-1, i)
	}
	src := sb.String()
	rt.SetModuleHost(secMapModHost{"self.js": src})
	start := time.Now()
	_, err := rt.RunModule("self.js", src)
	if err != nil {
		// Either fast link or RangeError/SyntaxError on deep chain is ok, just not hang
		if IsInterrupted(err) {
			t.Fatalf("self-re-export timed out / hung: %v", err)
		}
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("linking %d chained self-re-exports took %v", n, d)
	}
}

// TestSecScopeHoistBlockQuadratic checks duplicate sloppy block functions
// analyze in linear time instead of O(N^2).
func TestSecScopeHoistBlockQuadratic(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	var sb strings.Builder
	sb.WriteString("{ ")
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&sb, "function f%d(){} ", i)
	}
	for i := 0; i < 20000; i++ {
		sb.WriteString("function f19999(){} ")
	}
	sb.WriteString("}")
	start := time.Now()
	_, err := rt.Compile("hoist.js", sb.String())
	if err != nil {
		t.Fatalf("compile error: %v", err)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("hoisting duplicate block functions took %v (quadratic)", d)
	}
}

// TestSecJSONRawJSONBypassesLimits checks that JSON.rawJSON cannot bypass
// memLimit or MaxStringLength inside JSON.stringify.
func TestSecJSONRawJSONBypassesLimits(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("rawjson.js", `
const r = JSON.rawJSON('"' + 'a'.repeat(500000) + '"');
const arr = new Array(200).fill(r); // ~100 MB output in < 4096 steps
JSON.stringify(arr);
`)
	if err == nil {
		t.Fatal("expected JSON.stringify with large rawJSON array to fail under 8 MiB limit")
	}
}

// TestSecJSONPlainProtosSoundness checks that a getter adding Object.prototype.toJSON
// during JSON.stringify of an indexed object is observed by subsequent properties.
func TestSecJSONPlainProtosSoundness(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("tojson.js", `
const o = {
	0: 1,
	get a() { Object.prototype.toJSON = () => "X"; return 1; },
	b: {}
};
const res = JSON.stringify(o);
delete Object.prototype.toJSON;
res;
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	want := `{"0":1,"a":1,"b":"X"}`
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("JSON.stringify plainProtos soundness bug: got %q, want %q", got, want)
	}
}

// TestSecArrayBufferTransferPinning checks that ab.transfer(0) / ab.transfer(1)
// does not pin the old multi-MB backing array while reporting 0-1 bytes to memWalker.
func TestSecArrayBufferTransferPinning(t *testing.T) {
	rt := New()
	abOrig := make([]byte, 4<<20)
	abOrig[0] = 42
	abObj := rt.NewArrayBuffer(abOrig)
	rt.Global().DefineDataProperty("origAB", abObj.Value(), true, true, true)
	v, err := rt.RunScript("xfer.js", `origAB.transfer(1)`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	nab := v.obj().internal.(*arrayBuffer)
	if len(nab.data) != 1 || nab.data[0] != 42 {
		t.Fatalf("transferred content mismatch: %v", nab.data)
	}
	if &nab.data[0] == &abOrig[0] {
		t.Fatalf("ArrayBuffer.transfer(1) kept pinning the 4 MiB original backing array")
	}

	abOrig0 := make([]byte, 4<<20)
	abObj0 := rt.NewArrayBuffer(abOrig0)
	rt.Global().DefineDataProperty("origAB0", abObj0.Value(), true, true, true)
	v0, err := rt.RunScript("xfer0.js", `origAB0.transfer(0)`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	nab0 := v0.obj().internal.(*arrayBuffer)
	if len(nab0.data) != 0 || cap(nab0.data) != 0 {
		t.Fatalf("expected empty slice for transfer(0), got len=%d cap=%d", len(nab0.data), cap(nab0.data))
	}
	// Transfer(0) must not keep a pointer to abOrig0's backing array.
	if nab0.data != nil {
		t.Fatalf("ArrayBuffer.transfer(0) returned non-nil sub-slice (may pin old backing array)")
	}

	// Chained moderate shrinks (e.g. 0.6x each) must preserve true backing
	// capacity until copied so neither memWalker nor the copy threshold is bypassed.
	abOrig2 := make([]byte, 4<<20)
	abOrig2[0] = 7
	abObj2 := rt.NewArrayBuffer(abOrig2)
	rt.Global().DefineDataProperty("origAB2", abObj2.Value(), true, true, true)
	vOnce, err := rt.RunScript("xferOnce.js", `origAB2 = origAB2.transfer(Math.floor(origAB2.byteLength * 0.6)); origAB2`)
	if err != nil {
		t.Fatalf("single 0.6x transfer error: %v", err)
	}
	nabOnce := vOnce.obj().internal.(*arrayBuffer)
	if cap(nabOnce.data) < 4<<20 {
		t.Fatalf("single 0.6x transfer hid backing capacity via 3-index slice: cap=%d, want >= %d", cap(nabOnce.data), 4<<20)
	}
	if measured := rt.MeasureMemory(); measured < 4<<20 {
		t.Fatalf("MeasureMemory missed pinned 4 MiB backing array after 0.6x transfer: got %d", measured)
	}
	vChain, err := rt.RunScript("xferChain.js", `
let cur = origAB2;
while (cur.byteLength > 4) {
	cur = cur.transfer(Math.floor(cur.byteLength * 0.6));
}
origAB2 = null;
cur;
`)
	if err != nil {
		t.Fatalf("chained transfer error: %v", err)
	}
	nabChain := vChain.obj().internal.(*arrayBuffer)
	if len(nabChain.data) == 0 || nabChain.data[0] != 7 {
		t.Fatalf("chained transfer content mismatch: %v", nabChain.data)
	}
	if &nabChain.data[0] == &abOrig2[0] {
		t.Fatalf("chained 0.6x ArrayBuffer.transfer kept pinning the 4 MiB original backing array")
	}
	if cap(nabChain.data) > 4096 {
		t.Fatalf("chained 0.6x ArrayBuffer.transfer retained oversized capacity %d", cap(nabChain.data))
	}
}

// TestSecAtomicsWaitAsyncMemoryAccounting checks that pending Atomics.waitAsync
// entries are accounted by memWalker and capped per Runtime.
func TestSecAtomicsWaitAsyncMemoryAccounting(t *testing.T) {
	rt := New()
	b, err := sharedmem.New(4<<20, 4<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	sab := rt.NewSharedArrayBuffer(b)
	rt.Global().DefineDataProperty("extSAB", sab.Value(), true, true, true)
	_, err = rt.RunScript("wa.js", `
(() => {
	const payload = new Uint8Array(4 << 20);
	const view = new Int32Array(extSAB);
	const r = Atomics.waitAsync(view, 0, 0, 60000);
	r.value.then(() => payload.length);
})();
extSAB = null;
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	measured := rt.MeasureMemory()
	rt.CancelAsyncWaits()
	// payload (4 MiB) is strongly retained only by the waitAsync promise's .then handler.
	if measured < 3<<20 {
		t.Fatalf("MeasureMemory missed 4 MiB retained via Atomics.waitAsync: got %d bytes", measured)
	}
}

// TestSecNewFunctionMemoryLimit checks that new Function charges memory before
// flattening/copying huge arguments (even when CSP denies compilation).
func TestSecNewFunctionMemoryLimit(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	cspCalled := false
	rt.SetCompileStringsHook(func(req *CompileRequest) error {
		cspCalled = true
		return fmt.Errorf("CSP blocked")
	})
	_, err := rt.RunScript("newfn.js", `
let s = " ".repeat(1 << 20); // 1 MiB
s = s + s; // 2 MiB rope
s = s + s; // 4 MiB rope
new Function(s, s, s, s); // > 16 MiB across args
`)
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError before allocating >16 MiB under 8 MiB limit (cspCalled=%v), got %T: %v", cspCalled, err, err)
	}
}

// TestSecWeakRefDerefKeptBudget checks that calling WeakRef.deref() in a loop
// does not grow rt.kept unboundedly.
func TestSecWeakRefDerefKeptBudget(t *testing.T) {
	rt := New()
	peakKept := 0
	rt.Global().DefineDataProperty("checkKept", rt.NewFunction("checkKept", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		if len(rt.kept) > peakKept {
			peakKept = len(rt.kept)
		}
		return Int(len(rt.kept)), nil
	}).Value(), true, true, true)
	_, err := rt.RunScript("wr.js", `
const o = {};
const wr = new WeakRef(o);
for (let i = 0; i < 50000; i++) wr.deref();
checkKept();
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	if peakKept > 10 {
		t.Fatalf("rt.kept grew without deduplication to %d entries for 1 object", peakKept)
	}
}

// TestSecArrayToSortedUnchargedUndefs checks that toSorted on a large sparse
// array-like charges memory before appending millions of Undefined values.
func TestSecArrayToSortedUnchargedUndefs(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("tosorted.js", `
Array.prototype.toSorted.call({ length: 1000000 }); // 1M Values = 24-32 MiB > 8 MiB
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError under 8 MiB limit, got %v", err)
	}
}

// TestSecArrayJoinUnchargedMemory checks that Array.prototype.join charges
// stringBuilder memory even for < 4096 elements.
func TestSecArrayJoinUnchargedMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("join.js", `
const chunk = "a".repeat(1 << 20); // 1 MiB
const arr = new Array(20).fill(chunk); // 20 MiB > 8 MiB
arr.join("");
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for 20 MiB Array.join under 8 MiB limit, got %v", err)
	}
}

// TestSecTypedArrayJoinAndFilterMemory checks TypedArray.prototype.join and filter
// enforce memLimit.
func TestSecTypedArrayJoinAndFilterMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("tajoin.js", `
const ta = new Uint8Array(200);
ta.join("a".repeat(100000)); // ~20 MiB > 8 MiB
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for TypedArray.join under 8 MiB limit, got %v", err)
	}

	rt2 := New()
	rt2.SetMemoryLimit(8 << 20)
	_, err = rt2.RunScript("tafilter.js", `
const ta = new Uint8Array(1 << 20);
ta.fill(1); // 1M kept Values = 24-32 MiB > 8 MiB
ta.filter(Boolean);
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for TypedArray.filter under 8 MiB limit, got %v", err)
	}
}

// TestSecSymbolForMemoryAccounting checks that Symbol.for is charged and
// measured by memWalker.
func TestSecSymbolForMemoryAccounting(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("symfor.js", `
const pad = "x".repeat(10000);
for (let i = 0; i < 2000; i++) Symbol.for(pad + i); // ~20 MiB > 8 MiB
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for 20 MiB of Symbol.for under 8 MiB limit, got %v", err)
	}
}

// TestSecIntlNumberFormatRoundingAndRadix checks that Intl.NumberFormat
// bounds huge 0x strings, handles roundingIncrement without big.Int blowup,
// and accounts memory in formatToParts.
func TestSecIntlNumberFormatRoundingAndRadix(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	start := time.Now()
	v, err := rt.RunScript("intlhex.js", `
const nf = new Intl.NumberFormat("en");
const bigHex = "0x" + "f".repeat(400000);
nf.format(bigHex).length;
`)
	if err == nil && int(v.Float()) > 500000 {
		t.Fatalf("Intl.NumberFormat huge hex string expanded to %d chars without bound (in %v)", int(v.Float()), time.Since(start))
	}

	rt2 := New()
	rt2.SetMemoryLimit(8 << 20)
	_, err = rt2.RunScript("intlparts.js", `
const nf = new Intl.NumberFormat("en");
nf.formatToParts(1n << 1048575n); // ~210,000 part objects (~60+ MiB > 8 MiB)
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for formatToParts(1n<<1048575n) under 8 MiB limit, got %v", err)
	}
}

// TestSecIntlNumberFormatRoundingIncrement checks that Intl.NumberFormat
// roundingIncrement avoids O(N^2) big.Int conversion on huge decimals and
// produces exact results across rounding modes, ties, carries and borrows.
func TestSecIntlNumberFormatRoundingIncrement(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	start := time.Now()
	v, err := rt.RunScript("intlround_big.js", `
const nf = new Intl.NumberFormat("en", { useGrouping: false, roundingIncrement: 5, roundingMode: "halfEven" });
const big = "1" + "0".repeat(95000) + "7.5";
let out;
for (let i = 0; i < 80; i++) out = nf.format(big);
out.length + ":" + out.slice(0, 4) + ":" + out.slice(-4);
`)
	if err != nil {
		t.Fatalf("roundingIncrement huge decimal error: %v", err)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("roundingIncrement on 95k-digit decimal took %v (O(N^2) big.Int)", d)
	}
	if got := rt.ToGoString(v); got != "95002:1000:0010" {
		t.Fatalf("roundingIncrement huge decimal got %q, want 95002:1000:0010", got)
	}

	v, err = rt.RunScript("intlround_cases.js", `
const fmt = (val, opts) => new Intl.NumberFormat("en", Object.assign({ useGrouping: false }, opts)).format(val);
[
	fmt("100000000002.5", { roundingIncrement: 5, roundingMode: "halfEven" }),
	fmt("100000000007.5", { roundingIncrement: 5, roundingMode: "halfEven" }),
	fmt("100000000002.51", { roundingIncrement: 5, roundingMode: "halfEven" }),
	fmt("100000000002.49", { roundingIncrement: 5, roundingMode: "halfEven" }),
	fmt("999999999999.99", { roundingIncrement: 5, minimumFractionDigits: 2, maximumFractionDigits: 2, roundingMode: "halfEven" }),
	fmt("1000000000000.0001", { roundingIncrement: 5000, roundingMode: "ceil" }),
	fmt("-1000000000000.0001", { roundingIncrement: 5000, roundingMode: "floor" }),
	fmt("1000000002500", { roundingIncrement: 5000, roundingMode: "halfEven" }),
	fmt("1000000007500", { roundingIncrement: 5000, roundingMode: "halfEven" }),
	fmt("1000000000300.1", { roundingIncrement: 250, roundingMode: "floor" }),
	fmt((1n << 100n) + 7n, { roundingIncrement: 5, roundingMode: "halfExpand" }),
].join("|");
`)
	if err != nil {
		t.Fatalf("roundingIncrement cases error: %v", err)
	}
	want := strings.Join([]string{
		"100000000000",
		"100000000010",
		"100000000005",
		"100000000000",
		"1000000000000.00",
		"1000000005000",
		"-1000000005000",
		"1000000000000",
		"1000000010000",
		"1000000000250",
		"1267650600228229401496703205385",
	}, "|")
	if got := rt.ToGoString(v); got != want {
		t.Fatalf("roundingIncrement cases mismatch:\n got: %s\nwant: %s", got, want)
	}
}

// TestSecAsyncFromSyncSwallowsInterrupt checks that an uncatchable
// InterruptedError inside %AsyncFromSyncIteratorPrototype% is not swallowed.
func TestSecAsyncFromSyncSwallowsInterrupt(t *testing.T) {
	rt := New()
	rt.Global().DefineDataProperty("killNow", rt.NewFunction("killNow", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		rt.Interrupt("stop")
		return Undefined, &InterruptedError{Reason: "stop"}
	}).Value(), true, true, true)
	_, err := rt.RunScript("afs.js", `
let survived = false;
async function run() {
	const syncIter = {
		[Symbol.iterator]() {
			return {
				next() {
					return { get done() { killNow(); return false; }, value: 1 };
				}
			};
		}
	};
	for await (const x of syncIter) {}
	survived = true;
}
run();
`)
	if err == nil {
		err = rt.RunJobsErr()
	}
	if !IsInterrupted(err) {
		t.Fatalf("expected InterruptedError from AsyncFromSyncIterator, got %v", err)
	}
}

// TestSecStringLastIndexOfAndGetSubstitution checks that LastIndexOf,
// non-ASCII IndexOf, and getSubstitution on unclosed $< are linear and fast.
func TestSecStringLastIndexOfAndGetSubstitution(t *testing.T) {
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	start := time.Now()
	v, err := rt.RunScript("strquad.js", `
const hay = "a".repeat(200000);
const needle = "a".repeat(100000) + "b";
const r1 = hay.lastIndexOf(needle);
const hayU = "\u00e9".repeat(200000);
const needleU = "\u00e9".repeat(100000) + "b";
const r2 = hayU.indexOf(needleU);
const repl = "$<".repeat(80000);
const r3 = "x".replace(/(?<a>x)/, repl).length;
[r1, r2, r3].join(",");
`)
	if err != nil {
		t.Fatalf("script error: %v", err)
	}
	if got := rt.ToGoString(v); got != "-1,-1,160000" {
		t.Fatalf("unexpected result: %q", got)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("string search / getSubstitution took %v (quadratic)", d)
	}
}

// TestSecRegexpSplitAndReplaceMemory checks RegExp[Symbol.split] and custom-exec
// RegExp[Symbol.replace] enforce memLimit.
func TestSecRegexpSplitAndReplaceMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("resplit.js", `
const re = new RegExp("()".repeat(2000) + "x");
"x".repeat(500).split(re); // 500 * 2000 = 1M values (~24-32 MiB > 8 MiB)
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for RegExp split under 8 MiB limit, got %v", err)
	}

	rt2 := New()
	rt2.SetMemoryLimit(8 << 20)
	_, err = rt2.RunScript("rerepl.js", `
let n = 0;
const re = {
	flags: "g",
	global: true,
	exec() {
		if (++n > 1000) return null;
		return { length: 1000, 0: "", index: 0 };
	}
};
RegExp.prototype[Symbol.replace].call(re, "x", "y"); // 1000*1000 = 1M Values (~24-32 MiB) in < 4096 calls
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for custom-exec RegExp replace under 8 MiB limit, got %v", err)
	}
}

// TestSecNormalizeLoneSurrogateMemory checks that String.prototype.normalize
// with lone surrogates enforces memLimit.
func TestSecNormalizeLoneSurrogateMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("norm.js", `
const seg = "\uD800" + "\uFDFA".repeat(2000); // 2000 * 18 chars = 36K chars per segment
const s = seg.repeat(300); // ~10.8M chars / ~20+ MiB > 8 MiB
s.normalize("NFKD");
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for lone-surrogate normalize under 8 MiB limit, got %v", err)
	}
}

// TestSecBindChainMemory checks that chained Function.prototype.bind flattens
// or bounds bound args so invoking a chain cannot cause quadratic allocation blowup.
func TestSecBindChainMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("bind.js", `
let f = function() { return arguments.length; };
const chunk = new Array(200).fill(1);
for (let i = 0; i < 400; i++) {
	f = f.bind(null, ...chunk); // live total = 80k args (~2.5 MiB < 8 MiB)
}
f(); // without flattening, allocates 200+400+...+80000 = 16M Values (~384 MiB!)
`)
	// Either flattened (succeeds cleanly with small memory) OR fails with OOM/RangeError;
	// verify via allocation measurement that calling f() doesn't allocate > 10M Values!
	_ = err
	rt2 := New()
	_, err = rt2.RunScript("bind2.js", `
var f = function() { return arguments.length; };
const chunk = new Array(50).fill(1);
for (let i = 0; i < 200; i++) f = f.bind(null, ...chunk);
`)
	if err != nil {
		t.Fatalf("setup error: %v", err)
	}
	fv, _ := rt2.Global().Get(rt2, "f")
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, err = rt2.Call(fv, Undefined)
	runtime.ReadMemStats(&m2)
	if err != nil {
		t.Fatalf("call error: %v", err)
	}
	if alloc := m2.TotalAlloc - m1.TotalAlloc; alloc > 8<<20 {
		t.Fatalf("calling 200x50 bound chain allocated %d bytes (quadratic unflattened bind chain)", alloc)
	}
}

// TestSecCompileRegexpVModeMemory checks that small patterns expanding to large
// v-mode string-property programs are charged to memLimit.
func TestSecCompileRegexpVModeMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(16 << 20)
	_, err := rt.RunScript("revmode.js", `
const keep = [];
for (let i = 0; i < 20; i++) {
	keep.push(new RegExp("\\p{RGI_Emoji}".repeat(10) + i, "v"));
}
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for repeated v-mode RGI_Emoji RegExps under 16 MiB limit, got %v", err)
	}
}

// TestSecIteratorCloseAfterOOM checks that iteratorCloseQuiet does not run
// user JS return() handlers after an uncatchable OOM InterruptedError.
func TestSecIteratorCloseAfterOOM(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	returnRan := false
	rt.Global().DefineDataProperty("markReturn", rt.NewFunction("markReturn", 0, func(rt *Runtime, this Value, args []Value) (Value, error) {
		returnRan = true
		return Undefined, nil
	}).Value(), true, true, true)
	_, err := rt.RunScript("oomclose.js", `
const it = {
	[Symbol.iterator]() { return this; },
	next() {
		return {
			done: false,
			value: {
				get then() {
					new ArrayBuffer(12 << 20); // triggers chargeMem OOM inside Promise.resolve/then
					return () => {};
				}
			}
		};
	},
	return() {
		markReturn();
		return { done: true };
	}
};
Promise.all(it);
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError, got %v", err)
	}
	if returnRan {
		t.Fatalf("iterator.return() executed user JS after uncatchable OOM termination")
	}
}

// TestSecCollectionsUnchargedMemory checks Set.union, Object.groupBy, and
// Iterator.toArray enforce memLimit.
func TestSecCollectionsUnchargedMemory(t *testing.T) {
	rt := New()
	rt.SetMemoryLimit(8 << 20)
	_, err := rt.RunScript("setunion.js", `
const s = new Set();
const big = {
	size: 1000000,
	has() { return false; },
	keys() {
		let i = 0;
		return { next() { return i < 1000000 ? { value: i++, done: false } : { done: true }; } };
	}
};
s.union(big);
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for Set.union under 8 MiB limit, got %v", err)
	}

	rt2 := New()
	rt2.SetMemoryLimit(8 << 20)
	_, err = rt2.RunScript("toarray.js", `
Array.prototype.values.call({ length: 1000000 }).toArray();
`)
	if !IsInterrupted(err) {
		t.Fatalf("expected OOM InterruptedError for Iterator.toArray under 8 MiB limit, got %v", err)
	}
}

// TestSecHostMetaProtoCycle checks that HostMetaHooks caching o.proto cannot
// cause an infinite loop in ordinarySetPrototypeOf or Class.InstanceOf.
type secMetaCycleHooks struct {
	proto *Object
}

func (h *secMetaCycleHooks) GetOwn(rt *Runtime, k PropertyKey) (Value, bool, error) {
	return Undefined, false, nil
}
func (h *secMetaCycleHooks) SetOwn(rt *Runtime, k PropertyKey, v Value) (bool, error) {
	return false, nil
}
func (h *secMetaCycleHooks) Delete(rt *Runtime, k PropertyKey) (bool, error) { return false, nil }
func (h *secMetaCycleHooks) OwnKeys(rt *Runtime) []PropertyKey               { return nil }
func (h *secMetaCycleHooks) MetaGetPrototypeOf(rt *Runtime) (*Object, error) { return h.proto, nil }
func (h *secMetaCycleHooks) MetaSetPrototypeOf(rt *Runtime, p *Object) (bool, error) {
	h.proto = p
	return true, nil
}
func (h *secMetaCycleHooks) MetaIsExtensible(rt *Runtime) (bool, error) { return true, nil }
func (h *secMetaCycleHooks) MetaPreventExtensions(rt *Runtime) (bool, error) {
	return false, nil
}
func (h *secMetaCycleHooks) MetaGetOwnProperty(rt *Runtime, k PropertyKey) (PropertyDescriptor, bool, error) {
	return PropertyDescriptor{}, false, nil
}
func (h *secMetaCycleHooks) MetaDefineOwnProperty(rt *Runtime, k PropertyKey, d PropertyDescriptor) (bool, error) {
	return false, nil
}
func (h *secMetaCycleHooks) MetaHas(rt *Runtime, k PropertyKey) (bool, error) { return false, nil }
func (h *secMetaCycleHooks) MetaGet(rt *Runtime, k PropertyKey, recv Value) (Value, error) {
	return Undefined, nil
}
func (h *secMetaCycleHooks) MetaSet(rt *Runtime, k PropertyKey, v, recv Value) (bool, error) {
	return false, nil
}
func (h *secMetaCycleHooks) MetaDelete(rt *Runtime, k PropertyKey) (bool, error) { return false, nil }
func (h *secMetaCycleHooks) MetaOwnKeys(rt *Runtime) ([]PropertyKey, error)      { return nil, nil }

func TestSecHostMetaProtoCycle(t *testing.T) {
	rt := New()
	cls := rt.DefineClass(ClassDef{Name: "Dummy"})
	hooks := &secMetaCycleHooks{}
	ex := rt.NewExoticObject(nil, nil, hooks)
	a := rt.NewObject()
	hooks.proto = a
	rt.Global().DefineDataProperty("ex", ex.Value(), true, true, true)
	rt.Global().DefineDataProperty("a", a.Value(), true, true, true)

	_, err := rt.RunScript("cycle.js", `
Object.setPrototypeOf(a, ex);
Object.getPrototypeOf(ex); // caches ex.proto = a -> raw cycle a.proto == ex, ex.proto == a
Object.setPrototypeOf({}, a);
`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cls.InstanceOf(a) {
		t.Fatal("expected false for Dummy.InstanceOf(a)")
	}
}

// TestSecHostExoticInterruptPreserved checks that hostExotic.del and keys
// preserve *InterruptedError panics instead of converting them to catchable errors.
type secInterruptHooks struct{}

func (secInterruptHooks) GetOwn(rt *Runtime, k PropertyKey) (Value, bool, error) {
	return Undefined, false, nil
}
func (secInterruptHooks) SetOwn(rt *Runtime, k PropertyKey, v Value) (bool, error) {
	return false, nil
}
func (secInterruptHooks) Delete(rt *Runtime, k PropertyKey) (bool, error) {
	panic(&InterruptedError{Reason: "stop-del"})
}
func (secInterruptHooks) OwnKeys(rt *Runtime) []PropertyKey {
	panic(&InterruptedError{Reason: "stop-keys"})
}

func TestSecHostExoticInterruptPreserved(t *testing.T) {
	rt := New()
	ex := rt.NewExoticObject(nil, nil, secInterruptHooks{})
	rt.Global().DefineDataProperty("ex", ex.Value(), true, true, true)

	_, err := rt.RunScript("del.js", `try { delete ex.foo; } catch (e) {}`)
	if !IsInterrupted(err) {
		t.Fatalf("hostExotic.del swallowed InterruptedError panic: got %v", err)
	}
	_, err = rt.RunScript("keys.js", `try { Object.keys(ex); } catch (e) {}`)
	if !IsInterrupted(err) {
		t.Fatalf("hostExotic.keys swallowed InterruptedError panic: got %v", err)
	}
}

// TestSecStackTraceWTF8Truncation checks that truncating long stack traces and
// evalOrigin names/sourceURLs always cuts on a valid WTF-8 code point boundary
// so jsString.n == len(jsString.units()) is preserved and indexing never panics.
func TestSecStackTraceWTF8Truncation(t *testing.T) {
	t.Run("stack_format", func(t *testing.T) {
		rt := New()
		v, err := rt.RunScript("stack_wtf8.js", `
function f() { return new Error("x").stack; }
Object.defineProperty(f, "name", { value: "🔥".repeat(100000) });
const s = f();
s.charCodeAt(s.length - 1);
s;
`)
		if err != nil {
			t.Fatalf("stackTrace.format mid-WTF-8 truncation failed: %v", err)
		}
		st := v.str()
		if u := st.units(); len(u) != st.n {
			t.Fatalf("stack jsString invariant broken: st.n=%d len(units)=%d", st.n, len(u))
		}
		if !utf8.ValidString(st.flat()) || wtf8.Len16(st.flat()) != st.n {
			t.Fatalf("stack string is not valid WTF-8 (n=%d, len16=%d)", st.n, wtf8.Len16(st.flat()))
		}
	})

	t.Run("eval_origin_sourceURL", func(t *testing.T) {
		rt := New()
		v, err := rt.RunScript("evalorigin_url_wtf8.js", `
const url = "a" + "🔥".repeat(100);
eval("eval(\"new Error('x').stack\")\n//# sourceURL=" + url);
`)
		if err != nil {
			t.Fatalf("evalOrigin sourceURL truncation failed: %v", err)
		}
		st := v.str()
		if u := st.units(); len(u) != st.n {
			t.Fatalf("evalOrigin sourceURL jsString invariant broken: st.n=%d len(units)=%d", st.n, len(u))
		}
		if !utf8.ValidString(st.flat()) {
			t.Fatalf("evalOrigin sourceURL produced invalid UTF-8/WTF-8")
		}
	})

	t.Run("eval_origin_fnName", func(t *testing.T) {
		rt := New()
		fnName := "a" + strings.Repeat("\U00010400", 100)
		v, err := rt.RunScript("evalorigin_fn_wtf8.js", fmt.Sprintf(
			`function %s() { return eval("eval(\"new Error('x').stack\")"); } %s();`,
			fnName, fnName,
		))
		if err != nil {
			t.Fatalf("evalOrigin fnName truncation failed: %v", err)
		}
		st := v.str()
		if u := st.units(); len(u) != st.n {
			t.Fatalf("evalOrigin fnName jsString invariant broken: st.n=%d len(units)=%d", st.n, len(u))
		}
		if !utf8.ValidString(st.flat()) {
			t.Fatalf("evalOrigin fnName produced invalid UTF-8/WTF-8")
		}
	})
}

// TestSecModuleResolveExportBarrelAndCache checks that wide depth-1 barrel
// modules with >maxModuleDepth star exports resolve cleanly and that cycles
// or interrupts during resolveExport do not poison exportCache.
func TestSecModuleResolveExportBarrelAndCache(t *testing.T) {
	t.Run("wide_barrel", func(t *testing.T) {
		rt := New()
		mods := secMapModHost{}
		var barrel strings.Builder
		const nMods = 2005
		for i := 0; i < nMods; i++ {
			name := fmt.Sprintf("m%d.js", i)
			if i == nMods-1 {
				mods[name] = "export const target = 42;"
			} else {
				mods[name] = fmt.Sprintf("export const other%d = %d;", i, i)
			}
			fmt.Fprintf(&barrel, "export * from './%s';\n", name)
		}
		mods["barrel.js"] = barrel.String()
		mods["entry.js"] = `import { target } from './barrel.js'; globalThis.got = target;`
		rt.SetModuleHost(mods)
		if _, err := rt.RunModule("entry.js", mods["entry.js"]); err != nil {
			t.Fatalf("wide barrel import failed: %v", err)
		}
		got, err := rt.Global().Get(rt, "got")
		if err != nil || got.Float() != 42 {
			t.Fatalf("wide barrel target = %v (err=%v), want 42", got, err)
		}
	})

	t.Run("cycle_cache_poison", func(t *testing.T) {
		rt := New()
		cycMods := secMapModHost{
			"a.js": `export * from './b.js'; export * from './c.js';`,
			"b.js": `export { x } from './d.js';`,
			"d.js": `export * from './a.js'; export * from './e.js';`,
			"c.js": `export const x = 1;`,
			"e.js": `export const x = 2;`,
		}
		rt.SetModuleHost(cycMods)
		modA, err := rt.moduleFromSource("a.js", cycMods["a.js"], 0)
		if err != nil {
			t.Fatalf("load cyclic graph: %v", err)
		}
		modB := rt.modules["b.js"]
		_, okA, ambA := rt.resolveExport(modA, "x", nil)
		if okA || !ambA {
			t.Fatalf("resolveExport(a, x) = (ok=%v, amb=%v), want (false, true)", okA, ambA)
		}
		_, okB, ambB := rt.resolveExport(modB, "x", nil)
		if okB || !ambB {
			t.Fatalf("resolveExport(b, x) poisoned by cycle: got (ok=%v, amb=%v), want (false, true)", okB, ambB)
		}
	})

	t.Run("interrupt_cache_poison", func(t *testing.T) {
		rt := New()
		intMods := secMapModHost{}
		var sb strings.Builder
		for i := 0; i < 300; i++ {
			name := fmt.Sprintf("s%d.js", i)
			switch i {
			case 0:
				intMods[name] = "export const x = 1;"
			case 299:
				intMods[name] = "export const x = 2;"
			default:
				intMods[name] = fmt.Sprintf("export const y%d = %d;", i, i)
			}
			fmt.Fprintf(&sb, "export * from './%s';\n", name)
		}
		intMods["root.js"] = sb.String()
		rt.SetModuleHost(intMods)
		rootMod, err := rt.moduleFromSource("root.js", intMods["root.js"], 0)
		if err != nil {
			t.Fatalf("load interrupt barrel: %v", err)
		}
		rt.Interrupt("stop-resolve")
		_, okInt, ambInt := rt.resolveExport(rootMod, "x", nil)
		if okInt || ambInt {
			t.Fatalf("interrupted resolveExport returned partial result (ok=%v, amb=%v)", okInt, ambInt)
		}
		rt.ClearInterrupt()
		_, okAfter, ambAfter := rt.resolveExport(rootMod, "x", nil)
		if okAfter || !ambAfter {
			t.Fatalf("resolveExport after interrupt returned poisoned cache (ok=%v, amb=%v), want (false, true)", okAfter, ambAfter)
		}
	})
}

// TestSecIntlListFormatUTF16Length checks that Intl.ListFormat.prototype.format
// enforces MaxStringLength in UTF-16 code units without allocating a []rune copy.
func TestSecIntlListFormatUTF16Length(t *testing.T) {
	rt := New()
	_, err := rt.RunScript("lf_utf16.js", `
const chunk = "\u{10000}".repeat(1 << 18); // 262,144 runes = 524,288 UTF-16 units
const arr = new Array(513).fill(chunk);    // 134M runes (< MaxStringLength), 268.9M UTF-16 (> MaxStringLength)
new Intl.ListFormat("en").format(arr);
`)
	if err == nil {
		t.Fatal("expected RangeError when Intl.ListFormat output exceeds MaxStringLength UTF-16 units")
	}
	if _, ok := err.(*Exception); !ok {
		t.Fatalf("expected RangeError exception, got %T: %v", err, err)
	}
}

// TestSecFinalizationRegistryUnregisterInterrupt checks that interrupting
// FinalizationRegistry.prototype.unregister propagates *InterruptedError.
func TestSecFinalizationRegistryUnregisterInterrupt(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("fr.js", `
const fr = new FinalizationRegistry(() => {});
const tok = {};
({ fr, tok, unreg: FinalizationRegistry.prototype.unregister });
`)
	if err != nil {
		t.Fatalf("setup error: %v", err)
	}
	frVal, _ := v.obj().Get(rt, "fr")
	tokVal, _ := v.obj().Get(rt, "tok")
	unregVal, _ := v.obj().Get(rt, "unreg")
	reg := frVal.obj().internal.(*finRegistry)
	for i := uint64(1); i <= 70000; i++ {
		reg.cells[i] = &finEntry{}
	}
	// Invoke the unregister native after setting the interrupt flag to
	// deterministically exercise an interrupt firing mid-loop inside finUnregister.
	rt.Interrupt("stop-unreg")
	_, err = unregVal.obj().fn.native(rt, frVal, []Value{tokVal}, nil)
	if !IsInterrupted(err) {
		t.Fatalf("expected InterruptedError from FinalizationRegistry.prototype.unregister, got %v", err)
	}
}

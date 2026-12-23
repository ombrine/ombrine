package js

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// longLineScript returns a single-line script of about size bytes whose
// tail defines fn and runs body.
func longLineScript(size int, tail string) string {
	var sb strings.Builder
	sb.Grow(size + len(tail))
	for i := 0; sb.Len() < size; i++ {
		sb.WriteString("var _p")
		sb.WriteString(itoa(i))
		sb.WriteString("='\u00e9\U0001F600xxxxxxxx';")
	}
	sb.WriteString(tail)
	return sb.String()
}

const errLoopTail = "function inner(d){if(d>0)return inner(d-1);return new Error('x')}" +
	"function run(n){var e;for(var i=0;i<n;i++)e=inner(5);return e}" +
	"function thrower(d){if(d>0)return thrower(d-1);try{null.x}catch(e){return e}}" +
	"function runStacks(n){var s=0;for(var i=0;i<n;i++)s+=thrower(5).stack.length;return s}"

// TestErrorsInLongLineFast checks that creating errors in a function
// defined at the end of a 5 MB single-line script does not cost
// O(line length) per stack frame.
func TestErrorsInLongLineFast(t *testing.T) {
	if testing.Short() {
		t.Skip("slow setup")
	}
	rt := New()
	if _, err := rt.RunScript("big.js", longLineScript(5<<20, errLoopTail)); err != nil {
		t.Fatal(err)
	}
	run, _ := rt.Global().Get(rt, "run")
	start := time.Now()
	e, err := rt.Call(run, Undefined, Int(10000))
	if err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("10000 errors: %v", d)
	st, err := e.Object().Get(rt, "stack")
	if err != nil {
		t.Fatal(err)
	}
	s := st.StringValue()
	lines := strings.Split(s, "\n")
	if len(lines) != 8 || lines[0] != "Error: x" || !strings.HasPrefix(lines[1], "    at inner (big.js:1:") || !strings.HasPrefix(lines[7], "    at run (big.js:1:") {
		t.Fatalf("stack %q", s)
	}
	// generous bound (race detector, loaded machines); the target is ~10ms.
	if d > 2*time.Second {
		t.Fatalf("10000 errors took %v", d)
	}
	// thrown, caught and formatted
	runStacks, _ := rt.Global().Get(rt, "runStacks")
	start = time.Now()
	if _, err := rt.Call(runStacks, Undefined, Int(10000)); err != nil {
		t.Fatal(err)
	}
	d = time.Since(start)
	t.Logf("10000 thrown errors with .stack read: %v", d)
	if d > 4*time.Second {
		t.Fatalf("10000 thrown errors with .stack took %v", d)
	}
}

func BenchmarkErrorsInLongLine(b *testing.B) {
	rt := New()
	if _, err := rt.RunScript("big.js", longLineScript(5<<20, errLoopTail)); err != nil {
		b.Fatal(err)
	}
	run, _ := rt.Global().Get(rt, "run")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.Call(run, Undefined, Int(10000)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCaptureStackTraceLongLine(b *testing.B) {
	rt := New()
	tail := "function cap(d){if(d>0)return cap(d-1);var o={};Error.captureStackTrace(o);return o}" +
		"function runCap(n){for(var i=0;i<n;i++)cap(5)}"
	if _, err := rt.RunScript("big.js", longLineScript(5<<20, tail)); err != nil {
		b.Fatal(err)
	}
	run, _ := rt.Global().Get(rt, "runCap")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.Call(run, Undefined, Int(1000)); err != nil {
			b.Fatal(err)
		}
	}
}

// TestCaptureStackTraceLazy checks Error.captureStackTrace's V8 shape (an
// own lazy accessor), that its frames match those of new Error at the same
// place, line/column included (a non-ASCII line longer than the column
// checkpoint stride), and that thrown captured objects report the stack.
func TestCaptureStackTraceLazy(t *testing.T) {
	rt := New()
	pad := strings.Repeat("var \u00e9='\U0001F600';", 40)
	src := "function inner(){" + pad + "var o={name:'N'};Error.captureStackTrace(o);var e=new Error('m');return [o,e]}\n" +
		"function outer(){return inner()}\n" +
		"var r=outer();var o=r[0],e=r[1];o.message='late';\n" +
		"function C(){Error.captureStackTrace(this,C)}function mk(){return new C()}var c=mk();\n"
	if _, err := rt.RunScript("cap.js", src); err != nil {
		t.Fatal(err)
	}
	get := func(expr string) string {
		t.Helper()
		v, err := rt.RunScript("probe.js", expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		return v.StringValue()
	}
	if s := get("var d=Object.getOwnPropertyDescriptor(o,'stack');typeof d.get+typeof d.set+d.enumerable+d.configurable"); s != "functionfunctionfalsetrue" {
		t.Fatalf("descriptor %s", s)
	}
	os := strings.Split(get("o.stack"), "\n")
	es := strings.Split(get("e.stack"), "\n")
	if os[0] != "N: late" || es[0] != "Error: m" || len(os) != 4 || len(es) != 4 {
		t.Fatalf("stacks %q / %q", os, es)
	}
	// same frames; only the column of the innermost differs (the call
	// sites differ), and both are on line 1 past the pad
	if os[2] != es[2] || os[3] != es[3] || os[2] != "    at outer (cap.js:2:25)" || os[3] != "    at cap.js:3:7" {
		t.Fatalf("frames %q / %q", os, es)
	}
	var oc, ec int
	if _, err := fmt.Sscanf(os[1][strings.LastIndexByte(os[1], ':')+1:], "%d", &oc); err != nil {
		t.Fatal(os[1])
	}
	if _, err := fmt.Sscanf(es[1][strings.LastIndexByte(es[1], ':')+1:], "%d", &ec); err != nil {
		t.Fatal(es[1])
	}
	// columns in UTF-16 units: each pad unit is 11 units long
	if want := 17 + 40*11 + len("var o={name:'N'};Error.captureStackTrace(o);var e=") + 1; ec != want || oc >= ec || oc < 17+40*11 {
		t.Fatalf("columns o=%d e=%d (want e=%d)", oc, ec, want)
	}
	if s := get("c.stack.split('\\n').slice(1).join('|')"); s != "    at mk (cap.js:4:67)|    at cap.js:4:81" {
		t.Fatalf("constructorOpt frames %q", s)
	}
	// thrown captured object: the Go exception reports the captured stack
	_, err := rt.RunScript("throw.js", "var t={name:'T',message:'x'};Error.captureStackTrace(t);throw t")
	ex, ok := err.(*Exception)
	if !ok || !strings.HasPrefix(ex.Stack, "[object Object]\n    at throw.js:1:") {
		t.Fatalf("exception %v / %q", err, ex.Stack)
	}
}

// TestCaptureStackTraceLongLineFast checks that captureStackTrace costs no
// source-position lookups until stack is read.
func TestCaptureStackTraceLongLineFast(t *testing.T) {
	if testing.Short() {
		t.Skip("slow setup")
	}
	rt := New()
	tail := "function cap(d){if(d>0)return cap(d-1);var o={};Error.captureStackTrace(o);return o}" +
		"function runCap(n){var o;for(var i=0;i<n;i++)o=cap(5);return o}"
	if _, err := rt.RunScript("big.js", longLineScript(5<<20, tail)); err != nil {
		t.Fatal(err)
	}
	run, _ := rt.Global().Get(rt, "runCap")
	start := time.Now()
	o, err := rt.Call(run, Undefined, Int(10000))
	if err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("10000 captureStackTrace: %v", d)
	st, err := o.Object().Get(rt, "stack")
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(st.StringValue(), "\n"); len(lines) != 8 || lines[0] != "Error" || !strings.HasPrefix(lines[1], "    at cap (big.js:1:") {
		t.Fatalf("stack %q", st.StringValue())
	}
	if d > 2*time.Second {
		t.Fatalf("10000 captureStackTrace took %v", d)
	}
}

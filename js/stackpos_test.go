package js

import (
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

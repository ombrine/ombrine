package js

import "testing"

// TestPrepareStackTrace: Error.prepareStackTrace receives V8's CallSite
// objects, and its result becomes the stack.
func TestPrepareStackTrace(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("t.js", `Error.prepareStackTrace = function (e, f) { return f.map(function (s) { return [typeof s, s.getFunctionName(), s.getLineNumber(), s.getColumnNumber(), s.getFileName(), s.isToplevel(), s.isEval(), s.isConstructor(), s.isNative(), String(s)].join('|') }) };
function inner() { return new Error('x').stack }
var r = inner(); delete Error.prepareStackTrace; JSON.stringify([Array.isArray(r), r, typeof new Error('y').stack])`)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := rt.ToString(v)
	want := `[true,["object|inner|2|27|t.js|true|false|false|false|inner (t.js:2:27)","object||3|9|t.js|true|false|false|false|t.js:3:9"],"string"]`
	if s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

// TestAsyncStackFrames: after an await, the stack goes on with the async
// functions awaiting the current one, as "async" frames.
func TestAsyncStackFrames(t *testing.T) {
	rt := New()
	_, err := rt.RunScript("a.js", `var out;
async function af() { await null; return new Error('a').stack }
async function mid() { return await af() }
(async function () { out = await mid() })();`)
	if err != nil {
		t.Fatal(err)
	}
	rt.RunJobs()
	v, _ := rt.RunScript("b.js", `out`)
	s, _ := rt.ToString(v)
	want := "Error: a\n    at af (a.js:2:42)\n    at async mid (a.js:3:31)\n    at async a.js:4:28"
	if s != want {
		t.Errorf("got  %q\nwant %q", s, want)
	}
}

// TestStackOverflowTopFrame: the trace of a stack overflow starts with
// the callee at its start (V8 checks in the prologue).
func TestStackOverflowTopFrame(t *testing.T) {
	rt := New()
	v, err := rt.RunScript("o.js", `var s; try { (function r(){ r(); })(); } catch (e) { s = e.stack.split('\n').slice(0, 3).join('|') + '|' + e.stack.split('\n').length } s`)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := rt.ToString(v)
	want := "RangeError: Maximum call stack size exceeded|    at r (o.js:1:25)|    at r (o.js:1:29)|11"
	if s != want {
		t.Errorf("got  %q\nwant %q", s, want)
	}
}

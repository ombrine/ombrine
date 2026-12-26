package syntax

import (
	"testing"
)

func TestSmallReparseAllocs(t *testing.T) {
	src := NewSource("small.js", "function f(a, b) { return a + b.x; }\n")
	prog, err := ParseScript(src, ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fn := prog.Body[0].(*FunctionDecl).Func
	spec := fn.Spec()

	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := ReparseFunction(src, &spec, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
	// Before shrinking initial AST slabs and deferring parens/trailingSpread
	// maps, a 36-byte reparse allocated > 6.5 KiB (2 KiB idents + 3.5 KiB
	// members + two empty maps).
	if got := res.AllocedBytesPerOp(); got > 3500 {
		t.Errorf("small ReparseFunction allocated %d B/op, want <= 3500 B/op", got)
	} else {
		t.Logf("small ReparseFunction: %d B/op, %d allocs/op", got, res.AllocsPerOp())
	}
}

func TestLazyParserMapsCorrectness(t *testing.T) {
	// Exercises parens and trailingSpread paths after lazy map init.
	valid := []string{
		`function f() { ("use strict"); var x = 1; }`,
		`async (a, b) => a + b`,
		`(a ?? b) || c`,
		`[a, ...b] = x`,
		`({a, ...b} = x)`,
		`f(a, ...b,)`,
	}
	for _, code := range valid {
		if _, err := ParseScript(NewSource("ok.js", code), ParseOptions{}); err != nil {
			t.Errorf("ParseScript(%q) unexpected error: %v", code, err)
		}
	}
	invalid := []string{
		`a ?? b || c`,
		`[...a,] = x`,
		`({...a,} = x)`,
		`async (...a,) => 1`,
		`([a]) = x`,
		`({a}) = x`,
	}
	for _, code := range invalid {
		if _, err := ParseScript(NewSource("bad.js", code), ParseOptions{}); err == nil {
			t.Errorf("ParseScript(%q) succeeded, want SyntaxError", code)
		}
	}
	// Module requests-only parse with no parens/trailingSpread must not panic
	// when clearing maps.
	if _, err := ParseModuleRequests(NewSource("m.js", `import "a"; const x = 1; export {x};`)); err != nil {
		t.Errorf("ParseModuleRequests unexpected error: %v", err)
	}
}

package webapi_test

import (
	"fmt"
	"strings"
	"testing"
)

// Security re-audit finding WASM-1 (2026-12-24), through the page-facing
// bindings: instance A imports B's exported function and tail-calls it
// (return_call, return_call_indirect through A's table, return_call_ref).
// B must run on its own memory (222 at address 0), never on A's (111),
// whether either memory is shared or not. The wasm package's
// tailcall_isolation_test.go covers the interpreter in depth.
func TestWasmCrossInstanceTailCallMemoryJS(t *testing.T) {
	hex := func(parts ...string) string { return strings.ReplaceAll(strings.Join(parts, ""), " ", "") }
	mem := func(shared bool, pages string) string {
		if shared {
			return "05 04 01 03 " + pages + pages
		}
		return "05 04 01 01 " + pages + pages
	}
	const (
		header = "0061736d 01000000"
		types  = "01 05 01 60 00 01 7f" // () -> i32
	)
	// B: zero-length memory.fill (slow path), then i32.load 0; 222 at 0.
	bMod := func(shared bool) string {
		return hex(header, types, "03 02 01 00", mem(shared, "01"), "07 05 01 01 66 00 00",
			"0a 12 01 10 00 41 00 41 00 41 00 fc 0b 00 41 00 28 02 00 0b",
			"0b 0a 01 00 41 00 0b 04 de 00 00 00")
	}
	// A: imports m.f (function 0), exports its function 1 as f; 111 at 0.
	aMod := func(kind string, shared bool) string {
		var table, elem, code string
		switch kind {
		case "return_call":
			code = "0a 06 01 04 00 12 00 0b"
		case "return_call_indirect":
			table = "04 04 01 70 00 01"
			elem = "09 07 01 00 41 00 0b 01 00"
			code = "0a 09 01 07 00 41 00 13 00 00 0b"
		case "return_call_ref":
			elem = "09 05 01 03 00 01 00" // declare function 0
			code = "0a 08 01 06 00 d2 00 15 00 0b"
		}
		return hex(header, types, "02 07 01 01 6d 01 66 00 00", "03 02 01 00", table, mem(shared, "02"),
			"07 05 01 01 66 00 01", elem, code, "0b 0a 01 00 41 00 0b 04 6f 00 00 00")
	}
	for _, kind := range []string{"return_call", "return_call_indirect", "return_call_ref"} {
		for _, m := range []struct {
			name    string
			aShared bool
			bShared bool
		}{{"private-private", false, false}, {"shared-private", true, false}, {"private-shared", false, true}, {"shared-shared", true, true}} {
			t.Run(kind+"/"+m.name, func(t *testing.T) {
				e := wasmEnv(t)
				e.Run(fmt.Sprintf(`function tcMod(h) { return new WebAssembly.Module(new Uint8Array(h.match(/../g).map(function(x) { return parseInt(x, 16) }))) }
var tcB = new WebAssembly.Instance(tcMod("%s"));
var tcA = new WebAssembly.Instance(tcMod("%s"), {m: {f: tcB.exports.f}});`, bMod(m.bShared), aMod(kind, m.aShared)))
				noErrors(t, e)
				check(t, e,
					`tcB.exports.f()`, "222",
					`tcA.exports.f()`, "222",
					`tcA.exports.f() + "," + tcB.exports.f()`, "222,222")
				noErrors(t, e)
			})
		}
	}
}

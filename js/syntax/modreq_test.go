package syntax

import (
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// ParseModuleRequests returns what ParseModule's ModuleInfo.Requests
// holds, and fails exactly when ParseModule does.
func TestParseModuleRequestsMatchesParseModule(t *testing.T) {
	srcs := []string{
		``,
		`import "a"; import b from "b"; import {c as d} from "c"; import * as e from "e";`,
		`export * from "f"; export {g} from "g"; export * as h from "h"; import "a";`,
		`import j from "j" with {type: "json"}; let x = (1, 2); x = (x); export default x;`,
		`var r = /import "no"/g; let s = "import 'no'"; let t = ` + "`${'import \"no\"'}`" + `; import("dyn"); import.meta.url;`,
		`import a from "a"; import a2 from "a";`,
		`f(...[1], ...a); async(x); (a ?? b) || c; export const k = 1;`,
		`import x from "x"; x = (`,      // syntax error
		`export {a}; export {a};`,       // duplicate export
		`export {undeclared} from "u";`, // fine
		`await 0; import "tla";`,
	}
	for _, src := range srcs {
		prog, err1 := ParseModule(NewSource("m.js", src))
		reqs, err2 := ParseModuleRequests(NewSource("m.js", src))
		if (err1 == nil) != (err2 == nil) {
			t.Errorf("%q: ParseModule err %v, ParseModuleRequests err %v", src, err1, err2)
			continue
		}
		if err1 != nil {
			continue
		}
		if !slices.Equal(prog.Module.Requests, reqs) {
			t.Errorf("%q: requests %v, want %v", src, reqs, prog.Module.Requests)
		}
	}
}

// The tree of a parsed statement is not kept: a 1 MB module of small
// statements needs a small fraction of what its full tree takes.
func TestParseModuleRequestsMemory(t *testing.T) {
	src := `import "a";` + strings.Repeat("x=(1);", 170000) + `export * from "b";`
	heap := func() uint64 {
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}
	before := heap()
	prog, err := ParseModule(NewSource("m.js", src))
	if err != nil {
		t.Fatal(err)
	}
	full := heap() - before
	runtime.KeepAlive(prog)
	prog = nil
	var peak uint64
	before = heap()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
			}
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > before && ms.HeapAlloc-before > peak {
				peak = ms.HeapAlloc - before
			}
			time.Sleep(time.Millisecond)
		}
	}()
	reqs, err := ParseModuleRequests(NewSource("m.js", src))
	close(stop)
	<-done
	if err != nil || len(reqs) != 2 || reqs[0].Specifier != "a" || reqs[1].Specifier != "b" {
		t.Fatalf("reqs %v err %v", reqs, err)
	}
	// the GC runs during the parse, so live garbage stays well below the full tree
	if full < 8<<20 {
		t.Skipf("full tree only %d bytes", full)
	}
	t.Logf("full tree %d MiB, requests-only peak growth %d MiB", full>>20, peak>>20)
	if peak > full/3 {
		t.Fatalf("requests-only parse grew the heap by %d bytes (full tree %d)", peak, full)
	}
}

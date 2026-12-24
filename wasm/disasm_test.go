package wasm

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func disasm(cf *compiledFunc) string {
	var b strings.Builder
	fmt.Fprintf(&b, "params=%d locals=%d results=%d frame=%d refs=%v\n", cf.numParams, cf.numLocals, cf.numResults, cf.frameSize, cf.usesRefs)
	for i, in := range cf.code {
		fmt.Fprintf(&b, "%4d  %-16s a=%d b=%d c=%d d=%d\n", i, opName(in.op), in.a, in.b, in.c, in.d)
	}
	if len(cf.brTable) > 0 {
		fmt.Fprintf(&b, "brtable %v\n", cf.brTable)
	}
	return b.String()
}

// TestDisasm prints the IR of every function of $WASM_DISASM.
func TestDisasm(t *testing.T) {
	path := os.Getenv("WASM_DISASM")
	if path == "" {
		t.Skip("WASM_DISASM not set")
	}
	bin, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := CompileFeatures(bin, FeaturesChromium156)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.compiled {
		cf, err := m.compile(uint32(i))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("== func %d\n%s", i+m.numImportedFuncs, disasm(cf))
	}
}

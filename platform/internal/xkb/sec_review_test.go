package xkb

import (
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

// TestParseStmtNoStackOverflow verifies that repeated merge-mode keywords
// (include/augment/override/replace/alternate) do not cause unbounded
// recursion and stack exhaustion within MaxKeymapBytes.
func TestParseStmtNoStackOverflow(t *testing.T) {
	if os.Getenv("XKB_STACK_CHILD") == "1" {
		debug.SetMaxStack(2 << 20)
		// ~4.5 MiB keymap (well under MaxKeymapBytes = 8 MiB) with 500k
		// repeated merge-mode keywords. Recursive parseStmt overflows a 2 MiB stack.
		src := "xkb_keymap { xkb_symbols \"s\" { " + strings.Repeat("override ", 500000) + "}; };"
		_, _ = Parse([]byte(src))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := os.StartProcess(exe, []string{exe, "-test.run=^TestParseStmtNoStackOverflow$"}, &os.ProcAttr{
		Env:   append(os.Environ(), "XKB_STACK_CHILD=1"),
		Files: []*os.File{nil, os.Stdout, os.Stderr},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := p.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Success() {
		t.Fatalf("child exited %v (stack overflow from recursive parseStmt)", st)
	}
}

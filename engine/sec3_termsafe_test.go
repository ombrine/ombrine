package engine

import (
	"bytes"
	"testing"
)

// T-5 (security review 3): in a non-UTF-8 locale no byte >= 0x80 reaches
// the terminal (UTF-8 continuation bytes 0x80-0x9F are C1 controls there).
func TestSec3TerminalSafeASCII(t *testing.T) {
	in := "\u011d52;c;QUJD\u011c \u011b31m \xff caf\u00e9"
	out := terminalSafe(in, true)
	if i := bytes.IndexFunc([]byte(out), func(r rune) bool { return r >= 0x80 }); i >= 0 {
		t.Fatalf("non-ASCII byte in %q", out)
	}
	if got := terminalSafe("caf\u00e9", false); got != "caf\u00e9" {
		t.Fatalf("UTF-8 locale: %q", got)
	}
	for env, want := range map[string]bool{"en_US.UTF-8": true, "C.utf8": true, "C": false, "": false, "en_US.ISO-8859-1": false} {
		if got := TerminalUTF8(func(k string) string {
			if k == "LANG" {
				return env
			}
			return ""
		}); got != want {
			t.Errorf("TerminalUTF8(LANG=%q) = %v", env, got)
		}
	}
}
